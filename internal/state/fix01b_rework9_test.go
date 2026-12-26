package state

import (
	"testing"

	"github.com/frameless-lab/tokilife/internal/assets"
)

// BUG-04/BUG-05 ninth rework: colloquial format supplements constrain the current request
// or resend, and a changed request with new material conditions does not inherit prior type.
func TestFix01BRework9ColloquialSupplementAndContinuation(t *testing.T) {
	dir := t.TempDir()
	staticItems := fix01bTestItems(dir)
	mixedItems := append(append([]assets.Asset{}, staticItems...), fix01bRework3GIFItems(dir)...)
	now := fix01bReworkNow()

	t.Run("daily polite gif supplement misses on static catalog", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, staticItems, LifeConfig{CooldownMinutes: 0})
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "请发张沙发图，麻烦用 GIF 格式", RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != false || res["reason"] != "scene_unavailable" {
			t.Fatalf("polite gif supplement must miss on static catalog: %+v", res)
		}
		if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" || res["resend"] != false {
			t.Fatalf("polite gif miss must not select, reserve or prompt: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("polite gif miss mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	t.Run("daily polite gif supplement hits only matching gif", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, mixedItems, LifeConfig{CooldownMinutes: 0})
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "请发张沙发图，麻烦用 GIF 格式", RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["resend"] != false || res["media_type"] != "gif" || res["item_id"] != "sofa_gif" {
			t.Fatalf("polite gif supplement must reserve matching gif only: %+v", res)
		}
		if res["media_path"] == nil || res["prompt_context"] != "" {
			t.Fatalf("polite gif selection invalid: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred polite gif selection mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	t.Run("try-on colloquial particle gif supplement misses", func(t *testing.T) {
		for name, items := range map[string][]assets.Asset{"static": staticItems, "mixed": mixedItems} {
			t.Run(name, func(t *testing.T) {
				tx := NewTransaction()
				eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
				before := mustJSON(t, tx.Read())
				res := eng.Evaluate(EvaluateOptions{
					Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror",
					UserText: "请发一张风衣试穿图，要动图哈", RecordSend: true, DeferSend: true, NowDT: &now,
				})
				if res["should_send_image"] != false || res["reason"] != "scene_unavailable" {
					t.Fatalf("colloquial gif try-on must miss: %+v", res)
				}
				if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" || res["resend"] != false {
					t.Fatalf("try-on gif miss must not select, reserve or prompt: %+v", res)
				}
				if got := mustJSON(t, tx.Read()); got != before {
					t.Fatalf("try-on gif miss mutated state:\nbefore=%s\nafter=%s", before, got)
				}
			})
		}
	})

	t.Run("try-on static original polite gif resend misses even with other gif", func(t *testing.T) {
		for name, items := range map[string][]assets.Asset{"static": staticItems, "mixed": mixedItems} {
			t.Run(name, func(t *testing.T) {
				tx := NewTransaction()
				eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
				seedRework6TryOn(t, eng, now)
				before := mustJSON(t, tx.Read())
				res := eng.Evaluate(EvaluateOptions{
					Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror",
					UserText: "请重发刚才那张试穿照，麻烦用 GIF 格式", RecordSend: true, DeferSend: true, NowDT: &now,
				})
				if res["should_send_image"] != false || res["reason"] != "scene_unavailable" {
					t.Fatalf("polite gif resend must miss for static original: %+v", res)
				}
				if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" || res["resend"] != false {
					t.Fatalf("gif resend miss must not select, reserve or prompt: %+v", res)
				}
				if got := mustJSON(t, tx.Read()); got != before {
					t.Fatalf("gif resend miss mutated state:\nbefore=%s\nafter=%s", before, got)
				}
			})
		}
	})

	t.Run("try-on plain static original resend still hits same original", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, mixedItems, LifeConfig{CooldownMinutes: 0})
		original := seedRework6TryOn(t, eng, now)
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror",
			UserText: "请重发刚才那张试穿照片", RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["resend"] != true || res["item_id"] != original["item_id"] || res["item_id"] != "try_coat" || res["media_path"] != original["media_path"] || res["media_type"] != "image" {
			t.Fatalf("plain resend must return same static original: original=%+v res=%+v", original, res)
		}
		if res["prompt_context"] != "" {
			t.Fatalf("plain resend must not inject prompt: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred resend mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	t.Run("ascii comma standard format still constrains", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, mixedItems, LifeConfig{CooldownMinutes: 0})
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "请发张沙发图,格式要 GIF", RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["media_type"] != "gif" || res["item_id"] != "sofa_gif" {
			t.Fatalf("ascii comma format supplement must select gif: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred selection mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	t.Run("changed request with new material conditions does not inherit gif", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, staticItems, LifeConfig{CooldownMinutes: 0})
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "请发张沙发动图。我改主意了，再发一张风衣日常照", RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["resend"] != false || res["mode"] != "daily" || res["media_type"] != "image" || res["outfit_id"] != "coat" {
			t.Fatalf("changed request must reserve matching static coat daily photo: %+v", res)
		}
		item, _ := res["item_id"].(string)
		if item == "" || item == "try_coat" || res["media_path"] == nil || res["prompt_context"] != "" {
			t.Fatalf("changed request selection invalid: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred changed request mutated state:\nbefore=%s\nafter=%s", before, got)
		}

		tx2 := NewTransaction()
		eng2 := fix01bEngine(t, tx2, staticItems, LifeConfig{CooldownMinutes: 0})
		control := eng2.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "再发一张风衣日常照", RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if control["should_send_image"] != true || control["resend"] != false || control["mode"] != "daily" || control["media_type"] != "image" || control["outfit_id"] != "coat" {
			t.Fatalf("standalone continuation control invalid: %+v", control)
		}
	})

	t.Run("bare continuation keeps preceding gif type", func(t *testing.T) {
		for _, text := range []string{"请发张沙发动图，再来一张", "请发张沙发动图。我改主意了，再来一张"} {
			t.Run(text, func(t *testing.T) {
				tx := NewTransaction()
				eng := fix01bEngine(t, tx, mixedItems, LifeConfig{CooldownMinutes: 0})
				before := mustJSON(t, tx.Read())
				res := eng.Evaluate(EvaluateOptions{
					Mode: "daily", UserText: text, RecordSend: true, DeferSend: true, NowDT: &now,
				})
				if res["should_send_image"] != true || res["media_type"] != "gif" || res["item_id"] != "sofa_gif" || res["resend"] != false {
					t.Fatalf("bare continuation should keep gif: %+v", res)
				}
				if got := mustJSON(t, tx.Read()); got != before {
					t.Fatalf("deferred continuation mutated state:\nbefore=%s\nafter=%s", before, got)
				}
			})
		}
	})

	t.Run("standalone polite format supplement does not authorize", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, mixedItems, LifeConfig{CooldownMinutes: 0})
		seedRework6TryOn(t, eng, now)
		before := mustJSON(t, tx.Read())
		for _, text := range []string{"麻烦用 GIF 格式", "你刚才为什么重发那张试穿照？麻烦用 GIF 格式"} {
			res := eng.Evaluate(EvaluateOptions{
				Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror",
				UserText: text, RecordSend: true, DeferSend: true, NowDT: &now,
			})
			if res["should_send_image"] != false || res["reason"] != "no_visual_request" {
				t.Fatalf("format-only follow-up must be a non-request: %+v", res)
			}
			if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" || res["resend"] != false {
				t.Fatalf("non-request must not select, reserve or prompt: %+v", res)
			}
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("non-request mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	intentCases := []struct {
		text string
		want bool
	}{
		{"请发张沙发图，麻烦用 GIF 格式", true},
		{"请发一张风衣试穿图，要动图哈", true},
		{"请重发刚才那张试穿照，麻烦用 GIF 格式", true},
		{"麻烦用 GIF 格式", false},
		{"你刚才为什么重发那张试穿照？麻烦用 GIF 格式", false},
		{"请发张沙发动图。我改主意了，再发一张风衣日常照", false},
		{"请发张沙发动图，再来一张", true},
		{"请发张沙发动图。我改主意了，再来一张", true},
		{"你刚才为什么重发那张试穿动图？现在请重发刚才那张试穿照片", false},
	}
	for _, tc := range intentCases {
		t.Run("intent/"+tc.text, func(t *testing.T) {
			if got := ParseLifeIntent(tc.text).PreferGIF; got != tc.want {
				t.Fatalf("PreferGIF=%v want %v for %q", got, tc.want, tc.text)
			}
		})
	}
}
