package state

import (
	"path/filepath"
	"testing"

	"github.com/frameless-lab/tokilife/internal/assets"
)

// BUG-04 third rework: denying a send request, recalling a just-sent photo, or evaluating an
// existing try-on photo never reserves media; explicit requests and inquiries still work.
func TestFix01BRework3IntentRecallNoReservation(t *testing.T) {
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
		{"deny send request", EvaluateOptions{Mode: "daily", UserText: "我没叫你发张照片"}, false, "no_visual_request", -1, false},
		{"recall previous photo", EvaluateOptions{Mode: "daily", UserText: "你刚才发给我一张照片"}, false, "no_visual_request", -1, false},
		{"recall previous photo confirm", EvaluateOptions{Mode: "daily", UserText: "你刚才发给我一张照片，对吗？"}, false, "no_visual_request", -1, false},
		{"describe try-on photo", EvaluateOptions{Mode: "try_on", OutfitHint: "风衣", UserText: "这张风衣试穿照真好看"}, false, "no_visual_request", -1, false},
		{"deny try-on send variant", EvaluateOptions{Mode: "try_on", OutfitHint: "风衣", UserText: "我没让你发试穿照"}, false, "no_visual_request", -1, false},
		{"recall photo no 刚才", EvaluateOptions{Mode: "daily", UserText: "你发给我一张照片"}, false, "no_visual_request", -1, false},

		{"positive can send photo", EvaluateOptions{Mode: "daily", UserText: "你可以发张照片吗？"}, true, "", -1, false},
		{"positive mixed inquiry send", EvaluateOptions{Mode: "daily", UserText: "有没有照片？有的话发一张给我"}, true, "", -1, false},
		{"positive try on coat", EvaluateOptions{Mode: "try_on", OutfitHint: "风衣", UserText: "试穿一下风衣"}, true, "", -1, false},
		{"count try-on photos", EvaluateOptions{Mode: "try_on", OutfitHint: "风衣", UserText: "风衣试穿照有几张？"}, false, "photo_inquiry", 1, true},
		{"count try-on photos no hint", EvaluateOptions{Mode: "try_on", UserText: "风衣试穿照有几张？"}, false, "photo_inquiry", 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx := NewTransaction()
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
			} else if res["media_path"] == nil || res["item_id"] == "" {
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

func fix01bRework3GIFItems(dir string) []assets.Asset {
	p := func(name string) string { return filepath.Join(dir, name) }
	return []assets.Asset{
		{ID: "sofa_gif", CharacterID: "dafeyu", MediaType: "gif", Room: "home", TimeSlot: "day", Outfit: "coat", OutfitName: "卡其风衣", SceneTag: "sofa", Activity: "沙发比心", Mode: "daily", OutfitType: "daily", RelPath: "sofa_gif.gif", AbsPath: p("sofa_gif.gif")},
		{ID: "kitchen_gif", CharacterID: "dafeyu", MediaType: "gif", Room: "home", TimeSlot: "day", Outfit: "home_pajama", OutfitName: "软糯睡衣", SceneTag: "kitchen", Activity: "厨房眨眼", Mode: "daily", OutfitType: "daily", RelPath: "kitchen_gif.gif", AbsPath: p("kitchen_gif.gif")},
	}
}

// BUG-05 third rework: scene and outfit in the same sentence are intersected, and the keyword
// only counts as an outfit word when every occurrence is inside the matched alias.
func TestFix01BRework3SameSentenceSceneAndOutfit(t *testing.T) {
	items := fix01bRework2AliasItems(t)
	now := fix01bReworkNow()

	missCases := []struct {
		name       string
		text       string
		wantReason string
	}{
		{"send kitchen with outfit alias misses", "给我发一张在厨房穿厨房围裙拍的照片", "scene_unavailable"},
		{"inquiry kitchen with outfit alias zero", "有没有在厨房穿厨房围裙拍的照片", "photo_inquiry"},
	}
	for _, tc := range missCases {
		t.Run(tc.name, func(t *testing.T) {
			tx := NewTransaction()
			before := mustJSON(t, tx.Read())
			eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
			res := eng.Evaluate(EvaluateOptions{UserText: tc.text, RecordSend: true, DeferSend: true, NowDT: &now})
			if res["should_send_image"] != false || res["reason"] != tc.wantReason {
				t.Fatalf("want send=false reason=%s, got %+v", tc.wantReason, res)
			}
			if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" {
				t.Fatalf("miss must not select or prompt: %+v", res)
			}
			if res["reason"] == "photo_inquiry" && (res["available_photo_count"] != 0 || res["has_photos"] != false) {
				t.Fatalf("want 0/false, got %+v", res)
			}
			if got := mustJSON(t, tx.Read()); got != before {
				t.Fatalf("evaluation mutated state: %s -> %s", before, got)
			}
		})
	}

	t.Run("alias only request still resolves outfit", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
		res := eng.Evaluate(EvaluateOptions{UserText: "发张厨房围裙照片", RecordSend: true, DeferSend: true, NowDT: &now})
		if res["should_send_image"] != true || res["outfit_id"] != "coat" {
			t.Fatalf("alias-only request should resolve coat: %+v", res)
		}
	})

	// Positive control: the base catalog has kitchen_1 (coat) and bed_night (pajama).
	base := fix01bTestItems(t.TempDir())
	t.Run("positive kitchen outfit intersection hits", func(t *testing.T) {
		tx := NewTransaction()
		before := mustJSON(t, tx.Read())
		eng := fix01bEngine(t, tx, base, LifeConfig{CooldownMinutes: 0})
		res := eng.Evaluate(EvaluateOptions{UserText: "给我发一张在厨房穿风衣拍的照片", RecordSend: true, DeferSend: true, NowDT: &now})
		if res["should_send_image"] != true || res["item_id"] != "kitchen_1" || res["scene_tag"] != "kitchen" || res["outfit_id"] != "coat" {
			t.Fatalf("kitchen+coat should hit kitchen_1: %+v", res)
		}
		_ = before
	})
	t.Run("positive kitchen outfit inquiry intersection one", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, base, LifeConfig{CooldownMinutes: 0})
		res := eng.Evaluate(EvaluateOptions{UserText: "有没有在厨房穿风衣拍的照片", RecordSend: true, DeferSend: true, NowDT: &now})
		if res["reason"] != "photo_inquiry" || res["available_photo_count"] != 1 || res["has_photos"] != true {
			t.Fatalf("kitchen+coat inquiry should count 1: %+v", res)
		}
	})
	t.Run("kitchen with mismatched outfit intersection zero", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, base, LifeConfig{CooldownMinutes: 0})
		res := eng.Evaluate(EvaluateOptions{UserText: "有没有在厨房穿睡衣拍的照片", RecordSend: true, DeferSend: true, NowDT: &now})
		if res["reason"] != "photo_inquiry" || res["available_photo_count"] != 0 || res["has_photos"] != false {
			t.Fatalf("kitchen+pajama inquiry should count 0: %+v", res)
		}
		sel := eng.Evaluate(EvaluateOptions{UserText: "给我发一张在厨房穿睡衣拍的照片", RecordSend: true, DeferSend: true, NowDT: &now})
		if sel["should_send_image"] != false || sel["reason"] != "scene_unavailable" {
			t.Fatalf("kitchen+pajama request should miss: %+v", sel)
		}
	})
}

