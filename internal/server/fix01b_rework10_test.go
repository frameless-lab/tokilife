package server

import "testing"

// BUG-04/BUG-05 tenth rework at the old HTTP layer: "麻烦再来一张" keeps the
// preceding GIF condition, and the plain "再来一张" control keeps its old behavior.
func TestFix01BRework10PoliteContinuation(t *testing.T) {
	t.Run("polite continuation reserves only matching gif and confirms delivery", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		rework7AddSofaGIF(t, srv)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r10-daily-polite-continuation-hit",
			"user_text": "请发张沙发动图，麻烦再来一张", "mode": "daily", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != true || out["resend"] != false || out["media_type"] != "gif" || out["item_id"] != "sofa_gif" {
			t.Fatalf("polite continuation must reserve matching gif only: %d %+v", status, out)
		}
		id, _ := out["delivery_id"].(string)
		if id == "" || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
			t.Fatalf("polite continuation hit must reserve a delivery without prompt: %+v", out)
		}
		rework7Confirm(t, ts.URL, id)
		rework6AssertNoReplenish(t, ts.URL)
	})

	t.Run("polite continuation misses on static catalog without writes", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		before := rework6Snapshot(t, srv)
		beforeShares := rework6RecentShares(t, ts.URL)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r10-daily-polite-continuation-miss",
			"user_text": "请发张沙发动图，麻烦再来一张", "mode": "daily", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != false || out["reason"] != "scene_unavailable" {
			t.Fatalf("polite continuation must miss on static catalog: %d %+v", status, out)
		}
		if out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" || out["prompt_context"] != "" || out["resend"] != false {
			t.Fatalf("polite continuation miss must not select, reserve, link or prompt: %+v", out)
		}
		if after := rework6Snapshot(t, srv); after != before {
			t.Fatalf("polite continuation miss mutated state or deliveries:\nbefore=%s\nafter=%s", before, after)
		}
		if afterShares := rework6RecentShares(t, ts.URL); afterShares != beforeShares {
			t.Fatalf("polite continuation miss changed share history:\nbefore=%s\nafter=%s", beforeShares, afterShares)
		}
		rework6AssertNoReplenish(t, ts.URL)
	})

	t.Run("plain continuation control reserves only matching gif", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		rework7AddSofaGIF(t, srv)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r10-daily-plain-continuation-hit",
			"user_text": "请发张沙发动图，再来一张", "mode": "daily", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != true || out["resend"] != false || out["media_type"] != "gif" || out["item_id"] != "sofa_gif" {
			t.Fatalf("plain continuation control must reserve matching gif only: %d %+v", status, out)
		}
		id, _ := out["delivery_id"].(string)
		if id == "" || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
			t.Fatalf("plain continuation hit must reserve a delivery without prompt: %+v", out)
		}
		rework7Confirm(t, ts.URL, id)
		rework6AssertNoReplenish(t, ts.URL)
	})

	t.Run("plain continuation control misses on static catalog without writes", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		before := rework6Snapshot(t, srv)
		beforeShares := rework6RecentShares(t, ts.URL)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r10-daily-plain-continuation-miss",
			"user_text": "请发张沙发动图，再来一张", "mode": "daily", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != false || out["reason"] != "scene_unavailable" {
			t.Fatalf("plain continuation control must miss on static catalog: %d %+v", status, out)
		}
		if out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" || out["prompt_context"] != "" || out["resend"] != false {
			t.Fatalf("plain continuation miss must not select, reserve, link or prompt: %+v", out)
		}
		if after := rework6Snapshot(t, srv); after != before {
			t.Fatalf("plain continuation miss mutated state or deliveries:\nbefore=%s\nafter=%s", before, after)
		}
		if afterShares := rework6RecentShares(t, ts.URL); afterShares != beforeShares {
			t.Fatalf("plain continuation miss changed share history:\nbefore=%s\nafter=%s", beforeShares, afterShares)
		}
		rework6AssertNoReplenish(t, ts.URL)
	})
}
