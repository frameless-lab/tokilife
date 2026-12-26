package server

// V1.2 slice 1 HTTP tests: the six V2 routes exercised through the real
// server assembly (routes + middleware + identity + SQLite persistence).
// Uses temporary directories, in-memory credentials and isolated config only.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
)

type v2TestEnv struct {
	t       *testing.T
	ts      *httptest.Server
	srv     *CoreServer
	dataDir string
}

const (
	tokLegacyOwnerA = "tok-owner-a"
	tokLegacyOwnerB = "tok-owner-b"
	spaceA          = "space-a"
	spaceB          = "space-b"
	tokManagerA     = "tok-manager-a"
	tokManagerB     = "tok-manager-b"
	tokOwnerA       = tokManagerA // explicit V2 manager credential for space-a
	tokOwnerB       = tokManagerB // explicit V2 manager credential for space-b
	tokHost         = "tok-host-dsh"
	tokHost2        = "tok-host-dsh-2"
)

func spaceForManager(token string) string {
	if token == tokManagerB {
		return spaceB
	}
	return spaceA
}

func io2Copy(rc io.ReadCloser) (int64, error) {
	defer rc.Close()
	return io.Copy(io.Discard, rc)
}

func io2ReadAll(resp *http.Response) ([]byte, error) {
	return io.ReadAll(resp.Body)
}

func setupV2Env(t *testing.T) *v2TestEnv {
	t.Helper()
	root := t.TempDir()
	assetsDir := filepath.Join(root, "assets")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(filepath.Join(assetsDir, "home", "day"), 0o755); err != nil {
		t.Fatal(err)
	}
	writePNGFile(t, filepath.Join(assetsDir, "home", "day", "coat", "sofa.png"))
	manifest := `{"version":"1.0","items":[{"id":"day_sofa","character_id":"dafeyu","rel_path":"home/day/coat/sofa.png","media_type":"image","room":"home","time_slot":"day","outfit":"coat","scene_tag":"sofa","activity":"沙发休息"}]}`
	if err := os.WriteFile(filepath.Join(assetsDir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(root, "core_service.json")
	cfgJSON := `{
		"data_dir": "./data",
		"media_signing_key_env": "TEST_CORE_SIGN_KEY",
		"characters": {
			"dafeyu": {
				"assets_dir": "./assets",
				"timezone": "Asia/Shanghai",
				"cooldown_minutes": 0,
				"photo_limit": 3
			}
		},
		"owners": {
			"owner-a": {"token_env": "TEST_OWNER_A_TOKEN", "character_ids": ["dafeyu"]},
			"owner-b": {"token_env": "TEST_OWNER_B_TOKEN", "character_ids": ["dafeyu"]}
		},
		"v2_managers": {
			"mgr-a": {"token_env": "TEST_V2_MANAGER_A_TOKEN", "space_id": "space-a"},
			"mgr-b": {"token_env": "TEST_V2_MANAGER_B_TOKEN", "space_id": "space-b"}
		},
		"v2_hosts": {
			"dsh-test":   {"token_env": "TEST_V2_HOST_TOKEN", "subject_env": "TEST_V2_HOST_SUBJECT"},
			"dsh-test-2": {"token_env": "TEST_V2_HOST_TOKEN_2", "subject_env": "TEST_V2_HOST_SUBJECT_2"}
		}
	}`
	if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("ARK_API_KEY", "")
	t.Setenv("TEST_CORE_SIGN_KEY", strings.Repeat("2b", 32))
	t.Setenv("TEST_OWNER_A_TOKEN", tokLegacyOwnerA)
	t.Setenv("TEST_OWNER_B_TOKEN", tokLegacyOwnerB)
	t.Setenv("TEST_V2_MANAGER_A_TOKEN", tokManagerA)
	t.Setenv("TEST_V2_MANAGER_B_TOKEN", tokManagerB)
	t.Setenv("TEST_V2_HOST_TOKEN", tokHost)
	t.Setenv("TEST_V2_HOST_SUBJECT", "account-1001")
	t.Setenv("TEST_V2_HOST_TOKEN_2", tokHost2)
	t.Setenv("TEST_V2_HOST_SUBJECT_2", "account-2002")

	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config load: %v", err)
	}
	srv, err := New(cfg, Options{SettingsPath: filepath.Join(dataDir, ".local_settings.json")})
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
	return &v2TestEnv{t: t, ts: ts, srv: srv, dataDir: dataDir}
}

func (e *v2TestEnv) albumRequest(method, path, token, idemKey string, body any) *http.Request {
	e.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			e.t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, e.ts.URL+path, bytes.NewReader(buf.Bytes()))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	return req
}

func (e *v2TestEnv) doReq(req *http.Request) (*http.Response, map[string]any) {
	e.t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var out map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			e.t.Fatalf("decode %s %s: %v (%s)", req.Method, req.URL.Path, err, string(raw))
		}
	}
	return resp, out
}

func (e *v2TestEnv) do(method, path, token, idemKey string, body any) (*http.Response, map[string]any) {
	e.t.Helper()
	return e.doReq(e.albumRequest(method, path, token, idemKey, body))
}
func (e *v2TestEnv) data(resp *http.Response, out map[string]any) map[string]any {
	e.t.Helper()
	if resp.StatusCode >= 400 {
		e.t.Fatalf("expected success, got %d: %v", resp.StatusCode, out)
	}
	d, ok := out["data"].(map[string]any)
	if !ok {
		e.t.Fatalf("missing data envelope: %v", out)
	}
	return d
}

func errCode(out map[string]any) string {
	e, ok := out["error"].(map[string]any)
	if !ok {
		return ""
	}
	c, _ := e["code"].(string)
	return c
}

func errField(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	if e == nil {
		return ""
	}
	f, _ := e["field"].(string)
	return f
}

func v2TestAlbumBody(mode, tz, name string, sharingEnabled bool) map[string]any {
	return map[string]any{
		"mode": mode, "timezone": tz, "name": name,
		"sharing": map[string]any{
			"enabled": sharingEnabled, "daily_limit": 2, "daily_window_minutes": 35,
			"try_on_limit": 3, "try_on_window_minutes": 120,
		},
		"generation": map[string]any{
			"agent_enabled": false, "preset": "conservative",
			"max_daily_count": 2, "min_interval_minutes": 120, "max_daily_units": 10000,
		},
	}
}

func (e *v2TestEnv) createAlbumCID(token, idemKey, name string) (cid, albumID string) {
	e.t.Helper()
	resp, out := e.do("POST", "/v2/characters", token, idemKey, map[string]any{"display_name": name})
	cid = e.data(resp, out)["character_id"].(string)
	req := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", token, idemKey+"-album", v2TestAlbumBody("standalone", "Asia/Shanghai", "", true))
	req.Header.Set("If-None-Match", "*")
	resp2, out2 := e.doReq(req)
	albumID = e.data(resp2, out2)["album_id"].(string)
	return cid, albumID
}

// requestProofFor issues R05 for a concrete intent and (for link) target space.
func (e *v2TestEnv) requestProofFor(token, idemKey, intent, targetSpace string) (string, string) {
	e.t.Helper()
	body := map[string]any{"intent": intent}
	if targetSpace != "" {
		body["target_space_id"] = targetSpace
	}
	resp, out := e.do("POST", "/v2/me/binding-proofs", token, idemKey, body)
	if resp.StatusCode != 201 {
		e.t.Fatalf("R05 status = %d: %v", resp.StatusCode, out)
	}
	d := e.data(resp, out)
	proof, _ := d["proof"].(string)
	bindingID, _ := d["binding_id"].(string)
	if proof == "" || bindingID == "" {
		e.t.Fatalf("R05 incomplete: %v", d)
	}
	return bindingID, proof
}

// bindHostVia runs R05 link then R06 link as an explicit manager.
func (e *v2TestEnv) bindHostVia(adminToken, idemKey string, grants []map[string]any) (bindingID, proof string) {
	e.t.Helper()
	bindingID, proof = e.requestProofFor(tokHost, idemKey+"-proof", "link", spaceForManager(adminToken))
	body := map[string]any{"proof": proof, "mode": "link", "grants": grants}
	req := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, adminToken, idemKey, body)
	req.Header.Set("If-None-Match", "*")
	resp2, out2 := e.doReq(req)
	if resp2.StatusCode != 201 {
		e.t.Fatalf("R06 link status = %d: %v", resp2.StatusCode, out2)
	}
	return bindingID, proof
}

