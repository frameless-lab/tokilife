package server

// V1.2 slice 5 acceptance drills (Go side): legacy v1 protocol coexistence with
// the V1.2 seven-table store under the cross-process single writer, upgrade and
// restart recovery, plus a switch-failure / pause / recovery drill proving that
// post-switch delivery and paid generation evidence survives without duplicate
// outbound submission. Everything uses isolated temp directories, loopback
// HTTP, in-memory credentials and the counting mock provider channel.

import (
	"context"
	"crypto/sha256"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife/internal/config"
)

func slice5V1Evaluate(t *testing.T, e *v2TestEnv, requestID, text string) (string, map[string]any) {
	t.Helper()
	resp, out := e.do("POST", "/v1/life/evaluate", tokLegacyOwnerA, "", map[string]any{
		"character_id": "active",
		"request_id":   requestID,
		"user_text":    text,
		"allow_media":  true,
	})
	if resp.StatusCode != 200 {
		t.Fatalf("v1 evaluate %s = %d %v", requestID, resp.StatusCode, out)
	}
	id, _ := out["delivery_id"].(string)
	if id == "" || out["should_send_image"] != true {
		t.Fatalf("v1 evaluate %s incomplete: %v", requestID, out)
	}
	return id, out
}

func slice5V1Confirm(t *testing.T, e *v2TestEnv, deliveryID string) {
	t.Helper()
	resp, out := e.do("POST", "/v1/deliveries/"+deliveryID+"/confirm", tokLegacyOwnerA, "", nil)
	if resp.StatusCode != 200 || out["status"] != "CONFIRMED" {
		t.Fatalf("v1 confirm %s = %d %v", deliveryID, resp.StatusCode, out)
	}
}

func slice5V1Status(t *testing.T, e *v2TestEnv, deliveryID, want string) map[string]any {
	t.Helper()
	resp, out := e.do("GET", "/v1/deliveries/"+deliveryID, tokLegacyOwnerA, "", nil)
	if resp.StatusCode != 200 || out["status"] != want {
		t.Fatalf("v1 status %s = %d %v, want %s", deliveryID, resp.StatusCode, out, want)
	}
	return out
}

func slice5HasLegacyStateFile(t *testing.T, dataDir string) bool {
	t.Helper()
	found := false
	_ = filepath.WalkDir(filepath.Join(dataDir, "states"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() && d.Name() == "life_state.json" {
			found = true
		}
		return nil
	})
	return found
}

func slice5CountRows(t *testing.T, e *v2TestEnv, table string) int {
	t.Helper()
	var n int
	if err := e.srv.v2.store.DB().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func slice5CopyTree(t *testing.T, src, dst string) {
	t.Helper()
	if err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0o644)
	}); err != nil {
		t.Fatalf("copy tree %s -> %s: %v", src, dst, err)
	}
}

func slice5RestartEnv(t *testing.T, e *v2TestEnv, root string) *httptest.Server {
	t.Helper()
	cfg, err := config.Load(filepath.Join(root, "core_service.json"))
	if err != nil {
		t.Fatalf("config.Load(%s): %v", root, err)
	}
	srv, err := New(cfg, Options{SettingsPath: filepath.Join(cfg.DataDir, ".local_settings.json")})
	if err != nil {
		t.Fatalf("New(%s): %v", root, err)
	}
	if err := srv.Start(); err != nil {
		srv.Stop()
		t.Fatalf("Start(%s): %v", root, err)
	}
	ts := httptest.NewServer(srv.Handler())
	e.srv = srv
	e.ts = ts
	t.Cleanup(func() {
		ts.Close()
		srv.Stop()
	})
	return ts
}

func slice5AlbumUsage(t *testing.T, e *v2TestEnv, cid, day string) map[string]any {
	t.Helper()
	resp, out := e.do("GET", "/v2/characters/"+cid+"/album?day="+day, tokOwnerA, "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("album usage day=%s = %d %v", day, resp.StatusCode, out)
	}
	return e.data(resp, out)["usage"].(map[string]any)
}

