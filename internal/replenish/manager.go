package replenish

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/frameless-lab/tokilife/internal/assets"
	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/imagegen"
	"github.com/frameless-lab/tokilife/internal/media"
	"github.com/frameless-lab/tokilife/internal/server"
	"github.com/frameless-lab/tokilife/internal/taxonomy"
	"github.com/frameless-lab/tokilife/internal/wardrobe"
)

const (
	RepeatSceneThreshold       = 2
	defaultWorkerCount         = 2
	defaultQueueSize           = 16
	defaultShutdownWait        = 10 * time.Second
	DefaultWaitInflightTimeout = 6500 * time.Millisecond
)

var (
	safeTokenRe    = regexp.MustCompile(`[^A-Za-z0-9_\-]+`)
	selfieIntentRe = regexp.MustCompile(`(?i)自拍|看镜头|正脸|看看你的脸|拍张正脸|拍个自拍|selfie`)
)

func sceneTagChinese(tag string) string {
	switch tag {
	case "desk":
		return "书桌旁"
	case "balcony":
		return "阳台边"
	case "kitchen":
		return "厨房里"
	case "sofa":
		return "沙发边"
	case "bed":
		return "床边"
	case "dining":
		return "餐桌旁"
	case "gaming":
		return "电脑桌前"
	case "chores":
		return "家里"
	case "mirror":
		return "全身镜前"
	default:
		return "房间里"
	}
}

// ProviderFactory builds an imagegen.Provider for a given model and API key.
type ProviderFactory func(model, apiKey string) (imagegen.Provider, error)

// Options configures Manager construction.
type Options struct {
	SettingsPath    string
	SettingsStore   *config.LocalSettingsStore
	ProviderName    string
	ProviderConfig  *imagegen.ProvidersConfigFile
	ProviderFactory ProviderFactory
	HTTPClient      *http.Client
	WorkerCount     int
	QueueSize       int
	ShutdownTimeout time.Duration
	MinImageDim     int
	Logger          *slog.Logger
}

type shotPlan struct {
	Task         map[string]any
	CharacterRef string
	SceneRef     string
	Peers        []string
	StyleRef     string
}

type workerJob struct {
	Plan     shotPlan
	APIKey   string
	Approved config.ReplenishConfig
}

// Manager implements server.ReplenishService with a bounded Worker Pool,
// keyed concurrency deduplication (singleflight + inflight set), pure Go dHash filtering,
// and graceful shutdown.
type Manager struct {
	cfg             *config.ServiceConfig
	settings        *config.LocalSettingsStore
	statePath       string
	keyEnv          string
	providerName    string
	providerCfg     *imagegen.ProvidersConfigFile
	providerFactory ProviderFactory
	httpClient      *http.Client
	minImageDim     int
	shutdownTimeout time.Duration
	logger          *slog.Logger

	mu       sync.Mutex
	inflight map[string]chan struct{}
	sfGroup  singleflight.Group
	closed   bool

	ctx    context.Context
	cancel context.CancelFunc
	jobs   chan workerJob
	wg     sync.WaitGroup
}

// NewManager creates and starts a bounded Worker Pool replenishment manager.
func NewManager(cfg *config.ServiceConfig, opts Options) (*Manager, error) {
	statePath, err := cfg.ManagedPath("replenish_state.json")
	if err != nil {
		return nil, err
	}
	settingsStore := opts.SettingsStore
	if settingsStore == nil {
		settingsPath := opts.SettingsPath
		if settingsPath == "" {
			settingsPath = filepath.Join(cfg.DataDir, ".local_settings.json")
		}
		settingsStore = config.NewLocalSettingsStore(settingsPath)
	}
	provName := opts.ProviderName
	if provName == "" {
		provName = config.SeedreamProvider
	}
	provCfg := opts.ProviderConfig
	if provCfg == nil {
		provCfg, _ = imagegen.LoadProviderConfig("")
	}
	workers := opts.WorkerCount
	if workers < 1 {
		workers = defaultWorkerCount
	}
	qSize := opts.QueueSize
	if qSize < 1 {
		qSize = defaultQueueSize
	}
	minDim := opts.MinImageDim
	if minDim <= 0 {
		minDim = 512
	}
	shutdownWait := opts.ShutdownTimeout
	if shutdownWait <= 0 {
		shutdownWait = defaultShutdownWait
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}

	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		cfg:             cfg,
		settings:        settingsStore,
		statePath:       statePath,
		keyEnv:          "ARK_API_KEY",
		providerName:    provName,
		providerCfg:     provCfg,
		providerFactory: opts.ProviderFactory,
		httpClient:      opts.HTTPClient,
		minImageDim:     minDim,
		shutdownTimeout: shutdownWait,
		logger:          logger,
		inflight:        make(map[string]chan struct{}),
		ctx:             ctx,
		cancel:          cancel,
		jobs:            make(chan workerJob, qSize),
	}

	for i := 0; i < workers; i++ {
		m.wg.Add(1)
		go m.workerLoop()
	}
	return m, nil
}

func (m *Manager) workerLoop() {
	defer m.wg.Done()
	for job := range m.jobs {
		gapKey, _ := job.Plan.Task["gap_key"].(string)
		_, _, _ = m.sfGroup.Do(gapKey, func() (any, error) {
			m.executeTask(job.Plan, job.APIKey, job.Approved)
			return nil, nil
		})
	}
}

// Shutdown stops accepting new tasks, cancels in-flight cloud calls, and waits for workers
// up to ShutdownTimeout so no half-written manifest files are left behind.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	close(m.jobs)
	m.mu.Unlock()

	m.cancel()

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(m.shutdownTimeout):
		m.logger.Warn("replenish shutdown timed out waiting for workers")
	}
}

