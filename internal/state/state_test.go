package state

import (
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/assets"
	"github.com/frameless-lab/tokilife/internal/config"
)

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
		UserText:   "你发张照片看看",
		RecordSend: true,
		NowDT:      &dayTime,
	})
	if resB["ok"] != false || resB["should_send_image"] != false || resB["reason"] != "no_asset" {
		t.Fatalf("expected char_b with no assets to return ok=false no_asset (zero cross-character fallback), got %+v", resB)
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

// Replacement for legacy sister_refusal / bonus_sister fabrication test:
// quota exhaustion must return verifiable facts with no fabricated sister photo or persona prompt.
func TestLegacyBonusSisterAndRefusalFabricationRemoved(t *testing.T) {
	dir := t.TempDir()
	items := []assets.Asset{
		{ID: "sofa_1", Room: "home", TimeSlot: "day", Outfit: "03_urban_casual", SceneTag: "sofa", MediaType: "image", AbsPath: filepath.Join(dir, "sofa_1.png"), Activity: "sitting"},
		{ID: "sofa_2", Room: "home", TimeSlot: "day", Outfit: "03_urban_casual", SceneTag: "sofa", MediaType: "image", AbsPath: filepath.Join(dir, "sofa_2.png"), Activity: "leaning"},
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

	if r := eng.Evaluate(EvaluateOptions{UserText: "发张自拍", RecordSend: true, ExplicitMediaRequest: true, NowDT: &now}); r["should_send_image"] != true {
		t.Fatalf("1st shot should send: %+v", r)
	}
	t2 := now.Add(2 * time.Minute)
	if r := eng.Evaluate(EvaluateOptions{UserText: "再发一张", RecordSend: true, ExplicitMediaRequest: true, NowDT: &t2}); r["should_send_image"] != true {
		t.Fatalf("2nd shot should send: %+v", r)
	}
	t3 := now.Add(4 * time.Minute)
	r3 := eng.Evaluate(EvaluateOptions{UserText: "还想看一张", RecordSend: true, ExplicitMediaRequest: true, NowDT: &t3})
	if r3["should_send_image"] != false || r3["reason"] != "photo_limit" || r3["prompt_context"] != "" {
		t.Fatalf("expected fact-only photo_limit with empty prompt, got %+v", r3)
	}
	for _, forbidden := range []string{"sister_refusal_trigger", "sister_parent_path", "bonus_sister", "waiting_inflight", "fatigue_level"} {
		if _, exists := r3[forbidden]; exists {
			t.Fatalf("legacy fabrication key %q must not exist in result: %+v", forbidden, r3)
		}
	}
	msg := toString(r3["message"])
	for _, bad := range []string{"已拍", "已发", "不在", "不方便", "改天", "先别催", "婉拒"} {
		if strings.Contains(msg, bad) {
			t.Fatalf("message must not simulate excuses or persona, got %q", msg)
		}
	}
}

// Replacement for old inflight-wait calming test: pure visual middleware must not run
// simulated inflight waiting or inject calming prompts.
func TestLegacyInflightWaitSimulationRemoved(t *testing.T) {
	dir := t.TempDir()
	items := []assets.Asset{
		{ID: "sofa_1", Room: "home", TimeSlot: "day", Outfit: "03_urban_casual", SceneTag: "sofa", MediaType: "image", AbsPath: filepath.Join(dir, "sofa_1.png"), Activity: "sitting"},
		{ID: "sofa_2", Room: "home", TimeSlot: "day", Outfit: "03_urban_casual", SceneTag: "sofa", MediaType: "image", AbsPath: filepath.Join(dir, "sofa_2.png"), Activity: "leaning"},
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
	now := time.Date(2026, 12, 15, 14, 0, 0, 0, eng.TZ)
	eng.Evaluate(EvaluateOptions{UserText: "发张自拍", RecordSend: true, NowDT: &now})
	called := false
	t2 := now.Add(2 * time.Minute)
	r2 := eng.Evaluate(EvaluateOptions{
		UserText:   "再发一张看看",
		RecordSend: true,
		NowDT:      &t2,
		WaitInflight: func(_, _, _, _ string) (bool, bool) {
			called = true
			return true, false
		},
	})
	if called {
		t.Fatalf("pure visual engine must not invoke legacy inflight simulation")
	}
	if r2["prompt_context"] != "" {
		t.Fatalf("prompt_context must stay empty, got %q", r2["prompt_context"])
	}
	if _, exists := r2["waiting_inflight"]; exists {
		t.Fatalf("waiting_inflight must not be returned: %+v", r2)
	}
	raw := tx.Read()
	if raw["sticky_state"] != nil {
		t.Fatalf("pure visual engine must not write sticky_state: %+v", raw)
	}
}

// Replacement for old soft/hard decline persona prompt test: exhaustion must not carry
// "半推半就/傲娇/干脆自然地婉拒" instructions.
func TestLegacyDeclinePersonaPromptsRemoved(t *testing.T) {
	dir := t.TempDir()
	items := []assets.Asset{
		{ID: "sofa_1", Room: "home", TimeSlot: "day", Outfit: "03_urban_casual", SceneTag: "sofa", MediaType: "image", AbsPath: filepath.Join(dir, "s1.png"), Activity: "sitting"},
		{ID: "sofa_2", Room: "home", TimeSlot: "day", Outfit: "03_urban_casual", SceneTag: "sofa", MediaType: "image", AbsPath: filepath.Join(dir, "s2.png"), Activity: "leaning"},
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
	now := time.Date(2026, 12, 15, 14, 0, 0, 0, eng.TZ)
	eng.Evaluate(EvaluateOptions{UserText: "发张自拍", RecordSend: true, NowDT: &now})
	eng.Evaluate(EvaluateOptions{UserText: "再发一张", RecordSend: true, NowDT: ptrTime(now.Add(time.Minute))})
	r := eng.Evaluate(EvaluateOptions{UserText: "再看看", RecordSend: true, ExplicitMediaRequest: true, NowDT: ptrTime(now.Add(2 * time.Minute))})
	pc := toString(r["prompt_context"])
	for _, bad := range []string{"半推半就", "傲娇", "婉拒", "不吊胃口", "严禁剧透"} {
		if strings.Contains(pc, bad) {
			t.Fatalf("persona/decline prompt %q leaked in prompt_context: %q", bad, pc)
		}
	}
	if pc != "" {
		t.Fatalf("expected empty prompt_context, got %q", pc)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }
