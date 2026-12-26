package server

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestV2R08RevokePreconditionsReplayAndIsolation(t *testing.T) {
	e := setupV2Env(t)
	cid, albumID := e.createAlbumCID(tokOwnerA, "r08-create", "小蓝")
	imgA := makePNGFor(t, 16, 16, 11, 12, 13)
	imgB := makePNGFor(t, 16, 16, 21, 22, 23)
	imgC := makePNGFor(t, 16, 16, 31, 32, 33)

	respA, outA := e.importDaily(albumID, tokOwnerA, "r08-a", "src:a", "客厅沙发上的照片", imgA)
	if respA.StatusCode != 201 {
		t.Fatalf("import A = %d %v", respA.StatusCode, outA)
	}
	vA := e.data(respA, outA)["version_id"].(string)
	respB, outB := e.importDaily(albumID, tokOwnerA, "r08-b", "src:b", "卧室床边的照片", imgB)
	if respB.StatusCode != 201 {
		t.Fatalf("import B = %d %v", respB.StatusCode, outB)
	}
	vB := e.data(respB, outB)["version_id"].(string)
	// Replace A with C: A becomes archived revision 2, C current.
	repFields := dailyUploadFields(imgC, "src:c", "客厅沙发上的新照片")
	repFields["photo_id"] = e.data(respA, outA)["photo_id"].(string)
	respC, outC := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "r08-c", repFields, imgC)
	if respC.StatusCode != 201 {
		t.Fatalf("replace A with C = %d %v", respC.StatusCode, outC)
	}
	vC := e.data(respC, outC)["version_id"].(string)

	e.bindHostToken(tokHost2, tokOwnerA, "r08-host-bind", []map[string]any{
		{"album_id": albumID, "scopes": `["read"]`, "is_default": true},
	})
	pathB := "/v2/albums/" + albumID + "/photos/" + vB
	// Auth and validation.
	if r, o := rawJSON(e, "DELETE", pathB, "", "r08-noauth", nil, nil); r != 401 {
		t.Fatalf("revoke without auth = %d %v", r, o)
	}
	reqHost := e.albumRequest("DELETE", pathB, tokHost2, "r08-host", nil)
	reqHost.Header.Set("If-Match", `"1"`)
	if r, _ := e.doReq(reqHost); r.StatusCode != 403 {
		t.Fatalf("host revoke = %d, want 403", r.StatusCode)
	}
	reqLegacy := e.albumRequest("DELETE", pathB, tokLegacyOwnerA, "r08-legacy", nil)
	reqLegacy.Header.Set("If-Match", `"1"`)
	if r, _ := e.doReq(reqLegacy); r.StatusCode != 403 {
		t.Fatalf("legacy revoke = %d, want 403", r.StatusCode)
	}
	reqOther := e.albumRequest("DELETE", pathB, tokOwnerB, "r08-other", nil)
	reqOther.Header.Set("If-Match", `"1"`)
	if r, _ := e.doReq(reqOther); r.StatusCode != 404 {
		t.Fatalf("other space revoke = %d, want 404", r.StatusCode)
	}
	reqMissing := e.albumRequest("DELETE", "/v2/albums/"+albumID+"/photos/v-missing", tokOwnerA, "r08-missing", nil)
	reqMissing.Header.Set("If-Match", `"1"`)
	if r, _ := e.doReq(reqMissing); r.StatusCode != 404 {
		t.Fatalf("missing version revoke = %d, want 404", r.StatusCode)
	}
	if r, _ := e.do("DELETE", pathB, tokOwnerA, "", nil); r.StatusCode != 400 {
		t.Fatalf("revoke without key = %d, want 400", r.StatusCode)
	}
	req428 := e.albumRequest("DELETE", pathB, tokOwnerA, "r08-428", nil)
	if r, _ := e.doReq(req428); r.StatusCode != 428 {
		t.Fatalf("revoke without If-Match = %d, want 428", r.StatusCode)
	}
	reqBad := e.albumRequest("DELETE", pathB, tokOwnerA, "r08-bad", nil)
	reqBad.Header.Set("If-Match", `"abc"`)
	if r, _ := e.doReq(reqBad); r.StatusCode != 412 {
		t.Fatalf("revoke malformed If-Match = %d, want 412", r.StatusCode)
	}
	reqStale := e.albumRequest("DELETE", pathB, tokOwnerA, "r08-stale", nil)
	reqStale.Header.Set("If-Match", `"9"`)
	if r, _ := e.doReq(reqStale); r.StatusCode != 412 {
		t.Fatalf("revoke stale If-Match = %d, want 412", r.StatusCode)
	}
	if row, _ := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, vB); row.Availability != "current" {
		t.Fatalf("stale revoke changed row: %+v", row)
	}

	// Valid revoke removes only vB and returns removal/retention facts.
	reqOK := e.albumRequest("DELETE", pathB, tokOwnerA, "r08-revoke-b", nil)
	reqOK.Header.Set("If-Match", `"1"`)
	revResp, revOut := e.doReq(reqOK)
	if revResp.StatusCode != 200 {
		t.Fatalf("revoke B = %d %v", revResp.StatusCode, revOut)
	}
	revData := e.data(revResp, revOut)
	if revData["version_id"] != vB || revData["removed_at"] == "" {
		t.Fatalf("revoke response = %v", revData)
	}
	retention, _ := revData["retention"].(map[string]any)
	if retention == nil || retention["record"] != "minimum_history" {
		t.Fatalf("revoke retention = %v", revData["retention"])
	}
	rowB, _ := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, vB)
	if rowB.Availability != "removed" || rowB.Revision != 2 {
		t.Fatalf("revoked row = %+v", rowB)
	}
	if st, _, _, _ := e.previewMedia(albumID, vB, tokOwnerA); st != 410 {
		t.Fatalf("preview revoked = %d, want 410", st)
	}
	// Search excludes the removed photo (normal search) but exact recall reports removed.
	sResp, sOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"keywords": []string{"卧室床边"}},
	})
	sd := e.data(sResp, sOut)
	if sd["match"] != "none" || len(sd["items"].([]any)) != 0 {
		t.Fatalf("removed photo still found in search: %v", sd)
	}
	srResp, srOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"recall": map[string]any{"version_id": vB},
	})
	srd := e.data(srResp, srOut)
	if srd["match"] != "none" || len(srd["items"].([]any)) != 1 {
		t.Fatalf("removed exact recall = %v", srd)
	}
	item := srd["items"].([]any)[0].(map[string]any)
	if item["originality"] != "removed" || item["availability"] != "removed" {
		t.Fatalf("removed recall item = %v", item)
	}

	// Replay returns original removed_at without restoring or creating another write.
	replayReq := e.albumRequest("DELETE", pathB, tokOwnerA, "r08-revoke-b", nil)
	replayReq.Header.Set("If-Match", `"1"`)
	replayResp, replayOut := e.doReq(replayReq)
	if replayResp.StatusCode != 200 || replayResp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("revoke replay = %d header=%q out=%v", replayResp.StatusCode, replayResp.Header.Get("Idempotency-Replayed"), replayOut)
	}
	if e.data(replayResp, replayOut)["removed_at"] != revData["removed_at"] {
		t.Fatalf("replay removed_at changed: %v vs %v", e.data(replayResp, replayOut), revData)
	}
	againB, _ := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, vB)
	if againB.Availability != "removed" || againB.Revision != rowB.Revision {
		t.Fatalf("replay restored or changed revoked row: %+v", againB)
	}
	if st, _, _, _ := e.previewMedia(albumID, vB, tokOwnerA); st != 410 {
		t.Fatalf("preview after replay = %d, want 410", st)
	}
	// Replay with a different condition under the same key conflicts.
	diffReq := e.albumRequest("DELETE", pathB, tokOwnerA, "r08-revoke-b", nil)
	diffReq.Header.Set("If-Match", `"2"`)
	if r, o := e.doReq(diffReq); r.StatusCode != 409 || errCode(o) != "key_conflict" {
		t.Fatalf("same key different condition = %d %v", r.StatusCode, o)
	}
	// New key cannot revive or silently repeat a removed version.
	newReq := e.albumRequest("DELETE", pathB, tokOwnerA, "r08-again", nil)
	newReq.Header.Set("If-Match", `"2"`)
	if r, o := e.doReq(newReq); r.StatusCode != 409 || errCode(o) != "already_removed" {
		t.Fatalf("new key on removed = %d %v", r.StatusCode, o)
	}

	// Revoking archived vA removes only vA; current replacement vC stays intact.
	oldReq := e.albumRequest("DELETE", "/v2/albums/"+albumID+"/photos/"+vA, tokOwnerA, "r08-revoke-a", nil)
	oldReq.Header.Set("If-Match", `"2"`)
	if r, o := e.doReq(oldReq); r.StatusCode != 200 {
		t.Fatalf("revoke archived vA = %d %v", r.StatusCode, o)
	}
	if st, _, _, _ := e.previewMedia(albumID, vA, tokOwnerA); st != 410 {
		t.Fatalf("archived revoked preview = %d, want 410", st)
	}
	cRow, err := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, vC)
	if err != nil || cRow.Availability != "current" {
		t.Fatalf("vC affected by revoking vA: %+v err=%v", cRow, err)
	}
	stC, _, bodyC, _ := e.previewMedia(albumID, vC, tokOwnerA)
	if stC != 200 || string(bodyC) != string(imgC) {
		t.Fatalf("vC preview after revoking vA = %d len=%d", stC, len(bodyC))
	}
	// Revoking vC only deletes its own bytes and leaves vA history rows.
	curCReq := e.albumRequest("DELETE", "/v2/albums/"+albumID+"/photos/"+vC, tokOwnerA, "r08-revoke-c", nil)
	curCReq.Header.Set("If-Match", `"1"`)
	if r, o := e.doReq(curCReq); r.StatusCode != 200 {
		t.Fatalf("revoke vC = %d %v", r.StatusCode, o)
	}
	if rowB2, _ := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, vB); rowB2.Availability != "removed" || rowB2.Revision != 2 {
		t.Fatalf("revoking vC touched vB: %+v", rowB2)
	}
	if countTable(t, e, "assets") != 3 {
		t.Fatalf("asset history rows changed")
	}
	_ = cid
}

