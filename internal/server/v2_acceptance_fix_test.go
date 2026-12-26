package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func (e *v2TestEnv) restartServer() {
	e.t.Helper()
	cfg := e.srv.cfg
	oldTS := e.ts
	oldSrv := e.srv
	oldTS.Close()
	oldSrv.Stop()
	srv2, err := New(cfg, Options{SettingsPath: filepath.Join(e.dataDir, ".local_settings.json")})
	if err != nil {
		e.t.Fatalf("restart New: %v", err)
	}
	if err := srv2.Start(); err != nil {
		e.t.Fatalf("restart Start: %v", err)
	}
	ts2 := httptest.NewServer(srv2.Handler())
	e.ts = ts2
	e.srv = srv2
	e.t.Cleanup(func() {
		ts2.Close()
		srv2.Stop()
	})
}

func (e *v2TestEnv) insertGeneration(taskID, ownerID, characterID, albumID, gap, state string, units int, day string) {
	e.t.Helper()
	if _, err := e.srv.v2.store.DB().Exec(
		`INSERT INTO generations (task_id, owner_id, character_id, album_id, gap_digest, trigger_kind,
			state, estimate_units, quota_day, quota_timezone, created_ms, updated_ms)
		 VALUES (?,?,?,?,?, 'agent', ?, ?, ?, 'Asia/Shanghai', 10, 10)`,
		taskID, ownerID, characterID, albumID, gap, state, units, day); err != nil {
		e.t.Fatalf("insert generation %s: %v", taskID, err)
	}
}