// TestSlice5LegacyCoexistenceSingleWriterAndRestart verifies the old v1 life
// protocol and the V1.2 album protocol share one Core data directory without
// sharing storage: both keep their own records, a second Core instance cannot
// start on the same data directory because of .writer.lock, and after a full
// stop/restart both protocols return the same confirmed delivery facts.
func TestSlice5LegacyCoexistenceSingleWriterAndRestart(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	clock := useFakeClock(e, base)

	// Legacy protocol: reserve, fetch, confirm one life photo delivery.
	v1Delivery, eval := slice5V1Evaluate(t, e, "s5-coexist-v1-1", "发张沙发上的生活照看看")
	if eval["media_url"] == "" || eval["opaque_media_url"] == "" {
		t.Fatalf("v1 evaluate missing media urls: %v", eval)
	}
	slice5V1Confirm(t, e, v1Delivery)
	slice5V1Status(t, e, v1Delivery, "CONFIRMED")
	if !slice5HasLegacyStateFile(t, e.dataDir) {
		t.Fatalf("legacy state file missing under %s/states", e.dataDir)
	}

	// V1.2 protocol in the same Core process: character, album, asset, binding,
	// reserved → confirmed channel delivery.
	cid, albumID := e.createAlbumCID(tokOwnerA, "s5-coexist", "小蓝")
	vA, shaA, _ := e.uploadDailyAsset(albumID, "s5-coexist-up", "src:coexist-A", "客厅沙发照片", 10, 20, 30)
	e.bindDeliveryHost(tokHost, tokOwnerA, "s5-coexist-bind", albumID)
	dA := e.mustCreateDelivery(albumID, tokHost, "s5-coexist-d", deliveryCreateBody(vA, "daily", "sess-s5", "", 1))
	clock.Store(base + 1000)
	e.mustOutcome(albumID, dA, tokHost, "s5-coexist-o",
		outcomeBody("confirmed", "sess-s5", shaA, vA, "chan-s5", "", rfcOfMs(base+1000)))
	if item := e.deliveryItem(albumID, tokHost, dA); item["status"] != "confirmed" || item["evidence_level"] != "channel" {
		t.Fatalf("v2 delivery after outcome = %v", item)
	}

	// The two protocols never share tables: only the v2 rows exist in the seven
	// table store; the v1 delivery is absent from v2 deliveries.
	if tables, err := e.srv.v2.store.TableNames(); err != nil || len(tables) != 7 {
		t.Fatalf("v2 tables = %v err=%v, want 7", tables, err)
	}
	if slice5CountRows(t, e, "deliveries") != 1 || slice5CountRows(t, e, "characters") != 1 ||
		slice5CountRows(t, e, "assets") != 1 || slice5CountRows(t, e, "generations") != 0 {
		t.Fatalf("unexpected v2 row counts: deliveries=%d characters=%d assets=%d generations=%d",
			slice5CountRows(t, e, "deliveries"), slice5CountRows(t, e, "characters"),
			slice5CountRows(t, e, "assets"), slice5CountRows(t, e, "generations"))
	}
	respV1InV2, outV1InV2 := e.do("GET", "/v2/albums/"+albumID+"/deliveries?delivery_id="+v1Delivery+"&state=all", tokHost, "", nil)
	if respV1InV2.StatusCode != 200 || len(e.data(respV1InV2, outV1InV2)["items"].([]any)) != 0 {
		t.Fatalf("v1 delivery leaked into v2 ledger: %d %v", respV1InV2.StatusCode, outV1InV2)
	}

	// Same data directory, second Core instance: Start must fail on the writer
	// lock and must not change v2 rows or the legacy state.
	root := filepath.Dir(e.dataDir)
	cfg2, err := config.Load(filepath.Join(root, "core_service.json"))
	if err != nil {
		t.Fatal(err)
	}
	srv2, err := New(cfg2, Options{SettingsPath: filepath.Join(e.dataDir, ".local_settings.s5.json")})
	if err != nil {
		t.Fatalf("second New: %v", err)
	}
	err = srv2.Start()
	if err == nil || !strings.Contains(err.Error(), "active writer") {
		srv2.Stop()
		t.Fatalf("second Start err = %v, want active writer lock error", err)
	}
	if slice5CountRows(t, e, "deliveries") != 1 {
		t.Fatal("failed second writer changed v2 deliveries")
	}
	srv2.Stop()
	slice5V1Status(t, e, v1Delivery, "CONFIRMED")

	// Full stop/restart: both protocols retain their facts.
	e.ts.Close()
	e.srv.Stop()
	slice5RestartEnv(t, e, root)
	e.srv.v2.setNowMsFn(clock.Load)

	slice5V1Status(t, e, v1Delivery, "CONFIRMED")
	respReplay, outReplay := e.do("POST", "/v1/life/evaluate", tokLegacyOwnerA, "", map[string]any{
		"character_id": "active",
		"request_id":   "s5-coexist-v1-1",
		"user_text":    "发张沙发上的生活照看看",
		"allow_media":  true,
	})
	if respReplay.StatusCode != 200 || respReplay.Header.Get("Idempotency-Replayed") != "true" || outReplay["delivery_id"] != v1Delivery {
		t.Fatalf("v1 replay after restart = %d hdr=%q %v", respReplay.StatusCode, respReplay.Header.Get("Idempotency-Replayed"), outReplay)
	}
	if item := e.deliveryItem(albumID, tokHost, dA); item["status"] != "confirmed" ||
		item["version_id"] != vA || item["evidence_level"] != "channel" ||
		item["confirmed_at"] != rfcOfMs(base+1000) || item["handed_off_at"] != nil {
		t.Fatalf("v2 delivery after restart = %v", item)
	}
	if slice5CountRows(t, e, "deliveries") != 1 {
		t.Fatalf("v2 deliveries after restart = %d, want 1", slice5CountRows(t, e, "deliveries"))
	}
	usage := slice5AlbumUsage(t, e, cid, "2026-12-16")
	daily := usage["share_windows"].(map[string]any)["daily"].(map[string]any)
	if daily["effective_deliveries"] != float64(1) || daily["used"] != float64(1) || daily["active_reservations"] != float64(0) {
		t.Fatalf("v2 usage after restart = %v", daily)
	}
}

