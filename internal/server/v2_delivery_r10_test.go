package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func testBaseMs() int64 {
	return time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC).UnixMilli()
}

func TestV2R10CreateDeliveryAuthValidationReplayAndContext(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	useFakeClock(e, base)
	cid, albumID := e.createAlbumCID(tokOwnerA, "d-r10", "小蓝")
	v1, _, _ := e.uploadDailyAsset(albumID, "d-r10-up1", "src:d1", "卧室对镜", 200, 10, 10)
	v2, _, _ := e.uploadDailyAsset(albumID, "d-r10-up2", "src:d2", "客厅沙发", 10, 200, 10)
	v3, _, _ := e.uploadDailyAsset(albumID, "d-r10-up3", "src:d3", "厨房料理", 10, 10, 200)
	_, _, _ = e.uploadTryOnAsset(albumID, "d-r10-uptry", "src:try", "coat", 90, 120, 150)
	refImg := makePNGFor(t, 16, 16, 33, 44, 55)
	refFields := map[string]any{
		"source_ref": "src:ref", "purpose": "reference", "sha256": sha256HexBytes(refImg),
		"visual_summary": "机位空镜", "scene_id": "kitchen", "camera_id": "cam01",
	}
	refResp, refOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "d-r10-upref", refFields, refImg)
	if refResp.StatusCode != 201 {
		t.Fatalf("import reference = %d %v", refResp.StatusCode, refOut)
	}
	vRef := e.data(refResp, refOut)["version_id"].(string)

	validBody := deliveryCreateBody(v1, "daily", "sess-1", "", 1)
	// Identity / authorization checks happen before idempotency key and replay.
	if r, o := e.do("POST", "/v2/albums/"+albumID+"/deliveries", "", "auth-none", validBody); r.StatusCode != 401 {
		t.Fatalf("no auth R10 = %d %v", r.StatusCode, o)
	}
	if r, o := e.do("POST", "/v2/albums/"+albumID+"/deliveries", tokLegacyOwnerA, "auth-legacy", validBody); r.StatusCode != 403 {
		t.Fatalf("legacy R10 = %d %v", r.StatusCode, o)
	}
	if r, o := e.do("POST", "/v2/albums/"+albumID+"/deliveries", tokOwnerA, "auth-admin", validBody); r.StatusCode != 403 {
		t.Fatalf("admin R10 = %d %v", r.StatusCode, o)
	}
	if r, o := e.do("POST", "/v2/albums/"+albumID+"/deliveries", tokHost, "auth-unbound", validBody); r.StatusCode != 403 || errCode(o) != "binding_required" {
		t.Fatalf("unbound host R10 = %d %v", r.StatusCode, o)
	}
	if r, o := e.do("POST", "/v2/albums/"+albumID+"/deliveries", tokOwnerB, "auth-cross-space", validBody); r.StatusCode != 404 && r.StatusCode != 403 {
		// tokOwnerB is admin in another space; admin is forbidden before album resolution.
		if r.StatusCode != 403 {
			t.Fatalf("cross-space manager R10 = %d %v", r.StatusCode, o)
		}
	}
	if r, o := e.do("POST", "/v2/albums/not-an-album/deliveries", tokOwnerA, "auth-bad-album", validBody); r.StatusCode != 403 {
		t.Fatalf("admin unknown album R10 = %d %v", r.StatusCode, o)
	}

	bindingID := e.bindDeliveryHost(tokHost, tokOwnerA, "d-r10-bind", albumID)
	// Missing idempotency key.
	if r, o := e.do("POST", "/v2/albums/"+albumID+"/deliveries", tokHost, "", validBody); r.StatusCode != 400 {
		t.Fatalf("missing key R10 = %d %v", r.StatusCode, o)
	}
	badJSON := []string{
		`{"version_id":"` + v1 + `","kind":"daily","unknown_field":true}`,
		`{"version_id":"` + v1 + `","kind":"daily","session_ref":"x\u0000y"}`,
	}
	for _, raw := range badJSON {
		req := e.albumRequest("POST", "/v2/albums/"+albumID+"/deliveries", tokHost, "bad-json", nil)
		req.Body = io.NopCloser(strings.NewReader(raw))
		req.ContentLength = int64(len(raw))
		resp, out := e.doReq(req)
		if resp.StatusCode != 422 || errCode(out) != "invalid_argument" {
			t.Fatalf("bad JSON %s = %d %v", raw, resp.StatusCode, out)
		}
	}
	validationCases := []struct {
		name  string
		body  map[string]any
		field string
	}{
		{"bad kind", deliveryCreateBody(v1, "share", "s1", "", 1), "kind"},
		{"resend missing source", deliveryCreateBody(v1, "resend", "s1", "", 1), "source_delivery_id"},
		{"daily with source", deliveryCreateBody(v1, "daily", "s1", "d-x", 1), "source_delivery_id"},
		{"bad expected revision", map[string]any{"version_id": v1, "kind": "daily", "session_ref": "s1", "expected_context_revision": 0}, "expected_context_revision"},
		{"blank session ref", map[string]any{"version_id": v1, "kind": "daily", "session_ref": "   "}, "session_ref"},
		{"blank version", deliveryCreateBody("", "daily", "s1", "", 1), "version_id"},
	}
	for _, tc := range validationCases {
		r, o := e.createDelivery(albumID, tokHost, "val-"+tc.name, tc.body)
		if r.StatusCode != 422 || errCode(o) != "invalid_argument" || errField(o) != tc.field {
			t.Fatalf("%s = %d %v (want field %s)", tc.name, r.StatusCode, o, tc.field)
		}
	}
	// Version not in album, wrong kind for asset purpose, reference asset.
	if r, o := e.createDelivery(albumID, tokHost, "v-missing", deliveryCreateBody("v-missing", "daily", "s1", "", 1)); r.StatusCode != 404 {
		t.Fatalf("missing version R10 = %d %v", r.StatusCode, o)
	}
	if r, o := e.createDelivery(albumID, tokHost, "kind-mismatch", deliveryCreateBody(v1, "try_on", "s1", "", 1)); r.StatusCode != 422 || errField(o) != "version_id" {
		t.Fatalf("kind mismatch R10 = %d %v", r.StatusCode, o)
	}
	if r, o := e.createDelivery(albumID, tokHost, "ref-asset", deliveryCreateBody(vRef, "daily", "s1", "", 1)); r.StatusCode != 422 || errField(o) != "version_id" {
		t.Fatalf("reference asset R10 = %d %v", r.StatusCode, o)
	}
	if r, o := e.createDelivery(albumID, tokHost, "ctx-old", deliveryCreateBody(v1, "daily", "s1", "", 99)); r.StatusCode != 409 || errCode(o) != "context_changed" {
		t.Fatalf("context revision mismatch R10 = %d %v", r.StatusCode, o)
	}
	if countTable(t, e, "deliveries") != 0 {
		t.Fatalf("rejected R10 wrote deliveries")
	}

	// Paused sharing refuses new reservations without writing.
	rev := e.updateAlbumSharing(tokOwnerA, cid, "d-r10-pause", 1, false, 2, 35, 3, 120)
	if r, o := e.createDelivery(albumID, tokHost, "paused", deliveryCreateBody(v1, "daily", "s1", "", rev)); r.StatusCode != 409 || errCode(o) != "sharing_paused" {
		t.Fatalf("paused R10 = %d %v", r.StatusCode, o)
	}
	if countTable(t, e, "deliveries") != 0 {
		t.Fatalf("paused R10 wrote deliveries")
	}
	rev = e.updateAlbumSharing(tokOwnerA, cid, "d-r10-resume", rev, true, 2, 35, 3, 120)

	// Valid reservation + replay semantics.
	resp, out := e.createDelivery(albumID, tokHost, "d-r10-ok", deliveryCreateBody(v1, "daily", "sess-1", "", rev))
	if resp.StatusCode != 201 {
		t.Fatalf("valid R10 = %d %v", resp.StatusCode, out)
	}
	if resp.Header.Get("Idempotency-Replayed") == "true" {
		t.Fatalf("first R10 marked replayed")
	}
	data := e.data(resp, out)
	d1 := data["delivery_id"].(string)
	if data["status"] != "reserved" || data["version_id"] != v1 || data["kind"] != "daily" ||
		data["lease_expires_at"] != rfcOfMs(base+int64(5*time.Minute/time.Millisecond)) {
		t.Fatalf("R10 response = %v", data)
	}
	if data["photo_id"] == "" || data["photo_id"] == nil {
		t.Fatalf("R10 response missing photo_id: %v", data)
	}
	if countTable(t, e, "deliveries") != 1 {
		t.Fatalf("deliveries after valid R10 = %d", countTable(t, e, "deliveries"))
	}
	replayResp, replayOut := e.createDelivery(albumID, tokHost, "d-r10-ok", deliveryCreateBody(v1, "daily", "sess-1", "", rev))
	if replayResp.StatusCode != 201 || replayResp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("replay R10 = %d %v hdr=%v", replayResp.StatusCode, replayOut, replayResp.Header)
	}
	if e.data(replayResp, replayOut)["delivery_id"] != d1 || countTable(t, e, "deliveries") != 1 {
		t.Fatalf("replay created a new delivery: %v", replayOut)
	}
	conflictResp, conflictOut := e.createDelivery(albumID, tokHost, "d-r10-ok", deliveryCreateBody(v2, "daily", "sess-1", "", rev))
	if conflictResp.StatusCode != 409 || errCode(conflictOut) != "key_conflict" {
		t.Fatalf("same key different body = %d %v", conflictResp.StatusCode, conflictOut)
	}
	// Same logical photo holds occupancy for any key.
	pendingResp, pendingOut := e.createDelivery(albumID, tokHost, "d-r10-same-photo", deliveryCreateBody(v1, "daily", "sess-1", "", rev))
	if pendingResp.StatusCode != 409 || errCode(pendingOut) != "delivery_pending" {
		t.Fatalf("same photo R10 = %d %v", pendingResp.StatusCode, pendingOut)
	}
	pendingErr := pendingOut["error"].(map[string]any)
	if pendingErr["retry_at"] != rfcOfMs(base+int64(5*time.Minute/time.Millisecond)) {
		t.Fatalf("delivery_pending retry_at = %v", pendingErr["retry_at"])
	}
	// Different photo can proceed concurrently up to the daily limit.
	d2 := e.mustCreateDelivery(albumID, tokHost, "d-r10-second", deliveryCreateBody(v2, "daily", "sess-2", "", rev))
	// Third daily exceeds daily_limit=2; prebuilt/generated share rules.
	limitResp, limitOut := e.createDelivery(albumID, tokHost, "d-r10-limit", deliveryCreateBody(v3, "daily", "sess-3", "", rev))
	if limitResp.StatusCode != 409 || errCode(limitOut) != "share_limit" {
		t.Fatalf("quota limit R10 = %d %v", limitResp.StatusCode, limitOut)
	}
	if limitOut["error"].(map[string]any)["retry_at"] == "" || limitOut["error"].(map[string]any)["retry_at"] == nil {
		t.Fatalf("share_limit missing retry_at: %v", limitOut)
	}
	if countTable(t, e, "deliveries") != 2 {
		t.Fatalf("deliveries after quota rejection = %d", countTable(t, e, "deliveries"))
	}
	// Replaying a rejected decision returns the original rejection.
	rejReplay, rejReplayOut := e.createDelivery(albumID, tokHost, "d-r10-limit", deliveryCreateBody(v3, "daily", "sess-3", "", rev))
	if rejReplay.StatusCode != 409 || errCode(rejReplayOut) != "share_limit" || rejReplay.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("rejected replay = %d %v", rejReplay.StatusCode, rejReplayOut)
	}

	// Revocation is checked before replay: old key cannot bring back access.
	e.revokeGrant(tokOwnerA, bindingID, albumID, "d-r10-revoke")
	afterRevoke, afterOut := e.createDelivery(albumID, tokHost, "d-r10-ok", deliveryCreateBody(v1, "daily", "sess-1", "", rev))
	if afterRevoke.StatusCode != 404 {
		t.Fatalf("replay after revoke = %d %v", afterRevoke.StatusCode, afterOut)
	}
	if countTable(t, e, "deliveries") != 2 {
		t.Fatalf("revoked replay changed deliveries")
	}
	_ = d2
}

