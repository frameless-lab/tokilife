package server

import (
	"testing"
	"time"
)

func TestW3ISessionHistoryAndSharedLimits(t *testing.T) {
	e := setupV2Env(t)
	now := testBaseMs()
	useFakeClock(e, now)
	cid, album := e.createAlbumCID(tokOwnerA, "w3i", "小蓝")
	x, hash, _ := e.uploadDailyAsset(album, "upload-x", "src:X", "雨夜", 20, 40, 60)
	y, _, _ := e.uploadDailyAsset(album, "upload-y", "src:Y", "晴天", 30, 50, 70)
	e.bindDeliveryHost(tokHost, tokOwnerA, "bind", album)
	search := func(token, session string, body map[string]any) map[string]any {
		t.Helper()
		if session != "" {
			body["session_ref"] = session
		}
		r, o := e.do("POST", "/v2/albums/"+album+"/photos/search", token, "", body)
		if r.StatusCode != 200 {
			t.Fatal(o)
		}
		return e.data(r, o)
	}
	share := func(session, status string) string {
		t.Helper()
		d := e.mustCreateDelivery(album, tokHost, "share-"+session, deliveryCreateBody(x, "daily", session, "", 1))
		e.mustOutcome(album, d, tokHost, "report-"+session, outcomeBody(status, session, hash, x, "msg-"+session, "", rfcOfMs(now)))
		return d
	}
	a := share("A", "handed_off")
	for _, c := range []struct{ token, session, want string }{{tokHost, "A", "shared"}, {tokHost, "B", "unshared"}, {tokOwnerA, "", "shared"}} {
		data := search(c.token, c.session, map[string]any{"version_id": x})
		if data["items"].([]any)[0].(map[string]any)["history"] != c.want || data["shareability"].(map[string]any)["state"] != "allowed" {
			t.Fatal(c, data)
		}
	}
	for _, q := range []map[string]any{{"history": "shared"}, {"recall": map[string]any{"latest": true}}, {"recall": map[string]any{"delivery_id": a}}} {
		if got := search(tokHost, "B", q)["items"].([]any); len(got) != 0 {
			t.Fatal("A history in B", got)
		}
	}
	if r, o := e.createDelivery(album, tokHost, "repeat", deliveryCreateBody(x, "daily", "A", "", 1)); r.StatusCode != 409 || errCode(o) != "stale_candidate" {
		t.Fatal(o)
	}
	b := share("B", "confirmed")
	rows, err := e.srv.v2.store.ListDeliveriesByAlbum(spaceA, album)
	if err != nil || len(rows) != 2 || a == b {
		t.Fatal(rows, err)
	}
	for _, d := range rows {
		if d.VersionID != x || !d.HasShareEvidence() || map[string]string{"A": a, "B": b}[d.SessionRef.String] != d.DeliveryID {
			t.Fatal(d)
		}
	}
	if w := e.albumUsageData(cid)["share_windows"].(map[string]any)["daily"].(map[string]any); w["used"] != float64(2) {
		t.Fatal(w)
	}
	if r, o := e.createDelivery(album, tokHost, "limit", deliveryCreateBody(y, "daily", "B", "", 1)); r.StatusCode != 409 || errCode(o) != "share_limit" {
		t.Fatal(o)
	}
	if view := search(tokHost, "C", map[string]any{})["shareability"].(map[string]any); view["state"] != "blocked" {
		t.Fatal(view)
	}
}