func TestV2R02CreateCharacter(t *testing.T) {
	e := setupV2Env(t)

	resp, out := e.do("POST", "/v2/characters", tokOwnerA, "k1", map[string]any{"display_name": "  小蓝  "})
	if resp.StatusCode != 201 {
		t.Fatalf("create character status = %d: %v", resp.StatusCode, out)
	}
	cid := e.data(resp, out)["character_id"].(string)
	if cid == "" || e.data(resp, out)["display_name"] != "小蓝" {
		t.Fatalf("trimmed character response: %v", out)
	}

	// Duplicate names are allowed and produce different stable ids.
	resp2, out2 := e.do("POST", "/v2/characters", tokOwnerA, "k2", map[string]any{"display_name": "小蓝"})
	cid2 := e.data(resp2, out2)["character_id"].(string)
	if cid2 == "" || cid2 == cid {
		t.Fatal("two creations must produce distinct ids")
	}

	// Blank names are rejected with 422; unknown fields too.
	resp3, out3 := e.do("POST", "/v2/characters", tokOwnerA, "k3", map[string]any{"display_name": "   "})
	if resp3.StatusCode != 422 || errCode(out3) != "invalid_argument" {
		t.Fatalf("blank name: %d %v", resp3.StatusCode, out3)
	}
	resp3b, out3b := e.do("POST", "/v2/characters", tokOwnerA, "k3b", map[string]any{"display_name": "x", "auto_create_album": true})
	if resp3b.StatusCode != 422 {
		t.Fatalf("unknown field accepted: %d %v", resp3b.StatusCode, out3b)
	}

	// Same key + same input replays the original decision, no second character.
	resp4, out4 := e.do("POST", "/v2/characters", tokOwnerA, "k1", map[string]any{"display_name": "小蓝"})
	if resp4.StatusCode != 201 || resp4.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("replay status = %d header=%q", resp4.StatusCode, resp4.Header.Get("Idempotency-Replayed"))
	}
	if got := e.data(resp4, out4)["character_id"]; got != cid {
		t.Fatalf("replay character_id = %v, want %v", got, cid)
	}
	// Same key with different input (even after trimming) is 409.
	resp5, out5 := e.do("POST", "/v2/characters", tokOwnerA, "k1", map[string]any{"display_name": "小白"})
	if resp5.StatusCode != 409 || errCode(out5) != "key_conflict" {
		t.Fatalf("same key different input: %d %v", resp5.StatusCode, out5)
	}

	// Different principals with the same key are isolated.
	resp6, out6 := e.do("POST", "/v2/characters", tokOwnerB, "k1", map[string]any{"display_name": "小白"})
	if resp6.StatusCode != 201 || e.data(resp6, out6)["character_id"] == cid {
		t.Fatalf("cross-principal same key: %d %v", resp6.StatusCode, out6)
	}

	// No album/grants/bindings were created as a side effect.
	resp7, out7 := e.do("GET", "/v2/me", tokOwnerA, "", nil)
	d7 := e.data(resp7, out7)
	if len(d7["bindings"].([]any)) != 0 || len(d7["characters"].([]any)) != 2 {
		t.Fatalf("side effects after character creation: %v", d7)
	}
	resp7b, out7b := e.do("GET", "/v2/characters/"+cid+"/album", tokOwnerA, "", nil)
	if resp7b.StatusCode != 404 || errCode(out7b) != "album_not_created" {
		t.Fatalf("creation auto-created album: %d %v", resp7b.StatusCode, out7b)
	}

	// Missing Idempotency-Key is 400; hosts may not create characters.
	resp8, _ := e.do("POST", "/v2/characters", tokOwnerA, "", map[string]any{"display_name": "小蓝"})
	if resp8.StatusCode != 400 {
		t.Fatalf("missing idempotency key: %d", resp8.StatusCode)
	}
	resp9, out9 := e.do("POST", "/v2/characters", tokHost, "k9", map[string]any{"display_name": "小蓝"})
	if resp9.StatusCode != 403 || errCode(out9) != "forbidden" {
		t.Fatalf("host creating character: %d %v", resp9.StatusCode, out9)
	}

	// Wrong space cannot see owner-a characters.
	resp10, out10 := e.do("GET", "/v2/me", tokOwnerB, "", nil)
	for _, item := range e.data(resp10, out10)["characters"].([]any) {
		if item.(map[string]any)["character_id"] == cid {
			t.Fatal("owner-b must not see owner-a characters")
		}
	}
}
func TestV2R03AlbumLifecycle(t *testing.T) {
	e := setupV2Env(t)
	resp, out := e.do("POST", "/v2/characters", tokOwnerA, "ka", map[string]any{"display_name": "小蓝"})
	cid := e.data(resp, out)["character_id"].(string)

	// Missing precondition 428.
	resp1, out1 := e.do("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, "kb", v2TestAlbumBody("standalone", "Asia/Shanghai", "日常相册", true))
	if resp1.StatusCode != 428 || errCode(out1) != "precondition_required" {
		t.Fatalf("first create without precondition: %d %v", resp1.StatusCode, out1)
	}

	// First creation 201 + ETag 1 + default policy visible.
	req2 := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, "kb", v2TestAlbumBody("standalone", "Asia/Shanghai", "日常相册", true))
	req2.Header.Set("If-None-Match", "*")
	resp2, out2 := e.doReq(req2)
	if resp2.StatusCode != 201 || resp2.Header.Get("ETag") != `"1"` {
		t.Fatalf("first create status = %d etag=%q: %v", resp2.StatusCode, resp2.Header.Get("ETag"), out2)
	}
	d2 := e.data(resp2, out2)
	albumID := d2["album_id"].(string)
	if albumID == "" || d2["character_id"] != cid {
		t.Fatalf("creation response: %v", d2)
	}
	if _, ok := d2["presets"]; !ok {
		t.Fatal("config view must include presets")
	}

	// Same key + same body replays the original reference.
	req3 := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, "kb", v2TestAlbumBody("standalone", "Asia/Shanghai", "日常相册", true))
	req3.Header.Set("If-None-Match", "*")
	resp3, out3 := e.doReq(req3)
	if resp3.StatusCode != 201 || e.data(resp3, out3)["album_id"] != albumID || resp3.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("replay create: %d %v", resp3.StatusCode, out3)
	}
	// Same key with different body is 409 key_conflict.
	req3b := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, "kb", v2TestAlbumBody("standalone", "Asia/Shanghai", "日常相册", false))
	req3b.Header.Set("If-None-Match", "*")
	resp3b, out3b := e.doReq(req3b)
	if resp3b.StatusCode != 409 || errCode(out3b) != "key_conflict" {
		t.Fatalf("same key different body: %d %v", resp3b.StatusCode, out3b)
	}

	// A different key racing the first creation returns 412, never a second album.
	req4 := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, "kc", v2TestAlbumBody("standalone", "Asia/Shanghai", "日常相册", true))
	req4.Header.Set("If-None-Match", "*")
	resp4, out4 := e.doReq(req4)
	if resp4.StatusCode != 412 || errCode(out4) != "album_exists" {
		t.Fatalf("second create with new key: %d %v", resp4.StatusCode, out4)
	}

	// Full policy replacement 200, ETag 2, album id unchanged; standard preset expands.
	updateBody := v2TestAlbumBody("standalone", "Asia/Shanghai", "日常相册", false)
	updateBody["sharing"].(map[string]any)["daily_limit"] = 5
	updateBody["generation"] = map[string]any{"agent_enabled": false, "preset": "standard", "max_daily_count": 9}
	req5 := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, "kd", updateBody)
	req5.Header.Set("If-Match", `"1"`)
	resp5, out5 := e.doReq(req5)
	if resp5.StatusCode != 200 || resp5.Header.Get("ETag") != `"2"` {
		t.Fatalf("policy update status = %d etag=%q: %v", resp5.StatusCode, resp5.Header.Get("ETag"), out5)
	}
	d5 := e.data(resp5, out5)
	if d5["album_id"] != albumID {
		t.Fatal("album id must not change on policy update")
	}
	sharingCfg := d5["configured"].(map[string]any)["sharing"].(map[string]any)
	if sharingCfg["enabled"] != false || sharingCfg["daily_limit"] != float64(5) {
		t.Fatalf("sharing after replacement: %v", sharingCfg)
	}
	genCfg := d5["configured"].(map[string]any)["generation"].(map[string]any)
	if genCfg["preset"] != "standard" || genCfg["max_daily_count"] != float64(5) ||
		genCfg["min_interval_minutes"] != float64(60) || genCfg["max_daily_units"] != float64(20000) {
		t.Fatalf("standard preset not expanded: %v", genCfg)
	}

	// Mixed update touching immutable mode + sharing toggle: entire request rejected.
	mixed := v2TestAlbumBody("upstream", "Asia/Shanghai", "日常相册", true)
	req6 := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, "ke", mixed)
	req6.Header.Set("If-Match", `"2"`)
	resp6, out6 := e.doReq(req6)
	if resp6.StatusCode != 409 || errCode(out6) != "immutable_field" || errField(out6) != "mode" {
		t.Fatalf("mixed update: %d %v", resp6.StatusCode, out6)
	}
	resp6b, out6b := e.do("GET", "/v2/characters/"+cid+"/album", tokOwnerA, "", nil)
	d6b := e.data(resp6b, out6b)
	if d6b["revision"] != float64(2) ||
		d6b["configured"].(map[string]any)["sharing"].(map[string]any)["enabled"] != false ||
		d6b["mode"] != "standalone" || d6b["timezone"] != "Asia/Shanghai" {
		t.Fatalf("rejected mixed update changed state: %v", d6b)
	}

	// Other immutable fields and stale revisions.
	req7 := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, "kf", v2TestAlbumBody("standalone", "UTC", "日常相册", true))
	req7.Header.Set("If-Match", `"2"`)
	resp7, out7 := e.doReq(req7)
	if resp7.StatusCode != 409 || errField(out7) != "timezone" {
		t.Fatalf("timezone change: %d %v", resp7.StatusCode, out7)
	}
	rename := v2TestAlbumBody("standalone", "Asia/Shanghai", "新名字", true)
	req7b := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, "kf2", rename)
	req7b.Header.Set("If-Match", `"2"`)
	resp7b, out7b := e.doReq(req7b)
	if resp7b.StatusCode != 409 || errField(out7b) != "name" {
		t.Fatalf("name change: %d %v", resp7b.StatusCode, out7b)
	}
	req8 := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, "kg", v2TestAlbumBody("standalone", "Asia/Shanghai", "日常相册", true))
	req8.Header.Set("If-Match", `"1"`)
	resp8, out8 := e.doReq(req8)
	if resp8.StatusCode != 412 || errCode(out8) != "revision_conflict" {
		t.Fatalf("stale If-Match: %d %v", resp8.StatusCode, out8)
	}

	// Cross-space access is 404.
	resp11, out11 := e.do("PUT", "/v2/characters/"+cid+"/album", tokOwnerB, "kj", v2TestAlbumBody("standalone", "UTC", "", true))
	if resp11.StatusCode != 404 {
		t.Fatalf("cross-space album update: %d %v", resp11.StatusCode, out11)
	}
}
func cloneBody(t *testing.T, in map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func rawDo(req *http.Request) (int, string) {
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestV2R03InvalidValuesAndConsent(t *testing.T) {
	e := setupV2Env(t)
	resp, out := e.do("POST", "/v2/characters", tokOwnerA, "ka", map[string]any{"display_name": "小蓝"})
	cid := e.data(resp, out)["character_id"].(string)
	req := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, "kb", v2TestAlbumBody("standalone", "Asia/Shanghai", "", true))
	req.Header.Set("If-None-Match", "*")
	if r, o := e.doReq(req); r.StatusCode != 201 {
		t.Fatalf("create: %d %v", r.StatusCode, o)
	}

	updateWith := func(key string, mutate func(map[string]any)) (*http.Response, map[string]any) {
		body := cloneBody(t, v2TestAlbumBody("standalone", "Asia/Shanghai", "", true))
		mutate(body)
		req := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, key, body)
		req.Header.Set("If-Match", `"1"`)
		return e.doReq(req)
	}
	cases := []struct {
		name   string
		mutate func(map[string]any)
		field  string
	}{
		{"bad mode", func(b map[string]any) { b["mode"] = "bogus" }, "mode"},
		{"bad timezone", func(b map[string]any) { b["timezone"] = "Mars/Olympus" }, "timezone"},
		{"zero daily limit", func(b map[string]any) { b["sharing"].(map[string]any)["daily_limit"] = 0 }, "sharing.daily_limit"},
		{"daily limit too high", func(b map[string]any) { b["sharing"].(map[string]any)["daily_limit"] = 101 }, "sharing.daily_limit"},
		{"zero daily window", func(b map[string]any) { b["sharing"].(map[string]any)["daily_window_minutes"] = 0 }, "sharing.daily_window_minutes"},
		{"daily window too high", func(b map[string]any) { b["sharing"].(map[string]any)["daily_window_minutes"] = 1441 }, "sharing.daily_window_minutes"},
		{"bad preset", func(b map[string]any) { b["generation"].(map[string]any)["preset"] = "wild" }, "generation.preset"},
		{"custom missing units", func(b map[string]any) {
			g := b["generation"].(map[string]any)
			g["preset"] = "custom"
			delete(g, "max_daily_units")
		}, "generation.max_daily_units"},
		{"missing consent to enable", func(b map[string]any) {
			b["generation"].(map[string]any)["agent_enabled"] = true
		}, "generation.consent"},
		{"count out of range", func(b map[string]any) { b["generation"].(map[string]any)["max_daily_count"] = 51 }, "generation.max_daily_count"},
	}
	for _, tc := range cases {
		r, o := updateWith("inv-"+tc.name, tc.mutate)
		if r.StatusCode != 422 || errField(o) != tc.field {
			t.Fatalf("%s: %d field=%q %v", tc.name, r.StatusCode, errField(o), o)
		}
	}
	// Rejected attempts left revision untouched.
	r, o := e.do("GET", "/v2/characters/"+cid+"/album", tokOwnerA, "", nil)
	if e.data(r, o)["revision"] != float64(1) {
		t.Fatal("invalid updates bumped revision")
	}
	// Enabling generation with explicit consent succeeds and stores consent metadata.
	e.srv.v2.setGenChannel("test-gen", newMockGenChannel("test-gen"))
	r2, o2 := updateWith("consent-ok", func(b map[string]any) {
		g := b["generation"].(map[string]any)
		g["agent_enabled"] = true
		g["provider_profile_id"] = "test-gen"
		g["consent"] = map[string]any{"accepted": true, "notice_version": "v1", "reference_scope": "chat"}
	})
	if r2.StatusCode != 200 {
		t.Fatalf("consent enable: %d %v", r2.StatusCode, o2)
	}
	gen := e.data(r2, o2)["configured"].(map[string]any)["generation"].(map[string]any)
	if gen["agent_enabled"] != true {
		t.Fatalf("agent_enabled not stored: %v", gen)
	}
	consent, _ := gen["consent"].(map[string]any)
	if consent == nil || consent["notice_version"] != "v1" {
		t.Fatalf("consent metadata missing: %v", gen)
	}
	// Toggling sharing must not renew consent, even when the channel is offline.
	e.srv.v2.deleteGenChannel("test-gen")
	delete(gen, "consent")
	path := "/v2/characters/" + cid + "/album"
	body := map[string]any{"sharing": map[string]any{"enabled": false}, "generation": gen}
	req = e.albumRequest("PUT", path, tokOwnerA, "pause-share", body)
	req.Header.Set("If-Match", r2.Header.Get("ETag"))
	r3, o3 := e.doReq(req)
	if r3.StatusCode != 200 {
		t.Fatalf("pause sharing: %d %v", r3.StatusCode, o3)
	}
	cfg := e.data(r3, o3)["configured"].(map[string]any)
	saved := cfg["generation"].(map[string]any)
	if cfg["sharing"].(map[string]any)["enabled"] != false || saved["agent_enabled"] != true ||
		saved["consent"].(map[string]any)["notice_version"] != "v1" {
		t.Fatalf("policy drift: %v", cfg)
	}
	gen["preset"] = "frequent"
	req = e.albumRequest("PUT", path, tokOwnerA, "raise-without-consent", body)
	req.Header.Set("If-Match", r3.Header.Get("ETag"))
	if r4, o4 := e.doReq(req); r4.StatusCode != 422 {
		t.Fatalf("changed generation without consent: %d %v", r4.StatusCode, o4)
	}
}

