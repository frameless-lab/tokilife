package server

import (
	"fmt"
	"testing"
)

// BUG-04/BUG-05 fifth rework at the old HTTP layer: prior question/echo clauses do not block
// a fresh request clause; reasons follow-ups and GIF try-on resends reserve and mutate nothing.
func TestFix01BRework5ServerQuestionAndTryOnResend(t *testing.T) {
	const tok = "tok-trusted-001"
	eval := func(t *testing.T, tsURL string, body map[string]any) (map[string]any, int) {
		t.Helper()
		resp, out := doJSON(t, "POST", tsURL+"/v1/life/evaluate", tok, body)
		return out, resp.StatusCode
	}

	t.Run("echo question then fresh coat request", func(t *testing.T) {
		_, ts, _ := setupTestServer(t)
		out, status := eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r5-echo-1",
			"user_text": "你刚才说要发张照片吗？现在请发张风衣照", "mode": "daily", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != true || out["outfit_id"] != "coat" {
			t.Fatalf("fresh request after echo must reserve coat: %d %+v", status, out)
		}
		id, _ := out["delivery_id"].(string)
		if id == "" || out["media_url"] == nil || out["media_url"] == "" || out["item_id"] == "" {
			t.Fatalf("fresh request must reserve delivery and media: %+v", out)
		}
		if out["prompt_context"] != "" {
			t.Fatalf("must not inject prompt: %+v", out)
		}
	})

	t.Run("echo question only reserves nothing", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		before := fix01bMarshal(t, fix01bServerReadState(t, srv))
		out, status := eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r5-echo-2",
			"user_text": "你刚才说要发张照片吗？", "mode": "daily", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != false || out["delivery_id"] != nil || out["media_url"] != nil {
			t.Fatalf("pure echo question must not reserve: %d %+v", status, out)
		}
		if out["prompt_context"] != "" {
			t.Fatalf("must not inject prompt: %+v", out)
		}
		if after := fix01bMarshal(t, fix01bServerReadState(t, srv)); after != before {
			t.Fatalf("pure echo question mutated state:\nbefore=%s\nafter=%s", before, after)
		}
	})

	t.Run("reason question reserves nothing", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		before := fix01bMarshal(t, fix01bServerReadState(t, srv))
		out, status := eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r5-reason-1",
			"user_text": "可以问一下你刚才发给我一张照片的原因吗？", "mode": "daily", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != false || out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" {
			t.Fatalf("reason question must not reserve or select: %d %+v", status, out)
		}
		if out["prompt_context"] != "" || out["reason"] != "no_visual_request" {
			t.Fatalf("reason question must be recognized as non-request: %+v", out)
		}
		if after := fix01bMarshal(t, fix01bServerReadState(t, srv)); after != before {
			t.Fatalf("reason question mutated state:\nbefore=%s\nafter=%s", before, after)
		}
		statusResp, statusBody := doJSON(t, "GET", ts.URL+"/v1/replenish/status", tok, nil)
		if statusResp.StatusCode != 200 {
			t.Fatalf("replenish status=%d body=%+v", statusResp.StatusCode, statusBody)
		}
		if tasks, ok := statusBody["recent_tasks"].([]any); ok && len(tasks) != 0 {
			t.Fatalf("reason question must not plan replenishment: %+v", tasks)
		}
	})

	t.Run("reason question then fresh request", func(t *testing.T) {
		_, ts, _ := setupTestServer(t)
		out, status := eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r5-reason-2",
			"user_text": "可以问一下你刚才发给我一张照片的原因吗？现在请发张风衣照", "mode": "daily", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != true || out["outfit_id"] != "coat" || out["delivery_id"] == nil || out["media_url"] == nil {
			t.Fatalf("fresh request after reason question must reserve coat: %d %+v", status, out)
		}
	})

	seedTryOn := func(t *testing.T, tsURL string) (map[string]any, string) {
		t.Helper()
		prior, status := eval(t, tsURL, map[string]any{
			"character_id": "dafeyu", "request_id": "r5-prior-tryon",
			"user_text": "试穿一下风衣", "mode": "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
		})
		if status != 200 || prior["should_send_image"] != true || prior["item_id"] != "try_coat" || prior["media_type"] != "image" {
			t.Fatalf("need static preview before resend: %d %+v", status, prior)
		}
		id, _ := prior["delivery_id"].(string)
		if id == "" {
			t.Fatalf("missing prior delivery: %+v", prior)
		}
		resp, confirm := doJSON(t, "POST", tsURL+"/v1/deliveries/"+id+"/confirm", tok, nil)
		if resp.StatusCode != 200 || confirm["status"] != "CONFIRMED" {
			t.Fatalf("confirm prior preview failed: %d %+v", resp.StatusCode, confirm)
		}
		return prior, id
	}

	t.Run("try-on gif resend misses with no side effects", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		seedTryOn(t, ts.URL)
		before := fix01bMarshal(t, fix01bServerReadState(t, srv))
		out, status := eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r5-resend-gif",
			"user_text": "重发刚才那张试穿动图", "mode": "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != false || out["reason"] != "scene_unavailable" {
			t.Fatalf("try-on gif resend must miss: %d %+v", status, out)
		}
		if out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" || out["media_path"] != nil {
			t.Fatalf("try-on gif resend must not select or reserve: %+v", out)
		}
		if out["prompt_context"] != "" {
			t.Fatalf("must not inject prompt: %+v", out)
		}
		if after := fix01bMarshal(t, fix01bServerReadState(t, srv)); after != before {
			t.Fatalf("try-on gif resend mutated state:\nbefore=%s\nafter=%s", before, after)
		}
		statusResp, statusBody := doJSON(t, "GET", ts.URL+"/v1/replenish/status", tok, nil)
		if statusResp.StatusCode != 200 {
			t.Fatalf("replenish status=%d body=%+v", statusResp.StatusCode, statusBody)
		}
		if tasks, ok := statusBody["recent_tasks"].([]any); ok && len(tasks) != 0 {
			t.Fatalf("try-on gif resend must not plan replenishment: %+v", tasks)
		}
	})

	t.Run("try-on photo resend returns same original", func(t *testing.T) {
		_, ts, _ := setupTestServer(t)
		prior, _ := seedTryOn(t, ts.URL)
		out, status := eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": "r5-resend-photo",
			"user_text": "重发刚才那张试穿照片", "mode": "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
		})
		if status != 200 || out["should_send_image"] != true || out["resend"] != true {
			t.Fatalf("try-on photo resend should hit: %d %+v", status, out)
		}
		if out["item_id"] != prior["item_id"] || out["outfit_id"] != prior["outfit_id"] || out["media_type"] != prior["media_type"] {
			t.Fatalf("resend should return same original: prior=%+v resend=%+v", prior, out)
		}
		id, _ := out["delivery_id"].(string)
		if id == "" || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
			t.Fatalf("resend must reserve same media without prompt: %+v", out)
		}
	})

	// Keep direct try-on media type behavior from round four intact.
	t.Run("direct try-on media types", func(t *testing.T) {
		_, ts, _ := setupTestServer(t)
		miss, status := eval(t, ts.URL, map[string]any{
			"character_id": "dafeyu", "request_id": fmt.Sprintf("r5-direct-%d", 0),
			"user_text": "试穿风衣，发张动图给我", "mode": "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
		})
		if status != 200 || miss["should_send_image"] != false || miss["delivery_id"] != nil || miss["media_url"] != nil {
			t.Fatalf("direct try-on gif must miss: %d %+v", status, miss)
		}
		for i, text := range []string{"试穿一下风衣", "试穿风衣，发张静态照片给我", "发张风衣试穿照给我"} {
			_, hitTS, _ := setupTestServer(t)
			hit, status := eval(t, hitTS.URL, map[string]any{
				"character_id": "dafeyu", "request_id": fmt.Sprintf("r5-direct-hit-%d", i),
				"user_text": text, "mode": "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
			})
			if status != 200 || hit["should_send_image"] != true || hit["item_id"] != "try_coat" || hit["outfit_id"] != "coat" {
				t.Fatalf("try-on request %q should hit static preview: %d %+v", text, status, hit)
			}
		}
	})
}
