package server

import (
	"fmt"
	"testing"
)

// BUG-04/BUG-05 fourth rework at the old HTTP layer: fresh requests after recall reserve
// media, while pure recall and explicit try-on GIF requests reserve or mutate nothing.
func TestFix01BRework4ServerRequestRecallAndTryOnMediaType(t *testing.T) {
	cases := []struct {
		name       string
		text       string
		mode       string
		scene      string
		outfit     string
		wantSend   bool
		wantReason string
		wantOutfit string
	}{
		{"polite request", "请你发给我一张照片", "daily", "", "", true, "", ""},
		{"recall then new coat request", "你刚才发给我一张照片，请发张风衣照", "daily", "", "", true, "", "coat"},
		{"pure recall comment", "你刚才发给我一张照片，真好看", "daily", "", "", false, "no_visual_request", ""},
		{"deny request", "我没叫你发张照片", "daily", "", "", false, "no_visual_request", ""},
		{"explicit try-on gif misses", "试穿风衣，发张动图给我", "try_on", "mirror", "风衣", false, "scene_unavailable", ""},
		{"ordinary try-on hits", "试穿一下风衣", "try_on", "mirror", "风衣", true, "", "coat"},
		{"explicit static try-on hits", "试穿风衣，发张静态照片给我", "try_on", "mirror", "风衣", true, "", "coat"},
		{"try-on photo request hits", "发张风衣试穿照给我", "try_on", "mirror", "风衣", true, "", "coat"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, ts, _ := setupTestServer(t)
			before := fix01bMarshal(t, fix01bServerReadState(t, srv))
			body := map[string]any{
				"character_id": "dafeyu",
				"request_id":   fmt.Sprintf("rework4-%d", i),
				"user_text":    tc.text,
				"mode":         tc.mode,
				"allow_media":  true,
			}
			if tc.scene != "" {
				body["scene_hint"] = tc.scene
			}
			if tc.outfit != "" {
				body["outfit_hint"] = tc.outfit
			}
			resp, res := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", "tok-trusted-001", body)
			if resp.StatusCode != 200 {
				t.Fatalf("evaluate status=%d body=%+v", resp.StatusCode, res)
			}
			if res["should_send_image"] != tc.wantSend {
				t.Fatalf("should_send_image=%v want %v: %+v", res["should_send_image"], tc.wantSend, res)
			}
			if res["prompt_context"] != "" {
				t.Fatalf("must not inject prompt: %+v", res)
			}
			deliveryID, _ := res["delivery_id"].(string)
			if tc.wantSend {
				if deliveryID == "" || res["media_url"] == nil || res["media_url"] == "" || res["item_id"] == "" {
					t.Fatalf("positive request must reserve delivery: %+v", res)
				}
				if tc.wantOutfit != "" && res["outfit_id"] != tc.wantOutfit {
					t.Fatalf("outfit_id=%v want %s: %+v", res["outfit_id"], tc.wantOutfit, res)
				}
				return
			}
			if deliveryID != "" || res["media_url"] != nil || res["item_id"] != "" {
				t.Fatalf("non-send request must not reserve or select media: %+v", res)
			}
			if tc.wantReason != "" && res["reason"] != tc.wantReason {
				t.Fatalf("reason=%v want %s: %+v", res["reason"], tc.wantReason, res)
			}
			if after := fix01bMarshal(t, fix01bServerReadState(t, srv)); after != before {
				t.Fatalf("non-send request mutated state:\nbefore=%s\nafter=%s", before, after)
			}
			statusResp, status := doJSON(t, "GET", ts.URL+"/v1/replenish/status", "tok-trusted-001", nil)
			if statusResp.StatusCode != 200 {
				t.Fatalf("replenish status=%d body=%+v", statusResp.StatusCode, status)
			}
			if tasks, ok := status["recent_tasks"].([]any); ok && len(tasks) != 0 {
				t.Fatalf("non-send request must not plan replenishment: %+v", tasks)
			}
		})
	}
}
