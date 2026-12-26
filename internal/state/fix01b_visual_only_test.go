package state

import (
	"encoding/json"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/assets"
)

func fix01bTestItems(dir string) []assets.Asset {
	p := func(name string) string { return filepath.Join(dir, name) }
	return []assets.Asset{
		{ID: "sofa_1", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "day", Outfit: "coat", OutfitName: "卡其风衣", SceneTag: "sofa", Activity: "沙发看书", Mode: "daily", OutfitType: "daily", AbsPath: p("sofa_1.png")},
		{ID: "sofa_2", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "day", Outfit: "coat", OutfitName: "卡其风衣", SceneTag: "sofa", Activity: "沙发听歌", Mode: "daily", OutfitType: "daily", AbsPath: p("sofa_2.png")},
		{ID: "kitchen_1", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "day", Outfit: "coat", OutfitName: "卡其风衣", SceneTag: "kitchen", Activity: "厨房冲咖啡", Mode: "daily", OutfitType: "daily", AbsPath: p("kitchen_1.png")},
		{ID: "desk_1", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "evening", Outfit: "coat", OutfitName: "卡其风衣", SceneTag: "desk", Activity: "书桌写字", Mode: "daily", OutfitType: "daily", AbsPath: p("desk_1.png")},
		{ID: "bed_night", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "late_night", Outfit: "home_pajama", OutfitName: "软糯睡衣", SceneTag: "bed", Activity: "卧室刷手机", Mode: "daily", OutfitType: "daily", AbsPath: p("bed_night.png")},
		{ID: "try_coat", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "day", Outfit: "coat", OutfitName: "卡其风衣", SceneTag: "mirror", Activity: "全身镜试穿卡其风衣", Mode: "try_on", OutfitType: "try_on_only", Occasion: "outing", AbsPath: p("try_coat.png")},
	}
}

func fix01bEngine(t *testing.T, tx *Transaction, items []assets.Asset, cfg LifeConfig) *LifeEngine {
	t.Helper()
	if cfg.CharacterID == "" {
		cfg.CharacterID = "dafeyu"
	}
	if cfg.DefaultCharacterID == "" {
		cfg.DefaultCharacterID = "dafeyu"
	}
	if cfg.Timezone == "" {
		cfg.Timezone = "Asia/Shanghai"
	}
	if cfg.PhotoLimit == 0 {
		cfg.PhotoLimit = 5
	}
	if cfg.StickyTTLSeconds == 0 {
		cfg.StickyTTLSeconds = 35 * 60
	}
	if cfg.TryOnLimit == 0 {
		cfg.TryOnLimit = 3
	}
	if cfg.TryOnMinutes == 0 {
		cfg.TryOnMinutes = 120
	}
	eng, err := NewLifeEngine(cfg, tx, func() []assets.Asset { return items })
	if err != nil {
		t.Fatal(err)
	}
	eng.RNG = rand.New(rand.NewSource(7))
	return eng
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// BUG-01: formal wear / "这套" / omitted-mode wear text must be a recognizable no-op.
func TestFix01BBug01WearIsNoOp(t *testing.T) {
	dir := t.TempDir()
	items := fix01bTestItems(dir)
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, time.FixedZone("CST", 8*3600))
	lockedUntil := float64(now.Add(2 * time.Hour).Unix())

	tx := NewTransaction()
	tx.State["daily_outfit"] = "old_coat"
	tx.State["current_room"] = "kitchen"
	tx.State["last_mode"] = "daily"
	tx.State["sticky_state"] = map[string]any{"room": "kitchen", "daily_outfit": "old_coat", "locked_until": lockedUntil}
	tx.State["active_event"] = map[string]any{"tag": "guest_visit"}
	before := mustJSON(t, tx.State)

	eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
	eng.RNG = rand.New(rand.NewSource(1))

	cases := []EvaluateOptions{
		{Mode: "wear", UserText: "今天就穿这套", OutfitHint: "这套", RecordSend: true, DeferSend: true, NowDT: &now},
		{Mode: "", UserText: "就穿这套", RecordSend: true, DeferSend: true, NowDT: &now},
		{Mode: "", UserText: "正式换上这套", OutfitHint: "这套", RecordSend: true, DeferSend: true, NowDT: &now},
	}
	for i, opts := range cases {
		res := eng.Evaluate(opts)
		if res["should_send_image"] != false {
			t.Fatalf("case %d: wear must not send image: %+v", i, res)
		}
		if res["reason"] != "life_simulation_removed" {
			t.Fatalf("case %d: want recognizable removed reason, got %+v", i, res)
		}
		if res["changes_daily_outfit"] != false {
			t.Fatalf("case %d: wear must not claim outfit change: %+v", i, res)
		}
		if res["prompt_context"] != "" {
			t.Fatalf("case %d: wear must not inject prompt: %+v", i, res)
		}
		if res["daily_outfit"] != "" || res["active_event"] != nil {
			t.Fatalf("case %d: wear must not echo life state: %+v", i, res)
		}
		if res["item_id"] != "" || res["media_path"] != nil {
			t.Fatalf("case %d: wear must not select media: %+v", i, res)
		}
	}
	if got := mustJSON(t, tx.Read()); got != before {
		t.Fatalf("wear mutated state:\n before=%s\n after=%s", before, got)
	}

	// Try-on remains available even with the legacy wear state present.
	tryRes := eng.Evaluate(EvaluateOptions{Mode: "try_on", UserText: "试穿一下风衣", OutfitHint: "风衣", RecordSend: true, DeferSend: true, NowDT: &now})
	if tryRes["should_send_image"] != true || tryRes["outfit_id"] != "coat" || tryRes["mode"] != "try_on" {
		t.Fatalf("try_on should still display: %+v", tryRes)
	}
	if tryRes["prompt_context"] != "" {
		t.Fatalf("try_on must not carry persona prompt: %+v", tryRes)
	}
	if _, ok := tryRes["fatigue_level"]; ok {
		t.Fatalf("try_on must not derive emotion from count: %+v", tryRes)
	}
	if got := mustJSON(t, tx.Read()); got != before {
		t.Fatalf("try_on evaluate with DeferSend must not mutate state:\n before=%s\n after=%s", before, got)
	}
}

