package state

import (
	"testing"
	"time"
)

func seedRework6TryOn(t *testing.T, eng *LifeEngine, now time.Time) map[string]any {
	t.Helper()
	original := eng.Evaluate(EvaluateOptions{
		Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror", UserText: "试穿一下风衣",
		RecordSend: true, DeferSend: true, NowDT: &now,
	})
	if original["should_send_image"] != true || original["item_id"] != "try_coat" || original["media_type"] != "image" {
		t.Fatalf("need static try-on preview: %+v", original)
	}
	confirmRework5TryOn(t, eng, original, now)
	return original
}

// BUG-04 sixth rework: a follow-up asking why a resend happened must not authorize a
// resend itself, for explicit try_on and omitted mode alike.
func TestFix01BRework6ReasonQuestionDoesNotReserve(t *testing.T) {
	items := fix01bTestItems(t.TempDir())
	now := fix01bReworkNow()

	questions := []string{
		"你刚才为什么重发那张试穿照片？",
		"刚才重新发那张试穿照是因为什么？",
		"你刚才为啥重发那张试穿照片？",
		"那张试穿照片为什么重发？",
		"能问一下你刚才为什么重发那张试穿照吗？",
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

// BUG-04/BUG-05 sixth rework: independent resend instructions in this turn keep working,
// later clauses decide resend vs fresh daily request, and a static original cannot satisfy
// a try-on GIF resend.
func TestFix01BRework6ResendDirectiveClause(t *testing.T) {
	items := fix01bTestItems(t.TempDir())
	now := fix01bReworkNow()

	resendCases := []string{
		"请重发刚才那张试穿照片",
		"能重发刚才那张试穿照片吗？",
		"你刚才为什么重发那张试穿照片？现在请重发刚才那张试穿照片",
	}
	for _, text := range resendCases {
		t.Run("resend/"+text, func(t *testing.T) {
			tx := NewTransaction()
			eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
			original := seedRework6TryOn(t, eng, now)
			before := mustJSON(t, tx.Read())
			res := eng.Evaluate(EvaluateOptions{
				Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror",
				UserText: text, RecordSend: true, DeferSend: true, NowDT: &now,
			})
			if res["should_send_image"] != true || res["resend"] != true {
				t.Fatalf("explicit resend must hit: %+v", res)
			}
			if res["item_id"] != original["item_id"] || res["media_type"] != original["media_type"] || res["media_path"] != original["media_path"] {
				t.Fatalf("resend must return same original: original=%+v resend=%+v", original, res)
			}
			if res["prompt_context"] != "" {
				t.Fatalf("resend must not inject prompt: %+v", res)
			}
			if got := mustJSON(t, tx.Read()); got != before {
				t.Fatalf("deferred resend mutated state:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}

	t.Run("reason then fresh daily coat request", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
		original := seedRework6TryOn(t, eng, now)
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "你刚才为什么重发那张试穿照片？现在请发张风衣日常照",
			RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["resend"] != false || res["mode"] != "daily" {
			t.Fatalf("fresh daily request must select daily photo: %+v", res)
		}
		if res["outfit_id"] != "coat" || res["item_id"] == "" || res["item_id"] == "try_coat" || res["scene_tag"] == "mirror" {
			t.Fatalf("fresh daily request must reserve matching daily photo, not try-on original: original=%+v res=%+v", original, res)
		}
		if res["media_path"] == original["media_path"] {
			t.Fatalf("daily request reused try-on original: %+v", res)
		}
		if res["prompt_context"] != "" {
			t.Fatalf("daily request must not inject prompt: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred daily request mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	gifResend := []struct {
		name string
		mode string
	}{
		{"explicit try_on", "try_on"},
		{"omitted mode", ""},
	}
	for _, tc := range gifResend {
		t.Run("static original gif resend/"+tc.name, func(t *testing.T) {
			tx := NewTransaction()
			eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
			seedRework6TryOn(t, eng, now)
			before := mustJSON(t, tx.Read())
			res := eng.Evaluate(EvaluateOptions{
				Mode: tc.mode, OutfitHint: "风衣", SceneHint: "mirror",
				UserText: "重发刚才那张试穿动图", RecordSend: true, DeferSend: true, NowDT: &now,
			})
			if res["should_send_image"] != false || res["reason"] != "scene_unavailable" {
				t.Fatalf("try-on gif resend must miss: %+v", res)
			}
			if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" {
				t.Fatalf("try-on gif resend miss must not select or prompt: %+v", res)
			}
			if got := mustJSON(t, tx.Read()); got != before {
				t.Fatalf("try-on gif resend miss mutated state:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}
}