func TestV2R10SinglePhotoOccupancyAcrossVersionsAndLeaseExpiry(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	clock := useFakeClock(e, base)
	_, albumID := e.createAlbumCID(tokOwnerA, "d-occ", "小蓝")
	vOld, _, _ := e.uploadDailyAsset(albumID, "d-occ-v1", "src:occ", "旧版本对镜", 180, 20, 20)
	e.bindDeliveryHost(tokHost, tokOwnerA, "d-occ-bind", albumID)
	dOld := e.mustCreateDelivery(albumID, tokHost, "d-occ-reserve", deliveryCreateBody(vOld, "daily", "sess-1", "", 1))

	// Replace the logical photo: new immutable version, old archived.
	vNew, _, _ := e.replaceDailyAsset(albumID, "d-occ-v2", "src:occ", "新版本对镜", vOld, 20, 180, 20)
	oldRow, err := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, vOld)
	if err != nil || oldRow.Availability != "archived" {
		t.Fatalf("old version after replace = %+v err=%v", oldRow, err)
	}
	newRow, err := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, vNew)
	if err != nil || newRow.PhotoID != oldRow.PhotoID || newRow.Availability != "current" {
		t.Fatalf("new version = %+v err=%v; old photo=%s", newRow, err, oldRow.PhotoID)
	}
	// New version of the same logical photo must not bypass the active lease.
	blockedResp, blockedOut := e.createDelivery(albumID, tokHost, "d-occ-newver", deliveryCreateBody(vNew, "daily", "sess-1", "", 1))
	if blockedResp.StatusCode != 409 || errCode(blockedOut) != "delivery_pending" {
		t.Fatalf("same logical photo new version = %d %v", blockedResp.StatusCode, blockedOut)
	}
	// A different logical photo can reserve in parallel.
	vOther, _, _ := e.uploadDailyAsset(albumID, "d-occ-other", "src:other", "另一张沙发", 30, 60, 180)
	e.mustCreateDelivery(albumID, tokHost, "d-occ-other-key", deliveryCreateBody(vOther, "daily", "sess-1", "", 1))
	if countTable(t, e, "deliveries") != 2 {
		t.Fatalf("deliveries after parallel photo = %d", countTable(t, e, "deliveries"))
	}

	// Lease expiry releases occupancy but keeps the unknown fact.
	clock.Store(base + int64(5*time.Minute/time.Millisecond) + 1000)
	itemOld := e.deliveryItem(albumID, tokHost, dOld)
	if itemOld["status"] != "unknown" {
		t.Fatalf("expired reservation status = %v, want unknown", itemOld)
	}
	// Old row still exists and is not silently released.
	rowAfter, err := e.srv.v2.store.GetDeliveryInAlbum(spaceA, albumID, dOld)
	if err != nil || rowAfter.DeliveryID != dOld || rowAfter.Status == "released" {
		t.Fatalf("expired delivery row = %+v err=%v", rowAfter, err)
	}
	// Now the replacement version can reserve once occupancy is freed.
	dNew := e.mustCreateDelivery(albumID, tokHost, "d-occ-newver-after", deliveryCreateBody(vNew, "daily", "sess-2", "", 1))
	if dNew == "" || countTable(t, e, "deliveries") != 3 {
		t.Fatalf("reservation after expiry failed")
	}
}