func (m *Manager) createDriver(model, apiKey string) (imagegen.Provider, error) {
	if m.providerFactory != nil {
		return m.providerFactory(model, apiKey)
	}
	cfgCopy := *m.providerCfg
	cfgCopy.Providers = make(map[string]imagegen.ProviderConfig, len(m.providerCfg.Providers))
	for k, v := range m.providerCfg.Providers {
		cfgCopy.Providers[k] = v
	}
	pc := cfgCopy.Providers[m.providerName]
	pc.MaxRetries = -1 // A lost reply may still have incurred a charge.
	if apiKey != "" {
		pc.APIKey = apiKey
	}
	cfgCopy.Providers[m.providerName] = pc
	var opts []imagegen.ProviderOption
	if m.httpClient != nil {
		opts = append(opts, imagegen.WithHTTPClient(m.httpClient))
	}
	return imagegen.CreateProvider(m.providerName, &cfgCopy, model, opts...)
}

func (m *Manager) loadStateUnlocked() map[string]any {
	today := time.Now().Format("2006-01-02")
	var raw map[string]any
	if data, err := os.ReadFile(m.statePath); err == nil {
		data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
		_ = json.Unmarshal(data, &raw)
	}
	if raw == nil {
		raw = make(map[string]any)
	}
	if dateStr, _ := raw["date"].(string); dateStr != today {
		sceneHits, _ := raw["scene_hits"].(map[string]any)
		if sceneHits == nil {
			sceneHits = map[string]any{}
		}
		raw = map[string]any{
			"date":                today,
			"daily_count":         0,
			"daily_spent_cny":     0.0,
			"last_triggered_at":   toFloat64(raw["last_triggered_at"]),
			"recent_triggered_at": sliceTail(raw["recent_triggered_at"], 10),
			"recent_tasks":        sliceTail(raw["recent_tasks"], 20),
			"scene_hits":          sceneHits,
			"missing_plates":      sliceTail(raw["missing_plates"], 20),
		}
	}
	if _, ok := raw["daily_count"]; !ok {
		raw["daily_count"] = 0
	}
	if _, ok := raw["daily_spent_cny"]; !ok {
		raw["daily_spent_cny"] = 0.0
	}
	if _, ok := raw["last_triggered_at"]; !ok {
		raw["last_triggered_at"] = 0.0
	}
	if _, ok := raw["recent_triggered_at"]; !ok {
		raw["recent_triggered_at"] = []any{}
	}
	if _, ok := raw["recent_tasks"]; !ok {
		raw["recent_tasks"] = []any{}
	}
	if _, ok := raw["scene_hits"]; !ok {
		raw["scene_hits"] = map[string]any{}
	}
	if _, ok := raw["missing_plates"]; !ok {
		raw["missing_plates"] = []any{}
	}
	return raw
}