func rawJSON(e *v2TestEnv, method, path, token, key string, body any, headers map[string]string) (int, map[string]any) {
	e.t.Helper()
	req := e.albumRequest(method, path, token, key, body)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, out := e.doReq(req)
	return resp.StatusCode, out
}

func insertDeliveryFixture(t *testing.T, e *v2TestEnv, deliveryID, ownerID, characterID, albumID, bindingID, versionID, status string, handedOff, confirmed any, createdMs int64) {
	t.Helper()
	var evidence any
	if status == "confirmed" || handedOff != nil || confirmed != nil {
		evidence = "channel"
	}
	if _, err := e.srv.v2.store.DB().Exec(
		`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
			kind, session_ref, status, evidence_level, handed_off_ms, confirmed_ms, created_ms, updated_ms)
		 VALUES (?,?,?,?,?,?, 'daily', 'sess-1', ?, ?, ?, ?, ?, ?)`,
		deliveryID, ownerID, characterID, albumID, bindingID, versionID, status, evidence, handedOff, confirmed, createdMs, createdMs); err != nil {
		t.Fatalf("insert delivery fixture %s: %v", deliveryID, err)
	}
}

func TestV2R09SearchAuthorizationIsolationAndReadOnly(t *testing.T) {
	e := setupV2Env(t)
	cid, albumID := e.createAlbumCID(tokOwnerA, "r09-create", "小蓝")

	imgMirror := makePNGFor(t, 16, 16, 41, 42, 43)
	mirrorFields := dailyUploadFields(imgMirror, "src:mirror", "卧室里对镜拍的半身照")
	mirrorFields["view"] = "mirror"
	mirrorFields["room"] = "home"
	mirrorFields["time_slot"] = "day"
	mirrorFields["scene_tag"] = "bed"
	mirrorFields["outfit_id"] = "coat"
	mirrorFields["tags"] = []string{"mirror", "bed"}
	mirrorFields["character_note"] = "秘密性格备注"
	mResp, mOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "r09-mirror", mirrorFields, imgMirror)
	if mResp.StatusCode != 201 {
		t.Fatalf("import mirror = %d %v", mResp.StatusCode, mOut)
	}
	vMirror := e.data(mResp, mOut)["version_id"].(string)

	imgSelfie := makePNGFor(t, 16, 16, 51, 52, 53)
	selfieFields := dailyUploadFields(imgSelfie, "src:selfie", "卧室里自拍的笑脸")
	selfieFields["view"] = "selfie"
	selfieFields["room"] = "home"
	selfieFields["time_slot"] = "day"
	selfieFields["scene_tag"] = "bed"
	selfieFields["tags"] = []string{"selfie", "bed"}
	_ = selfieFields
	sResp, sOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "r09-selfie", selfieFields, imgSelfie)
	if sResp.StatusCode != 201 {
		t.Fatalf("import selfie = %d %v", sResp.StatusCode, sOut)
	}
	vSelfie := e.data(sResp, sOut)["version_id"].(string)

	imgOld := makePNGFor(t, 16, 16, 61, 62, 63)
	oldFields := dailyUploadFields(imgOld, "src:old", "厨房料理台前切水果的旧照")
	oldFields["tags"] = []string{"kitchen"}
	oResp, oOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "r09-old", oldFields, imgOld)
	if oResp.StatusCode != 201 {
		t.Fatalf("import old = %d %v", oResp.StatusCode, oOut)
	}
	vOld := e.data(oResp, oOut)["version_id"].(string)

	imgTry := makePNGFor(t, 16, 16, 71, 72, 73)
	tryFields := map[string]any{
		"source_ref": "src:tryon", "purpose": "try_on", "outfit_id": "dress",
		"sha256": sha256HexBytes(imgTry), "visual_summary": "试穿连衣裙对镜",
		"view": "mirror", "tags": []string{"try_on", "dress"},
	}
	tResp, tOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "r09-tryon", tryFields, imgTry)
	if tResp.StatusCode != 201 {
		t.Fatalf("import try_on = %d %v", tResp.StatusCode, tOut)
	}
	vTry := e.data(tResp, tOut)["version_id"].(string)

	imgRef := makePNGFor(t, 16, 16, 81, 82, 83)
	refFields := map[string]any{
		"source_ref": "src:ref", "purpose": "reference",
		"sha256": sha256HexBytes(imgRef), "visual_summary": "厨房机位空镜",
		"scene_id": "kitchen", "camera_id": "cam01", "references_kind": "scene_camera",
		"tags": []string{"kitchen", "mirror"},
	}
	delete(refFields, "references_kind")
	refFields["reference_kind"] = "scene_camera"
	refResp, refOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "r09-ref", refFields, imgRef)
	if refResp.StatusCode != 201 {
		t.Fatalf("import reference = %d %v", refResp.StatusCode, refOut)
	}
	vRef := e.data(refResp, refOut)["version_id"].(string)

	// Authorization: manager works; unbound host is refused; host with empty
	// grants is hidden; granted host reads without management fields; revoked
	// grant is hidden again.
	if r, o := e.do("POST", "/v2/albums/"+albumID+"/photos/search", "", "", map[string]any{}); r.StatusCode != 401 {
		t.Fatalf("no-auth search = %d %v", r.StatusCode, o)
	}
	if r, o := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokLegacyOwnerA, "", map[string]any{}); r.StatusCode != 403 {
		t.Fatalf("legacy search = %d %v", r.StatusCode, o)
	}
	if r, o := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost, "", map[string]any{}); r.StatusCode != 403 || errCode(o) != "binding_required" {
		t.Fatalf("unbound host search = %d %v", r.StatusCode, o)
	}
	bindingID := e.bindHostToken(tokHost2, tokOwnerA, "r09-bind-empty", []map[string]any{})
	if r, o := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost2, "", map[string]any{}); r.StatusCode != 404 {
		t.Fatalf("empty-grant host search = %d %v", r.StatusCode, o)
	}
	e.replaceGrants(tokOwnerA, bindingID, "r09-grant-read", []map[string]any{
		{"album_id": albumID, "scopes": `["read"]`, "is_default": true},
	})
	hostResp, hostOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost2, "", map[string]any{})
	if hostResp.StatusCode != 200 {
		t.Fatalf("granted host search = %d %v", hostResp.StatusCode, hostOut)
	}
	hostData := e.data(hostResp, hostOut)
	if hostData["visible_count"].(float64) != 4 {
		t.Fatalf("host visible_count = %v, want 4 formal current photos", hostData["visible_count"])
	}
	hostItems := hostData["items"].([]any)
	if len(hostItems) != 3 {
		t.Fatalf("host daily search item count = %d, want 3", len(hostItems))
	}
	for _, raw := range hostItems {
		it := raw.(map[string]any)
		if _, has := it["character_note"]; has {
			t.Fatalf("host view leaks character_note: %v", it)
		}
		if _, has := it["revision"]; has {
			t.Fatalf("host view leaks revision: %v", it)
		}
		if it["version_id"] == vTry || it["version_id"] == vRef {
			t.Fatalf("default daily search leaked try_on/reference: %v", it)
		}
	}
	// Host search keyword equal to note text must not match and must not echo it.
	noteHostResp, noteHostOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost2, "", map[string]any{
		"must": map[string]any{"keywords": []string{"秘密性格备注"}},
	})
	noteHostData := e.data(noteHostResp, noteHostOut)
	if noteHostData["match"] != "none" || len(noteHostData["items"].([]any)) != 0 {
		t.Fatalf("host note text matched: %v", noteHostData)
	}
	if strings.Contains(canonicalJSON(noteHostData["items"]), "秘密性格备注") {
		t.Fatalf("host response echo note in items")
	}
	// Revoked grant hides the album again.
	e.revokeGrant(tokOwnerA, bindingID, albumID, "r09-revoke")
	if r, o := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost2, "", map[string]any{}); r.StatusCode != 404 {
		t.Fatalf("revoked host search = %d %v", r.StatusCode, o)
	}

	// Manager search: empty default daily returns daily only, never reference/try_on.
	before := map[string]int{
		"assets": countTable(t, e, "assets"), "deliveries": countTable(t, e, "deliveries"),
		"generations": countTable(t, e, "generations"), "operations": countTable(t, e, "operations"),
	}
	var charUpdated int64
	if err := e.srv.v2.store.DB().QueryRow(`SELECT updated_ms FROM characters WHERE character_id = ?`, cid).Scan(&charUpdated); err != nil {
		t.Fatal(err)
	}
	baseResp, baseOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{})
	baseData := e.data(baseResp, baseOut)
	if baseData["visible_count"].(float64) != 4 || len(baseData["items"].([]any)) != 3 {
		t.Fatalf("manager base search = %v", baseData)
	}
	for _, raw := range baseData["items"].([]any) {
		it := raw.(map[string]any)
		if it["version_id"] == vTry || it["version_id"] == vRef {
			t.Fatalf("manager default search leaked non-daily asset: %v", it)
		}
	}
	if r, o := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{"purpose": "reference"}); r.StatusCode != 422 || errField(o) != "purpose" {
		t.Fatalf("reference purpose search = %d %v", r.StatusCode, o)
	}
	// Try-on search returns only try_on, and does not alter formal state.
	tryResp, tryOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{"purpose": "try_on"})
	tryData := e.data(tryResp, tryOut)
	tryItems := tryData["items"].([]any)
	if len(tryItems) != 1 || tryItems[0].(map[string]any)["version_id"] != vTry {
		t.Fatalf("try_on search = %v", tryData)
	}
	if len(tryData["alternatives"].([]any)) != 0 {
		t.Fatalf("unexpected alternatives: %v", tryData)
	}
	// Reference isolation even with matching tag/keyword.
	refSearchResp, refSearchOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"tags": []string{"kitchen"}, "keywords": []string{"空镜"}},
	})
	refSearchData := e.data(refSearchResp, refSearchOut)
	if len(refSearchData["items"].([]any)) != 0 || refSearchData["match"] != "none" {
		t.Fatalf("reference leaked into search: %v", refSearchData)
	}
	if strings.Contains(canonicalJSON(refSearchData), vRef) {
		t.Fatalf("reference id leaked")
	}

	// Manager view includes character_note and revision; note is never matching evidence.
	mgrNoteResp, mgrNoteOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"keywords": []string{"对镜"}},
	})
	mgrNoteData := e.data(mgrNoteResp, mgrNoteOut)
	if mgrNoteData["match"] != "exact" || len(mgrNoteData["items"].([]any)) != 1 {
		t.Fatalf("manager keyword search = %v", mgrNoteData)
	}
	mgrItem := mgrNoteData["items"].([]any)[0].(map[string]any)
	if mgrItem["version_id"] != vMirror || mgrItem["character_note"] != "秘密性格备注" || mgrItem["revision"].(float64) != 1 || mgrItem["availability"] != "current" {
		t.Fatalf("manager item = %v", mgrItem)
	}
	mgrNoteOnlyResp, mgrNoteOnlyOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"keywords": []string{"秘密性格备注"}},
	})
	if d := e.data(mgrNoteOnlyResp, mgrNoteOnlyOut); d["match"] != "none" || len(d["items"].([]any)) != 0 {
		t.Fatalf("character_note participated in matching: %v", d)
	}
	// Exact filter must all match; prefer only orders.
	filterResp, filterOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"scene_tag": "bed", "room": "home", "time_slot": "day", "view": "mirror", "outfit_id": "coat", "tags": []string{"mirror"}, "keywords": []string{"对镜"}},
	})
	filterData := e.data(filterResp, filterOut)
	if filterData["match"] != "exact" || len(filterData["items"].([]any)) != 1 || filterData["items"].([]any)[0].(map[string]any)["version_id"] != vMirror {
		t.Fatalf("multi-condition exact search = %v", filterData)
	}
	if len(filterData["missing"].([]any)) != 0 {
		t.Fatalf("exact search missing = %v", filterData["missing"])
	}
	// Unknown or contradicted condition is never dropped.
	unknownResp, unknownOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"room": "attic"},
	})
	unknownData := e.data(unknownResp, unknownOut)
	if unknownData["match"] != "insufficient_evidence" || len(unknownData["items"].([]any)) != 0 {
		t.Fatalf("unknown room matched: %v", unknownData)
	}
	missingAny := unknownData["missing"].([]any)
	if len(missingAny) == 0 || missingAny[0] != "room:attic" {
		t.Fatalf("unknown condition dropped from missing: %v", unknownData)
	}

	// Read-only guarantee: two consecutive queries change no business rows.
	if _, _ = e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{"must": map[string]any{"keywords": []string{"对镜"}}}); true {
	}
	repeatResp, repeatOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"keywords": []string{"对镜"}},
	})
	if canonicalJSON(e.data(repeatResp, repeatOut)) != canonicalJSON(mgrNoteData) {
		t.Fatalf("repeat query result changed")
	}
	for k, v := range before {
		if got := countTable(t, e, k); got != v {
			t.Fatalf("search changed %s count: %d -> %d", k, v, got)
		}
	}
	var charUpdatedAfter int64
	if err := e.srv.v2.store.DB().QueryRow(`SELECT updated_ms FROM characters WHERE character_id = ?`, cid).Scan(&charUpdatedAfter); err != nil {
		t.Fatal(err)
	}
	if charUpdatedAfter != charUpdated {
		t.Fatalf("search changed character state: %d -> %d", charUpdated, charUpdatedAfter)
	}

	// Album with only a selfie: asking for mirror must not match, alternatives
	// describe the difference when explicitly requested.
	_, album2 := e.createAlbumCID(tokOwnerA, "r09-album2", "小白")
	imgSelfie2 := makePNGFor(t, 16, 16, 91, 92, 93)
	sf2 := dailyUploadFields(imgSelfie2, "src:selfie2", "阳台上的自拍照")
	sf2["view"] = "selfie"
	sf2["scene_tag"] = "balcony"
	sf2Resp, sf2Out := e.uploadPath("/v2/albums/"+album2+"/photo-versions", tokOwnerA, "r09-selfie2", sf2, imgSelfie2)
	if sf2Resp.StatusCode != 201 {
		t.Fatalf("import selfie2 = %d %v", sf2Resp.StatusCode, sf2Out)
	}
	vSelfie2 := e.data(sf2Resp, sf2Out)["version_id"].(string)
	selfieOnlyResp, selfieOnlyOut := e.do("POST", "/v2/albums/"+album2+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"view": "mirror"},
	})
	selfieOnlyData := e.data(selfieOnlyResp, selfieOnlyOut)
	if selfieOnlyData["match"] != "none" || len(selfieOnlyData["items"].([]any)) != 0 {
		t.Fatalf("selfie matched mirror request: %v", selfieOnlyData)
	}
	altResp, altOut := e.do("POST", "/v2/albums/"+album2+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"view": "mirror"}, "allow_alternatives": true,
	})
	altData := e.data(altResp, altOut)
	alts := altData["alternatives"].([]any)
	if len(alts) != 1 {
		t.Fatalf("expected selfie alternative, got %v", altData)
	}
	altItem := alts[0].(map[string]any)
	if altItem["version_id"] != vSelfie2 {
		t.Fatalf("wrong alternative: %v", altItem)
	}
	diffJSON, _ := json.Marshal(altItem["differences"])
	if !strings.Contains(string(diffJSON), "view:mirror") {
		t.Fatalf("alternative missing difference: %v", altItem)
	}
	// Old photo with unknown view metadata cannot prove a mirror match.
	_, album3 := e.createAlbumCID(tokOwnerA, "r09-album3", "小黑")
	imgOld3 := makePNGFor(t, 16, 16, 94, 95, 96)
	old3Fields := dailyUploadFields(imgOld3, "src:old3", "一张没有制作信息的旧照")
	old3Resp, old3Out := e.uploadPath("/v2/albums/"+album3+"/photo-versions", tokOwnerA, "r09-old3", old3Fields, imgOld3)
	if old3Resp.StatusCode != 201 {
		t.Fatalf("import old3 = %d %v", old3Resp.StatusCode, old3Out)
	}
	unknownViewResp, unknownViewOut := e.do("POST", "/v2/albums/"+album3+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"view": "mirror"},
	})
	unknownViewData := e.data(unknownViewResp, unknownViewOut)
	if unknownViewData["match"] != "insufficient_evidence" || len(unknownViewData["items"].([]any)) != 0 {
		t.Fatalf("unknown view metadata result = %v", unknownViewData)
	}
	_ = vOld
	_ = vSelfie
}

