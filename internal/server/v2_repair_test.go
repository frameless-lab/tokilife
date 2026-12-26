package server

import (
	"os"
	"testing"
)

// TestV2R07MultiSourceMappingsPersistAcrossKeysAndRestart covers the first
// acceptance repair: every source_ref keeps its own persistent version mapping
// and fingerprint on the seven-table schema, independent of request keys and
// process restarts.
func TestV2R07MultiSourceMappingsPersistAcrossKeysAndRestart(t *testing.T) {
	e := setupV2Env(t)
	cid, albumID := e.createAlbumCID(tokOwnerA, "repair-r07", "小蓝")
	img1 := makePNGFor(t, 16, 16, 11, 22, 33)
	img2 := makePNGFor(t, 16, 16, 44, 55, 66)

	fieldsA := dailyUploadFields(img1, "source:A", "客厅沙发照")
	fieldsB := dailyUploadFields(img1, "source:B", "客厅沙发照")
	respA, outA := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "repair-a-key", fieldsA, img1)
	if respA.StatusCode != 201 {
		t.Fatalf("source A import = %d %v", respA.StatusCode, outA)
	}
	v1 := e.data(respA, outA)["version_id"].(string)
	photoID := e.data(respA, outA)["photo_id"].(string)
	respB, outB := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "repair-b-key", fieldsB, img1)
	if respB.StatusCode != 200 || e.data(respB, outB)["version_id"] != v1 || e.data(respB, outB)["reused"] != true {
		t.Fatalf("source B reuse = %d %v", respB.StatusCode, outB)
	}
	// Both source mappings exist with distinct fingerprints and own keys.
	mappingQuery := func(sourceRef string) (fingerprint, target string, ok bool) {
		var fp, targetID string
		err := e.srv.v2.store.DB().QueryRow(
			`SELECT fingerprint, target_id FROM operations WHERE action = 'asset.source' AND idempotency_key = ?`,
			sourceRef).Scan(&fp, &targetID)
		return fp, targetID, err == nil
	}
	fpA, targetA, okA := mappingQuery("source:A")
	fpB, targetB, okB := mappingQuery("source:B")
	if !okA || !okB || targetA != v1 || targetB != v1 || fpA == fpB {
		t.Fatalf("source mappings A=(%v,%q,%s) B=(%v,%q,%s), want distinct fingerprints both -> %s", okA, fpA, targetA, okB, fpB, targetB, v1)
	}
	if countTable(t, e, "assets") != 1 {
		t.Fatalf("assets after multi-source reuse = %d, want 1", countTable(t, e, "assets"))
	}

	// Changing the request key for the same source payload is a replay.
	respB2, outB2 := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "repair-b-key-2", fieldsB, img1)
	if respB2.StatusCode != 200 || e.data(respB2, outB2)["version_id"] != v1 {
		t.Fatalf("source B new request key = %d %v", respB2.StatusCode, outB2)
	}
	// Same source with changed content or metadata without explicit replace conflicts.
	changedContent := dailyUploadFields(img2, "source:B", "客厅沙发照")
	conflictContent, conflictContentOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "repair-b-key-3", changedContent, img2)
	if conflictContent.StatusCode != 409 || errCode(conflictContentOut) != "content_conflict" {
		t.Fatalf("source B changed content = %d %v", conflictContent.StatusCode, conflictContentOut)
	}
	changedMeta := dailyUploadFields(img1, "source:B", "同内容但换了客观摘要")
	conflictMeta, conflictMetaOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "repair-b-key-4", changedMeta, img1)
	if conflictMeta.StatusCode != 409 || errCode(conflictMetaOut) != "content_conflict" {
		t.Fatalf("source B changed metadata = %d %v", conflictMeta.StatusCode, conflictMetaOut)
	}
	if countTable(t, e, "assets") != 1 {
		t.Fatalf("conflicts created assets: %d", countTable(t, e, "assets"))
	}

	// Restart: mappings and fingerprints survive independently of in-memory
	// request receipts and still reject changed input under a fresh key.
	e.restartServer()
	respBAfterRestart, outBAfterRestart := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "repair-b-after-restart", fieldsB, img1)
	if respBAfterRestart.StatusCode != 200 || e.data(respBAfterRestart, outBAfterRestart)["version_id"] != v1 {
		t.Fatalf("source B replay after restart = %d %v", respBAfterRestart.StatusCode, outBAfterRestart)
	}
	conflictAfterRestart, conflictAfterRestartOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "repair-b-conflict-restart", changedContent, img2)
	if conflictAfterRestart.StatusCode != 409 || errCode(conflictAfterRestartOut) != "content_conflict" {
		t.Fatalf("source B conflict after restart = %d %v", conflictAfterRestart.StatusCode, conflictAfterRestartOut)
	}
	if countTable(t, e, "assets") != 1 {
		t.Fatalf("restart conflict created assets: %d", countTable(t, e, "assets"))
	}

	// Explicit replacement advances only source B's mapping; source A remains
	// an independent mapping to the immutable old version.
	replaceB := dailyUploadFields(img2, "source:B", "替换后的沙发照")
	replaceB["replace"] = "true"
	respRep, outRep := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "repair-b-replace", replaceB, img2)
	if respRep.StatusCode != 201 {
		t.Fatalf("source B explicit replace = %d %v", respRep.StatusCode, outRep)
	}
	v2 := e.data(respRep, outRep)["version_id"].(string)
	if e.data(respRep, outRep)["photo_id"] != photoID || v2 == v1 {
		t.Fatalf("source B replacement data = %v", e.data(respRep, outRep))
	}
	fpB2, targetB2, okB2 := mappingQuery("source:B")
	fpA2, targetA2, okA2 := mappingQuery("source:A")
	if !okB2 || targetB2 != v2 || fpB2 == fpB {
		t.Fatalf("source B mapping after replace = ok=%v fp=%q target=%s", okB2, fpB2, targetB2)
	}
	if !okA2 || targetA2 != v1 || fpA2 != fpA {
		t.Fatalf("source A mapping drifted after B replace = ok=%v fp=%q target=%s", okA2, fpA2, targetA2)
	}
	// Source A still replays its original immutable version with a new key,
	// and changed source A input still conflicts.
	respA3, outA3 := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "repair-a-new-key", fieldsA, img1)
	if respA3.StatusCode != 200 || e.data(respA3, outA3)["version_id"] != v1 {
		t.Fatalf("source A replay after B replace = %d %v", respA3.StatusCode, outA3)
	}
	conflictA, conflictAOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "repair-a-conflict", changedContent, img2)
	if conflictA.StatusCode != 409 || errCode(conflictAOut) != "content_conflict" {
		t.Fatalf("source A conflict = %d %v", conflictA.StatusCode, conflictAOut)
	}
	// A third source with the same current content gets its own mapping to v2.
	fieldsC := dailyUploadFields(img2, "source:C", "替换后的沙发照")
	respC, outC := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "repair-c-key", fieldsC, img2)
	if respC.StatusCode != 200 || e.data(respC, outC)["version_id"] != v2 {
		t.Fatalf("source C reuse = %d %v", respC.StatusCode, outC)
	}
	_, targetC, okC := mappingQuery("source:C")
	if !okC || targetC != v2 {
		t.Fatalf("source C mapping = ok=%v target=%s", okC, targetC)
	}
	if countTable(t, e, "assets") != 2 {
		t.Fatalf("final assets = %d, want 2 immutable versions", countTable(t, e, "assets"))
	}
	_ = cid
}