// BUG-05 third rework: explicit static, explicit GIF and unspecified media type counts and
// selections across static-only, GIF-only and mixed catalogs.
func TestFix01BRework3MediaTypeMatrix(t *testing.T) {
	dir := t.TempDir()
	staticOnly := fix01bTestItems(dir)
	gifOnly := fix01bRework3GIFItems(dir)
	mixed := append(append([]assets.Asset{}, staticOnly...), gifOnly...)
	now := fix01bReworkNow()

	type inquiryCase struct {
		text      string
		staticCnt int
		staticHas bool
		gifCnt    int
		gifHas    bool
		mixedCnt  int
		mixedHas  bool
	}
	inquiries := []inquiryCase{
		{"有没有沙发静态照片", 2, true, 0, false, 2, true},
		{"有没有沙发静态图", 2, true, 0, false, 2, true},
		{"有没有沙发动图", 0, false, 1, true, 1, true},
		{"有没有沙发照片", 2, true, 1, true, 3, true},
	}
	for _, tc := range inquiries {
		for _, cat := range []struct {
			name  string
			items []assets.Asset
			cnt   int
			has   bool
		}{
			{"static-only", staticOnly, tc.staticCnt, tc.staticHas},
			{"gif-only", gifOnly, tc.gifCnt, tc.gifHas},
			{"mixed", mixed, tc.mixedCnt, tc.mixedHas},
		} {
			t.Run(tc.text+"/"+cat.name, func(t *testing.T) {
				tx := NewTransaction()
				before := mustJSON(t, tx.Read())
				eng := fix01bEngine(t, tx, cat.items, LifeConfig{CooldownMinutes: 0})
				res := eng.Evaluate(EvaluateOptions{UserText: tc.text, RecordSend: true, DeferSend: true, NowDT: &now})
				if res["should_send_image"] != false || res["reason"] != "photo_inquiry" || res["prompt_context"] != "" {
					t.Fatalf("inquiry must be fact-only: %+v", res)
				}
				if res["item_id"] != "" || res["media_path"] != nil {
					t.Fatalf("inquiry must not select media: %+v", res)
				}
				if res["available_photo_count"] != cat.cnt || res["has_photos"] != cat.has {
					t.Fatalf("count=%v has=%v want %d/%v: %+v", res["available_photo_count"], res["has_photos"], cat.cnt, cat.has, res)
				}
				if got := mustJSON(t, tx.Read()); got != before {
					t.Fatalf("inquiry mutated state: %s -> %s", before, got)
				}
			})
		}
	}

	selectionCases := []struct {
		name      string
		items     []assets.Asset
		text      string
		wantSend  bool
		wantGIF   bool
		wantItem  string
		wantReasn string
	}{
		{"static-only explicit gif misses", staticOnly, "发张沙发动图", false, false, "", "scene_unavailable"},
		{"gif-only explicit static misses", gifOnly, "发张沙发静态照片", false, false, "", "scene_unavailable"},
		{"mixed explicit static selects static", mixed, "发张沙发静态照片", true, false, "", ""},
		{"mixed explicit gif selects gif", mixed, "发张沙发动图", true, true, "sofa_gif", ""},
		{"gif-only unspecified keeps legacy gif", gifOnly, "发张沙发照片", true, true, "sofa_gif", ""},
		{"mixed unspecified prefers static", mixed, "发张沙发照片", true, false, "", ""},
	}
	for _, tc := range selectionCases {
		t.Run("select/"+tc.name, func(t *testing.T) {
			tx := NewTransaction()
			before := mustJSON(t, tx.Read())
			eng := fix01bEngine(t, tx, tc.items, LifeConfig{CooldownMinutes: 0})
			res := eng.Evaluate(EvaluateOptions{UserText: tc.text, RecordSend: true, DeferSend: true, NowDT: &now})
			if res["should_send_image"] != tc.wantSend {
				t.Fatalf("should_send_image=%v want %v: %+v", res["should_send_image"], tc.wantSend, res)
			}
			if tc.wantReasn != "" && res["reason"] != tc.wantReasn {
				t.Fatalf("reason=%v want %s: %+v", res["reason"], tc.wantReasn, res)
			}
			if tc.wantSend {
				itemID, _ := res["item_id"].(string)
				if tc.wantItem != "" && itemID != tc.wantItem {
					t.Fatalf("item_id=%v want %s: %+v", itemID, tc.wantItem, res)
				}
				if itemID == "" {
					t.Fatalf("selection must report item: %+v", res)
				}
				isGIF := res["media_type"] == "gif"
				if isGIF != tc.wantGIF {
					t.Fatalf("selected gif=%v want %v: %+v", isGIF, tc.wantGIF, res)
				}
			} else if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" {
				t.Fatalf("miss must not select or prompt: %+v", res)
			}
			if got := mustJSON(t, tx.Read()); got != before {
				t.Fatalf("evaluation mutated state: %s -> %s", before, got)
			}
		})
	}
}