func TestV2R03SharingDefaultsAndBounds(t *testing.T) {
	e := setupV2Env(t)
	resp, out := e.do("POST", "/v2/characters", tokOwnerA, "sd", map[string]any{"display_name": "默认分享"})
	cid := e.data(resp, out)["character_id"].(string)
	path := "/v2/characters/" + cid + "/album"

	// Creating an album without explicit sharing fields uses the daily-chat defaults.
	req := e.albumRequest("PUT", path, tokOwnerA, "sd-create", map[string]any{
		"mode": "standalone", "timezone": "Asia/Shanghai",
	})
	req.Header.Set("If-None-Match", "*")
	r, o := e.doReq(req)
	if r.StatusCode != 201 {
		t.Fatalf("create album defaults: %d %v", r.StatusCode, o)
	}
	sharing := e.data(r, o)["configured"].(map[string]any)["sharing"].(map[string]any)
	if sharing["daily_limit"] != float64(12) || sharing["daily_window_minutes"] != float64(60) {
		t.Fatalf("default sharing window = %v, want 12/60", sharing)
	}

	// R04 usage reports the same configured window for the day.
	r2, o2 := e.do("GET", path+"?day=2026-12-16", tokOwnerA, "", nil)
	daily := e.data(r2, o2)["usage"].(map[string]any)["share_windows"].(map[string]any)["daily"].(map[string]any)
	if daily["limit"] != float64(12) || daily["window_minutes"] != float64(60) {
		t.Fatalf("usage daily window = %v, want limit 12 window 60", daily)
	}

	// The configurable ceiling is inclusive, then values above it are rejected.
	updateSharing := func(key, etag string, limit, window int) (*http.Response, map[string]any) {
		body := map[string]any{"sharing": map[string]any{
			"enabled": true, "daily_limit": limit, "daily_window_minutes": window,
		}}
		req := e.albumRequest("PUT", path, tokOwnerA, key, body)
		req.Header.Set("If-Match", etag)
		return e.doReq(req)
	}
	r3, o3 := updateSharing("sd-max", `"1"`, 100, 1440)
	if r3.StatusCode != 200 {
		t.Fatalf("sharing at hard ceiling: %d %v", r3.StatusCode, o3)
	}
	got3 := e.data(r3, o3)["configured"].(map[string]any)["sharing"].(map[string]any)
	if got3["daily_limit"] != float64(100) || got3["daily_window_minutes"] != float64(1440) {
		t.Fatalf("stored ceiling values = %v", got3)
	}
	r4, o4 := updateSharing("sd-preset", `"2"`, 30, 60)
	if r4.StatusCode != 200 {
		t.Fatalf("sharing preset values: %d %v", r4.StatusCode, o4)
	}
	if got4 := e.data(r4, o4)["configured"].(map[string]any)["sharing"].(map[string]any); got4["daily_limit"] != float64(30) || got4["daily_window_minutes"] != float64(60) {
		t.Fatalf("stored preset values = %v", got4)
	}
	for _, tc := range []struct {
		name, field string
		limit, win  int
	}{
		{"limit over ceiling", "sharing.daily_limit", 101, 60},
		{"window over ceiling", "sharing.daily_window_minutes", 30, 1441},
	} {
		r5, o5 := updateSharing("sd-invalid-"+tc.name, `"3"`, tc.limit, tc.win)
		if r5.StatusCode != 422 || errCode(o5) != "invalid_argument" || errField(o5) != tc.field {
			t.Fatalf("%s: %d field=%q %v", tc.name, r5.StatusCode, errField(o5), o5)
		}
	}
	r6, o6 := e.do("GET", path, tokOwnerA, "", nil)
	if e.data(r6, o6)["revision"] != float64(3) {
		t.Fatalf("rejected bounds changed revision: %v", e.data(r6, o6)["revision"])
	}
	r7, o7 := updateSharing("sd-existing", `"3"`, 2, 35)
	if r7.StatusCode != 200 {
		t.Fatal(o7)
	}
	r8, o8 := e.do("GET", path+"?day=2026-12-16", tokOwnerA, "", nil)
	saved := e.data(r8, o8)
	sh := saved["configured"].(map[string]any)["sharing"].(map[string]any)
	win := saved["usage"].(map[string]any)["share_windows"].(map[string]any)["daily"].(map[string]any)
	if sh["daily_limit"] != float64(2) || sh["daily_window_minutes"] != float64(35) || win["limit"] != float64(2) || win["window_minutes"] != float64(35) {
		t.Fatalf("saved window mismatch: %v %v", sh, win)
	}
}