// BUG-02: old context / ordinary chat must not create, continue or inject life facts.
func TestFix01BBug02ContextNoLifeState(t *testing.T) {
	dir := t.TempDir()
	items := fix01bTestItems(dir)
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, time.FixedZone("CST", 8*3600))

	// 1) Empty state.
	emptyTx := NewTransaction()
	engEmpty := fix01bEngine(t, emptyTx, items, LifeConfig{CooldownMinutes: 0})
	res := engEmpty.Evaluate(EvaluateOptions{Mode: "context", UserText: "在吗", RecordSend: true, DeferSend: true, NowDT: &now})
	if res["should_send_image"] != false || res["reason"] != "life_simulation_removed" || res["prompt_context"] != "" {
		t.Fatalf("context must be no-op without prompt: %+v", res)
	}
	for _, key := range []string{"daily_outfit", "current_room", "active_event", "sticky_state"} {
		if _, exists := emptyTx.Read()[key]; exists {
			t.Fatalf("context created life state key %q: %+v", key, emptyTx.Read())
		}
	}
	if len(emptyTx.Read()) != 0 {
		t.Fatalf("context on empty state must not write state: %+v", emptyTx.Read())
	}

	// 2) Expired lock + old life fields must not be renewed or injected.
	oldTx := NewTransaction()
	past := now.Add(-2 * time.Hour).Unix()
	oldTx.State["date"] = "2026-12-16"
	oldTx.State["daily_outfit"] = "old_pajama"
	oldTx.State["current_room"] = "home"
	oldTx.State["sticky_state"] = map[string]any{"room": "home", "daily_outfit": "old_pajama", "locked_until": float64(past)}
	oldTx.State["active_event"] = map[string]any{"tag": "old_event"}
	before := mustJSON(t, oldTx.State)
	engOld := fix01bEngine(t, oldTx, items, LifeConfig{CooldownMinutes: 0})
	res = engOld.Evaluate(EvaluateOptions{Mode: "context", UserText: "继续说", RecordSend: true, DeferSend: true, NowDT: &now})
	if res["should_send_image"] != false || res["prompt_context"] != "" || res["reason"] != "life_simulation_removed" {
		t.Fatalf("expired context must be no-op: %+v", res)
	}
	for _, key := range []string{"room", "time_slot", "daily_outfit", "activity"} {
		if res[key] != "" {
			t.Fatalf("context injected life fact %s=%v: %+v", key, res[key], res)
		}
	}
	if res["active_event"] != nil {
		t.Fatalf("context injected active_event: %+v", res)
	}
	if got := mustJSON(t, oldTx.Read()); got != before {
		t.Fatalf("context renewed or rewrote old state:\n before=%s\n after=%s", before, got)
	}

	// 3) Ordinary chat and cross-day state: no photo, no life facts, no write.
	chatTx := NewTransaction()
	chatTx.State["date"] = "2026-12-16"
	chatTx.State["daily_outfit"] = "old_coat"
	chatTx.State["sticky_state"] = map[string]any{"room": "home", "locked_until": float64(past)}
	chatBefore := mustJSON(t, chatTx.State)
	engChat := fix01bEngine(t, chatTx, items, LifeConfig{CooldownMinutes: 0})
	res = engChat.Evaluate(EvaluateOptions{UserText: "在干嘛呢", Mode: "daily", RecordSend: true, DeferSend: true, NowDT: &now})
	if res["should_send_image"] != false || res["prompt_context"] != "" {
		t.Fatalf("ordinary chat must not send or inject: %+v", res)
	}
	if res["reason"] != "no_visual_request" {
		t.Fatalf("ordinary chat reason = %v, want no_visual_request", res["reason"])
	}
	for _, key := range []string{"room", "time_slot", "daily_outfit", "activity"} {
		if res[key] != "" {
			t.Fatalf("ordinary chat leaked life fact %s=%v: %+v", key, res[key], res)
		}
	}
	if got := mustJSON(t, chatTx.Read()); got != chatBefore {
		t.Fatalf("ordinary chat wrote life state:\n before=%s\n after=%s", chatBefore, got)
	}
}