func TestV2R10QuotaWindowsConcurrencyAndSameRules(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	useFakeClock(e, base)
	_, albumID := e.createAlbumCID(tokOwnerA, "d-quota", "小蓝")
	var dailyVersions []string
	sources := []string{"pack:prebuilt:1", "generated:gen:2", "pack:prebuilt:3", "generated:gen:4", "pack:prebuilt:5"}
	for i, src := range sources {
		v, _, _ := e.uploadDailyAsset(albumID, "d-quota-up"+src, src, "照片"+string(rune('A'+i)), byte(20+i*30), byte(40+i*10), byte(80+i))
		dailyVersions = append(dailyVersions, v)
	}
	var tryVersions []string
	trySources := []string{"pack:prebuilt:try1", "generated:gen:try2", "pack:prebuilt:try3", "generated:gen:try4"}
	for i, src := range trySources {
		v, _, _ := e.uploadTryOnAsset(albumID, "d-quota-uptry"+src, src, "outfit"+string(rune('A'+i)), byte(60+i*20), byte(30+i*20), byte(150+i*10))
		tryVersions = append(tryVersions, v)
	}
	e.bindDeliveryHost(tokHost, tokOwnerA, "d-quota-bind", albumID)

	// Concurrent contention for the last two daily slots among five photos.
	type result struct {
		status int
		code   string
		retry  any
	}
	results := make([]result, len(dailyVersions))
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range dailyVersions {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body, _ := json.Marshal(deliveryCreateBody(dailyVersions[idx], "daily", "sess-race", "", 1))
			req, _ := http.NewRequest("POST", e.ts.URL+"/v2/albums/"+albumID+"/deliveries", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+tokHost)
			req.Header.Set("Idempotency-Key", "race-daily-"+string(rune('a'+idx)))
			<-start
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				results[idx] = result{status: -1}
				return
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			var out map[string]any
			_ = json.Unmarshal(raw, &out)
			r := result{status: resp.StatusCode}
			if errObj, ok := out["error"].(map[string]any); ok {
				r.code, _ = errObj["code"].(string)
				r.retry = errObj["retry_at"]
			}
			results[idx] = r
		}(i)
	}
	close(start)
	wg.Wait()
	successes, limitRejects := 0, 0
	for _, r := range results {
		switch {
		case r.status == 201:
			successes++
		case r.status == 409 && r.code == "share_limit":
			limitRejects++
			if r.retry == nil || r.retry == "" {
				t.Fatalf("share_limit rejection missing retry_at")
			}
		default:
			t.Fatalf("unexpected concurrent R10 result: %+v", r)
		}
	}
	if successes != 2 || limitRejects != 3 {
		t.Fatalf("concurrent daily results: successes=%d limit=%d all=%+v", successes, limitRejects, results)
	}
	if countTable(t, e, "deliveries") != 2 {
		t.Fatalf("deliveries after race = %d, want 2", countTable(t, e, "deliveries"))
	}
	usage := e.albumUsageData(e.characterIDForAlbum(t, albumID))
	dailyWin := usage["share_windows"].(map[string]any)["daily"].(map[string]any)
	if dailyWin["used"] != float64(2) || dailyWin["limit"] != float64(2) ||
		dailyWin["active_reservations"] != float64(2) || dailyWin["effective_deliveries"] != float64(0) ||
		dailyWin["next_eligible_at"] == nil {
		t.Fatalf("daily window usage = %v", dailyWin)
	}
	// Follow-up/repeated request does not break the limit (use an unreserved photo).
	vFollowUp, _, _ := e.uploadDailyAsset(albumID, "d-quota-followup-up", "generated:gen:followup", "追问新图", 11, 77, 155)
	denyResp, denyOut := e.createDelivery(albumID, tokHost, "d-quota-followup", deliveryCreateBody(vFollowUp, "daily", "sess-race", "", 1))
	if denyResp.StatusCode != 409 || errCode(denyOut) != "share_limit" {
		t.Fatalf("follow-up over limit = %d %v", denyResp.StatusCode, denyOut)
	}

	// try_on has its own window and applies the same rules to prebuilt/generated.
	for i, pv := range tryVersions[:3] {
		e.mustCreateDelivery(albumID, tokHost, "d-quota-try-"+string(rune('a'+i)), deliveryCreateBody(pv, "try_on", "sess-try", "", 1))
	}
	tryDeny, tryDenyOut := e.createDelivery(albumID, tokHost, "d-quota-try-4", deliveryCreateBody(tryVersions[3], "try_on", "sess-try", "", 1))
	if tryDeny.StatusCode != 409 || errCode(tryDenyOut) != "share_limit" {
		t.Fatalf("try_on over limit = %d %v", tryDeny.StatusCode, tryDenyOut)
	}
	usage2 := e.albumUsageData(e.characterIDForAlbum(t, albumID))
	tryWin := usage2["share_windows"].(map[string]any)["try_on"].(map[string]any)
	if tryWin["used"] != float64(3) || tryWin["limit"] != float64(3) ||
		tryWin["active_reservations"] != float64(3) {
		t.Fatalf("try_on window usage = %v", tryWin)
	}
	if countTable(t, e, "deliveries") != 5 {
		t.Fatalf("deliveries after try_on fill = %d", countTable(t, e, "deliveries"))
	}
	// daily window was not affected by try_on reservations.
	usage3 := e.albumUsageData(e.characterIDForAlbum(t, albumID))
	if usage3["share_windows"].(map[string]any)["daily"].(map[string]any)["used"] != float64(2) {
		t.Fatalf("daily window changed by try_on: %v", usage3)
	}
}

