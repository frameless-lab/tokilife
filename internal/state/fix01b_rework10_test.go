package state

import (
	"testing"

	"github.com/frameless-lab/tokilife/internal/assets"
)

// BUG-04/BUG-05 tenth rework: a polite bare continuation such as "麻烦再来一张"
// carries no new material condition and keeps the preceding request's GIF type.
func TestFix01BRework10PoliteContinuation(t *testing.T) {
	dir := t.TempDir()
	staticItems := fix01bTestItems(dir)
	mixedItems := append(append([]assets.Asset{}, staticItems...), fix01bRework3GIFItems(dir)...)
	now := fix01bReworkNow()

	t.Run("polite continuation keeps gif and reserves only matching gif", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, mixedItems, LifeConfig{CooldownMinutes: 0})
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "请发张沙发动图，麻烦再来一张", RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["resend"] != false || res["media_type"] != "gif" || res["item_id"] != "sofa_gif" {
			t.Fatalf("polite continuation must reserve matching gif only: %+v", res)
		}
		if res["media_path"] == nil || res["prompt_context"] != "" {
			t.Fatalf("polite continuation selection invalid: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred polite continuation mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	t.Run("polite continuation misses on static catalog", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, staticItems, LifeConfig{CooldownMinutes: 0})
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "请发张沙发动图，麻烦再来一张", RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != false || res["reason"] != "scene_unavailable" {
			t.Fatalf("polite continuation must miss on static catalog: %+v", res)
		}
		if res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" || res["resend"] != false {
			t.Fatalf("polite continuation miss must not select, reserve or prompt: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("polite continuation miss mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	for name, items := range map[string][]assets.Asset{"mixed": mixedItems, "static": staticItems} {
		t.Run("plain continuation control/"+name, func(t *testing.T) {
			tx := NewTransaction()
			eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
			before := mustJSON(t, tx.Read())
			res := eng.Evaluate(EvaluateOptions{
				Mode: "daily", UserText: "请发张沙发动图，再来一张", RecordSend: true, DeferSend: true, NowDT: &now,
			})
			if name == "mixed" {
				if res["should_send_image"] != true || res["resend"] != false || res["media_type"] != "gif" || res["item_id"] != "sofa_gif" || res["media_path"] == nil || res["prompt_context"] != "" {
					t.Fatalf("plain continuation must reserve matching gif only: %+v", res)
				}
			} else {
				if res["should_send_image"] != false || res["reason"] != "scene_unavailable" || res["item_id"] != "" || res["media_path"] != nil || res["prompt_context"] != "" || res["resend"] != false {
					t.Fatalf("plain continuation must miss on static catalog: %+v", res)
				}
			}
			if got := mustJSON(t, tx.Read()); got != before {
				t.Fatalf("deferred plain continuation mutated state:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}

	t.Run("polite continuation with new material condition does not inherit gif", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, staticItems, LifeConfig{CooldownMinutes: 0})
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "daily", UserText: "请发张沙发动图，麻烦再发一张风衣日常照", RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["resend"] != false || res["media_type"] != "image" || res["outfit_id"] != "coat" {
			t.Fatalf("polite new material request must match its own condition: %+v", res)
		}
		if res["item_id"] == "" || res["item_id"] == "sofa_gif" || res["item_id"] == "try_coat" || res["media_path"] == nil || res["prompt_context"] != "" {
			t.Fatalf("polite new material request selection invalid: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred changed request mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	intentCases := []struct {
		text string
		want bool
	}{
		{"请发张沙发动图，麻烦再来一张", true},
		{"请发张沙发动图，再来一张", true},
		{"请发张沙发动图。我改主意了，麻烦再来一张", true},
		{"请发张沙发动图，麻烦再发一张风衣日常照", false},
	}
	for _, tc := range intentCases {
		t.Run("intent/"+tc.text, func(t *testing.T) {
			if got := ParseLifeIntent(tc.text).PreferGIF; got != tc.want {
				t.Fatalf("PreferGIF=%v want %v for %q", got, tc.want, tc.text)
			}
		})
	}
}
