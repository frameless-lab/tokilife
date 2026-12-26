package server

import (
	"net/http"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/state"
)

func setV1TestClock(srv *CoreServer, t0 time.Time, ttl time.Duration) *time.Time {
	cur := t0.UTC()
	srv.v1ClockMu.Lock()
	srv.v1NowFn = func() time.Time {
		srv.v1ClockMu.RLock()
		defer srv.v1ClockMu.RUnlock()
		return cur
	}
	srv.v1PendingLeaseTTL = ttl
	srv.v1ClockMu.Unlock()
	return &cur
}

func advanceV1TestClock(srv *CoreServer, cur *time.Time, d time.Duration) {
	srv.v1ClockMu.Lock()
	*cur = cur.Add(d)
	srv.v1ClockMu.Unlock()
}

func TestV1PendingDeliveryLeaseExpiryAndUnknownRelease(t *testing.T) {
	srv, ts, _ := setupTestServer(t)
	tok := "tok-trusted-001"
	now := setV1TestClock(srv, time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC), 2*time.Minute)

	// 1. Reserve a delivery and verify it blocks new reservations before lease expiry.
	resp, eval1 := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu",
		"request_id":   "v1-lease-1",
		"user_text":    "看看你",
	})
	if resp.StatusCode != 200 || eval1["should_send_image"] != true {
		t.Fatalf("eval1 = %d %+v", resp.StatusCode, eval1)
	}
	deliv1 := eval1["delivery_id"].(string)
	mediaURL1 := eval1["media_url"].(string)

	resp, blocked := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu",
		"request_id":   "v1-lease-2",
		"user_text":    "再发一张",
	})
	if resp.StatusCode != 200 || blocked["blocking_delivery_id"] != deliv1 || blocked["should_send_image"] != false {
		t.Fatalf("expected active lease to block, got %d %+v", resp.StatusCode, blocked)
	}

	// 2. Advance past TTL -> lease expires, media URL becomes 404, confirm is rejected (409),
	// and a new evaluate can reserve cleanly without being wedged.
	advanceV1TestClock(srv, now, 3*time.Minute)

	mediaResp, err := http.Get(ts.URL + mediaURL1)
	if err != nil {
		t.Fatalf("get expired media: %v", err)
	}
	_ = mediaResp.Body.Close()
	if mediaResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expired delivery media status = %d, want 404", mediaResp.StatusCode)
	}

	resp, stBody := doJSON(t, "GET", ts.URL+"/v1/deliveries/"+deliv1, tok, nil)
	if resp.StatusCode != 200 || stBody["status"] != "EXPIRED" {
		t.Fatalf("expired delivery status = %d %+v, want EXPIRED", resp.StatusCode, stBody)
	}

	resp, _ = doJSON(t, "POST", ts.URL+"/v1/deliveries/"+deliv1+"/confirm", tok, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("confirm after expiry status = %d, want 409", resp.StatusCode)
	}

	// 3. New reservation succeeds; mark UNKNOWN -> blocks during TTL, then auto-expires past TTL.
	resp, eval2 := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu",
		"request_id":   "v1-lease-3",
		"user_text":    "试穿一件出门的衣服",
		"mode":         "try_on",
	})
	if resp.StatusCode != 200 || eval2["should_send_image"] != true {
		t.Fatalf("eval2 after expiry = %d %+v", resp.StatusCode, eval2)
	}
	deliv2 := eval2["delivery_id"].(string)

	resp, unkBody := doJSON(t, "POST", ts.URL+"/v1/deliveries/"+deliv2+"/unknown", tok, nil)
	if resp.StatusCode != 200 || unkBody["status"] != "UNKNOWN" {
		t.Fatalf("mark unknown = %d %+v", resp.StatusCode, unkBody)
	}

	resp, blockedUnk := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu",
		"request_id":   "v1-lease-4",
		"user_text":    "看看你",
	})
	if resp.StatusCode != 200 || blockedUnk["blocking_delivery_id"] != deliv2 || blockedUnk["should_send_image"] != false {
		t.Fatalf("expected UNKNOWN within TTL to block, got %+v", blockedUnk)
	}

	advanceV1TestClock(srv, now, 3*time.Minute)

	resp, eval3 := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu",
		"request_id":   "v1-lease-5",
		"user_text":    "试穿一件出门的衣服",
		"mode":         "try_on",
	})
	if resp.StatusCode != 200 || eval3["should_send_image"] != true || eval3["blocking_delivery_id"] != nil {
		t.Fatalf("expected expired UNKNOWN to unblock new reservation, got %d %+v", resp.StatusCode, eval3)
	}
	deliv3 := eval3["delivery_id"].(string)

	// Confirming/releasing old expired delivery must NOT clear the new pending delivery.
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/deliveries/"+deliv2+"/release", tok, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("release expired deliv2 = %d, want 409", resp.StatusCode)
	}
	resp, stillBlocked := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu",
		"request_id":   "v1-lease-6",
		"user_text":    "看看你",
	})
	if resp.StatusCode != 200 || stillBlocked["blocking_delivery_id"] != deliv3 {
		t.Fatalf("expected deliv3 to remain pending, got %+v", stillBlocked)
	}

	// Explicit release of deliv3 clears pending cleanly.
	resp, relBody := doJSON(t, "POST", ts.URL+"/v1/deliveries/"+deliv3+"/release", tok, nil)
	if resp.StatusCode != 200 || relBody["status"] != "RELEASED" {
		t.Fatalf("release deliv3 = %d %+v", resp.StatusCode, relBody)
	}
}

func TestV1LegacyPendingWithoutLeaseExpiresAtRecovers(t *testing.T) {
	srv, ts, _ := setupTestServer(t)
	tok := "tok-trusted-001"
	t0 := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	setV1TestClock(srv, t0, 5*time.Minute)

	// Seed a legacy pre-fix life_state.json record (no lease_expires_at, old updated_at).
	legacyID := "dafeyu.0123456789abcdef0123456789abcdef"
	err := srv.storage.WithTransaction("dafeyu", "owner-trusted", func(tx *state.Transaction) error {
		tx.PendingDeliveryID = &legacyID
		tx.Deliveries[legacyID] = map[string]any{
			"delivery_id":  legacyID,
			"character_id": "dafeyu",
			"request_id":   "legacy-req-1",
			"status":       "UNKNOWN",
			"item_id":      "home/day/coat/sofa.png",
			"updated_at":   t0.Add(-10 * time.Minute).Format(time.RFC3339Nano),
		}
		return srv.storage.Commit("dafeyu", "owner-trusted", tx)
	})
	if err != nil {
		t.Fatalf("seed legacy pending: %v", err)
	}

	resp, evalBody := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu",
		"request_id":   "legacy-recover-1",
		"user_text":    "看看你",
	})
	if resp.StatusCode != 200 || evalBody["blocking_delivery_id"] != nil || evalBody["should_send_image"] != true {
		t.Fatalf("legacy expired UNKNOWN should unblock evaluation, got %d %+v", resp.StatusCode, evalBody)
	}

	resp, stBody := doJSON(t, "GET", ts.URL+"/v1/deliveries/"+legacyID, tok, nil)
	if resp.StatusCode != 200 || stBody["status"] != "EXPIRED" {
		t.Fatalf("legacy delivery status = %d %+v, want EXPIRED", resp.StatusCode, stBody)
	}
}