// TestV2R09RecallVerifiesOriginalBytes covers the second acceptance repair:
// version/delivery recall must verify the original bytes/digest and must never
// return a definite original when the stored file is corrupted or missing.
func TestV2R09RecallVerifiesOriginalBytes(t *testing.T) {
	e := setupV2Env(t)
	cid, albumID := e.createAlbumCID(tokOwnerA, "repair-original", "小蓝")
	img := makePNGFor(t, 16, 16, 10, 120, 210)
	resp, out := e.importDaily(albumID, tokOwnerA, "repair-orig-import", "source:orig", "厨房料理台前的照片", img)
	if resp.StatusCode != 201 {
		t.Fatalf("import = %d %v", resp.StatusCode, out)
	}
	versionID := e.data(resp, out)["version_id"].(string)
	bindingID, _ := e.bindHostVia(tokOwnerA, "repair-orig-bind", []map[string]any{
		{"album_id": albumID, "scopes": `["read"]`, "is_default": true},
	})
	insertDeliveryFixture(t, e, "dlv-orig", spaceA, cid, albumID, bindingID, versionID, "confirmed", int64(1000), int64(2000), 500)

	recallVersion := func(token string) map[string]any {
		r, o := e.do("POST", "/v2/albums/"+albumID+"/photos/search", token, "", map[string]any{
			"recall": map[string]any{"version_id": versionID},
		})
		if r.StatusCode != 200 {
			t.Fatalf("recall version = %d %v", r.StatusCode, o)
		}
		return e.data(r, o)
	}
	recallDelivery := func(token string) map[string]any {
		r, o := e.do("POST", "/v2/albums/"+albumID+"/photos/search", token, "", map[string]any{
			"recall": map[string]any{"delivery_id": "dlv-orig"},
		})
		if r.StatusCode != 200 {
			t.Fatalf("recall delivery = %d %v", r.StatusCode, o)
		}
		return e.data(r, o)
	}

	// Healthy original: both version and delivery recall confirm original.
	vOk := recallVersion(tokOwnerA)
	if vOk["match"] != "exact" || len(vOk["items"].([]any)) != 1 {
		t.Fatalf("healthy version recall = %v", vOk)
	}
	if item := vOk["items"].([]any)[0].(map[string]any); item["originality"] != "original" || item["visual_summary"] != "厨房料理台前的照片" {
		t.Fatalf("healthy version recall item = %v", item)
	}
	dOk := recallDelivery(tokOwnerA)
	if dOk["match"] != "exact" || len(dOk["items"].([]any)) != 1 {
		t.Fatalf("healthy delivery recall = %v", dOk)
	}
	dItem := dOk["items"].([]any)[0].(map[string]any)
	dPhoto := dItem["photo"].(map[string]any)
	if dItem["originality"] != "original" || dPhoto["originality"] != "original" || dPhoto["version_id"] != versionID {
		t.Fatalf("healthy delivery recall item = %v", dItem)
	}

	// Snapshot mutable tables to prove recall verification stays strictly read-only.
	before := map[string]int{
		"assets": countTable(t, e, "assets"), "deliveries": countTable(t, e, "deliveries"),
		"generations": countTable(t, e, "generations"), "operations": countTable(t, e, "operations"),
	}

	row, err := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, versionID)
	if err != nil {
		t.Fatal(err)
	}
	path, err := e.srv.v2.resolveStoredAsset(row)
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt bytes with another valid PNG: digest mismatch must not be original.
	if err := os.WriteFile(path, makePNGFor(t, 16, 16, 211, 22, 33), 0o644); err != nil {
		t.Fatal(err)
	}
	vCorrupt := recallVersion(tokOwnerA)
	if vCorrupt["match"] == "exact" || len(vCorrupt["items"].([]any)) != 1 {
		t.Fatalf("corrupt version recall = %v", vCorrupt)
	}
	vItem := vCorrupt["items"].([]any)[0].(map[string]any)
	if vItem["originality"] == "original" || vItem["originality"] != "unknown" || vItem["visual_summary"] != "" {
		t.Fatalf("corrupt version recall item = %v", vItem)
	}
	dCorrupt := recallDelivery(tokOwnerA)
	if dCorrupt["match"] == "exact" || len(dCorrupt["items"].([]any)) != 1 {
		t.Fatalf("corrupt delivery recall = %v", dCorrupt)
	}
	dCorruptItem := dCorrupt["items"].([]any)[0].(map[string]any)
	if dCorruptItem["originality"] != "unknown" || dCorruptItem["photo"].(map[string]any)["originality"] != "unknown" {
		t.Fatalf("corrupt delivery recall item = %v", dCorruptItem)
	}
	// Host view cannot receive a usable candidate ref for corrupted bytes.
	hostCorruptResp, hostCorruptOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost, "", map[string]any{
		"recall": map[string]any{"delivery_id": "dlv-orig"},
	})
	if hostCorruptResp.StatusCode != 200 {
		t.Fatalf("host corrupt recall = %d %v", hostCorruptResp.StatusCode, hostCorruptOut)
	}
	hostCorrupt := e.data(hostCorruptResp, hostCorruptOut)
	if hostCorrupt["match"] == "exact" || len(hostCorrupt["items"].([]any)) != 1 ||
		hostCorrupt["items"].([]any)[0].(map[string]any)["originality"] != "unknown" {
		t.Fatalf("host corrupt recall = %v", hostCorrupt)
	}
	// Missing original file is likewise unknown, not original.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	vMissing := recallVersion(tokOwnerA)
	if vMissing["match"] == "exact" || vMissing["items"].([]any)[0].(map[string]any)["originality"] != "unknown" {
		t.Fatalf("missing version recall = %v", vMissing)
	}
	dMissing := recallDelivery(tokOwnerA)
	if dMissing["match"] == "exact" || dMissing["items"].([]any)[0].(map[string]any)["originality"] != "unknown" {
		t.Fatalf("missing delivery recall = %v", dMissing)
	}
	for table, want := range before {
		if got := countTable(t, e, table); got != want {
			t.Fatalf("recall verification changed %s: %d -> %d", table, want, got)
		}
	}
}

