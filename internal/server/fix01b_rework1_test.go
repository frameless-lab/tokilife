package server

import (
	"fmt"
	"testing"
)

// BUG-04: API-level refusal, inquiry, description and ordinary chat never reserve media.
func TestFix01BRework1ServerIntentReservation(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		mode     string
		scene    string
		outfit   string
		seed     bool
		wantSend bool
	}{
		{"selfie inquiry", "有没有自拍", "", "", "", false, false},
		{"try-on inquiry", "有没有试穿照", "", "", "", false, false},
		{"photo description", "这张照片很好看", "", "", "", false, false},
		{"decline try-on", "不要发试穿照", "try_on", "", "风衣", false, false},
		{"decline resend after seed", "不要再发那张", "", "", "", true, false},
		{"decline photos", "不要发照片", "daily", "", "", false, false},
		{"photo inquiry", "有没有照片", "", "", "", false, false},
		{"positive send", "发给我看看", "", "", "", false, true},
		{"wear no-op", "今天就穿这套", "", "", "", false, false},
		{"ordinary chat", "在干嘛", "", "", "", false, false},
		{"kitchen inquiry", "有没有厨房照片", "scene", "kitchen", "", false, false},
		{"resend after seed", "重发那张", "", "", "", true, true},
		{"decline explicit resend after seed", "不要重发那张", "", "", "", true, false},
		{"decline viewing selfie", "我不想看自拍了", "", "", "", false, false},
		{"gif inquiry", "有没有动图", "", "", "", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, ts, _ := setupTestServer(t)
			eval := func(id, text, mode, scene, outfit string) map[string]any {
				body := map[string]any{
					"character_id": "dafeyu",
					"request_id":   id,
					"user_text":    text,
					"allow_media":  true,
				}
				if mode != "" {
					body["mode"] = mode
				}
				if scene != "" {
					body["scene_hint"] = scene
				}
				if outfit != "" {
					body["outfit_hint"] = outfit
				}
				resp, out := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", "tok-trusted-001", body)
				if resp.StatusCode != 200 {
					t.Fatalf("evaluate status=%d body=%+v", resp.StatusCode, out)
				}
				return out
			}
			if tc.seed {
				seed := eval("seed", "发张沙发照片", "scene", "sofa", "")
				id, _ := seed["delivery_id"].(string)
				if id == "" || seed["should_send_image"] != true {
					t.Fatalf("seed reservation failed: %+v", seed)
				}
				resp, conf := doJSON(t, "POST", ts.URL+"/v1/deliveries/"+id+"/confirm", "tok-trusted-001", nil)
				if resp.StatusCode != 200 || conf["status"] != "CONFIRMED" {
					t.Fatalf("seed confirm failed: %d %+v", resp.StatusCode, conf)
				}
			}
			var before string
			if !tc.wantSend {
				before = fix01bMarshal(t, fix01bServerReadState(t, srv))
			}
			res := eval("probe", tc.text, tc.mode, tc.scene, tc.outfit)
			if res["should_send_image"] != tc.wantSend {
				t.Fatalf("should_send_image=%v want %v: %+v", res["should_send_image"], tc.wantSend, res)
			}
			hasDelivery := res["delivery_id"] != nil && res["delivery_id"] != ""
			if hasDelivery != tc.wantSend {
				t.Fatalf("delivery reserved=%v want %v: %+v", hasDelivery, tc.wantSend, res)
			}
			if res["prompt_context"] != "" {
				t.Fatalf("must not inject prompt: %+v", res)
			}
			if !tc.wantSend {
				if after := fix01bMarshal(t, fix01bServerReadState(t, srv)); after != before {
					t.Fatalf("non-send request mutated life state:\nbefore=%s\nafter=%s", before, after)
				}
			}
		})
	}
}

