package server

import (
	"testing"
	"time"
)

func TestV2R11ListDeliveriesAuthFiltersStatesPaginationAndReplay(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	clock := useFakeClock(e, base)
	cid, albumID := e.createAlbumCID(tokOwnerA, "d-r11", "小蓝")
	e.updateAlbumSharing(tokOwnerA, cid, "d-r11-limits", 1, true, 10, 35, 3, 120)
	vA, shaA, _ := e.uploadDailyAsset(albumID, "d-r11-upA", "src:A", "照片A", 11, 22, 33)
	vB, _, _ := e.uploadDailyAsset(albumID, "d-r11-upB", "src:B", "照片B", 44, 55, 66)
	vC, _, _ := e.uploadDailyAsset(albumID, "d-r11-upC", "src:C", "照片C", 77, 88, 99)
	vD, _, _ := e.uploadDailyAsset(albumID, "d-r11-upD", "src:D", "照片D", 101, 111, 121)
	vE, _, _ := e.uploadDailyAsset(albumID, "d-r11-upE", "src:E", "照片E", 131, 141, 151)

	// Unbound host cannot list.
	if r, o := e.do("GET", "/v2/albums/"+albumID+"/deliveries", tokHost, "", nil); r.StatusCode != 403 || errCode(o) != "binding_required" {
		t.Fatalf("unbound R11 = %d %v", r.StatusCode, o)
	}
	binding1 := e.bindDeliveryHost(tokHost, tokOwnerA, "d-r11-bind1", albumID)
	binding2 := e.bindDeliveryHost(tokHost2, tokOwnerA, "d-r11-bind2", albumID)

	// d1: handed_off; d2: unknown; d3: reserved then expired; d4: released.
	d1 := e.mustCreateDelivery(albumID, tokHost, "r11-k1", deliveryCreateBody(vA, "daily", "sess-1", "", 2))
	e.mustOutcome(albumID, d1, tokHost, "r11-o1", outcomeBody("handed_off", "sess-1", shaA, vA, "msg-1", "", rfcOfMs(base+1000)))
	d2 := e.mustCreateDelivery(albumID, tokHost, "r11-k2", deliveryCreateBody(vB, "daily", "sess-2", "", 2))
	e.mustOutcome(albumID, d2, tokHost, "r11-o2", outcomeBody("unknown", "sess-2", "", "", "", "timeout", rfcOfMs(base+2000)))
	d3 := e.mustCreateDelivery(albumID, tokHost, "r11-k3", deliveryCreateBody(vC, "daily", "sess-3", "", 2))
	clock.Store(base + int64(5*time.Minute/time.Millisecond) + 5000)
	// d4 uses a different photo after d3 expired but still within daily window (only d1 effective).
	d4 := e.mustCreateDelivery(albumID, tokHost, "r11-k4", deliveryCreateBody(vD, "daily", "sess-4", "", 2))
	e.mustOutcome(albumID, d4, tokHost, "r11-o4", outcomeBody("released", "sess-4", "", "", "", "attachment_rejected", rfcOfMs(base+int64(5*time.Minute/time.Millisecond)+6000)))
	// Host 2 owns its own delivery, invisible to host 1.
	dH := e.mustCreateDelivery(albumID, tokHost2, "r11-kH", deliveryCreateBody(vE, "daily", "sess-h", "", 2))

	list := func(album, token, query string) (int, map[string]any) {
		t.Helper()
		path := "/v2/albums/" + album + "/deliveries"
		if query != "" {
			path += "?" + query
		}
		resp, out := e.do("GET", path, token, "", nil)
		return resp.StatusCode, out
	}
	itemsOf := func(out map[string]any) []map[string]any {
		t.Helper()
		raw, _ := out["data"].(map[string]any)["items"].([]any)
		outItems := make([]map[string]any, 0, len(raw))
		for _, it := range raw {
			outItems = append(outItems, it.(map[string]any))
		}
		return outItems
	}
	// Read-only guarantee for list queries.
	opsBefore := countTable(t, e, "operations")
	delBefore := countTable(t, e, "deliveries")
	// Manager sees the whole album; hosts see only their own binding within grant.
	adminStatus, adminOut := list(albumID, tokOwnerA, "state=all&limit=100")
	if adminStatus != 200 || len(itemsOf(adminOut)) != 5 {
		t.Fatalf("manager list = %d items=%d out=%v", adminStatus, len(itemsOf(adminOut)), adminOut)
	}
	host1Status, host1Out := list(albumID, tokHost, "state=all&limit=100")
	host1Items := itemsOf(host1Out)
	if host1Status != 200 || len(host1Items) != 4 {
		t.Fatalf("host1 list = %d items=%d", host1Status, len(host1Items))
	}
	for _, it := range host1Items {
		if it["delivery_id"] == dH {
			t.Fatalf("host1 leaked host2 delivery")
		}
	}
	host2Status, host2Out := list(albumID, tokHost2, "state=all&limit=100")
	host2Items := itemsOf(host2Out)
	if host2Status != 200 || len(host2Items) != 1 || host2Items[0]["delivery_id"] != dH {
		t.Fatalf("host2 list = %d items=%v", host2Status, host2Items)
	}
	// Other manager / revoked / unauth.
	if st, _ := list(albumID, tokOwnerB, "state=all"); st != 404 {
		t.Fatalf("cross-space manager list = %d, want 404", st)
	}
	if st, _ := list(albumID, tokLegacyOwnerA, "state=all"); st != 403 {
		t.Fatalf("legacy list = %d, want 403", st)
	}
	if st, _ := list(albumID, "", "state=all"); st != 401 {
		t.Fatalf("anonymous list = %d, want 401", st)
	}

	// Default pending includes active reservations and all unknown records.
	st, out := list(albumID, tokHost, "")
	if st != 200 {
		t.Fatalf("pending list = %d %v", st, out)
	}
	pendingItems := itemsOf(out)
	if len(pendingItems) != 2 {
		t.Fatalf("pending items = %v, want d2+d3", pendingItems)
	}
	for _, it := range pendingItems {
		if it["status"] != "unknown" {
			t.Fatalf("pending item status = %v, want unknown", it)
		}
		if it["delivery_id"] != d2 && it["delivery_id"] != d3 {
			t.Fatalf("unexpected pending item %v", it)
		}
	}
	for state, wantIDs := range map[string][]string{
		"unknown":    {d2, d3},
		"handed_off": {d1},
		"released":   {d4},
		"reserved":   {},
		"confirmed":  {},
	} {
		r, o := list(albumID, tokHost, "state="+state)
		if r != 200 {
			t.Fatalf("state %s list = %d %v", state, r, o)
		}
		got := itemsOf(o)
		wantSet := map[string]bool{}
		for _, id := range wantIDs {
			wantSet[id] = true
		}
		if len(got) != len(wantSet) {
			t.Fatalf("state %s items = %v, want %v", state, got, wantIDs)
		}
		for _, it := range got {
			id, _ := it["delivery_id"].(string)
			if !wantSet[id] {
				t.Fatalf("state %s item = %v, want %v", state, id, wantIDs)
			}
		}
	}
	if r, o := list(albumID, tokHost, "state=bogus"); r != 422 || errCode(o) != "invalid_argument" || errField(o) != "state" {
		t.Fatalf("invalid state = %d %v", r, o)
	}
	if r, o := list(albumID, tokHost, "unknown_param=1"); r != 422 || errCode(o) != "invalid_argument" {
		t.Fatalf("unknown query param = %d %v", r, o)
	}
	if r, o := list(albumID, tokHost, "state=all&state=unknown"); r != 422 {
		t.Fatalf("duplicate query param = %d %v", r, o)
	}
	if r, o := list(albumID, tokHost, "delivery_id="+d1+"&request_key=r11-k1"); r != 422 || errCode(o) != "invalid_argument" {
		t.Fatalf("both id and key = %d %v", r, o)
	}

	// Delivery view fields and cross-subject/empty filters.
	d1Item := e.deliveryItem(albumID, tokHost, d1)
	if d1Item["status"] != "handed_off" || d1Item["version_id"] != vA || d1Item["kind"] != "daily" ||
		d1Item["evidence_level"] != "best_effort" ||
		d1Item["handed_off_at"] != rfcOfMs(base+1000) {
		t.Fatalf("d1 view = %v", d1Item)
	}
	if _, has := d1Item["confirmed_at"]; has {
		t.Fatalf("handed_off view has confirmed_at: %v", d1Item)
	}
	if d1Item["created_at"] == nil || d1Item["updated_at"] == nil {
		t.Fatalf("d1 view missing timestamps: %v", d1Item)
	}
	if _, has := d1Item["confirmed_at"]; has {
		t.Fatalf("unexpected confirmed_at")
	}
	// Same album other host cannot see d1, empty result 200.
	if r, o := list(albumID, tokHost2, "delivery_id="+d1); r != 200 || len(itemsOf(o)) != 0 {
		t.Fatalf("other host delivery_id filter = %d %v", r, o)
	}
	if r, o := list(albumID, tokHost, "delivery_id=d-missing"); r != 200 || len(itemsOf(o)) != 0 {
		t.Fatalf("missing delivery_id filter = %d %v", r, o)
	}
	// request_key resolves to at most one item for the current principal only.
	if r, o := list(albumID, tokHost, "request_key=r11-k1"); r != 200 || len(itemsOf(o)) != 1 || itemsOf(o)[0]["delivery_id"] != d1 {
		t.Fatalf("host request_key filter = %d %v", r, o)
	}
	if r, o := list(albumID, tokHost2, "request_key=r11-k1"); r != 200 || len(itemsOf(o)) != 0 {
		t.Fatalf("cross-principal request_key = %d %v", r, o)
	}
	if r, o := list(albumID, tokOwnerA, "request_key=r11-k1"); r != 200 || len(itemsOf(o)) != 0 {
		t.Fatalf("manager request_key should be principal-scoped = %d %v", r, o)
	}
	if r, o := list(albumID, tokHost, "request_key=r-missing"); r != 200 || len(itemsOf(o)) != 0 {
		t.Fatalf("missing request_key = %d %v", r, o)
	}
	if r, o := list(albumID, tokHost, "request_key=r11-k4"); r != 200 || len(itemsOf(o)) != 1 || itemsOf(o)[0]["status"] != "released" {
		t.Fatalf("released request_key lookup = %d %v", r, o)
	}

	// Pagination and cursor scope binding.
	page1Status, page1Out := list(albumID, tokHost, "state=all&limit=3")
	page1 := itemsOf(page1Out)
	next1, _ := page1Out["data"].(map[string]any)["next_cursor"].(string)
	if page1Status != 200 || len(page1) != 3 || next1 == "" {
		t.Fatalf("page1 = %d items=%d cursor=%q", page1Status, len(page1), next1)
	}
	page2Status, page2Out := list(albumID, tokHost, "state=all&limit=3&cursor="+next1)
	page2 := itemsOf(page2Out)
	next2, _ := page2Out["data"].(map[string]any)["next_cursor"].(string)
	if page2Status != 200 || len(page2) != 1 || next2 != "" {
		t.Fatalf("page2 = %d items=%d cursor=%q", page2Status, len(page2), next2)
	}
	seen := map[string]bool{}
	for _, it := range append(page1, page2...) {
		id, _ := it["delivery_id"].(string)
		if seen[id] {
			t.Fatalf("pagination duplicated %s", id)
		}
		seen[id] = true
	}
	if len(seen) != 4 {
		t.Fatalf("paginated ids = %v, want 4 host1 deliveries", seen)
	}
	// First page order is stable across repeated calls.
	_, page1AgainOut := list(albumID, tokHost, "state=all&limit=3")
	page1Again := itemsOf(page1AgainOut)
	for i := range page1 {
		if page1[i]["delivery_id"] != page1Again[i]["delivery_id"] {
			t.Fatalf("pagination order changed at %d", i)
		}
	}
	if r, o := list(albumID, tokHost, "state=pending&limit=2&cursor="+next1); r != 409 || errCode(o) != "stale_cursor" {
		t.Fatalf("cursor with changed filter = %d %v", r, o)
	}
	if r, o := list(albumID, tokHost2, "state=all&limit=2&cursor="+next1); r != 409 || errCode(o) != "stale_cursor" {
		t.Fatalf("cursor cross-principal = %d %v", r, o)
	}
	if r, o := list(albumID, tokHost, "state=all&cursor=not-a-cursor"); r != 409 || errCode(o) != "stale_cursor" {
		t.Fatalf("invalid cursor = %d %v", r, o)
	}
	if r, o := list(albumID, tokHost, "state=all&limit=0"); r != 422 || errField(o) != "limit" {
		t.Fatalf("invalid limit = %d %v", r, o)
	}
	if r, o := list(albumID, tokHost, "state=all&limit=101"); r != 422 || errField(o) != "limit" {
		t.Fatalf("invalid limit high = %d %v", r, o)
	}
	// R11 is strictly read-only.
	if countTable(t, e, "operations") != opsBefore || countTable(t, e, "deliveries") != delBefore {
		t.Fatalf("R11 modified tables")
	}

	// Revoked grant hides the album even for old delivery_id/request_key.
	e.revokeGrant(tokOwnerA, binding1, albumID, "d-r11-revoke1")
	if r, o := list(albumID, tokHost, "delivery_id="+d1); r != 404 {
		t.Fatalf("revoked host delivery_id list = %d %v", r, o)
	}
	if r, o := list(albumID, tokHost, "request_key=r11-k1"); r != 404 {
		t.Fatalf("revoked host request_key list = %d %v", r, o)
	}
	_ = binding2
}
