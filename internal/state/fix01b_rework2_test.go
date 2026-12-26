package state

import (
	"path/filepath"
	"testing"

	"github.com/frameless-lab/tokilife/internal/assets"
)

// BUG-04 second rework: refusal, pure inquiry, echo question, description and ordinary chat
// never reserve media even when mode/hints are supplied; positive requests still work.
func TestFix01BRework2IntentBeforeModeDispatch(t *testing.T) {
	dir := t.TempDir()
	items := fix01bTestItems(dir)
	now := fix01bReworkNow()

	cases := []struct {
		name       string
		opts       EvaluateOptions
		wantSend   bool
		wantReason string
		wantCount  int // <0 means ignore
		wantHas    bool
	}{
		// Card BUG-04 rows.
		{"decline help send", EvaluateOptions{Mode: "daily", UserText: "先别帮我发张照片"}, false, "media_declined", -1, false},
		{"decline not need selfie", EvaluateOptions{Mode: "daily", UserText: "我不需要你发张自拍"}, false, "media_declined", -1, false},
		{"decline try on", EvaluateOptions{Mode: "try_on", OutfitHint: "风衣", UserText: "不想试穿了"}, false, "media_declined", -1, false},
		{"decline view coat try on", EvaluateOptions{Mode: "try_on", OutfitHint: "风衣", UserText: "先别给我看风衣试穿照"}, false, "media_declined", -1, false},
		{"echo question", EvaluateOptions{Mode: "daily", UserText: "你刚才说要发张照片吗"}, false, "no_visual_request", -1, false},
		{"count scene", EvaluateOptions{Mode: "scene", UserText: "你有多少张照片"}, false, "photo_inquiry", 5, true},
		{"count try on coat", EvaluateOptions{Mode: "try_on", OutfitHint: "风衣", UserText: "你有多少张照片"}, false, "photo_inquiry", 1, true},
		{"description scene", EvaluateOptions{Mode: "scene", SceneHint: "sofa", UserText: "这张照片很好看"}, false, "no_visual_request", -1, false},
		{"description try on", EvaluateOptions{Mode: "try_on", OutfitHint: "风衣", UserText: "这张照片很好看"}, false, "no_visual_request", -1, false},
		{"mixed inquiry and send", EvaluateOptions{Mode: "daily", UserText: "有没有照片，发一张给我"}, true, "", -1, false},

		// Common variants.
		{"decline stop photo", EvaluateOptions{UserText: "先别发照片"}, false, "media_declined", -1, false},
		{"decline no need send look", EvaluateOptions{UserText: "不用发给我看看"}, false, "media_declined", -1, false},
		{"decline viewing selfie", EvaluateOptions{UserText: "我不想看自拍了"}, false, "media_declined", -1, false},
		{"decline no resend", EvaluateOptions{UserText: "不要再发那张"}, false, "media_declined", -1, false},
		{"decline no more photo", EvaluateOptions{UserText: "我不看照片了"}, false, "media_declined", -1, false},
		{"decline today try on", EvaluateOptions{Mode: "try_on", OutfitHint: "风衣", UserText: "今天不试穿了"}, false, "media_declined", -1, false},
		{"decline standalone", EvaluateOptions{UserText: "不发了"}, false, "media_declined", -1, false},
		{"echo question variant", EvaluateOptions{Mode: "daily", UserText: "你说要给我发照片吗"}, false, "no_visual_request", -1, false},
		{"count variant", EvaluateOptions{Mode: "scene", UserText: "你有几张照片"}, false, "photo_inquiry", 5, true},
		{"count with look ask", EvaluateOptions{UserText: "能看看你有多少照片吗"}, false, "photo_inquiry", 5, true},
		{"positive request", EvaluateOptions{Mode: "daily", UserText: "发给我看看"}, true, "", -1, false},
		{"positive scene request", EvaluateOptions{Mode: "scene", SceneHint: "kitchen", UserText: "发张厨房照片"}, true, "", -1, false},
		{"positive try on", EvaluateOptions{Mode: "try_on", OutfitHint: "风衣", UserText: "试穿一下风衣"}, true, "", -1, false},
		{"positive inquiry", EvaluateOptions{UserText: "有没有照片"}, false, "photo_inquiry", 5, true},
		{"sofa photo inquiry is not send verb", EvaluateOptions{UserText: "有没有沙发照片"}, false, "photo_inquiry", 2, true},
		{"other place is not decline", EvaluateOptions{UserText: "别的地方拍张照片"}, true, "", -1, false},
		{"first send request", EvaluateOptions{UserText: "先给我发张照片"}, true, "", -1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx := NewTransaction()
			tx.State["daily_outfit"] = "home_pajama"
			tx.State["current_room"] = "work"
			before := mustJSON(t, tx.Read())
			eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
			opts := tc.opts
			opts.RecordSend = true
			opts.DeferSend = true
			opts.NowDT = &now
			res := eng.Evaluate(opts)
			if res["should_send_image"] != tc.wantSend {
				t.Fatalf("should_send_image=%v want %v: %+v", res["should_send_image"], tc.wantSend, res)
			}
			if res["prompt_context"] != "" {
				t.Fatalf("must not inject prompt: %+v", res)
			}
			if tc.wantReason != "" && res["reason"] != tc.wantReason {
				t.Fatalf("reason=%v want %s: %+v", res["reason"], tc.wantReason, res)
			}
			if !tc.wantSend {
				if res["media_path"] != nil || res["item_id"] != "" {
					t.Fatalf("non-send result must not select media: %+v", res)
				}
			} else if res["item_id"] == "" || res["media_path"] == nil {
				t.Fatalf("positive request must select media: %+v", res)
			}
			if tc.wantCount >= 0 {
				if res["available_photo_count"] != tc.wantCount || res["has_photos"] != tc.wantHas {
					t.Fatalf("count=%v has=%v want %d/%v: %+v", res["available_photo_count"], res["has_photos"], tc.wantCount, tc.wantHas, res)
				}
			}
			if got := mustJSON(t, tx.Read()); got != before {
				t.Fatalf("evaluation mutated state:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}
}

func fix01bRework2AliasItems(t *testing.T) []assets.Asset {
	t.Helper()
	dir := t.TempDir()
	base := fix01bTestItems(dir)
	items := make([]assets.Asset, 0, len(base)-1)
	aliased := false
	for _, it := range base {
		if it.ID == "kitchen_1" {
			continue
		}
		if !aliased && it.ID == "sofa_1" {
			it.Aliases = append(append([]string{}, it.Aliases...), "厨房围裙")
			aliased = true
		}
		items = append(items, it)
	}
	if !aliased {
		t.Fatal("fixture missing first sofa daily photo")
	}
	return items
}

// BUG-05 second rework: an unrelated alias containing a scene word must not cancel the
// explicit scene in the user's text.
func TestFix01BRework2SceneWordNotOverriddenByUnrelatedAlias(t *testing.T) {
	items := fix01bRework2AliasItems(t)
	now := fix01bReworkNow()

	t.Run("explicit kitchen request misses", func(t *testing.T) {
		tx := NewTransaction()
		before := mustJSON(t, tx.Read())
		eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
		res := eng.Evaluate(EvaluateOptions{UserText: "给我发张在厨房拍的照片", RecordSend: true, DeferSend: true, NowDT: &now})
		if res["should_send_image"] != false || res["reason"] != "scene_unavailable" || res["scene_tag"] != "kitchen" {
			t.Fatalf("explicit kitchen must miss despite unrelated alias: %+v", res)
		}
		if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" {
			t.Fatalf("miss must not select or prompt: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("miss mutated state: %s -> %s", before, got)
		}
	})

	t.Run("kitchen availability inquiry is zero", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
		res := eng.Evaluate(EvaluateOptions{UserText: "有没有在厨房拍的照片", RecordSend: true, DeferSend: true, NowDT: &now})
		if res["should_send_image"] != false || res["reason"] != "photo_inquiry" || res["prompt_context"] != "" {
			t.Fatalf("inquiry must be fact-only: %+v", res)
		}
		if res["has_photos"] != false || res["available_photo_count"] != 0 {
			t.Fatalf("kitchen inquiry count=%v has=%v want 0/false: %+v", res["available_photo_count"], res["has_photos"], res)
		}
		if len(tx.State) != 0 {
			t.Fatalf("inquiry mutated state: %+v", tx.State)
		}
	})

	t.Run("mixed inquiry and request still misses kitchen", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
		res := eng.Evaluate(EvaluateOptions{UserText: "有没有在厨房拍的照片，发一张给我", RecordSend: true, DeferSend: true, NowDT: &now})
		if res["should_send_image"] != false || res["reason"] != "scene_unavailable" || res["scene_tag"] != "kitchen" {
			t.Fatalf("mixed request must honor explicit kitchen: %+v", res)
		}
	})

	t.Run("alias actually used in text still resolves outfit", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
		res := eng.Evaluate(EvaluateOptions{UserText: "发张厨房围裙照片", RecordSend: true, DeferSend: true, NowDT: &now})
		if res["should_send_image"] != true || res["outfit_id"] != "coat" {
			t.Fatalf("used outfit alias should resolve coat: %+v", res)
		}
	})

	t.Run("pajama is outfit word not bed scene", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
		res := eng.Evaluate(EvaluateOptions{UserText: "发张睡衣照片", RecordSend: true, DeferSend: true, NowDT: &now})
		if res["should_send_image"] != true || res["item_id"] != "bed_night" || res["outfit_id"] != "home_pajama" {
			t.Fatalf("pajama outfit request should hit bed_night: %+v", res)
		}
		inquiry := eng.Evaluate(EvaluateOptions{UserText: "有没有睡衣照片", RecordSend: true, DeferSend: true, NowDT: &now})
		if inquiry["reason"] != "photo_inquiry" || inquiry["has_photos"] != true || inquiry["available_photo_count"] != 1 {
			t.Fatalf("pajama inquiry should count 1: %+v", inquiry)
		}
	})

	t.Run("outing clothing regression", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
		res := eng.Evaluate(EvaluateOptions{Mode: "try_on", UserText: "试穿一件出门的衣服", RecordSend: true, DeferSend: true, NowDT: &now})
		if res["should_send_image"] != true || res["item_id"] != "try_coat" || res["scene_tag"] != "mirror" {
			t.Fatalf("outing clothing try-on regression: %+v", res)
		}
	})
}

