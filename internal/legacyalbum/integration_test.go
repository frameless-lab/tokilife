package legacyalbum_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/legacyalbum"
	"github.com/frameless-lab/tokilife/internal/server"
)

const (
	u1ManagerToken = "u1-manager-token-0123456789abcdef"
	u1OwnerToken   = "u1-owner-token-0123456789abcdef"
	u1HostToken    = "u1-host-token-0123456789abcdef"
)

type testEnv struct {
	t        *testing.T
	root     string
	dataDir  string
	cfgPath  string
	credPath string
	ts       *httptest.Server
	srv      *server.CoreServer
	cfg      *config.ServiceConfig
}

func makePNG(seed byte) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{R: seed + byte(x*3), G: seed + byte(y*5), B: seed + byte(x+y), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func manifestBytes(t *testing.T, items, tryOn []map[string]any) []byte {
	t.Helper()
	m := map[string]any{"version": "1.0", "items": items}
	if tryOn != nil {
		m["try_on_items"] = tryOn
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func shaHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// startEnv builds isolated assets, config, manager credential, real Core server.
func startEnv(t *testing.T, assetsDirs map[string]string) *testEnv {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	cfgPath := filepath.Join(root, "core_service.json")
	credPath := filepath.Join(root, "v2_manager.local.json")
	t.Setenv("TOKILIFE_DATA_DIR", "")
	t.Setenv("ARK_API_KEY", "")
	t.Setenv("TEST_U1_SIGN_KEY", strings.Repeat("2b", 32))
	t.Setenv("TEST_U1_OWNER_TOKEN", u1OwnerToken)
	t.Setenv("TEST_U1_MANAGER_TOKEN", u1ManagerToken)
	t.Setenv("TEST_U1_HOST_TOKEN", u1HostToken)
	t.Setenv("TEST_U1_HOST_SUBJECT", "u1-host-account")

	var chars []string
	order := []string{"dafeyu", "other", "third"}
	for _, ch := range order {
		if _, ok := assetsDirs[ch]; ok {
			chars = append(chars, ch)
		}
	}
	if len(chars) == 0 {
		t.Fatal("no assets dirs")
	}
	var charJSON []string
	var ownerIDs []string
	for _, ch := range chars {
		rel, err := filepath.Rel(root, assetsDirs[ch])
		if err != nil {
			t.Fatal(err)
		}
		charJSON = append(charJSON, fmt.Sprintf(`%q: {"assets_dir": %q, "timezone": "Asia/Shanghai", "cooldown_minutes": 0, "photo_limit": 50}`, ch, filepath.ToSlash(rel)))
		ownerIDs = append(ownerIDs, fmt.Sprintf("%q", ch))
	}
	cfgJSON := fmt.Sprintf(`{
		"data_dir": "./data",
		"media_signing_key_env": "TEST_U1_SIGN_KEY",
		"characters": {%s},
		"owners": {"local-owner": {"token_env": "TEST_U1_OWNER_TOKEN", "character_ids": [%s]}},
		"v2_managers": {"local-album-manager": {"token_env": "TEST_U1_MANAGER_TOKEN", "space_id": "local-space"}},
		"v2_hosts": {"u1-test-host": {"token_env": "TEST_U1_HOST_TOKEN", "subject_env": "TEST_U1_HOST_SUBJECT"}}
	}`, strings.Join(charJSON, ","), strings.Join(ownerIDs, ","))
	writeFile(t, cfgPath, []byte(cfgJSON))
	cred := fmt.Sprintf(`{"manager_id":"local-album-manager","space_id":"local-space","token_env":"TEST_U1_MANAGER_TOKEN","token":%q}`, u1ManagerToken)
	writeFile(t, credPath, []byte(cred))
	_ = os.Chmod(credPath, 0o600)

	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config load: %v", err)
	}
	srv, err := server.New(cfg, server.Options{SettingsPath: filepath.Join(dataDir, ".local_settings.json")})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		srv.Stop()
	})
	return &testEnv{t: t, root: root, dataDir: dataDir, cfgPath: cfgPath, credPath: credPath, ts: ts, srv: srv, cfg: cfg}
}

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := legacyalbum.Run(context.Background(), args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func (e *testEnv) client() *legacyalbum.Client {
	return legacyalbum.NewClient(e.ts.URL, u1ManagerToken)
}

func (e *testEnv) dbCounts() map[string]int {
	e.t.Helper()
	path := filepath.Join(e.dataDir, "v2", "tokilife_v2.db")
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout%3d5000")
	if err != nil {
		e.t.Fatal(err)
	}
	defer db.Close()
	out := map[string]int{}
	for _, tbl := range []string{"characters", "bindings", "grants", "assets", "operations", "deliveries", "generations"} {
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM " + tbl).Scan(&n); err != nil {
			e.t.Fatalf("count %s: %v", tbl, err)
		}
		out[tbl] = n
	}
	return out
}

func (e *testEnv) statePath(source string) string {
	return filepath.Join(e.dataDir, "legacy-album-upgrade", source+".json")
}

func (e *testEnv) loadState(source string) *legacyalbum.State {
	e.t.Helper()
	raw, err := os.ReadFile(e.statePath(source))
	if err != nil {
		e.t.Fatal(err)
	}
	var st legacyalbum.State
	if err := json.Unmarshal(raw, &st); err != nil {
		e.t.Fatal(err)
	}
	return &st
}

func (e *testEnv) assertNoLocalUpgradeArtifacts() {
	e.t.Helper()
	if _, err := os.Stat(filepath.Join(e.dataDir, "legacy-album-upgrade")); !os.IsNotExist(err) {
		e.t.Fatalf("state dir should not exist, stat err=%v", err)
	}
	// Sidecar .lock file is intentionally not unlinked by OS kernel locks,
	// so verify the lock is released and immediately acquirable.
	lk, err := legacyalbum.AcquireLockForDataDir(e.dataDir)
	if err != nil {
		e.t.Fatalf("upgrade lock should be released, acquire err=%v", err)
	}
	lk.Release()
}