func TestV2ManagerExplicitAuthorizationAndIsolation(t *testing.T) {
	e := setupV2Env(t)

	// Legacy v1 owner credentials are rejected for all V2 management actions
	// and never create characters or receipts.
	r, o := e.do("POST", "/v2/characters", tokLegacyOwnerA, "legacy-k", map[string]any{"display_name": "旧凭据"})
	if r.StatusCode != 403 || errCode(o) != "forbidden" {
		t.Fatalf("legacy owner create character: %d %v", r.StatusCode, o)
	}
	r1, o1 := e.do("GET", "/v2/me", tokLegacyOwnerA, "", nil)
	if r1.StatusCode != 403 || errCode(o1) != "forbidden" {
		t.Fatalf("legacy owner R01: %d %v", r1.StatusCode, o1)
	}
	v1Req, _ := http.NewRequest("GET", e.ts.URL+"/v1/characters", nil)
	v1Req.Header.Set("Authorization", "Bearer "+tokLegacyOwnerA)
	if st, _ := rawDo(v1Req); st != 200 {
		t.Fatalf("legacy owner v1 access broken: %d", st)
	}

	// Explicitly configured manager creates a character and album in its space.
	resp, out := e.do("POST", "/v2/characters", tokOwnerA, "ma-char", map[string]any{"display_name": "小蓝"})
	if resp.StatusCode != 201 {
		t.Fatalf("manager create character: %d %v", resp.StatusCode, out)
	}
	cid := e.data(resp, out)["character_id"].(string)
	req := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, "ma-album",
		v2TestAlbumBody("standalone", "Asia/Shanghai", "", true))
	req.Header.Set("If-None-Match", "*")
	respA, outA := e.doReq(req)
	if respA.StatusCode != 201 {
		t.Fatalf("manager create album: %d %v", respA.StatusCode, outA)
	}
	albumID := e.data(respA, outA)["album_id"].(string)

	// Manager space isolation: manager B cannot see or mutate manager A data.
	rb, ob := e.do("GET", "/v2/me", tokOwnerB, "", nil)
	db := e.data(rb, ob)
	if len(db["characters"].([]any)) != 0 || len(db["bindings"].([]any)) != 0 {
		t.Fatalf("manager B sees manager A data: %v", db)
	}
	if r, o := e.do("GET", "/v2/characters/"+cid+"/album", tokOwnerB, "", nil); r.StatusCode != 404 {
		t.Fatalf("manager B read A album: %d %v", r.StatusCode, o)
	}
	upd := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerB, "mb-upd",
		v2TestAlbumBody("standalone", "Asia/Shanghai", "", true))
	upd.Header.Set("If-Match", `"1"`)
	if r, o := e.doReq(upd); r.StatusCode != 404 {
		t.Fatalf("manager B update A album: %d %v", r.StatusCode, o)
	}
	ra, oa := e.do("GET", "/v2/me", tokOwnerA, "", nil)
	da := e.data(ra, oa)
	ident := da["identity"].(map[string]any)
	if ident["manager_id"] != "mgr-a" || ident["owner_id"] != spaceA {
		t.Fatalf("manager identity: %v", ident)
	}
	chars := da["characters"].([]any)
	if len(chars) != 1 || chars[0].(map[string]any)["space_id"] != spaceA || chars[0].(map[string]any)["album_id"] != albumID {
		t.Fatalf("manager A characters: %v", da)
	}

	// Shared binding in manager A space; manager B cannot modify it.
	bindingID, _ := e.bindHostVia(tokOwnerA, "ma-bind", []map[string]any{
		{"album_id": albumID, "scopes": `["read"]`, "is_default": true},
	})
	xreq := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerB, "mb-bind-upd", map[string]any{
		"grants": []map[string]any{},
	})
	xreq.Header.Set("If-Match", `"1"`)
	if r, o := e.doReq(xreq); r.StatusCode != 404 {
		t.Fatalf("manager B update A binding: %d %v", r.StatusCode, o)
	}

	// Restart keeps explicit manager control over the primary space.
	e.restartServer()
	ra2, oa2 := e.do("GET", "/v2/me", tokOwnerA, "", nil)
	da2 := e.data(ra2, oa2)
	if len(da2["characters"].([]any)) != 1 || len(da2["bindings"].([]any)) != 1 {
		t.Fatalf("manager A state after restart: %v", da2)
	}
	rb2, ob2 := e.do("GET", "/v2/me", tokOwnerB, "", nil)
	if len(e.data(rb2, ob2)["characters"].([]any)) != 0 {
		t.Fatalf("manager B sees data after restart: %v", ob2)
	}
	if r, o := e.do("POST", "/v2/characters", tokLegacyOwnerA, "legacy-k2", map[string]any{"display_name": "x"}); r.StatusCode != 403 {
		t.Fatalf("legacy owner accepted after restart: %d %v", r.StatusCode, o)
	}

	// Manager A creates an isolated space via R06; it survives restart and
	// remains manageable (visible and revocable) by the same manager.
	isoBid, isoProof := e.requestProofFor(tokHost2, "ma-iso", "isolated", "")
	isoReq := e.albumRequest("PUT", "/v2/me/bindings/"+isoBid, tokOwnerA, "ma-iso-create", map[string]any{
		"proof": isoProof, "mode": "isolated", "grants": []map[string]any{},
	})
	isoReq.Header.Set("If-None-Match", "*")
	isoResp, isoOut := e.doReq(isoReq)
	if isoResp.StatusCode != 201 {
		t.Fatalf("manager isolated create: %d %v", isoResp.StatusCode, isoOut)
	}
	isoSpace := e.data(isoResp, isoOut)["owner_id"].(string)
	if isoSpace == spaceA {
		t.Fatal("isolated space must be distinct from manager primary space")
	}
	e.restartServer()
	ra3, oa3 := e.do("GET", "/v2/me", tokOwnerA, "", nil)
	da3 := e.data(ra3, oa3)
	foundIso := false
	for _, b := range da3["bindings"].([]any) {
		bm := b.(map[string]any)
		if bm["binding_id"] == isoBid && bm["space_id"] == isoSpace {
			foundIso = true
		}
	}
	if !foundIso {
		t.Fatalf("isolated binding not manageable after restart: %v", da3)
	}
	rb3, ob3 := e.do("GET", "/v2/me", tokOwnerB, "", nil)
	for _, b := range e.data(rb3, ob3)["bindings"].([]any) {
		if b.(map[string]any)["binding_id"] == isoBid {
			t.Fatal("isolated binding leaked to another manager")
		}
	}
	mbRev := e.albumRequest("PUT", "/v2/me/bindings/"+isoBid, tokOwnerB, "mb-iso-rev", map[string]any{"status": "revoked"})
	mbRev.Header.Set("If-Match", `"1"`)
	if r, o := e.doReq(mbRev); r.StatusCode != 404 {
		t.Fatalf("manager B revoke isolated binding: %d %v", r.StatusCode, o)
	}
	revReq := e.albumRequest("PUT", "/v2/me/bindings/"+isoBid, tokOwnerA, "ma-iso-rev", map[string]any{"status": "revoked"})
	revReq.Header.Set("If-Match", `"1"`)
	if r, o := e.doReq(revReq); r.StatusCode != 200 || e.data(r, o)["status"] != "revoked" {
		t.Fatalf("manager A revoke isolated binding after restart: %d %v", r.StatusCode, o)
	}
	rh, oh := e.do("GET", "/v2/me", tokHost2, "", nil)
	if rh.StatusCode != 403 || errCode(oh) != "binding_required" {
		t.Fatalf("revoked isolated host access: %d %v", rh.StatusCode, oh)
	}
}
func TestV2ProofIntentAndTargetConstraints(t *testing.T) {
	e := setupV2Env(t)

	// Invalid issuance requests are rejected before any proof is created.
	invalid := []struct {
		body  map[string]any
		field string
	}{
		{map[string]any{}, "intent"},
		{map[string]any{"intent": "other"}, "intent"},
		{map[string]any{"intent": "isolated", "target_space_id": spaceA}, "target_space_id"},
		{map[string]any{"intent": "link"}, "target_space_id"},
		{map[string]any{"intent": "link", "target_space_id": "missing-space"}, "target_space_id"},
		{map[string]any{"intent": "link", "target_space_id": "Bad Space"}, "target_space_id"},
	}
	for i, tc := range invalid {
		r, o := e.do("POST", "/v2/me/binding-proofs", tokHost, fmt.Sprintf("bad-proof-%d", i), tc.body)
		if r.StatusCode != 422 || errCode(o) != "invalid_argument" || errField(o) != tc.field {
			t.Fatalf("invalid proof request %d: %d field=%q %v", i, r.StatusCode, errField(o), o)
		}
	}

	// A link proof is bound to its target space: another manager cannot use
	// it, and a wrong mode is rejected, both without consuming the proof.
	bidLink, proofLink := e.requestProofFor(tokHost, "link-proof", "link", spaceA)
	wrongSpace := e.albumRequest("PUT", "/v2/me/bindings/"+bidLink, tokOwnerB, "wrong-space", map[string]any{
		"proof": proofLink, "mode": "link", "grants": []map[string]any{},
	})
	wrongSpace.Header.Set("If-None-Match", "*")
	if r, o := e.doReq(wrongSpace); r.StatusCode != 403 || errCode(o) != "proof_target_mismatch" {
		t.Fatalf("wrong target space: %d %v", r.StatusCode, o)
	}
	wrongModeLink := e.albumRequest("PUT", "/v2/me/bindings/"+bidLink, tokOwnerA, "wrong-mode-link", map[string]any{
		"proof": proofLink, "mode": "isolated", "grants": []map[string]any{},
	})
	wrongModeLink.Header.Set("If-None-Match", "*")
	if r, o := e.doReq(wrongModeLink); r.StatusCode != 403 || errCode(o) != "proof_intent_mismatch" {
		t.Fatalf("wrong mode for link proof: %d %v", r.StatusCode, o)
	}
	// Correct target still consumes the proof exactly once.
	okLink := e.albumRequest("PUT", "/v2/me/bindings/"+bidLink, tokOwnerA, "correct-link", map[string]any{
		"proof": proofLink, "mode": "link", "grants": []map[string]any{},
	})
	okLink.Header.Set("If-None-Match", "*")
	if r, o := e.doReq(okLink); r.StatusCode != 201 {
		t.Fatalf("correct link consumption: %d %v", r.StatusCode, o)
	}
	reuse := e.albumRequest("PUT", "/v2/me/bindings/"+bidLink, tokOwnerA, "reuse-link", map[string]any{
		"proof": proofLink, "mode": "link", "grants": []map[string]any{},
	})
	reuse.Header.Set("If-None-Match", "*")
	if r, o := e.doReq(reuse); r.StatusCode != 403 || errCode(o) != "proof_invalid" {
		t.Fatalf("reuse consumed link proof: %d %v", r.StatusCode, o)
	}

	// An isolated proof cannot be consumed as link, and survives the refusal.
	bidIso, proofIso := e.requestProofFor(tokHost2, "iso-key", "isolated", "")
	replayDiffResp, replayDiffOut := e.do("POST", "/v2/me/binding-proofs", tokHost2, "iso-key", map[string]any{
		"intent": "link", "target_space_id": spaceA,
	})
	if replayDiffResp.StatusCode != 409 || errCode(replayDiffOut) != "key_conflict" {
		t.Fatalf("same proof key with different intent: %d %v", replayDiffResp.StatusCode, replayDiffOut)
	}
	wrongModeIso := e.albumRequest("PUT", "/v2/me/bindings/"+bidIso, tokOwnerA, "wrong-mode-iso", map[string]any{
		"proof": proofIso, "mode": "link", "grants": []map[string]any{},
	})
	wrongModeIso.Header.Set("If-None-Match", "*")
	if r, o := e.doReq(wrongModeIso); r.StatusCode != 403 || errCode(o) != "proof_intent_mismatch" {
		t.Fatalf("wrong mode for isolated proof: %d %v", r.StatusCode, o)
	}
	okIso := e.albumRequest("PUT", "/v2/me/bindings/"+bidIso, tokHost2, "correct-iso", map[string]any{
		"proof": proofIso, "mode": "isolated", "grants": []map[string]any{},
	})
	okIso.Header.Set("If-None-Match", "*")
	if r, o := e.doReq(okIso); r.StatusCode != 201 {
		t.Fatalf("correct isolated consumption: %d %v", r.StatusCode, o)
	}
}