func (e *v2TestEnv) characterIDForAlbum(t *testing.T, albumID string) string {
	t.Helper()
	row, err := e.srv.v2.store.GetCharacterByAlbum(spaceA, albumID)
	if err != nil {
		t.Fatalf("character for album %s: %v", albumID, err)
	}
	return row.CharacterID
}

func TestV2R10ConcurrentSamePhotoSingleReservation(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	useFakeClock(e, base)
	_, albumID := e.createAlbumCID(tokOwnerA, "d-race-same", "小蓝")
	v, _, _ := e.uploadDailyAsset(albumID, "d-race-up", "src:race", "卧室自拍", 10, 20, 30)
	e.bindDeliveryHost(tokHost, tokOwnerA, "d-race-bind", albumID)

	statuses := make([]int, 6)
	codes := make([]string, 6)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body, _ := json.Marshal(deliveryCreateBody(v, "daily", "sess-race", "", 1))
			req, _ := http.NewRequest("POST", e.ts.URL+"/v2/albums/"+albumID+"/deliveries", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+tokHost)
			req.Header.Set("Idempotency-Key", "race-same-"+string(rune('a'+idx)))
			<-start
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				statuses[idx] = -1
				return
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			var out map[string]any
			_ = json.Unmarshal(raw, &out)
			statuses[idx] = resp.StatusCode
			if eObj, ok := out["error"].(map[string]any); ok {
				codes[idx], _ = eObj["code"].(string)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	success, pending := 0, 0
	for i := range statuses {
		if statuses[i] == 201 {
			success++
		} else if statuses[i] == 409 && codes[i] == "delivery_pending" {
			pending++
		} else {
			t.Fatalf("unexpected same-photo race result %d code=%s", statuses[i], codes[i])
		}
	}
	if success != 1 || pending != 5 || countTable(t, e, "deliveries") != 1 {
		t.Fatalf("same-photo race success=%d pending=%d deliveries=%d", success, pending, countTable(t, e, "deliveries"))
	}
}
