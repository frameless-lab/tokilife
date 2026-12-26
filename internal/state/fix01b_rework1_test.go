package state

import (
	"testing"
	"time"
)

func fix01bReworkNow() time.Time {
	return time.Date(2026, 12, 17, 23, 40, 0, 0, time.FixedZone("CST", 8*3600))
}

// BUG-04: refusal, availability inquiry, description and ordinary chat must never
// reserve or select photos; positive requests remain unaffected.
func TestFix01BRework1IntentClassificationNoReservation(t *testing.T) {
	dir := t.TempDir()
	items := fix01bTestItems(dir)
	now := fix01bReworkNow()

	tx := NewTransaction()
	tx.State["daily_outfit"] = "home_pajama"
	tx.State["current_room"] = "work"
	before := mustJSON(t, tx.State)
	eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})

	cases := []struct {
		name      string
		opts      EvaluateOptions
		wantSend  bool
		wantReasn string
	}{
		{"selfie inquiry", EvaluateOptions{UserText: "有没有自拍"}, false, "photo_inquiry"},
		{"try-on inquiry", EvaluateOptions{UserText: "有没有试穿照"}, false, "photo_inquiry"},
		{"gif inquiry", EvaluateOptions{UserText: "有没有动图"}, false, "photo_inquiry"},
		{"photo description", EvaluateOptions{UserText: "这张照片很好看"}, false, "no_visual_request"},
		{"ordinary chat", EvaluateOptions{UserText: "在干嘛"}, false, "no_visual_request"},
		{"decline try-on", EvaluateOptions{Mode: "try_on", OutfitHint: "风衣", UserText: "不要发试穿照"}, false, "media_declined"},
		{"decline photos", EvaluateOptions{Mode: "daily", UserText: "不要发照片"}, false, "media_declined"},
		{"decline viewing", EvaluateOptions{UserText: "我不想看自拍了"}, false, "media_declined"},
		{"decline wanting photo", EvaluateOptions{UserText: "我不想要照片"}, false, "media_declined"},
		{"decline seeing photo", EvaluateOptions{UserText: "不想再看到照片了"}, false, "media_declined"},
		{"wear no-op", EvaluateOptions{UserText: "今天就穿这套"}, false, "life_simulation_removed"},
		{"positive request", EvaluateOptions{UserText: "发给我看看"}, true, ""},
		{"positive scene request", EvaluateOptions{Mode: "scene", SceneHint: "kitchen", UserText: "发张厨房照片"}, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := tc.opts
			opts.RecordSend = true
			opts.DeferSend = true
			opts.NowDT = &now
			res := eng.Evaluate(opts)
			if res["should_send_image"] != tc.wantSend {
				t.Fatalf("should_send_image=%v want %v: %+v", res["should_send_image"], tc.wantSend, res)
			}
			if res["prompt_context"] != "" {
				t.Fatalf("must not inject prompt context: %+v", res)
			}
			if !tc.wantSend && tc.wantReasn != "" && res["reason"] != tc.wantReasn {
				t.Fatalf("reason=%v want %s: %+v", res["reason"], tc.wantReasn, res)
			}
			if !tc.wantSend && res["media_path"] != nil {
				t.Fatalf("non-send result must not expose media_path: %+v", res)
			}
			if got := mustJSON(t, tx.Read()); got != before {
				t.Fatalf("evaluation mutated state:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}
}

// BUG-05: availability inquiry filters by explicit scene/outfit conditions and never sends.
func TestFix01BRework1InquiryStrictSceneAndOutfit(t *testing.T) {
	dir := t.TempDir()
	items := fix01bTestItems(dir)
	now := fix01bReworkNow()

	cases := []struct {
		name       string
		opts       EvaluateOptions
		wantCount  int
		wantPhotos bool
	}{
		{
			"unfiltered daily",
			EvaluateOptions{UserText: "有没有照片"},
			5, true,
		},
		{
			"kitchen has one daily photo",
			EvaluateOptions{Mode: "scene", SceneHint: "kitchen", UserText: "有没有照片"},
			1, true,
		},
		{
			"missing balcony is zero",
			EvaluateOptions{Mode: "scene", SceneHint: "balcony", UserText: "有没有照片"},
			0, false,
		},
		{
			"outfit hint pajama has one",
			EvaluateOptions{Mode: "scene", OutfitHint: "home_pajama", UserText: "有没有照片"},
			1, true,
		},
		{
			"unknown outfit is zero",
			EvaluateOptions{Mode: "scene", OutfitHint: "旗袍", UserText: "有没有照片"},
			0, false,
		},
		{
			"natural garment text resolves coat",
			EvaluateOptions{UserText: "有没有风衣照片"},
			4, true,
		},
		{
			"try-on kitchen mismatch is zero",
			EvaluateOptions{Mode: "try_on", SceneHint: "kitchen", UserText: "有没有试穿照"},
			0, false,
		},
		{
			"try-on mirror preview counted",
			EvaluateOptions{Mode: "try_on", SceneHint: "mirror", OutfitHint: "coat", UserText: "有没有试穿照"},
			1, true,
		},
		{
			"mirror availability includes preview",
			EvaluateOptions{Mode: "scene", OutfitHint: "coat", UserText: "有没有风衣对镜照"},
			1, true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx := NewTransaction()
			eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
			opts := tc.opts
			opts.RecordSend = true
			opts.DeferSend = true
			opts.NowDT = &now
			res := eng.Evaluate(opts)
			if res["should_send_image"] != false || res["reason"] != "photo_inquiry" || res["prompt_context"] != "" {
				t.Fatalf("inquiry must be side-effect free: %+v", res)
			}
			if res["media_path"] != nil {
				t.Fatalf("inquiry must not attach media: %+v", res)
			}
			if res["available_photo_count"] != tc.wantCount || res["has_photos"] != tc.wantPhotos {
				t.Fatalf("count=%v has_photos=%v want %d/%v: %+v", res["available_photo_count"], res["has_photos"], tc.wantCount, tc.wantPhotos, res)
			}
			if len(tx.State) != 0 {
				t.Fatalf("inquiry mutated state: %+v", tx.State)
			}
		})
	}
}

// BUG-05: mirror/try-on scene and outfit conditions are strict in every branch.
func TestFix01BRework1SceneConditionsMirrorAndTryOn(t *testing.T) {
	dir := t.TempDir()
	items := fix01bTestItems(dir)
	now := fix01bReworkNow()

	type conditionCase struct {
		name      string
		itemIndex int
		opts      EvaluateOptions
		wantSend  bool
		wantItem  string
		wantScene string
		wantReasn string
	}
	cases := []conditionCase{
		{
			"preview-only mirror is independent of daily pool",
			5,
			EvaluateOptions{Mode: "scene", SceneHint: "mirror", OutfitHint: "coat", UserText: "发张风衣对镜照"},
			true, "try_coat", "mirror", "",
		},
		{
			"mirror with daily photos still hits preview",
			0,
			EvaluateOptions{Mode: "scene", SceneHint: "mirror", OutfitHint: "coat", UserText: "发张风衣对镜照"},
			true, "try_coat", "mirror", "",
		},
		{
			"mirror wrong outfit misses",
			0,
			EvaluateOptions{Mode: "scene", SceneHint: "mirror", OutfitHint: "home_pajama", UserText: "发张睡衣对镜照"},
			false, "", "mirror", "scene_unavailable",
		},
		{
			"try-on kitchen must not fall back to mirror preview",
			0,
			EvaluateOptions{Mode: "try_on", SceneHint: "kitchen", OutfitHint: "coat", UserText: "发张在厨房试穿风衣的照片"},
			false, "", "", "scene_unavailable",
		},
		{
			"try-on mirror preview hits",
			0,
			EvaluateOptions{Mode: "try_on", SceneHint: "mirror", OutfitHint: "coat", UserText: "对镜试穿风衣"},
			true, "try_coat", "mirror", "",
		},
		{
			"try-on natural garment resolves without false scene",
			0,
			EvaluateOptions{Mode: "try_on", UserText: "试穿一下风衣"},
			true, "try_coat", "mirror", "",
		},
		{
			"try-on outing text is occasion not scene",
			0,
			EvaluateOptions{Mode: "try_on", UserText: "试穿一件出门的衣服"},
			true, "try_coat", "mirror", "",
		},
		{
			"try-on wrong outfit misses",
			5,
			EvaluateOptions{Mode: "try_on", SceneHint: "mirror", OutfitHint: "home_pajama", UserText: "试穿睡衣"},
			false, "", "", "outfit_unavailable",
		},
		{
			"daily strict scene hit",
			0,
			EvaluateOptions{Mode: "scene", SceneHint: "kitchen", UserText: "发张厨房照片"},
			true, "kitchen_1", "kitchen", "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx := NewTransaction()
			tx.State["daily_outfit"] = "home_pajama"
			tx.State["current_room"] = "work"
			before := mustJSON(t, tx.State)
			eng := fix01bEngine(t, tx, items[tc.itemIndex:], LifeConfig{CooldownMinutes: 0})
			opts := tc.opts
			opts.RecordSend = true
			opts.DeferSend = true
			opts.NowDT = &now
			res := eng.Evaluate(opts)
			if res["should_send_image"] != tc.wantSend {
				t.Fatalf("should_send_image=%v want %v: %+v", res["should_send_image"], tc.wantSend, res)
			}
			if tc.wantItem != "" && res["item_id"] != tc.wantItem {
				t.Fatalf("item_id=%v want %s: %+v", res["item_id"], tc.wantItem, res)
			}
			if tc.wantScene != "" && res["scene_tag"] != tc.wantScene {
				t.Fatalf("scene_tag=%v want %s: %+v", res["scene_tag"], tc.wantScene, res)
			}
			if tc.wantReasn != "" && res["reason"] != tc.wantReasn {
				t.Fatalf("reason=%v want %s: %+v", res["reason"], tc.wantReasn, res)
			}
			if res["prompt_context"] != "" {
				t.Fatalf("must not inject prompt: %+v", res)
			}
			if got := mustJSON(t, tx.Read()); got != before {
				t.Fatalf("evaluation mutated state:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}
}
