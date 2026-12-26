package server

import (
	"testing"
	"time"
)

func TestV2R10R13ResendRulesLimitSessionVersionRevoke(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	clock := useFakeClock(e, base)
	cid, albumID := e.createAlbumCID(tokOwnerA, "d-resend", "小蓝")
	e.updateAlbumSharing(tokOwnerA, cid, "d-resend-limits", 1, true, 1, 35, 20, 120)
	vA, shaA, imgA := e.uploadDailyAsset(albumID, "d-resend-upA", "src:A", "照片A", 31, 41, 51)
	vB, _, _ := e.uploadDailyAsset(albumID, "d-resend-upB", "src:B", "照片B", 32, 42, 52)
	vT1, shaT1, _ := e.uploadTryOnAsset(albumID, "d-resend-upT1", "src:T1", "coat", 61, 71, 81)
	vT2, shaT2, _ := e.uploadTryOnAsset(albumID, "d-resend-upT2", "src:T2", "dress", 62, 72, 82)
	vT3, shaT3, _ := e.uploadTryOnAsset(albumID, "d-resend-upT3", "src:T3", "skirt", 63, 73, 83)
	vT4, shaT4, _ := e.uploadTryOnAsset(albumID, "d-resend-upT4", "src:T4", "suit", 64, 74, 84)

	binding1 := e.bindDeliveryHost(tokHost, tokOwnerA, "d-resend-bind1", albumID)
	e.bindDeliveryHost(tokHost2, tokOwnerA, "d-resend-bind2", albumID)

	dA := e.mustCreateDelivery(albumID, tokHost, "resend-kA", deliveryCreateBody(vA, "daily", "sess-A", "", 2))
	e.mustOutcome(albumID, dA, tokHost, "resend-oA",
		outcomeBody("handed_off", "sess-A", shaA, vA, "msg-A", "", rfcOfMs(base+1000)))

	// Daily quota is full (limit 1); a delivered original cannot masquerade as new.
	if r, o := e.createDelivery(albumID, tokHost, "resend-kB", deliveryCreateBody(vB, "daily", "sess-A", "", 2)); r.StatusCode != 409 || errCode(o) != "share_limit" {
		t.Fatalf("quota full before resend = %d %v", r.StatusCode, o)
	}
	if r, o := e.createDelivery(albumID, tokHost, "resend-kA-new", deliveryCreateBody(vA, "daily", "sess-A", "", 2)); r.StatusCode != 409 || errCode(o) != "stale_candidate" {
		t.Fatalf("delivered version as new share = %d %v", r.StatusCode, o)
	}

	// Resend same session/original version: does not consume new quota and
	// leaves original first hand-off time untouched.
	res1 := e.mustCreateDelivery(albumID, tokHost, "resend-kA-1", deliveryCreateBody(vA, "resend", "sess-A", dA, 2))
	item1 := e.deliveryItem(albumID, tokHost, res1)
	if item1["kind"] != "resend" || item1["source_delivery_id"] != dA || item1["status"] != "reserved" {
		t.Fatalf("resend reservation view = %v", item1)
	}
	if usage := e.albumUsageData(cid); usage["share_windows"].(map[string]any)["daily"].(map[string]any)["used"] != float64(1) {
		t.Fatalf("resend consumed new quota: %v", usage)
	}
	if st, ct, body, _ := e.downloadDeliveryMedia(albumID, res1, tokHost); st != 200 || ct != "image/png" || string(body) != string(imgA) {
		t.Fatalf("resend media = %d %q len=%d", st, ct, len(body))
	}
	e.mustOutcome(albumID, res1, tokHost, "resend-oA-1",
		outcomeBody("handed_off", "sess-A", shaA, vA, "msg-res1", "", rfcOfMs(base+3000)))
	if orig := e.deliveryItem(albumID, tokHost, dA); orig["handed_off_at"] != rfcOfMs(base+1000) || orig["status"] != "handed_off" {
		t.Fatalf("resend changed original delivery: %v", orig)
	}
	// Recall original still resendable after one resend; resend delivery itself
	// is not a resend source (no resend chains).
	recallOriginal := e.recallDelivery(albumID, tokHost, dA)
	if recallOriginal["can_resend"] != true {
		t.Fatalf("original can_resend after 1 = %v", recallOriginal)
	}
	recallResend := e.recallDelivery(albumID, tokHost, res1)
	if recallResend["can_resend"] != false {
		t.Fatalf("resend delivery can_resend = %v", recallResend)
	}
	if r, o := e.createDelivery(albumID, tokHost, "resend-chain", deliveryCreateBody(vA, "resend", "sess-A", res1, 2)); r.StatusCode != 409 || errCode(o) != "resend_denied" {
		t.Fatalf("resend of resend = %d %v", r.StatusCode, o)
	}

	// Second resend reaches the default limit of 2.
	res2 := e.mustCreateDelivery(albumID, tokHost, "resend-kA-2", deliveryCreateBody(vA, "resend", "sess-A", dA, 2))
	e.mustOutcome(albumID, res2, tokHost, "resend-oA-2",
		outcomeBody("handed_off", "sess-A", shaA, vA, "msg-res2", "", rfcOfMs(base+4000)))
	if recallOriginal2 := e.recallDelivery(albumID, tokHost, dA); recallOriginal2["can_resend"] != false {
		t.Fatalf("original can_resend at limit = %v", recallOriginal2)
	}
	if r, o := e.createDelivery(albumID, tokHost, "resend-kA-3", deliveryCreateBody(vA, "resend", "sess-A", dA, 2)); r.StatusCode != 409 || errCode(o) != "resend_denied" {
		t.Fatalf("resend over limit = %d %v", r.StatusCode, o)
	}
	// Daily quota still only counts the original effective delivery.
	if usage := e.albumUsageData(cid); usage["share_windows"].(map[string]any)["daily"].(map[string]any)["used"] != float64(1) {
		t.Fatalf("resends changed daily window: %v", usage)
	}

	// Session mismatch, cross-host, version mismatch and non-delivered source.
	if r, o := e.createDelivery(albumID, tokHost, "resend-bad-session", deliveryCreateBody(vA, "resend", "sess-OTHER", dA, 2)); r.StatusCode != 409 || errCode(o) != "resend_denied" {
		t.Fatalf("resend other session = %d %v", r.StatusCode, o)
	}
	if r, o := e.createDelivery(albumID, tokHost2, "resend-other-host", deliveryCreateBody(vA, "resend", "sess-A", dA, 2)); r.StatusCode != 409 || errCode(o) != "resend_denied" {
		t.Fatalf("resend other host = %d %v", r.StatusCode, o)
	}
	if r, o := e.createDelivery(albumID, tokHost, "resend-bad-version", deliveryCreateBody(vB, "resend", "sess-A", dA, 2)); r.StatusCode != 409 || errCode(o) != "resend_denied" {
		t.Fatalf("resend version mismatch = %d %v", r.StatusCode, o)
	}

	// try_on also supports resends under the same rules.
	dT1 := e.mustCreateDelivery(albumID, tokHost, "resend-kT1", deliveryCreateBody(vT1, "try_on", "sess-T", "", 2))
	e.mustOutcome(albumID, dT1, tokHost, "resend-oT1",
		outcomeBody("handed_off", "sess-T", shaT1, vT1, "msg-T1", "", rfcOfMs(base+1200)))
	resT1 := e.mustCreateDelivery(albumID, tokHost, "resend-kT1-res", deliveryCreateBody(vT1, "resend", "sess-T", dT1, 2))
	if itemT := e.deliveryItem(albumID, tokHost, resT1); itemT["kind"] != "resend" {
		t.Fatalf("try_on resend = %v", itemT)
	}

	// Source must be at least handed_off: a reserved delivery cannot be resent.
	dTReserved := e.mustCreateDelivery(albumID, tokHost, "resend-kT-reserved", deliveryCreateBody(vT2, "try_on", "sess-T2", "", 2))
	if r, o := e.createDelivery(albumID, tokHost, "resend-kT-reserved-res", deliveryCreateBody(vT2, "resend", "sess-T2", dTReserved, 2)); r.StatusCode != 409 || errCode(o) != "resend_denied" {
		t.Fatalf("resend reserved source = %d %v", r.StatusCode, o)
	}
	// Release the unused reservation so the same photo can be delivered below.
	e.mustOutcome(albumID, dTReserved, tokHost, "resend-oT2r",
		outcomeBody("released", "sess-T2", "", "", "", "session_disposed", rfcOfMs(base+1300)))

	// Missing session credential on the original delivery denies resend.
	// New R10 deliveries require session_ref, so seed this legacy row directly.
	dT3 := "d-legacy-no-session-T3"
	if _, err := e.srv.v2.store.DB().Exec(
		`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
			kind, session_ref, status, evidence_level, handed_off_ms, occupied, created_ms, updated_ms)
		 VALUES (?, ?, ?, ?, ?, ?, 'try_on', NULL, 'handed_off', 'best_effort', ?, 0, ?, ?)`,
		dT3, spaceA, cid, albumID, binding1, vT3, base+1400, base+1000, base+1400); err != nil {
		t.Fatalf("seed legacy no-session delivery: %v", err)
	}
	// R13 cannot fabricate a success receipt for a legacy row lacking session evidence.
	if r, o := e.reportOutcome(albumID, dT3, tokHost, "resend-oT3-forged",
		outcomeBody("confirmed", "sess-any", shaT3, vT3, "chan-T3", "", rfcOfMs(base+1500))); r.StatusCode != 409 || errCode(o) != "evidence_conflict" {
		t.Fatalf("legacy no-session confirm = %d %v", r.StatusCode, o)
	}
	if r, o := e.createDelivery(albumID, tokHost, "resend-kT3-res", deliveryCreateBody(vT3, "resend", "sess-any", dT3, 2)); r.StatusCode != 409 || errCode(o) != "resend_denied" {
		t.Fatalf("resend without source session = %d %v", r.StatusCode, o)
	}

	// Removed photo: revoke R08 after hand-off; resend and recall both refuse.
	dT2 := e.mustCreateDelivery(albumID, tokHost, "resend-kT2", deliveryCreateBody(vT2, "try_on", "sess-T2", "", 2))
	e.mustOutcome(albumID, dT2, tokHost, "resend-oT2",
		outcomeBody("confirmed", "sess-T2", shaT2, vT2, "chan-T2", "", rfcOfMs(base+1600)))
	revReq := e.albumRequest("DELETE", "/v2/albums/"+albumID+"/photos/"+vT2, tokOwnerA, "resend-revoke-T2", nil)
	revReq.Header.Set("If-Match", `"1"`)
	if resp, out := e.doReq(revReq); resp.StatusCode != 200 {
		t.Fatalf("revoke T2 = %d %v", resp.StatusCode, out)
	}
	if r, o := e.createDelivery(albumID, tokHost, "resend-kT2-res", deliveryCreateBody(vT2, "resend", "sess-T2", dT2, 2)); r.StatusCode != 409 || errCode(o) != "resend_denied" {
		t.Fatalf("resend removed photo = %d %v", r.StatusCode, o)
	}
	recallRemoved := e.recallDelivery(albumID, tokHost, dT2)
	if recallRemoved["originality"] != "removed" || recallRemoved["can_resend"] != false {
		t.Fatalf("recall removed = %v", recallRemoved)
	}

	// Recency window: an old hand-off cannot be resent.
	dT4 := e.mustCreateDelivery(albumID, tokHost, "resend-kT4", deliveryCreateBody(vT4, "try_on", "sess-T4", "", 2))
	e.mustOutcome(albumID, dT4, tokHost, "resend-oT4",
		outcomeBody("handed_off", "sess-T4", shaT4, vT4, "msg-T4", "", rfcOfMs(base+2000)))
	clock.Store(base + int64(31*time.Minute/time.Millisecond))
	if r, o := e.createDelivery(albumID, tokHost, "resend-kT4-old", deliveryCreateBody(vT4, "resend", "sess-T4", dT4, 2)); r.StatusCode != 409 || errCode(o) != "resend_denied" {
		t.Fatalf("resend old delivery = %d %v", r.StatusCode, o)
	}

	// Replacing a photo archives the old version but keeps it resendable.
	vOld, shaOld, _ := e.uploadTryOnAsset(albumID, "resend-up-old", "src:old", "old-outfit", 65, 75, 85)
	dOld := e.mustCreateDelivery(albumID, tokHost, "resend-kold", deliveryCreateBody(vOld, "try_on", "sess-Old", "", 2))
	e.mustOutcome(albumID, dOld, tokHost, "resend-oold",
		outcomeBody("handed_off", "sess-Old", shaOld, vOld, "msg-old", "", rfcOfMs(clock.Load())))
	// Replace with a new purpose try_on version under the same source/photo.
	newImg := makePNGFor(t, 16, 16, 66, 76, 86)
	newFields := map[string]any{
		"source_ref": "src:old", "purpose": "try_on", "outfit_id": "old-outfit",
		"sha256": sha256HexBytes(newImg), "visual_summary": "替换试穿", "replace_version_id": vOld,
	}
	newResp, newOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "resend-replace", newFields, newImg)
	if newResp.StatusCode != 201 {
		t.Fatalf("replace try_on = %d %v", newResp.StatusCode, newOut)
	}
	vNew := e.data(newResp, newOut)["version_id"].(string)
	if r, o := e.createDelivery(albumID, tokHost, "resend-old-newver", deliveryCreateBody(vNew, "resend", "sess-Old", dOld, 2)); r.StatusCode != 409 || errCode(o) != "resend_denied" {
		t.Fatalf("resend with new version = %d %v", r.StatusCode, o)
	}
	e.mustCreateDelivery(albumID, tokHost, "resend-old-ok", deliveryCreateBody(vOld, "resend", "sess-Old", dOld, 2))

	// Revocation before replay: old resend key cannot resurrect access.
	e.revokeGrant(tokOwnerA, binding1, albumID, "resend-revoke-grant")
	if r, o := e.createDelivery(albumID, tokHost, "resend-kA-1", deliveryCreateBody(vA, "resend", "sess-A", dA, 2)); r.StatusCode != 404 {
		t.Fatalf("resend replay after revoke = %d %v", r.StatusCode, o)
	}
}