// BUG-05 second rework: availability inquiry counts the requested media type (GIF or static)
// together with explicit scene/outfit filters.
func TestFix01BRework2InquiryCountsRequestedMediaType(t *testing.T) {
	dir := t.TempDir()
	staticItems := fix01bTestItems(dir)
	now := fix01bReworkNow()

	staticCases := []struct {
		name      string
		text      string
		wantCount int
		wantHas   bool
	}{
		{"no gif inquiry", "有没有动图", 0, false},
		{"no gif variant", "有没有GIF", 0, false},
		{"no gif count question", "有几张动图", 0, false},
		{"no gif list question", "有哪些动图", 0, false},
		{"no gif have question", "你有动图吗", 0, false},
		{"no gif scene", "有没有沙发动图", 0, false},
		{"no gif outfit", "有没有风衣动图", 0, false},
	}
	for _, tc := range staticCases {
		t.Run("static/"+tc.name, func(t *testing.T) {
			tx := NewTransaction()
			eng := fix01bEngine(t, tx, staticItems, LifeConfig{CooldownMinutes: 0})
			res := eng.Evaluate(EvaluateOptions{UserText: tc.text, RecordSend: true, DeferSend: true, NowDT: &now})
			if res["should_send_image"] != false || res["reason"] != "photo_inquiry" || res["prompt_context"] != "" {
				t.Fatalf("gif inquiry must be fact-only: %+v", res)
			}
			if res["has_photos"] != tc.wantHas || res["available_photo_count"] != tc.wantCount {
				t.Fatalf("count=%v has=%v want %d/%v: %+v", res["available_photo_count"], res["has_photos"], tc.wantCount, tc.wantHas, res)
			}
			if len(tx.State) != 0 {
				t.Fatalf("inquiry mutated state: %+v", tx.State)
			}
		})
	}

	withGIF := append(append([]assets.Asset{}, staticItems...),
		assets.Asset{ID: "sofa_gif", CharacterID: "dafeyu", MediaType: "gif", Room: "home", TimeSlot: "day", Outfit: "coat", OutfitName: "卡其风衣", SceneTag: "sofa", Activity: "沙发比心", Mode: "daily", OutfitType: "daily", RelPath: "sofa_gif.gif", AbsPath: filepath.Join(dir, "sofa_gif.gif")},
		assets.Asset{ID: "kitchen_gif", CharacterID: "dafeyu", MediaType: "gif", Room: "home", TimeSlot: "day", Outfit: "home_pajama", OutfitName: "软糯睡衣", SceneTag: "kitchen", Activity: "厨房眨眼", Mode: "daily", OutfitType: "daily", RelPath: "kitchen_gif.gif", AbsPath: filepath.Join(dir, "kitchen_gif.gif")},
	)
	gifCases := []struct {
		name      string
		text      string
		wantCount int
		wantHas   bool
	}{
		{"all gifs", "有没有动图", 2, true},
		{"scene sofa gif", "有没有沙发动图", 1, true},
		{"outfit coat gif", "有没有风衣动图", 1, true},
		{"outfit pajama gif", "有没有睡衣动图", 1, true},
		{"scene kitchen gif", "有没有厨房动图", 1, true},
		{"scene kitchen outfit pajama gif", "有没有厨房睡衣动图", 1, true},
		{"scene kitchen outfit coat gif mismatch", "有没有厨房风衣动图", 0, false},
		{"missing balcony gif", "有没有阳台动图", 0, false},
		{"missing outfit gif", "有没有旗袍动图", 0, false},
		{"gif count question", "你有多少张动图", 2, true},
	}
	for _, tc := range gifCases {
		t.Run("gif/"+tc.name, func(t *testing.T) {
			tx := NewTransaction()
			eng := fix01bEngine(t, tx, withGIF, LifeConfig{CooldownMinutes: 0})
			res := eng.Evaluate(EvaluateOptions{UserText: tc.text, RecordSend: true, DeferSend: true, NowDT: &now})
			if res["should_send_image"] != false || res["reason"] != "photo_inquiry" || res["prompt_context"] != "" {
				t.Fatalf("gif inquiry must be fact-only: %+v", res)
			}
			if res["has_photos"] != tc.wantHas || res["available_photo_count"] != tc.wantCount {
				t.Fatalf("count=%v has=%v want %d/%v: %+v", res["available_photo_count"], res["has_photos"], tc.wantCount, tc.wantHas, res)
			}
			if res["media_path"] != nil || res["item_id"] != "" {
				t.Fatalf("inquiry must not select media: %+v", res)
			}
			if len(tx.State) != 0 {
				t.Fatalf("inquiry mutated state: %+v", tx.State)
			}
		})
	}

	// Ordinary static photo inquiry is unchanged by the GIF filtering.
	tx := NewTransaction()
	eng := fix01bEngine(t, tx, withGIF, LifeConfig{CooldownMinutes: 0})
	res := eng.Evaluate(EvaluateOptions{UserText: "有没有照片", RecordSend: true, DeferSend: true, NowDT: &now})
	if res["reason"] != "photo_inquiry" || res["has_photos"] != true || res["available_photo_count"] != 7 {
		t.Fatalf("unfiltered photo inquiry count=%v want 7: %+v", res["available_photo_count"], res)
	}
}