// BUG-03: late-night / slot changes must not auto-go-home, change pajamas or activate events.
func TestFix01BBug03NightShiftNoScheduleOverride(t *testing.T) {
	dir := t.TempDir()
	items := []assets.Asset{
		{ID: "coat_day_sofa", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "day", Outfit: "coat", SceneTag: "sofa", Activity: "沙发看书", Mode: "daily", OutfitType: "daily", AbsPath: filepath.Join(dir, "sofa.png")},
		{ID: "coat_eve_desk", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "evening", Outfit: "coat", SceneTag: "desk", Activity: "书桌写字", Mode: "daily", OutfitType: "daily", AbsPath: filepath.Join(dir, "desk.png")},
	}
	night := time.Date(2026, 12, 17, 23, 30, 0, 0, time.FixedZone("CST", 8*3600))
	tx := NewTransaction()
	tx.State["daily_outfit"] = "coat"
	tx.State["current_room"] = "work_place"
	tx.State["sticky_state"] = map[string]any{"room": "work_place", "daily_outfit": "coat", "locked_until": float64(night.Add(30 * time.Minute).Unix())}
	tx.State["last_mode"] = "daily"
	before := mustJSON(t, tx.State)

	eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
	eng.RNG = rand.New(rand.NewSource(3))
	res := eng.Evaluate(EvaluateOptions{UserText: "发张自拍看看", RecordSend: true, DeferSend: true, NowDT: &night})
	if res["should_send_image"] != true {
		t.Fatalf("night-shift photo request must still match day/evening visual assets: %+v", res)
	}
	if res["item_id"] == "bed_night" || res["room"] != "home" || res["time_slot"] == "late_night" || res["activity"] == "卧室刷手机" {
		t.Fatalf("late-night request auto-switched to home/pajama: %+v", res)
	}
	if res["prompt_context"] != "" || res["active_event"] != nil || res["daily_outfit"] != "" {
		t.Fatalf("late-night request injected life state/prompt: %+v", res)
	}
	if got := mustJSON(t, tx.Read()); got != before {
		t.Fatalf("late-night evaluation rewrote legacy state:\n before=%s\n after=%s", before, got)
	}

	// A new request after a time-slot switch must not be suppressed by old status.
	morning := time.Date(2026, 12, 18, 8, 0, 0, 0, time.FixedZone("CST", 8*3600))
	kitchenItems := append(items, assets.Asset{ID: "coat_morning_kitchen", CharacterID: "dafeyu", MediaType: "image", Room: "home", TimeSlot: "day", Outfit: "coat", SceneTag: "kitchen", Activity: "厨房冲咖啡", Mode: "daily", OutfitType: "daily", AbsPath: filepath.Join(dir, "kitchen.png")})
	eng2 := fix01bEngine(t, tx, kitchenItems, LifeConfig{CooldownMinutes: 0})
	res2 := eng2.Evaluate(EvaluateOptions{Mode: "scene", SceneHint: "kitchen", UserText: "发张厨房照片", RecordSend: true, DeferSend: true, NowDT: &morning})
	if res2["should_send_image"] != true || res2["item_id"] != "coat_morning_kitchen" {
		t.Fatalf("old state/slot suppressed new request: %+v", res2)
	}
}