func TestV2R10ResendCountsInFlightUnknownAndRelease(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	clock := useFakeClock(e, base)
	_, albumID := e.createAlbumCID(tokOwnerA, "d-resend-count", "小蓝")
	e.srv.v2.maxResends = 1
	vA, shaA, _ := e.uploadDailyAsset(albumID, "d-rc-up", "src:rc", "照片", 71, 81, 91)
	e.bindDeliveryHost(tokHost, tokOwnerA, "d-rc-bind", albumID)
	dA := e.mustCreateDelivery(albumID, tokHost, "rc-kA", deliveryCreateBody(vA, "daily", "sess-A", "", 1))
	e.mustOutcome(albumID, dA, tokHost, "rc-oA",
		outcomeBody("handed_off", "sess-A", shaA, vA, "msg", "", rfcOfMs(base+1000)))
	// Explicit release does not consume resend quota.
	r1 := e.mustCreateDelivery(albumID, tokHost, "rc-res1", deliveryCreateBody(vA, "resend", "sess-A", dA, 1))
	e.mustOutcome(albumID, r1, tokHost, "rc-res1-release",
		outcomeBody("released", "sess-A", "", "", "", "attachment_rejected", rfcOfMs(base+1100)))
	// An in-flight unknown resend counts against the limit even after expiry.
	r2 := e.mustCreateDelivery(albumID, tokHost, "rc-res2", deliveryCreateBody(vA, "resend", "sess-A", dA, 1))
	e.mustOutcome(albumID, r2, tokHost, "rc-res2-unknown",
		outcomeBody("unknown", "sess-A", "", "", "", "timeout", rfcOfMs(base+1200)))
	clock.Store(base + int64(6*time.Minute/time.Millisecond))
	if r, o := e.createDelivery(albumID, tokHost, "rc-res3", deliveryCreateBody(vA, "resend", "sess-A", dA, 1)); r.StatusCode != 409 || errCode(o) != "resend_denied" {
		t.Fatalf("resend while unknown counts = %d %v", r.StatusCode, o)
	}
	if item := e.deliveryItem(albumID, tokHost, r1); item["status"] != "released" {
		t.Fatalf("released resend status = %v", item)
	}
	if item := e.deliveryItem(albumID, tokHost, r2); item["status"] != "unknown" {
		t.Fatalf("unknown resend status = %v", item)
	}
}
