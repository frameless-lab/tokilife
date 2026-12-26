package server

import (
	"testing"
	"time"
)

// TestV2R11PendingCursorDoesNotSkipOnStateChangeAndExpiry reproduces the
// offset-cursor bug: A and B are reserved, pending limit=1 returns B first;
// after B is confirmed, continuing with the original cursor skipped A. The
// keyset cursor must return A, including after A's lease expires (unknown).
func TestV2R11PendingCursorDoesNotSkipOnStateChangeAndExpiry(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	clock := useFakeClock(e, base)
	const min = int64(time.Minute / time.Millisecond)
	cid, albumID := e.createAlbumCID(tokOwnerA, "r11c-create", "小蓝")
	rev := e.updateAlbumSharing(tokOwnerA, cid, "r11c-limits", 1, true, 5, 35, 3, 120)
	vA, _, _ := e.uploadDailyAsset(albumID, "r11c-upA", "src:r11c-A", "照片A客厅", 12, 52, 92)
	vB, shaB, _ := e.uploadDailyAsset(albumID, "r11c-upB", "src:r11c-B", "照片B厨房", 22, 62, 102)
	e.bindDeliveryHost(tokHost, tokOwnerA, "r11c-bind", albumID)

	dA := e.mustCreateDelivery(albumID, tokHost, "r11c-kA", deliveryCreateBody(vA, "daily", "sess-A", "", rev))
	clock.Store(base + 1000)
	dB := e.mustCreateDelivery(albumID, tokHost, "r11c-kB", deliveryCreateBody(vB, "daily", "sess-B", "", rev))

	listPending := func(cursor string) (int, []map[string]any, string) {
		t.Helper()
		path := "/v2/albums/" + albumID + "/deliveries?state=pending&limit=1"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		resp, out := e.do("GET", path, tokHost, "", nil)
		if resp.StatusCode != 200 {
			t.Fatalf("R11 list cursor=%q = %d %v", cursor, resp.StatusCode, out)
		}
		data := e.data(resp, out)
		var items []map[string]any
		for _, raw := range data["items"].([]any) {
			items = append(items, raw.(map[string]any))
		}
		next, _ := data["next_cursor"].(string)
		return resp.StatusCode, items, next
	}

	_, page1, cursor1 := listPending("")
	if len(page1) != 1 || page1[0]["delivery_id"] != dB || cursor1 == "" {
		t.Fatalf("page1 = %v cursor=%q, want only %s with next cursor", page1, cursor1, dB)
	}
	// B leaves pending while the caller is paging.
	clock.Store(base + 2000)
	e.mustOutcome(albumID, dB, tokHost, "r11c-oB",
		outcomeBody("handed_off", "sess-B", shaB, "", "msg-B", "", rfcOfMs(base+2000)))
	_, page2, _ := listPending(cursor1)
	if len(page2) != 1 || page2[0]["delivery_id"] != dA || page2[0]["status"] != "reserved" {
		t.Fatalf("page2 after B state change = %v, want A reserved (no silent skip)", page2)
	}

	// After A's lease expires it is still a pending unknown record and must not
	// be skipped by the original cursor either.
	clock.Store(base + 5*min + 5000)
	_, pendingAfterExpiry, _ := listPending("")
	if len(pendingAfterExpiry) != 1 || pendingAfterExpiry[0]["delivery_id"] != dA || pendingAfterExpiry[0]["status"] != "unknown" {
		t.Fatalf("pending after lease expiry = %v, want A unknown", pendingAfterExpiry)
	}
	_, page2Expired, _ := listPending(cursor1)
	if len(page2Expired) != 1 || page2Expired[0]["delivery_id"] != dA || page2Expired[0]["status"] != "unknown" {
		t.Fatalf("page2 after A lease expiry = %v, want A unknown (no silent skip)", page2Expired)
	}
	_ = pendingAfterExpiry
}