// BUG-04: ordinary chat / photo availability inquiry / decline must not reserve or send.
func TestFix01BBug04NoForcedVisualOnChat(t *testing.T) {
	dir := t.TempDir()
	items := fix01bTestItems(dir)
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, time.FixedZone("CST", 8*3600))

	tx := NewTransaction()
	eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})

	chat := eng.Evaluate(EvaluateOptions{UserText: "在干嘛", RecordSend: true, DeferSend: true, NowDT: &now})
	if chat["should_send_image"] != false || chat["reason"] != "no_visual_request" || chat["prompt_context"] != "" {
		t.Fatalf("“在干嘛” must not force visual: %+v", chat)
	}
	if len(tx.Read()) != 0 {
		t.Fatalf("ordinary chat wrote state: %+v", tx.Read())
	}

	inquiry := eng.Evaluate(EvaluateOptions{UserText: "有没有照片", RecordSend: true, DeferSend: true, NowDT: &now})
	if inquiry["should_send_image"] != false || inquiry["reason"] != "photo_inquiry" || inquiry["prompt_context"] != "" {
		t.Fatalf("photo inquiry must not reserve: %+v", inquiry)
	}
	if got, _ := inquiry["available_photo_count"].(int); got != 5 {
		t.Fatalf("photo inquiry must report verifiable available count=5, got %+v", inquiry)
	}
	if len(tx.Read()) != 0 {
		t.Fatalf("photo inquiry wrote state: %+v", tx.Read())
	}

	decline := eng.Evaluate(EvaluateOptions{UserText: "不要发", RecordSend: true, DeferSend: true, NowDT: &now})
	if decline["should_send_image"] != false || decline["reason"] != "media_declined" || decline["prompt_context"] != "" {
		t.Fatalf("decline must not send: %+v", decline)
	}
	if len(tx.Read()) != 0 {
		t.Fatalf("decline wrote state: %+v", tx.Read())
	}

	send := eng.Evaluate(EvaluateOptions{UserText: "发给我看看", RecordSend: true, DeferSend: true, NowDT: &now})
	if send["should_send_image"] != true || send["item_id"] == "" || send["prompt_context"] != "" {
		t.Fatalf("explicit “发给我看看” should select a photo when called: %+v", send)
	}
	if len(tx.Read()) != 0 {
		t.Fatalf("deferred evaluation wrote state: %+v", tx.Read())
	}
}

// BUG-05: strict scene/outfit/mirror matching, no state mutation, same-group follow-up only for explicit continuation.
func TestFix01BBug05SceneStrictNoStateMutation(t *testing.T) {
	dir := t.TempDir()
	items := fix01bTestItems(dir)
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, time.FixedZone("CST", 8*3600))
	tx := NewTransaction()
	tx.State["daily_outfit"] = "old_outfit"
	tx.State["current_room"] = "bedroom"
	tx.State["active_event"] = map[string]any{"tag": "old_event"}
	tx.State["recent_event"] = map[string]any{"tag": "old_recent"}
	tx.State["sticky_state"] = map[string]any{"room": "bedroom", "daily_outfit": "old_outfit", "locked_until": float64(now.Add(time.Hour).Unix())}
	before := mustJSON(t, tx.State)
	eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})

	// Hit kitchen: returns the visual photo, but does not write location/event/outfit.
	hit := eng.Evaluate(EvaluateOptions{Mode: "scene", SceneHint: "kitchen", UserText: "发张厨房照片", RecordSend: true, DeferSend: true, NowDT: &now})
	if hit["should_send_image"] != true || hit["item_id"] != "kitchen_1" || hit["scene_tag"] != "kitchen" {
		t.Fatalf("kitchen hit failed: %+v", hit)
	}
	if hit["daily_outfit"] != "" || hit["active_event"] != nil || hit["prompt_context"] != "" {
		t.Fatalf("scene hit must not imply life state or prompt: %+v", hit)
	}
	if got := mustJSON(t, tx.Read()); got != before {
		t.Fatalf("scene hit mutated state:\n before=%s\n after=%s", before, got)
	}

	// Missing scene / outfit / mirror must not fall back to mismatched photos.
	missingScene := eng.Evaluate(EvaluateOptions{Mode: "scene", SceneHint: "balcony", UserText: "发张阳台照片", RecordSend: true, DeferSend: true, NowDT: &now})
	if missingScene["should_send_image"] != false || missingScene["reason"] != "scene_unavailable" || missingScene["item_id"] != "" {
		t.Fatalf("missing balcony must be a miss: %+v", missingScene)
	}
	missingOutfit := eng.Evaluate(EvaluateOptions{Mode: "scene", OutfitHint: "旗袍", UserText: "发张穿旗袍的照片", RecordSend: true, DeferSend: true, NowDT: &now})
	if missingOutfit["should_send_image"] != false || missingOutfit["reason"] != "outfit_unavailable" || missingOutfit["item_id"] != "" {
		t.Fatalf("missing outfit must be a miss: %+v", missingOutfit)
	}

	// Mirror request with only non-mirror daily photos: miss, no fallback.
	noMirrorItems := items[:4]
	tx2 := NewTransaction()
	eng2 := fix01bEngine(t, tx2, noMirrorItems, LifeConfig{CooldownMinutes: 0})
	missingMirror := eng2.Evaluate(EvaluateOptions{Mode: "scene", SceneHint: "mirror", UserText: "发张对镜照", RecordSend: true, DeferSend: true, NowDT: &now})
	if missingMirror["should_send_image"] != false || missingMirror["reason"] != "scene_unavailable" || missingMirror["item_id"] != "" {
		t.Fatalf("missing mirror must be a miss: %+v", missingMirror)
	}
	if got := mustJSON(t, tx.Read()); got != before {
		t.Fatalf("misses mutated state:\n before=%s\n after=%s", before, got)
	}
}

