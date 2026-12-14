package state

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/frameless-lab/tokilife/internal/assets"
	"github.com/frameless-lab/tokilife/internal/media"
	"github.com/frameless-lab/tokilife/internal/taxonomy"
	"github.com/frameless-lab/tokilife/internal/wardrobe"
)

var (
	outfitChangeRe = regexp.MustCompile(`(换套衣服|换身衣服|换件衣服|换穿搭|换个穿搭|换装|穿别的|去换衣服|今天穿什么|看看穿搭|换一套|穿.*风)`)
	explicitLifeRe = regexp.MustCompile(`(在干嘛|干啥呢|干嘛呢|在做什么|在忙什么|你在哪|人在哪|在哪儿|看看你|发张自拍|自拍|拍张照|去哪玩|摸鱼完没|还在干嘛|换个地方|别的地方|去别处|逛逛|换个姿势|再拍一张|再发一张|动图|动一动|会动的|gif|GIF)`)
	explicitMediaRe = regexp.MustCompile(
		`看看你|自拍|还想看(?:你|照|一张)|动图|动一动|会动的|gif|GIF` +
			`|(?:拍|发)(?:给我)?一?张|(?:拍|发)个?(?:照|图)` +
			`|(?:想看|给我看|看看|来一?张).{0,16}(?:照片|相片|图片|照相|的图)` +
			`|^(?:那就|快|再)?(?:给我|让我)看看[吧呀嘛呗！!？?。~～]*$`,
	)
	keepOutfitRe = regexp.MustCompile(
		`(?:别|不要|不用|不许|不准|不想)换(?:衣|装|穿搭|这套|那套|[，。！,!]|$)` +
			`|(?:刚才|刚刚|之前|原来|同一|上一|现在)的?(?:那|这)?(?:套|件|身|样|衣服|穿搭)` +
			`|(?:这|那)一?(?:套|件|身)|同样的(?:衣服|穿搭)|穿搭不变`,
	)
	declinePhotoRe = regexp.MustCompile(`(?:别|不用|不必|不要|不想|无需)(?:再|给我)?(?:拍|发|看照|看图)`)
	resendMediaRe = regexp.MustCompile(
		`(?:重发|重新发|再发)(?:一下|一遍|一次)?(?:刚才|刚刚|上次|之前)?(?:的)?(?:那张|上一张|原图|原照)` +
			`|(?:那张|上一张|原图|原照).{0,8}(?:重发|重新发|再发|再看)` +
			`|^(?:请|麻烦你)?(?:重发|重新发|再发一遍|再发一次)(?:一下|一遍|一次)?[吧呀嘛呗！!？?。]*$`,
	)
	changePlaceRe = regexp.MustCompile(`(换个地方|别的地方|去别处|换个场景|别待在这|出去逛逛|去逛逛)`)
	changePoseRe  = regexp.MustCompile(`(换个姿势|换个角度|再(?:拍|发|来|看)(?:一)?张|来张新的|换张图|换一张)`)
	preferChibiRe = regexp.MustCompile(`(Q版|q版|拍立得|卡通|萌版|小人)`)
	preferGIFRe   = regexp.MustCompile(`(动图|动一动|会动的|gif|GIF)`)
	wantMoreRe    = regexp.MustCompile(`^还想看[！!？?。呀嘛~～]*$`)
	safeCIDRe     = regexp.MustCompile(`[^A-Za-z0-9_\-]+`)
)

var roomLabels = map[string]string{
	"home":       "家里",
	"black_site": "特勤处据点",
	"bedroom":    "卧室",
}

var slotLabels = map[string]string{
	"day":        "白天",
	"evening":    "傍晚晚间（室内已开暖光灯）",
	"late_night": "深夜居家时段",
}

func formatSlotLabel(timeSlot string, now time.Time) string {
	if timeSlot == "evening" {
		hm := float64(now.Hour()) + float64(now.Minute())/60.0
		if hm >= 17.0 && hm < 19.5 {
			return "傍晚黄昏（窗外仍有晚霞暮色，室内已开暖光灯）"
		}
		return "晚间时段（窗外天色已暗，室内开着暖光灯）"
	}
	if label, ok := slotLabels[timeSlot]; ok {
		return label
	}
	return timeSlot
}

// LifeIntent captures parsed user intent flags from natural language text.
type LifeIntent struct {
	Explicit      bool
	ExplicitMedia bool
	ChangePlace   bool
	ChangePose    bool
	PreferChibi   bool
	PreferGIF     bool
}

// IsOutfitChangeQuery returns true if text asks about changing/checking outfits.
func IsOutfitChangeQuery(text string) bool {
	return outfitChangeRe.MatchString(text)
}

// IsExplicitMediaRequest returns true if text explicitly asks for a photo/media unless declined.
func IsExplicitMediaRequest(text string) bool {
	s := strings.TrimSpace(text)
	if declinePhotoRe.MatchString(s) {
		return false
	}
	return explicitMediaRe.MatchString(s) || changePoseRe.MatchString(s) || resendMediaRe.MatchString(s)
}

// IsExplicitLifeQuery returns true if text explicitly asks about life status or media.
func IsExplicitLifeQuery(text string) bool {
	return explicitLifeRe.MatchString(text) || IsExplicitMediaRequest(text)
}

// ParseLifeIntent extracts all life intent booleans from user text.
func ParseLifeIntent(text string) LifeIntent {
	return LifeIntent{
		Explicit:      IsExplicitLifeQuery(text),
		ExplicitMedia: IsExplicitMediaRequest(text),
		ChangePlace:   changePlaceRe.MatchString(text),
		ChangePose:    changePoseRe.MatchString(text) && !resendMediaRe.MatchString(strings.TrimSpace(text)),
		PreferChibi:   preferChibiRe.MatchString(text),
		PreferGIF:     preferGIFRe.MatchString(text),
	}
}

// LifeConfig configures LifeEngine, decoupled from HTTP or host frameworks.
type LifeConfig struct {
	AssetsDir            string
	StateDir             string
	CooldownMinutes      int
	TryOnMinutes         int
	TryOnLimit           int
	PhotoLimit           int
	OnboardingPhotoLimit int
	StickyTTLSeconds     int
	RecentShuffleLimit   int
	Timezone             string
	LateNightStartHour   float64
	LateNightEndHour     float64
	EventsConfigPath     string
	EventsConfig         map[string]any
	MaxDailyEvents       int
	ManifestPath         string
	CharacterID          string
	DefaultCharacterID   string
}

func (c *LifeConfig) withDefaults() LifeConfig {
	out := *c
	if out.TryOnMinutes <= 0 {
		out.TryOnMinutes = 120
	}
	if out.TryOnLimit <= 0 {
		out.TryOnLimit = 3
	}
	if out.PhotoLimit <= 0 {
		out.PhotoLimit = 2
	}
	if out.StickyTTLSeconds <= 0 {
		out.StickyTTLSeconds = 35 * 60
	}
	if out.RecentShuffleLimit <= 0 {
		out.RecentShuffleLimit = 6
	}
	if out.Timezone == "" {
		out.Timezone = "Asia/Shanghai"
	}
	if out.LateNightStartHour == 0 {
		out.LateNightStartHour = 22.5
	}
	if out.LateNightEndHour == 0 {
		out.LateNightEndHour = 6.0
	}
	if out.MaxDailyEvents <= 0 {
		out.MaxDailyEvents = 2
	}
	if out.DefaultCharacterID == "" {
		out.DefaultCharacterID = assets.DefaultCharacterID
	}
	if out.CharacterID == "" {
		out.CharacterID = out.DefaultCharacterID
	}
	return out
}

// LifeStateStore abstracts reading and writing engine state (implemented by Transaction).
type LifeStateStore interface {
	Read() map[string]any
	Write(state map[string]any)
}