// TestSlice5SwitchFailurePausePreserveAndRecoveryNoDuplicateSubmit drills a
// switch failure around facts that already exist: the original data dir is
// backed up, an isolated copy is restarted and first gains new facts (old
// protocol delivery, a confirmed channel delivery and a paid generation task),
// then the working copy with those facts is backed up as the recovery point.
// A simulated switch failure (corrupt DB) must fail Start, pause writes and
// leave the corrupt file byte-identical; restoring the post-facts backup and
// restarting must preserve the evidence, and replaying old keys / extra ticks
// must add zero duplicate outbound or paid submits while persisted digests
// still match.
func TestSlice5SwitchFailurePausePreserveAndRecoveryNoDuplicateSubmit(t *testing.T) {
	g := setupGenCtx(t, genTestStartMs)
	e := g.e
	clock := g.clock
	g.addDefaultRefs()
	e.bindDeliveryHost(tokHost2, tokOwnerA, "s5-drill-deliver", g.albumID)
	vDaily, shaDaily, _ := e.uploadDailyAsset(g.albumID, "s5-drill-up", "src:drill-daily", "客厅沙发照片", 11, 22, 33)

	// Legacy state created before the copy so recovery also proves old-protocol
	// facts survive the switch drill.
	v1Delivery, _ := slice5V1Evaluate(t, e, "s5-drill-v1", "发张自拍看看")
	slice5V1Confirm(t, e, v1Delivery)

	root := filepath.Dir(e.dataDir)
	e.ts.Close()
	e.srv.Stop()

	// 1) Back up the good original root, then work only on an isolated copy.
	backupRoot := filepath.Join(t.TempDir(), "backup-root")
	slice5CopyTree(t, root, backupRoot)
	drillRoot := filepath.Join(t.TempDir(), "drill-root")
	slice5CopyTree(t, backupRoot, drillRoot)

	// 2) Restart on the isolated copy and add the new facts first, while the
	// copy is still healthy.
	slice5RestartEnv(t, e, drillRoot)
	e.srv.v2.genManual.Store(true)
	e.srv.v2.setNowMsFn(clock.Load)
	mock1 := newMockGenChannel("mock1")
	img := makePNGFor(t, 16, 16, 120, 30, 40)
	mock1.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultSync, Media: img, MimeType: "image/png"}
	})
	e.srv.v2.setGenChannel("mock1", mock1)
	g.mock = mock1

	// Old protocol facts survive on the copy.
	slice5V1Status(t, e, v1Delivery, "CONFIRMED")

	// New confirmed channel delivery added before the switch failure.
	dNew := e.mustCreateDelivery(g.albumID, tokHost2, "s5-drill-d1", deliveryCreateBody(vDaily, "daily", "sess-drill", "", 1))
	clock.Store(genTestStartMs + 1000)
	e.mustOutcome(g.albumID, dNew, tokHost2, "s5-drill-o1",
		outcomeBody("confirmed", "sess-drill", shaDaily, vDaily, "chan-drill", "", rfcOfMs(genTestStartMs+1000)))

	// New paid generation task added before the switch failure: exactly one
	// submit, completed.
	genBody := genReqBody("kitchen", "dress01", "", "在厨房煮咖啡")
	respGen, outGen := e.do("POST", "/v2/albums/"+g.albumID+"/generations", tokHost, "s5-drill-gen", genBody)
	taskID := gen202(t, respGen, outGen)["task_id"].(string)
	if err := e.srv.v2.runGenerationTick(context.Background()); err != nil {
		t.Fatalf("generation tick: %v", err)
	}
	row := g.genRow(taskID)
	if row.State != "completed" || !row.OutputVersionID.Valid || mock1.submits() != 1 {
		t.Fatalf("post-switch generation = state=%s output=%v submits=%d", row.State, row.OutputVersionID, mock1.submits())
	}
	outputVersion := row.OutputVersionID.String
	usageBefore := slice5AlbumUsage(t, e, g.cid, "2026-12-17")
	deliveriesBefore := slice5CountRows(t, e, "deliveries")
	assetsBefore := slice5CountRows(t, e, "assets")
	deliveryBefore := e.deliveryItem(g.albumID, tokHost2, dNew)
	if deliveryBefore["status"] != "confirmed" || deliveryBefore["evidence_level"] != "channel" {
		t.Fatalf("post-switch delivery = %v", deliveryBefore)
	}
	e.ts.Close()
	e.srv.Stop()

	// 3) Back up the working copy that already holds the new facts: this is the
	// recovery point used after the simulated switch failure.
	goodRoot := filepath.Join(t.TempDir(), "good-root")
	slice5CopyTree(t, drillRoot, goodRoot)

	// 4) Simulate switch failure on the working copy: replace the v2 database
	// with garbage. The new Core must fail to start and leave the copy as-is
	// (writes paused, no silent degradation to v1-only).
	drillV2Dir := filepath.Join(drillRoot, "data", "v2")
	drillDB := filepath.Join(drillV2Dir, "tokilife_v2.db")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(drillDB + suffix)
	}
	corrupt := []byte("slice5-switch-failure-not-a-sqlite-database")
	if err := os.WriteFile(drillDB, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	beforeSum := sha256.Sum256(corrupt)
	cfgBad, err := config.Load(filepath.Join(drillRoot, "core_service.json"))
	if err != nil {
		t.Fatal(err)
	}
	srvBad, err := New(cfgBad, Options{SettingsPath: filepath.Join(cfgBad.DataDir, ".local_settings.json")})
	if err == nil {
		err = srvBad.Start()
		srvBad.Stop()
	}
	if err == nil {
		t.Fatal("corrupt copy unexpectedly started; switch failure was not detected")
	}
	afterBad, err := os.ReadFile(drillDB)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(afterBad) != beforeSum {
		t.Fatal("failed switch wrote to the paused database copy")
	}

	// 5) Recover: restore the post-facts backup and restart on the recovered
	// copy, with a brand-new counting mock channel.
	if err := os.RemoveAll(drillV2Dir); err != nil {
		t.Fatal(err)
	}
	slice5CopyTree(t, filepath.Join(goodRoot, "data", "v2"), drillV2Dir)
	slice5RestartEnv(t, e, drillRoot)
	e.srv.v2.genManual.Store(true)
	e.srv.v2.setNowMsFn(clock.Load)
	mock2 := newMockGenChannel("mock1")
	mock2.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultUnknown, Reason: "must_not_be_called"}
	})
	e.srv.v2.setGenChannel("mock1", mock2)
	g.mock = mock2

	// The facts added before the failure are present right after recovery with
	// zero new provider submits.
	slice5V1Status(t, e, v1Delivery, "CONFIRMED")
	deliveryRecovered := e.deliveryItem(g.albumID, tokHost2, dNew)
	if deliveryRecovered["status"] != "confirmed" || deliveryRecovered["evidence_level"] != "channel" ||
		deliveryRecovered["confirmed_at"] != deliveryBefore["confirmed_at"] ||
		deliveryRecovered["version_id"] != vDaily {
		t.Fatalf("delivery after recovery = %v, before failure = %v", deliveryRecovered, deliveryBefore)
	}
	rowRecovered := g.genRow(taskID)
	if rowRecovered.State != "completed" || !rowRecovered.OutputVersionID.Valid || rowRecovered.OutputVersionID.String != outputVersion {
		t.Fatalf("generation after recovery = state=%s output=%v, want completed %s", rowRecovered.State, rowRecovered.OutputVersionID, outputVersion)
	}
	if mock2.submits() != 0 {
		t.Fatalf("provider submits after recovery = %d, want 0", mock2.submits())
	}

	// 6) Replay old keys and run extra ticks: evidence stays, no duplicate
	// outbound/paid submit, counts and usage unchanged.
	respReplayGen, outReplayGen := e.do("POST", "/v2/albums/"+g.albumID+"/generations", tokHost, "s5-drill-gen", genBody)
	replayData := gen202(t, respReplayGen, outReplayGen)
	if respReplayGen.Header.Get("Idempotency-Replayed") != "true" || replayData["task_id"] != taskID || replayData["state"] != "completed" {
		t.Fatalf("R14 replay after restart = hdr=%q %v", respReplayGen.Header.Get("Idempotency-Replayed"), replayData)
	}
	respReplayDelivery, outReplayDelivery := e.createDelivery(g.albumID, tokHost2, "s5-drill-d1",
		deliveryCreateBody(vDaily, "daily", "sess-drill", "", 1))
	if respReplayDelivery.StatusCode != 201 || respReplayDelivery.Header.Get("Idempotency-Replayed") != "true" ||
		e.data(respReplayDelivery, outReplayDelivery)["delivery_id"] != dNew {
		t.Fatalf("R10 replay after restart = %d hdr=%q %v", respReplayDelivery.StatusCode, respReplayDelivery.Header.Get("Idempotency-Replayed"), outReplayDelivery)
	}
	for i := 0; i < 3; i++ {
		if err := e.srv.v2.runGenerationTick(context.Background()); err != nil {
			t.Fatalf("post-restart generation tick %d: %v", i, err)
		}
	}

	rowAfter := g.genRow(taskID)
	if rowAfter.State != "completed" || !rowAfter.OutputVersionID.Valid || rowAfter.OutputVersionID.String != outputVersion {
		t.Fatalf("generation after restart = state=%s output=%v, want completed %s", rowAfter.State, rowAfter.OutputVersionID, outputVersion)
	}
	if mock2.submits() != 0 {
		t.Fatalf("provider submits after restart = %d, want 0 (no duplicate outbound)", mock2.submits())
	}
	deliveryAfter := e.deliveryItem(g.albumID, tokHost2, dNew)
	if deliveryAfter["status"] != "confirmed" || deliveryAfter["evidence_level"] != "channel" ||
		deliveryAfter["confirmed_at"] != deliveryBefore["confirmed_at"] ||
		deliveryAfter["version_id"] != vDaily {
		t.Fatalf("delivery after restart = %v, before = %v", deliveryAfter, deliveryBefore)
	}
	if slice5CountRows(t, e, "deliveries") != deliveriesBefore || slice5CountRows(t, e, "assets") != assetsBefore {
		t.Fatalf("row counts changed after restart: deliveries=%d/%d assets=%d/%d",
			slice5CountRows(t, e, "deliveries"), deliveriesBefore, slice5CountRows(t, e, "assets"), assetsBefore)
	}
	usageAfter := slice5AlbumUsage(t, e, g.cid, "2026-12-17")
	if !reflect.DeepEqual(usageBefore, usageAfter) {
		t.Fatalf("usage changed after restart:\nbefore=%v\nafter=%v", usageBefore, usageAfter)
	}
	slice5V1Status(t, e, v1Delivery, "CONFIRMED")

	// The persisted generation asset still matches the original digest and is
	// the single source of truth for the paid output.
	asset, err := e.srv.v2.store.GetAssetInAlbum(spaceA, g.albumID, outputVersion)
	if err != nil {
		t.Fatalf("generated asset missing after restart: %v", err)
	}
	if asset.SourceRef != "generation:"+taskID || asset.Sha256 != sha256HexBytes(img) {
		t.Fatalf("generated asset after restart = source=%s sha=%s", asset.SourceRef, asset.Sha256)
	}
}