func TestV2R03ConcurrentCreateAndUpdate(t *testing.T) {
	e := setupV2Env(t)
	resp, out := e.do("POST", "/v2/characters", tokOwnerA, "cc", map[string]any{"display_name": "并发创建"})
	cid := e.data(resp, out)["character_id"].(string)

	// Different keys racing the first album creation: exactly one 201.
	var wg sync.WaitGroup
	statuses := make([]int, 4)
	bodies := make([]string, 4)
	for i := 0; i < 4; i++ {
		req := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, fmt.Sprintf("cc-key-%d", i),
			v2TestAlbumBody("standalone", "Asia/Shanghai", "", true))
		req.Header.Set("If-None-Match", "*")
		wg.Add(1)
		go func(idx int, r *http.Request) {
			defer wg.Done()
			statuses[idx], bodies[idx] = rawDo(r)
		}(i, req)
	}
	wg.Wait()
	created := 0
	for i, st := range statuses {
		if st == 201 {
			created++
		} else if st != 412 {
			t.Fatalf("racing create %d status = %d body=%s, want 201/412", i, st, bodies[i])
		}
	}
	if created != 1 {
		t.Fatalf("racing creates succeeded %d times, want 1 (statuses=%v)", created, statuses)
	}

	// Two concurrent updates under the same ETag: only one wins.
	resp2, out2 := e.do("POST", "/v2/characters", tokOwnerA, "cu", map[string]any{"display_name": "并发更新"})
	cid2 := e.data(resp2, out2)["character_id"].(string)
	req := e.albumRequest("PUT", "/v2/characters/"+cid2+"/album", tokOwnerA, "cu-create",
		v2TestAlbumBody("standalone", "Asia/Shanghai", "", true))
	req.Header.Set("If-None-Match", "*")
	if r, o := e.doReq(req); r.StatusCode != 201 {
		t.Fatalf("create cid2: %d %v", r.StatusCode, o)
	}
	updStatuses := make([]int, 2)
	for i := 0; i < 2; i++ {
		body := v2TestAlbumBody("standalone", "Asia/Shanghai", "", true)
		body["sharing"].(map[string]any)["daily_limit"] = 3 + i
		req := e.albumRequest("PUT", "/v2/characters/"+cid2+"/album", tokOwnerA, fmt.Sprintf("cu-upd-%d", i), body)
		req.Header.Set("If-Match", `"1"`)
		wg.Add(1)
		go func(idx int, r *http.Request) {
			defer wg.Done()
			updStatuses[idx], _ = rawDo(r)
		}(i, req)
	}
	wg.Wait()
	wins, conflicts := 0, 0
	for _, st := range updStatuses {
		if st == 200 {
			wins++
		} else if st == 412 {
			conflicts++
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("concurrent updates statuses = %v, want one 200 and one 412", updStatuses)
	}
	r3, o3 := e.do("GET", "/v2/characters/"+cid2+"/album", tokOwnerA, "", nil)
	if e.data(r3, o3)["revision"] != float64(2) {
		t.Fatal("concurrent update applied more than once")
	}
}
func TestV2R04AlbumView(t *testing.T) {
	e := setupV2Env(t)
	resp, out := e.do("POST", "/v2/characters", tokOwnerA, "ka", map[string]any{"display_name": "小蓝"})
	cid := e.data(resp, out)["character_id"].(string)

	// Not created yet: 404 album_not_created, nothing auto-created.
	resp1, out1 := e.do("GET", "/v2/characters/"+cid+"/album", tokOwnerA, "", nil)
	if resp1.StatusCode != 404 || errCode(out1) != "album_not_created" {
		t.Fatalf("album before creation: %d %v", resp1.StatusCode, out1)
	}
	// Unbound host gets 403 binding_required.
	resp1b, out1b := e.do("GET", "/v2/characters/"+cid+"/album", tokHost, "", nil)
	if resp1b.StatusCode != 403 || errCode(out1b) != "binding_required" {
		t.Fatalf("unbound host album view: %d %v", resp1b.StatusCode, out1b)
	}

	req2 := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, "kb", v2TestAlbumBody("standalone", "Asia/Shanghai", "", true))
	req2.Header.Set("If-None-Match", "*")
	resp2, out2 := e.doReq(req2)
	albumID := e.data(resp2, out2)["album_id"].(string)

	// Admin config view: ETag, configured/effective split, presets.
	resp3, out3 := e.do("GET", "/v2/characters/"+cid+"/album", tokOwnerA, "", nil)
	d3 := e.data(resp3, out3)
	if resp3.StatusCode != 200 || resp3.Header.Get("ETag") != `"1"` || d3["album_id"] != albumID {
		t.Fatalf("config view: %d etag=%q %v", resp3.StatusCode, resp3.Header.Get("ETag"), d3)
	}
	if d3["configured"] == nil || d3["effective"] == nil || d3["blocks"] == nil || d3["presets"] == nil {
		t.Fatalf("config view missing fields: %v", d3)
	}
	if d3["configured"].(map[string]any)["generation"] == nil {
		t.Fatalf("admin view missing generation policy: %v", d3)
	}

	// Admin day usage view does not bump the policy revision.
	resp4, out4 := e.do("GET", "/v2/characters/"+cid+"/album?day=2026-12-16", tokOwnerA, "", nil)
	d4 := e.data(resp4, out4)
	usage, ok := d4["usage"].(map[string]any)
	if !ok || usage["day"] != "2026-12-16" || usage["generation_count"] != float64(0) {
		t.Fatalf("admin day view: %v", d4)
	}
	resp4b, out4b := e.do("GET", "/v2/characters/"+cid+"/album", tokOwnerA, "", nil)
	if e.data(resp4b, out4b)["revision"] != float64(1) {
		t.Fatal("usage view modified the policy revision")
	}
	resp4c, out4c := e.do("GET", "/v2/characters/"+cid+"/album?day=not-a-day", tokOwnerA, "", nil)
	if resp4c.StatusCode != 422 || errCode(out4c) != "invalid_argument" {
		t.Fatalf("invalid day: %d %v", resp4c.StatusCode, out4c)
	}

	// Bind host to this album only.
	e.bindHostVia(tokOwnerA, "bind1", []map[string]any{
		{"album_id": albumID, "scopes": `["read"]`, "is_default": true},
	})
	resp5, out5 := e.do("GET", "/v2/characters/"+cid+"/album", tokHost, "", nil)
	d5 := e.data(resp5, out5)
	if resp5.StatusCode != 200 || d5["album_id"] != albumID {
		t.Fatalf("host album view: %d %v", resp5.StatusCode, d5)
	}
	if _, hasGen := d5["configured"].(map[string]any)["generation"]; hasGen {
		t.Fatal("host view must not contain generation management data")
	}
	raw5, _ := json.Marshal(d5)
	if strings.Contains(string(raw5), "provider_profile_id") || strings.Contains(string(raw5), "secret") {
		t.Fatalf("host view leaked management/secret fields: %s", raw5)
	}
	resp5b, out5b := e.do("GET", "/v2/characters/"+cid+"/album?day=2026-12-16", tokHost, "", nil)
	if resp5b.StatusCode != 403 {
		t.Fatalf("host day view must be forbidden: %d %v", resp5b.StatusCode, out5b)
	}

	// Ungranted album of the same space is invisible to the host.
	cid2, _ := e.createAlbumCID(tokOwnerA, "other", "小白")
	resp6, out6 := e.do("GET", "/v2/characters/"+cid2+"/album", tokHost, "", nil)
	if resp6.StatusCode != 404 || errCode(out6) != "not_found" {
		t.Fatalf("ungranted album visible: %d %v", resp6.StatusCode, out6)
	}
}

