package server

import (
	"testing"
	"time"
)

// TestV2R10ShareLimitRetryAtIsActuallyEligible reproduces the over-quota
// recovery bug: with daily limit 2 / 35 minutes, A and B reserved at t0,
// B confirmed at +1m, C reserved at +6m and A confirmed late at +7m, usage is
// 3/2. The retry moment must be the second earliest exit (+36m), not the
// earliest lease expiry (+11m): at retry_at+1s creating a new delivery must
// return 201.
func TestV2R10ShareLimitRetryAtIsActuallyEligible(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	clock := useFakeClock(e, base)
	const min = int64(time.Minute / time.Millisecond)
	cid, albumID := e.createAlbumCID(tokOwnerA, "win-create", "小蓝")
	rev := e.updateAlbumSharing(tokOwnerA, cid, "win-limits", 1, true, 2, 35, 3, 120)
	vA, shaA, _ := e.uploadDailyAsset(albumID, "win-upA", "src:win-A", "照片A客厅", 11, 51, 91)
	vB, shaB, _ := e.uploadDailyAsset(albumID, "win-upB", "src:win-B", "照片B厨房", 21, 61, 101)
	vC, _, _ := e.uploadDailyAsset(albumID, "win-upC", "src:win-C", "照片C阳台", 31, 71, 111)
	vD, _, _ := e.uploadDailyAsset(albumID, "win-upD", "src:win-D", "照片D书桌", 41, 81, 121)
	e.bindDeliveryHost(tokHost, tokOwnerA, "win-bind", albumID)

	t0 := base
	dA := e.mustCreateDelivery(albumID, tokHost, "win-kA", deliveryCreateBody(vA, "daily", "sess-A", "", rev))
	dB := e.mustCreateDelivery(albumID, tokHost, "win-kB", deliveryCreateBody(vB, "daily", "sess-B", "", rev))
	clock.Store(t0 + 1*min)
	e.mustOutcome(albumID, dB, tokHost, "win-oB",
		outcomeBody("confirmed", "sess-B", shaB, vB, "chan-B", "", rfcOfMs(t0+1*min)))
	clock.Store(t0 + 6*min)
	e.mustCreateDelivery(albumID, tokHost, "win-kC", deliveryCreateBody(vC, "daily", "sess-C", "", rev))
	clock.Store(t0 + 7*min)
	e.mustOutcome(albumID, dA, tokHost, "win-oA",
		outcomeBody("confirmed", "sess-A", shaA, vA, "chan-A", "", rfcOfMs(t0+7*min)))

	want := rfcOfMs(t0 + 36*min)
	windowOf := func() map[string]any {
		t.Helper()
		return e.albumUsageData(cid)["share_windows"].(map[string]any)["daily"].(map[string]any)
	}
	w := windowOf()
	if w["used"] != float64(3) || w["limit"] != float64(2) || w["next_eligible_at"] != want {
		t.Fatalf("over-quota window = %v, want used=3 next_eligible_at=%s", w, want)
	}
	// R09 shareability reports the same next eligible moment.
	searchResp, searchOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost, "", map[string]any{"limit": 10})
	if searchResp.StatusCode != 200 {
		t.Fatalf("R09 at over-quota = %d %v", searchResp.StatusCode, searchOut)
	}
	shareability := e.data(searchResp, searchOut)["shareability"].(map[string]any)
	if shareability["state"] != "blocked" || shareability["retry_at"] != want {
		t.Fatalf("R09 shareability = %v, want blocked retry_at=%s", shareability, want)
	}
	// R10 at over-quota returns the same retry_at.
	earlyResp, earlyOut := e.createDelivery(albumID, tokHost, "win-kD-early", deliveryCreateBody(vD, "daily", "sess-D", "", rev))
	if earlyResp.StatusCode != 409 || errCode(earlyOut) != "share_limit" ||
		earlyOut["error"].(map[string]any)["retry_at"] != want {
		t.Fatalf("D at +7m = %d %v, want 409 share_limit retry_at=%s", earlyResp.StatusCode, earlyOut, want)
	}
	// The old (wrong) retry moment +11m still cannot create: only C's lease
	// exited, leaving A and B full.
	clock.Store(t0 + 11*min + 1000)
	oldResp, oldOut := e.createDelivery(albumID, tokHost, "win-kD-oldtime", deliveryCreateBody(vD, "daily", "sess-D", "", rev))
	if oldResp.StatusCode != 409 || errCode(oldOut) != "share_limit" ||
		oldOut["error"].(map[string]any)["retry_at"] != want {
		t.Fatalf("D at +11m = %d %v, want still 409 share_limit retry_at=%s", oldResp.StatusCode, oldOut, want)
	}
	// One second after the returned retry_at, creation must succeed.
	clock.Store(t0 + 36*min + 1000)
	okResp, okOut := e.createDelivery(albumID, tokHost, "win-kD-final", deliveryCreateBody(vD, "daily", "sess-D", "", rev))
	if okResp.StatusCode != 201 {
		t.Fatalf("D at retry_at+1s = %d %v, want 201", okResp.StatusCode, okOut)
	}
}
