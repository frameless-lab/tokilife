package server

import (
	"io"
	"strings"
	"testing"
	"time"
)

func TestV2R13OutcomesAuthValidationTransitionsAndConflicts(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	clock := useFakeClock(e, base)
	cid, albumID := e.createAlbumCID(tokOwnerA, "d-r13", "小蓝")
	e.updateAlbumSharing(tokOwnerA, cid, "d-r13-limits", 1, true, 20, 35, 5, 120)
	vA, shaA, _ := e.uploadDailyAsset(albumID, "d-r13-upA", "src:A", "照片A", 11, 21, 31)
	vB, shaB, _ := e.uploadDailyAsset(albumID, "d-r13-upB", "src:B", "照片B", 12, 22, 32)
	vC, shaC, _ := e.uploadDailyAsset(albumID, "d-r13-upC", "src:C", "照片C", 13, 23, 33)
	vD, _, _ := e.uploadDailyAsset(albumID, "d-r13-upD", "src:D", "照片D", 14, 24, 34)
	vE, shaE, _ := e.uploadDailyAsset(albumID, "d-r13-upE", "src:E", "照片E", 15, 25, 35)
	vF, shaF, _ := e.uploadDailyAsset(albumID, "d-r13-upF", "src:F", "照片F", 16, 26, 36)

	binding1 := e.bindDeliveryHost(tokHost, tokOwnerA, "d-r13-bind1", albumID)
	_ = e.bindDeliveryHost(tokHost2, tokOwnerA, "d-r13-bind2", albumID)

	dA := e.mustCreateDelivery(albumID, tokHost, "r13-kA", deliveryCreateBody(vA, "daily", "sess-A", "", 2))
	opsBeforeReject := countTable(t, e, "operations")

	// Auth & validation failures leave the reservation untouched.
	if r, o := e.reportOutcome(albumID, dA, "", "r13-noauth", outcomeBody("handed_off", "sess-A", shaA, vA, "m", "", rfcOfMs(base+1000))); r.StatusCode != 401 {
		t.Fatalf("noauth R13 = %d %v", r.StatusCode, o)
	}
	if r, o := e.reportOutcome(albumID, dA, tokOwnerA, "r13-admin", outcomeBody("handed_off", "sess-A", shaA, vA, "m", "", rfcOfMs(base+1000))); r.StatusCode != 403 {
		t.Fatalf("admin R13 = %d %v", r.StatusCode, o)
	}
	if r, o := e.reportOutcome(albumID, dA, tokLegacyOwnerA, "r13-legacy", outcomeBody("handed_off", "sess-A", shaA, vA, "m", "", rfcOfMs(base+1000))); r.StatusCode != 403 {
		t.Fatalf("legacy R13 = %d %v", r.StatusCode, o)
	}
	if r, o := e.reportOutcome(albumID, dA, tokHost2, "r13-other-host", outcomeBody("handed_off", "sess-A", shaA, vA, "m", "", rfcOfMs(base+1000))); r.StatusCode != 404 {
		t.Fatalf("other host R13 = %d %v", r.StatusCode, o)
	}
	if r, o := e.reportOutcome("album-missing", dA, tokHost, "r13-wrong-album", outcomeBody("handed_off", "sess-A", shaA, vA, "m", "", rfcOfMs(base+1000))); r.StatusCode != 404 {
		t.Fatalf("wrong album R13 = %d %v", r.StatusCode, o)
	}
	if r, o := e.reportOutcome(albumID, dA, tokHost, "", outcomeBody("handed_off", "sess-A", shaA, vA, "m", "", rfcOfMs(base+1000))); r.StatusCode != 400 {
		t.Fatalf("missing key R13 = %d %v", r.StatusCode, o)
	}
	// Unknown field in strict JSON.
	req := e.albumRequest("POST", "/v2/albums/"+albumID+"/deliveries/"+dA+"/outcomes", tokHost, "r13-unknown-field", nil)
	raw := `{"outcome":"handed_off","evidence":{"session_ref":"sess-A","attachment_sha256":"` + shaA + `"},"observed_at":"` + rfcOfMs(base+1000) + `","extra":1}`
	req.Body = io.NopCloser(strings.NewReader(raw))
	req.ContentLength = int64(len(raw))
	if resp, out := e.doReq(req); resp.StatusCode != 422 || errCode(out) != "invalid_argument" {
		t.Fatalf("unknown field R13 = %d %v", resp.StatusCode, out)
	}
	valCases := []struct {
		name  string
		body  map[string]any
		field string
	}{
		{"bad outcome", outcomeBody("reserved", "sess-A", shaA, vA, "m", "", rfcOfMs(base+1000)), "outcome"},
		{"bad outcome case", outcomeBody("HANDED_OFF", "sess-A", shaA, vA, "m", "", rfcOfMs(base+1000)), "outcome"},
		{"missing observed", outcomeBody("handed_off", "sess-A", shaA, vA, "m", "", ""), "observed_at"},
		{"bad observed", outcomeBody("handed_off", "sess-A", shaA, vA, "m", "", "not-a-time"), "observed_at"},
		{"observed no tz", outcomeBody("handed_off", "sess-A", shaA, vA, "m", "", "2026-12-16T03:00:00"), "observed_at"},
		{"bad sha", outcomeBody("handed_off", "sess-A", "zz", vA, "m", "", rfcOfMs(base+1000)), "evidence.attachment_sha256"},
		{"handoff no sha", outcomeBody("handed_off", "sess-A", "", vA, "m", "", rfcOfMs(base+1000)), "evidence.attachment_sha256"},
		{"confirm no sha", outcomeBody("confirmed", "sess-A", "", vA, "m", "", rfcOfMs(base+1000)), "evidence.attachment_sha256"},
		{"confirm no msg", outcomeBody("confirmed", "sess-A", shaA, vA, "", "", rfcOfMs(base+1000)), "evidence.message_ref"},
		{"released no reason", outcomeBody("released", "sess-A", "", "", "", "", rfcOfMs(base+1000)), "evidence.reason"},
		{"unknown no reason", outcomeBody("unknown", "sess-A", "", "", "", "", rfcOfMs(base+1000)), "evidence.reason"},
	}
	for _, tc := range valCases {
		r, o := e.reportOutcome(albumID, dA, tokHost, "r13-val-"+tc.name, tc.body)
		if r.StatusCode != 422 || errCode(o) != "invalid_argument" || errField(o) != tc.field {
			t.Fatalf("%s = %d %v (want %s)", tc.name, r.StatusCode, o, tc.field)
		}
	}
	if countTable(t, e, "operations") != opsBeforeReject {
		t.Fatalf("validation failures wrote receipts")
	}
	if it := e.deliveryItem(albumID, tokHost, dA); it["status"] != "reserved" {
		t.Fatalf("validation mutated delivery: %v", it)
	}

	// Evidence must match the bound session, version and attachment bytes.
	mismatchCases := []struct {
		body map[string]any
		key  string
	}{
		{outcomeBody("confirmed", "sess-wrong", shaA, vA, "m", "", rfcOfMs(base+1000)), "r13-bad-session"},
		{outcomeBody("confirmed", "sess-A", shaB, vA, "m", "", rfcOfMs(base+1000)), "r13-bad-sha"},
		{outcomeBody("confirmed", "sess-A", shaA, vB, "m", "", rfcOfMs(base+1000)), "r13-bad-version"},
	}
	for _, tc := range mismatchCases {
		r, o := e.reportOutcome(albumID, dA, tokHost, tc.key, tc.body)
		if r.StatusCode != 409 || errCode(o) != "evidence_conflict" {
			t.Fatalf("%s = %d %v", tc.key, r.StatusCode, o)
		}
	}
	if it := e.deliveryItem(albumID, tokHost, dA); it["status"] != "reserved" {
		t.Fatalf("evidence conflict mutated delivery: %v", it)
	}

	// Hand-off counts once, same evidence re-report is idempotent, upgrade
	// confirmed keeps first hand-off time and never double counts.
	handBody := outcomeBody("handed_off", "sess-A", shaA, vA, "msg-hand", "", rfcOfMs(base+1000))
	hand := e.mustOutcome(albumID, dA, tokHost, "r13-A-hand", handBody)
	if hand["status"] != "handed_off" || hand["evidence_level"] != "best_effort" ||
		hand["handed_off_at"] != rfcOfMs(base+1000) || hand["confirmed_at"] != nil {
		t.Fatalf("handed_off view = %v", hand)
	}
	// Same evidence with a new key and later observed_at cannot rewrite first time.
	handRepeat := e.mustOutcome(albumID, dA, tokHost, "r13-A-hand-repeat",
		outcomeBody("handed_off", "sess-A", shaA, vA, "msg-hand", "", rfcOfMs(base+1500)))
	if handRepeat["handed_off_at"] != rfcOfMs(base+1000) || handRepeat["confirmed_at"] != nil {
		t.Fatalf("handed_off duplicate rewrote first time: %v", handRepeat)
	}
	// Lower-grade unknown after hand-off is ignored, not downgraded.
	lowUnknown := e.mustOutcome(albumID, dA, tokHost, "r13-A-unknown-lower",
		outcomeBody("unknown", "sess-A", "", "", "", "timeout", rfcOfMs(base+1800)))
	if lowUnknown["status"] != "handed_off" || lowUnknown["evidence_level"] != "best_effort" {
		t.Fatalf("unknown downgraded handed_off: %v", lowUnknown)
	}
	usage := e.albumUsageData(cid)
	if usage["share_windows"].(map[string]any)["daily"].(map[string]any)["used"] != float64(1) {
		t.Fatalf("hand-off did not count exactly once: %v", usage)
	}
	confirmBody := outcomeBody("confirmed", "sess-A", shaA, vA, "chan-1", "", rfcOfMs(base+3000))
	upgraded := e.mustOutcome(albumID, dA, tokHost, "r13-A-confirm", confirmBody)
	if upgraded["status"] != "confirmed" || upgraded["evidence_level"] != "channel" ||
		upgraded["handed_off_at"] != rfcOfMs(base+1000) || upgraded["confirmed_at"] != rfcOfMs(base+3000) {
		t.Fatalf("confirm upgrade = %v", upgraded)
	}
	if usageAfter := e.albumUsageData(cid); usageAfter["share_windows"].(map[string]any)["daily"].(map[string]any)["used"] != float64(1) {
		t.Fatalf("upgrade double counted: %v", usageAfter)
	}
	confirmRepeat := e.mustOutcome(albumID, dA, tokHost, "r13-A-confirm-repeat",
		outcomeBody("confirmed", "sess-A", shaA, vA, "chan-1", "", rfcOfMs(base+3500)))
	if confirmRepeat["status"] != "confirmed" || confirmRepeat["handed_off_at"] != rfcOfMs(base+1000) ||
		confirmRepeat["confirmed_at"] != rfcOfMs(base+3000) {
		t.Fatalf("confirmed duplicate rewrote times: %v", confirmRepeat)
	}
	if r, o := e.reportOutcome(albumID, dA, tokHost, "r13-A-confirm-conflict",
		outcomeBody("confirmed", "sess-A", shaA, vA, "chan-2", "", rfcOfMs(base+3600))); r.StatusCode != 409 || errCode(o) != "outcome_conflict" {
		t.Fatalf("confirmed different evidence = %d %v", r.StatusCode, o)
	}
	for _, lower := range []struct{ name, outcome string }{
		{"hand", "handed_off"}, {"unknown", "unknown"}, {"release", "released"},
	} {
		body := outcomeBody(lower.outcome, "sess-A", shaA, vA, "m-late", "late_reason", rfcOfMs(base+3700))
		r, o := e.reportOutcome(albumID, dA, tokHost, "r13-A-after-confirm-"+lower.name, body)
		if lower.outcome == "released" {
			if r.StatusCode != 409 || errCode(o) != "outcome_conflict" {
				t.Fatalf("released after confirmed = %d %v", r.StatusCode, o)
			}
		} else if r.StatusCode != 200 || e.data(r, o)["status"] != "confirmed" {
			t.Fatalf("%s after confirmed = %d %v", lower.outcome, r.StatusCode, o)
		}
	}

	// Direct channel confirmation without hand-off: confirmed_at only, counts once.
	dB := e.mustCreateDelivery(albumID, tokHost, "r13-kB", deliveryCreateBody(vB, "daily", "sess-B", "", 2))
	direct := e.mustOutcome(albumID, dB, tokHost, "r13-B-confirm",
		outcomeBody("confirmed", "sess-B", shaB, vB, "chan-B", "", rfcOfMs(base+3200)))
	if direct["status"] != "confirmed" || direct["evidence_level"] != "channel" ||
		direct["handed_off_at"] != nil || direct["confirmed_at"] != rfcOfMs(base+3200) {
		t.Fatalf("direct confirmed = %v", direct)
	}
	if r, o := e.reportOutcome(albumID, dB, tokHost, "r13-B-release-confirmed",
		outcomeBody("released", "sess-B", shaB, vB, "", "attachment_rejected", rfcOfMs(base+3300))); r.StatusCode != 409 || errCode(o) != "outcome_conflict" {
		t.Fatalf("release after direct confirm = %d %v", r.StatusCode, o)
	}

	// Hand-off then explicit reject retains hand-off evidence but stops
	// counting as an effective delivery.
	dC := e.mustCreateDelivery(albumID, tokHost, "r13-kC", deliveryCreateBody(vC, "daily", "sess-C", "", 2))
	e.mustOutcome(albumID, dC, tokHost, "r13-C-hand",
		outcomeBody("handed_off", "sess-C", shaC, vC, "msg-C", "", rfcOfMs(base+4000)))
	released := e.mustOutcome(albumID, dC, tokHost, "r13-C-release",
		outcomeBody("released", "sess-C", shaC, vC, "", "attachment_rejected", rfcOfMs(base+5000)))
	if released["status"] != "released" || released["reason"] != "attachment_rejected" ||
		released["handed_off_at"] != rfcOfMs(base+4000) {
		t.Fatalf("released after handoff = %v", released)
	}
	usageRel := e.albumUsageData(cid)
	dailyRel := usageRel["share_windows"].(map[string]any)["daily"].(map[string]any)
	if dailyRel["used"] != float64(2) || dailyRel["effective_deliveries"] != float64(2) {
		t.Fatalf("released still counted as effective delivery: %v", dailyRel)
	}
	// Recall reports released/not resendable and R09 history is not shared.
	recallResp, recallOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost, "", map[string]any{
		"recall": map[string]any{"delivery_id": dC},
	})
	if recallResp.StatusCode != 200 {
		t.Fatalf("recall released = %d %v", recallResp.StatusCode, recallOut)
	}
	recallItem := e.data(recallResp, recallOut)["items"].([]any)[0].(map[string]any)
	if recallItem["status"] != "released" || recallItem["can_resend"] != false ||
		recallItem["photo"].(map[string]any)["history"] == "shared" {
		t.Fatalf("released recall item = %v", recallItem)
	}
	// Same release evidence re-report is idempotent; different evidence conflicts.
	relRepeat := e.mustOutcome(albumID, dC, tokHost, "r13-C-release-same",
		outcomeBody("released", "sess-C", shaC, vC, "", "attachment_rejected", rfcOfMs(base+5600)))
	if relRepeat["status"] != "released" || relRepeat["handed_off_at"] != rfcOfMs(base+4000) {
		t.Fatalf("release duplicate = %v", relRepeat)
	}
	for i, conflicting := range []map[string]any{
		outcomeBody("confirmed", "sess-C", shaC, vC, "chan-C", "", rfcOfMs(base+5700)),
		outcomeBody("handed_off", "sess-C", shaC, vC, "m2", "", rfcOfMs(base+5700)),
		outcomeBody("unknown", "sess-C", "", "", "", "timeout", rfcOfMs(base+5700)),
		outcomeBody("released", "sess-C", shaC, vC, "", "different_reason", rfcOfMs(base+5700)),
	} {
		key := "r13-C-conflict-" + string(rune('a'+i))
		if r, o := e.reportOutcome(albumID, dC, tokHost, key, conflicting); r.StatusCode != 409 || errCode(o) != "outcome_conflict" {
			t.Fatalf("terminal released conflict %d = %d %v", i, r.StatusCode, o)
		}
	}

	// Explicit release directly from reserved.
	dD := e.mustCreateDelivery(albumID, tokHost, "r13-kD", deliveryCreateBody(vD, "daily", "sess-D", "", 2))
	relDirect := e.mustOutcome(albumID, dD, tokHost, "r13-D-release",
		outcomeBody("released", "sess-D", "", "", "", "session_disposed", rfcOfMs(base+4100)))
	if relDirect["status"] != "released" || relDirect["reason"] != "session_disposed" || relDirect["handed_off_at"] != nil {
		t.Fatalf("direct release = %v", relDirect)
	}

	// Unknown keeps the lease active until expiry; late confirmation after
	// expiry is accepted with its observed time and does not restore old permits.
	dE := e.mustCreateDelivery(albumID, tokHost, "r13-kE", deliveryCreateBody(vE, "daily", "sess-E", "", 2))
	unk := e.mustOutcome(albumID, dE, tokHost, "r13-E-unknown",
		outcomeBody("unknown", "sess-E", "", "", "", "timeout", rfcOfMs(base+4200)))
	if unk["status"] != "unknown" || unk["reason"] != "timeout" {
		t.Fatalf("unknown outcome = %v", unk)
	}
	if r, o := e.createDelivery(albumID, tokHost, "r13-E-pending", deliveryCreateBody(vE, "daily", "sess-X", "", 2)); r.StatusCode != 409 || errCode(o) != "delivery_pending" {
		t.Fatalf("unknown active lease did not block same photo: %d %v", r.StatusCode, o)
	}
	// Active unknown counts in the window alongside effective deliveries.
	usageUnk := e.albumUsageData(cid)
	if usageUnk["share_windows"].(map[string]any)["daily"].(map[string]any)["active_reservations"] != float64(1) {
		t.Fatalf("active unknown not counted: %v", usageUnk)
	}
	// Unknown same evidence is idempotent.
	unkRepeat := e.mustOutcome(albumID, dE, tokHost, "r13-E-unknown-repeat",
		outcomeBody("unknown", "sess-E", "", "", "", "timeout", rfcOfMs(base+4300)))
	if unkRepeat["status"] != "unknown" {
		t.Fatalf("unknown repeat = %v", unkRepeat)
	}
	clock.Store(base + int64(5*time.Minute/time.Millisecond) + 1000)
	expNow := clock.Load()
	// Late confirmation observed at current time after lease expiry.
	late := e.mustOutcome(albumID, dE, tokHost, "r13-E-late-confirm",
		outcomeBody("confirmed", "sess-E", shaE, vE, "chan-E", "", rfcOfMs(expNow)))
	if late["status"] != "confirmed" || late["evidence_level"] != "channel" ||
		late["confirmed_at"] != rfcOfMs(expNow) || late["handed_off_at"] != nil {
		t.Fatalf("late confirm = %v", late)
	}
	if r, _, _, _ := e.downloadDeliveryMedia(albumID, dE, tokHost); r != 410 {
		t.Fatalf("late confirmed R12 = %d, want 410", r)
	}
	// Expired occupancy no longer blocks the photo, but an already delivered
	// version still cannot masquerade as a brand-new share in the same session.
	if r, o := e.createDelivery(albumID, tokHost, "r13-E-new", deliveryCreateBody(vE, "daily", "sess-E", "", 2)); r.StatusCode != 409 || errCode(o) != "stale_candidate" {
		t.Fatalf("already delivered version new share = %d %v", r.StatusCode, o)
	}
	vG, _, _ := e.uploadDailyAsset(albumID, "d-r13-upG", "src:G", "照片G", 17, 27, 37)
	e.mustCreateDelivery(albumID, tokHost, "r13-G-new", deliveryCreateBody(vG, "daily", "sess-G", "", 2))

	// Replay returns the latest visible state, never re-applies older evidence.
	dF := e.mustCreateDelivery(albumID, tokHost, "r13-kF", deliveryCreateBody(vF, "daily", "sess-F", "", 2))
	oldBody := outcomeBody("handed_off", "sess-F", shaF, vF, "m-F", "", rfcOfMs(base+6000))
	firstResp, firstOut := e.reportOutcome(albumID, dF, tokHost, "r13-F-hand", oldBody)
	if firstResp.StatusCode != 200 {
		t.Fatalf("F handoff = %d %v", firstResp.StatusCode, firstOut)
	}
	e.mustOutcome(albumID, dF, tokHost, "r13-F-confirm",
		outcomeBody("confirmed", "sess-F", shaF, vF, "chan-F", "", rfcOfMs(base+6500)))
	replayBody := outcomeBody("handed_off", "sess-F", shaF, vF, "m-F", "", rfcOfMs(base+6000))
	replayResp, replayOut := e.reportOutcome(albumID, dF, tokHost, "r13-F-hand", replayBody)
	if replayResp.StatusCode != 200 || replayResp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("F replay = %d %v", replayResp.StatusCode, replayOut)
	}
	replayData := e.data(replayResp, replayOut)
	if replayData["status"] != "confirmed" || replayData["evidence_level"] != "channel" ||
		replayData["confirmed_at"] != rfcOfMs(base+6500) {
		t.Fatalf("F replay did not return latest state: %v", replayData)
	}
	// Same key with different request body conflicts.
	conflictBody := outcomeBody("confirmed", "sess-F", shaF, vF, "chan-F2", "", rfcOfMs(base+6600))
	if r, o := e.reportOutcome(albumID, dF, tokHost, "r13-F-hand", conflictBody); r.StatusCode != 409 || errCode(o) != "key_conflict" {
		t.Fatalf("F same-key conflict = %d %v", r.StatusCode, o)
	}

	// Revocation precedes replay; old key cannot update or read status back.
	e.revokeGrant(tokOwnerA, binding1, albumID, "r13-revoke")
	revokeReplay, revokeOut := e.reportOutcome(albumID, dF, tokHost, "r13-F-confirm",
		outcomeBody("confirmed", "sess-F", shaF, vF, "chan-F", "", rfcOfMs(base+6500)))
	if revokeReplay.StatusCode != 404 {
		t.Fatalf("revoked R13 replay = %d %v", revokeReplay.StatusCode, revokeOut)
	}
	_ = base
}