func TestV2R01MeVisibilityAndFilter(t *testing.T) {
	e := setupV2Env(t)
	cidBlue, albumBlue := e.createAlbumCID(tokOwnerA, "blue", "同名")
	cidWhite, albumWhite := e.createAlbumCID(tokOwnerA, "white", "同名")
	// Same-name character in another space.
	_, albumOther := e.createAlbumCID(tokOwnerB, "other", "同名")

	resp, out := e.do("GET", "/v2/me", tokOwnerA, "", nil)
	d := e.data(resp, out)
	if len(d["characters"].([]any)) != 2 {
		t.Fatalf("admin characters count = %d, want 2", len(d["characters"].([]any)))
	}
	// character_id filter and cursor/limit pagination.
	respF, outF := e.do("GET", "/v2/me?character_id="+cidBlue, tokOwnerA, "", nil)
	dF := e.data(respF, outF)
	if len(dF["characters"].([]any)) != 1 || dF["characters"].([]any)[0].(map[string]any)["character_id"] != cidBlue {
		t.Fatalf("character filter: %v", dF)
	}
	respL, outL := e.do("GET", "/v2/me?limit=1", tokOwnerA, "", nil)
	dL := e.data(respL, outL)
	if len(dL["characters"].([]any)) != 1 || dL["next_cursor"] == "" {
		t.Fatalf("pagination: %v", dL)
	}

	bindingID, _ := e.bindHostVia(tokOwnerA, "r01-bind", []map[string]any{
		{"album_id": albumBlue, "scopes": `["read"]`, "is_default": true},
	})
	_ = cidWhite
	_ = albumWhite

	// Host R01 sees only its own grant.
	resp2, out2 := e.do("GET", "/v2/me", tokHost, "", nil)
	d2 := e.data(resp2, out2)
	chars := d2["characters"].([]any)
	if len(chars) != 1 || chars[0].(map[string]any)["album_id"] != albumBlue {
		t.Fatalf("host R01 characters: %v", d2)
	}
	ident := d2["identity"].(map[string]any)
	if ident["binding_id"] != bindingID || ident["status"] != "active" || ident["revision"] != float64(1) {
		t.Fatalf("host R01 identity: %v", ident)
	}
	albumIDs, _ := ident["album_ids"].([]any)
	if len(albumIDs) != 1 || albumIDs[0] != albumBlue {
		t.Fatalf("host R01 album_ids: %v", ident)
	}

	// Admin sees binding version + grants + revocation impact field.
	resp3, out3 := e.do("GET", "/v2/me", tokOwnerA, "", nil)
	d3 := e.data(resp3, out3)
	bindings := d3["bindings"].([]any)
	if len(bindings) != 1 {
		t.Fatalf("admin bindings: %v", d3)
	}
	b0 := bindings[0].(map[string]any)
	if b0["binding_id"] != bindingID || b0["revision"] != float64(1) || b0["pending_count"] != float64(0) {
		t.Fatalf("admin binding view: %v", b0)
	}

	// Other space cannot see any of these characters/albums/bindings.
	resp4, out4 := e.do("GET", "/v2/me", tokOwnerB, "", nil)
	d4 := e.data(resp4, out4)
	if len(d4["characters"].([]any)) != 1 || len(d4["bindings"].([]any)) != 0 {
		t.Fatalf("owner-b visibility: %v", d4)
	}
	firstB := d4["characters"].([]any)[0].(map[string]any)
	if firstB["album_id"] != albumOther {
		t.Fatalf("owner-b sees foreign album: %v", firstB)
	}
}
func TestV2R05R06BindingFlow(t *testing.T) {
	e := setupV2Env(t)
	cidBlue, albumBlue := e.createAlbumCID(tokOwnerA, "blue", "小蓝")
	cidWhite, albumWhite := e.createAlbumCID(tokOwnerA, "white", "小白")

	// Unbound host cannot enumerate; admin cannot request a host proof.
	r01, o01 := e.do("GET", "/v2/me", tokHost, "", nil)
	if r01.StatusCode != 403 || errCode(o01) != "binding_required" {
		t.Fatalf("unbound host R01: %d %v", r01.StatusCode, o01)
	}
	rp, op := e.do("POST", "/v2/me/binding-proofs", tokOwnerA, "admin-proof", nil)
	if rp.StatusCode != 403 || errCode(op) != "forbidden" {
		t.Fatalf("admin requesting proof: %d %v", rp.StatusCode, op)
	}

	bindingID, proof := e.requestProofFor(tokHost, "p1", "link", spaceA)

	// R06 creation requires If-None-Match: *.
	noPre := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, "b0", map[string]any{
		"proof": proof, "mode": "link", "grants": []map[string]any{{"album_id": albumBlue, "scopes": `["read"]`, "is_default": true}},
	})
	resp0, out0 := e.doReq(noPre)
	if resp0.StatusCode != 428 || errCode(out0) != "precondition_required" {
		t.Fatalf("binding create without precondition: %d %v", resp0.StatusCode, out0)
	}

	bindBody := map[string]any{
		"proof": proof, "mode": "link",
		"grants": []map[string]any{{"album_id": albumBlue, "scopes": `["read"]`, "is_default": true}},
	}
	req1 := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, "b1", bindBody)
	req1.Header.Set("If-None-Match", "*")
	resp1, out1 := e.doReq(req1)
	if resp1.StatusCode != 201 || resp1.Header.Get("ETag") != `"1"` {
		t.Fatalf("R06 link create: %d etag=%q %v", resp1.StatusCode, resp1.Header.Get("ETag"), out1)
	}
	if e.data(resp1, out1)["status"] != "active" {
		t.Fatalf("binding status: %v", out1)
	}

	// Host sees only its granted album (blue), not white.
	resp2, out2 := e.do("GET", "/v2/me", tokHost, "", nil)
	hostChars := e.data(resp2, out2)["characters"].([]any)
	if len(hostChars) != 1 || hostChars[0].(map[string]any)["album_id"] != albumBlue ||
		hostChars[0].(map[string]any)["display_name"] != "小蓝" {
		t.Fatalf("host R01 after link: %v", hostChars)
	}
	resp2b, out2b := e.do("GET", "/v2/characters/"+cidWhite+"/album", tokHost, "", nil)
	if resp2b.StatusCode != 404 {
		t.Fatalf("ungranted album visible: %d %v", resp2b.StatusCode, out2b)
	}
	_ = cidBlue
	_ = albumWhite

	// Admin sees both characters.
	resp3, out3 := e.do("GET", "/v2/me", tokOwnerA, "", nil)
	if len(e.data(resp3, out3)["characters"].([]any)) != 2 {
		t.Fatal("admin lost a character")
	}

	// Grant update adds white, revision 2.
	req5 := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, "b2", map[string]any{
		"grants": []map[string]any{
			{"album_id": albumBlue, "scopes": `["read"]`, "is_default": true},
			{"album_id": albumWhite, "scopes": `["read"]`},
		},
	})
	req5.Header.Set("If-Match", `"1"`)
	resp5, out5 := e.doReq(req5)
	if resp5.StatusCode != 200 || e.data(resp5, out5)["revision"] != float64(2) {
		t.Fatalf("grant update: %d %v", resp5.StatusCode, out5)
	}
	resp5b, out5b := e.do("GET", "/v2/me", tokHost, "", nil)
	if len(e.data(resp5b, out5b)["characters"].([]any)) != 2 {
		t.Fatal("host must see both albums after update")
	}

	// Host may not modify its own grant set.
	hostUpd := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokHost, "host-upd", map[string]any{
		"grants": []map[string]any{{"album_id": albumBlue, "scopes": `["read"]`}},
	})
	hostUpd.Header.Set("If-Match", `"2"`)
	respH, outH := e.doReq(hostUpd)
	if respH.StatusCode != 403 || errCode(outH) != "forbidden" {
		t.Fatalf("host self grant update: %d %v", respH.StatusCode, outH)
	}

	// Stale revision 412.
	req6 := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, "b3", map[string]any{
		"grants": []map[string]any{{"album_id": albumBlue, "scopes": `["read"]`}},
	})
	req6.Header.Set("If-Match", `"1"`)
	resp6, out6 := e.doReq(req6)
	if resp6.StatusCode != 412 || errCode(out6) != "revision_conflict" {
		t.Fatalf("stale binding revision: %d %v", resp6.StatusCode, out6)
	}

	// Single-album revoke: grant set without blue revokes only blue (revision 3).
	req7 := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, "b4", map[string]any{
		"grants": []map[string]any{{"album_id": albumWhite, "scopes": `["read"]`}},
	})
	req7.Header.Set("If-Match", `"2"`)
	resp7, out7 := e.doReq(req7)
	if resp7.StatusCode != 200 || e.data(resp7, out7)["revision"] != float64(3) {
		t.Fatalf("single-album revoke: %d %v", resp7.StatusCode, out7)
	}
	resp7b, out7b := e.do("GET", "/v2/me", tokHost, "", nil)
	hostChars2 := e.data(resp7b, out7b)["characters"].([]any)
	if len(hostChars2) != 1 || hostChars2[0].(map[string]any)["album_id"] != albumWhite {
		t.Fatalf("after single revoke host sees: %v", hostChars2)
	}

	// Cross-space link grant rejected; empty grant set grants nothing.
	bid2, proof2 := e.requestProofFor(tokHost2, "host2-proof", "link", spaceB)
	req8 := e.albumRequest("PUT", "/v2/me/bindings/"+bid2, tokOwnerB, "b5", map[string]any{
		"proof": proof2, "mode": "link",
		"grants": []map[string]any{{"album_id": albumBlue}},
	})
	req8.Header.Set("If-None-Match", "*")
	resp8, out8 := e.doReq(req8)
	if resp8.StatusCode != 422 {
		t.Fatalf("cross-space link grant: %d %v", resp8.StatusCode, out8)
	}
	// The rejected attempt must not consume the proof: retry with empty grants works.
	req8b := e.albumRequest("PUT", "/v2/me/bindings/"+bid2, tokOwnerB, "b5b", map[string]any{
		"proof": proof2, "mode": "link", "grants": []map[string]any{},
	})
	req8b.Header.Set("If-None-Match", "*")
	resp8b, out8b := e.doReq(req8b)
	if resp8b.StatusCode != 201 {
		t.Fatalf("empty-grant link binding: %d %v", resp8b.StatusCode, out8b)
	}
	resp8d, out8d := e.do("GET", "/v2/me", tokHost2, "", nil)
	if len(e.data(resp8d, out8d)["characters"].([]any)) != 0 {
		t.Fatal("empty grant set must grant nothing")
	}
	// Cross-space admin cannot modify owner-b's binding.
	xreq := e.albumRequest("PUT", "/v2/me/bindings/"+bid2, tokOwnerA, "x-upd", map[string]any{
		"grants": []map[string]any{{"album_id": albumBlue}},
	})
	xreq.Header.Set("If-Match", `"1"`)
	xresp, xout := e.doReq(xreq)
	if xresp.StatusCode != 404 {
		t.Fatalf("cross-space binding update: %d %v", xresp.StatusCode, xout)
	}
	// Cross-space grant in update is rejected is covered below with owner-b granting owner-a album.
	bUpd := e.albumRequest("PUT", "/v2/me/bindings/"+bid2, tokOwnerB, "b6", map[string]any{
		"grants": []map[string]any{{"album_id": albumBlue}},
	})
	bUpd.Header.Set("If-Match", `"1"`)
	bResp, bOut := e.doReq(bUpd)
	if bResp.StatusCode != 422 {
		t.Fatalf("cross-space grant update: %d %v", bResp.StatusCode, bOut)
	}

	// Soft revoke binding1 (revision 4).
	req9 := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, "b7", map[string]any{"status": "revoked"})
	req9.Header.Set("If-Match", `"3"`)
	resp9, out9 := e.doReq(req9)
	d9 := e.data(resp9, out9)
	if resp9.StatusCode != 200 || d9["status"] != "revoked" || d9["revoked_at"] == "" || d9["pending_count"] != float64(0) {
		t.Fatalf("soft revoke response: %d %v", resp9.StatusCode, out9)
	}
	resp10, out10 := e.do("GET", "/v2/me", tokHost, "", nil)
	if resp10.StatusCode != 403 || errCode(out10) != "binding_required" {
		t.Fatalf("revoked host R01: %d %v", resp10.StatusCode, out10)
	}
	resp10b, out10b := e.do("GET", "/v2/characters/"+cidWhite+"/album", tokHost, "", nil)
	if resp10b.StatusCode != 403 {
		t.Fatalf("revoked host R04: %d %v", resp10b.StatusCode, out10b)
	}
	// Last unbind keeps both characters; history keeps both grants revoked.
	resp11, out11 := e.do("GET", "/v2/me", tokOwnerA, "", nil)
	d11 := e.data(resp11, out11)
	if len(d11["characters"].([]any)) != 2 {
		t.Fatal("unbind deleted characters")
	}
	b11 := d11["bindings"].([]any)[0].(map[string]any)
	if b11["status"] != "revoked" || len(b11["grants"].([]any)) != 2 {
		t.Fatalf("revoked binding history: %v", b11)
	}
}
func TestV2R06ProofConsumption(t *testing.T) {
	e := setupV2Env(t)
	_, albumBlue := e.createAlbumCID(tokOwnerA, "blue", "小蓝")
	bindingID, proof := e.requestProofFor(tokHost, "p1", "link", spaceA)

	// Wrong target binding id cannot consume the proof.
	badReq := e.albumRequest("PUT", "/v2/me/bindings/b-other", tokOwnerA, "wrong-target", map[string]any{
		"proof": proof, "mode": "link",
		"grants": []map[string]any{{"album_id": albumBlue}},
	})
	badReq.Header.Set("If-None-Match", "*")
	respBad, outBad := e.doReq(badReq)
	if respBad.StatusCode != 403 || errCode(outBad) != "proof_target_mismatch" {
		t.Fatalf("wrong proof target: %d %v", respBad.StatusCode, outBad)
	}
	// Forged proof is refused.
	forged := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, "forged", map[string]any{
		"proof": "deadbeef", "mode": "link", "grants": []map[string]any{{"album_id": albumBlue}},
	})
	forged.Header.Set("If-None-Match", "*")
	respForged, outForged := e.doReq(forged)
	if respForged.StatusCode != 403 || errCode(outForged) != "proof_invalid" {
		t.Fatalf("forged proof: %d %v", respForged.StatusCode, outForged)
	}
	// Another host account cannot use host2's isolated proof, and the rejected
	// attempt must not burn it.
	isoBindingID, isoProof := e.requestProofFor(tokHost2, "p-iso", "isolated", "")
	stolen := e.albumRequest("PUT", "/v2/me/bindings/"+isoBindingID, tokHost, "stolen", map[string]any{
		"proof": isoProof, "mode": "isolated", "grants": []map[string]any{},
	})
	stolen.Header.Set("If-None-Match", "*")
	respStolen, outStolen := e.doReq(stolen)
	if respStolen.StatusCode != 403 || errCode(outStolen) != "proof_invalid" {
		t.Fatalf("stolen proof by other host: %d %v", respStolen.StatusCode, outStolen)
	}
	useIso := e.albumRequest("PUT", "/v2/me/bindings/"+isoBindingID, tokHost2, "iso-ok", map[string]any{
		"proof": isoProof, "mode": "isolated", "grants": []map[string]any{},
	})
	useIso.Header.Set("If-None-Match", "*")
	if r, o := e.doReq(useIso); r.StatusCode != 201 {
		t.Fatalf("proof burned by wrong host attempt: %d %v", r.StatusCode, o)
	}

	// Concurrent different-key consumption of the same proof: at most one wins.
	const racers = 6
	statuses := make([]int, racers)
	codes := make([]string, racers)
	var wg sync.WaitGroup
	for i := 0; i < racers; i++ {
		req := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, fmt.Sprintf("race-%d", i), map[string]any{
			"proof": proof, "mode": "link",
			"grants": []map[string]any{{"album_id": albumBlue, "scopes": `["read"]`}},
		})
		req.Header.Set("If-None-Match", "*")
		wg.Add(1)
		go func(idx int, r *http.Request) {
			defer wg.Done()
			st, body := rawDo(r)
			statuses[idx] = st
			var out map[string]any
			_ = json.Unmarshal([]byte(body), &out)
			codes[idx] = errCode(out)
		}(i, req)
	}
	wg.Wait()
	successes := 0
	var winnerKey string
	for i, st := range statuses {
		if st == 201 {
			successes++
			winnerKey = fmt.Sprintf("race-%d", i)
		} else if !(st == 403 && codes[i] == "proof_invalid") && !(st == 409 && codes[i] == "binding_exists") {
			t.Fatalf("race %d = %d %q, want rest 403 proof_invalid or 409 binding_exists", i, st, codes[i])
		}
	}
	if successes != 1 {
		t.Fatalf("proof consumed %d times, want exactly 1: statuses=%v codes=%v", successes, statuses, codes)
	}

	// The winning key recovers the original binding without re-consuming.
	winnerReq := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, winnerKey, map[string]any{
		"proof": proof, "mode": "link",
		"grants": []map[string]any{{"album_id": albumBlue, "scopes": `["read"]`}},
	})
	winnerReq.Header.Set("If-None-Match", "*")
	resp2, out2 := e.doReq(winnerReq)
	if resp2.StatusCode != 201 || resp2.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("winner replay: %d %v", resp2.StatusCode, out2)
	}
	if e.data(resp2, out2)["binding_id"] != bindingID {
		t.Fatalf("replay binding id: %v", out2)
	}
	// A different key after consumption gets proof_invalid, never a second bind.
	post := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, "post-consumed", map[string]any{
		"proof": proof, "mode": "link", "grants": []map[string]any{{"album_id": albumBlue}},
	})
	post.Header.Set("If-None-Match", "*")
	resp3, out3 := e.doReq(post)
	if resp3.StatusCode != 403 || errCode(out3) != "proof_invalid" {
		t.Fatalf("post-consumed proof attempt: %d %v", resp3.StatusCode, out3)
	}
	// Bound host cannot request another proof.
	resp4, out4 := e.do("POST", "/v2/me/binding-proofs", tokHost, "p2", nil)
	if resp4.StatusCode != 409 || errCode(out4) != "binding_exists" {
		t.Fatalf("bound host new proof: %d %v", resp4.StatusCode, out4)
	}

	// The plaintext proof must never appear in the receipt ledger.
	var ledger string
	if err := e.srv.v2.store.DB().QueryRow(
		`SELECT COALESCE(group_concat(principal_key || idempotency_key || action || COALESCE(target_id,'') || COALESCE(evidence_json,''), '|'), '')
		 FROM operations`).Scan(&ledger); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ledger, proof) {
		t.Fatal("plaintext proof leaked into operations receipts")
	}
}
func TestV2R05ProofReplayExpiryAndRestart(t *testing.T) {
	e := setupV2Env(t)
	bindingID, proof := e.requestProofFor(tokHost, "p1", "link", spaceA)

	// Replay with the same key: binding id comes back, proof does not.
	resp2, out2 := e.do("POST", "/v2/me/binding-proofs", tokHost, "p1", map[string]any{
		"intent": "link", "target_space_id": spaceA,
	})
	if resp2.StatusCode != 201 || resp2.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("R05 replay status: %d %v", resp2.StatusCode, out2)
	}
	d2 := e.data(resp2, out2)
	if d2["proof"] != nil || d2["binding_id"] != bindingID {
		t.Fatalf("R05 replay: %v", d2)
	}

	// Reissuing voids the earlier unconsumed proof ("void and reapply").
	bindingID2, proof2 := e.requestProofFor(tokHost, "p2", "link", spaceA)
	oldReq := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, "old-proof", map[string]any{
		"proof": proof, "mode": "link", "grants": []map[string]any{},
	})
	oldReq.Header.Set("If-None-Match", "*")
	oldResp, oldOut := e.doReq(oldReq)
	if oldResp.StatusCode != 403 || errCode(oldOut) != "proof_invalid" {
		t.Fatalf("voided old proof: %d %v", oldResp.StatusCode, oldOut)
	}

	// Expired proof cannot be consumed.
	e.srv.v2.mu.Lock()
	digest := proofDigestOf(proof2)
	if p, ok := e.srv.v2.proofs[digest]; ok {
		p.expiresMs = time.Now().UnixMilli() - 1
	}
	e.srv.v2.mu.Unlock()
	expReq := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID2, tokOwnerA, "expired", map[string]any{
		"proof": proof2, "mode": "link", "grants": []map[string]any{},
	})
	expReq.Header.Set("If-None-Match", "*")
	expResp, expOut := e.doReq(expReq)
	if expResp.StatusCode != 403 || errCode(expOut) != "proof_invalid" {
		t.Fatalf("expired proof: %d %v", expResp.StatusCode, expOut)
	}

	// Establish persisted state and one outstanding proof, then restart.
	cid, albumID := e.createAlbumCID(tokOwnerA, "persist", "小蓝")
	bindingID3, proof3 := e.requestProofFor(tokHost, "p3", "link", spaceA)
	bindReq := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID3, tokOwnerA, "persist-bind", map[string]any{
		"proof": proof3, "mode": "link",
		"grants": []map[string]any{{"album_id": albumID, "scopes": `["read"]`, "is_default": true}},
	})
	bindReq.Header.Set("If-None-Match", "*")
	if r, o := e.doReq(bindReq); r.StatusCode != 201 {
		t.Fatalf("persist bind: %d %v", r.StatusCode, o)
	}
	_, outstandingProof := e.requestProofFor(tokHost2, "p4", "link", spaceA)

	cfg := e.srv.cfg
	oldTS := e.ts
	oldSrv := e.srv
	oldTS.Close()
	oldSrv.Stop()
	srv2, err := New(cfg, Options{SettingsPath: filepath.Join(e.dataDir, ".local_settings.json")})
	if err != nil {
		t.Fatalf("restart New: %v", err)
	}
	if err := srv2.Start(); err != nil {
		t.Fatalf("restart Start: %v", err)
	}
	ts2 := httptest.NewServer(srv2.Handler())
	e.ts = ts2
	e.srv = srv2
	t.Cleanup(func() {
		ts2.Close()
		srv2.Stop()
	})

	// Outstanding proof from before restart is gone.
	afterReq := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID3+"x", tokOwnerA, "after-restart", map[string]any{
		"proof": outstandingProof, "mode": "link", "grants": []map[string]any{},
	})
	afterReq.Header.Set("If-None-Match", "*")
	afterResp, afterOut := e.doReq(afterReq)
	if afterResp.StatusCode != 403 || errCode(afterOut) != "proof_invalid" {
		t.Fatalf("proof survived restart: %d %v", afterResp.StatusCode, afterOut)
	}
	// Persisted character, album policy and binding resolve after restart.
	ra, oa := e.do("GET", "/v2/me", tokOwnerA, "", nil)
	da := e.data(ra, oa)
	if len(da["characters"].([]any)) != 1 || len(da["bindings"].([]any)) != 1 {
		t.Fatalf("admin state after restart: %v", da)
	}
	rh, oh := e.do("GET", "/v2/me", tokHost, "", nil)
	dh := e.data(rh, oh)
	if len(dh["characters"].([]any)) != 1 || dh["characters"].([]any)[0].(map[string]any)["album_id"] != albumID {
		t.Fatalf("host state after restart: %v", dh)
	}
	rc, oc := e.do("GET", "/v2/characters/"+cid+"/album", tokOwnerA, "", nil)
	if e.data(rc, oc)["revision"] != float64(1) {
		t.Fatalf("policy revision after restart: %v", oc)
	}
	// Revocation after restart works and removes access.
	revReq := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID3, tokOwnerA, "restart-revoke", map[string]any{"status": "revoked"})
	revReq.Header.Set("If-Match", `"1"`)
	revResp, revOut := e.doReq(revReq)
	if revResp.StatusCode != 200 || e.data(revResp, revOut)["status"] != "revoked" {
		t.Fatalf("revoke after restart: %d %v", revResp.StatusCode, revOut)
	}
	rr, oo := e.do("GET", "/v2/characters/"+cid+"/album", tokHost, "", nil)
	if rr.StatusCode != 403 {
		t.Fatalf("revoked host still reads after restart: %d %v", rr.StatusCode, oo)
	}
}
func TestV2R06GrantValidationAndDefaultSwap(t *testing.T) {
	e := setupV2Env(t)
	_, albumBlue := e.createAlbumCID(tokOwnerA, "blue", "小蓝")
	_, albumWhite := e.createAlbumCID(tokOwnerA, "white", "小白")
	bindingID, _ := e.bindHostVia(tokOwnerA, "g1", []map[string]any{
		{"album_id": albumBlue, "scopes": `["read"]`, "is_default": true},
	})

	update := func(key, etag string, body map[string]any) (*http.Response, map[string]any) {
		req := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, key, body)
		req.Header.Set("If-Match", etag)
		return e.doReq(req)
	}
	// Missing full grant set, duplicate albums, invalid scopes, two defaults.
	if r, o := update("v-missing", `"1"`, map[string]any{}); r.StatusCode != 422 || errCode(o) != "invalid_argument" {
		t.Fatalf("missing grants: %d %v", r.StatusCode, o)
	}
	if r, o := update("v-dup", `"1"`, map[string]any{"grants": []map[string]any{
		{"album_id": albumBlue}, {"album_id": albumBlue},
	}}); r.StatusCode != 422 {
		t.Fatalf("duplicate album: %d %v", r.StatusCode, o)
	}
	if r, o := update("v-scopes", `"1"`, map[string]any{"grants": []map[string]any{
		{"album_id": albumBlue, "scopes": "not-json"},
	}}); r.StatusCode != 422 {
		t.Fatalf("invalid scopes: %d %v", r.StatusCode, o)
	}
	if r, o := update("v-defaults", `"1"`, map[string]any{"grants": []map[string]any{
		{"album_id": albumBlue, "is_default": true}, {"album_id": albumWhite, "is_default": true},
	}}); r.StatusCode != 422 {
		t.Fatalf("two defaults: %d %v", r.StatusCode, o)
	}
	if r, o := update("v-mode", `"1"`, map[string]any{
		"mode": "isolated", "grants": []map[string]any{{"album_id": albumBlue}},
	}); r.StatusCode != 422 {
		t.Fatalf("mode change in update: %d %v", r.StatusCode, o)
	}

	// Default swap with the new default listed first must succeed.
	swapBody := map[string]any{"grants": []map[string]any{
		{"album_id": albumWhite, "scopes": `["read"]`, "is_default": true},
		{"album_id": albumBlue, "scopes": `["read","share"]`},
	}}
	resp, out := update("g-swap", `"1"`, swapBody)
	if resp.StatusCode != 200 || e.data(resp, out)["revision"] != float64(2) {
		t.Fatalf("default swap: %d %v", resp.StatusCode, out)
	}
	grants := e.data(resp, out)["grants"].([]any)
	if len(grants) != 2 {
		t.Fatalf("grant list: %v", grants)
	}
	for _, item := range grants {
		g := item.(map[string]any)
		if g["album_id"] == albumWhite && g["is_default"] != true {
			t.Fatalf("white should be default: %v", g)
		}
		if g["album_id"] == albumBlue && g["is_default"] != false {
			t.Fatalf("blue should not be default: %v", g)
		}
	}

	// Replay of the same key returns current state, not a second bump.
	respR, outR := update("g-swap", `"1"`, swapBody)
	if respR.StatusCode != 200 || respR.Header.Get("Idempotency-Replayed") != "true" ||
		e.data(respR, outR)["revision"] != float64(2) {
		t.Fatalf("grant replay: %d %v", respR.StatusCode, outR)
	}
	if r, o := update("g-swap", `"1"`, map[string]any{"grants": []map[string]any{{"album_id": albumBlue}}}); r.StatusCode != 409 || errCode(o) != "key_conflict" {
		t.Fatalf("same key different grants: %d %v", r.StatusCode, o)
	}
	if r, o := update("g-stale", `"1"`, map[string]any{"grants": []map[string]any{{"album_id": albumBlue}}}); r.StatusCode != 412 || errCode(o) != "revision_conflict" {
		t.Fatalf("stale update: %d %v", r.StatusCode, o)
	}

	// Empty grant set revokes all access.
	respE, outE := update("g-empty", `"2"`, map[string]any{"grants": []map[string]any{}})
	if respE.StatusCode != 200 || e.data(respE, outE)["revision"] != float64(3) {
		t.Fatalf("empty grants: %d %v", respE.StatusCode, outE)
	}
	rh, oh := e.do("GET", "/v2/me", tokHost, "", nil)
	if len(e.data(rh, oh)["characters"].([]any)) != 0 {
		t.Fatal("empty grant set must grant no access")
	}
}