func insertDeliveryTimes(t *testing.T, e *v2TestEnv, deliveryID, ownerID, characterID, albumID, bindingID, versionID string,
	status string, handedOff, confirmed any, createdMs, updatedMs int64) {
	t.Helper()
	var evidence any
	if status == "confirmed" || handedOff != nil || confirmed != nil {
		evidence = "channel"
	}
	if _, err := e.srv.v2.store.DB().Exec(
		`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
			kind, session_ref, status, evidence_level, handed_off_ms, confirmed_ms, created_ms, updated_ms)
		 VALUES (?,?,?,?,?,?, 'daily', 'sess-1', ?, ?, ?, ?, ?, ?)`,
		deliveryID, ownerID, characterID, albumID, bindingID, versionID, status, evidence, handedOff, confirmed, createdMs, updatedMs); err != nil {
		t.Fatalf("insert delivery fixture %s: %v", deliveryID, err)
	}
}

// TestV2R09RecallLatestUsesEffectiveDeliveryTime covers the third acceptance
// repair: latest recall ranks by effective delivery time (handoff time, or
// direct confirmation time), not task creation time; late confirmation and
// out-of-order async writes remain deterministic.
func TestV2R09RecallLatestUsesEffectiveDeliveryTime(t *testing.T) {
	e := setupV2Env(t)
	cid, albumID := e.createAlbumCID(tokOwnerA, "repair-latest", "小蓝")
	img := makePNGFor(t, 16, 16, 77, 88, 99)
	resp, out := e.importDaily(albumID, tokOwnerA, "repair-latest-import", "source:latest", "客厅里的照片", img)
	if resp.StatusCode != 201 {
		t.Fatalf("import = %d %v", resp.StatusCode, out)
	}
	versionID := e.data(resp, out)["version_id"].(string)
	bindingID, _ := e.bindHostVia(tokOwnerA, "repair-latest-bind", []map[string]any{
		{"album_id": albumID, "scopes": `["read"]`, "is_default": true},
	})
	// Reviewer reproduction: d1 created earlier but delivered later (handoff
	// 4000, confirmed 5000) while d2 was created later but delivered at 2000.
	insertDeliveryTimes(t, e, "dlv-repair-1", spaceA, cid, albumID, bindingID, versionID, "confirmed", int64(4000), int64(5000), 100, 5000)
	insertDeliveryTimes(t, e, "dlv-repair-2", spaceA, cid, albumID, bindingID, versionID, "confirmed", int64(2000), nil, 200, 3000)

	recallLatest := func(token string) map[string]any {
		r, o := e.do("POST", "/v2/albums/"+albumID+"/photos/search", token, "", map[string]any{
			"recall": map[string]any{"latest": true},
		})
		if r.StatusCode != 200 {
			t.Fatalf("recall latest = %d %v", r.StatusCode, o)
		}
		return e.data(r, o)
	}
	latest := recallLatest(tokOwnerA)
	if latest["match"] != "exact" || len(latest["items"].([]any)) != 1 ||
		latest["items"].([]any)[0].(map[string]any)["delivery_id"] != "dlv-repair-1" {
		t.Fatalf("latest by effective delivery time = %v, want dlv-repair-1", latest)
	}
	// Late confirmation on the older delivery must not change its effective
	// handoff time ordering.
	if _, err := e.srv.v2.store.DB().Exec(
		`UPDATE deliveries SET confirmed_ms = 9000, updated_ms = 9000 WHERE delivery_id = 'dlv-repair-2'`); err != nil {
		t.Fatal(err)
	}
	afterLateConfirm := recallLatest(tokOwnerA)
	if afterLateConfirm["items"].([]any)[0].(map[string]any)["delivery_id"] != "dlv-repair-1" {
		t.Fatalf("late confirmation reordered latest: %v", afterLateConfirm)
	}
	// Direct channel confirmation without handoff uses confirmed_ms: d3 is
	// created earliest but confirmed at 6000, so it is now latest.
	insertDeliveryTimes(t, e, "dlv-repair-3", spaceA, cid, albumID, bindingID, versionID, "confirmed", nil, int64(6000), 50, 6000)
	afterDirect := recallLatest(tokOwnerA)
	if afterDirect["items"].([]any)[0].(map[string]any)["delivery_id"] != "dlv-repair-3" {
		t.Fatalf("direct confirmed latest = %v, want dlv-repair-3", afterDirect)
	}
	// Equal effective time falls back to stable delivery-id ordering across repeated queries.
	insertDeliveryTimes(t, e, "dlv-repair-4", spaceA, cid, albumID, bindingID, versionID, "confirmed", int64(6000), nil, 300, 6000)
	firstTie := recallLatest(tokOwnerA)
	secondTie := recallLatest(tokOwnerA)
	firstID := firstTie["items"].([]any)[0].(map[string]any)["delivery_id"]
	secondID := secondTie["items"].([]any)[0].(map[string]any)["delivery_id"]
	if firstID != secondID || (firstID != "dlv-repair-3" && firstID != "dlv-repair-4") {
		t.Fatalf("tie ordering unstable: %v vs %v", firstID, secondID)
	}
	// Host only sees its own binding's deliveries.
	otherBinding := e.bindHostToken(tokHost2, tokOwnerA, "repair-other-bind", []map[string]any{
		{"album_id": albumID, "scopes": `["read"]`, "is_default": true},
	})
	_ = otherBinding
	insertDeliveryTimes(t, e, "dlv-repair-other", spaceA, cid, albumID, otherBinding, versionID, "confirmed", int64(8000), nil, 10, 8000)
	hostLatest := recallLatest(tokHost)
	if hostLatest["items"].([]any)[0].(map[string]any)["delivery_id"] == "dlv-repair-other" {
		t.Fatalf("host latest leaked another binding delivery")
	}
}
