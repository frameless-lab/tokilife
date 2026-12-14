package state

import (
	"encoding/json"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/assets"
	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/wardrobe"
)

type triggerCasesFixture struct {
	FallbackShouldTrigger    []string `json:"fallback_should_trigger"`
	FallbackShouldNotTrigger []string `json:"fallback_should_not_trigger"`
}

func TestTriggerCasesFallback(t *testing.T) {
	fixturePath := filepath.Join("..", "..", "tests", "fixtures", "trigger_cases.json")
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read trigger_cases.json: %v", err)
	}
	var fx triggerCasesFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// Matches DSH plugin's fallback detection + Core intent detection.
	nowOutfitRe := regexp.MustCompile(`(?:现在|此刻|今天)穿(?:的|着)?什么`)
	shouldTrigger := func(text string) bool {
		if IsExplicitLifeQuery(text) || IsOutfitChangeQuery(text) || wardrobe.Detect(text) != "daily" {
			return true
		}
		return nowOutfitRe.MatchString(text)
	}
	for _, s := range fx.FallbackShouldTrigger {
		if !shouldTrigger(s) {
			t.Errorf("expected fallback_should_trigger to trigger for %q", s)
		}
	}
	for _, s := range fx.FallbackShouldNotTrigger {
		if shouldTrigger(s) {
			t.Errorf("expected fallback_should_not_trigger NOT to trigger for %q", s)
		}
	}
}

func TestZeroCrossCharacterFallbackAndSceneHintQuota(t *testing.T) {
	allItems := []assets.Asset{
		{
			ID: "a_sofa", CharacterID: "char_a", MediaType: "image", Room: "home", TimeSlot: "day",
			Outfit: "coat", SceneTag: "sofa", Activity: "沙发看书", Mode: "daily", OutfitType: "daily", AbsPath: "/a/sofa.png",
		},
		{
			ID: "a_kitchen", CharacterID: "char_a", MediaType: "image", Room: "home", TimeSlot: "day",
			Outfit: "coat", SceneTag: "kitchen", Activity: "厨房冲咖啡", Mode: "daily", OutfitType: "daily", AbsPath: "/a/kitchen.png",
		},
		{
			ID: "a_desk", CharacterID: "char_a", MediaType: "image", Room: "home", TimeSlot: "day",
			Outfit: "coat", SceneTag: "desk", Activity: "书桌写字", Mode: "daily", OutfitType: "daily", AbsPath: "/a/desk.png",
		},
	}

	// 1. Character B has zero assets -> must NEVER fall back to char_a.
	txB := NewTransaction()
	engB, err := NewLifeEngine(LifeConfig{
		CharacterID:        "char_b",
		DefaultCharacterID: "char_a",
		Timezone:           "Asia/Shanghai",
		PhotoLimit:         2,
		StickyTTLSeconds:   35 * 60,
	}, txB, func() []assets.Asset { return allItems })
	if err != nil {
		t.Fatal(err)
	}
	dayTime := time.Date(2026, 12, 13, 14, 0, 0, 0, engB.TZ)
	resB := engB.Evaluate(EvaluateOptions{
		UserText:   "在干嘛呢",
		RecordSend: true,
		NowDT:      &dayTime,
	})
	if resB["ok"] != false || resB["should_send_image"] != false {
		t.Fatalf("expected char_b with no assets to return ok=false (zero cross-character fallback), got %+v", resB)
	}

	// 2. Character A: photo_limit=2 in 35-min window; switching scenes via scene_hint must NOT reset quota.
	txA := NewTransaction()
	engA, err := NewLifeEngine(LifeConfig{
		CharacterID:        "char_a",
		DefaultCharacterID: "char_a",
		Timezone:           "Asia/Shanghai",
		PhotoLimit:         2,
		StickyTTLSeconds:   35 * 60,
		CooldownMinutes:    0,
	}, txA, func() []assets.Asset { return allItems })
	if err != nil {
		t.Fatal(err)
	}
	engA.RNG = rand.New(rand.NewSource(1))

	t1 := time.Date(2026, 12, 13, 14, 0, 0, 0, engA.TZ)
	r1 := engA.Evaluate(EvaluateOptions{UserText: "看看你", SceneHint: "sofa", RecordSend: true, NowDT: &t1})
	if r1["should_send_image"] != true || r1["scene_tag"] != "sofa" {
		t.Fatalf("shot 1 failed: %+v", r1)
	}

	t2 := t1.Add(5 * time.Minute)
	r2 := engA.Evaluate(EvaluateOptions{UserText: "看看你", SceneHint: "kitchen", RecordSend: true, NowDT: &t2})
	if r2["should_send_image"] != true || r2["scene_tag"] != "kitchen" {
		t.Fatalf("shot 2 failed: %+v", r2)
	}

	// 3rd shot in same 35-min window with a new scene_hint ("desk") must hit photo_limit!
	t3 := t1.Add(10 * time.Minute)
	r3 := engA.Evaluate(EvaluateOptions{UserText: "看看你", SceneHint: "desk", RecordSend: true, NowDT: &t3})
	if r3["should_send_image"] != false || r3["reason"] != "photo_limit" {
		t.Fatalf("expected 3rd scene_hint switch in same 35m window to hit photo_limit, got %+v", r3)
	}
}

