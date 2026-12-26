package server

import (
	"testing"
	"time"
)

func TestV2R13EvidenceUpgradeDoesNotRestartWindowOrRecount(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	clock := useFakeClock(e, base)
	cid, albumID := e.createAlbumCID(tokOwnerA, "d-cool", "小蓝")
	e.updateAlbumSharing(tokOwnerA, cid, "d-cool-limits", 1, true, 1, 35, 3, 120)
	vA, shaA, _ := e.uploadDailyAsset(albumID, "d-cool-upA", "src:coolA", "照片A", 151, 161, 171)
	vB, _, _ := e.uploadDailyAsset(albumID, "d-cool-upB", "src:coolB", "照片B", 152, 162, 172)
	e.bindDeliveryHost(tokHost, tokOwnerA, "d-cool-bind", albumID)

	dA := e.mustCreateDelivery(albumID, tokHost, "cool-kA", deliveryCreateBody(vA, "daily", "sess-A", "", 2))
	e.mustOutcome(albumID, dA, tokHost, "cool-oA-hand",
		outcomeBody("handed_off", "sess-A", shaA, vA, "msg-A", "", rfcOfMs(base+1000)))
	// Upgrade to channel confirmation later; the effective delivery time and the
	// rolling window must still be anchored to the first hand-off, not restarted.
	clock.Store(base + 10*int64(time.Minute/time.Millisecond))
	e.mustOutcome(albumID, dA, tokHost, "cool-oA-confirm",
		outcomeBody("confirmed", "sess-A", shaA, vA, "chan-A", "", rfcOfMs(clock.Load())))
	item := e.deliveryItem(albumID, tokHost, dA)
	if item["status"] != "confirmed" || item["evidence_level"] != "channel" ||
		item["handed_off_at"] != rfcOfMs(base+1000) ||
		item["confirmed_at"] != rfcOfMs(base+10*int64(time.Minute/time.Millisecond)) {
		t.Fatalf("upgraded delivery view = %v", item)
	}
	usage := e.albumUsageData(cid)
	daily := usage["share_windows"].(map[string]any)["daily"].(map[string]any)
	wantNext := rfcOfMs(base + 1000 + 35*int64(time.Minute/time.Millisecond))
	if daily["used"] != float64(1) || daily["effective_deliveries"] != float64(1) ||
		daily["next_eligible_at"] != wantNext {
		t.Fatalf("upgrade restarted cooldown or double-counted: %v (want next %s)", daily, wantNext)
	}
	// After the hand-off window slides out, a new photo can be reserved even
	// though the confirmation observed time is later.
	clock.Store(base + 1000 + 35*int64(time.Minute/time.Millisecond) + 1000)
	if dailyAfter := e.albumUsageData(cid)["share_windows"].(map[string]any)["daily"].(map[string]any); dailyAfter["used"] != float64(0) {
		t.Fatalf("window did not expire from handoff time: %v", dailyAfter)
	}
	e.mustCreateDelivery(albumID, tokHost, "cool-kB", deliveryCreateBody(vB, "daily", "sess-B", "", 2))
}