// LifeEngine manages daily outfit lock, 22:30 home/lounge enforcement, cooldown, events, and prompt context.
type LifeEngine struct {
	Config      LifeConfig
	StatePath   string
	TZ          *time.Location
	stateStore  LifeStateStore
	assetLoader func() []assets.Asset
	RNG         *rand.Rand
}

// NewLifeEngine constructs a LifeEngine with optional stateStore and assetLoader overrides.
func NewLifeEngine(cfg LifeConfig, stateStore LifeStateStore, assetLoader func() []assets.Asset) (*LifeEngine, error) {
	c := cfg.withDefaults()
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return nil, err
	}
	var statePath string
	if c.CharacterID == c.DefaultCharacterID {
		statePath = filepath.Join(c.StateDir, "life_state.json")
	} else {
		safe := strings.Trim(safeCIDRe.ReplaceAllString(c.CharacterID, "_"), "_")
		if safe == "" {
			safe = "character"
		}
		statePath = filepath.Join(c.StateDir, fmt.Sprintf("life_state.%s.json", safe))
	}
	return &LifeEngine{
		Config:      c,
		StatePath:   statePath,
		TZ:          loc,
		stateStore:  stateStore,
		assetLoader: assetLoader,
	}, nil
}

func (e *LifeEngine) randFloat() float64 {
	if e.RNG != nil {
		return e.RNG.Float64()
	}
	return rand.Float64()
}

func (e *LifeEngine) randIntn(n int) int {
	if n <= 1 {
		return 0
	}
	if e.RNG != nil {
		return e.RNG.Intn(n)
	}
	return rand.Intn(n)
}

func (e *LifeEngine) loadAssets() []assets.Asset {
	activeCID := strings.TrimSpace(e.Config.CharacterID)
	defaultCID := strings.TrimSpace(e.Config.DefaultCharacterID)
	if activeCID == "" {
		activeCID = defaultCID
	}
	if e.assetLoader != nil {
		raw := e.assetLoader()
		filtered := make([]assets.Asset, 0, len(raw))
		for _, it := range raw {
			cid := strings.TrimSpace(it.CharacterID)
			if cid == "" {
				cid = defaultCID
			}
			if cid == activeCID {
				filtered = append(filtered, it)
			}
		}
		return filtered
	}
	return assets.LoadManifest(e.Config.AssetsDir, assets.LoadManifestOptions{
		ManifestPath:       e.Config.ManifestPath,
		DefaultCharacterID: defaultCID,
		FilterCharacterID:  activeCID,
	})
}

func (e *LifeEngine) now(nowDT *time.Time) time.Time {
	if nowDT != nil {
		return nowDT.In(e.TZ)
	}
	return time.Now().In(e.TZ)
}

func timeSlotAndHomeProb(nowDT time.Time, cfg LifeConfig) (string, float64) {
	hm := float64(nowDT.Hour()) + float64(nowDT.Minute())/60.0
	if hm >= cfg.LateNightStartHour || hm < cfg.LateNightEndHour {
		return "late_night", 1.0
	}
	if hm >= 17.0 && hm < cfg.LateNightStartHour {
		return "evening", 0.65
	}
	if hm >= 6.0 && hm < 12.0 {
		return "day", 0.80
	}
	return "day", 0.70
}

func isLoungeOutfit(outfit string) bool {
	low := strings.ToLower(outfit)
	for _, k := range []string{"lounge", "pajama", "sleep", "home_"} {
		if strings.Contains(low, k) {
			return true
		}
	}
	return false
}

type eventRule struct {
	EventTag         string
	DisplayName      string
	Guests           []string
	AllowedRooms     []string
	AllowedTimeSlots []string
	TriggerKeywords  []string
	Probability      float64
	TTLMinutes       int
	PromptHint       string
}

func (e *LifeEngine) loadEventsRules() (int, []eventRule) {
	var raw map[string]any
	if e.Config.EventsConfig != nil {
		raw = e.Config.EventsConfig
	} else {
		cfgPath := e.Config.EventsConfigPath
		if cfgPath == "" && e.Config.AssetsDir != "" {
			cfgPath = filepath.Join(e.Config.AssetsDir, "events.json")
		}
		if cfgPath != "" {
			if data, err := os.ReadFile(cfgPath); err == nil {
				data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
				_ = json.Unmarshal(data, &raw)
			}
		}
	}
	if raw == nil {
		return e.Config.MaxDailyEvents, nil
	}
	maxDaily := e.Config.MaxDailyEvents
	if v, ok := raw["max_daily_events"]; ok {
		maxDaily = toInt(v, maxDaily)
	}
	rawEvents, _ := raw["events"].([]any)
	var rules []eventRule
	for _, entryAny := range rawEvents {
		entry, ok := entryAny.(map[string]any)
		if !ok {
			continue
		}
		tag := strings.TrimSpace(toString(entry["event_tag"]))
		if tag == "" {
			continue
		}
		displayName := strings.TrimSpace(toString(entry["display_name"]))
		if displayName == "" {
			displayName = tag
		}
		prob := toFloat(entry["probability"])
		if prob < 0 {
			prob = 0
		}
		if prob > 1 {
			prob = 1
		}
		ttl := toInt(entry["ttl_minutes"], 35)
		if ttl < 1 {
			ttl = 1
		}
		rules = append(rules, eventRule{
			EventTag:         tag,
			DisplayName:      displayName,
			Guests:           toStringSlice(entry["guests"]),
			AllowedRooms:     toStringSlice(entry["allowed_rooms"]),
			AllowedTimeSlots: toStringSlice(entry["allowed_time_slots"]),
			TriggerKeywords:  toStringSlice(entry["trigger_keywords"]),
			Probability:      prob,
			TTLMinutes:       ttl,
			PromptHint:       strings.TrimSpace(toString(entry["prompt_hint"])),
		})
	}
	return maxDaily, rules
}

func (e *LifeEngine) readRawState() map[string]any {
	if e.stateStore != nil {
		return e.stateStore.Read()
	}
	data, err := os.ReadFile(e.StatePath)
	if err != nil {
		return nil
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil
	}
	return m
}

