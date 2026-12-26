package wardrobe

import (
	"math/rand"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife/internal/assets"
)

func fix01bReworkWardrobeItems() []assets.Asset {
	return []assets.Asset{
		{ID: "coat_daily_1", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "day", Outfit: "coat", OutfitName: "卡其风衣", SceneTag: "sofa", Mode: "daily", OutfitType: "daily", Occasion: "outing", AbsPath: "/tmp/coat_daily_1.png"},
		{ID: "coat_daily_2", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "evening", Outfit: "coat", OutfitName: "卡其风衣", SceneTag: "desk", Mode: "daily", OutfitType: "daily", Occasion: "outing", AbsPath: "/tmp/coat_daily_2.png"},
		{ID: "pajama_daily", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "late_night", Outfit: "home_pajama", OutfitName: "软糯睡衣", SceneTag: "bed", Mode: "daily", OutfitType: "daily", Occasion: "lounge", AbsPath: "/tmp/pajama_daily.png"},
		{ID: "try_coat_1", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "day", Outfit: "coat", OutfitName: "卡其风衣", SceneTag: "mirror", Mode: "try_on", OutfitType: "try_on_only", Occasion: "outing", AbsPath: "/tmp/try_coat_1.png"},
		{ID: "try_coat_2", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "day", Outfit: "coat", OutfitName: "卡其风衣", SceneTag: "mirror", Mode: "try_on", OutfitType: "try_on_only", Occasion: "outing", AbsPath: "/tmp/try_coat_2.png"},
		{ID: "try_casual_1", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "day", Outfit: "casual", OutfitName: "轻便日常", SceneTag: "mirror", Mode: "try_on", OutfitType: "try_on_only", Occasion: "casual", AbsPath: "/tmp/try_casual_1.png"},
	}
}

// BUG-07: material_coverage counts photos (not outfits with daily) and distinct
// outfits with try-on previews across mixed catalogs.
func TestFix01BRework1WardrobeCoverageCountsMixedCatalog(t *testing.T) {
	items := fix01bReworkWardrobeItems()
	state := map[string]any{}
	res := Evaluate(state, items, "", "wardrobe", "", "看看衣橱", 1000,
		EvalConfig{TryOnLimit: 3, TryOnMinutes: 120, DefaultCharacterID: "dafeyu"},
		false, false, "", "", "dafeyu", rand.New(rand.NewSource(1)))
	if res["should_send_image"] != false || res["prompt_context"] != "" {
		t.Fatalf("wardrobe must remain fact-only: %+v", res)
	}
	coverage, ok := res["material_coverage"].(map[string]any)
	if !ok {
		t.Fatalf("missing material_coverage: %+v", res)
	}
	if coverage["daily_photos"] != 3 || coverage["try_on_outfits"] != 2 {
		t.Fatalf("coverage=%+v want daily_photos=3 try_on_outfits=2", coverage)
	}
	outfits, ok := res["outfits"].([]map[string]any)
	if !ok || len(outfits) != 3 {
		t.Fatalf("expected 3 catalog outfits, got %#v", res["outfits"])
	}
	byID := map[string]map[string]any{}
	for _, o := range outfits {
		byID[o["id"].(string)] = o
		if _, has := o["can_wear"]; has {
			t.Fatalf("wardrobe must not infer character ability: %+v", o)
		}
	}
	if byID["coat"]["daily_photos"] != 2 || byID["coat"]["try_on_photos"] != 2 {
		t.Fatalf("coat mixed coverage wrong: %+v", byID["coat"])
	}
	if byID["home_pajama"]["daily_photos"] != 1 || byID["home_pajama"]["try_on_photos"] != 0 || byID["home_pajama"]["has_daily"] != true {
		t.Fatalf("daily-only outfit wrong: %+v", byID["home_pajama"])
	}
	if byID["casual"]["daily_photos"] != 0 || byID["casual"]["try_on_photos"] != 1 || byID["casual"]["has_daily"] != false {
		t.Fatalf("try-on-only outfit wrong: %+v", byID["casual"])
	}
	wearable, _ := res["wearable"].(map[string]string)
	if len(wearable) != 2 {
		t.Fatalf("wearable should list only outfits with daily material: %#v", res["wearable"])
	}
	if _, ok := wearable["casual"]; ok {
		t.Fatalf("try-on-only outfit must not appear as daily material coverage: %#v", wearable)
	}
	if msg, _ := res["message"].(string); strings.Contains(msg, "不能穿") || strings.Contains(msg, "不愿") || strings.Contains(msg, "情绪") {
		t.Fatalf("wardrobe message must not infer willingness/emotion: %q", msg)
	}
	if len(state) != 0 {
		t.Fatalf("wardrobe query must not mutate state: %+v", state)
	}
}

// BUG-05: try-on scene conditions are strict and mirror previews remain selectable.
func TestFix01BRework1TryOnSceneStrictAndMirrorPreview(t *testing.T) {
	items := fix01bReworkWardrobeItems()
	cfg := EvalConfig{TryOnLimit: 3, TryOnMinutes: 120, DefaultCharacterID: "dafeyu"}

	kitchen := Evaluate(map[string]any{}, items, "", "try_on", "coat", "在厨房试穿风衣", 1000, cfg, true, false, "", "kitchen", "dafeyu", rand.New(rand.NewSource(1)))
	if kitchen["should_send_image"] != false || kitchen["reason"] != "scene_unavailable" {
		t.Fatalf("try-on kitchen mismatch must miss: %+v", kitchen)
	}
	if kitchen["prompt_context"] != "" {
		t.Fatalf("try-on miss must not inject prompt: %+v", kitchen)
	}
	openKitchen := Evaluate(map[string]any{}, items, "", "try_on", "", "在厨房试穿", 1000, cfg, true, false, "", "kitchen", "dafeyu", rand.New(rand.NewSource(1)))
	if openKitchen["should_send_image"] != false || openKitchen["reason"] != "scene_unavailable" {
		t.Fatalf("open try-on kitchen mismatch must miss: %+v", openKitchen)
	}
	mirror := Evaluate(map[string]any{}, items, "", "try_on", "coat", "对镜试穿风衣", 1000, cfg, true, false, "", "mirror", "dafeyu", rand.New(rand.NewSource(1)))
	if mirror["should_send_image"] != true || mirror["outfit_id"] != "coat" || mirror["scene_tag"] != "mirror" {
		t.Fatalf("mirror try-on should hit coat preview: %+v", mirror)
	}
	if mirror["prompt_context"] != "" {
		t.Fatalf("try-on preview must not inject prompt: %+v", mirror)
	}
	wrongOutfit := Evaluate(map[string]any{}, items[:4], "", "try_on", "home_pajama", "试穿睡衣", 1000, cfg, true, false, "", "mirror", "dafeyu", rand.New(rand.NewSource(1)))
	if wrongOutfit["should_send_image"] != false || wrongOutfit["reason"] != "outfit_unavailable" {
		t.Fatalf("missing preview outfit must miss: %+v", wrongOutfit)
	}
}