func TestV2R06IsolatedMode(t *testing.T) {
	e := setupV2Env(t)
	e.createAlbumCID(tokOwnerA, "owned", "小蓝")

	bindingID, proof := e.requestProofFor(tokHost, "iso-proof", "isolated", "")
	body := map[string]any{"proof": proof, "mode": "isolated", "grants": []map[string]any{}}
	req := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokHost, "iso-create", body)
	req.Header.Set("If-None-Match", "*")
	resp, out := e.doReq(req)
	if resp.StatusCode != 201 {
		t.Fatalf("isolated create: %d %v", resp.StatusCode, out)
	}
	d := e.data(resp, out)
	if d["status"] != "active" || d["owner_id"] == "" || d["owner_id"] == "owner-a" {
		t.Fatalf("isolated response: %v", d)
	}
	// Host sees no albums in its fresh isolated space.
	rh, oh := e.do("GET", "/v2/me", tokHost, "", nil)
	if len(e.data(rh, oh)["characters"].([]any)) != 0 {
		t.Fatalf("isolated host chars: %v", oh)
	}
	// The independent space is invisible to the configured owner-a manager.
	ra, oa := e.do("GET", "/v2/me", tokOwnerA, "", nil)
	da := e.data(ra, oa)
	if len(da["bindings"].([]any)) != 0 {
		t.Fatalf("isolated binding leaked into owner-a: %v", da)
	}
	// Replay with the original key recovers the same binding/owner.
	reqR := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokHost, "iso-create", body)
	reqR.Header.Set("If-None-Match", "*")
	respR, outR := e.doReq(reqR)
	if respR.StatusCode != 201 || respR.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("isolated replay: %d %v", respR.StatusCode, outR)
	}
	if e.data(respR, outR)["owner_id"] != d["owner_id"] {
		t.Fatalf("isolated replay owner mismatch: %v vs %v", outR, d)
	}
	// Isolated binding cannot carry grants.
	bindingID2, proof2 := e.requestProofFor(tokHost2, "iso-proof2", "isolated", "")
	req2 := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID2, tokOwnerA, "iso-create2",
		map[string]any{"proof": proof2, "mode": "isolated", "grants": []map[string]any{{"album_id": "x"}}})
	req2.Header.Set("If-None-Match", "*")
	resp2, out2 := e.doReq(req2)
	if resp2.StatusCode != 422 {
		t.Fatalf("isolated with grants: %d %v", resp2.StatusCode, out2)
	}
	// Admin-initiated isolated space also works and is managed by its creator.
	req3 := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID2, tokOwnerA, "iso-admin",
		map[string]any{"proof": proof2, "mode": "isolated", "grants": []map[string]any{}})
	req3.Header.Set("If-None-Match", "*")
	resp3, out3 := e.doReq(req3)
	if resp3.StatusCode != 201 || e.data(resp3, out3)["owner_id"] == spaceA {
		t.Fatalf("admin isolated create: %d %v", resp3.StatusCode, out3)
	}
	isoOwner := e.data(resp3, out3)["owner_id"].(string)
	ra2, oa2 := e.do("GET", "/v2/me", tokOwnerA, "", nil)
	da2 := e.data(ra2, oa2)
	foundIso := false
	for _, b := range da2["bindings"].([]any) {
		bm := b.(map[string]any)
		if bm["binding_id"] == bindingID2 && bm["space_id"] == isoOwner {
			foundIso = true
		}
	}
	if !foundIso {
		t.Fatalf("manager cannot see its created isolated binding: %v", da2)
	}
}
func TestV2RevokedBindingBlocksReplay(t *testing.T) {
	e := setupV2Env(t)
	_, albumBlue := e.createAlbumCID(tokOwnerA, "blue", "小蓝")
	bindingID, proof := e.bindHostVia(tokOwnerA, "k1", []map[string]any{
		{"album_id": albumBlue, "scopes": `["read"]`},
	})
	updBody := map[string]any{"grants": []map[string]any{{"album_id": albumBlue, "scopes": `["read","share"]`}}}
	req := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, "k2", updBody)
	req.Header.Set("If-Match", `"1"`)
	if r, o := e.doReq(req); r.StatusCode != 200 {
		t.Fatalf("grant update: %d %v", r.StatusCode, o)
	}
	revBody := map[string]any{"status": "revoked"}
	req2 := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, "k3", revBody)
	req2.Header.Set("If-Match", `"2"`)
	if r, o := e.doReq(req2); r.StatusCode != 200 {
		t.Fatalf("revoke: %d %v", r.StatusCode, o)
	}

	// Replay of the grant update returns the recorded decision with the
	// current revoked state; it must never resurrect the grant.
	req3 := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, "k2", updBody)
	req3.Header.Set("If-Match", `"1"`)
	resp3, out3 := e.doReq(req3)
	if resp3.StatusCode != 200 || resp3.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("revoked replay status: %d %v", resp3.StatusCode, out3)
	}
	d3 := e.data(resp3, out3)
	if d3["status"] != "revoked" || d3["revision"] != float64(3) || d3["revoked_at"] == "" {
		t.Fatalf("replay after revoke: %v", d3)
	}
	// Replay of the original creation key also returns revoked, not access.
	req4 := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, "k1", map[string]any{
		"proof": proof, "mode": "link",
		"grants": []map[string]any{{"album_id": albumBlue, "scopes": `["read"]`}},
	})
	req4.Header.Set("If-None-Match", "*")
	resp4, out4 := e.doReq(req4)
	if resp4.StatusCode != 201 || resp4.Header.Get("Idempotency-Replayed") != "true" ||
		e.data(resp4, out4)["status"] != "revoked" {
		t.Fatalf("creation replay after revoke: %d %v", resp4.StatusCode, out4)
	}
	// Host identity still has no access; new-key revoke is refused.
	rh, oh := e.do("GET", "/v2/me", tokHost, "", nil)
	if rh.StatusCode != 403 || errCode(oh) != "binding_required" {
		t.Fatalf("revoked host access: %d %v", rh.StatusCode, oh)
	}
	rc, oc := e.do("GET", "/v2/characters/"+albumBlue+"/album", tokHost, "", nil)
	if rc.StatusCode != 403 {
		t.Fatalf("revoked host album access: %d %v", rc.StatusCode, oc)
	}
	req5 := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, "k4", map[string]any{"status": "revoked"})
	req5.Header.Set("If-Match", `"3"`)
	if r, o := e.doReq(req5); r.StatusCode != 409 || errCode(o) != "binding_revoked" {
		t.Fatalf("revoke already-revoked binding: %d %v", r.StatusCode, o)
	}
	// Admin still keeps the character and binding history.
	ra, oa := e.do("GET", "/v2/me", tokOwnerA, "", nil)
	da := e.data(ra, oa)
	if len(da["characters"].([]any)) != 1 || len(da["bindings"].([]any)) != 1 {
		t.Fatalf("admin state after revoke: %v", da)
	}

	// Rebinding after revocation creates a fresh binding with no inherited
	// grants and cannot take over the old binding id.
	newBindingID, newProof := e.requestProofFor(tokHost, "k5-proof", "link", spaceA)
	if newBindingID == bindingID {
		t.Fatal("new proof must issue a new pending binding id")
	}
	rebindReq := e.albumRequest("PUT", "/v2/me/bindings/"+newBindingID, tokOwnerA, "k5", map[string]any{
		"proof": newProof, "mode": "link", "grants": []map[string]any{},
	})
	rebindReq.Header.Set("If-None-Match", "*")
	if r, o := e.doReq(rebindReq); r.StatusCode != 201 {
		t.Fatalf("rebind after revoke: %d %v", r.StatusCode, o)
	}
	rh2, oh2 := e.do("GET", "/v2/me", tokHost, "", nil)
	if len(e.data(rh2, oh2)["characters"].([]any)) != 0 {
		t.Fatalf("rebind revived old grants: %v", oh2)
	}
	takeoverReq := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, "k6", map[string]any{
		"proof": newProof, "mode": "link", "grants": []map[string]any{},
	})
	takeoverReq.Header.Set("If-None-Match", "*")
	if r, o := e.doReq(takeoverReq); r.StatusCode != 403 {
		t.Fatalf("rebind takeover of old binding: %d %v", r.StatusCode, o)
	}
}