func TestWriterLockAndStorageIsolation(t *testing.T) {
	root := t.TempDir()
	assetsDir := filepath.Join(root, "assets")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.ServiceConfig{
		DataDir: dataDir,
		Characters: map[string]config.CharacterSettings{
			"demo": {AssetsDir: assetsDir, Timezone: "Asia/Shanghai"},
		},
		Owners: map[string]config.OwnerSettings{
			"owner_1": {TokenEnv: "T1", CharacterIDs: []string{"demo"}},
			"owner_2": {TokenEnv: "T2", CharacterIDs: []string{"demo"}},
		},
	}

	lock1, err := AcquireWriterLock(cfg)
	if err != nil {
		t.Fatalf("AcquireWriterLock 1 failed: %v", err)
	}
	if _, err := AcquireWriterLock(cfg); !errors.Is(err, ErrStoredState) {
		t.Fatalf("expected second AcquireWriterLock to fail with ErrStoredState, got %v", err)
	}
	if err := lock1.Release(); err != nil {
		t.Fatalf("Release failed: %v", err)
	}
	lock2, err := AcquireWriterLock(cfg)
	if err != nil {
		t.Fatalf("AcquireWriterLock after Release failed: %v", err)
	}
	_ = lock2.Release()

	// Owner bucket isolation
	storage := NewStateStorage(cfg)
	if err := storage.WithTransaction("demo", "owner_1", func(tx *Transaction) error {
		tx.State["daily_outfit"] = "coat_owner1"
		return storage.Commit("demo", "owner_1", tx)
	}); err != nil {
		t.Fatal(err)
	}
	if err := storage.WithTransaction("demo", "owner_2", func(tx *Transaction) error {
		if tx.State["daily_outfit"] != nil {
			t.Fatalf("owner_2 saw owner_1 state: %+v", tx.State)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Corrupted state file returns ErrStoredState
	corruptPath := filepath.Join(dataDir, "states", "demo", "owner_2", "life_state.json")
	if err := os.MkdirAll(filepath.Dir(corruptPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(corruptPath, []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = storage.WithTransaction("demo", "owner_2", func(tx *Transaction) error { return nil })
	if !errors.Is(err, ErrStoredState) {
		t.Fatalf("expected ErrStoredState on corrupt state, got %v", err)
	}
}

func TestFormatSlotLabel(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	dusk := time.Date(2026, 12, 13, 18, 30, 0, 0, loc)
	night := time.Date(2026, 12, 13, 21, 15, 0, 0, loc)

	if got := formatSlotLabel("evening", dusk); got != "傍晚黄昏（窗外仍有晚霞暮色，室内已开暖光灯）" {
		t.Fatalf("18:30 evening label = %q", got)
	}
	if got := formatSlotLabel("evening", night); got != "晚间时段（窗外天色已暗，室内开着暖光灯）" {
		t.Fatalf("21:15 evening label = %q", got)
	}
	if got := formatSlotLabel("late_night", night); got != "深夜居家时段" {
		t.Fatalf("late_night label = %q", got)
	}
}

func TestSisterRefusalAndBonusPhoto(t *testing.T) {
	dir := t.TempDir()
	p1 := filepath.Join(dir, "sofa_1.png")
	p2 := filepath.Join(dir, "sofa_2.png")
	pGen := filepath.Join(dir, "gen_sofa_3.png")

	items := []assets.Asset{
		{ID: "sofa_1", Room: "home", TimeSlot: "day", Outfit: "03_urban_casual", SceneTag: "sofa", MediaType: "image", AbsPath: p1, Activity: "sitting"},
		{ID: "sofa_2", Room: "home", TimeSlot: "day", Outfit: "03_urban_casual", SceneTag: "sofa", MediaType: "image", AbsPath: p2, Activity: "leaning"},
	}

	tx := NewTransaction()
	eng, err := NewLifeEngine(LifeConfig{
		CharacterID:        "dafeyu",
		DefaultCharacterID: "dafeyu",
		Timezone:           "Asia/Shanghai",
		PhotoLimit:         2,
		StickyTTLSeconds:   35 * 60,
		CooldownMinutes:    0,
	}, tx, func() []assets.Asset { return items })
	if err != nil {
		t.Fatal(err)
	}
	eng.RNG = rand.New(rand.NewSource(1))
	now := time.Date(2026, 12, 14, 14, 0, 0, 0, eng.TZ)

	// Send 2 photos in the same window.
	r1 := eng.Evaluate(EvaluateOptions{UserText: "你在干嘛", RecordSend: true, ExplicitMediaRequest: true, NowDT: &now})
	if r1["should_send_image"] != true {
		t.Fatalf("1st shot should send, got %+v", r1)
	}
	t2 := now.Add(2 * time.Minute)
	r2 := eng.Evaluate(EvaluateOptions{UserText: "再发一张看看", RecordSend: true, ExplicitMediaRequest: true, NowDT: &t2})
	if r2["should_send_image"] != true {
		t.Fatalf("2nd shot should send, got %+v", r2)
	}

	// 1st refusal -> triggers sister_refusal_trigger and returns parent path.
	t3 := now.Add(4 * time.Minute)
	r3 := eng.Evaluate(EvaluateOptions{UserText: "还想看一张", RecordSend: true, ExplicitMediaRequest: true, NowDT: &t3})
	if r3["should_send_image"] != false || r3["sister_refusal_trigger"] != true || r3["sister_parent_path"] == "" {
		t.Fatalf("expected 1st refusal to set sister_refusal_trigger, got %+v", r3)
	}

	// Simulate async generated sister photo entering library.
	items = append(items, assets.Asset{
		ID: "gen_sofa_3", Room: "home", TimeSlot: "day", Outfit: "03_urban_casual", SceneTag: "sofa", MediaType: "image", AbsPath: pGen, Activity: "smiling",
	})

	// 2nd insistence -> sends bonus generated sister photo once.
	t4 := now.Add(6 * time.Minute)
	r4 := eng.Evaluate(EvaluateOptions{UserText: "就再看一张嘛", RecordSend: true, ExplicitMediaRequest: true, NowDT: &t4})
	if r4["should_send_image"] != true || r4["bonus_sister"] != true || r4["item_id"] != "gen_sofa_3" {
		t.Fatalf("expected bonus sister photo on 2nd insistence, got %+v", r4)
	}

	// 3rd insistence -> no more bonus allowed in the same window.
	t5 := now.Add(8 * time.Minute)
	r5 := eng.Evaluate(EvaluateOptions{UserText: "再来一张", RecordSend: true, ExplicitMediaRequest: true, NowDT: &t5})
	if r5["should_send_image"] != false || r5["sister_refusal_trigger"] == true {
		t.Fatalf("expected no further bonus or trigger after bonus_sent, got %+v", r5)
	}
}
