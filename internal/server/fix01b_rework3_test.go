package server

import (
	"fmt"
	"testing"
)

// BUG-04 third rework at the old HTTP layer: denying a request, recalling a sent photo and
// evaluating an existing try-on photo reserve nothing; explicit requests still reserve.
func TestFix01BRework3ServerRecallAndDescription(t *testing.T) {
	cases := []struct {
		name      string
		text      string
		mode      string
		outfit    string
		wantSend  bool
		wantReasn string
		wantCount float64 // <0 means ignore
	}{
		{"deny send request", "我没叫你发张照片", "daily", "", false, "no_visual_request", -1},
		{"recall previous photo", "你刚才发给我一张照片", "daily", "", false, "no_visual_request", -1},
		{"recall previous photo confirm", "你刚才发给我一张照片，对吗？", "daily", "", false, "no_visual_request", -1},
		{"describe try-on photo", "这张风衣试穿照真好看", "try_on", "风衣", false, "no_visual_request", -1},
		{"positive can send photo", "你可以发张照片吗？", "daily", "", true, "", -1},
		{"positive mixed inquiry send", "有没有照片？有的话发一张给我", "daily", "", true, "", -1},
		{"positive try on", "试穿一下风衣", "try_on", "风衣", true, "", -1},
		{"count try-on photos", "风衣试穿照有几张？", "try_on", "风衣", false, "photo_inquiry", 1},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, ts, _ := setupTestServer(t)
			before := fix01bMarshal(t, fix01bServerReadState(t, srv))
			body := map[string]any{
				"character_id": "dafeyu",
				"request_id":   fmt.Sprintf("rework3-%d", i),
				"user_text":    tc.text,
				"mode":         tc.mode,
				"allow_media":  true,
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
				if deliveryID == "" || res["media_url"] == nil || res["media_url"] == "" {
					t.Fatalf("positive request must reserve delivery: %+v", res)
				}
				return
			}
			if deliveryID != "" || res["media_url"] != nil {
				t.Fatalf("non-send request must not reserve or expose media: %+v", res)
			}
			if tc.wantReasn != "" && res["reason"] != tc.wantReasn {
				t.Fatalf("reason=%v want %s: %+v", res["reason"], tc.wantReasn, res)
			}
			if tc.wantCount >= 0 && res["available_photo_count"] != tc.wantCount {
				t.Fatalf("count=%v want %v: %+v", res["available_photo_count"], tc.wantCount, res)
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