func TestV2R04UsageReadsRealCounts(t *testing.T) {
	e := setupV2Env(t)
	cid, albumID := e.createAlbumCID(tokOwnerA, "usage", "小蓝")
	e.srv.v2.genManual.Store(true)
	cid2, album2 := e.createAlbumCID(tokOwnerA, "usage2", "小白")
	cidB, albumB := e.createAlbumCID(tokOwnerB, "usageB", "小蓝")

	e.insertGeneration("g1", spaceA, cid, albumID, "gap-1", "failed_uncertain", 1, "2026-12-16")
	e.insertGeneration("g2", spaceA, cid2, album2, "gap-2", "queued", 9, "2026-12-16")
	e.insertGeneration("g3", spaceB, cidB, albumB, "gap-3", "failed_uncertain", 5, "2026-12-16")

	getUsage := func(token, charID, day string) map[string]any {
		t.Helper()
		reqPath := "/v2/characters/" + charID + "/album?day=" + day
		r, o := e.do("GET", reqPath, token, "", nil)
		if r.StatusCode != 200 {
			t.Fatalf("usage %s day=%s: %d %v", charID, day, r.StatusCode, o)
		}
		if etag := r.Header.Get("ETag"); etag != `"1"` {
			t.Fatalf("usage response ETag = %q, want \"1\"", etag)
		}
		return e.data(r, o)["usage"].(map[string]any)
	}

	u := getUsage(tokOwnerA, cid, "2026-12-16")
	if u["generation_count"] != float64(1) || u["uncertain_count"] != float64(1) || u["estimated_units"] != float64(1) {
		t.Fatalf("same-day usage = %v, want count=1 uncertain=1 units=1", u)
	}
	recent, _ := u["recent_tasks"].([]any)
	if len(recent) != 1 || recent[0].(map[string]any)["task_id"] != "g1" || recent[0].(map[string]any)["state"] != "failed_uncertain" {
		t.Fatalf("recent tasks = %v", u["recent_tasks"])
	}

	// Different quota day is isolated.
	uNext := getUsage(tokOwnerA, cid, "2026-12-17")
	if uNext["generation_count"] != float64(0) || uNext["uncertain_count"] != float64(0) || uNext["estimated_units"] != float64(0) {
		t.Fatalf("next-day usage = %v, want zeros", uNext)
	}

	// Other album and other space do not bleed into this album's usage.
	uOtherAlbum := getUsage(tokOwnerA, cid2, "2026-12-16")
	if uOtherAlbum["generation_count"] != float64(1) || uOtherAlbum["uncertain_count"] != float64(0) || uOtherAlbum["estimated_units"] != float64(9) {
		t.Fatalf("other album usage = %v", uOtherAlbum)
	}
	uB := getUsage(tokOwnerB, cidB, "2026-12-16")
	if uB["generation_count"] != float64(1) || uB["uncertain_count"] != float64(1) || uB["estimated_units"] != float64(5) {
		t.Fatalf("other space usage = %v", uB)
	}
	if r, o := e.do("GET", "/v2/characters/"+cidB+"/album?day=2026-12-16", tokOwnerA, "", nil); r.StatusCode != 404 {
		t.Fatalf("cross-space character usage read: %d %v", r.StatusCode, o)
	}

	// Manual gap release clears uncertain blocking but keeps original-day quota.
	if _, err := e.srv.v2.store.DB().Exec(`UPDATE generations SET block_released_ms = 100, updated_ms = 11 WHERE task_id = 'g1'`); err != nil {
		t.Fatal(err)
	}
	uBlock := getUsage(tokOwnerA, cid, "2026-12-16")
	if uBlock["generation_count"] != float64(1) || uBlock["uncertain_count"] != float64(1) || uBlock["estimated_units"] != float64(1) {
		t.Fatalf("after block release usage = %v", uBlock)
	}

	// Verified-unused quota release returns the original-day slot and estimate.
	if _, err := e.srv.v2.store.DB().Exec(
		`UPDATE generations SET state = 'failed_refundable', quota_released_ms = 200, updated_ms = 12 WHERE task_id = 'g1'`); err != nil {
		t.Fatal(err)
	}
	uReleased := getUsage(tokOwnerA, cid, "2026-12-16")
	if uReleased["generation_count"] != float64(0) || uReleased["uncertain_count"] != float64(0) || uReleased["estimated_units"] != float64(0) {
		t.Fatalf("after quota release usage = %v", uReleased)
	}

	// Reading usage never changes policy revision or ETag.
	r, o := e.do("GET", "/v2/characters/"+cid+"/album", tokOwnerA, "", nil)
	if r.Header.Get("ETag") != `"1"` || e.data(r, o)["revision"] != float64(1) {
		t.Fatalf("usage read changed policy revision: etag=%q %v", r.Header.Get("ETag"), o)
	}
}