// TestSlice5WhitelistNoStudioOrInternalGenerationHTTP pins the release
// whitelist: the seven-table store stays at schema v5, and no Studio/workshop
// endpoints or internal G01–G06 worker/callback HTTP surfaces exist (all 404).
// R01–R17 themselves are pinned by TestV2RouteWhitelistAndIdentity.
func TestSlice5WhitelistNoStudioOrInternalGenerationHTTP(t *testing.T) {
	e := setupV2Env(t)
	ver, err := e.srv.v2.store.SchemaVersion()
	if err != nil || ver != 5 {
		t.Fatalf("schema version = %d err=%v, want 5", ver, err)
	}
	tables, err := e.srv.v2.store.TableNames()
	if err != nil {
		t.Fatal(err)
	}
	wantTables := "assets,bindings,characters,deliveries,generations,grants,operations"
	if strings.Join(tables, ",") != wantTables {
		t.Fatalf("tables = %v, want %s", tables, wantTables)
	}
	probes := []struct{ method, path string }{
		{"GET", "/v2/studio"},
		{"GET", "/v2/studio/bootstrap"},
		{"POST", "/v2/studio/import"},
		{"GET", "/v2/workshop"},
		{"POST", "/v2/jobs"},
		{"GET", "/v2/generations"},
		{"POST", "/v2/generations"},
		{"GET", "/v2/generations/g1"},
		{"POST", "/v2/albums/a1/generations/g1/execute"},
		{"POST", "/v2/albums/a1/generations/g1/submit"},
		{"POST", "/v2/albums/a1/generations/g1/check"},
		{"POST", "/v2/albums/a1/generations/g1/cancel"},
		{"POST", "/v2/callbacks/generation"},
		{"POST", "/v2/webhooks"},
		{"GET", "/v2/channels"},
		{"POST", "/v2/operations"},
		{"GET", "/v2/settings"},
		{"POST", "/v2/share"},
	}
	for _, c := range probes {
		req, err := http.NewRequest(c.method, e.ts.URL+c.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tokOwnerA)
		if st, _ := rawDo(req); st != 404 {
			t.Fatalf("%s %s = %d, want 404 (not registered)", c.method, c.path, st)
		}
	}
}