func confirmFix01bPhoto(t *testing.T, eng *LifeEngine, res map[string]any, now time.Time) {
	t.Helper()
	path, _ := res["media_path"].(string)
	if path == "" {
		t.Fatalf("missing media_path in result: %+v", res)
	}
	eng.ConfirmDelivery(ConfirmDeliveryOptions{
		MediaPath:  path,
		SceneTag:   toString(res["scene_tag"]),
		SelectedAt: float64(now.UnixNano()) / 1e9,
		Mode:       "daily",
		Outfit:     toString(res["outfit_id"]),
		NowDT:      &now,
	})
}

// BUG-05: explicit follow-up continues photo conditions; topic change does not; resend works.
func TestFix01BBug05FollowUpResendAndTopicChange(t *testing.T) {
	dir := t.TempDir()
	items := fix01bTestItems(dir)
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, time.FixedZone("CST", 8*3600))
	tx := NewTransaction()
	eng := fix01bEngine(t, tx, items, LifeConfig{CooldownMinutes: 0})
	eng.RNG = rand.New(rand.NewSource(11))

	first := eng.Evaluate(EvaluateOptions{Mode: "scene", SceneHint: "sofa", UserText: "发张沙发照片", RecordSend: true, DeferSend: true, NowDT: &now})
	if first["should_send_image"] != true || first["scene_tag"] != "sofa" {
		t.Fatalf("first sofa shot failed: %+v", first)
	}
	confirmFix01bPhoto(t, eng, first, now)

	// Follow-up without new conditions keeps the same visual group.
	second := eng.Evaluate(EvaluateOptions{UserText: "再发一张", RecordSend: true, DeferSend: true, NowDT: &now})
	if second["should_send_image"] != true || second["scene_tag"] != "sofa" || second["item_id"] == first["item_id"] {
		t.Fatalf("follow-up should pick another photo in same group: first=%+v second=%+v", first, second)
	}
	confirmFix01bPhoto(t, eng, second, now)

	third := eng.Evaluate(EvaluateOptions{UserText: "还想看", RecordSend: true, DeferSend: true, NowDT: &now})
	if third["should_send_image"] != false || third["reason"] != "no_second" || third["prompt_context"] != "" {
		t.Fatalf("exhausted group should return verifiable no_second without prompt: %+v", third)
	}
	if strings.Contains(toString(third["message"]), "已拍") || strings.Contains(toString(third["message"]), "已发") {
		t.Fatalf("no_second must not claim shot/sent: %+v", third)
	}

	// Topic change must not continue character state or inject old photo facts.
	chat := eng.Evaluate(EvaluateOptions{UserText: "今天工作好累", RecordSend: true, DeferSend: true, NowDT: &now})
	if chat["should_send_image"] != false || chat["reason"] != "no_visual_request" || chat["prompt_context"] != "" {
		t.Fatalf("topic change must not continue state: %+v", chat)
	}

	// Resend returns the last confirmed original, even after switching topic.
	last := eng.Evaluate(EvaluateOptions{UserText: "重发刚才那张", RecordSend: true, DeferSend: true, NowDT: &now})
	if last["should_send_image"] != true || last["resend"] != true || last["item_id"] != second["item_id"] {
		t.Fatalf("resend should return last confirmed photo: second=%+v resend=%+v", second, last)
	}
}

