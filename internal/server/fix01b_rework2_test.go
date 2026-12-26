package server

import (
	"fmt"
	"testing"
)

// BUG-04 second rework at the old HTTP layer: each case gets a fresh isolated test server
// and request_id; refusal/inquiry/comment/chat never reserve a delivery or mutate counters.
func TestFix01BRework2ServerIntentNoReservation(t *testing.T) {
	type intentCase struct {
		name       string
		text       string
		mode       string
		scene      string
		outfit     string
		wantSend   bool
		wantReason string
		wantCount  float64 // <0 means ignore
		wantHas    bool
	}
	cases := []intentCase{
		{"decline help send photo", "先别帮我发张照片", "daily", "", "", false, "media_declined", -1, false},
		{"decline do not need selfie", "我不需要你发张自拍", "daily", "", "", false, "media_declined", -1, false},
		{"decline try on", "不想试穿了", "try_on", "", "风衣", false, "media_declined", -1, false},
		{"decline view coat try on", "先别给我看风衣试穿照", "try_on", "", "风衣", false, "media_declined", -1, false},
		{"echo question", "你刚才说要发张照片吗", "daily", "", "", false, "no_visual_request", -1, false},
		{"count scene", "你有多少张照片", "scene", "", "", false, "photo_inquiry", 3, true},
		{"count try on coat", "你有多少张照片", "try_on", "", "风衣", false, "photo_inquiry", 1, true},
		{"description scene", "这张照片很好看", "scene", "sofa", "", false, "no_visual_request", -1, false},
		{"description try on", "这张照片很好看", "try_on", "", "风衣", false, "no_visual_request", -1, false},
		{"mixed inquiry and send", "有没有照片，发一张给我", "daily", "", "", true, "", -1, false},

		// Common variants and positive controls.
		{"decline variant", "先别发照片", "daily", "", "", false, "media_declined", -1, false},
		{"gif inquiry static catalog", "有没有动图", "scene", "", "", false, "photo_inquiry", 0, false},
		{"positive inquiry", "有没有照片", "daily", "", "", false, "photo_inquiry", 3, true},
		{"positive send", "发给我看看", "daily", "", "", true, "", -1, false},
		{"positive try on", "试穿一下风衣", "try_on", "mirror", "风衣", true, "", -1, false},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, ts, _ := setupTestServer(t)
			before := fix01bMarshal(t, fix01bServerReadState(t, srv))
			body := map[string]any{
				"character_id": "dafeyu",
				"request_id":   fmt.Sprintf("rework2-%d", i),
				"user_text":    tc.text,
				"allow_media":  true,
			}
			if tc.mode != "" {
				body["mode"] = tc.mode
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
				if deliveryID == "" {
					t.Fatalf("positive request must reserve delivery: %+v", res)
				}
				if res["media_url"] == nil || res["media_url"] == "" {
					t.Fatalf("positive request must expose media_url: %+v", res)
				}
				return
			}
			if deliveryID != "" {
				t.Fatalf("non-send request must not reserve delivery: %+v", res)
			}
			if res["media_url"] != nil {
				t.Fatalf("non-send request must not expose media_url: %+v", res)
			}
			if tc.wantReason != "" && res["reason"] != tc.wantReason {
				t.Fatalf("reason=%v want %s: %+v", res["reason"], tc.wantReason, res)
			}
			if tc.wantCount >= 0 {
				if res["available_photo_count"] != tc.wantCount || res["has_photos"] != tc.wantHas {
					t.Fatalf("count=%v has=%v want %v/%v: %+v", res["available_photo_count"], res["has_photos"], tc.wantCount, tc.wantHas, res)
				}
			}
			// No life-state change, no photo counters, no pending reservation side effects.
			if after := fix01bMarshal(t, fix01bServerReadState(t, srv)); after != before {
				t.Fatalf("non-send request mutated state:\nbefore=%s\nafter=%s", before, after)
			}
			// No replenishment task is planned for refusal/inquiry/chat.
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

// BUG-05 second rework at the old HTTP layer: static catalog has zero GIFs, and a missing
// explicit scene stays a zero-count inquiry.
func TestFix01BRework2ServerInquiryMediaTypeAndScene(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		mode    string
		scene   string
		outfit  string
		wantCnt float64
		wantHas bool
	}{
		{"gif missing", "有没有动图", "", "", "", 0, false},
		{"gif missing scene", "有没有沙发动图", "scene", "sofa", "", 0, false},
		{"gif missing try on", "有没有动图", "try_on", "", "风衣", 0, false},
		{"explicit kitchen inquiry zero", "给我发张在厨房拍的照片", "", "", "", -1, false},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ts, _ := setupTestServer(t)
			body := map[string]any{
				"character_id": "dafeyu",
				"request_id":   fmt.Sprintf("rework2-media-%d", i),
				"user_text":    tc.text,
				"allow_media":  true,
			}
			if tc.mode != "" {
				body["mode"] = tc.mode
			}
			if tc.scene != "" {
				body["scene_hint"] = tc.scene
			}
			if tc.outfit != "" {
				body["outfit_hint"] = tc.outfit
			}
			_, res := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", "tok-trusted-001", body)
			if res["should_send_image"] != false || res["delivery_id"] != nil {
				t.Fatalf("must not reserve: %+v", res)
			}
			if tc.wantCnt >= 0 {
				if res["reason"] != "photo_inquiry" || res["available_photo_count"] != tc.wantCnt || res["has_photos"] != tc.wantHas {
					t.Fatalf("count=%v has=%v want %v/%v: %+v", res["available_photo_count"], res["has_photos"], tc.wantCnt, tc.wantHas, res)
				}
			} else if res["reason"] != "scene_unavailable" {
				t.Fatalf("explicit missing kitchen must be scene_unavailable: %+v", res)
			}
		})
	}
}
