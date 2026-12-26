package server

import (
	"fmt"
	"testing"
)

// BUG-04/BUG-05 eighth rework at the old HTTP layer: a media-type supplement after a comma
// constrains the same request or resend and only matching material may be reserved.
func TestFix01BRework8ServerCommaFormatSupplement(t *testing.T) {
	t.Run("try-on gif after comma misses on static catalog", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		before := rework6Snapshot(t, srv)
		beforeShares := rework6RecentShares(t, ts.URL)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r8-tryon-gif-comma",
			"user_text": "请发一张风衣试穿图，要动图",
			"mode":      "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != false || out["reason"] != "scene_unavailable" {
			t.Fatalf("try-on gif after comma must miss: %d %+v", status, out)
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

	t.Run("try-on static original gif resend after comma misses", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		prior, priorID := rework6SeedTryOn(t, ts.URL)
		before := rework6Snapshot(t, srv)
		beforeShares := rework6RecentShares(t, ts.URL)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r8-tryon-resend-gif-comma",
			"user_text": "请重发刚才那张试穿照，格式要 GIF",
			"mode":      "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != false || out["reason"] != "scene_unavailable" {
			t.Fatalf("gif resend after comma must miss for static original: %d %+v", status, out)
		}
		if out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" || out["prompt_context"] != "" || out["resend"] != false {
			t.Fatalf("gif resend miss must not select, reserve, link or prompt: %+v", out)
		}
		if out["item_id"] == prior["item_id"] || priorID == "" {
			t.Fatalf("gif resend must not reuse static original: prior=%+v out=%+v", prior, out)
		}
		if after := rework6Snapshot(t, srv); after != before {
			t.Fatalf("gif resend miss mutated state or deliveries:\nbefore=%s\nafter=%s", before, after)
		}
		if afterShares := rework6RecentShares(t, ts.URL); afterShares != beforeShares {
			t.Fatalf("gif resend miss changed share history:\nbefore=%s\nafter=%s", beforeShares, afterShares)
		}
		rework6AssertNoReplenish(t, ts.URL)
	})

	t.Run("daily gif after comma misses on static catalog", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		before := rework6Snapshot(t, srv)
		beforeShares := rework6RecentShares(t, ts.URL)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r8-daily-gif-comma-miss",
			"user_text": "请发一张沙发图，要动图", "mode": "daily", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != false || out["reason"] != "scene_unavailable" {
			t.Fatalf("daily gif after comma must miss on static catalog: %d %+v", status, out)
		}
		if out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" || out["prompt_context"] != "" || out["resend"] != false {
			t.Fatalf("daily gif miss must not select, reserve, link or prompt: %+v", out)
		}
		if after := rework6Snapshot(t, srv); after != before {
			t.Fatalf("daily gif miss mutated state or deliveries:\nbefore=%s\nafter=%s", before, after)
		}
		if afterShares := rework6RecentShares(t, ts.URL); afterShares != beforeShares {
			t.Fatalf("daily gif miss changed share history:\nbefore=%s\nafter=%s", beforeShares, afterShares)
		}
		rework6AssertNoReplenish(t, ts.URL)
	})

	t.Run("daily gif after comma reserves only matching gif", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		rework7AddSofaGIF(t, srv)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r8-daily-gif-comma-hit",
			"user_text": "请发一张沙发图，要动图", "mode": "daily", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != true || out["resend"] != false || out["media_type"] != "gif" || out["item_id"] != "sofa_gif" {
			t.Fatalf("daily gif after comma must reserve matching gif only: %d %+v", status, out)
		}
		id, _ := out["delivery_id"].(string)
		if id == "" || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
			t.Fatalf("daily gif hit must reserve a delivery without prompt: %+v", out)
		}
		rework7Confirm(t, ts.URL, id)
		rework6AssertNoReplenish(t, ts.URL)
	})

	t.Run("daily static supplement after comma keeps static selection", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		rework7AddSofaGIF(t, srv)
		out, status := rework6Eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r8-daily-static-comma",
			"user_text": "请发一张沙发图，要静态照片", "mode": "daily", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != true || out["media_type"] != "image" || out["item_id"] == "sofa_gif" || out["item_id"] == "" {
			t.Fatalf("daily static supplement must reserve static material: %d %+v", status, out)
		}
		id, _ := out["delivery_id"].(string)
		if id == "" || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
			t.Fatalf("daily static hit must reserve a delivery: %+v", out)
		}
		rework7Confirm(t, ts.URL, id)
	})
}

// BUG-04 eighth rework at the old HTTP layer: a bare format supplement or reason follow-up
// never authorizes delivery, and prior format words do not leak into the active request.
func TestFix01BRework8ServerSupplementDoesNotAuthorizeOrLeak(t *testing.T) {
	noRequestTexts := []string{
		"要动图",
		"格式要 GIF",
		"你刚才为什么重发那张试穿照片？要动图",
		"你刚才为什么重发那张试穿动图？格式要 GIF",
	}
	profiles := []struct {
		name string
		body map[string]any
	}{
		{"explicit try_on", map[string]any{"mode": "try_on", "outfit_hint": "风衣", "scene_hint": "mirror"}},
		{"daily", map[string]any{"mode": "daily"}},
		{"omitted mode", map[string]any{}},
	}
	for qi, text := range noRequestTexts {
		for pi, p := range profiles {
			t.Run("no request/"+text+"/"+p.name, func(t *testing.T) {
				srv, ts, _ := setupTestServer(t)
				rework6SeedTryOn(t, ts.URL)
				before := rework6Snapshot(t, srv)
				beforeShares := rework6RecentShares(t, ts.URL)
				body := map[string]any{
					"character_id": "dafeyu", "request_id": fmt.Sprintf("r8-noreq-%d-%d", qi, pi),
					"user_text": text, "allow_media": true,
				}
				for k, v := range p.body {
					body[k] = v
				}
				out, status := rework6Eval(t, ts.URL, body)
				if status != 200 || out["should_send_image"] != false || out["reason"] != "no_visual_request" {
					t.Fatalf("format-only or reason follow-up must be a non-request: %d %+v", status, out)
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

	leakTexts := []string{
		"刚才那张动图挺有意思的，请发张风衣日常照",
		"请发张沙发动图，现在请发张风衣日常照",
		"请发张沙发图，要动图，现在请发张风衣日常照",
	}
	for i, text := range leakTexts {
		t.Run("prior format does not leak/"+text, func(t *testing.T) {
			srv, ts, _ := setupTestServer(t)
			rework7AddSofaGIF(t, srv)
			out, status := rework6Eval(t, ts.URL, map[string]any{
				"character_id": "dafeyu", "request_id": fmt.Sprintf("r8-no-leak-%d", i),
				"user_text": text, "mode": "daily", "allow_media": true,
			})
			if status != 200 || out["should_send_image"] != true || out["resend"] != false || out["media_type"] != "image" || out["outfit_id"] != "coat" {
				t.Fatalf("current static request must not inherit prior gif format: %d %+v", status, out)
			}
			item, _ := out["item_id"].(string)
			if item == "" || item == "sofa_gif" || item == "try_coat" {
				t.Fatalf("current static request selected wrong material: %+v", out)
			}
			id, _ := out["delivery_id"].(string)
			if id == "" || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
				t.Fatalf("current daily hit must reserve a delivery without prompt: %+v", out)
			}
			rework7Confirm(t, ts.URL, id)
		})
	}
}
