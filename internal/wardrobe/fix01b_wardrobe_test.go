package wardrobe

import (
	"math/rand"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife/internal/assets"
)

func fix01bWardrobeItems() []assets.Asset {
	return []assets.Asset{
		{ID: "try_coat", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "day", Outfit: "coat", OutfitName: "卡其风衣", SceneTag: "mirror", Mode: "try_on", OutfitType: "try_on_only", Occasion: "outing", AbsPath: "/tmp/try_coat.png"},
		{ID: "try_pajama", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "late_night", Outfit: "home_pajama", OutfitName: "软糯睡衣", SceneTag: "mirror", Mode: "try_on", OutfitType: "try_on_only", Occasion: "lounge", AbsPath: "/tmp/try_pajama.png"},
	}
}

// BUG-07: wardrobe reports material coverage, not character ability/willingness.
func TestFix01BBug07WardrobeReportsMaterialCoverageOnly(t *testing.T) {
	state := map[string]any{}
	items := fix01bWardrobeItems()
	before := len(state)
	res := Evaluate(state, items, "", "wardrobe", "", "看看衣橱", 1000, EvalConfig{TryOnLimit: 3, TryOnMinutes: 120, DefaultCharacterID: "dafeyu"}, false, false, "", "", "dafeyu", rand.New(rand.NewSource(1)))
	if res["should_send_image"] != false {
		t.Fatalf("wardrobe query must not send image: %+v", res)
	}
	if res["prompt_context"] != "" {
		t.Fatalf("wardrobe query must not inject persona prompt: %+v", res)
	}
	raw, _ := res["outfits"]
	outfits, ok := raw.([]map[string]any)
	if !ok || len(outfits) != 2 {
		t.Fatalf("expected material coverage list for 2 preview outfits, got %#v", raw)
	}
	for _, o := range outfits {
		if _, has := o["can_wear"]; has {
			t.Fatalf("wardrobe must not equate material coverage with character ability (can_wear): %#v", o)
		}
		if _, has := o["daily_photos"]; !has {
			t.Fatalf("wardrobe option must truthfully expose daily material coverage: %#v", o)
		}
		if _, has := o["try_on_photos"]; !has {
			t.Fatalf("wardrobe option must truthfully expose try_on material coverage: %#v", o)
		}
	}
	if msg, _ := res["message"].(string); strings.Contains(msg, "不能穿") || strings.Contains(msg, "不愿") || strings.Contains(msg, "不想穿") {
		t.Fatalf("wardrobe must not infer character willingness: %q", msg)
	}
	if len(state) != before {
		t.Fatalf("wardrobe query must not mutate state: %+v", state)
	}
}

// BUG-08: repeated try-on keeps count/history/limit but never derives emotion.
func TestFix01BBug08TryOnLimitNoEmotionInference(t *testing.T) {
	items := fix01bWardrobeItems()
	state := map[string]any{"fittings": []any{
		map[string]any{"outfit": "coat", "ts": 1000.0, "path": "/tmp/try_coat.png"},
		map[string]any{"outfit": "home_pajama", "ts": 1060.0, "path": "/tmp/try_pajama.png"},
	}}
	before := len(state["fittings"].([]any))
	res := Evaluate(state, items, "", "try_on", "", "再试穿一下", 1200, EvalConfig{TryOnLimit: 2, TryOnMinutes: 120, DefaultCharacterID: "dafeyu"}, true, false, "", "", "dafeyu", rand.New(rand.NewSource(1)))
	if res["should_send_image"] != false || res["reason"] != "limit_reached" {
		t.Fatalf("expected try-on limit reached: %+v", res)
	}
	if res["prompt_context"] != "" {
		t.Fatalf("try-on limit must not inject mood/refusal prompt: %+v", res)
	}
	if _, has := res["fatigue_level"]; has {
		t.Fatalf("try-on count must not derive fatigue/emotion: %+v", res)
	}
	if res["attempt_count"] != 2 || res["remaining"] != 0 || res["limit_reached"] != true {
		t.Fatalf("try-on must keep count/history/limit facts: %+v", res)
	}
	if got := len(state["fittings"].([]any)); got != before {
		t.Fatalf("state history length changed: %d -> %d", before, got)
	}
	msg, _ := res["message"].(string)
	for _, bad := range []string{"疲惫", "厌烦", "拒绝", "不想", "累", "情绪"} {
		if strings.Contains(msg, bad) {
			t.Fatalf("try-on limit message must not infer emotion/willingness: %q", msg)
		}
	}

	// A normal try-on preview must likewise carry no persona/mood prompt or fatigue field.
	fresh := map[string]any{}
	ok := Evaluate(fresh, items, "", "try_on", "风衣", "试穿一下风衣", 1200, EvalConfig{TryOnLimit: 3, TryOnMinutes: 120, DefaultCharacterID: "dafeyu"}, true, false, "", "", "dafeyu", rand.New(rand.NewSource(1)))
	if ok["should_send_image"] != true || ok["mode"] != "try_on" {
		t.Fatalf("try-on preview should still work: %+v", ok)
	}
	if ok["prompt_context"] != "" {
		t.Fatalf("try-on preview must not inject persona prompt: %+v", ok)
	}
	if _, has := ok["fatigue_level"]; has {
		t.Fatalf("try-on preview must not expose fatigue level: %+v", ok)
	}
}