func (m *Manager) saveStateUnlocked(st map[string]any) error {
	st["recent_tasks"] = sliceTail(st["recent_tasks"], 20)
	if hits, ok := st["scene_hits"].(map[string]any); ok && len(hits) > 500 {
		keys := make([]string, 0, len(hits))
		for k := range hits {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		trimmed := make(map[string]any, 500)
		for _, k := range keys[len(keys)-500:] {
			trimmed[k] = hits[k]
		}
		st["scene_hits"] = trimmed
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(st); err != nil {
		return err
	}
	return media.WriteBytesAtomic(m.statePath, buf.Bytes())
}

// BuildGapKey constructs the canonical deduplication and inflight lookup key.
func BuildGapKey(characterID, ownerID, mode, timeSlot, sceneTag, outfit string) string {
	return taxonomy.GapKey(characterID, ownerID, mode, timeSlot, sceneTag, outfit)
}

// WaitInflight blocks until the in-flight job for gapKey finishes, timeout elapses, or ctx is cancelled.
// It reports whether an active job existed (inflight) and whether it finished before timeout/cancellation (completed).
func (m *Manager) WaitInflight(ctx context.Context, gapKey string, timeout time.Duration) (inflight bool, completed bool) {
	if gapKey == "" {
		return false, false
	}
	m.mu.Lock()
	ch, active := m.inflight[gapKey]
	m.mu.Unlock()
	if !active || ch == nil {
		return false, false
	}
	if timeout <= 0 {
		return true, false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
		return true, true
	case <-timer.C:
		return true, false
	case <-ctx.Done():
		return true, false
	}
}

// StatusSnapshot implements server.ReplenishService.
func (m *Manager) StatusSnapshot() map[string]any {
	key, source, _ := m.settings.EffectiveKey(m.keyEnv, config.SeedreamProvider)
	repCfg, _ := m.settings.EffectiveReplenishConfig(m.keyEnv)

	m.mu.Lock()
	st := m.loadStateUnlocked()
	inflight := len(m.inflight)
	m.mu.Unlock()

	now := float64(time.Now().UnixNano()) / 1e9
	var recent []float64
	if rawTrig, ok := st["recent_triggered_at"].([]any); ok {
		for _, elem := range rawTrig {
			t := toFloat64(elem)
			if now-t < 1800 {
				recent = append(recent, t)
			}
		}
	}
	sort.Float64s(recent)

	lastTrig := toFloat64(st["last_triggered_at"])
	ready := math.Max(now, lastTrig+float64(repCfg.MinIntervalMinutes*60))
	if len(recent) >= 2 {
		ready = math.Max(ready, recent[len(recent)-2]+1800)
	}
	dailyCount := toInt(st["daily_count"])
	dailySpent := toFloat64(st["daily_spent_cny"])
	if dailyCount >= repCfg.MaxDailyCount || dailySpent >= repCfg.MaxDailyCNY {
		nowLocal := time.Now()
		tomorrow := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day()+1, 0, 0, 0, 0, nowLocal.Location())
		ready = math.Max(ready, float64(tomorrow.Unix()))
	}

	masked := ""
	if key != "" {
		if len(key) > 4 {
			masked = "****" + key[len(key)-4:]
		} else {
			masked = "****"
		}
	}

	var earliestAt any = nil
	if repCfg.Enabled && key != "" {
		earliestAt = ready
	}

	missingPlates, _ := st["missing_plates"].([]any)
	if missingPlates == nil {
		missingPlates = []any{}
	}

	return map[string]any{
		"has_api_key":    key != "",
		"api_key_masked": masked,
		"api_key_source": source,
		"config":         repCfg,
		"today": map[string]any{
			"date":              st["date"],
			"count":             dailyCount,
			"spent_cny":         math.Round(dailySpent*10000) / 10000,
			"inflight":          inflight,
			"earliest_at":       earliestAt,
			"last_triggered_at": lastTrig,
		},
		"recent_tasks":   sliceTail(st["recent_tasks"], 10),
		"missing_plates": missingPlates,
	}
}

type gapSpec struct {
	Mode          string
	Room          string
	TimeSlot      string
	Outfit        string
	SceneTag      string
	ExistingCount int
	ReasonKind    string
	CameraMode    string // "candid" (default), "pov", or "selfie"
	ParentPath    string // Single anchor image path for sister_refusal
}

var povFriendlyScenes = map[string]bool{
	"desk":    true,
	"balcony": true,
	"kitchen": true,
	"sofa":    true,
	"dining":  true,
}

func chooseCameraMode(mode, room, timeSlot, outfit, sceneTag, userText string, existingCount int, catalog map[string]assets.Asset) string {
	if mode == "try_on" || selfieIntentRe.MatchString(userText) {
		return "selfie"
	}
	if existingCount >= 1 && povFriendlyScenes[sceneTag] {
		hasPOV := false
		for _, it := range catalog {
			if it.MediaType != "image" || it.Mode == "try_on" {
				continue
			}
			if it.Room == room && it.TimeSlot == timeSlot && it.Outfit == outfit && taxonomy.NormalizeSceneTag(it.SceneTag) == sceneTag {
				for _, tag := range it.Tags {
					if strings.EqualFold(tag, "pov") {
						hasPOV = true
						break
					}
				}
			}
			if hasPOV {
				break
			}
		}
		if !hasPOV {
			return "pov"
		}
	}
	return "candid"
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

func detectGap(req server.ReplenishGapRequest) *gapSpec {
	res := req.Result
	sisterRefusal := toBool(res["sister_refusal_trigger"])
	if toBool(res["resend"]) || (!sisterRefusal && toBool(res["limit_reached"])) || (res["blocking_delivery_id"] != nil && res["blocking_delivery_id"] != "") {
		return nil
	}
	reason := strings.ToLower(strings.TrimSpace(asString(res["reason"])))
	if reason == "" {
		reason = strings.ToLower(strings.TrimSpace(asString(res["skip_reason"])))
	}
	shouldSend := toBool(res["should_send_image"])
	if !shouldSend && !sisterRefusal && reason != "scene_unavailable" && reason != "exhausted" && reason != "no_second" && reason != "no_asset" {
		return nil
	}

	mode := "daily"
	if req.ReqMode == "try_on" || asString(res["mode"]) == "try_on" {
		mode = "try_on"
	}
	room := strings.TrimSpace(asString(res["room"]))
	if room == "" {
		room = "home"
	}
	timeSlot := strings.TrimSpace(asString(res["time_slot"]))
	if timeSlot == "" {
		timeSlot = "day"
	}
	outfit := asString(res["outfit_id"])
	if outfit == "" {
		outfit = asString(res["daily_outfit"])
	}
	if req.OutfitHint != "" && reason == "scene_unavailable" {
		catItems := make([]assets.Asset, 0, len(req.Catalog))
		for _, it := range req.Catalog {
			catItems = append(catItems, it)
		}
		if resolved := wardrobe.Resolve(catItems, req.OutfitHint); resolved != "" {
			outfit = resolved
		}
	}

	rawScene := asString(res["scene_tag"])
	if mode == "try_on" {
		rawScene = "mirror"
	} else if rawScene == "" {
		rawScene = req.SceneHint
	}
	sceneTag := ""
	if rawScene != "" {
		sceneTag = taxonomy.NormalizeSceneTag(rawScene, "")
	}
	if outfit == "" || sceneTag == "" || sceneTag == "default" {
		return nil
	}
	// Match state engine late_night rule: daily/scene mode only serves home + lounge outfits.
	if mode != "try_on" && timeSlot == "late_night" && (room != "home" || !isLoungeOutfit(outfit)) {
		return nil
	}

	matchCount := 0
	for _, it := range req.Catalog {
		if it.MediaType != "image" || it.Outfit != outfit {
			continue
		}
		if mode == "try_on" {
			if it.Mode == "try_on" {
				matchCount++
			}
		} else {
			if it.Mode != "try_on" && it.Room == room && it.TimeSlot == timeSlot && taxonomy.NormalizeSceneTag(it.SceneTag) == sceneTag {
				matchCount++
			}
		}
	}

	noImageGap := !shouldSend && !sisterRefusal && (matchCount == 0 || strings.Contains(reason, "empty") ||
		strings.Contains(reason, "no_asset") || strings.Contains(reason, "exhausted") || strings.Contains(reason, "no_second"))
	thinSliceGap := shouldSend && matchCount == 1
	if !sisterRefusal && !noImageGap && !thinSliceGap {
		return nil
	}

	reasonKind := "repeat_scene"
	if sisterRefusal {
		reasonKind = "sister_refusal"
	} else if noImageGap {
		reasonKind = "missing_scene"
	}
	cameraMode := chooseCameraMode(mode, room, timeSlot, outfit, sceneTag, req.UserText, matchCount, req.Catalog)
	return &gapSpec{
		Mode:          mode,
		Room:          room,
		TimeSlot:      timeSlot,
		Outfit:        outfit,
		SceneTag:      sceneTag,
		ExistingCount: matchCount,
		ReasonKind:    reasonKind,
		CameraMode:    cameraMode,
		ParentPath:    asString(res["sister_parent_path"]),
	}
}

func (m *Manager) selectReferences(characterID string, catalog map[string]assets.Asset, outfit, timeSlot, sceneTag, mode string) (refChar, refScene string, plateFallback bool, refStyle string) {
	libPaths, _ := m.settings.EffectiveLibraryPaths()
	lib := ScanLocalLibrary(libPaths)
	defaultCID := m.cfg.DefaultCharacterID()
	charState, _ := m.settings.EffectiveCharactersState(defaultCID)
	profile := charState.Characters[characterID]
	_, isStaticChar := m.cfg.Characters[characterID]
	isCustomChar := characterID != defaultCID && !isStaticChar

	// 0. Character-specific style anchor
	if rawStyle := strings.TrimSpace(profile.StyleAnchor); rawStyle != "" {
		if isFile(rawStyle) {
			if abs, err := filepath.Abs(rawStyle); err == nil {
				refStyle = abs
			}
		}
	}

	// 1. Character/outfit reference (图1)
	if rawRef := strings.TrimSpace(profile.ReferenceImage); rawRef != "" {
		if isFile(rawRef) {
			if abs, err := filepath.Abs(rawRef); err == nil {
				refChar = abs
			}
		}
	}
	if refChar == "" && !isCustomChar {
		outfitPrefix := outfit
		if idx := strings.Index(outfit, "_"); idx > 0 {
			outfitPrefix = outfit[:idx]
		}
		for _, item := range lib.Outfits {
			nameLow := strings.ToLower(item.Name)
			if outfit != "" && (strings.HasPrefix(nameLow, strings.ToLower(outfit)) || (isDigits(outfitPrefix) && strings.HasPrefix(item.Name, outfitPrefix+"_"))) {
				if isFile(item.Path) {
					refChar = item.Path
					break
				}
			}
		}
	}
	if refChar == "" && !isCustomChar {
		for _, item := range lib.Characters {
			if item.Category == "fullbody" && isFile(item.Path) {
				refChar = item.Path
				break
			}
		}
	}
	if refChar == "" && !isCustomChar {
		for _, item := range lib.Characters {
			if isFile(item.Path) {
				refChar = item.Path
				break
			}
		}
	}
	if refChar == "" {
		// Fallback to same-character catalog image
		keys := sortedCatalogKeys(catalog)
		for _, k := range keys {
			it := catalog[k]
			if it.Outfit == outfit && it.MediaType == "image" && isFile(it.AbsPath) {
				refChar = it.AbsPath
				break
			}
		}
		if refChar == "" {
			for _, k := range keys {
				it := catalog[k]
				if it.MediaType == "image" && isFile(it.AbsPath) {
					refChar = it.AbsPath
					break
				}
			}
		}
	}

	// 2. 2D scene plate reference (图2)
	normTag := taxonomy.NormalizeSceneTag(sceneTag)
	if mode == "try_on" {
		normTag = "mirror"
	}
	var validScenes []LocalRefItem
	for _, s := range lib.Scenes {
		if isFile(s.Path) {
			validScenes = append(validScenes, s)
		}
	}

	if mode == "try_on" {
		var tryOnScenes []LocalRefItem
		for _, s := range validScenes {
			if s.Category == "try_on" {
				tryOnScenes = append(tryOnScenes, s)
			}
		}
		for _, s := range tryOnScenes {
			if s.TimeSlot == timeSlot && taxonomy.NormalizeSceneTag(s.SceneTag) == "mirror" {
				refScene = s.Path
				break
			}
		}
		if refScene == "" && len(tryOnScenes) > 0 {
			fallbackPath := ""
			for _, s := range tryOnScenes {
				if s.TimeSlot == "any" {
					fallbackPath = s.Path
					break
				}
			}
			if fallbackPath == "" {
				fallbackPath = tryOnScenes[0].Path
			}
			refScene = fallbackPath
			plateFallback = timeSlot == "evening" || timeSlot == "late_night"
		}
	} else {
		for _, s := range validScenes {
			if s.Category == timeSlot && s.TimeSlot == timeSlot && taxonomy.NormalizeSceneTag(s.SceneTag) == normTag {
				refScene = s.Path
				break
			}
		}
	}
	return refChar, refScene, plateFallback, refStyle
}

func (m *Manager) prepareShot(characterID, ownerID string, gap *gapSpec, catalog map[string]assets.Asset, repCfg config.ReplenishConfig) *shotPlan {
	model := config.NormalizeGenerationModel(repCfg.Model)
	// Unified 3:4 vertical framing (1086x1448) matching V1 starter pack life & try-on photos.
	size := "1086x1448"
	driver, err := m.createDriver(model, "")
	if err != nil {
		return nil
	}
	refCount := 2
	if gap.ReasonKind == "sister_refusal" && gap.ParentPath != "" {
		refCount = 1
	}
	est, err := driver.EstimateCost(1, size, false, refCount)
	if err != nil || math.IsNaN(est.UnitPriceCNY) || math.IsInf(est.UnitPriceCNY, 0) || est.UnitPriceCNY <= 0 {
		return nil
	}

	var refChar, refScene, refStyle string
	var plateFallback bool
	if gap.ReasonKind == "sister_refusal" && gap.ParentPath != "" && isFile(gap.ParentPath) {
		refChar = gap.ParentPath
	} else {
		refChar, refScene, plateFallback, refStyle = m.selectReferences(characterID, catalog, gap.Outfit, gap.TimeSlot, gap.SceneTag, gap.Mode)
		plate := map[string]any{
			"mode":      gap.Mode,
			"time_slot": gap.TimeSlot,
			"scene_tag": gap.SceneTag,
		}
		if refScene == "" {
			m.mu.Lock()
			st := m.loadStateUnlocked()
			missing, _ := st["missing_plates"].([]any)
			if !containsPlate(missing, plate) {
				missing = append(missing, plate)
				if len(missing) > 20 {
					missing = missing[len(missing)-20:]
				}
				st["missing_plates"] = missing
				_ = m.saveStateUnlocked(st)
			}
			m.mu.Unlock()
			return nil
		}
	}
	if refChar == "" {
		return nil
	}

	reasonLabel := "缺图补拍"
	if gap.ReasonKind == "repeat_scene" {
		reasonLabel = "重复场景姐妹图"
	} else if gap.ReasonKind == "sister_refusal" {
		reasonLabel = "被你磨得没办法 · 偷偷现拍了一张"
	}
	gapKey := BuildGapKey(characterID, ownerID, gap.Mode, gap.TimeSlot, gap.SceneTag, gap.Outfit)
	task := map[string]any{
		"task_id":              randomHex6(),
		"gap_key":              gapKey,
		"character_id":         characterID,
		"owner_id":             ownerID,
		"mode":                 gap.Mode,
		"time_slot":            gap.TimeSlot,
		"scene_tag":            gap.SceneTag,
		"room":                 gap.Room,
		"outfit":               gap.Outfit,
		"reason_kind":          gap.ReasonKind,
		"reason_label":         reasonLabel,
		"camera_mode":          gap.CameraMode,
		"model":                model,
		"size":                 size,
		"estimated_cny":        est.UnitPriceCNY,
		"scene_plate_fallback": plateFallback,
		"has_style_anchor":     refStyle != "",
		"status":               "queued",
		"created_at":           time.Now().UTC().Format(time.RFC3339Nano),
	}

	var peers []string
	seenPeer := make(map[string]struct{})
	for _, k := range sortedCatalogKeys(catalog) {
		it := catalog[k]
		if it.MediaType == "image" && it.Outfit == gap.Outfit && it.SceneTag == gap.SceneTag && isFile(it.AbsPath) {
			if _, ok := seenPeer[it.AbsPath]; !ok {
				seenPeer[it.AbsPath] = struct{}{}
				peers = append(peers, it.AbsPath)
			}
		}
	}
	if gap.ReasonKind == "sister_refusal" && gap.ParentPath != "" && isFile(gap.ParentPath) {
		if _, ok := seenPeer[gap.ParentPath]; !ok {
			peers = append(peers, gap.ParentPath)
		}
	}
	return &shotPlan{
		Task:         task,
		CharacterRef: refChar,
		SceneRef:     refScene,
		Peers:        peers,
		StyleRef:     refStyle,
	}
}

func (m *Manager) reserveBudgetUnlocked(task map[string]any, repCfg config.ReplenishConfig, prev map[string]any) map[string]any {
	gapKey, _ := task["gap_key"].(string)
	if _, active := m.inflight[gapKey]; active {
		return nil
	}
	now := float64(time.Now().UnixNano()) / 1e9
	spent := toFloat64(prev["daily_spent_cny"]) + toFloat64(task["estimated_cny"])
	if toInt(prev["daily_count"]) >= repCfg.MaxDailyCount || spent > repCfg.MaxDailyCNY+1e-6 {
		return nil
	}
	lastTrig := toFloat64(prev["last_triggered_at"])
	if lastTrig > 0 && now-lastTrig < float64(repCfg.MinIntervalMinutes*60) {
		return nil
	}
	var recent []any
	if rawTrig, ok := prev["recent_triggered_at"].([]any); ok {
		for _, elem := range rawTrig {
			t := toFloat64(elem)
			if now-t < 1800 {
				recent = append(recent, t)
			}
		}
	}
	if len(recent) >= 2 {
		return nil
	}

	st := make(map[string]any, len(prev))
	for k, v := range prev {
		st[k] = v
	}
	st["last_triggered_at"] = now
	st["recent_triggered_at"] = append(recent, now)
	st["daily_count"] = toInt(prev["daily_count"]) + 1
	st["daily_spent_cny"] = math.Round(spent*10000) / 10000

	prevTasks, _ := prev["recent_tasks"].([]any)
	nextTasks := make([]any, len(prevTasks), len(prevTasks)+1)
	copy(nextTasks, prevTasks)
	nextTasks = append(nextTasks, task)
	st["recent_tasks"] = nextTasks

	// Remove resolved plate from missing_plates if present.
	if mp, ok := prev["missing_plates"].([]any); ok {
		var kept []any
		for _, elem := range mp {
			pm, ok := elem.(map[string]any)
			if !ok {
				continue
			}
			if asString(pm["mode"]) == asString(task["mode"]) &&
				asString(pm["time_slot"]) == asString(task["time_slot"]) &&
				asString(pm["scene_tag"]) == asString(task["scene_tag"]) {
				continue
			}
			kept = append(kept, pm)
		}
		if kept == nil {
			kept = []any{}
		}
		st["missing_plates"] = kept
	}
	return st
}

// PlanGap implements server.ReplenishService.
// It inspects the evaluation result and returns a post-commit hook that enqueues the
// async replenishment job onto the bounded Worker Pool (deduplicated by gap_key).
func (m *Manager) PlanGap(req server.ReplenishGapRequest) func() {
	repCfg, err := m.settings.EffectiveReplenishConfig(m.keyEnv)
	if err != nil {
		return func() {}
	}
	gap := detectGap(req)
	if gap == nil {
		return func() {}
	}

	sliceKey := strings.Join([]string{req.CharacterID, req.OwnerID, gap.Mode, gap.Room, gap.TimeSlot, gap.Outfit, gap.SceneTag}, "|")
	shouldPlan := repCfg.Enabled
	var repeatSliceKey string
	nextRepeatHits := 0
	if gap.ReasonKind == "repeat_scene" {
		repeatSliceKey = sliceKey
		m.mu.Lock()
		st := m.loadStateUnlocked()
		hits, _ := st["scene_hits"].(map[string]any)
		nextRepeatHits = toInt(hits[sliceKey]) + 1
		m.mu.Unlock()
		if nextRepeatHits < RepeatSceneThreshold {
			shouldPlan = false
		}
	}

	var plan *shotPlan
	if shouldPlan {
		plan = m.prepareShot(req.CharacterID, req.OwnerID, gap, req.Catalog, repCfg)
	}

	if plan == nil {
		if repeatSliceKey == "" {
			return func() {}
		}
		return func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			st := m.loadStateUnlocked()
			hits, _ := st["scene_hits"].(map[string]any)
			if hits == nil {
				hits = make(map[string]any)
			}
			hits[repeatSliceKey] = nextRepeatHits
			st["scene_hits"] = hits
			_ = m.saveStateUnlocked(st)
		}
	}

	return func() {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return
		}
		key, _, _ := m.settings.EffectiveKey(m.keyEnv, config.SeedreamProvider)
		current, _ := m.settings.EffectiveReplenishConfig(m.keyEnv)
		prev := m.loadStateUnlocked()

		var ledger map[string]any
		if key != "" && current == repCfg {
			ledger = m.reserveBudgetUnlocked(plan.Task, current, prev)
		}
		if ledger == nil {
			if repeatSliceKey != "" {
				hits, _ := prev["scene_hits"].(map[string]any)
				if hits == nil {
					hits = make(map[string]any)
				}
				hits[repeatSliceKey] = nextRepeatHits
				prev["scene_hits"] = hits
				_ = m.saveStateUnlocked(prev)
			}
			m.mu.Unlock()
			return
		}

		if repeatSliceKey != "" {
			hitsCopy := make(map[string]any)
			if oldHits, ok := ledger["scene_hits"].(map[string]any); ok {
				for k, v := range oldHits {
					hitsCopy[k] = v
				}
			}
			hitsCopy[repeatSliceKey] = nextRepeatHits
			ledger["scene_hits"] = hitsCopy
		}

		gapKey, _ := plan.Task["gap_key"].(string)
		if err := m.saveStateUnlocked(ledger); err != nil {
			m.mu.Unlock()
			return
		}
		doneCh := make(chan struct{})
		m.inflight[gapKey] = doneCh

		select {
		case m.jobs <- workerJob{Plan: *plan, APIKey: key, Approved: current}:
			m.mu.Unlock()
		default:
			// Queue full: roll back reservation cleanly.
			delete(m.inflight, gapKey)
			close(doneCh)
			_ = m.saveStateUnlocked(prev)
			m.mu.Unlock()
		}
	}
}