func TestV2RouteWhitelistAndIdentity(t *testing.T) {
	e := setupV2Env(t)
	registered := []struct {
		method, path string
		body         any
	}{
		{"GET", "/v2/me", nil},
		{"POST", "/v2/characters", map[string]any{"display_name": "小蓝"}},
		{"PUT", "/v2/characters/x/album", map[string]any{}},
		{"GET", "/v2/characters/x/album", nil},
		{"POST", "/v2/me/binding-proofs", nil},
		{"PUT", "/v2/me/bindings/b-x", map[string]any{}},
		{"POST", "/v2/albums/a1/photo-versions", map[string]any{}},
		{"DELETE", "/v2/albums/a1/photos/v1", nil},
		{"POST", "/v2/albums/a1/photos/search", map[string]any{}},
		{"GET", "/v2/albums/a1/photos/v1/media", nil},
		{"POST", "/v2/albums/a1/deliveries", map[string]any{"version_id": "v1", "kind": "daily"}},
		{"GET", "/v2/albums/a1/deliveries", nil},
		{"GET", "/v2/albums/a1/deliveries/d1/media", nil},
		{"POST", "/v2/albums/a1/deliveries/d1/outcomes", map[string]any{"outcome": "released", "evidence": map[string]any{"reason": "x"}, "observed_at": "2026-12-16T00:00:00Z"}},
		{"POST", "/v2/albums/a1/generations", map[string]any{}},
		{"GET", "/v2/albums/a1/generations", nil},
		{"POST", "/v2/albums/a1/generations/g1/decisions", map[string]any{}},
		{"PATCH", "/v2/characters/x", nil},
		{"DELETE", "/v2/characters/x", nil},
		{"GET", "/v2/recycle-bin", nil},
		{"POST", "/v2/recycle-bin/characters/x/restore", nil},
		{"POST", "/v2/recycle-bin/photos/x/restore", nil},
		{"POST", "/v2/recycle-bin/purge", nil},
	}
	if len(registered) != 23 {
		t.Fatalf("registered V2 route matrix = %d, want 23 cumulative routes", len(registered))
	}
	for _, c := range registered {
		req := e.albumRequest(c.method, c.path, tokOwnerA, "wl", c.body)
		_, body := rawDo(req)
		if !strings.HasPrefix(strings.TrimSpace(body), "{") {
			t.Fatalf("%s %s not handled by a registered JSON handler: %q", c.method, c.path, body)
		}
	}
	unregistered := []struct{ method, path string }{
		{"DELETE", "/v2/characters/x/purge"},
		{"GET", "/v2/albums"},
		{"POST", "/v2/albums/a1/photo-versions/extra"},
		{"POST", "/v2/albums/a1/photos/v1/confirm"},
		{"POST", "/v2/albums/a1/deliveries/d1/confirm"},
		{"GET", "/v2/albums/a1/deliveries/d1"},
		{"DELETE", "/v2/albums/a1/generations/g1"},
		{"GET", "/v2/albums/a1/generations/g1"},
		{"GET", "/v2/host/status"},
		{"GET", "/v2/studio/bootstrap"},
		{"POST", "/v2/accounts/login"},
	}
	for _, c := range unregistered {
		req, _ := http.NewRequest(c.method, e.ts.URL+c.path, nil)
		req.Header.Set("Authorization", "Bearer "+tokOwnerA)
		st, _ := rawDo(req)
		if st != 404 {
			t.Fatalf("%s %s = %d, want 404 (not registered)", c.method, c.path, st)
		}
	}
	// v1 route compatibility smoke uses the legacy owner credential.
	v1Req, _ := http.NewRequest("GET", e.ts.URL+"/v1/characters", nil)
	v1Req.Header.Set("Authorization", "Bearer "+tokLegacyOwnerA)
	if st, _ := rawDo(v1Req); st != 200 {
		t.Fatalf("v1 regression /v1/characters = %d", st)
	}

	// Forged headers/body never establish identity.
	spoofReq, _ := http.NewRequest("POST", e.ts.URL+"/v2/characters", bytes.NewBufferString(`{"display_name":"小蓝"}`))
	spoofReq.Header.Set("Content-Type", "application/json")
	spoofReq.Header.Set("X-Owner-Id", "owner-a")
	spoofReq.Header.Set("Idempotency-Key", "spoof-1")
	if st, _ := rawDo(spoofReq); st != 401 {
		t.Fatalf("spoofed identity accepted: %d", st)
	}
	var n int
	if err := e.srv.v2.store.DB().QueryRow(`SELECT COUNT(*) FROM operations WHERE idempotency_key = 'spoof-1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("spoofed request wrote receipts: %d", n)
	}

	// A host token must never double as a role credential at startup.
	t.Setenv("TEST_V2_HOST_TOKEN", tokLegacyOwnerA)
	if _, err := New(e.srv.cfg, Options{SettingsPath: filepath.Join(e.dataDir, ".local_settings.json")}); err == nil {
		t.Fatal("server started with host token duplicating owner token")
	}
}
