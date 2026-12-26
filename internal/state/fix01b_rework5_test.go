package state

import (
	"math/rand"
	"testing"
	"time"
)

func confirmRework5TryOn(t *testing.T, eng *LifeEngine, res map[string]any, now time.Time) {
	t.Helper()
	path, _ := res["media_path"].(string)
	if path == "" {
		t.Fatalf("missing media_path in result: %+v", res)
	}
	eng.ConfirmDelivery(ConfirmDeliveryOptions{
		MediaPath:  path,
		SceneTag:   toString(res["scene_tag"]),
		SelectedAt: float64(now.UnixNano()) / 1e9,
		Mode:       "try_on",
		Outfit:     toString(res["outfit_id"]),
		NowDT:      &now,
	})
}

// BUG-04 fifth rework: a prior echo question or reason question is not a request, but an
// independent request clause in the same sentence is still honored with its visual condition.
func TestFix01BRework5PriorQuestionVersusFreshRequest(t *testing.T) {
	items := fix01bTestItems(t.TempDir())
	now := fix01bReworkNow()

	cases := []struct {
		name       string
		text       string
		wantSend   bool
		wantReason string
		wantOutfit string
	}{
		{"echo question then request", "你刚才说要发张照片吗？现在请发张风衣照", true, "", "coat"},
		{"echo question only", "你刚才说要发张照片吗？", false, "no_visual_request", ""},
		{"echo question then pajama request", "你刚才说要发张照片吗？现在请发张睡衣照", true, "", "home_pajama"},
		{"reason question only", "可以问一下你刚才发给我一张照片的原因吗？", false, "no_visual_request", ""},
		{"reason question then request", "可以问一下你刚才发给我一张照片的原因吗？现在请发张风衣照", true, "", "coat"},
		{"why question only", "你刚才为什么发给我一张照片？", false, "no_visual_request", ""},
		{"recall comment", "你刚才发给我一张照片，真好看", false, "no_visual_request", ""},
		{"recall comment then request", "你刚才发给我一张照片，真好看，再发张风衣照", true, "", "coat"},
		{"pure recall", "你刚才发给我一张照片", false, "no_visual_request", ""},
		{"recall confirm", "你刚才发给我一张照片，对吗？", false, "no_visual_request", ""},
		{"deny request", "我没叫你发张照片", false, "no_visual_request", ""},
		{"inventory only", "有没有照片？", false, "photo_inquiry", ""},
		{"inventory then request", "有没有照片？有的话发一张给我", true, "", ""},
		{"polite request", "请你发给我一张照片", true, "", ""},
		{"polite request variant", "麻烦你发给我一张照片", true, "", ""},
		{"polite capability question", "你可以发给我一张照片吗？", true, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx := NewTransaction()
			before := mustJSON(t, tx.Read())
			eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
			res := eng.Evaluate(EvaluateOptions{Mode: "daily", UserText: tc.text, RecordSend: true, DeferSend: true, NowDT: &now})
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
			if got := mustJSON(t, tx.Read()); got != before {
				t.Fatalf("evaluation mutated state:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}
}

// BUG-05 fifth rework: resending a confirmed try-on photo with an explicit GIF condition
// must miss; an unspecified resend still returns the same original. Daily resend applies the
// same media-type check to the original asset.
func TestFix01BRework5ResendOriginalMediaType(t *testing.T) {
	items := fix01bTestItems(t.TempDir())
	now := fix01bReworkNow()

	t.Run("try-on gif resend misses", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
		original := eng.Evaluate(EvaluateOptions{
			Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror", UserText: "试穿一下风衣",
			RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if original["should_send_image"] != true || original["item_id"] != "try_coat" || original["media_type"] != "image" {
			t.Fatalf("need static preview: %+v", original)
		}
		confirmRework5TryOn(t, eng, original, now)
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror", UserText: "重发刚才那张试穿动图",
			RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != false || res["reason"] != "scene_unavailable" {
			t.Fatalf("try-on gif resend must miss: %+v", res)
		}
		if res["item_id"] != "" || res["media_path"] != nil || res["delivery_id"] != nil || res["prompt_context"] != "" {
			t.Fatalf("miss must not select, reserve or prompt: %+v", res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("miss mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	t.Run("try-on photo resend returns same original", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
		original := eng.Evaluate(EvaluateOptions{
			Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror", UserText: "试穿一下风衣",
			RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if original["should_send_image"] != true || original["item_id"] != "try_coat" {
			t.Fatalf("need static preview: %+v", original)
		}
		confirmRework5TryOn(t, eng, original, now)
		before := mustJSON(t, tx.Read())
		res := eng.Evaluate(EvaluateOptions{
			Mode: "try_on", OutfitHint: "风衣", SceneHint: "mirror", UserText: "重发刚才那张试穿照片",
			RecordSend: true, DeferSend: true, NowDT: &now,
		})
		if res["should_send_image"] != true || res["resend"] != true || res["item_id"] != "try_coat" || res["media_path"] != original["media_path"] {
			t.Fatalf("resend should return same original: original=%+v resend=%+v", original, res)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred resend mutated state:\nbefore=%s\nafter=%s", before, got)
		}
	})

	t.Run("daily gif resend mismatch misses and photo resend works", func(t *testing.T) {
		tx := NewTransaction()
		eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
		eng.RNG = rand.New(rand.NewSource(11))
		original := eng.Evaluate(EvaluateOptions{Mode: "scene", SceneHint: "sofa", UserText: "发张沙发照片", RecordSend: true, DeferSend: true, NowDT: &now})
		if original["should_send_image"] != true || original["media_type"] != "image" {
			t.Fatalf("need static daily photo: %+v", original)
		}
		confirmFix01bPhoto(t, eng, original, now)
		before := mustJSON(t, tx.Read())
		miss := eng.Evaluate(EvaluateOptions{UserText: "重发刚才那张动图", RecordSend: true, DeferSend: true, NowDT: &now})
		if miss["should_send_image"] != false || miss["reason"] != "scene_unavailable" || miss["item_id"] != "" || miss["media_path"] != nil {
			t.Fatalf("daily gif resend mismatch must miss: %+v", miss)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("daily resend miss mutated state: %s -> %s", before, got)
		}
		ok := eng.Evaluate(EvaluateOptions{UserText: "重发刚才那张静态照片", RecordSend: true, DeferSend: true, NowDT: &now})
		if ok["should_send_image"] != true || ok["resend"] != true || ok["item_id"] != original["item_id"] || ok["media_path"] != original["media_path"] {
			t.Fatalf("daily static resend should return same original: original=%+v resend=%+v", original, ok)
		}
		if got := mustJSON(t, tx.Read()); got != before {
			t.Fatalf("deferred daily resend mutated state: %s -> %s", before, got)
		}
	})
}