func assertZero(t *testing.T, counts map[string]int) {
	t.Helper()
	for k, v := range counts {
		if v != 0 {
			t.Fatalf("expected zero %s rows, got %d (%v)", k, v, counts)
		}
	}
}

func TestPreviewAndCancelZeroWrites(t *testing.T) {
	root := t.TempDir()
	assets := filepath.Join(root, "assets")
	writeFile(t, filepath.Join(assets, "home/day/d1.png"), makePNG(1))
	writeFile(t, filepath.Join(assets, "home/day/d2.png"), makePNG(2))
	writeFile(t, filepath.Join(assets, "try_on/t1.png"), makePNG(3))
	writeFile(t, filepath.Join(assets, "manifest.json"), manifestBytes(t,
		[]map[string]any{
			{"id": "d1", "rel_path": "home/day/d1.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "outfit": "casual", "activity": "她坐在书桌前。", "tags": []string{"main", "desk"}},
			{"id": "d2", "rel_path": "home/day/d2.png", "media_type": "image", "scene_tag": "sofa", "room": "home", "time_slot": "evening", "outfit": "homewear", "activity": "她靠在沙发上看书。"},
		},
		[]map[string]any{
			{"id": "t1", "rel_path": "try_on/t1.png", "media_type": "image", "scene_tag": "mirror", "room": "home", "time_slot": "day", "outfit": "floral", "activity": "她在镜前试穿碎花裙。", "tags": []string{"mirror", "try_on"}},
		}))
	hashesBefore := map[string]string{}
	for _, rel := range []string{"home/day/d1.png", "home/day/d2.png", "try_on/t1.png", "manifest.json"} {
		raw, _ := os.ReadFile(filepath.Join(assets, rel))
		hashesBefore[rel] = shaHex(raw)
	}
	e := startEnv(t, map[string]string{"dafeyu": assets})
	before := e.dbCounts()
	assertZero(t, before)

	code, out, errOut := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", e.ts.URL, "--json")
	if code != 0 {
		t.Fatalf("preview exit=%d stderr=%s", code, errOut)
	}
	var prev legacyalbum.PreviewResult
	if err := json.Unmarshal([]byte(out), &prev); err != nil {
		t.Fatalf("decode preview: %v\n%s", err, out)
	}
	if prev.Plan == nil || prev.Plan.DailyReady != 2 || prev.Plan.TryOnReady != 1 || prev.Plan.Pending != 0 || !prev.CanApply {
		t.Fatalf("unexpected preview: %+v target=%+v", prev.Plan, prev.Target)
	}
	if prev.Target == nil || prev.Target.Action != "create_character_and_album" || prev.Target.ManagerAuth != "ok" {
		t.Fatalf("unexpected target: %+v", prev.Target)
	}
	// Preview is read-only: no DB rows, no state/lock, no original changes.
	assertZero(t, e.dbCounts())
	e.assertNoLocalUpgradeArtifacts()
	me, err := e.client().GetMe(context.Background())
	if err != nil || len(me.Characters) != 0 || len(me.Bindings) != 0 {
		t.Fatalf("preview wrote business state: me=%+v err=%v", me, err)
	}
	for rel, hash := range hashesBefore {
		raw, _ := os.ReadFile(filepath.Join(assets, rel))
		if shaHex(raw) != hash {
			t.Fatalf("preview modified %s", rel)
		}
	}

	// Cancel / missing confirmation must write nothing.
	code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--json")
	if code != 1 || !strings.Contains(errOut, "confirm") {
		t.Fatalf("apply without confirm should be refused: code=%d stderr=%s", code, errOut)
	}
	code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--confirm", "dafeyu", "--json")
	if code != 1 {
		t.Fatalf("apply without --character should be refused: %d %s", code, errOut)
	}
	assertZero(t, e.dbCounts())
	e.assertNoLocalUpgradeArtifacts()

	// Preview with unreachable Core still stays read-only and reports the blocker.
	code, out, _ = runCLI(t, "preview", "--config", e.cfgPath, "--base-url", "http://127.0.0.1:1", "--json")
	if code != 0 {
		t.Fatalf("offline preview exit=%d", code)
	}
	prev = legacyalbum.PreviewResult{}
	_ = json.Unmarshal([]byte(out), &prev)
	if prev.CanApply || prev.Target == nil || prev.Target.CoreHealth != "unreachable" {
		t.Fatalf("offline preview should be blocked: %+v", prev.Target)
	}
	assertZero(t, e.dbCounts())
}

func TestApplyVerifyRerunNoDuplicates(t *testing.T) {
	root := t.TempDir()
	assets := filepath.Join(root, "assets")
	writeFile(t, filepath.Join(assets, "home/day/desk.png"), makePNG(11))
	writeFile(t, filepath.Join(assets, "home/day/bed.png"), makePNG(12))
	writeFile(t, filepath.Join(assets, "try_on/floral.png"), makePNG(13))
	writeFile(t, filepath.Join(assets, "manifest.json"), manifestBytes(t,
		[]map[string]any{
			{"id": "desk_read", "rel_path": "home/day/desk.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "outfit": "casual", "activity": "她坐在书桌前看书。", "tags": []string{"main", "desk"}, "camera_source": "selfie_front"},
			{"id": "bed_sleep", "rel_path": "home/day/bed.png", "media_type": "image", "scene_tag": "bed", "room": "home", "time_slot": "day", "outfit": "pajama", "activity": "她窝在被子里自拍。", "tags": []string{"bed", "main"}},
		},
		[]map[string]any{
			{"id": "try_floral", "rel_path": "try_on/floral.png", "media_type": "image", "scene_tag": "mirror", "room": "home", "time_slot": "day", "outfit": "10_floral", "activity": "她在镜前试穿碎花裙。", "tags": []string{"mirror", "try_on"}},
		}))
	origHash := map[string]string{}
	for _, rel := range []string{"home/day/desk.png", "home/day/bed.png", "try_on/floral.png"} {
		raw, _ := os.ReadFile(filepath.Join(assets, rel))
		origHash[rel] = shaHex(raw)
	}
	e := startEnv(t, map[string]string{"dafeyu": assets})

	code, out, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("apply exit=%d stderr=%s out=%s", code, errOut, out)
	}
	var res legacyalbum.ApplyResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if !res.Complete || res.Status != "complete" || res.Created != 3 || res.Failed != 0 || res.Conflicts != 0 {
		t.Fatalf("unexpected apply result: %+v", res)
	}
	if res.Verification == nil || !res.Verification.OK || res.Verification.VerifiedItems != 3 || res.Verification.UniqueVersions != 3 || res.Verification.Daily != 2 || res.Verification.TryOn != 1 {
		t.Fatalf("unexpected verification: %+v", res.Verification)
	}
	if res.Verification.SharingEnabled || res.Verification.GenerationActive || res.Verification.Bindings != 0 {
		t.Fatalf("policy/authorization not closed: %+v", res.Verification)
	}
	albumID := res.Target.AlbumID
	charID := res.Target.CharacterID

	code, out, errOut = runCLI(t, "verify", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("verify exit=%d stderr=%s out=%s", code, errOut, out)
	}
	var ver legacyalbum.VerifyResult
	_ = json.Unmarshal([]byte(out), &ver)
	if !ver.OK || ver.VerifiedItems != 3 || ver.SharingEnabled || ver.GenerationActive {
		t.Fatalf("verify result: %+v", ver)
	}

	// R04 policy, R09 content and R17 bytes against real Core admin routes.
	client := e.client()
	ctx := context.Background()
	info, err := client.GetAlbum(ctx, charID, "")
	if err != nil {
		t.Fatal(err)
	}
	if info.AlbumID != albumID || info.Mode != "standalone" || info.Timezone != "Asia/Shanghai" || info.Configured.Sharing.Enabled || info.Configured.Generation.AgentEnabled {
		t.Fatalf("album policy unexpected: %+v", info)
	}
	for _, purpose := range []string{"daily", "try_on"} {
		resp, err := client.Search(ctx, albumID, legacyalbum.SearchRequest{History: "any", Purpose: purpose, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if resp.VisibleCount < len(resp.Items) {
			t.Fatalf("visible count inconsistent: %+v", resp)
		}
		for _, item := range resp.Items {
			if item.History != "unshared" || item.Revision != 1 || item.Availability != "current" {
				t.Fatalf("unexpected item: %+v", item)
			}
			sha := ""
			for rel, h := range origHash {
				_ = rel
				sha = h
				break
			}
			_ = sha
			header, body, err := client.PreviewMedia(ctx, albumID, item.VersionID)
			if err != nil {
				t.Fatal(err)
			}
			if header != shaHex(body) {
				t.Fatalf("preview header/body sha mismatch: %s", item.VersionID)
			}
		}
	}
	// Originals are never modified or re-encoded.
	for rel, hash := range origHash {
		raw, _ := os.ReadFile(filepath.Join(assets, rel))
		if shaHex(raw) != hash {
			t.Fatalf("original %s changed", rel)
		}
	}
	// No grant/binding/delivery/generation rows were created.
	counts := e.dbCounts()
	if counts["characters"] != 1 || counts["bindings"] != 0 || counts["grants"] != 0 || counts["deliveries"] != 0 || counts["generations"] != 0 {
		t.Fatalf("unexpected auth/delivery/generation rows: %v", counts)
	}
	firstState := e.loadState("dafeyu")
	firstVersions := map[string]string{}
	for id, rec := range firstState.Items {
		firstVersions[id] = rec.VersionID
	}

	// Rerun: no new character/album/version, everything replayed.
	code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("rerun exit=%d stderr=%s", code, errOut)
	}
	res = legacyalbum.ApplyResult{}
	_ = json.Unmarshal([]byte(out), &res)
	if !res.Complete || res.Created != 0 || res.Failed != 0 || res.Conflicts != 0 || res.Reused+res.Replayed != 3 {
		t.Fatalf("rerun should be idempotent: %+v", res)
	}
	if res.Target.CharacterID != charID || res.Target.AlbumID != albumID {
		t.Fatalf("rerun changed target mapping: %+v", res.Target)
	}
	secondState := e.loadState("dafeyu")
	if len(secondState.Items) != 3 {
		t.Fatalf("state grew on rerun: %d", len(secondState.Items))
	}
	for id, rec := range secondState.Items {
		if rec.VersionID != firstVersions[id] {
			t.Fatalf("rerun changed version for %s: %s != %s", id, rec.VersionID, firstVersions[id])
		}
	}
	me, _ := client.GetMe(ctx)
	if len(me.Characters) != 1 {
		t.Fatalf("rerun created extra character: %+v", me.Characters)
	}
	all := searchAll(t, client, albumID)
	if len(all) != 3 {
		t.Fatalf("rerun changed visible assets: %d", len(all))
	}
}

func TestManagerInitNoLegacyReuse(t *testing.T) {
	root := t.TempDir()
	assets := filepath.Join(root, "assets")
	writeFile(t, filepath.Join(assets, "manifest.json"), manifestBytes(t, []map[string]any{}, nil))
	cfgPath := filepath.Join(root, "core_service.json")
	credPath := filepath.Join(root, "v2_manager.local.json")
	legacyBearer := "legacy-owner-bearer-should-not-be-reused"
	cfgJSON := `{
		"data_dir": "./data",
		"media_signing_key_env": "TEST_U1_SIGN_KEY",
		"characters": {"dafeyu": {"assets_dir": "./assets", "timezone": "Asia/Shanghai"}},
		"owners": {"local-owner": {"token_env": "TEST_U1_OWNER_TOKEN", "character_ids": ["dafeyu"]}}
	}`
	writeFile(t, cfgPath, []byte(cfgJSON))
	writeFile(t, filepath.Join(root, "credentials.local.json"), []byte(fmt.Sprintf(`{"bearerToken":%q,"mediaSigningKey":"legacy-signing-key"}`, legacyBearer)))

	code, out, errOut := runCLI(t, "manager-init", "--config", cfgPath, "--token-env", "TEST_U1_MANAGER_TOKEN", "--json")
	if code != 0 {
		t.Fatalf("manager-init exit=%d stderr=%s", code, errOut)
	}
	if strings.Contains(out, legacyBearer) {
		t.Fatal("manager-init leaked legacy bearer")
	}
	var initRes legacyalbum.ManagerInitResult
	if err := json.Unmarshal([]byte(out), &initRes); err != nil {
		t.Fatal(err)
	}
	if !initRes.FileCreated || !initRes.ConfigUpdated || initRes.ManagerID != "local-album-manager" || initRes.SpaceID != "local-space" {
		t.Fatalf("unexpected manager-init result: %+v", initRes)
	}
	rawCred, err := os.ReadFile(credPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, string(rawCred)) {
		t.Fatal("manager-init output must not contain token")
	}
	var id legacyalbum.ManagerIdentity
	if err := json.Unmarshal(rawCred, &id); err != nil {
		t.Fatal(err)
	}
	if id.Token == "" || id.Token == legacyBearer || id.Token == "legacy-signing-key" || id.TokenEnv == "FEIYU_CORE_LOCAL_TOKEN" {
		t.Fatalf("manager credential reused legacy secret: %+v", id)
	}
	if strings.Contains(out, id.Token) {
		t.Fatal("manager-init leaked manager token")
	}
	rawCfg, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(rawCfg), `"v2_managers"`) || !strings.Contains(string(rawCfg), `"token_env": "TEST_U1_MANAGER_TOKEN"`) {
		t.Fatalf("config missing v2_managers: %s", rawCfg)
	}
	if _, err := config.Load(cfgPath); err != nil {
		t.Fatalf("config after manager-init invalid: %v", err)
	}
	// Idempotent rerun keeps the same token and does not rewrite config.
	code, out, errOut = runCLI(t, "manager-init", "--config", cfgPath, "--token-env", "TEST_U1_MANAGER_TOKEN", "--json")
	if code != 0 {
		t.Fatalf("rerun manager-init exit=%d stderr=%s", code, errOut)
	}
	var initRes2 legacyalbum.ManagerInitResult
	_ = json.Unmarshal([]byte(out), &initRes2)
	if initRes2.FileCreated || initRes2.ConfigUpdated {
		t.Fatalf("manager-init should be idempotent: %+v", initRes2)
	}
	rawCred2, _ := os.ReadFile(credPath)
	if string(rawCred2) != string(rawCred) {
		t.Fatal("manager-init rotated token on rerun")
	}

	// Start real Core with the generated identity and env token.
	t.Setenv("TOKILIFE_DATA_DIR", "")
	t.Setenv("ARK_API_KEY", "")
	t.Setenv("TEST_U1_SIGN_KEY", strings.Repeat("2b", 32))
	t.Setenv("TEST_U1_OWNER_TOKEN", legacyBearer)
	t.Setenv(id.TokenEnv, id.Token)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := server.New(cfg, server.Options{SettingsPath: filepath.Join(root, "data", ".local_settings.json")})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.Close(); srv.Stop() }()

	// Old bearer must not act as manager.
	legacyClient := legacyalbum.NewClient(ts.URL, legacyBearer)
	if _, err := legacyClient.GetMe(context.Background()); err == nil {
		t.Fatal("legacy bearer unexpectedly accepted as manager")
	} else {
		var apiErr *legacyalbum.APIError
		if !errors.As(err, &apiErr) || (apiErr.Status != 401 && apiErr.Status != 403) {
			t.Fatalf("unexpected legacy bearer error: %v", err)
		}
	}
	mgrClient := legacyalbum.NewClient(ts.URL, id.Token)
	me, err := mgrClient.GetMe(context.Background())
	if err != nil || len(me.Characters) != 0 {
		t.Fatalf("manager identity rejected: me=%+v err=%v", me, err)
	}
}

