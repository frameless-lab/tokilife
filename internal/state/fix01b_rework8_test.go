package state

import (
	"testing"

	"github.com/frameless-lab/tokilife/internal/assets"
)

// BUG-04/BUG-05 eighth rework: a media-type supplement after a comma constrains the same
// explicit request or resend. It cannot satisfy an unmet type or substitute other media.
func TestFix01BRework8CommaFormatSupplementConstrainsRequest(t *testing.T) {
	dir := t.TempDir()
	staticItems := fix01bTestItems(dir)
	mixedItems := append(append([]assets.Asset{}, staticItems...), fix01bRework3GIFItems(dir)...)
	now := fix01bReworkNow()

	missCases := []struct {
		name      string
		items     []assets.Asset
		text      string
		mode      string
		outfit    string
		sceneHint string
		seedTry   bool
	}{
		{"try-on gif after comma misses on static catalog", staticItems, "请发一张风衣试穿图，要动图", "try_on", "风衣", "mirror", false},
		{"try-on gif after comma misses even with daily gif", mixedItems, "请发一张风衣试穿图，要动图", "try_on", "风衣", "mirror", false},
		{"try-on static original gif resend after comma misses", staticItems, "请重发刚才那张试穿照，格式要 GIF", "try_on", "风衣", "mirror", true},
		{"try-on static original gif resend inline still misses", staticItems, "请重发刚才那张试穿动图", "try_on", "风衣", "mirror", true},
		{"daily gif after comma misses on static catalog", staticItems, "请发一张沙发图，要动图", "daily", "", "", false},
	}
	for _, tc := range missCases {
		t.Run(tc.name, func(t *testing.T) {
			tx := NewTransaction()
			eng := fix01bEngine(t, tx, tc.items, LifeConfig{CooldownMinutes: 0})
			if tc.seedTry {
				seedRework6TryOn(t, eng, now)
			}
			before := mustJSON(t, tx.Read())
			res := eng.Evaluate(EvaluateOptions{
				Mode: tc.mode, OutfitHint: tc.outfit, SceneHint: tc.sceneHint,
				UserText: tc.text, RecordSend: true, DeferSend: true, NowDT: &now,
			})
			if res["should_send_image"] != false || res["reason"] != "scene_unavailable" {
				t.Fatalf("explicit gif condition must miss: %+v", res)
			}
			if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" || res["resend"] != false {
				t.Fatalf("gif miss must not select, reserve or prompt: %+v", res)
			}
			if got := mustJSON(t, tx.Read()); got != before {
				t.Fatalf("gif miss mutated state:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}

	t.Run("try-on static original plain resend still returns same original", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, staticItems, LifeConfig{CooldownMinutes: 0})
		original := seedRework6TryOn(t, eng, now)
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror",
			UserText: "请重发刚才那张试穿照片", RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["resend"] != true || res["item_id"] != original["item_id"] || res["media_path"] != original["media_path"] || res["media_type"] != "image" {
			t.Fatalf("plain resend must return same static original: original=%+v res=%+v", original, res)
		}
		if res["prompt_context"] != "" {
			t.Fatalf("plain resend must not inject prompt: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred resend mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	t.Run("daily gif after comma hits only matching gif", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, mixedItems, LifeConfig{CooldownMinutes: 0})
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "请发一张沙发图，要动图", RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["resend"] != false || res["media_type"] != "gif" || res["item_id"] != "sofa_gif" {
			t.Fatalf("daily gif supplement must select matching gif only: %+v", res)
		}
		if res["media_path"] == nil || res["prompt_context"] != "" {
			t.Fatalf("daily gif selection invalid: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred daily gif selection mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	t.Run("daily static supplement after comma keeps static selection", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, mixedItems, LifeConfig{CooldownMinutes: 0})
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "请发一张沙发图，要静态照片", RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["resend"] != false || res["media_type"] != "image" || res["item_id"] == "sofa_gif" || res["item_id"] == "" {
			t.Fatalf("daily static supplement must select static material: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred daily static selection mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})
}

// BUG-04 eighth rework: a bare format supplement never authorizes delivery and type words
// from a reason question, recap or another request never leak into the active request.
func TestFix01BRework8SupplementDoesNotAuthorizeOrLeak(t *testing.T) {
	dir := t.TempDir()
	staticItems := fix01bTestItems(dir)
	mixedItems := append(append([]assets.Asset{}, staticItems...), fix01bRework3GIFItems(dir)...)
	now := fix01bReworkNow()

	noRequestTexts := []string{
		"要动图",
		"格式要 GIF",
		"要静态照片",
		"你刚才为什么重发那张试穿照片？要动图",
		"你刚才为什么重发那张试穿动图？格式要 GIF",
	}
	profiles := []struct {
		name      string
		mode      string
		outfit    string
		sceneHint string
	}{
		{"explicit try_on", "try_on", "风衣", "mirror"},
		{"daily", "daily", "", ""},
		{"omitted mode", "", "", ""},
	}
	for _, text := range noRequestTexts {
		for _, p := range profiles {
			t.Run("no request/"+text+"/"+p.name, func(t *testing.T) {
				tx := NewTransaction()
				eng := fix01bEngine(t, tx, staticItems, LifeConfig{CooldownMinutes: 0})
				seedRework6TryOn(t, eng, now)
				before := mustJSON(t, tx.Read())
				res := eng.Evaluate(EvaluateOptions{
					Mode: p.mode, OutfitHint: p.outfit, SceneHint: p.sceneHint,
					UserText: text, RecordSend: true, DeferSend: true, NowDT: &now,
				})
				if res["should_send_image"] != false || res["reason"] != "no_visual_request" {
					t.Fatalf("format-only or reason follow-up must not authorize delivery: %+v", res)
				}
				if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" || res["resend"] != false {
					t.Fatalf("non-request must not select, reserve or prompt: %+v", res)
				}
				if got := mustJSON(t, tx.Read()); got != before {
					t.Fatalf("non-request mutated state:\nbefore=%s\nafter=%s", before, got)
				}
			})
		}
	}

	currentCases := []string{
		"刚才那张动图挺有意思的，请发张风衣日常照",
		"请发张沙发动图，现在请发张风衣日常照",
		"请发张沙发图，要动图，现在请发张风衣日常照",
	}
	for _, text := range currentCases {
		t.Run("prior format does not leak/"+text, func(t *testing.T) {
			tx := NewTransaction()
			eng := fix01bEngine(t, tx, mixedItems, LifeConfig{CooldownMinutes: 0})
			before := mustJSON(t, tx.Read())
			res := eng.Evaluate(EvaluateOptions{
				Mode: "daily", UserText: text, RecordSend: true, DeferSend: true, NowDT: &now,
			})
			if res["should_send_image"] != true || res["resend"] != false || res["media_type"] != "image" || res["outfit_id"] != "coat" {
				t.Fatalf("current static request must not inherit prior gif format: %+v", res)
			}
			item, _ := res["item_id"].(string)
			if item == "" || item == "sofa_gif" || item == "kitchen_gif" || item == "try_coat" {
				t.Fatalf("current static request selected wrong material: %+v", res)
			}
			if got := mustJSON(t, tx.Read()); got != before {
				t.Fatalf("deferred selection mutated state:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}

	t.Run("bare continuation keeps preceding gif type", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, mixedItems, LifeConfig{CooldownMinutes: 0})
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "请发张沙发动图，再来一张", RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["media_type"] != "gif" || res["item_id"] != "sofa_gif" {
			t.Fatalf("bare continuation should keep gif type: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred continuation mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	intentCases := []struct {
		text string
		want bool
	}{
		{"请发一张风衣试穿图，要动图", true},
		{"请重发刚才那张试穿照，格式要 GIF", true},
		{"请发一张沙发图，要动图", true},
		{"请发张沙发动图，再来一张", true},
		{"要动图", false},
		{"格式要 GIF", false},
		{"你刚才为什么重发那张试穿动图？", false},
		{"你刚才为什么重发那张试穿动图？现在请重发刚才那张试穿照片", false},
		{"你刚才为什么重发那张试穿动图？现在请发张风衣日常照", false},
		{"请发张沙发动图，现在请发张风衣日常照", false},
		{"请发张沙发图，要动图，现在请发张风衣日常照", false},
	}
	for _, tc := range intentCases {
		t.Run("intent/"+tc.text, func(t *testing.T) {
			if got := ParseLifeIntent(tc.text).PreferGIF; got != tc.want {
				t.Fatalf("PreferGIF=%v want %v for %q", got, tc.want, tc.text)
			}
		})
	}
}
