package server

import "testing"

// BUG-04/BUG-05 ninth rework at the old HTTP layer: colloquial format supplements constrain
// the same request or resend, and changed requests with new conditions do not inherit type.
func TestFix01BRework9ServerColloquialSupplementAndContinuation(t *testing.T) {
	t.Run("daily polite gif supplement misses on static catalog", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		before := rework6Snapshot(t, srv)
		beforeShares := rework6RecentShares(t, ts.URL)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r9-daily-polite-gif-miss",
			"user_text": "请发张沙发图，麻烦用 GIF 格式", "mode": "daily", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != false || out["reason"] != "scene_unavailable" {
			t.Fatalf("polite gif supplement must miss on static catalog: %d %+v", status, out)
		}
		if out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" || out["prompt_context"] != "" || out["resend"] != false {
			t.Fatalf("polite gif miss must not select, reserve, link or prompt: %+v", out)
		}
		if after := rework6Snapshot(t, srv); after != before {
			t.Fatalf("polite gif miss mutated state or deliveries:\nbefore=%s\nafter=%s", before, after)
		}
		if afterShares := rework6RecentShares(t, ts.URL); afterShares != beforeShares {
			t.Fatalf("polite gif miss changed share history:\nbefore=%s\nafter=%s", beforeShares, afterShares)
		}
		rework6AssertNoReplenish(t, ts.URL)
	})

	t.Run("daily polite gif supplement reserves only matching gif", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		rework7AddSofaGIF(t, srv)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r9-daily-polite-gif-hit",
			"user_text": "请发张沙发图，麻烦用 GIF 格式", "mode": "daily", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != true || out["resend"] != false || out["media_type"] != "gif" || out["item_id"] != "sofa_gif" {
			t.Fatalf("polite gif supplement must reserve matching gif only: %d %+v", status, out)
		}
		id, _ := out["delivery_id"].(string)
		if id == "" || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
			t.Fatalf("polite gif hit must reserve a delivery without prompt: %+v", out)
		}
		rework7Confirm(t, ts.URL, id)
		rework6AssertNoReplenish(t, ts.URL)
	})

	t.Run("try-on colloquial particle gif supplement misses", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		before := rework6Snapshot(t, srv)
		beforeShares := rework6RecentShares(t, ts.URL)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r9-tryon-colloquial-gif",
			"user_text": "请发一张风衣试穿图，要动图哈",
			"mode":      "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != false || out["reason"] != "scene_unavailable" {
			t.Fatalf("colloquial try-on gif must miss: %d %+v", status, out)
		}
		if out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" || out["prompt_context"] != "" || out["resend"] != false {
			t.Fatalf("try-on gif miss must not select, reserve, link or prompt: %+v", out)
		}
		if after := rework6Snapshot(t, srv); after != before {
			t.Fatalf("try-on gif miss mutated state or deliveries:\nbefore=%s\nafter=%s", before, after)
		}
		if afterShares := rework6RecentShares(t, ts.URL); afterShares != beforeShares {
			t.Fatalf("try-on gif miss changed share history:\nbefore=%s\nafter=%s", beforeShares, afterShares)
		}
		rework6AssertNoReplenish(t, ts.URL)
	})

	t.Run("try-on static original polite gif resend misses even with other gif", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		rework7AddSofaGIF(t, srv)
		prior, priorID := rework6SeedTryOn(t, ts.URL)
		before := rework6Snapshot(t, srv)
		beforeShares := rework6RecentShares(t, ts.URL)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r9-tryon-polite-gif-resend",
			"user_text": "请重发刚才那张试穿照，麻烦用 GIF 格式",
			"mode":      "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != false || out["reason"] != "scene_unavailable" {
			t.Fatalf("polite gif resend must miss for static original: %d %+v", status, out)
		}
		if out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" || out["prompt_context"] != "" || out["resend"] != false {
			t.Fatalf("gif resend miss must not select, reserve, link or prompt: %+v", out)
		}
		if prior["item_id"] != "try_coat" || priorID == "" || out["item_id"] == prior["item_id"] {
			t.Fatalf("gif resend must not substitute original: prior=%+v out=%+v", prior, out)
		}
		if after := rework6Snapshot(t, srv); after != before {
			t.Fatalf("gif resend miss mutated state or deliveries:\nbefore=%s\nafter=%s", before, after)
		}
		if afterShares := rework6RecentShares(t, ts.URL); afterShares != beforeShares {
			t.Fatalf("gif resend miss changed share history:\nbefore=%s\nafter=%s", beforeShares, afterShares)
		}
		rework6AssertNoReplenish(t, ts.URL)
	})

	t.Run("try-on plain static original resend still hits same original", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		rework7AddSofaGIF(t, srv)
		prior, priorID := rework6SeedTryOn(t, ts.URL)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r9-tryon-plain-resend",
			"user_text": "请重发刚才那张试穿照片",
			"mode":      "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != true || out["resend"] != true {
			t.Fatalf("plain resend must hit: %d %+v", status, out)
		}
		if out["item_id"] != prior["item_id"] || out["item_id"] != "try_coat" || out["outfit_id"] != "coat" || out["media_type"] != "image" {
			t.Fatalf("plain resend must return same static original: prior=%+v out=%+v", prior, out)
		}
		id, _ := out["delivery_id"].(string)
		if id == "" || id == priorID || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
			t.Fatalf("plain resend must reserve new delivery for original: %+v", out)
		}
		rework7Confirm(t, ts.URL, id)
	})

	t.Run("ascii comma standard format still constrains", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		rework7AddSofaGIF(t, srv)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r9-daily-ascii-gif",
			"user_text": "请发张沙发图,格式要 GIF", "mode": "daily", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != true || out["media_type"] != "gif" || out["item_id"] != "sofa_gif" {
			t.Fatalf("ascii comma format supplement must select gif: %d %+v", status, out)
		}
		id, _ := out["delivery_id"].(string)
		if id == "" {
			t.Fatalf("missing delivery for gif hit: %+v", out)
		}
		rework7Confirm(t, ts.URL, id)
	})

	t.Run("changed request with new material conditions matches static coat", func(t *testing.T) {
		_, ts, _ := setupTestServer(t)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r9-daily-changed-request",
			"user_text": "请发张沙发动图。我改主意了，再发一张风衣日常照", "mode": "daily", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != true || out["resend"] != false || out["mode"] != "daily" || out["media_type"] != "image" || out["outfit_id"] != "coat" {
			t.Fatalf("changed request must reserve matching static coat daily photo: %d %+v", status, out)
		}
		item, _ := out["item_id"].(string)
		if item == "" || item == "try_coat" {
			t.Fatalf("changed request selected wrong material: %+v", out)
		}
		id, _ := out["delivery_id"].(string)
		if id == "" || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
			t.Fatalf("changed request must reserve a delivery without prompt: %+v", out)
		}
		rework7Confirm(t, ts.URL, id)

		_, tsControl, _ := setupTestServer(t)
		control, status := rework6Eval(t, tsControl.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r9-daily-changed-control",
			"user_text": "再发一张风衣日常照", "mode": "daily", "allow_media": true,
		})
		if status != 200 || control["should_send_image"] != true || control["resend"] != false || control["mode"] != "daily" || control["media_type"] != "image" || control["outfit_id"] != "coat" {
			t.Fatalf("standalone continuation control invalid: %d %+v", status, control)
		}
	})

	t.Run("bare continuation keeps preceding gif type", func(t *testing.T) {
		for i, text := range []string{"请发张沙发动图，再来一张", "请发张沙发动图。我改主意了，再来一张"} {
			t.Run(text, func(t *testing.T) {
				srv, ts, _ := setupTestServer(t)
				rework7AddSofaGIF(t, srv)
				out, status := rework6Eval(t, ts.URL, map[string]any{
					"character_id": "dafeyu", "request_id": "r9-bare-continuation-" + string(rune('a'+i)),
					"user_text": text, "mode": "daily", "allow_media": true,
				})
				if status != 200 || out["should_send_image"] != true || out["resend"] != false || out["media_type"] != "gif" || out["item_id"] != "sofa_gif" {
					t.Fatalf("bare continuation should keep gif: %d %+v", status, out)
				}
				id, _ := out["delivery_id"].(string)
				if id == "" {
					t.Fatalf("missing delivery for continuation hit: %+v", out)
				}
				rework7Confirm(t, ts.URL, id)
			})
		}
	})

	for i, text := range []string{"麻烦用 GIF 格式", "你刚才为什么重发那张试穿照？麻烦用 GIF 格式"} {
		t.Run("format-only follow-up does not authorize/"+text, func(t *testing.T) {
			srv, ts, _ := setupTestServer(t)
			rework7AddSofaGIF(t, srv)
			rework6SeedTryOn(t, ts.URL)
			before := rework6Snapshot(t, srv)
			beforeShares := rework6RecentShares(t, ts.URL)
			out, status := rework6Eval(t, ts.URL, map[string]any{
				"character_id": "dafeyu", "request_id": "r9-format-only-" + string(rune('a'+i)),
				"user_text": text, "mode": "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
			})
			if status != 200 || out["should_send_image"] != false || out["reason"] != "no_visual_request" {
				t.Fatalf("format-only follow-up must be a non-request: %d %+v", status, out)
			}
			if out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" || out["prompt_context"] != "" || out["resend"] != false {
				t.Fatalf("non-request must not select, reserve, link or prompt: %+v", out)
			}
			if after := rework6Snapshot(t, srv); after != before {
				t.Fatalf("non-request mutated state or deliveries:\nbefore=%s\nafter=%s", before, after)
			}
			if afterShares := rework6RecentShares(t, ts.URL); afterShares != beforeShares {
				t.Fatalf("non-request changed share history:\nbefore=%s\nafter=%s", beforeShares, afterShares)
			}
			rework6AssertNoReplenish(t, ts.URL)
		})
	}
}