// BUG-06: cooldown / quota / missing photo only give verifiable facts and delivery constraints, never prompt guidance.
func TestFix01BBug06ConstraintsNoPrompt(t *testing.T) {
	dir := t.TempDir()
	items := fix01bTestItems(dir)
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, time.FixedZone("CST", 8*3600))

	// Cooldown: active when last_media_sent_at is recent.
	coolTx := NewTransaction()
	coolTx.State["last_media_sent_at"] = now.Add(-5 * time.Minute).Format(time.RFC3339)
	coolBefore := mustJSON(t, coolTx.State)
	engCool := fix01bEngine(t, coolTx, items, LifeConfig{CooldownMinutes: 20})
	res := engCool.Evaluate(EvaluateOptions{UserText: "发张自拍看看", RecordSend: true, DeferSend: true, NowDT: &now})
	if res["should_send_image"] != false || res["reason"] != "cooldown" {
		t.Fatalf("cooldown request must be blocked with fact: %+v", res)
	}
	if res["prompt_context"] != "" {
		t.Fatalf("cooldown must not inject prompt: %+v", res)
	}
	if retry, _ := res["retry_after_seconds"].(int); retry <= 0 {
		t.Fatalf("cooldown must provide retry_after_seconds: %+v", res)
	}
	msg := strings.ToLower(toString(res["message"]))
	for _, bad := range []string{"已拍", "已发", "委屈", "撒娇", "借口", "马上"} {
		if strings.Contains(msg, bad) {
			t.Fatalf("cooldown message must not claim/roleplay: %q", msg)
		}
	}
	if got := mustJSON(t, coolTx.Read()); got != coolBefore {
		t.Fatalf("cooldown mutated state:\n before=%s\n after=%s", coolBefore, got)
	}

	// Quota limit: photo_window active and count reached.
	limitTx := NewTransaction()
	limitTx.State["first_seen_date"] = now.Format("2006-01-02")
	limitTx.State["total_photos_sent"] = 0
	limitTx.State["photo_window"] = map[string]any{"end": float64(now.Add(20 * time.Minute).Unix()), "count": 3}
	limitBefore := mustJSON(t, limitTx.State)
	engLimit := fix01bEngine(t, limitTx, items, LifeConfig{CooldownMinutes: 0, PhotoLimit: 3})
	res = engLimit.Evaluate(EvaluateOptions{UserText: "发张自拍看看", RecordSend: true, DeferSend: true, NowDT: &now})
	if res["should_send_image"] != false || res["reason"] != "photo_limit" || res["limit_reached"] != true {
		t.Fatalf("quota request must return photo_limit: %+v", res)
	}
	if res["prompt_context"] != "" {
		t.Fatalf("quota must not inject prompt: %+v", res)
	}
	if got := mustJSON(t, limitTx.Read()); got != limitBefore {
		t.Fatalf("quota evaluation mutated state:\n before=%s\n after=%s", limitBefore, got)
	}

	// Missing photo: only verifiable facts + empty prompt.
	missTx := NewTransaction()
	engMiss := fix01bEngine(t, missTx, items, LifeConfig{CooldownMinutes: 0})
	res = engMiss.Evaluate(EvaluateOptions{Mode: "scene", SceneHint: "balcony", UserText: "发张阳台照片", RecordSend: true, DeferSend: true, NowDT: &now})
	if res["should_send_image"] != false || res["reason"] != "scene_unavailable" {
		t.Fatalf("missing scene expected: %+v", res)
	}
	if res["prompt_context"] != "" {
		t.Fatalf("missing scene must not inject prompt: %+v", res)
	}
	for _, bad := range []string{"已拍", "已发", "不在", "不方便", "改天"} {
		if strings.Contains(toString(res["message"]), bad) {
			t.Fatalf("missing scene message must not make excuses or claim: %+v", res)
		}
	}
}