func TestV2CredentialRolesMustBeDisjoint(t *testing.T) {
	t.Run("manager cannot reuse v1 owner token", func(t *testing.T) {
		e := setupV2Env(t)
		t.Setenv("TEST_V2_MANAGER_A_TOKEN", tokLegacyOwnerA)
		if _, err := New(e.srv.cfg, Options{SettingsPath: filepath.Join(e.dataDir, ".local_settings.json")}); err == nil {
			t.Fatal("manager token reused legacy owner token")
		}
	})
	t.Run("host cannot reuse manager token", func(t *testing.T) {
		e := setupV2Env(t)
		t.Setenv("TEST_V2_HOST_TOKEN", tokManagerA)
		if _, err := New(e.srv.cfg, Options{SettingsPath: filepath.Join(e.dataDir, ".local_settings.json")}); err == nil {
			t.Fatal("host token reused manager token")
		}
	})
}

func TestV2CreateReplayReverifiesManagerSpace(t *testing.T) {
	e := setupV2Env(t)
	charBody := map[string]any{"display_name": "小蓝"}
	resp, out := e.do("POST", "/v2/characters", tokOwnerA, "replay-char-key", charBody)
	if resp.StatusCode != 201 {
		t.Fatalf("create character: %d %v", resp.StatusCode, out)
	}
	charID := e.data(resp, out)["character_id"].(string)

	bindID, proof := e.requestProofFor(tokHost, "replay-bind-proof", "link", spaceA)
	bindBody := map[string]any{"proof": proof, "mode": "link", "grants": []map[string]any{}}
	createBind := func() (*http.Response, map[string]any) {
		req := e.albumRequest("PUT", "/v2/me/bindings/"+bindID, tokOwnerA, "replay-bind-key", bindBody)
		req.Header.Set("If-None-Match", "*")
		return e.doReq(req)
	}
	if r, o := createBind(); r.StatusCode != 201 {
		t.Fatalf("create binding: %d %v", r.StatusCode, o)
	}

	// Manager loses space-a; only space-new remains under the same manager id
	// and token. Replays of historical receipts must not disclose or recreate.
	mgr := e.srv.cfg.V2Managers["mgr-a"]
	mgr.SpaceID = "space-new"
	e.srv.cfg.V2Managers["mgr-a"] = mgr
	e.restartServer()

	ra, oa := e.do("GET", "/v2/me", tokOwnerA, "", nil)
	da := e.data(ra, oa)
	ident := da["identity"].(map[string]any)
	if ident["owner_id"] != "space-new" || len(da["characters"].([]any)) != 0 || len(da["bindings"].([]any)) != 0 {
		t.Fatalf("manager after space change: %v", da)
	}
	r2, o2 := e.do("POST", "/v2/characters", tokOwnerA, "replay-char-key", charBody)
	if r2.StatusCode != 404 || errCode(o2) != "not_found" {
		t.Fatalf("R02 replay after losing space: %d %v", r2.StatusCode, o2)
	}
	raw2, _ := json.Marshal(o2)
	if strings.Contains(string(raw2), charID) {
		t.Fatalf("R02 replay leaked original character id: %s", raw2)
	}
	r6, o6 := createBind()
	if r6.StatusCode != 404 || errCode(o6) != "not_found" {
		t.Fatalf("R06 create replay after losing space: %d %v", r6.StatusCode, o6)
	}
	raw6, _ := json.Marshal(o6)
	if strings.Contains(string(raw6), bindID) {
		t.Fatalf("R06 replay leaked original binding id: %s", raw6)
	}
	var totalChars, newSpaceChars, totalBinds, newSpaceBinds int
	db := e.srv.v2.store.DB()
	if err := db.QueryRow(`SELECT COUNT(*) FROM characters`).Scan(&totalChars); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM characters WHERE owner_id = 'space-new'`).Scan(&newSpaceChars); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM bindings`).Scan(&totalBinds); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM bindings WHERE owner_id = 'space-new'`).Scan(&newSpaceBinds); err != nil {
		t.Fatal(err)
	}
	if totalChars != 1 || newSpaceChars != 0 || totalBinds != 1 || newSpaceBinds != 0 {
		t.Fatalf("denied replay wrote rows: chars=%d new=%d binds=%d new=%d", totalChars, newSpaceChars, totalBinds, newSpaceBinds)
	}

	// Restoring the manager's original space restores normal same-key replay
	// without duplicate writes.
	mgr = e.srv.cfg.V2Managers["mgr-a"]
	mgr.SpaceID = spaceA
	e.srv.cfg.V2Managers["mgr-a"] = mgr
	e.restartServer()
	r2ok, o2ok := e.do("POST", "/v2/characters", tokOwnerA, "replay-char-key", charBody)
	if r2ok.StatusCode != 201 || r2ok.Header.Get("Idempotency-Replayed") != "true" ||
		e.data(r2ok, o2ok)["character_id"] != charID {
		t.Fatalf("authorized R02 replay: %d %v", r2ok.StatusCode, o2ok)
	}
	r6ok, o6ok := createBind()
	if r6ok.StatusCode != 201 || r6ok.Header.Get("Idempotency-Replayed") != "true" ||
		e.data(r6ok, o6ok)["binding_id"] != bindID {
		t.Fatalf("authorized R06 replay: %d %v", r6ok.StatusCode, o6ok)
	}
	db = e.srv.v2.store.DB()
	if err := db.QueryRow(`SELECT COUNT(*) FROM characters`).Scan(&totalChars); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM bindings`).Scan(&totalBinds); err != nil {
		t.Fatal(err)
	}
	if totalChars != 1 || totalBinds != 1 {
		t.Fatalf("replay created duplicates: chars=%d binds=%d", totalChars, totalBinds)
	}
}

