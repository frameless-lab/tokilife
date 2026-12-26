package server

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/frameless-lab/tokilife/internal/assets"
	"github.com/frameless-lab/tokilife/internal/config"
)

// ReplenishGapRequest carries post-evaluation context for async replenishment planning.
type ReplenishGapRequest struct {
	CharacterID string
	OwnerID     string
	Result      map[string]any
	Catalog     map[string]assets.Asset
	ReqMode     string
	SceneHint   string
	OutfitHint  string
	UserText    string
}

// ReplenishService defines the contract between Core HTTP Server and the async replenishment pipeline.
// Phase 1 ships a lightweight config/status implementation with a no-op trigger hook;
// Phase 2 plugs in the Worker Pool + singleflight implementation behind this same interface.
type ReplenishService interface {
	StatusSnapshot() map[string]any
	PlanGap(req ReplenishGapRequest) func()
	WaitInflight(ctx context.Context, gapKey string, timeout time.Duration) (inflight bool, completed bool)
	Shutdown()
}

// Phase1ReplenishService implements ReplenishService for Phase 1 (status/config + hook stub).
type Phase1ReplenishService struct {
	cfg       *config.ServiceConfig
	settings  *config.LocalSettingsStore
	statePath string
	keyEnv    string
	mu        sync.Mutex
}

// NewPhase1ReplenishService creates a Phase 1 replenishment status/config service.
func NewPhase1ReplenishService(cfg *config.ServiceConfig, settings *config.LocalSettingsStore) (*Phase1ReplenishService, error) {
	statePath, err := cfg.ManagedPath("replenish_state.json")
	if err != nil {
		return nil, err
	}
	return &Phase1ReplenishService{
		cfg:       cfg,
		settings:  settings,
		statePath: statePath,
		keyEnv:    "ARK_API_KEY",
	}, nil
}

func (r *Phase1ReplenishService) loadStateUnlocked() map[string]any {
	today := time.Now().Format("2006-01-02")
	var raw map[string]any
	if data, err := os.ReadFile(r.statePath); err == nil {
		data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
		_ = json.Unmarshal(data, &raw)
	}
	if raw == nil {
		raw = make(map[string]any)
	}
	if dateStr, _ := raw["date"].(string); dateStr != today {
		recentTrig := sliceTailAny(raw["recent_triggered_at"], 10)
		recentTasks := sliceTailAny(raw["recent_tasks"], 20)
		sceneHits, _ := raw["scene_hits"].(map[string]any)
		if sceneHits == nil {
			sceneHits = map[string]any{}
		}
		raw = map[string]any{
			"date":                today,
			"daily_count":         0,
			"daily_spent_cny":     0.0,
			"last_triggered_at":   toFloat64Any(raw["last_triggered_at"]),
			"recent_triggered_at": recentTrig,
			"recent_tasks":        recentTasks,
			"scene_hits":          sceneHits,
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
	if _, ok := raw["missing_plates"]; !ok {
		raw["missing_plates"] = []any{}
	}
	return raw
}

// StatusSnapshot returns the replenish status object matching Python's AsyncReplenishManager.status_snapshot().
func (r *Phase1ReplenishService) StatusSnapshot() map[string]any {
	key, source, _ := r.settings.EffectiveKey(r.keyEnv, config.SeedreamProvider)
	repCfg, _ := r.settings.EffectiveReplenishConfig(r.keyEnv)

	r.mu.Lock()
	st := r.loadStateUnlocked()
	r.mu.Unlock()

	now := float64(time.Now().UnixNano()) / 1e9
	var recent []float64
	if rawTrig, ok := st["recent_triggered_at"].([]any); ok {
		for _, elem := range rawTrig {
			t := toFloat64Any(elem)
			if now-t < 1800 {
				recent = append(recent, t)
			}
		}
	}
	sort.Float64s(recent)

	lastTrig := toFloat64Any(st["last_triggered_at"])
	ready := math.Max(now, lastTrig+float64(repCfg.MinIntervalMinutes*60))
	if len(recent) >= 2 {
		ready = math.Max(ready, recent[len(recent)-2]+1800)
	}
	dailyCount := toIntAny(st["daily_count"])
	dailySpent := toFloat64Any(st["daily_spent_cny"])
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

	recentTasks := sliceTailAny(st["recent_tasks"], 10)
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
			"inflight":          0,
			"earliest_at":       earliestAt,
			"last_triggered_at": lastTrig,
		},
		"recent_tasks":   recentTasks,
		"missing_plates": missingPlates,
	}
}

// PlanGap returns a Phase 1 no-op post-commit hook (Phase 2 connects Worker Pool + singleflight).
func (r *Phase1ReplenishService) PlanGap(_ ReplenishGapRequest) func() {
	return func() {}
}

// WaitInflight implements ReplenishService (always false, false in Phase 1).
func (r *Phase1ReplenishService) WaitInflight(_ context.Context, _ string, _ time.Duration) (bool, bool) {
	return false, false
}

// Shutdown releases any background resources (no-op in Phase 1).
func (r *Phase1ReplenishService) Shutdown() {}

func sliceTailAny(v any, maxLen int) []any {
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

func toFloat64Any(v any) float64 {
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

func toIntAny(v any) int {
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
