package wardrobe

import (
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/frameless-lab/tokilife/internal/assets"
)

type triggerCasesFixture struct {
	FallbackShouldTrigger    []string `json:"fallback_should_trigger"`
	FallbackShouldNotTrigger []string `json:"fallback_should_not_trigger"`
	WardrobeTryOnTrigger     []string `json:"wardrobe_try_on_trigger"`
	WardrobeNotTryOn         []string `json:"wardrobe_not_try_on"`
}

func TestTriggerCasesFixture(t *testing.T) {
	fixturePath := filepath.Join("..", "..", "tests", "fixtures", "trigger_cases.json")
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read trigger_cases.json: %v", err)
	}
	var fx triggerCasesFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("unmarshal trigger_cases.json: %v", err)
	}
	for _, text := range fx.WardrobeTryOnTrigger {
		if got := Detect(text); got != "try_on" {
			t.Errorf("Detect(%q) = %q, want try_on", text, got)
		}
	}
	for _, text := range fx.WardrobeNotTryOn {
		if got := Detect(text); got == "try_on" {
			t.Errorf("Detect(%q) = try_on, want non-try_on", text)
		}
	}
}

func makeWardrobeFixtureItems() []assets.Asset {
	return []assets.Asset{
		{
			ID: "d_coat", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "day",
			Outfit: "coat", OutfitName: "卡其风衣", SceneTag: "sofa", Activity: "沙发休息",
			Mode: "daily", OutfitType: "daily", Occasion: "outing", AbsPath: "/a/d_coat.png",
		},
		{
			ID: "t_coat", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "day",
			Outfit: "coat", OutfitName: "卡其风衣", SceneTag: "mirror", Activity: "试穿风衣",
			Mode: "try_on", OutfitType: "try_on_only", Occasion: "outing", AbsPath: "/a/t_coat.png",
		},
		{
			ID: "t_pajama", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "day",
			Outfit: "pajama", OutfitName: "软糯睡衣", SceneTag: "mirror", Activity: "试穿睡衣",
			Mode: "try_on", OutfitType: "try_on_only", Occasion: "lounge", AbsPath: "/a/t_pajama.png",
		},
		{
			ID: "t_casual", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "day",
			Outfit: "casual", OutfitName: "针织日常", SceneTag: "mirror", Activity: "试穿日常装",
			Mode: "try_on", OutfitType: "try_on_only", Occasion: "casual", AbsPath: "/a/t_casual.png",
		},
	}
}

func TestOccasionFilteringExclusionsAndUnknownGarment(t *testing.T) {
	items := makeWardrobeFixtureItems()
	cfg := EvalConfig{TryOnMinutes: 120, TryOnLimit: 3, DefaultCharacterID: "dafeyu"}
	rng := rand.New(rand.NewSource(42))

	// 1. Positive outing occasion
	st := map[string]any{"daily_outfit": "coat", "current_room": "home"}
	res := Evaluate(st, items, "day", "try_on", "", "试穿一件出门的衣服", 1000, cfg, true, false, "", "", "dafeyu", rng)
	if res["should_send_image"] != true || res["outfit_id"] != "coat" {
		t.Fatalf("expected outing coat, got %+v", res)
	}

	// 2. Negative exclusion ("不要睡衣") must never pick pajama
	for i := 0; i < 10; i++ {
		st2 := map[string]any{"daily_outfit": "coat", "current_room": "home"}
		res2 := Evaluate(st2, items, "day", "try_on", "", "换一件看看，不要睡衣", 1000, cfg, true, false, "", "", "dafeyu", rng)
		if res2["should_send_image"] != true || res2["outfit_id"] == "pajama" {
			t.Fatalf("exclusion failed on iter %d: %+v", i, res2)
		}
	}

	// 3. Unknown specific garment ("试穿旗袍") must return outfit_unavailable
	st3 := map[string]any{"daily_outfit": "coat", "current_room": "home"}
	res3 := Evaluate(st3, items, "day", "try_on", "", "试穿一下旗袍", 1000, cfg, true, false, "", "", "dafeyu", rng)
	if res3["should_send_image"] != false || res3["reason"] != "outfit_unavailable" {
		t.Fatalf("expected outfit_unavailable for unknown garment, got %+v", res3)
	}
}

func TestTryOnLimitAndNoFatigueInference(t *testing.T) {
	items := makeWardrobeFixtureItems()
	cfg := EvalConfig{TryOnMinutes: 120, TryOnLimit: 3, DefaultCharacterID: "dafeyu"}
	rng := rand.New(rand.NewSource(7))
	st := map[string]any{}

	for attempt := 1; attempt <= 3; attempt++ {
		now := float64(1000 + attempt*60)
		res := Evaluate(st, items, "day", "try_on", "", "换一件看看", now, cfg, true, false, "", "", "dafeyu", rng)
		if res["should_send_image"] != true {
			t.Fatalf("attempt %d should send image: %+v", attempt, res)
		}
		if _, exists := res["fatigue_level"]; exists {
			t.Fatalf("attempt %d must not expose fatigue_level (no emotion inference): %+v", attempt, res)
		}
		if res["prompt_context"] != "" {
			t.Fatalf("attempt %d must not inject persona prompt: %+v", attempt, res)
		}
		RecordPreview(st, now, res["outfit_id"].(string), res["media_path"].(string), 120*60)
	}

	// 4th attempt must be rejected with limit_reached and retry_after_seconds > 0
	res4 := Evaluate(st, items, "day", "try_on", "", "换一件看看", 1300, cfg, true, false, "", "", "dafeyu", rng)
	if res4["should_send_image"] != false || res4["reason"] != "limit_reached" || res4["limit_reached"] != true {
		t.Fatalf("expected 4th try_on to hit limit_reached, got %+v", res4)
	}
	if _, exists := res4["fatigue_level"]; exists {
		t.Fatalf("limit result must not expose fatigue_level: %+v", res4)
	}
	if retry, ok := res4["retry_after_seconds"].(int); !ok || retry <= 0 {
		t.Fatalf("expected positive retry_after_seconds, got %v", res4["retry_after_seconds"])
	}
}