func TestV2R04UnauthorizedHostUncreatedCharacter(t *testing.T) {
	e := setupV2Env(t)
	resp, out := e.do("POST", "/v2/characters", tokOwnerA, "uncreated-char", map[string]any{"display_name": "未建册角色"})
	if resp.StatusCode != 201 {
		t.Fatalf("create character: %d %v", resp.StatusCode, out)
	}
	charID := e.data(resp, out)["character_id"].(string)

	// Manager keeps the precise album_not_created hint.
	rm, om := e.do("GET", "/v2/characters/"+charID+"/album", tokOwnerA, "", nil)
	if rm.StatusCode != 404 || errCode(om) != "album_not_created" {
		t.Fatalf("manager uncreated album: %d %v", rm.StatusCode, om)
	}
	rnm, onm := e.do("GET", "/v2/characters/missing-char/album", tokOwnerA, "", nil)
	if rnm.StatusCode != 404 || errCode(onm) != "not_found" {
		t.Fatalf("manager missing character: %d %v", rnm.StatusCode, onm)
	}

	// Bound host without grants gets the same 404 not_found for existing
	// uncreated character and for a nonexistent id.
	e.bindHostVia(tokOwnerA, "hidden-bind", []map[string]any{})
	rh, oh := e.do("GET", "/v2/characters/"+charID+"/album", tokHost, "", nil)
	if rh.StatusCode != 404 || errCode(oh) != "not_found" {
		t.Fatalf("host uncreated character leak: %d %v", rh.StatusCode, oh)
	}
	rn, on := e.do("GET", "/v2/characters/missing-char/album", tokHost, "", nil)
	if rn.StatusCode != 404 || errCode(on) != "not_found" {
		t.Fatalf("host missing character: %d %v", rn.StatusCode, on)
	}
	if oh["error"].(map[string]any)["code"] != on["error"].(map[string]any)["code"] {
		t.Fatalf("host error shape differs: %v vs %v", oh, on)
	}
	// After album creation, ungranted host still gets not_found.
	req := e.albumRequest("PUT", "/v2/characters/"+charID+"/album", tokOwnerA, "uncreated-album",
		v2TestAlbumBody("standalone", "Asia/Shanghai", "", true))
	req.Header.Set("If-None-Match", "*")
	if r, o := e.doReq(req); r.StatusCode != 201 {
		t.Fatalf("create album: %d %v", r.StatusCode, o)
	}
	rhu, ohu := e.do("GET", "/v2/characters/"+charID+"/album", tokHost, "", nil)
	if rhu.StatusCode != 404 || errCode(ohu) != "not_found" {
		t.Fatalf("host ungranted album: %d %v", rhu.StatusCode, ohu)
	}
}