func (e *LifeEngine) saveState(st map[string]any) {
	st["cooldown_minutes"] = e.Config.CooldownMinutes
	if e.stateStore != nil {
		e.stateStore.Write(st)
		return
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(st); err == nil {
		_ = media.WriteBytesAtomic(e.StatePath, buf.Bytes())
	}
}

func sentPathsFromSticky(sticky map[string]any) []string {
	if sticky == nil {
		return nil
	}
	if sp := toStringSlice(sticky["sent_paths"]); len(sp) > 0 {
		return sp
	}
	if toBool(sticky["photo_sent"]) {
		if mp := toString(sticky["media_path"]); mp != "" {
			return []string{mp}
		}
	}
	return nil
}

func (e *LifeEngine) loadState(todayStr string) map[string]any {
	st := map[string]any{
		"date":               todayStr,
		"first_seen_date":    todayStr,
		"total_photos_sent":  0,
		"daily_outfit":       "",
		"current_room":       "home",
		"last_media_sent_at": "",
		"cooldown_minutes":   e.Config.CooldownMinutes,
		"recent_event":       map[string]any{},
		"active_event":       nil,
		"daily_event_count":  0,
		"sticky_state":       nil,
		"recent_paths":       []string{},
		"recent_scene_tags":  []string{},
	}
	raw := e.readRawState()
	if len(raw) == 0 {
		return st
	}
	if f, ok := raw["fittings"]; ok {
		st["fittings"] = f
	}
	if lm, ok := raw["last_mode"]; ok && lm != nil {
		st["last_mode"] = lm
	} else {
		st["last_mode"] = "daily"
	}
	st["last_try_on_occasion"] = toString(raw["last_try_on_occasion"])
	firstSeen := toString(raw["first_seen_date"])
	if firstSeen == "" {
		firstSeen = toString(raw["date"])
	}
	if firstSeen == "" {
		firstSeen = todayStr
	}
	st["first_seen_date"] = firstSeen
	st["total_photos_sent"] = toInt(raw["total_photos_sent"], 0)
	if pw, ok := raw["photo_window"].(map[string]any); ok && pw != nil {
		st["photo_window"] = pw
	} else {
		st["photo_window"] = map[string]any{}
	}
	if old, ok := raw["sticky_state"].(map[string]any); ok && old != nil {
		if _, hasPW := raw["photo_window"]; !hasPW {
			if sp := sentPathsFromSticky(old); len(sp) > 0 {
				st["photo_window"] = map[string]any{
					"end":   toFloat(old["locked_until"]),
					"count": len(sp),
				}
			}
		}
	}
	recentPaths := toStringSlice(raw["recent_paths"])
	if len(recentPaths) > e.Config.RecentShuffleLimit {
		recentPaths = recentPaths[len(recentPaths)-e.Config.RecentShuffleLimit:]
	}
	st["recent_paths"] = recentPaths

	recentScenes := toStringSlice(raw["recent_scene_tags"])
	if len(recentScenes) > e.Config.RecentShuffleLimit {
		recentScenes = recentScenes[len(recentScenes)-e.Config.RecentShuffleLimit:]
	}
	st["recent_scene_tags"] = recentScenes

	if lastSent := toString(raw["last_media_sent_at"]); lastSent != "" {
		st["last_media_sent_at"] = lastSent
	}
	if toString(raw["date"]) == todayStr {
		st["daily_outfit"] = toString(raw["daily_outfit"])
		curRoom := toString(raw["current_room"])
		if curRoom == "" {
			curRoom = "home"
		}
		st["current_room"] = curRoom
		if reMap, ok := raw["recent_event"].(map[string]any); ok && reMap != nil {
			st["recent_event"] = reMap
		}
		if ae, ok := raw["active_event"].(map[string]any); ok && ae != nil {
			st["active_event"] = ae
		}
		st["daily_event_count"] = toInt(raw["daily_event_count"], 0)
		if ss, ok := raw["sticky_state"].(map[string]any); ok && ss != nil {
			st["sticky_state"] = ss
		}
	}
	return st
}

func (e *LifeEngine) recordSentMedia(st map[string]any, now time.Time, path, sceneTag string, selectedAt float64) {
	window, _ := st["photo_window"].(map[string]any)
	if window == nil || toFloat(window["end"]) <= selectedAt {
		window = map[string]any{
			"end":   selectedAt + float64(e.Config.StickyTTLSeconds),
			"count": 0,
		}
	}
	window["count"] = toInt(window["count"], 0) + 1
	st["photo_window"] = window
	st["last_mode"] = "daily"
	st["total_photos_sent"] = toInt(st["total_photos_sent"], 0) + 1

	if sticky, ok := st["sticky_state"].(map[string]any); ok && sticky != nil {
		if toFloat(sticky["rolled_at"]) == selectedAt {
			paths := sentPathsFromSticky(sticky)
			found := false
			for _, p := range paths {
				if p == path {
					found = true
					break
				}
			}
			if !found {
				paths = append(paths, path)
			}
			sticky["sent_paths"] = paths
			sticky["photo_sent"] = true
		}
	}
	st["last_media_sent_at"] = now.Format(time.RFC3339)

	var recent []string
	for _, p := range toStringSlice(st["recent_paths"]) {
		if p != path {
			recent = append(recent, p)
		}
	}
	recent = append(recent, path)
	if len(recent) > e.Config.RecentShuffleLimit {
		recent = recent[len(recent)-e.Config.RecentShuffleLimit:]
	}
	st["recent_paths"] = recent

	recentScenes := append(toStringSlice(st["recent_scene_tags"]), sceneTag)
	if len(recentScenes) > e.Config.RecentShuffleLimit {
		recentScenes = recentScenes[len(recentScenes)-e.Config.RecentShuffleLimit:]
	}
	st["recent_scene_tags"] = recentScenes
}

// ConfirmDeliveryOptions holds parameters for ConfirmDelivery.
type ConfirmDeliveryOptions struct {
	MediaPath  string
	SceneTag   string
	SelectedAt float64
	Mode       string
	Outfit     string
	Resend     bool
	NowDT      *time.Time
}

// ConfirmDelivery records transport acceptance for an already reserved image.
func (e *LifeEngine) ConfirmDelivery(opts ConfirmDeliveryOptions) {
	now := e.now(opts.NowDT)
	st := e.loadState(now.Format("2006-01-02"))
	if opts.Resend {
		return
	}
	mode := opts.Mode
	if mode == "" {
		mode = "daily"
	}
	if mode == "try_on" {
		wardrobe.RecordPreview(st, float64(now.UnixNano())/1e9, opts.Outfit, opts.MediaPath, float64(e.Config.TryOnMinutes*60))
	} else {
		e.recordSentMedia(st, now, opts.MediaPath, opts.SceneTag, opts.SelectedAt)
	}
	e.saveState(st)
}

func (e *LifeEngine) pickDefaultOutfit(items []assets.Asset, room, timeSlot, hint string) string {
	var normalItems []assets.Asset
	for _, it := range items {
		if !assets.IsEventAsset(it) {
			normalItems = append(normalItems, it)
		}
	}
	if len(normalItems) == 0 {
		normalItems = items
	}

	candSet := make(map[string]struct{})
	for _, it := range normalItems {
		if it.Room == room && it.TimeSlot == timeSlot && it.Outfit != "" {
			candSet[it.Outfit] = struct{}{}
		}
	}
	candidates := sortedKeys(candSet)

	if timeSlot == "late_night" {
		var lounge []string
		for _, o := range candidates {
			if isLoungeOutfit(o) {
				lounge = append(lounge, o)
			}
		}
		if len(lounge) > 0 {
			if containsStr(lounge, hint) {
				return hint
			}
			return lounge[e.randIntn(len(lounge))]
		}
		if len(candidates) > 0 {
			if containsStr(candidates, hint) {
				return hint
			}
			return candidates[e.randIntn(len(candidates))]
		}
		return "home_pajama"
	}

	if len(candidates) == 0 {
		slotSet := make(map[string]struct{})
		for _, it := range normalItems {
			if it.TimeSlot == timeSlot && it.Outfit != "" {
				slotSet[it.Outfit] = struct{}{}
			}
		}
		candidates = sortedKeys(slotSet)
	}

	var nonChibi []string
	for _, o := range candidates {
		if !strings.HasPrefix(strings.ToLower(o), "chibi_") {
			nonChibi = append(nonChibi, o)
		}
	}
	if len(nonChibi) > 0 {
		if containsStr(nonChibi, hint) {
			return hint
		}
		nonChibiSet := make(map[string]bool, len(nonChibi))
		for _, o := range nonChibi {
			nonChibiSet[o] = true
		}
		coverage := make(map[string]map[string]struct{})
		for _, it := range normalItems {
			if nonChibiSet[it.Outfit] && it.TimeSlot == timeSlot {
				if coverage[it.Outfit] == nil {
					coverage[it.Outfit] = make(map[string]struct{})
				}
				tag := it.SceneTag
				if tag == "" {
					tag = "default"
				}
				coverage[it.Outfit][tag] = struct{}{}
			}
		}
		if len(coverage) > 0 {
			maxCov := 0
			for _, tags := range coverage {
				if len(tags) > maxCov {
					maxCov = len(tags)
				}
			}
			var best []string
			for _, o := range nonChibi {
				if len(coverage[o]) == maxCov {
					best = append(best, o)
				}
			}
			if len(best) > 0 {
				return best[e.randIntn(len(best))]
			}
		}
		return nonChibi[e.randIntn(len(nonChibi))]
	}
	if len(candidates) > 0 {
		return candidates[e.randIntn(len(candidates))]
	}
	allSet := make(map[string]struct{})
	for _, it := range normalItems {
		if it.Outfit != "" {
			allSet[it.Outfit] = struct{}{}
		}
	}
	allOutfits := sortedKeys(allSet)
	if len(allOutfits) > 0 {
		return allOutfits[e.randIntn(len(allOutfits))]
	}
	return "default"
}

func (e *LifeEngine) effectiveWindowLimit(st map[string]any, todayStr string) int {
	base := e.Config.PhotoLimit
	ob := e.Config.OnboardingPhotoLimit
	if ob > base && toString(st["first_seen_date"]) == todayStr && toInt(st["total_photos_sent"], 0) < ob {
		return ob
	}
	return base
}

func (e *LifeEngine) inCooldown(st map[string]any, nowDT time.Time) bool {
	lastISO := strings.TrimSpace(toString(st["last_media_sent_at"]))
	if lastISO == "" || e.Config.CooldownMinutes <= 0 {
		return false
	}
	lastDT, err := time.Parse(time.RFC3339, lastISO)
	if err != nil {
		lastDT, err = time.ParseInLocation("2006-01-02T15:04:05", lastISO, e.TZ)
		if err != nil {
			return false
		}
	}
	elapsed := nowDT.Sub(lastDT).Seconds()
	return elapsed >= 0 && elapsed < float64(e.Config.CooldownMinutes*60)
}

func ruleMatchesContext(rule eventRule, timeSlot string) bool {
	if len(rule.AllowedTimeSlots) > 0 && !containsStr(rule.AllowedTimeSlots, timeSlot) {
		return false
	}
	return true
}

func findEventAssetsForRule(items []assets.Asset, rule eventRule, timeSlot, preferredRoom string) (string, []assets.Asset) {
	allowedRooms := rule.AllowedRooms
	if len(allowedRooms) == 0 {
		allowedRooms = []string{preferredRoom}
	}
	orderedRooms := []string{preferredRoom}
	for _, r := range allowedRooms {
		if r != preferredRoom {
			orderedRooms = append(orderedRooms, r)
		}
	}
	for _, r := range orderedRooms {
		if len(allowedRooms) > 0 && !containsStr(allowedRooms, r) {
			continue
		}
		if timeSlot == "late_night" && r != "home" {
			continue
		}
		if matched := assets.FilterEventAssets(items, rule.EventTag, rule.Guests, r, timeSlot); len(matched) > 0 {
			return r, matched
		}
	}
	for _, r := range orderedRooms {
		if len(allowedRooms) > 0 && !containsStr(allowedRooms, r) {
			continue
		}
		if timeSlot == "late_night" && r != "home" {
			continue
		}
		if matched := assets.FilterEventAssets(items, rule.EventTag, rule.Guests, r, ""); len(matched) > 0 {
			return r, matched
		}
	}
	return preferredRoom, nil
}

func activateEvent(st map[string]any, rule eventRule, room, timeSlot string, ts float64, incrementCount bool) map[string]any {
	ttlSec := float64(rule.TTLMinutes * 60)
	guests := make([]string, len(rule.Guests))
	copy(guests, rule.Guests)
	active := map[string]any{
		"event_tag":    rule.EventTag,
		"display_name": rule.DisplayName,
		"guests":       guests,
		"room":         room,
		"time_slot":    timeSlot,
		"prompt_hint":  rule.PromptHint,
		"triggered_at": ts,
		"expires_at":   ts + ttlSec,
	}
	st["active_event"] = active
	if incrementCount {
		st["daily_event_count"] = toInt(st["daily_event_count"], 0) + 1
	}
	return active
}

func buildPromptContext(
	room, timeSlot, outfit, activity, mediaType string,
	shouldSendImage, isSticky bool,
	activeEvent map[string]any,
	deferSend, declinePhoto, emptyResend bool,
	sentCount int,
	now time.Time,
) string {
	roomCN, ok := roomLabels[room]
	if !ok {
		roomCN = room
	}
	slotCN := formatSlotLabel(timeSlot, now)
	mediaCN := "生活照片"
	if mediaType == "gif" {
		mediaCN = "实况循环动图（GIF）"
	}
	stickyCN := "刚更新的生活状态"
	if isSticky {
		stickyCN = "仍在同一生活状态中"
	}
	sendHint := "当前处于发图冷却期（本次不重复发图），请顺着同一场景、穿搭与动作自然接话。"
	if shouldSendImage {
		sendHint = fmt.Sprintf("本次已附带发送这张%s，请自然结合画面细节回复，严禁提及“状态机/清单/文件夹”。", mediaCN)
	}
	if deferSend {
		if isSticky {
			sendHint = "（此前状态参考；若最新对话已转入新活动请以最新对话为准，只有在本次消息确实附图时才提及附图。）"
		} else {
			sendHint = "请顺着当前场景、穿搭与动作自然接话，只有在本次消息确实附图时才提及附图。"
		}
	}
	if emptyResend {
		sendHint = "刚才还没有发过照片，本次不附图。请按角色性格自然提醒对方刚才还没拍过照，顺着话题聊下去，严禁编造发送失败或提及内部规则。"
	} else if declinePhoto {
		sendHint = fmt.Sprintf(
			"当前场景已分享 %d 张不同的照片，本次不附图。请按角色原有性格，结合眼下的活动自然婉拒这次索图，也可以顺势聊回刚才的话题。不要声称本次已拍照或已发图，严禁提及手机故障、衣柜、不出画或内部规则。",
			sentCount,
		)
	}
	eventLine := ""
	if activeEvent != nil {
		guestsStr := strings.Join(toStringSlice(activeEvent["guests"]), "、")
		guestNote := ""
		if guestsStr != "" {
			guestNote = " | 在场嘉宾：" + guestsStr
		}
		hintNote := strings.TrimSpace(toString(activeEvent["prompt_hint"]))
		eventLine = fmt.Sprintf(" | 特殊事件：%s%s（%s）", toString(activeEvent["display_name"]), guestNote, hintNote)
	}
	return fmt.Sprintf(
		"\n【当前虚拟生活状态】时段：%s | 场景：%s | 穿搭：%s | 动作：%s（%s）%s。%s",
		slotCN, roomCN, outfit, activity, stickyCN, eventLine, sendHint,
	)
}

// EvaluateOptions configures a single LifeEngine.Evaluate call.
type EvaluateOptions struct {
	UserText                 string
	RecordSend               bool
	DeferSend                bool
	ExplicitMediaRequest     bool
	ForceNewPlace            bool
	ForceNewPose             bool
	PreferChibi              bool
	PreferGIF                bool
	SceneHint                string
	OutfitHint               string
	Occasion                 string
	SoftGIF                  bool
	Mode                     string
	AllowSceneOutfitFallback bool
	NowDT                    *time.Time
	NowTS                    *float64
}

// Evaluate selects the current room/outfit/event/asset and builds structured prompt context.
func (e *LifeEngine) Evaluate(opts EvaluateOptions) map[string]any {
	sceneHint := strings.TrimSpace(opts.SceneHint)
	outfitHint := strings.TrimSpace(opts.OutfitHint)
	if sceneHint != "" {
		sceneHint = taxonomy.NormalizeSceneTag(sceneHint)
	}
	now := e.now(opts.NowDT)
	ts := float64(now.UnixNano()) / 1e9
	if opts.NowTS != nil {
		ts = *opts.NowTS
	}
	todayStr := now.Format("2006-01-02")
	slot, homeProb := timeSlotAndHomeProb(now, e.Config)

	items := e.loadAssets()
	st := e.loadState(todayStr)
	resend := resendMediaRe.MatchString(opts.UserText)
	mode := opts.Mode
	if mode == "" {
		mode = wardrobe.Detect(opts.UserText)
	}

	if mode == "context" && (wardrobe.Detect(opts.UserText) == "try_on" || (resend && toString(st["last_mode"]) == "try_on")) {
		return wardrobe.Fact(st, slot, mode, "fitting_request", nil)
	}

	hasAnyPreview := false
	for _, x := range items {
		if wardrobe.IsPreview(x) {
			hasAnyPreview = true
			break
		}
	}
	if (mode == "scene" || mode == "daily") && sceneHint == "mirror" && hasAnyPreview {
		wantsTryOn := outfitHint != "" || wardrobe.Detect(opts.UserText) == "try_on" || IsOutfitChangeQuery(opts.UserText)
		if wantsTryOn {
			mode = "try_on"
		} else {
			currentOutfit := strings.TrimSpace(toString(st["daily_outfit"]))
			hasCurrentMirror := false
			if currentOutfit != "" {
				for _, x := range items {
					if wardrobe.IsPreview(x) && x.Outfit == currentOutfit && x.SceneTag == "mirror" {
						hasCurrentMirror = true
						break
					}
				}
			}
			if hasCurrentMirror {
				mode = "try_on"
				outfitHint = currentOutfit
			} else {
				mode = "daily"
				sceneHint = ""
			}
		}
	}
	if resend && toString(st["last_mode"]) == "try_on" {
		mode = "try_on"
	}

	if mode == "wardrobe" || mode == "try_on" || mode == "wear" {
		wcfg := wardrobe.EvalConfig{
			TryOnMinutes:       e.Config.TryOnMinutes,
			TryOnLimit:         e.Config.TryOnLimit,
			DefaultCharacterID: e.Config.DefaultCharacterID,
		}
		result := wardrobe.Evaluate(
			st, items, slot, mode, outfitHint, opts.UserText, ts, wcfg,
			opts.RecordSend, resend, opts.Occasion, sceneHint, e.Config.CharacterID, e.RNG,
		)
		if mode == "wear" && toBool(result["changes_daily_outfit"]) {
			e.saveState(st)
		}
		if toBool(result["should_send_image"]) && !opts.DeferSend && !resend {
			wardrobe.RecordPreview(st, ts, toString(result["outfit_id"]), toString(result["media_path"]), float64(e.Config.TryOnMinutes*60))
			e.saveState(st)
		}
		return result
	}

	// Filter to non-preview, non-reference daily assets.
	var dailyItems []assets.Asset
	for _, x := range items {
		if !wardrobe.IsPreview(x) && x.OutfitType != "try_on_only" && x.Mode != "reference" {
			dailyItems = append(dailyItems, x)
		}
	}
	items = dailyItems
	if len(items) == 0 {
		return map[string]any{
			"ok":                false,
			"is_sticky":         false,
			"should_send_image": false,
			"media_type":        "image",
			"item_id":           "",
			"room":              "home",
			"time_slot":         slot,
			"daily_outfit":      "",
			"media_path":        nil,
			"activity":          "",
			"active_event":      nil,
			"prompt_context":    "",
			"message":           "生活照图库清单为空或未找到 manifest.json。",
		}
	}

	window, _ := st["photo_window"].(map[string]any)
	used := 0
	if window != nil && toFloat(window["end"]) > ts {
		used = toInt(window["count"], 0)
	}
	if mode == "daily" && (sceneHint != "" || outfitHint != "") {
		mode = "scene"
	}

	explicitMediaReq := opts.ExplicitMediaRequest
	switchedOutfit := false
	if mode == "scene" && !resend {
		if outfitHint != "" {
			outfitHint = wardrobe.Resolve(items, outfitHint)
			if outfitHint == "" {
				return wardrobe.Fact(st, slot, mode, "outfit_unavailable", nil)
			}
		}
		target := toString(st["daily_outfit"])
		if target != "" {
			hasTarget := false
			for _, it := range items {
				if it.TimeSlot == slot && it.Outfit == target && !assets.IsEventAsset(it) {
					hasTarget = true
					break
				}
			}
			if !hasTarget {
				target = ""
				st["daily_outfit"] = ""
			}
		}
		var sceneItems []assets.Asset
		for _, it := range items {
			if assets.IsEventAsset(it) || it.TimeSlot != slot {
				continue
			}
			if slot == "late_night" && (it.Room != "home" || !isLoungeOutfit(it.Outfit)) {
				continue
			}
			if sceneHint != "" && it.SceneTag != sceneHint {
				continue
			}
			if outfitHint != "" && it.Outfit != outfitHint {
				continue
			}
			sceneItems = append(sceneItems, it)
		}
		var candidates []assets.Asset
		if target != "" {
			for _, it := range sceneItems {
				if it.Outfit == target {
					candidates = append(candidates, it)
				}
			}
		} else {
			candidates = sceneItems
		}
		windowLimit := e.effectiveWindowLimit(st, todayStr)
		if len(candidates) == 0 && len(sceneItems) > 0 && target != "" && sceneHint != "" && outfitHint == "" &&
			opts.AllowSceneOutfitFallback && opts.RecordSend && used < windowLimit &&
			(explicitMediaReq || IsExplicitMediaRequest(opts.UserText)) &&
			!(opts.ForceNewPose || changePoseRe.MatchString(opts.UserText) || keepOutfitRe.MatchString(opts.UserText)) {
			candidates = sceneItems
			target = ""
			switchedOutfit = true
		}
		if len(candidates) == 0 {
			return wardrobe.Fact(st, slot, mode, "scene_unavailable", map[string]any{"limit_reached": used >= windowLimit})
		}
		if used >= windowLimit {
			denied := wardrobe.Fact(st, slot, mode, "photo_limit", map[string]any{"limit_reached": true})
			if stSticky, ok := st["sticky_state"].(map[string]any); ok && stSticky != nil {
				if opts.RecordSend && toInt(stSticky["refusal_count"], 0) == 0 && !toBool(stSticky["bonus_sent"]) {
					stSticky["refusal_count"] = 1
					e.saveState(st)
					denied["sister_refusal_trigger"] = true
					if p := toString(stSticky["media_path"]); p != "" {
						denied["sister_parent_path"] = p
					}
				}
			}
			denied["prompt_context"] = fmt.Sprintf(
				"当前窗口已分享 %d 张照片，本次不附图。请按角色性格自然婉拒、说先专心聊会儿天，严禁提及手机故障、衣柜、不出画或系统规则。",
				used,
			)
			return denied
		}
		if target == "" && outfitHint == "" {
			coverage := make(map[string]map[string]struct{})
			for _, it := range items {
				if !assets.IsEventAsset(it) && it.TimeSlot == slot {
					if coverage[it.Outfit] == nil {
						coverage[it.Outfit] = make(map[string]struct{})
					}
					coverage[it.Outfit][it.SceneTag] = struct{}{}
				}
			}
			best := 0
			for _, it := range candidates {
				if c := len(coverage[it.Outfit]); c > best {
					best = c
				}
			}
			var bestCands []assets.Asset
			for _, it := range candidates {
				if len(coverage[it.Outfit]) == best {
					bestCands = append(bestCands, it)
				}
			}
			candidates = bestCands
		}
		items = candidates
		if target != "" {
			outfitHint = target
		} else if outfitHint == "" {
			outfitHint = candidates[e.randIntn(len(candidates))].Outfit
		}
		st["daily_outfit"] = outfitHint
		st["active_event"] = nil
		explicitMediaReq = true
	}

	maxDailyEvents, eventRules := e.loadEventsRules()
	rulesByTag := make(map[string]eventRule, len(eventRules))
	for _, r := range eventRules {
		rulesByTag[r.EventTag] = r
	}

	needsNightOutfit := false
	if slot == "late_night" {
		curOutfit := toString(st["daily_outfit"])
		validNight := isLoungeOutfit(curOutfit)
		if validNight {
			found := false
			for _, it := range items {
				if it.Room == "home" && it.TimeSlot == slot && it.Outfit == curOutfit && !assets.IsEventAsset(it) {
					found = true
					break
				}
			}
			validNight = found
		}
		needsNightOutfit = !validNight
	}

	initialRoom := ""
	if (toString(st["daily_outfit"]) == "" || needsNightOutfit) && !opts.ForceNewPlace && !opts.PreferChibi {
		wantMedia := "image"
		if opts.PreferGIF {
			wantMedia = "gif"
		}
		var candidates []assets.Asset
		for _, it := range items {
			if assets.IsEventAsset(it) || it.TimeSlot != slot || it.MediaType != wantMedia {
				continue
			}
			if slot == "late_night" && (it.Room != "home" || !isLoungeOutfit(it.Outfit)) {
				continue
			}
			if outfitHint != "" && it.Outfit != outfitHint {
				continue
			}
			candidates = append(candidates, it)
		}
		var matches []assets.Asset
		for _, it := range candidates {
			if assets.MatchesAssetKeywords(it, opts.UserText) {
				matches = append(matches, it)
			}
		}
		if len(matches) == 0 && sceneHint != "" {
			for _, it := range candidates {
				if it.SceneTag == sceneHint {
					matches = append(matches, it)
				}
			}
		}
		if len(matches) == 0 && opts.PreferGIF {
			matches = candidates
		}
		if len(matches) > 0 {
			setup := matches[e.randIntn(len(matches))]
			initialRoom = setup.Room
			outfitHint = setup.Outfit
		}
	}

	var room string
	if slot == "late_night" {
		room = "home"
		st["current_room"] = "home"
		if needsNightOutfit {
			st["daily_outfit"] = e.pickDefaultOutfit(items, "home", "late_night", outfitHint)
		}
	} else {
		prevSticky, _ := st["sticky_state"].(map[string]any)
		leavingNight := false
		if toString(prevSticky["time_slot"]) == "late_night" {
			curOutfit := toString(st["daily_outfit"])
			hasSlot := false
			for _, it := range items {
				if it.TimeSlot == slot && it.Outfit == curOutfit {
					hasSlot = true
					break
				}
			}
			leavingNight = !hasSlot
		}
		if toString(st["daily_outfit"]) == "" || leavingNight {
			initRoom := initialRoom
			if initRoom == "" {
				if e.randFloat() < homeProb {
					initRoom = "home"
				} else {
					initRoom = "black_site"
				}
			}
			st["daily_outfit"] = e.pickDefaultOutfit(items, initRoom, slot, outfitHint)
		}
		room = toString(st["current_room"])
		if room == "" {
			room = "home"
		}
	}
	dailyOutfit := toString(st["daily_outfit"])

	// Validate or expire existing active_event
	activeEvent, _ := st["active_event"].(map[string]any)
	if activeEvent != nil {
		evTag := toString(activeEvent["event_tag"])
		evRule, hasRule := rulesByTag[evTag]
		expired := toFloat(activeEvent["expires_at"]) <= ts
		slotDisallowed := hasRule && len(evRule.AllowedTimeSlots) > 0 && !containsStr(evRule.AllowedTimeSlots, slot)
		lateNightCleanup := slot == "late_night" && (!hasRule || !containsStr(evRule.AllowedTimeSlots, "late_night"))
		if expired || slotDisallowed || lateNightCleanup {
			st["active_event"] = nil
			activeEvent = nil
		}
	}

	eventJustTriggered := false
	textLow := strings.ToLower(strings.TrimSpace(opts.UserText))
	resend = resendMediaRe.MatchString(textLow)
	explicitMediaReq = explicitMediaReq || opts.ForceNewPose || IsExplicitMediaRequest(textLow)

	sticky, _ := st["sticky_state"].(map[string]any)
	var anchor *assets.Asset
	if sticky != nil &&
		toFloat(sticky["locked_until"]) > ts &&
		toString(sticky["time_slot"]) == slot &&
		toString(sticky["outfit"]) == dailyOutfit &&
		(slot != "late_night" || toString(sticky["room"]) == "home") &&
		toString(sticky["event_tag"]) == toString(mapField(activeEvent, "event_tag")) {
		stickyItemID := toString(sticky["item_id"])
		stickyMediaPath := toString(sticky["media_path"])
		for i := range items {
			if items[i].ID == stickyItemID && items[i].AbsPath == stickyMediaPath {
				a := items[i]
				anchor = &a
				break
			}
		}
	}

	if mode == "scene" || mode == "context" {
		eventRules = nil
	}
	if textLow != "" && len(eventRules) > 0 && !resend {
		for _, rule := range eventRules {
			if !ruleMatchesContext(rule, slot) {
				continue
			}
			kwMatched := false
			for _, kw := range rule.TriggerKeywords {
				if k := strings.ToLower(kw); k != "" && strings.Contains(textLow, k) {
					kwMatched = true
					break
				}
			}
			if !kwMatched {
				continue
			}
			evRoom, matchedAssets := findEventAssetsForRule(items, rule, slot, room)
			if len(matchedAssets) > 0 {
				alreadySame := activeEvent != nil && toString(activeEvent["event_tag"]) == rule.EventTag
				if alreadySame && anchor != nil {
					break
				}
				activeEvent = activateEvent(st, rule, evRoom, slot, ts, !alreadySame)
				room = evRoom
				eventJustTriggered = true
				break
			}
		}
	}

	var keywordHits []assets.Asset
	if textLow != "" {
		for _, it := range items {
			if !assets.IsEventAsset(it) && assets.MatchesAssetKeywords(it, textLow) {
				keywordHits = append(keywordHits, it)
			}
		}
	}
	assetKwMatched := len(keywordHits) > 0
	inCooldown := e.inCooldown(st, now)

	hasValidSceneHint := false
	if sceneHint != "" {
		for _, it := range items {
			if !assets.IsEventAsset(it) && it.SceneTag == sceneHint && it.TimeSlot == slot && it.Outfit == dailyOutfit &&
				(slot != "late_night" || it.Room == "home") {
				hasValidSceneHint = true
				break
			}
		}
	}

	if activeEvent == nil && initialRoom == "" && !hasValidSceneHint && !assetKwMatched &&
		!(anchor != nil && explicitMediaReq) && len(eventRules) > 0 &&
		toInt(st["daily_event_count"], 0) < maxDailyEvents {
		type ruleCand struct {
			rule eventRule
			room string
		}
		var cands []ruleCand
		for _, rule := range eventRules {
			if rule.Probability <= 0 || !ruleMatchesContext(rule, slot) {
				continue
			}
			evRoom, matched := findEventAssetsForRule(items, rule, slot, room)
			if len(matched) > 0 {
				cands = append(cands, ruleCand{rule: rule, room: evRoom})
			}
		}
		for _, c := range cands {
			if e.randFloat() < c.rule.Probability {
				activeEvent = activateEvent(st, c.rule, c.room, slot, ts, true)
				room = c.room
				eventJustTriggered = true
				break
			}
		}
	}

	sceneHintSwitch := anchor != nil && !resend && hasValidSceneHint && anchor.SceneTag != sceneHint

	// Check sticky reuse
	canReuseSticky := false
	if anchor != nil && !eventJustTriggered && !opts.ForceNewPlace && !sceneHintSwitch {
		if resend {
			canReuseSticky = true
		} else {
			kwOK := len(keywordHits) == 0
			if !kwOK {
				for _, it := range keywordHits {
					if it.ID == anchor.ID || assets.SamePhotoSetup(it, *anchor) {
						kwOK = true
						break
					}
				}
			}
			gifOK := !opts.PreferGIF || anchor.MediaType == "gif"
			chibiOK := !opts.PreferChibi || assets.IsChibi(*anchor)
			canReuseSticky = kwOK && gifOK && chibiOK
		}
	}

	if canReuseSticky {
		sent := sentPathsFromSticky(sticky)
		var last *assets.Asset
		if len(sent) > 0 {
			lastPath := sent[len(sent)-1]
			for i := range items {
				if items[i].AbsPath == lastPath {
					a := items[i]
					last = &a
					break
				}
			}
		}
		current := anchor
		if last != nil {
			current = last
		}
		requested := explicitMediaReq || assetKwMatched || (len(sent) > 0 && wantMoreRe.MatchString(textLow))
		canSend := opts.RecordSend && (requested || (len(sent) == 0 && !inCooldown))
		decline := false
		if canSend && resend {
			canSend = last != nil
			decline = !canSend
		} else if canSend && len(sent) > 0 {
			var alternative *assets.Asset
			if used < e.Config.PhotoLimit {
				pool := keywordHits
				if len(pool) == 0 {
					pool = items
				}
				alternative = assets.PickCompanionPhoto(pool, *anchor, sent, toStringSlice(st["recent_paths"]), e.RNG)
			}
			if alternative != nil {
				current = alternative
			} else {
				canSend = false
				decline = requested
			}
		}

		bonusSister := false
		sisterRefusalTrigger := false
		refusalCount := toInt(sticky["refusal_count"], 0)
		bonusSent := toBool(sticky["bonus_sent"])
		if used >= e.Config.PhotoLimit && !resend {
			canSend = false
			decline = requested && opts.RecordSend
		}
		if decline && opts.RecordSend && !resend && requested && refusalCount >= 1 && !bonusSent {
			// Allow 1 bonus generated sister photo when user insists after first refusal.
			anchorScene := taxonomy.NormalizeSceneTag(anchor.SceneTag)
			for i := range items {
				it := items[i]
				if !strings.HasPrefix(it.ID, "gen_") || it.MediaType != "image" {
					continue
				}
				if it.TimeSlot != slot || it.Room != anchor.Room || it.Outfit != anchor.Outfit {
					continue
				}
				if anchorScene != "" && taxonomy.NormalizeSceneTag(it.SceneTag) != anchorScene {
					continue
				}
				if containsStr(sent, it.AbsPath) {
					continue
				}
				current = &it
				canSend = true
				decline = false
				bonusSister = true
				sticky["bonus_sent"] = true
				break
			}
		}
		if decline && opts.RecordSend && !resend {
			if refusalCount == 0 && !bonusSent {
				sisterRefusalTrigger = true
			}
			sticky["refusal_count"] = refusalCount + 1
		}

		mediaPath := current.AbsPath
		mediaType := current.MediaType
		activity := current.Activity
		if canSend && !opts.DeferSend && !resend {
			e.recordSentMedia(st, now, mediaPath, current.SceneTag, toFloat(sticky["rolled_at"]))
		}
		e.saveState(st)

		stickyRoom := toString(sticky["room"])
		if stickyRoom == "" {
			stickyRoom = room
		}
		stickyScene := toString(sticky["scene_tag"])
		if stickyScene == "" {
			stickyScene = "default"
		}
		sentCount := used
		if len(sent) > sentCount {
			sentCount = len(sent)
		}
		var outMediaPath any = nil
		if canSend {
			outMediaPath = mediaPath
		}
		var outRawPath any = mediaPath
		if decline {
			outRawPath = nil
		}
		promptCtx := buildPromptContext(
			stickyRoom, slot, dailyOutfit, activity, mediaType,
			canSend, true, activeEvent, opts.DeferSend, decline,
			resend && opts.RecordSend && last == nil, sentCount, now,
		)
		if bonusSister {
			promptCtx += "（刚才对方软磨硬泡，你还是拗不过他、现拍了这张照片。请自然顺着这个小插曲回复，严禁提及系统、生图或费用。）"
		}
		out := map[string]any{
			"ok":                true,
			"is_sticky":         true,
			"resend":            resend,
			"should_send_image": canSend,
			"media_type":        mediaType,
			"item_id":           current.ID,
			"room":              stickyRoom,
			"time_slot":         slot,
			"daily_outfit":      dailyOutfit,
			"scene_tag":         stickyScene,
			"media_path":        outMediaPath,
			"raw_media_path":    outRawPath,
			"activity":          activity,
			"active_event":      activeEvent,
			"prompt_context":    promptCtx,
			"message":           "仍在当前状态中：" + activity,
		}
		if sisterRefusalTrigger {
			out["sister_refusal_trigger"] = true
			out["sister_parent_path"] = current.AbsPath
			out["limit_reached"] = used >= e.Config.PhotoLimit
			if used >= e.Config.PhotoLimit {
				out["reason"] = "photo_limit"
			} else {
				out["reason"] = "exhausted"
			}
		}
		if bonusSister {
			out["bonus_sister"] = true
		}
		return out
	}

	// Roll new state
	prevID := toString(mapField(sticky, "item_id"))
	prevRoom := room
	if sticky != nil {
		prevRoom = toString(sticky["room"])
	}
	var normalItems []assets.Asset
	for _, it := range items {
		if !assets.IsEventAsset(it) {
			normalItems = append(normalItems, it)
		}
	}
	roomSource := normalItems
	if len(roomSource) == 0 {
		roomSource = items
	}
	availRoomSet := make(map[string]struct{})
	for _, it := range roomSource {
		r := it.Room
		if r == "" {
			r = "home"
		}
		availRoomSet[r] = struct{}{}
	}
	availableRooms := sortedKeys(availRoomSet)

	var chosenRoom string
	switch {
	case activeEvent != nil:
		chosenRoom = toString(activeEvent["room"])
		if chosenRoom == "" {
			chosenRoom = room
		}
	case slot == "late_night":
		chosenRoom = "home"
	case opts.ForceNewPlace && len(availableRooms) > 1:
		var alt []string
		for _, r := range availableRooms {
			if r != prevRoom {
				alt = append(alt, r)
			}
		}
		if len(alt) > 0 {
			chosenRoom = alt[e.randIntn(len(alt))]
		} else {
			chosenRoom = prevRoom
		}
	case opts.ForceNewPose && containsStr(availableRooms, prevRoom):
		chosenRoom = prevRoom
	case initialRoom != "":
		chosenRoom = initialRoom
	case hasValidSceneHint && !assetKwMatched:
		mSet := make(map[string]struct{})
		for _, it := range normalItems {
			if it.SceneTag == sceneHint && it.TimeSlot == slot && it.Outfit == dailyOutfit {
				mSet[it.Room] = struct{}{}
			}
		}
		mRooms := sortedKeys(mSet)
		if containsStr(mRooms, prevRoom) {
			chosenRoom = prevRoom
		} else if len(mRooms) > 0 {
			chosenRoom = mRooms[e.randIntn(len(mRooms))]
		} else {
			chosenRoom = "home"
		}
	case assetKwMatched:
		kSet := make(map[string]struct{})
		for _, it := range keywordHits {
			kSet[it.Room] = struct{}{}
		}
		kRooms := sortedKeys(kSet)
		chosenRoom = kRooms[e.randIntn(len(kRooms))]
	case opts.PreferGIF:
		gSet := make(map[string]struct{})
		for _, it := range roomSource {
			if assets.IsGIF(it) {
				r := it.Room
				if r == "" {
					r = "home"
				}
				gSet[r] = struct{}{}
			}
		}
		gRooms := sortedKeys(gSet)
		if len(gRooms) > 0 {
			chosenRoom = gRooms[e.randIntn(len(gRooms))]
		} else if containsStr(availableRooms, "black_site") && containsStr(availableRooms, "home") {
			if e.randFloat() < homeProb {
				chosenRoom = "home"
			} else {
				chosenRoom = "black_site"
			}
		} else if len(availableRooms) > 0 {
			chosenRoom = availableRooms[0]
		} else {
			chosenRoom = "home"
		}
	default:
		cSet := make(map[string]struct{})
		for _, it := range normalItems {
			if it.TimeSlot == slot && it.Outfit == dailyOutfit {
				cSet[it.Room] = struct{}{}
			}
		}
		rooms := sortedKeys(cSet)
		if len(rooms) == 0 {
			rooms = availableRooms
		}
		if containsStr(rooms, "black_site") && containsStr(rooms, "home") {
			if e.randFloat() < homeProb {
				chosenRoom = "home"
			} else {
				chosenRoom = "black_site"
			}
		} else if len(rooms) > 0 {
			chosenRoom = rooms[0]
		} else {
			chosenRoom = "home"
		}
	}

	preferPhoto := explicitMediaReq && !(opts.PreferGIF || opts.PreferChibi || assetKwMatched)
	surpriseGIF := opts.PreferGIF || (!preferPhoto && !opts.PreferChibi && e.randFloat() < 0.25)
	if surpriseGIF && !opts.PreferGIF && sceneHint != "" && !opts.SoftGIF {
		hasSceneMatch := false
		for _, it := range items {
			if it.Room == chosenRoom && it.TimeSlot == slot && it.Outfit == dailyOutfit &&
				it.SceneTag == sceneHint && !assets.IsEventAsset(it) {
				hasSceneMatch = true
				break
			}
		}
		surpriseGIF = !hasSceneMatch
	}

	excludeID := prevID
	if assetKwMatched {
		excludeID = ""
	}
	chosen := assets.PickAsset(items, assets.PickOptions{
		Room:                   chosenRoom,
		TimeSlot:               slot,
		DailyOutfit:            dailyOutfit,
		CharacterID:            e.Config.CharacterID,
		RecentPaths:            toStringSlice(st["recent_paths"]),
		RecentSceneTags:        toStringSlice(st["recent_scene_tags"]),
		PreferChibi:            opts.PreferChibi,
		PreferGIF:              surpriseGIF,
		PreferPhoto:            preferPhoto,
		SceneHint:              sceneHint,
		OutfitHint:             outfitHint,
		SoftGIF:                opts.SoftGIF,
		ExcludeItemID:          excludeID,
		AllowCrossRoomFallback: slot != "late_night",
		ActiveEventTag:         toString(mapField(activeEvent, "event_tag")),
		ActiveGuests:           toStringSlice(mapField(activeEvent, "guests")),
		UserText:               opts.UserText,
		RNG:                    e.RNG,
	})
	if chosen == nil {
		e.saveState(st)
		return map[string]any{
			"ok":                false,
			"is_sticky":         false,
			"should_send_image": false,
			"media_type":        "image",
			"item_id":           "",
			"room":              chosenRoom,
			"time_slot":         slot,
			"daily_outfit":      dailyOutfit,
			"media_path":        nil,
			"activity":          "",
			"active_event":      activeEvent,
			"prompt_context":    "",
			"message":           "未找到可用生活照。",
		}
	}

	pickedOutfit := chosen.Outfit
	if pickedOutfit == "" {
		pickedOutfit = dailyOutfit
	}
	if slot == "late_night" && isLoungeOutfit(pickedOutfit) {
		dailyOutfit = pickedOutfit
		st["daily_outfit"] = dailyOutfit
	} else if slot == "late_night" && isLoungeOutfit(dailyOutfit) && !isLoungeOutfit(pickedOutfit) {
		e.saveState(st)
		m := mode
		if m == "" {
			m = "daily"
		}
		return wardrobe.Fact(st, slot, m, "scene_unavailable", nil)
	}

	mediaPath := chosen.AbsPath
	mediaType := chosen.MediaType
	activity := chosen.Activity
	sceneTag := chosen.SceneTag
	if sceneTag == "" {
		sceneTag = "default"
	}

	// Preserve existing photo_window expiry when switching scenes so scene_hint never resets photo quota.
	inheritedLockedUntil := ts + float64(e.Config.StickyTTLSeconds)
	if used > 0 && window != nil {
		inheritedLockedUntil = toFloat(window["end"])
	}
	inheritedRolledAt := ts
	windowLimitReached := used >= e.effectiveWindowLimit(st, todayStr)

	canSend := !windowLimitReached && opts.RecordSend && !resend &&
		(explicitMediaReq || eventJustTriggered || assetKwMatched || !inCooldown)
	declineOnSwitch := windowLimitReached && (explicitMediaReq || assetKwMatched)

	st["current_room"] = chosen.Room
	st["recent_event"] = map[string]any{
		"asset_id":  chosen.ID,
		"activity":  activity,
		"time_slot": slot,
		"event_tag": toString(mapField(activeEvent, "event_tag")),
	}
	st["sticky_state"] = map[string]any{
		"item_id":      chosen.ID,
		"room":         chosen.Room,
		"time_slot":    slot,
		"media_path":   mediaPath,
		"media_type":   mediaType,
		"activity":     activity,
		"outfit":       dailyOutfit,
		"scene_tag":    sceneTag,
		"event_tag":    toString(mapField(activeEvent, "event_tag")),
		"rolled_at":    inheritedRolledAt,
		"locked_until": inheritedLockedUntil,
		"photo_sent":   false,
		"sent_paths":   []string{},
	}
	if canSend && !opts.DeferSend {
		e.recordSentMedia(st, now, mediaPath, sceneTag, inheritedRolledAt)
	}
	e.saveState(st)

	promptCtx := buildPromptContext(
		chosen.Room, slot, dailyOutfit, activity, mediaType,
		canSend, false, activeEvent, opts.DeferSend,
		(resend && opts.RecordSend) || declineOnSwitch,
		resend && opts.RecordSend,
		used, now,
	)
	if switchedOutfit {
		name := chosen.OutfitName
		if name == "" {
			name = dailyOutfit
		}
		promptCtx += fmt.Sprintf("（为方便当前活动已顺手换上%s，可自然带出一句换衣服的细节。）", name)
	}

	var outMediaPath any = nil
	if canSend {
		outMediaPath = mediaPath
	}
	var outRawPath any = mediaPath
	if resend {
		outRawPath = nil
	}
	return map[string]any{
		"ok":                true,
		"is_sticky":         false,
		"should_send_image": canSend,
		"media_type":        mediaType,
		"item_id":           chosen.ID,
		"room":              chosen.Room,
		"time_slot":         slot,
		"daily_outfit":      dailyOutfit,
		"scene_tag":         sceneTag,
		"media_path":        outMediaPath,
		"raw_media_path":    outRawPath,
		"activity":          activity,
		"active_event":      activeEvent,
		"prompt_context":    promptCtx,
		"message":           "已抽取当前生活状态：" + activity,
	}
}

func mapField(m map[string]any, key string) any {
	if m == nil {
		return nil
	}
	return m[key]
}

func toString(v any) string {
	s, _ := v.(string)
	return s
}

func toBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	default:
		return 0
	}
}

func toInt(v any, def int) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	default:
		return def
	}
}

func toStringSlice(v any) []string {
	switch list := v.(type) {
	case []string:
		out := make([]string, 0, len(list))
		for _, s := range list {
			if t := strings.TrimSpace(s); t != "" {
				out = append(out, t)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(list))
		for _, elem := range list {
			if s, ok := elem.(string); ok {
				if t := strings.TrimSpace(s); t != "" {
					out = append(out, t)
				}
			}
		}
		return out
	default:
		return nil
	}
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func containsStr(slice []string, target string) bool {
	if target == "" {
		return false
	}
	for _, s := range slice {
		if s == target {
			return true
		}
	}
	return false
}