func TestFailureMatrixAndRecovery(t *testing.T) {
	root := t.TempDir()
	assets := filepath.Join(root, "assets")
	writeFile(t, filepath.Join(assets, "home/day/good_daily.png"), makePNG(21))
	writeFile(t, filepath.Join(assets, "try_on/good_try.png"), makePNG(22))
	writeFile(t, filepath.Join(assets, "home/day/bad.png"), []byte("corrupt image bytes"))
	writeFile(t, filepath.Join(assets, "home/day/unregistered.png"), makePNG(23))
	writeFile(t, filepath.Join(root, "outside.png"), makePNG(24))
	items := []map[string]any{
		{"id": "good_daily", "rel_path": "home/day/good_daily.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "outfit": "casual", "activity": "她坐在书桌前。"},
		{"id": "missing_file", "rel_path": "home/day/missing.png", "activity": "缺文件。"},
		{"id": "bad_image", "rel_path": "home/day/bad.png", "activity": "坏图。"},
		{"id": "missing_summary", "rel_path": "home/day/good_daily.png", "activity": ""},
		{"id": "traversal", "rel_path": "../outside.png", "activity": "越界。"},
		{"id": "dup_id", "rel_path": "home/day/good_daily.png", "activity": "重复一。"},
		{"id": "dup_id", "rel_path": "home/day/good_daily.png", "activity": "重复二。"},
		{"id": "other_char", "character_id": "other", "rel_path": "home/day/good_daily.png", "activity": "别角色。"},
		{"id": "disabled_item", "rel_path": "home/day/good_daily.png", "activity": "停用。", "disabled": true},
		{"id": "reference_item", "rel_path": "home/day/good_daily.png", "activity": "参考。", "reference_kind": "scene"},
		{"id": "generated_item", "rel_path": "home/day/good_daily.png", "activity": "生成。", "source": "studio"},
	}
	tryOn := []map[string]any{
		{"id": "good_try", "rel_path": "try_on/good_try.png", "media_type": "image", "scene_tag": "mirror", "room": "home", "time_slot": "day", "outfit": "floral", "activity": "她在镜前试穿。", "tags": []string{"mirror", "try_on"}},
		{"id": "tryon_missing_outfit", "rel_path": "try_on/good_try.png", "activity": "试穿缺 ID。"},
	}
	writeFile(t, filepath.Join(assets, "manifest.json"), manifestBytes(t, items, tryOn))
	e := startEnv(t, map[string]string{"dafeyu": assets})

	code, out, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 2 {
		t.Fatalf("partial apply should exit 2, got %d stderr=%s out=%s", code, errOut, out)
	}
	var res legacyalbum.ApplyResult
	_ = json.Unmarshal([]byte(out), &res)
	if res.Complete || res.Status != "incomplete" {
		t.Fatalf("partial apply must not report complete: %+v", res)
	}
	if res.Created != 2 || res.Failed != 0 || res.Conflicts != 2 || res.Pending != 4 || res.Rejected != 1 || res.Excluded != 4 || res.Skipped != 9 {
		t.Fatalf("unexpected matrix counts: %+v", res)
	}
	if res.Verification == nil || res.Verification.OK {
		t.Fatalf("partial verification must not be ok: %+v", res.Verification)
	}
	client := e.client()
	ctx := context.Background()
	me, _ := client.GetMe(ctx)
	if len(me.Characters) != 1 || me.Characters[0].AlbumID == nil {
		t.Fatalf("expected one target character/album: %+v", me.Characters)
	}
	albumID := *me.Characters[0].AlbumID
	all := searchAll(t, client, albumID)
	if len(all) != 2 {
		t.Fatalf("only two valid items may be imported, got %d (%+v)", len(all), all)
	}
	seen := map[string]bool{}
	for _, it := range all {
		if seen[it.VersionID] {
			t.Fatalf("duplicate visible asset %s", it.VersionID)
		}
		seen[it.VersionID] = true
	}
	state := e.loadState("dafeyu")
	for _, bad := range []string{"missing_file", "bad_image", "missing_summary", "traversal", "dup_id", "other_char", "disabled_item", "reference_item", "generated_item", "tryon_missing_outfit", "unregistered"} {
		if _, ok := state.Items[bad]; ok {
			t.Fatalf("invalid item %s was imported", bad)
		}
	}

	// Fix the manifest and files, then rerun to complete without duplicates.
	writeFile(t, filepath.Join(assets, "home/day/missing.png"), makePNG(25))
	writeFile(t, filepath.Join(assets, "home/day/bad.png"), makePNG(26))
	writeFile(t, filepath.Join(assets, "home/day/summary_fixed.png"), makePNG(27))
	writeFile(t, filepath.Join(assets, "try_on/try_alt.png"), makePNG(28))
	fixedItems := []map[string]any{
		{"id": "good_daily", "rel_path": "home/day/good_daily.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "outfit": "casual", "activity": "她坐在书桌前。"},
		{"id": "missing_file", "rel_path": "home/day/missing.png", "media_type": "image", "scene_tag": "sofa", "room": "home", "time_slot": "day", "activity": "她靠在沙发上。"},
		{"id": "bad_image", "rel_path": "home/day/bad.png", "media_type": "image", "scene_tag": "kitchen", "room": "home", "time_slot": "day", "activity": "她在厨房做饭。"},
		{"id": "missing_summary", "rel_path": "home/day/summary_fixed.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "activity": "她坐在书桌前看书。"},
		{"id": "other_char", "character_id": "other", "rel_path": "home/day/good_daily.png", "activity": "别角色。"},
		{"id": "disabled_item", "rel_path": "home/day/good_daily.png", "activity": "停用。", "disabled": true},
	}
	fixedTryOn := []map[string]any{
		{"id": "good_try", "rel_path": "try_on/good_try.png", "media_type": "image", "scene_tag": "mirror", "room": "home", "time_slot": "day", "outfit": "floral", "activity": "她在镜前试穿。", "tags": []string{"mirror", "try_on"}},
		{"id": "tryon_missing_outfit", "rel_path": "try_on/try_alt.png", "media_type": "image", "scene_tag": "mirror", "room": "home", "time_slot": "day", "outfit": "floral_alt", "activity": "她在镜前试穿另一套。", "tags": []string{"mirror", "try_on"}},
	}
	writeFile(t, filepath.Join(assets, "manifest.json"), manifestBytes(t, fixedItems, fixedTryOn))
	code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("recovery apply exit=%d stderr=%s out=%s", code, errOut, out)
	}
	res = legacyalbum.ApplyResult{}
	_ = json.Unmarshal([]byte(out), &res)
	if !res.Complete || res.Created != 4 || res.Replayed < 2 || res.Failed != 0 || res.Conflicts != 0 || res.Pending != 0 || res.Rejected != 0 {
		t.Fatalf("unexpected recovery result: %+v", res)
	}
	if res.Excluded != 2 {
		t.Fatalf("excluded entries should remain excluded: %+v", res)
	}
	all = searchAll(t, client, albumID)
	if len(all) != 6 {
		t.Fatalf("expected six distinct imported assets after recovery, got %d", len(all))
	}
	code, out, errOut = runCLI(t, "verify", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("verify after recovery failed: %d %s %s", code, errOut, out)
	}
}

func TestExistingTargetRequiresMappingAndAlbumConflict(t *testing.T) {
	root := t.TempDir()
	assets := filepath.Join(root, "assets")
	writeFile(t, filepath.Join(assets, "home/day/a.png"), makePNG(31))
	writeFile(t, filepath.Join(assets, "manifest.json"), manifestBytes(t, []map[string]any{
		{"id": "a", "rel_path": "home/day/a.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "activity": "她在书桌旁。"},
	}, nil))
	e := startEnv(t, map[string]string{"dafeyu": assets})
	ctx := context.Background()
	client := e.client()
	existingID, _, err := client.CreateCharacter(ctx, "external-character-key", "大肥鱼")
	if err != nil {
		t.Fatal(err)
	}

	code, out, _ := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", e.ts.URL, "--json")
	if code != 0 {
		t.Fatal("preview failed")
	}
	var prev legacyalbum.PreviewResult
	_ = json.Unmarshal([]byte(out), &prev)
	if prev.CanApply || prev.Target == nil || !containsStr(prev.Target.Blockers, "existing_v2_characters_require_mapping") {
		t.Fatalf("existing target should block without mapping: %+v", prev.Target)
	}
	countsBefore := e.dbCounts()
	code, _, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 1 || !strings.Contains(errOut, "existing_v2_characters_require_mapping") {
		t.Fatalf("apply without mapping must refuse: code=%d stderr=%s", code, errOut)
	}
	if got := e.dbCounts(); got["characters"] != countsBefore["characters"] || got["assets"] != 0 {
		t.Fatalf("refused apply wrote business rows: before=%v after=%v", countsBefore, got)
	}

	// Explicit mapping adopts the existing albumless character without creating another.
	code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--map-character", existingID, "--json")
	if code != 0 {
		t.Fatalf("mapped apply failed: %d %s %s", code, errOut, out)
	}
	var res legacyalbum.ApplyResult
	_ = json.Unmarshal([]byte(out), &res)
	if !res.Complete || res.Target.CharacterID != existingID || !res.Target.Mapped || res.Created != 1 {
		t.Fatalf("unexpected mapped apply: %+v", res)
	}
	me, _ := client.GetMe(ctx)
	if len(me.Characters) != 1 || me.Characters[0].CharacterID != existingID {
		t.Fatalf("mapping created a duplicate character: %+v", me.Characters)
	}

	// Existing album not created by this upgrade must never be written into.
	root2 := t.TempDir()
	assets2 := filepath.Join(root2, "assets")
	writeFile(t, filepath.Join(assets2, "home/day/a.png"), makePNG(32))
	writeFile(t, filepath.Join(assets2, "manifest.json"), manifestBytes(t, []map[string]any{
		{"id": "a", "rel_path": "home/day/a.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "activity": "她在书桌旁。"},
	}, nil))
	e2 := startEnv(t, map[string]string{"dafeyu": assets2})
	client2 := e2.client()
	extID, _, err := client2.CreateCharacter(ctx, "external-character-key-2", "大肥鱼")
	if err != nil {
		t.Fatal(err)
	}
	extAlbum, _, _, err := client2.CreateAlbum(ctx, extID, "external-album-key-2", "standalone", "Asia/Shanghai", "大肥鱼")
	if err != nil {
		t.Fatal(err)
	}
	before2 := e2.dbCounts()
	code, _, errOut = runCLI(t, "apply", "--config", e2.cfgPath, "--base-url", e2.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--map-character", extID, "--json")
	if code != 1 || !strings.Contains(errOut, "existing_album_conflict") {
		t.Fatalf("existing album conflict must refuse: code=%d stderr=%s", code, errOut)
	}
	if got := e2.dbCounts(); got["assets"] != 0 || got["characters"] != before2["characters"] {
		t.Fatalf("album conflict wrote rows: %v", got)
	}
	info, _ := client2.GetAlbum(ctx, extID, "")
	if info.AlbumID != extAlbum || info.Revision != 1 {
		t.Fatalf("external album mutated: %+v", info)
	}
}

func containsStr(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// searchAll browses every current formal photo of the album across both purposes.
func searchAll(t *testing.T, client *legacyalbum.Client, albumID string) []legacyalbum.SearchItem {
	t.Helper()
	var out []legacyalbum.SearchItem
	ctx := context.Background()
	for _, purpose := range []string{"daily", "try_on"} {
		cursor := ""
		for {
			resp, err := client.Search(ctx, albumID, legacyalbum.SearchRequest{History: "any", Purpose: purpose, Limit: 10, Cursor: cursor})
			if err != nil {
				t.Fatalf("search %s: %v", purpose, err)
			}
			out = append(out, resp.Items...)
			if resp.NextCursor == "" {
				break
			}
			cursor = resp.NextCursor
		}
	}
	return out
}

func TestMultiCharacterSelectionNoCrossMixing(t *testing.T) {
	root := t.TempDir()
	assetsA := filepath.Join(root, "assets_dafeyu")
	assetsB := filepath.Join(root, "assets_other")
	writeFile(t, filepath.Join(assetsA, "home/day/a.png"), makePNG(41))
	writeFile(t, filepath.Join(assetsB, "home/day/b.png"), makePNG(42))
	writeFile(t, filepath.Join(assetsA, "manifest.json"), manifestBytes(t, []map[string]any{
		{"id": "a", "rel_path": "home/day/a.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "activity": "她在书桌前。"},
	}, nil))
	writeFile(t, filepath.Join(assetsB, "manifest.json"), manifestBytes(t, []map[string]any{
		{"id": "b", "rel_path": "home/day/b.png", "media_type": "image", "scene_tag": "bed", "room": "home", "time_slot": "night", "activity": "她在床边。"},
	}, nil))
	e := startEnv(t, map[string]string{"dafeyu": assetsA, "other": assetsB})

	code, out, _ := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", e.ts.URL, "--json")
	if code != 0 {
		t.Fatal("multi preview failed")
	}
	var prev legacyalbum.PreviewResult
	_ = json.Unmarshal([]byte(out), &prev)
	if len(prev.Plans) != 2 || prev.CanApply {
		t.Fatalf("multi-character preview should list both and block: %+v", prev)
	}
	code, _, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--confirm", "dafeyu", "--json")
	if code != 1 || !strings.Contains(errOut, "character") {
		t.Fatalf("apply without --character must refuse: %d %s", code, errOut)
	}
	code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "other", "--confirm", "other", "--json")
	if code != 0 {
		t.Fatalf("apply other failed: %d %s %s", code, errOut, out)
	}
	var res legacyalbum.ApplyResult
	_ = json.Unmarshal([]byte(out), &res)
	client := e.client()
	ctx := context.Background()
	items, err := client.Search(ctx, res.Target.AlbumID, legacyalbum.SearchRequest{History: "any", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(items.Items) != 1 || items.Items[0].VisualSummary != "她在床边。" {
		t.Fatalf("other character album mixed content: %+v", items.Items)
	}
	code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("apply dafeyu failed: %d %s %s", code, errOut, out)
	}
	var resA legacyalbum.ApplyResult
	_ = json.Unmarshal([]byte(out), &resA)
	if resA.Target.AlbumID == res.Target.AlbumID || resA.Target.CharacterID == res.Target.CharacterID {
		t.Fatal("different source characters must map to distinct targets")
	}
	itemsA, _ := client.Search(ctx, resA.Target.AlbumID, legacyalbum.SearchRequest{History: "any", Limit: 10})
	if len(itemsA.Items) != 1 || itemsA.Items[0].VisualSummary != "她在书桌前。" {
		t.Fatalf("dafeyu album mixed content: %+v", itemsA.Items)
	}
}

func TestContentChangeAndMetadataConflict(t *testing.T) {
	root := t.TempDir()
	assets := filepath.Join(root, "assets")
	src := filepath.Join(assets, "home/day/a.png")
	original := makePNG(51)
	writeFile(t, src, original)
	writeFile(t, filepath.Join(assets, "manifest.json"), manifestBytes(t, []map[string]any{
		{"id": "a", "rel_path": "home/day/a.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "activity": "她在书桌旁。"},
	}, nil))
	e := startEnv(t, map[string]string{"dafeyu": assets})
	code, out, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("initial apply failed: %d %s %s", code, errOut, out)
	}
	var res legacyalbum.ApplyResult
	_ = json.Unmarshal([]byte(out), &res)
	albumID := res.Target.AlbumID
	st := e.loadState("dafeyu")
	firstVersion := st.Items["a"].VersionID
	firstSHA := st.Items["a"].SHA256

	// Same source bytes changed: report conflict, never overwrite.
	writeFile(t, src, makePNG(52))
	code, out, _ = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 2 {
		t.Fatalf("content change should exit 2, got %d: %s", code, out)
	}
	res = legacyalbum.ApplyResult{}
	_ = json.Unmarshal([]byte(out), &res)
	if res.Complete || res.Conflicts != 1 || res.Created != 0 || !strings.Contains(out, "content_changed") {
		t.Fatalf("content change not reported as conflict: %+v", res)
	}
	client := e.client()
	ctx := context.Background()
	all := searchAll(t, client, albumID)
	if len(all) != 1 || all[0].VersionID != firstVersion || all[0].VisualSummary != "她在书桌旁。" {
		t.Fatalf("stored album mutated after content change: %+v", all)
	}
	header, body, err := client.PreviewMedia(ctx, albumID, firstVersion)
	if err != nil || header != firstSHA || shaHex(body) != firstSHA {
		t.Fatalf("stored bytes changed: header=%s err=%v", header, err)
	}
	if e.loadState("dafeyu").Items["a"].SHA256 != firstSHA {
		t.Fatal("state changed on conflict")
	}
	// Restore the original bytes; rerun completes by replay without new version.
	writeFile(t, src, original)
	code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("restored apply failed: %d %s %s", code, errOut, out)
	}
	res = legacyalbum.ApplyResult{}
	_ = json.Unmarshal([]byte(out), &res)
	if !res.Complete || res.Created != 0 || res.Reused+res.Replayed != 1 {
		t.Fatalf("restored rerun not idempotent: %+v", res)
	}

	// Same bytes, changed summary: R07 same key must reject as key_conflict.
	writeFile(t, filepath.Join(assets, "manifest.json"), manifestBytes(t, []map[string]any{
		{"id": "a", "rel_path": "home/day/a.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "activity": "她改了口述摘要。"},
	}, nil))
	code, out, _ = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 2 {
		t.Fatalf("metadata change should conflict exit 2, got %d: %s", code, out)
	}
	res = legacyalbum.ApplyResult{}
	_ = json.Unmarshal([]byte(out), &res)
	if res.Complete || res.Conflicts != 1 || res.Created != 0 || !strings.Contains(out, "key_conflict") {
		t.Fatalf("metadata change not rejected: %+v out=%s", res, out)
	}
	all = searchAll(t, client, albumID)
	if len(all) != 1 || all[0].VisualSummary != "她在书桌旁。" || all[0].VersionID != firstVersion {
		t.Fatalf("metadata conflict overwrote stored summary: %+v", all)
	}
}

func TestInterruptedResumeStaleLockAndConcurrency(t *testing.T) {
	root := t.TempDir()
	assets := filepath.Join(root, "assets")
	var items []map[string]any
	for i := 0; i < 6; i++ {
		rel := fmt.Sprintf("home/day/img%d.png", i)
		writeFile(t, filepath.Join(assets, rel), makePNG(60+byte(i)))
		items = append(items, map[string]any{
			"id": fmt.Sprintf("img%d", i), "rel_path": rel, "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "activity": fmt.Sprintf("她在书桌旁第%d张。", i),
		})
	}
	writeFile(t, filepath.Join(assets, "manifest.json"), manifestBytes(t, items, nil))
	e := startEnv(t, map[string]string{"dafeyu": assets})

	code, out, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("initial apply failed: %d %s %s", code, errOut, out)
	}
	var first legacyalbum.ApplyResult
	_ = json.Unmarshal([]byte(out), &first)
	st := e.loadState("dafeyu")
	versions := map[string]string{}
	for id, rec := range st.Items {
		versions[id] = rec.VersionID
	}
	if len(versions) != 6 {
		t.Fatalf("expected 6 imported state items: %d", len(versions))
	}

	// Simulate a crash after target creation and partial imports: state target
	// survives but item receipts are missing. Receipts in Core must recover.
	st.Items = map[string]legacyalbum.StateItem{}
	raw, _ := json.Marshal(st)
	writeFile(t, e.statePath("dafeyu"), raw)
	code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("resume after crash failed: %d %s %s", code, errOut, out)
	}
	var resumed legacyalbum.ApplyResult
	_ = json.Unmarshal([]byte(out), &resumed)
	if !resumed.Complete || resumed.Created != 0 || resumed.Replayed != 6 || resumed.Target.AlbumID != first.Target.AlbumID {
		t.Fatalf("resume should replay all items without new versions: %+v", resumed)
	}
	st = e.loadState("dafeyu")
	for id, rec := range st.Items {
		if rec.VersionID != versions[id] {
			t.Fatalf("resume changed version %s: %s != %s", id, rec.VersionID, versions[id])
		}
	}

	// Stale lock from a dead PID is reclaimed.
	writeFile(t, filepath.Join(e.dataDir, "legacy-album-upgrade.lock"), []byte(`{"pid":99999999,"created_at":"2026-12-17T00:00:00Z"}`))
	code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("stale lock should be reclaimed: %d %s %s", code, errOut, out)
	}
	// Live lock blocks a second start before any writes.
	heldLock, lerr := legacyalbum.AcquireLockForDataDir(e.dataDir)
	if lerr != nil {
		t.Fatalf("AcquireLockForDataDir: %v", lerr)
	}
	countsBefore := e.dbCounts()
	code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	heldLock.Release()
	if code != 1 || !strings.Contains(errOut, "another legacy album upgrade is running") {
		t.Fatalf("live lock should refuse: code=%d stderr=%s", code, errOut)
	}
	if got := e.dbCounts(); got["characters"] != countsBefore["characters"] || got["assets"] != countsBefore["assets"] {
		t.Fatalf("blocked apply wrote rows: before=%v after=%v", countsBefore, got)
	}

	// Two concurrent starts: at most one performs the imports; the other is
	// refused or replays, never duplicating assets.
	var wg sync.WaitGroup
	type runRes struct {
		code int
		out  string
	}
	results := make([]runRes, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			var o, eo bytes.Buffer
			c := legacyalbum.Run(context.Background(), []string{"apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json"}, &o, &eo)
			results[idx] = runRes{code: c, out: o.String()}
		}(i)
	}
	wg.Wait()
	totalCreated := 0
	successes := 0
	for _, rr := range results {
		if rr.code == 0 {
			successes++
			var r legacyalbum.ApplyResult
			if err := json.Unmarshal([]byte(rr.out), &r); err == nil {
				totalCreated += r.Created
			}
		}
	}
	if successes == 0 || totalCreated != 0 {
		t.Fatalf("concurrent rerun after completion must not create assets: results=%+v totalCreated=%d", results, totalCreated)
	}
	client := e.client()
	all := searchAll(t, client, first.Target.AlbumID)
	if len(all) != 6 {
		t.Fatalf("concurrent rerun duplicated assets: %d", len(all))
	}
}

func TestVerifyDetectsNewManifestEntry(t *testing.T) {
	root := t.TempDir()
	assets := filepath.Join(root, "assets")
	writeFile(t, filepath.Join(assets, "home/day/a.png"), makePNG(71))
	writeFile(t, filepath.Join(assets, "manifest.json"), manifestBytes(t, []map[string]any{
		{"id": "a", "rel_path": "home/day/a.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "activity": "她在书桌旁。"},
	}, nil))
	e := startEnv(t, map[string]string{"dafeyu": assets})
	code, out, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("apply failed: %d %s %s", code, errOut, out)
	}
	writeFile(t, filepath.Join(assets, "home/day/b.png"), makePNG(72))
	writeFile(t, filepath.Join(assets, "manifest.json"), manifestBytes(t, []map[string]any{
		{"id": "a", "rel_path": "home/day/a.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "activity": "她在书桌旁。"},
		{"id": "b", "rel_path": "home/day/b.png", "media_type": "image", "scene_tag": "sofa", "room": "home", "time_slot": "day", "activity": "她靠在沙发上。"},
	}, nil))
	code, out, _ = runCLI(t, "verify", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--json")
	if code != 1 {
		t.Fatalf("verify must detect un-imported manifest entry, got code=%d out=%s", code, out)
	}
	var ver legacyalbum.VerifyResult
	_ = json.Unmarshal([]byte(out), &ver)
	if ver.OK || !strings.Contains(out, "missing_import_record:b") {
		t.Fatalf("unexpected verify result: %+v", ver)
	}
	code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("incremental apply failed: %d %s %s", code, errOut, out)
	}
	var res legacyalbum.ApplyResult
	_ = json.Unmarshal([]byte(out), &res)
	if res.Created != 1 || res.Replayed != 1 || !res.Complete {
		t.Fatalf("incremental apply should add only b: %+v", res)
	}
}

var _ = http.MethodGet
