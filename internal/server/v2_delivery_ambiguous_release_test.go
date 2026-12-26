package server

import "testing"

// TestV2R13HandedOffReleaseRequiresAttachmentRejection verifies that a
// handed_off delivery cannot be silently released by a vague reason such as
// timeout: only an explicit attachment_rejected receipt for the same
// attachment may release it. Otherwise the hand-off fact and usage are kept.
func TestV2R13HandedOffReleaseRequiresAttachmentRejection(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	useFakeClock(e, base)
	cid, albumID := e.createAlbumCID(tokOwnerA, "amb-create", "小蓝")
	rev := e.updateAlbumSharing(tokOwnerA, cid, "amb-limits", 1, true, 1, 35, 3, 120)
	vA, shaA, _ := e.uploadDailyAsset(albumID, "amb-upA", "src:amb-A", "照片A客厅", 15, 55, 95)
	_, shaB, _ := e.uploadDailyAsset(albumID, "amb-upB", "src:amb-B", "照片B厨房", 25, 65, 105)
	e.bindDeliveryHost(tokHost, tokOwnerA, "amb-bind", albumID)

	dA := e.mustCreateDelivery(albumID, tokHost, "amb-kA", deliveryCreateBody(vA, "daily", "sess-A", "", rev))
	e.mustOutcome(albumID, dA, tokHost, "amb-o-hand",
		outcomeBody("handed_off", "sess-A", shaA, vA, "msg-A", "", rfcOfMs(base+1000)))
	usageOf := func() map[string]any {
		t.Helper()
		return e.albumUsageData(cid)["share_windows"].(map[string]any)["daily"].(map[string]any)
	}
	if u := usageOf(); u["used"] != float64(1) || u["effective_deliveries"] != float64(1) {
		t.Fatalf("after handoff usage = %v", u)
	}

	// Vague timeout release without attachment rejection evidence is refused.
	r, o := e.reportOutcome(albumID, dA, tokHost, "amb-o-timeout",
		outcomeBody("released", "sess-A", "", "", "", "timeout", rfcOfMs(base+1500)))
	if r.StatusCode != 409 || errCode(o) != "outcome_conflict" {
		t.Fatalf("handed_off timeout release = %d %v, want 409 outcome_conflict", r.StatusCode, o)
	}
	// attachment_rejected without the attachment digest is still ambiguous.
	r, o = e.reportOutcome(albumID, dA, tokHost, "amb-o-nosha",
		outcomeBody("released", "sess-A", "", "", "", "attachment_rejected", rfcOfMs(base+1600)))
	if r.StatusCode != 409 || errCode(o) != "outcome_conflict" {
		t.Fatalf("handed_off release without digest = %d %v, want 409 outcome_conflict", r.StatusCode, o)
	}
	// Rejecting a different attachment cannot erase this hand-off.
	r, o = e.reportOutcome(albumID, dA, tokHost, "amb-o-wrongsha",
		outcomeBody("released", "sess-A", shaB, vA, "", "attachment_rejected", rfcOfMs(base+1700)))
	if r.StatusCode != 409 || errCode(o) != "evidence_conflict" {
		t.Fatalf("handed_off release wrong digest = %d %v, want 409 evidence_conflict", r.StatusCode, o)
	}
	if item := e.deliveryItem(albumID, tokHost, dA); item["status"] != "handed_off" || item["handed_off_at"] != rfcOfMs(base+1000) {
		t.Fatalf("ambiguous release mutated handoff: %v", item)
	}
	if u := usageOf(); u["used"] != float64(1) || u["effective_deliveries"] != float64(1) {
		t.Fatalf("ambiguous release changed usage: %v", u)
	}
	if recalled := e.recallDelivery(albumID, tokHost, dA); recalled["status"] != "handed_off" {
		t.Fatalf("recall status after ambiguous release = %v", recalled)
	}

	// Explicit rejection of the same attachment releases the hand-off.
	released := e.mustOutcome(albumID, dA, tokHost, "amb-o-released",
		outcomeBody("released", "sess-A", shaA, vA, "", "attachment_rejected", rfcOfMs(base+2000)))
	if released["status"] != "released" || released["reason"] != "attachment_rejected" ||
		released["handed_off_at"] != rfcOfMs(base+1000) {
		t.Fatalf("explicit attachment rejection = %v", released)
	}
	if u := usageOf(); u["used"] != float64(0) || u["effective_deliveries"] != float64(0) {
		t.Fatalf("explicit rejection did not release usage: %v", u)
	}
}
