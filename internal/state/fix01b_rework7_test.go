package state

import (
	"testing"

	"github.com/frameless-lab/tokilife/internal/assets"
)

// BUG-04 seventh rework: GIF/static words in a reason or recall clause must not constrain
// the current resend or fresh media request; only the requesting clause decides media type.
func TestFix01BRework7RecallGifDoesNotConstrainActiveRequest(t *testing.T) {
	items := fix01bTestItems(t.TempDir())
	now := fix01bReworkNow()

	t.Run("try-on resend photo after gif reason question", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
		original := seedRework6TryOn(t, eng, now)
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror",
			UserText:   "你刚才为什么重发那张试穿动图？现在请重发刚才那张试穿照片",
			RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["resend"] != true {
			t.Fatalf("active resend after gif reason question must hit: %+v", res)
		}
		if res["item_id"] != original["item_id"] || res["item_id"] != "try_coat" || res["media_type"] != "image" || res["outfit_id"] != "coat" {
			t.Fatalf("must resend same static try-on original: original=%+v res=%+v", original, res)
		}
		if res["media_path"] != original["media_path"] || res["prompt_context"] != "" {
			t.Fatalf("resend must return original media without prompt: original=%+v res=%+v", original, res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred resend mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	t.Run("daily coat photo after gif reason question", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
		original := seedRework6TryOn(t, eng, now)
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "你刚才为什么重发那张试穿动图？现在请发张风衣日常照",
			RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["resend"] != false || res["mode"] != "daily" {
			t.Fatalf("fresh daily request after gif reason question must hit: %+v", res)
		}
		if res["outfit_id"] != "coat" || res["media_type"] != "image" {
			t.Fatalf("daily request must reserve matching static coat photo: %+v", res)
		}
		item, _ := res["item_id"].(string)
		if item == "" || item == "try_coat" || res["scene_tag"] == "mirror" || res["media_path"] == original["media_path"] {
			t.Fatalf("daily request must not reuse try-on original: original=%+v res=%+v", original, res)
		}
		if res["prompt_context"] != "" {
			t.Fatalf("daily request must not inject prompt: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred daily request mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})
}

// BUG-04 seventh rework: positive controls from the sixth round stay intact on their own.
func TestFix01BRework7StandalonePositiveControls(t *testing.T) {
	items := fix01bTestItems(t.TempDir())
	now := fix01bReworkNow()

	for _, text := range []string{"请重发刚才那张试穿照片", "能重发刚才那张试穿照片吗？"} {
		t.Run("resend/"+text, func(t *testing.T) {
			tx := NewTransaction()
			eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
			original := seedRework6TryOn(t, eng, now)
			before := mustJSON(t, tx.Read())
			res := eng.Evaluate(EvaluateOptions{
				Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror",
				UserText: text, RecordSend: true, DeferSend: true, NowDT: &now,
			})
			if res["should_send_image"] != true || res["resend"] != true || res["item_id"] != original["item_id"] || res["media_path"] != original["media_path"] || res["media_type"] != "image" {
				t.Fatalf("must resend same static original: original=%+v res=%+v", original, res)
			}
			if res["prompt_context"] != "" {
				t.Fatalf("resend must not inject prompt: %+v", res)
			}
			if got := mustJSON(t, tx.Read()); got != before {
				t.Fatalf("deferred resend mutated state:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}

	t.Run("daily coat photo", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
		seedRework6TryOn(t, eng, now)
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "现在请发张风衣日常照", RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["resend"] != false || res["outfit_id"] != "coat" || res["media_type"] != "image" {
			t.Fatalf("standalone daily coat request must hit static coat photo: %+v", res)
		}
		item, _ := res["item_id"].(string)
		if item == "" || item == "try_coat" {
			t.Fatalf("daily request must select daily material: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred daily request mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})
}

// BUG-04 seventh rework: a pure reason question that mentions a GIF try-on photo is still
// a non-request for explicit try_on, omitted mode and daily alike.
func TestFix01BRework7ReasonQuestionWithGifWordIsNonRequest(t *testing.T) {
	items := fix01bTestItems(t.TempDir())
	now := fix01bReworkNow()

	questions := []string{
		"你刚才为什么重发那张试穿动图？",
		"你刚才为什么重发那张试穿照片？",
		"刚才干嘛又发那张试穿动图？我只是问问。",
	}
	profiles := []struct {
		name      string
		mode      string
		outfit    string
		sceneHint string
	}{
		{"explicit try_on", "try_on", "风衣", "mirror"},
		{"omitted mode with hints", "", "风衣", "mirror"},
		{"omitted mode no hints", "", "", ""},
		{"daily", "daily", "", ""},
	}
	for _, q := range questions {
		for _, p := range profiles {
			t.Run(q+"/"+p.name, func(t *testing.T) {
				tx := NewTransaction()
				eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
				seedRework6TryOn(t, eng, now)
				before := mustJSON(t, tx.Read())
				res := eng.Evaluate(EvaluateOptions{
					Mode: p.mode, OutfitHint: p.outfit, SceneHint: p.sceneHint,
					UserText: q, RecordSend: true, DeferSend: true, NowDT: &now,
				})
				if res["should_send_image"] != false || res["reason"] != "no_visual_request" {
					t.Fatalf("reason question must be a non-request: %+v", res)
				}
				if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" || res["resend"] != false {
					t.Fatalf("reason question must not select, reserve or prompt: %+v", res)
				}
				if got := mustJSON(t, tx.Read()); got != before {
					t.Fatalf("reason question mutated state:\nbefore=%s\nafter=%s", before, got)
				}
			})
		}
	}
}

// BUG-04/BUG-05 seventh rework: current explicit GIF requests stay strict after a static
// recall clause, while a matching GIF original or catalog item still hits.
func TestFix01BRework7ExplicitGifStaysStrict(t *testing.T) {
	dir := t.TempDir()
	staticItems := fix01bTestItems(dir)
	mixedItems := append(append([]assets.Asset{}, staticItems...), fix01bRework3GIFItems(dir)...)
	now := fix01bReworkNow()

	t.Run("try-on static original gif resend after static recall", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, staticItems, LifeConfig{CooldownMinutes: 0})
		seedRework6TryOn(t, eng, now)
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror",
			UserText:   "你刚才为什么重发那张试穿照片？现在请重发刚才那张试穿动图",
			RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != false || res["reason"] != "scene_unavailable" {
			t.Fatalf("static original cannot satisfy explicit gif resend: %+v", res)
		}
		if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" || res["resend"] != false {
			t.Fatalf("gif resend miss must not select or prompt: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("gif resend miss mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	t.Run("daily static original gif resend after static recall", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, staticItems, LifeConfig{CooldownMinutes: 0})
		original := eng.Evaluate(EvaluateOptions{Mode: "scene", SceneHint: "sofa", UserText: "发张沙发照片", RecordSend: true, DeferSend: true, NowDT: &now})
		if original["should_send_image"] != true || original["media_type"] != "image" {
			t.Fatalf("need static daily original: %+v", original)
		}
		confirmFix01bPhoto(t, eng, original, now)
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "你刚才为什么重发那张静态照片？现在请重发刚才那张动图",
			RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != false || res["reason"] != "scene_unavailable" {
			t.Fatalf("static daily original cannot satisfy explicit gif resend: %+v", res)
		}
		if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" || res["resend"] != false {
			t.Fatalf("daily gif resend miss must not select or prompt: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("daily gif resend miss mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	t.Run("daily gif request after static recall"+" misses on static catalog", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, staticItems, LifeConfig{CooldownMinutes: 0})
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "你刚才为什么说那张静态照片真好看？现在请发张沙发动图",
			RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != false || res["reason"] != "scene_unavailable" {
			t.Fatalf("static catalog cannot satisfy explicit daily gif request: %+v", res)
		}
		if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" {
			t.Fatalf("daily gif miss must not select or prompt: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("daily gif miss mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	t.Run("daily gif request after static recall hits matching gif", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, mixedItems, LifeConfig{CooldownMinutes: 0})
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "你刚才为什么说那张静态照片真好看？现在请发张沙发动图",
			RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["resend"] != false || res["media_type"] != "gif" || res["outfit_id"] != "coat" {
			t.Fatalf("explicit daily gif request should hit gif: %+v", res)
		}
		if res["item_id"] == "" || res["item_id"] == "try_coat" || res["media_path"] == nil || res["prompt_context"] != "" {
			t.Fatalf("daily gif selection invalid: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred daily gif mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	t.Run("daily gif original gif resend after static recall hits same gif", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, mixedItems, LifeConfig{CooldownMinutes: 0})
		original := eng.Evaluate(EvaluateOptions{UserText: "发张沙发动图", RecordSend: true, DeferSend: true, NowDT: &now})
		if original["should_send_image"] != true || original["media_type"] != "gif" {
			t.Fatalf("need gif daily original: %+v", original)
		}
		confirmFix01bPhoto(t, eng, original, now)
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			UserText:   "你刚才为什么重发那张静态照片？现在请重发刚才那张动图",
			RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["resend"] != true || res["media_type"] != "gif" {
			t.Fatalf("gif original should be resent for explicit gif request: %+v", res)
		}
		if res["item_id"] != original["item_id"] || res["media_path"] != original["media_path"] || res["prompt_context"] != "" {
			t.Fatalf("gif resend must return same original: original=%+v res=%+v", original, res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred gif resend mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})
}

// BUG-04 seventh rework: structured PreferGIF and SoftGIF keep their existing semantics,
// and ParseLifeIntent only reads media-type words from the current request clause.
func TestFix01BRework7StructuredAndSoftGifSemantics(t *testing.T) {
	dir := t.TempDir()
	staticItems := fix01bTestItems(dir)
	mixedItems := append(append([]assets.Asset{}, staticItems...), fix01bRework3GIFItems(dir)...)
	now := fix01bReworkNow()

	t.Run("structured PreferGIF keeps hard constraint", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, staticItems, LifeConfig{CooldownMinutes: 0})
		seedRework6TryOn(t, eng, now)
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror",
			UserText:   "你刚才为什么重发那张试穿动图？现在请重发刚才那张试穿照片",
			PreferGIF:  true,
			RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != false || res["reason"] != "scene_unavailable" {
			t.Fatalf("structured PreferGIF must keep hard gif requirement: %+v", res)
		}
		if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" {
			t.Fatalf("structured gif miss must not select or prompt: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("structured gif miss mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	t.Run("SoftGIF prefers gif when present and falls back to static", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, mixedItems, LifeConfig{CooldownMinutes: 0})
		before := mustJSON(t, tx.Read())
		gif := eng.Evaluate(EvaluateOptions{UserText: "发张沙发照片", SoftGIF: true, RecordSend: true, DeferSend: true, NowDT: &now})
		if gif["should_send_image"] != true || gif["media_type"] != "gif" {
			t.Fatalf("SoftGIF should prefer gif when available: %+v", gif)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred SoftGIF selection mutated state:\nbefore=%s\nafter=%s", before, got)
		}

		tx2 := NewTransaction()
		eng2 := fix01bEngine(t, tx2, staticItems, LifeConfig{CooldownMinutes: 0})
		before2 := mustJSON(t, tx2.Read())
		static := eng2.Evaluate(EvaluateOptions{UserText: "发张沙发照片", SoftGIF: true, RecordSend: true, DeferSend: true, NowDT: &now})
		if static["should_send_image"] != true || static["media_type"] != "image" {
			t.Fatalf("SoftGIF should fall back to static when no gif exists: %+v", static)
		}
		if got := mustJSON(t, tx2.Read()); got != before2 {
			t.Fatalf("deferred SoftGIF fallback mutated state:\nbefore=%s\nafter=%s", before2, got)
		}
	})

	intentCases := []struct {
		text string
		want bool
	}{
		{"你刚才为什么重发那张试穿动图？现在请重发刚才那张试穿照片", false},
		{"你刚才为什么重发那张试穿动图？现在请发张风衣日常照", false},
		{"你刚才为什么重发那张试穿动图？", false},
		{"你刚才为什么重发那张试穿照片？现在请重发刚才那张试穿动图", true},
		{"你刚才为什么重发那张试穿照片？现在请发张沙发动图", true},
		{"有没有沙发动图", true},
		{"发张沙发静态照片", false},
	}
	for _, tc := range intentCases {
		t.Run("intent/"+tc.text, func(t *testing.T) {
			if got := ParseLifeIntent(tc.text).PreferGIF; got != tc.want {
				t.Fatalf("PreferGIF=%v want %v for %q", got, tc.want, tc.text)
			}
		})
	}
}
