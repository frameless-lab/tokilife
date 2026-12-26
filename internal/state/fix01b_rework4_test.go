package state

import (
	"testing"

	"github.com/frameless-lab/tokilife/internal/assets"
)

// BUG-04 fourth rework: an explicit fresh request is honored even after a recall clause or
// with a polite prefix; pure recall, denial, comment and inquiry still never reserve media.
func TestFix01BRework4RequestVersusRecall(t *testing.T) {
	dir := t.TempDir()
	items := fix01bTestItems(dir)
	now := fix01bReworkNow()

	cases := []struct {
		name       string
		opts       EvaluateOptions
		wantSend   bool
		wantReason string
		wantOutfit string
		wantCount  int // <0 means ignore
	}{
		{"polite request", EvaluateOptions{Mode: "daily", UserText: "请你发给我一张照片"}, true, "", "", -1},
		{"polite request variant", EvaluateOptions{Mode: "daily", UserText: "麻烦你发给我一张照片"}, true, "", "", -1},
		{"recall then new outfit request", EvaluateOptions{Mode: "daily", UserText: "你刚才发给我一张照片，请发张风衣照"}, true, "", "coat", -1},
		{"recall then new pajama request", EvaluateOptions{Mode: "daily", UserText: "你刚才发给我一张照片，请发张睡衣照"}, true, "", "home_pajama", -1},
		{"polite capability question", EvaluateOptions{Mode: "daily", UserText: "你可以发给我一张照片吗？"}, true, "", "", -1},
		{"inquiry then explicit send", EvaluateOptions{Mode: "daily", UserText: "有没有照片？有的话发一张给我"}, true, "", "", -1},

		{"pure recall", EvaluateOptions{Mode: "daily", UserText: "你刚才发给我一张照片"}, false, "no_visual_request", "", -1},
		{"recall then comment", EvaluateOptions{Mode: "daily", UserText: "你刚才发给我一张照片，真好看"}, false, "no_visual_request", "", -1},
		{"recall then confirm question", EvaluateOptions{Mode: "daily", UserText: "你刚才发给我一张照片，对吗？"}, false, "no_visual_request", "", -1},
		{"deny send request", EvaluateOptions{Mode: "daily", UserText: "我没叫你发张照片"}, false, "no_visual_request", "", -1},
		{"describe try-on photo", EvaluateOptions{Mode: "try_on", OutfitHint: "风衣", UserText: "这张风衣试穿照真好看"}, false, "no_visual_request", "", -1},
		{"pure inventory inquiry", EvaluateOptions{Mode: "daily", UserText: "有没有照片"}, false, "photo_inquiry", "", 5},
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
			if tc.wantOutfit != "" && res["outfit_id"] != tc.wantOutfit {
				t.Fatalf("outfit_id=%v want %s: %+v", res["outfit_id"], tc.wantOutfit, res)
			}
			if tc.wantSend {
				if res["item_id"] == "" || res["media_path"] == nil {
					t.Fatalf("positive request must select media: %+v", res)
				}
			} else if res["item_id"] != "" || res["media_path"] != nil {
				t.Fatalf("non-send result must not select media: %+v", res)
			}
			if tc.wantCount >= 0 && res["available_photo_count"] != tc.wantCount {
				t.Fatalf("count=%v want %d: %+v", res["available_photo_count"], tc.wantCount, res)
			}
			if got := mustJSON(t, tx.Read()); got != before {
				t.Fatalf("evaluation mutated state:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}
}

// BUG-05 fourth rework: an explicit GIF condition in try-on mode misses when only static
// previews exist, while ordinary/static try-on and daily GIF behavior stay unchanged.
func TestFix01BRework4TryOnExplicitGIFMisses(t *testing.T) {
	dir := t.TempDir()
	staticItems := fix01bTestItems(dir)
	withDailyGIF := append(append([]assets.Asset{}, staticItems...), fix01bRework3GIFItems(dir)...)
	now := fix01bReworkNow()

	missCases := []struct {
		name  string
		items []assets.Asset
		text  string
	}{
		{"static preview only explicit gif", staticItems, "试穿风衣，发张动图给我"},
		{"daily gif present still misses explicit try-on gif", withDailyGIF, "试穿风衣，发张动图给我"},
		{"gif variant", staticItems, "试穿风衣，发张GIF给我"},
	}
	for _, tc := range missCases {
		t.Run(tc.name, func(t *testing.T) {
			tx := NewTransaction()
			before := mustJSON(t, tx.Read())
			eng := fix01bEngine(t, tx, tc.items, LifeConfig{CooldownMinutes: 0})
			res := eng.Evaluate(EvaluateOptions{
				Mode:       "try_on",
				OutfitHint: "风衣",
				SceneHint:  "mirror",
				UserText:   tc.text,
				RecordSend: true,
				DeferSend:  true,
				NowDT:      &now,
			})
			if res["should_send_image"] != false || res["reason"] != "scene_unavailable" {
				t.Fatalf("explicit GIF try-on must miss: %+v", res)
			}
			if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" {
				t.Fatalf("miss must not select or prompt: %+v", res)
			}
			if got := mustJSON(t, tx.Read()); got != before {
				t.Fatalf("miss mutated state:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}

	hitCases := []struct {
		name     string
		text     string
		wantItem string
		wantType string
	}{
		{"ordinary try-on", "试穿一下风衣", "try_coat", "image"},
		{"explicit static try-on", "试穿风衣，发张静态照片给我", "try_coat", "image"},
		{"try-on photo request", "发张风衣试穿照给我", "try_coat", "image"},
	}
	for _, tc := range hitCases {
		t.Run(tc.name, func(t *testing.T) {
			tx := NewTransaction()
			before := mustJSON(t, tx.Read())
			eng := fix01bEngine(t, tx, staticItems, LifeConfig{CooldownMinutes: 0})
			res := eng.Evaluate(EvaluateOptions{
				Mode:       "try_on",
				OutfitHint: "风衣",
				SceneHint:  "mirror",
				UserText:   tc.text,
				RecordSend: true,
				DeferSend:  true,
				NowDT:      &now,
			})
			if res["should_send_image"] != true || res["item_id"] != tc.wantItem || res["media_type"] != tc.wantType {
				t.Fatalf("try-on should select %s (%s): %+v", tc.wantItem, tc.wantType, res)
			}
			if res["prompt_context"] != "" {
				t.Fatalf("must not inject prompt: %+v", res)
			}
			if got := mustJSON(t, tx.Read()); got != before {
				t.Fatalf("evaluation mutated state:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}

	// Daily GIF and inventory behavior from the third round stays intact.
	t.Run("daily gif selection unchanged", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, withDailyGIF, LifeConfig{CooldownMinutes: 0})
		res := eng.Evaluate(EvaluateOptions{UserText: "发张沙发动图", RecordSend: true, DeferSend: true, NowDT: &now})
		if res["should_send_image"] != true || res["media_type"] != "gif" || res["item_id"] != "sofa_gif" {
			t.Fatalf("daily gif selection regression: %+v", res)
		}
	})
	t.Run("try-on gif inquiry stays zero", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, staticItems, LifeConfig{CooldownMinutes: 0})
		res := eng.Evaluate(EvaluateOptions{Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror", UserText: "有没有风衣试穿动图", RecordSend: true, DeferSend: true, NowDT: &now})
		if res["should_send_image"] != false || res["reason"] != "photo_inquiry" || res["available_photo_count"] != 0 {
			t.Fatalf("try-on gif inquiry must be zero: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != "" && len(tx.State) != 0 {
			t.Fatalf("inquiry mutated state: %+v", tx.State)
		}
	})
}