// BuildPrompt builds the Chinese generation prompt with character style anchor and night warm-light correction.
func BuildPrompt(task map[string]any) string {
	mode := asString(task["mode"])
	timeSlot := asString(task["time_slot"])
	sceneTag := asString(task["scene_tag"])

	lightNote := "自然柔和室内光线，光影方向与图2空镜一致。"
	switch timeSlot {
	case "late_night":
		lightNote = "深夜柔和暖黄台灯光照，窗外夜色，光影方向与室内暖灯一致。"
	case "evening":
		lightNote = "保留图2的傍晚光线、窗外天色和室内灯光方向。"
	}
	styleNote := "保持2D赛璐璐平涂画风统一，"
	if toBool(task["has_style_anchor"]) {
		styleNote = "以图3锁定该角色自有画风与上色质感，"
	}

	if mode == "try_on" {
		fallbackLight := ""
		if toBool(task["scene_plate_fallback"]) {
			if timeSlot == "late_night" {
				fallbackLight = "当前为深夜时段，请调整为柔和暖黄室内灯光，窗外呈微暗夜景，避免白天强光穿帮。"
			} else if timeSlot == "evening" {
				fallbackLight = "当前为傍晚时段，请调整为柔和室内暖光照明，窗外呈微暗暮色，避免白天强光穿帮。"
			}
		}
		return "以图1锁定角色面部、发型与全身穿搭细节，以图2作为固定全身试衣镜与房间布局参考。" +
			"生成对镜试穿展示照，采用自然有变化的新站姿与生动表情（避免与旧图雷同），" +
			"镜面反射与房间透视完全一致，" + fallbackLight + styleNote + "无文字水印。"
	}

	if asString(task["reason_kind"]) == "sister_refusal" {
		return "严格保持图1的2D画风、人物外貌、发型、穿搭细节、构图机位与室内光影环境不变，严禁起身、走动、大幅转身、换机位或复杂双手交叠等大幅度动作；仅做小幅度的微动作与神态微调（如轻歪头、微笑眨眼、单手轻撩发丝或轻揉眼角、手持物略微放低），手部结构自然准确，无任何文字水印。"
	}

	cameraMode := asString(task["camera_mode"])
	if cameraMode == "" {
		cameraMode = "candid"
	}

	if cameraMode == "pov" {
		return fmt.Sprintf(
			"严格第一人称POV手机随手拍视角，3:4竖构图，画面中不出现人物头部和脸部，仅在前景自然入镜穿着图1同款穿搭衣袖的手部（动作进行中未完成），以图2作为固定%s室内空间与物品透视参考。%s%s手部结构自然准确，真实生活随手拍质感，无穿帮与文字水印。",
			sceneTag, lightNote, styleNote,
		)
	}

	barefoot := ""
	if sceneTag == "sofa" || sceneTag == "bed" {
		barefoot = "角色若坐卧在沙发或床上须脱掉鞋履只穿袜子。"
	}
	cameraNote := "采用搁置定时生活抓拍机位，3:4竖构图，她正在专注做手头的事（动作进行中未摆拍），视线自然落在手边物品或窗外，不看镜头，"
	if cameraMode == "selfie" {
		cameraNote = "采用前置自拍机位，3:4竖构图，自然看镜头微笑互动，"
	}
	variation := "采用不同于以往的新姿势与自然神态，"
	if asString(task["reason_kind"]) == "repeat_scene" {
		variation = "保持与该场景既有照片相同的房间构图、光照与穿搭，仅做自然小幅度的姿势或动作微调作为姐妹图，避免大幅度改景穿帮。"
	}
	return fmt.Sprintf(
		"以图1锁定角色身份、发型与全身穿搭细节，以图2作为固定室内空镜与家具透视参考。角色自然融入图2的%s场景，%s%s%s%s%s手部结构准确，无穿帮与文字水印。",
		sceneTag, cameraNote, variation, barefoot, lightNote, styleNote,
	)
}