func TestV2DeliveryWindowExpiryLateConfirmationAndRejectReleaseConsistency(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	clock := useFakeClock(e, base)
	cid, albumID := e.createAlbumCID(tokOwnerA, "d-e2e", "小蓝")
	min := int64(time.Minute / time.Millisecond)
	sec := int64(time.Second / time.Millisecond)
	vA, shaA, _ := e.uploadDailyAsset(albumID, "d-e2e-upA", "src:e2e-A", "照片A客厅", 10, 50, 90)
	vB, shaB, _ := e.uploadDailyAsset(albumID, "d-e2e-upB", "src:e2e-B", "照片B厨房", 20, 60, 100)
	vC, shaC, _ := e.uploadDailyAsset(albumID, "d-e2e-upC", "src:e2e-C", "照片C阳台", 30, 70, 110)
	vD, shaD, _ := e.uploadDailyAsset(albumID, "d-e2e-upD", "src:e2e-D", "照片D书桌", 40, 80, 120)
	vE, _, _ := e.uploadDailyAsset(albumID, "d-e2e-upE", "src:e2e-E", "照片E卧室", 50, 90, 130)
	e.bindDeliveryHost(tokHost, tokOwnerA, "d-e2e-bind", albumID)

	t0 := base
	// A pending, B delivered: two slots of the 2-per-35-minute daily window.
	dA := e.mustCreateDelivery(albumID, tokHost, "e2e-kA", deliveryCreateBody(vA, "daily", "sess-A", "", 1))
	dB := e.mustCreateDelivery(albumID, tokHost, "e2e-kB", deliveryCreateBody(vB, "daily", "sess-B", "", 1))
	e.mustOutcome(albumID, dB, tokHost, "e2e-oB",
		outcomeBody("handed_off", "sess-B", shaB, vB, "msg-B", "", rfcOfMs(t0+1000)))

	windowOf := func(kind string) map[string]any {
		t.Helper()
		u := e.albumUsageData(cid)
		return u["share_windows"].(map[string]any)[kind].(map[string]any)
	}
	w := windowOf("daily")
	if w["used"] != float64(2) || w["limit"] != float64(2) || w["active_reservations"] != float64(1) ||
		w["effective_deliveries"] != float64(1) || w["next_eligible_at"] != rfcOfMs(t0+5*min) {
		t.Fatalf("t0 daily window = %v", w)
	}
	if r, o := e.createDelivery(albumID, tokHost, "e2e-kC-early", deliveryCreateBody(vC, "daily", "sess-C", "", 1)); r.StatusCode != 409 || errCode(o) != "share_limit" ||
		o["error"].(map[string]any)["retry_at"] != rfcOfMs(t0+5*min) {
		t.Fatalf("t0 C over limit = %d %v", r.StatusCode, o)
	}
	shareResp, shareOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost, "", map[string]any{"limit": 10})
	if shareResp.StatusCode != 200 {
		t.Fatalf("R09 at limit = %d %v", shareResp.StatusCode, shareOut)
	}
	shareability := e.data(shareResp, shareOut)["shareability"].(map[string]any)
	if shareability["state"] != "blocked" || shareability["retry_at"] != rfcOfMs(t0+5*min) {
		t.Fatalf("R09 shareability at limit = %v", shareability)
	}

	// A's lease expires: it stops occupying without being marked released.
	clock.Store(t0 + 5*min + 1000)
	if item := e.deliveryItem(albumID, tokHost, dA); item["status"] != "unknown" {
		t.Fatalf("expired A status = %v", item["status"])
	}
	w = windowOf("daily")
	if w["used"] != float64(1) || w["active_reservations"] != float64(0) ||
		w["effective_deliveries"] != float64(1) || w["next_eligible_at"] != nil {
		t.Fatalf("after A expiry window = %v", w)
	}
	dC := e.mustCreateDelivery(albumID, tokHost, "e2e-kC", deliveryCreateBody(vC, "daily", "sess-C", "", 1))
	earlyDResp, earlyDOut := e.createDelivery(albumID, tokHost, "e2e-kD-blocked", deliveryCreateBody(vD, "daily", "sess-D", "", 1))
	if earlyDResp.StatusCode != 409 || errCode(earlyDOut) != "share_limit" ||
		earlyDOut["error"].(map[string]any)["retry_at"] != rfcOfMs(t0+10*min+1000) {
		t.Fatalf("after C reserve D = %d %v", earlyDResp.StatusCode, earlyDOut)
	}

	// A confirms late at real time after expiry; old permit is not restored.
	lateAt := t0 + 7*min
	clock.Store(lateAt)
	late := e.mustOutcome(albumID, dA, tokHost, "e2e-oA-late",
		outcomeBody("confirmed", "sess-A", shaA, vA, "chan-A", "", rfcOfMs(lateAt)))
	if late["status"] != "confirmed" || late["confirmed_at"] != rfcOfMs(lateAt) ||
		late["handed_off_at"] != nil || late["evidence_level"] != "channel" {
		t.Fatalf("late A confirmation = %v", late)
	}
	if st, _, _, _ := e.downloadDeliveryMedia(albumID, dA, tokHost); st != 410 {
		t.Fatalf("old A media permit after late confirm = %d, want 410", st)
	}
	if st, _, body, _ := e.downloadDeliveryMedia(albumID, dC, tokHost); st != 200 || len(body) == 0 {
		t.Fatalf("C valid media = %d len=%d", st, len(body))
	}
	w = windowOf("daily")
	if w["used"] != float64(3) || w["active_reservations"] != float64(1) ||
		w["effective_deliveries"] != float64(2) || w["next_eligible_at"] != rfcOfMs(t0+35*min+1000) {
		t.Fatalf("late confirmation window = %v", w)
	}
	lateDResp, lateDOut := e.createDelivery(albumID, tokHost, "e2e-kD-afterlate", deliveryCreateBody(vD, "daily", "sess-D", "", 1))
	if lateDResp.StatusCode != 409 || errCode(lateDOut) != "share_limit" ||
		lateDOut["error"].(map[string]any)["retry_at"] != rfcOfMs(t0+35*min+1000) {
		t.Fatalf("D after late confirm = %d %v", lateDResp.StatusCode, lateDOut)
	}

	// R11/R09/R04 all read the same ledger facts at the peak.
	allResp, allOut := e.do("GET", "/v2/albums/"+albumID+"/deliveries?state=all&limit=100", tokHost, "", nil)
	if allResp.StatusCode != 200 {
		t.Fatalf("R11 all = %d %v", allResp.StatusCode, allOut)
	}
	allItems := e.data(allResp, allOut)["items"].([]any)
	statusByID := map[string]any{}
	for _, raw := range allItems {
		it := raw.(map[string]any)
		statusByID[it["delivery_id"].(string)] = it["status"]
	}
	if statusByID[dA] != "confirmed" || statusByID[dB] != "handed_off" || statusByID[dC] != "reserved" {
		t.Fatalf("R11 statuses at peak = %v", statusByID)
	}
	searchResp, searchOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost, "", map[string]any{"limit": 10})
	if searchResp.StatusCode != 200 {
		t.Fatalf("R09 peak search = %d %v", searchResp.StatusCode, searchOut)
	}
	historyByVersion := map[string]any{}
	for _, raw := range e.data(searchResp, searchOut)["items"].([]any) {
		it := raw.(map[string]any)
		historyByVersion[it["version_id"].(string)] = it["history"]
	}
	if historyByVersion[vA] != "shared" || historyByVersion[vB] != "shared" ||
		historyByVersion[vC] != "unknown" || historyByVersion[vD] != "unshared" {
		t.Fatalf("R09 histories at peak = %v", historyByVersion)
	}
	latestResp, latestOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost, "", map[string]any{
		"recall": map[string]any{"latest": true},
	})
	if latestResp.StatusCode != 200 {
		t.Fatalf("R09 latest = %d %v", latestResp.StatusCode, latestOut)
	}
	latestItems := e.data(latestResp, latestOut)["items"].([]any)
	if len(latestItems) != 1 {
		t.Fatalf("R09 latest items = %v", latestItems)
	}
	latestItem := latestItems[0].(map[string]any)
	if latestItem["delivery_id"] != dA || latestItem["status"] != "confirmed" {
		t.Fatalf("R09 latest at peak = %v, want late-confirmed A", latestItem)
	}

	// C expires without report: occupancy drops, unknown remains; B still holds
	// one effective slot until its own window slides out.
	clock.Store(t0 + 10*min + 2000)
	if item := e.deliveryItem(albumID, tokHost, dC); item["status"] != "unknown" {
		t.Fatalf("expired C status = %v", item["status"])
	}
	w = windowOf("daily")
	if w["used"] != float64(2) || w["active_reservations"] != float64(0) ||
		w["effective_deliveries"] != float64(2) || w["next_eligible_at"] != rfcOfMs(t0+35*min+1000) {
		t.Fatalf("after C expiry window = %v", w)
	}
	stillD, stillDOut := e.createDelivery(albumID, tokHost, "e2e-kD-still", deliveryCreateBody(vD, "daily", "sess-D", "", 1))
	if stillD.StatusCode != 409 || errCode(stillDOut) != "share_limit" ||
		stillDOut["error"].(map[string]any)["retry_at"] != rfcOfMs(t0+35*min+1000) {
		t.Fatalf("D while B+A occupy = %d %v", stillD.StatusCode, stillDOut)
	}
	// Explicit rejection of C stays not-sent and never counts as effective.
	cReleaseAt := t0 + 10*min + 2000
	e.mustOutcome(albumID, dC, tokHost, "e2e-oC-release",
		outcomeBody("released", "sess-C", shaC, vC, "", "attachment_rejected", rfcOfMs(cReleaseAt)))
	if item := e.deliveryItem(albumID, tokHost, dC); item["status"] != "released" || item["reason"] != "attachment_rejected" {
		t.Fatalf("released C view = %v", item)
	}
	if w = windowOf("daily"); w["used"] != float64(2) || w["effective_deliveries"] != float64(2) {
		t.Fatalf("C release changed effective count unexpectedly: %v", w)
	}
	// After B leaves the 35-minute window only A remains: room for D.
	clock.Store(t0 + 36*min)
	w = windowOf("daily")
	if w["used"] != float64(1) || w["effective_deliveries"] != float64(1) || w["next_eligible_at"] != nil {
		t.Fatalf("after B slides out window = %v", w)
	}
	dD := e.mustCreateDelivery(albumID, tokHost, "e2e-kD", deliveryCreateBody(vD, "daily", "sess-D", "", 1))
	// Rejecting D releases its slot without becoming an effective delivery.
	e.mustOutcome(albumID, dD, tokHost, "e2e-oD-release",
		outcomeBody("released", "sess-D", shaD, vD, "", "attachment_rejected", rfcOfMs(t0+36*min)))
	if w = windowOf("daily"); w["used"] != float64(1) || w["active_reservations"] != float64(0) || w["effective_deliveries"] != float64(1) {
		t.Fatalf("D release window = %v", w)
	}
	dE := e.mustCreateDelivery(albumID, tokHost, "e2e-kE", deliveryCreateBody(vE, "daily", "sess-E", "", 1))
	if dE == "" {
		t.Fatalf("E reservation after D release failed")
	}
	w = windowOf("daily")
	if w["used"] != float64(2) || w["active_reservations"] != float64(1) || w["effective_deliveries"] != float64(1) {
		t.Fatalf("final window = %v", w)
	}
	// R09 history for rejected C/D is unshared, while A/B stay shared.
	finalSearchResp, finalSearchOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost, "", map[string]any{"limit": 10})
	if finalSearchResp.StatusCode != 200 {
		t.Fatalf("final R09 = %d %v", finalSearchResp.StatusCode, finalSearchOut)
	}
	finalHistory := map[string]any{}
	for _, raw := range e.data(finalSearchResp, finalSearchOut)["items"].([]any) {
		it := raw.(map[string]any)
		finalHistory[it["version_id"].(string)] = it["history"]
	}
	if finalHistory[vC] != "unshared" || finalHistory[vD] != "unshared" ||
		finalHistory[vA] != "shared" || finalHistory[vB] != "shared" || finalHistory[vE] != "unknown" {
		t.Fatalf("final R09 histories = %v", finalHistory)
	}
	// Ledger statuses match R11 and database rows.
	wantStatus := map[string]string{
		dA: "confirmed", dB: "handed_off", dC: "released", dD: "released", dE: "reserved",
	}
	for id, want := range wantStatus {
		row, err := e.srv.v2.store.GetDeliveryInAlbum(spaceA, albumID, id)
		if err != nil {
			t.Fatalf("db delivery %s: %v", id, err)
		}
		if row.Status != want {
			t.Fatalf("db status %s = %s, want %s", id, row.Status, want)
		}
		if view := e.deliveryItem(albumID, tokHost, id); view["status"] != want {
			t.Fatalf("R11 status %s = %v, want %s", id, view["status"], want)
		}
	}
	_ = shaD
	_ = sec
}