// BUG-07: wardrobe summary matches photo counts and distinct preview outfits.
func TestFix01BRework1ServerWardrobeCoverage(t *testing.T) {
	_, ts, _ := setupTestServer(t)
	_, body := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", "tok-trusted-001", map[string]any{
		"character_id": "dafeyu",
		"request_id":   "catalog",
		"mode":         "wardrobe",
	})
	if body["should_send_image"] != false || body["prompt_context"] != "" {
		t.Fatalf("wardrobe query must be fact-only: %+v", body)
	}
	coverage, ok := body["material_coverage"].(map[string]any)
	if !ok {
		t.Fatalf("missing material_coverage: %+v", body)
	}
	if coverage["daily_photos"] != float64(3) || coverage["try_on_outfits"] != float64(1) {
		t.Fatalf("coverage=%+v want daily_photos=3 try_on_outfits=1", coverage)
	}
	outfits, ok := body["outfits"].([]any)
	if !ok || len(outfits) != 2 {
		t.Fatalf("unexpected outfits list: %#v", body["outfits"])
	}
	byID := map[string]map[string]any{}
	for _, raw := range outfits {
		item, _ := raw.(map[string]any)
		byID[item["id"].(string)] = item
	}
	coat := byID["coat"]
	pajama := byID["home_pajama"]
	if coat == nil || pajama == nil {
		t.Fatalf("missing outfit entries: %#v", outfits)
	}
	if coat["daily_photos"] != float64(2) || coat["try_on_photos"] != float64(1) {
		t.Fatalf("coat coverage mismatch: %+v", coat)
	}
	if pajama["daily_photos"] != float64(1) || pajama["try_on_photos"] != float64(0) {
		t.Fatalf("pajama coverage mismatch: %+v", pajama)
	}
	for _, item := range byID {
		if _, has := item["can_wear"]; has {
			t.Fatalf("wardrobe must not imply character ability: %+v", item)
		}
	}
}

// BUG-05: availability through HTTP respects explicit scene and outfit conditions.
func TestFix01BRework1ServerInquiryStrictFilters(t *testing.T) {
	_, ts, _ := setupTestServer(t)
	cases := []struct {
		name      string
		text      string
		mode      string
		scene     string
		outfit    string
		wantCount float64
		wantHas   bool
	}{
		{"kitchen missing", "有没有照片", "scene", "kitchen", "", 0, false},
		{"sofa present", "有没有照片", "scene", "sofa", "", 1, true},
		{"coat text resolves", "有没有风衣照片", "scene", "", "", 2, true},
		{"unknown outfit zero", "有没有旗袍照片", "scene", "", "", 0, false},
		{"pajama hint one", "有没有照片", "scene", "", "home_pajama", 1, true},
		{"try-on kitchen mismatch", "有没有试穿照", "try_on", "kitchen", "", 0, false},
		{"try-on mirror preview", "有没有试穿照", "try_on", "mirror", "", 1, true},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{
				"character_id": "dafeyu",
				"request_id":   fmt.Sprintf("inquiry-%d", i),
				"user_text":    tc.text,
				"mode":         tc.mode,
			}
			if tc.scene != "" {
				body["scene_hint"] = tc.scene
			}
			if tc.outfit != "" {
				body["outfit_hint"] = tc.outfit
			}
			resp, res := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", "tok-trusted-001", body)
			if resp.StatusCode != 200 || res["should_send_image"] != false || res["reason"] != "photo_inquiry" {
				t.Fatalf("inquiry failed: %d %+v", resp.StatusCode, res)
			}
			if res["delivery_id"] != nil || res["prompt_context"] != "" {
				t.Fatalf("inquiry must not reserve or prompt: %+v", res)
			}
			if res["has_photos"] != tc.wantHas || res["available_photo_count"] != tc.wantCount {
				t.Fatalf("count=%v has=%v want %v/%v: %+v", res["available_photo_count"], res["has_photos"], tc.wantCount, tc.wantHas, res)
			}
		})
	}
}