func TestV2R09PaginationPreferHistoryAndRecall(t *testing.T) {
	e := setupV2Env(t)
	cid, albumID := e.createAlbumCID(tokOwnerA, "r09-page", "小蓝")
	var versions []string
	var photos []string
	var summaries []string
	for i := 1; i <= 5; i++ {
		img := makePNGFor(t, 16, 16, byte(100+i), byte(20+i), byte(30+i))
		fields := dailyUploadFields(img, "src:page:"+string(rune('0'+i)), "照片"+string(rune('0'+i))+"沙发日常")
		fields["scene_tag"] = "sofa"
		fields["room"] = "home"
		fields["tags"] = []string{"sofa", "common"}
		if i == 1 {
			fields["tags"] = []string{"sofa", "common", "warm"}
		}
		resp, out := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "page-k"+string(rune('0'+i)), fields, img)
		if resp.StatusCode != 201 {
			t.Fatalf("import page %d = %d %v", i, resp.StatusCode, out)
		}
		d := e.data(resp, out)
		versions = append(versions, d["version_id"].(string))
		photos = append(photos, d["photo_id"].(string))
		summaries = append(summaries, "照片"+string(rune('0'+i))+"沙发日常")
	}
	binding1, _ := e.bindHostVia(tokOwnerA, "page-host1", []map[string]any{
		{"album_id": albumID, "scopes": `["read"]`, "is_default": true},
	})
	binding2 := e.bindHostToken(tokHost2, tokOwnerA, "page-host2", []map[string]any{
		{"album_id": albumID, "scopes": `["read"]`, "is_default": true},
	})

	// Prefer only orders; one warm tag wins without excluding others.
	prefResp, prefOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"scene_tag": "sofa"}, "prefer": map[string]any{"tags": []string{"warm"}}, "limit": 10,
	})
	prefData := e.data(prefResp, prefOut)
	prefItems := prefData["items"].([]any)
	if len(prefItems) != 5 || prefItems[0].(map[string]any)["version_id"] != versions[0] {
		t.Fatalf("prefer ordering = %v", prefData)
	}

	// History filter and stable ordering after reliable share evidence.
	insertDeliveryFixture(t, e, "dlv-shared", spaceA, cid, albumID, binding1, versions[2], "confirmed", int64(1000), int64(2000), 300)
	insertDeliveryFixture(t, e, "dlv-latest", spaceA, cid, albumID, binding2, versions[3], "confirmed", int64(1500), int64(2500), 400)
	histResp, histOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"scene_tag": "sofa"}, "limit": 10,
	})
	histData := e.data(histResp, histOut)
	histItems := histData["items"].([]any)
	if len(histItems) != 5 {
		t.Fatalf("history search items = %d", len(histItems))
	}
	sharedSeen := map[string]bool{}
	for i, raw := range histItems {
		it := raw.(map[string]any)
		if i < 3 {
			if it["history"] != "unshared" {
				t.Fatalf("item %d should be unshared: %v", i, it)
			}
		} else {
			if it["history"] != "shared" {
				t.Fatalf("item %d should be shared: %v", i, it)
			}
			sharedSeen[it["version_id"].(string)] = true
		}
	}
	if !sharedSeen[versions[2]] || !sharedSeen[versions[3]] {
		t.Fatalf("shared versions ordering/history = %v", histItems)
	}
	unsharedResp, unsharedOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"scene_tag": "sofa"}, "history": "unshared", "limit": 10,
	})
	if items := e.data(unsharedResp, unsharedOut)["items"].([]any); len(items) != 3 {
		// versions[3] also has delivery evidence (dlv-latest), so 3 remain unshared.
		t.Fatalf("unshared filter items = %d, want 3", len(items))
	}
	sharedResp, sharedOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"scene_tag": "sofa"}, "history": "shared", "limit": 10,
	})
	sharedItems := e.data(sharedResp, sharedOut)["items"].([]any)
	if len(sharedItems) != 2 {
		t.Fatalf("shared filter items = %d, want 2", len(sharedItems))
	}

	// Stable pagination and cursor binding.
	page1Resp, page1Out := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"scene_tag": "sofa"}, "limit": 2,
	})
	page1 := e.data(page1Resp, page1Out)
	cursor1, _ := page1["next_cursor"].(string)
	if len(page1["items"].([]any)) != 2 || cursor1 == "" {
		t.Fatalf("page1 = %v", page1)
	}
	page2Resp, page2Out := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"scene_tag": "sofa"}, "limit": 2, "cursor": cursor1,
	})
	page2 := e.data(page2Resp, page2Out)
	cursor2, _ := page2["next_cursor"].(string)
	if len(page2["items"].([]any)) != 2 || cursor2 == "" {
		t.Fatalf("page2 = %v", page2)
	}
	page3Resp, page3Out := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"scene_tag": "sofa"}, "limit": 2, "cursor": cursor2,
	})
	page3 := e.data(page3Resp, page3Out)
	if len(page3["items"].([]any)) != 1 || page3["next_cursor"] != "" {
		t.Fatalf("page3 = %v", page3)
	}
	fullResp, fullOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"scene_tag": "sofa"}, "limit": 10,
	})
	fullItems := e.data(fullResp, fullOut)["items"].([]any)
	var paged []string
	for _, page := range []map[string]any{page1, page2, page3} {
		for _, raw := range page["items"].([]any) {
			paged = append(paged, raw.(map[string]any)["version_id"].(string))
		}
	}
	if len(paged) != 5 {
		t.Fatalf("paged ids = %v", paged)
	}
	for i, raw := range fullItems {
		if raw.(map[string]any)["version_id"].(string) != paged[i] {
			t.Fatalf("pagination order drifted at %d: %v vs %v", i, paged, fullItems)
		}
	}
	// Cursor bound to filters and scope.
	mismatchResp, mismatchOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"room": "home"}, "limit": 2, "cursor": cursor1,
	})
	if mismatchResp.StatusCode != 409 || errCode(mismatchOut) != "stale_cursor" {
		t.Fatalf("cursor with changed filter = %d %v", mismatchResp.StatusCode, mismatchOut)
	}
	badCursorResp, badCursorOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"scene_tag": "sofa"}, "cursor": "not-a-cursor",
	})
	if badCursorResp.StatusCode != 409 || errCode(badCursorOut) != "stale_cursor" {
		t.Fatalf("invalid cursor = %d %v", badCursorResp.StatusCode, badCursorOut)
	}

	// Delivery recall: original with its own binding, hidden from another binding.
	recallResp, recallOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"recall": map[string]any{"delivery_id": "dlv-shared"},
	})
	recallData := e.data(recallResp, recallOut)
	if recallData["match"] != "exact" || len(recallData["items"].([]any)) != 1 {
		t.Fatalf("manager delivery recall = %v", recallData)
	}
	recallItem := recallData["items"].([]any)[0].(map[string]any)
	if recallItem["delivery_id"] != "dlv-shared" || recallItem["originality"] != "original" || recallItem["status"] != "confirmed" {
		t.Fatalf("delivery recall item = %v", recallItem)
	}
	recallPhoto := recallItem["photo"].(map[string]any)
	if recallPhoto["version_id"] != versions[2] || recallPhoto["history"] != "shared" {
		t.Fatalf("delivery recall photo = %v", recallPhoto)
	}
	hostOwnResp, hostOwnOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost, "", map[string]any{
		"recall": map[string]any{"delivery_id": "dlv-shared"},
	})
	hostOwnData := e.data(hostOwnResp, hostOwnOut)
	if hostOwnData["match"] != "exact" || len(hostOwnData["items"].([]any)) != 1 {
		t.Fatalf("own binding recall = %v", hostOwnData)
	}
	if _, has := hostOwnData["items"].([]any)[0].(map[string]any)["photo"].(map[string]any)["character_note"]; has {
		t.Fatalf("host recall leaked note")
	}
	otherHostResp, otherHostOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost2, "", map[string]any{
		"recall": map[string]any{"delivery_id": "dlv-shared"},
	})
	otherHostData := e.data(otherHostResp, otherHostOut)
	if otherHostData["match"] != "none" || len(otherHostData["items"].([]any)) != 0 {
		t.Fatalf("other host recall leaked delivery: %v", otherHostData)
	}
	if strings.Contains(canonicalJSON(otherHostData), "dlv-shared") || strings.Contains(canonicalJSON(otherHostData), versions[2]) {
		t.Fatalf("other host recall leaked references")
	}
	latestResp, latestOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"recall": map[string]any{"latest": true},
	})
	latestData := e.data(latestResp, latestOut)
	if latestData["match"] != "exact" || len(latestData["items"].([]any)) != 1 ||
		latestData["items"].([]any)[0].(map[string]any)["delivery_id"] != "dlv-latest" {
		t.Fatalf("latest recall = %v", latestData)
	}
	// Clues recall only produces similar candidates, never original.
	cluesResp, cluesOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"recall": map[string]any{"clues": map[string]any{"keywords": []string{"照片1"}}},
	})
	cluesData := e.data(cluesResp, cluesOut)
	if cluesData["match"] != "insufficient_evidence" || len(cluesData["items"].([]any)) != 1 {
		t.Fatalf("clues recall = %v", cluesData)
	}
	if cluesData["items"].([]any)[0].(map[string]any)["originality"] != "similar" {
		t.Fatalf("clues originality = %v", cluesData["items"])
	}

	// Replace one photo, then exact recall finds the archived old version while
	// normal search only shows the new current version.
	replacementImg := makePNGFor(t, 16, 16, 222, 111, 55)
	repFields := dailyUploadFields(replacementImg, "src:replace-old", "替换后的新沙发照")
	repFields["photo_id"] = photos[0]
	repResp, repOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "page-replace", repFields, replacementImg)
	if repResp.StatusCode != 201 {
		t.Fatalf("replace page photo = %d %v", repResp.StatusCode, repOut)
	}
	newVersion := e.data(repResp, repOut)["version_id"].(string)
	normalResp, normalOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"keywords": []string{"照片1沙发日常"}}, "limit": 10,
	})
	if d := e.data(normalResp, normalOut); len(d["items"].([]any)) != 0 {
		t.Fatalf("normal search returned replaced old version: %v", d)
	}
	oldExactResp, oldExactOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"recall": map[string]any{"version_id": versions[0]},
	})
	oldExactData := e.data(oldExactResp, oldExactOut)
	if oldExactData["match"] != "exact" || len(oldExactData["items"].([]any)) != 1 {
		t.Fatalf("exact old version recall = %v", oldExactData)
	}
	oldItem := oldExactData["items"].([]any)[0].(map[string]any)
	if oldItem["version_id"] != versions[0] || oldItem["originality"] != "original" || oldItem["availability"] != "archived" || oldItem["visual_summary"] != summaries[0] {
		t.Fatalf("old version recall item = %v", oldItem)
	}
	newExactResp, newExactOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"recall": map[string]any{"version_id": newVersion},
	})
	newItem := e.data(newExactResp, newExactOut)["items"].([]any)[0].(map[string]any)
	if newItem["visual_summary"] != "替换后的新沙发照" || newItem["availability"] != "current" {
		t.Fatalf("new version exact recall = %v", newItem)
	}
}