func (m *Manager) updateTaskRecord(taskID string, updates map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.loadStateUnlocked()
	if tasks, ok := st["recent_tasks"].([]any); ok {
		for _, elem := range tasks {
			row, ok := elem.(map[string]any)
			if !ok {
				continue
			}
			if asString(row["task_id"]) == taskID {
				for k, v := range updates {
					row[k] = v
				}
				break
			}
		}
	}
	_ = m.saveStateUnlocked(st)
}

func (m *Manager) executeTask(plan shotPlan, apiKey string, approved config.ReplenishConfig) {
	task := plan.Task
	gapKey := asString(task["gap_key"])
	taskID := asString(task["task_id"])
	characterID := asString(task["character_id"])

	defer func() {
		m.mu.Lock()
		if ch, ok := m.inflight[gapKey]; ok {
			delete(m.inflight, gapKey)
			close(ch)
		}
		m.mu.Unlock()
	}()

	if m.ctx.Err() != nil {
		m.updateTaskRecord(taskID, map[string]any{"status": "cancelled", "reason": "shutdown"})
		return
	}

	m.updateTaskRecord(taskID, map[string]any{"status": "running"})

	genRoot, err := m.cfg.ManagedPath("generated", characterID)
	if err != nil {
		m.updateTaskRecord(taskID, map[string]any{"status": "failed", "reason": "invalid_generated_path"})
		return
	}
	candDir, err := media.UnlinkedPath(genRoot, "_candidates")
	if err != nil {
		m.updateTaskRecord(taskID, map[string]any{"status": "failed", "reason": "invalid_candidate_path"})
		return
	}
	if err := os.MkdirAll(candDir, 0o755); err != nil {
		m.updateTaskRecord(taskID, map[string]any{"status": "failed", "reason": err.Error()})
		return
	}
	candPath := filepath.Join(candDir, "cand_"+taskID+".png")
	defer func() { _ = os.Remove(candPath) }()

	driver, err := m.createDriver(asString(task["model"]), apiKey)
	if err != nil {
		m.updateTaskRecord(taskID, map[string]any{"status": "failed", "reason": redact(err.Error(), apiKey)})
		return
	}

	refs := []string{plan.CharacterRef}
	if plan.SceneRef != "" && isFile(plan.SceneRef) {
		refs = append(refs, plan.SceneRef)
	}
	if plan.StyleRef != "" && isFile(plan.StyleRef) {
		refs = append(refs, plan.StyleRef)
	}
	prompt := BuildPrompt(task)

	// The job may have waited in the queue while the user revoked billing.
	current, err := m.settings.EffectiveReplenishConfig(m.keyEnv)
	key, _, keyErr := m.settings.EffectiveKey(m.keyEnv, config.SeedreamProvider)
	if err != nil || keyErr != nil || key == "" || key != apiKey || !current.Enabled || !current.AcknowledgedBilling || current != approved {
		m.updateTaskRecord(taskID, map[string]any{"status": "cancelled", "reason": "authorization_changed"})
		return
	}
	genRes, err := driver.Generate(m.ctx, imagegen.GenerateRequest{
		Prompt:     prompt,
		OutputPath: candPath,
		Size:       asString(task["size"]),
		RefImages:  refs,
	})
	if err != nil || genRes == nil || !genRes.OK || !isFile(candPath) {
		reason := "generation_failed"
		if err != nil {
			reason = redact(err.Error(), apiKey)
		} else if genRes != nil && genRes.Error != "" {
			reason = redact(genRes.Error, apiKey)
		}
		// Without a usable response we cannot prove the request was not billed.
		off := false
		if _, saveErr := m.settings.SaveReplenishConfig(config.ReplenishConfigPatch{Enabled: &off}, m.keyEnv); saveErr != nil {
			m.logger.Error("自动补图暂停设置写入失败")
		}
		m.updateTaskRecord(taskID, map[string]any{"status": "unknown", "reason": "生成结果未确认，已暂停自动补图，请核对账单。" + reason})
		return
	}

	// Quality gate: integrity + min resolution + pure Go dHash near-duplicate check
	val := imagegen.ValidateImageFile(candPath)
	if !val.Valid || val.Width < m.minImageDim || val.Height < m.minImageDim {
		m.updateTaskRecord(taskID, map[string]any{
			"status": "rejected",
			"reason": fmt.Sprintf("invalid_or_small_image:%dx%d", val.Width, val.Height),
		})
		return
	}
	dhashThreshold := DefaultDHashThreshold
	if asString(task["reason_kind"]) == "sister_refusal" {
		dhashThreshold = SisterDHashThreshold
	}
	isDup, dhashDist, dhashCompared := IsNearDuplicateWithDistance(candPath, plan.Peers, dhashThreshold)
	m.logger.Info("replenish dhash check",
		"task_id", taskID,
		"reason_kind", asString(task["reason_kind"]),
		"threshold", dhashThreshold,
		"dhash_distance", dhashDist,
		"compared", dhashCompared,
		"rejected", isDup,
	)
	if isDup {
		m.updateTaskRecord(taskID, map[string]any{
			"status":         "rejected",
			"reason":         "near_duplicate",
			"dhash_distance": dhashDist,
		})
		return
	}

	// Check cancellation before committing to disk/manifest
	if m.ctx.Err() != nil {
		m.updateTaskRecord(taskID, map[string]any{"status": "cancelled", "reason": "shutdown"})
		return
	}

	mode := asString(task["mode"])
	room := safeToken(asString(task["room"]), "home")
	timeSlot := safeToken(asString(task["time_slot"]), "day")
	outfit := safeToken(asString(task["outfit"]), "casual")
	sceneTag := safeToken(asString(task["scene_tag"]), "sofa")
	itemID := fmt.Sprintf("gen_%s_%s_%s_%s_%s", room, timeSlot, outfit, sceneTag, taskID)

	var destDir, destPath string
	if mode == "try_on" {
		destDir, err = media.UnlinkedPath(genRoot, "try_on")
		destPath = filepath.Join(destDir, fmt.Sprintf("%s_%s.png", outfit, taskID))
	} else {
		destDir, err = media.UnlinkedPath(genRoot, room, timeSlot, outfit)
		destPath = filepath.Join(destDir, fmt.Sprintf("%s_%s_%s.png", timeSlot, sceneTag, taskID))
	}
	if err != nil {
		m.updateTaskRecord(taskID, map[string]any{"status": "failed", "reason": "invalid_dest_path"})
		return
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		m.updateTaskRecord(taskID, map[string]any{"status": "failed", "reason": err.Error()})
		return
	}

	imgData, err := os.ReadFile(candPath)
	if err != nil {
		m.updateTaskRecord(taskID, map[string]any{"status": "failed", "reason": err.Error()})
		return
	}
	if err := media.WriteBytesAtomic(destPath, imgData); err != nil {
		m.updateTaskRecord(taskID, map[string]any{"status": "failed", "reason": err.Error()})
		return
	}
	relNative, err := filepath.Rel(genRoot, destPath)
	if err != nil {
		m.updateTaskRecord(taskID, map[string]any{"status": "failed", "reason": err.Error()})
		return
	}
	relPosix := filepath.ToSlash(relNative)

	manifestPath, err := media.UnlinkedPath(genRoot, "manifest.json")
	if err != nil {
		m.updateTaskRecord(taskID, map[string]any{"status": "failed", "reason": "invalid_manifest_path"})
		return
	}

	cameraMode := asString(task["camera_mode"])
	sceneLabel := sceneTagChinese(sceneTag)
	activity := fmt.Sprintf("她正在%s忙手头的事，没有看镜头。", sceneLabel)
	tags := []string{room, timeSlot, outfit, sceneTag, "generated"}
	if mode == "try_on" {
		activity = fmt.Sprintf("对镜试穿新姿势展示（%s）。", outfit)
		tags = []string{"mirror", "try_on", "generated"}
	} else if cameraMode == "pov" {
		activity = fmt.Sprintf("第一人称视角：她正在%s随手拍下眼前一幕，没有看镜头。", sceneLabel)
		tags = []string{room, timeSlot, outfit, sceneTag, "pov", "generated"}
	} else if cameraMode == "selfie" {
		activity = fmt.Sprintf("她在%s随手拍了张自拍。", sceneLabel)
	}
	modelRaw, _ := json.Marshal(asString(task["model"]))
	newEntry := assets.ManifestEntry{
		ID:          itemID,
		CharacterID: characterID,
		RelPath:     relPosix,
		MediaType:   "image",
		Room:        room,
		TimeSlot:    timeSlot,
		Outfit:      outfit,
		SceneTag:    sceneTag,
		Activity:    activity,
		Tags:        tags,
		Guests:      []string{},
		EventTag:    "",
		Keywords:    []string{},
		Source:      "async_replenish",
		OwnerID:     asString(task["owner_id"]),
		Extra:       map[string]json.RawMessage{"model": modelRaw},
	}
	if mode == "try_on" {
		newEntry.Mode = "try_on"
	}

	m.mu.Lock()
	var mf assets.ManifestFile
	if raw, readErr := os.ReadFile(manifestPath); readErr == nil {
		raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
		_ = json.Unmarshal(raw, &mf)
	}
	if mf.Version == "" {
		mf.Version = "1.0"
	}
	mf.Items = append(mf.Items, newEntry)
	mf.GeneratedAt = time.Now().Format(time.RFC3339)
	writeErr := assets.WriteManifestAtomic(manifestPath, mf)
	m.mu.Unlock()

	if writeErr != nil {
		m.updateTaskRecord(taskID, map[string]any{"status": "failed", "reason": writeErr.Error()})
		return
	}

	m.updateTaskRecord(taskID, map[string]any{
		"status":          "passed",
		"item_id":         itemID,
		"output_rel_path": relPosix,
		"dhash_distance":  dhashDist,
		"completed_at":    time.Now().UTC().Format(time.RFC3339Nano),
	})
}

func safeToken(v, fallback string) string {
	cleaned := strings.Trim(safeTokenRe.ReplaceAllString(strings.TrimSpace(v), "_"), "_")
	if cleaned == "" {
		return fallback
	}
	return cleaned
}

func randomHex6() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func isFile(p string) bool {
	if p == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func sortedCatalogKeys(cat map[string]assets.Asset) []string {
	keys := make([]string, 0, len(cat))
	for k := range cat {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func containsPlate(list []any, target map[string]any) bool {
	for _, elem := range list {
		m, ok := elem.(map[string]any)
		if !ok {
			continue
		}
		if asString(m["mode"]) == asString(target["mode"]) &&
			asString(m["time_slot"]) == asString(target["time_slot"]) &&
			asString(m["scene_tag"]) == asString(target["scene_tag"]) {
			return true
		}
	}
	return false
}

func redact(msg, secret string) string {
	if secret != "" {
		msg = strings.ReplaceAll(msg, secret, "****")
	}
	if len(msg) > 240 {
		return msg[:240]
	}
	return msg
}

func sliceTail(v any, maxLen int) []any {
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return []any{}
	}
	if len(list) <= maxLen {
		out := make([]any, len(list))
		copy(out, list)
		return out
	}
	out := make([]any, maxLen)
	copy(out, list[len(list)-maxLen:])
	return out
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func toBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func toFloat64(v any) float64 {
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

func toInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	default:
		return 0
	}
}
