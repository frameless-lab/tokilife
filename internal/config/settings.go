package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"os"
	"regexp"
	"strings"
	"sync"

	"github.com/frameless-lab/tokilife/internal/media"
)

const (
	SeedreamProvider             = "volcengine_seedream"
	KeyField                     = "volcengine_api_key"
	LibraryField                 = "library_paths"
	ReplenishField               = "async_replenish"
	V2GenOverridesField          = "v2_generation_overrides"
	ActiveCharacterField         = "active_character_id"
	CharactersField              = "characters"
	DefaultCharacterID           = "dafeyu"
	DefaultCharacterName         = "大肥鱼"
	DefaultReplenishModel        = "doubao-seedream-5-5-261028"
	DefaultV2GenerationProfileID = "seedream_default"
	DefaultV2GenerationBaseURL   = "https://ark.cn-beijing.volces.com/api/v3/images/generations"
	DefaultV2GenerationModel     = DefaultReplenishModel
	DefaultV2GenerationAPIKeyEnv = "ARK_API_KEY"
	DefaultV2GenerationUnitPrice = int64(2300)
	DefaultV2GenerationTimeout   = 90
)

// GenerationChannelOverride holds optional runtime overrides stored in
// .local_settings.json for a V2 generation channel profile (e.g. seedream_default).
type GenerationChannelOverride struct {
	BaseURL string `json:"base_url,omitempty"`
	Model   string `json:"model,omitempty"`
}

// DefaultV2GenerationChannelSettings returns the canonical default Seedream
// profile used by local bootstrap and legacy config fallback.
func DefaultV2GenerationChannelSettings() V2GenerationChannelSettings {
	return V2GenerationChannelSettings{
		ProviderRef:    DefaultV2GenerationProfileID,
		BaseURL:        DefaultV2GenerationBaseURL,
		Model:          DefaultV2GenerationModel,
		APIKeyEnv:      DefaultV2GenerationAPIKeyEnv,
		UnitPriceUnits: DefaultV2GenerationUnitPrice,
		TimeoutSeconds: DefaultV2GenerationTimeout,
	}
}

// ReplenishPreset defines default bounds for a named replenishment frequency preset.
type ReplenishPreset struct {
	MaxDailyCount      int
	MinIntervalMinutes int
	MaxDailyCNY        float64
}

// ReplenishPresets maps preset names to their defaults.
var ReplenishPresets = map[string]ReplenishPreset{
	"conservative": {MaxDailyCount: 2, MinIntervalMinutes: 120, MaxDailyCNY: 1.0},
	"standard":     {MaxDailyCount: 5, MinIntervalMinutes: 60, MaxDailyCNY: 2.0},
	"frequent":     {MaxDailyCount: 10, MinIntervalMinutes: 30, MaxDailyCNY: 4.0},
}

// AllowedReplenishModels lists valid Seedream models for async replenishment.
var AllowedReplenishModels = map[string]bool{
	DefaultReplenishModel: true,
}

// IsDeprecatedFlashModel reports whether model refers to a retired Seedream
// 5.0 Flash preset or model ID that must silently fall back to Seedream 5.5.
func IsDeprecatedFlashModel(model string) bool {
	low := strings.ToLower(strings.TrimSpace(model))
	if low == "" {
		return false
	}
	if low == "flash" || low == "5.0-flash" || low == "5-0-flash" || low == "seedream-5.0-flash" || low == "seedream-5-0-flash" {
		return true
	}
	return strings.Contains(low, "seedream-5-0-flash") || strings.Contains(low, "seedream-5.0-flash")
}

// NormalizeGenerationModel silently falls back empty or retired Flash model
// identifiers to DefaultV2GenerationModel while preserving custom non-Flash IDs.
func NormalizeGenerationModel(model string) string {
	trimmed := strings.TrimSpace(model)
	if trimmed == "" || IsDeprecatedFlashModel(trimmed) {
		return DefaultV2GenerationModel
	}
	return trimmed
}

// CharacterProfile stores per-character profile metadata in .local_settings.json.
type CharacterProfile struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	StyleAnchor    string `json:"style_anchor"`
	ReferenceImage string `json:"reference_image"`
}

// CharactersState holds the active character ID and all known character profiles.
type CharactersState struct {
	ActiveCharacterID string                      `json:"active_character_id"`
	Characters        map[string]CharacterProfile `json:"characters"`
}

// ReplenishConfig holds effective async replenishment settings.
type ReplenishConfig struct {
	Enabled             bool    `json:"enabled"`
	Preset              string  `json:"preset"`
	MaxDailyCount       int     `json:"max_daily_count"`
	MinIntervalMinutes  int     `json:"min_interval_minutes"`
	MaxDailyCNY         float64 `json:"max_daily_cny"`
	Model               string  `json:"model"`
	AcknowledgedBilling bool    `json:"acknowledged_billing"`
}

// ReplenishConfigPatch represents optional fields in POST /v1/replenish/config.
type ReplenishConfigPatch struct {
	Enabled             *bool    `json:"enabled"`
	Preset              *string  `json:"preset"`
	MaxDailyCount       *int     `json:"max_daily_count"`
	MinIntervalMinutes  *int     `json:"min_interval_minutes"`
	MaxDailyCNY         *float64 `json:"max_daily_cny"`
	Model               *string  `json:"model"`
	AcknowledgedBilling *bool    `json:"acknowledged_billing"`
}

var nonCharIDRe = regexp.MustCompile(`[^a-z0-9_\-]+`)

// NormalizeKey validates and trims an API key string.
func NormalizeKey(value string) (string, error) {
	key := strings.TrimSpace(value)
	if len(key) > 4096 {
		return "", errors.New("API Key 须为不含空格的可见 ASCII 字符，最多 4096 个字符。")
	}
	for i := 0; i < len(key); i++ {
		if key[i] < 33 || key[i] > 126 {
			return "", errors.New("API Key 须为不含空格的可见 ASCII 字符，最多 4096 个字符。")
		}
	}
	return key, nil
}

// NormalizeCharacterID normalizes and validates a character ID.
func NormalizeCharacterID(raw string) (string, error) {
	cleaned := nonCharIDRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(raw)), "_")
	cleaned = strings.Trim(cleaned, "_-")
	if cleaned == "" {
		return "", errors.New("角色 ID 仅支持小写字母、数字、下划线或连字符，且须以字母或数字开头。")
	}
	c := cleaned[0]
	if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
		return "", errors.New("角色 ID 仅支持小写字母、数字、下划线或连字符，且须以字母或数字开头。")
	}
	if len(cleaned) > 64 {
		cleaned = cleaned[:64]
	}
	return cleaned, nil
}

// LocalSettingsStore manages non-destructive atomic reads/writes to .local_settings.json.
type LocalSettingsStore struct {
	Path string
	mu   sync.Mutex
}

// NewLocalSettingsStore creates a store backed by settingsPath.
func NewLocalSettingsStore(settingsPath string) *LocalSettingsStore {
	return &LocalSettingsStore{Path: settingsPath}
}

func (s *LocalSettingsStore) loadRawUnlocked() (map[string]json.RawMessage, error) {
	data, err := os.ReadFile(s.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return make(map[string]json.RawMessage), nil
		}
		return nil, err
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, errors.New("invalid Studio settings")
	}
	if raw == nil {
		raw = make(map[string]json.RawMessage)
	}
	return raw, nil
}

func (s *LocalSettingsStore) saveRawUnlocked(raw map[string]json.RawMessage) error {
	if len(raw) == 0 {
		err := os.Remove(s.Path)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(raw); err != nil {
		return err
	}
	return media.WriteBytesAtomic(s.Path, buf.Bytes())
}

// LibraryPaths holds optional local reference library directories configured in .local_settings.json.
type LibraryPaths struct {
	CharactersDir   string `json:"characters_dir"`
	ScenesDir       string `json:"scenes_dir"`
	WhiteboxDir     string `json:"whitebox_dir"`
	OutfitsDir      string `json:"outfits_dir"`
	TargetAssetsDir string `json:"target_assets_dir"`
}

// EffectiveLibraryPaths returns the configured local reference library directories.
func (s *LocalSettingsStore) EffectiveLibraryPaths() (LibraryPaths, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := s.loadRawUnlocked()
	if err != nil {
		return LibraryPaths{}, err
	}
	var lp LibraryPaths
	if libRaw, ok := raw[LibraryField]; ok {
		_ = json.Unmarshal(libRaw, &lp)
	}
	lp.CharactersDir = strings.TrimSpace(lp.CharactersDir)
	lp.ScenesDir = strings.TrimSpace(lp.ScenesDir)
	lp.WhiteboxDir = strings.TrimSpace(lp.WhiteboxDir)
	lp.OutfitsDir = strings.TrimSpace(lp.OutfitsDir)
	lp.TargetAssetsDir = strings.TrimSpace(lp.TargetAssetsDir)
	return lp, nil
}

// NormalizeLibraryPath validates and trims a local library directory path.
func NormalizeLibraryPath(value string) (string, error) {
	cleaned := strings.TrimSpace(value)
	if len(cleaned) > 1024 {
		return "", errors.New("素材目录路径包含非法控制字符或过长。")
	}
	for i := 0; i < len(cleaned); i++ {
		if cleaned[i] < 32 {
			return "", errors.New("素材目录路径包含非法控制字符或过长。")
		}
	}
	return cleaned, nil
}

// SaveLibraryPaths atomically updates library_paths in .local_settings.json.
func (s *LocalSettingsStore) SaveLibraryPaths(updates map[string]string) (LibraryPaths, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	raw, err := s.loadRawUnlocked()
	if err != nil {
		return LibraryPaths{}, err
	}
	var cur LibraryPaths
	if libRaw, ok := raw[LibraryField]; ok {
		_ = json.Unmarshal(libRaw, &cur)
	}
	apply := func(key string, dst *string) error {
		v, ok := updates[key]
		if !ok {
			return nil
		}
		norm, err := NormalizeLibraryPath(v)
		if err != nil {
			return err
		}
		*dst = norm
		return nil
	}
	if err := apply("characters_dir", &cur.CharactersDir); err != nil {
		return LibraryPaths{}, err
	}
	if err := apply("scenes_dir", &cur.ScenesDir); err != nil {
		return LibraryPaths{}, err
	}
	if err := apply("whitebox_dir", &cur.WhiteboxDir); err != nil {
		return LibraryPaths{}, err
	}
	if err := apply("outfits_dir", &cur.OutfitsDir); err != nil {
		return LibraryPaths{}, err
	}
	if err := apply("target_assets_dir", &cur.TargetAssetsDir); err != nil {
		return LibraryPaths{}, err
	}

	cleaned := make(map[string]string)
	if cur.CharactersDir != "" {
		cleaned["characters_dir"] = cur.CharactersDir
	}
	if cur.ScenesDir != "" {
		cleaned["scenes_dir"] = cur.ScenesDir
	}
	if cur.WhiteboxDir != "" {
		cleaned["whitebox_dir"] = cur.WhiteboxDir
	}
	if cur.OutfitsDir != "" {
		cleaned["outfits_dir"] = cur.OutfitsDir
	}
	if cur.TargetAssetsDir != "" {
		cleaned["target_assets_dir"] = cur.TargetAssetsDir
	}
	if len(cleaned) > 0 {
		b, err := json.Marshal(cleaned)
		if err != nil {
			return LibraryPaths{}, err
		}
		raw[LibraryField] = b
	} else {
		delete(raw, LibraryField)
	}
	if err := s.saveRawUnlocked(raw); err != nil {
		return LibraryPaths{}, err
	}
	return cur, nil
}

// EffectiveKey returns (key, source) where source is "local_file", "env", or "none".
func (s *LocalSettingsStore) EffectiveKey(envName, channelID string) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.effectiveKeyUnlocked(envName, channelID)
}

func (s *LocalSettingsStore) effectiveKeyUnlocked(envName, channelID string) (string, string, error) {
	raw, err := s.loadRawUnlocked()
	if err != nil {
		return "", "none", err
	}
	var storedKey string
	if channelID == SeedreamProvider {
		if val, ok := raw[KeyField]; ok {
			_ = json.Unmarshal(val, &storedKey)
		}
	} else if chRaw, ok := raw["channels"]; ok {
		var chMap map[string]string
		if json.Unmarshal(chRaw, &chMap) == nil {
			storedKey = chMap[channelID]
		}
	}
	key, err := NormalizeKey(storedKey)
	if err != nil {
		return "", "none", err
	}
	if key != "" {
		return key, "local_file", nil
	}
	envKey := strings.TrimSpace(os.Getenv(envName))
	if envKey != "" {
		return envKey, "env", nil
	}
	return "", "none", nil
}

// SaveKey writes or clears an API key in .local_settings.json.
func (s *LocalSettingsStore) SaveKey(key, channelID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	raw, err := s.loadRawUnlocked()
	if err != nil {
		return err
	}
	if channelID == SeedreamProvider {
		var oldKey string
		_ = json.Unmarshal(raw[KeyField], &oldKey)
		if key != "" {
			b, _ := json.Marshal(key)
			raw[KeyField] = b
		} else {
			delete(raw, KeyField)
		}
		if key == "" || key != oldKey {
			if repRaw, ok := raw[ReplenishField]; ok {
				var rep map[string]any
				if json.Unmarshal(repRaw, &rep) == nil && rep != nil {
					rep["enabled"] = false
					rep["acknowledged_billing"] = false
					b, _ := json.Marshal(rep)
					raw[ReplenishField] = b
				}
			}
		}
	} else {
		chMap := make(map[string]string)
		if chRaw, ok := raw["channels"]; ok {
			_ = json.Unmarshal(chRaw, &chMap)
		}
		if key != "" {
			chMap[channelID] = key
			b, _ := json.Marshal(chMap)
			raw["channels"] = b
		} else {
			delete(chMap, channelID)
			if len(chMap) == 0 {
				delete(raw, "channels")
			} else {
				b, _ := json.Marshal(chMap)
				raw["channels"] = b
			}
		}
	}
	return s.saveRawUnlocked(raw)
}

// EffectiveGenerationOverride reads optional base_url / model overrides for
// providerRef from .local_settings.json. It never fails when the file does not
// exist or when no overrides are configured.
func (s *LocalSettingsStore) EffectiveGenerationOverride(providerRef string) (GenerationChannelOverride, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := s.loadRawUnlocked()
	if err != nil {
		return GenerationChannelOverride{}, err
	}
	ref := strings.TrimSpace(providerRef)
	var ov GenerationChannelOverride
	if ovRaw, ok := raw[V2GenOverridesField]; ok {
		var m map[string]GenerationChannelOverride
		if json.Unmarshal(ovRaw, &m) == nil && m != nil {
			if entry, exists := m[ref]; exists {
				ov.BaseURL = strings.TrimRight(strings.TrimSpace(entry.BaseURL), "/")
				ov.Model = strings.TrimSpace(entry.Model)
			}
		}
	}
	if ref == DefaultV2GenerationProfileID {
		if ov.BaseURL == "" {
			if v, ok := raw["volcengine_base_url"]; ok {
				var sVal string
				if json.Unmarshal(v, &sVal) == nil {
					ov.BaseURL = strings.TrimRight(strings.TrimSpace(sVal), "/")
				}
			}
		}
		if ov.Model == "" {
			if v, ok := raw["volcengine_model"]; ok {
				var sVal string
				if json.Unmarshal(v, &sVal) == nil {
					ov.Model = strings.TrimSpace(sVal)
				}
			}
		}
	}
	if ov.Model != "" && IsDeprecatedFlashModel(ov.Model) {
		ov.Model = DefaultV2GenerationModel
	}
	return ov, nil
}

// SaveGenerationOverride atomically saves or clears optional base_url / model
// overrides for providerRef in .local_settings.json.
func (s *LocalSettingsStore) SaveGenerationOverride(providerRef string, ov GenerationChannelOverride) error {
	ref := strings.TrimSpace(providerRef)
	if ref == "" {
		ref = DefaultV2GenerationProfileID
	}
	baseURL := strings.TrimRight(strings.TrimSpace(ov.BaseURL), "/")
	if baseURL != "" && !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		return errors.New("接口地址须以 http:// 或 https:// 开头。")
	}
	model := strings.TrimSpace(ov.Model)
	if IsDeprecatedFlashModel(model) {
		model = DefaultV2GenerationModel
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := s.loadRawUnlocked()
	if err != nil {
		return err
	}
	m := make(map[string]GenerationChannelOverride)
	if ovRaw, ok := raw[V2GenOverridesField]; ok {
		_ = json.Unmarshal(ovRaw, &m)
	}
	if baseURL == "" && model == "" {
		delete(m, ref)
	} else {
		m[ref] = GenerationChannelOverride{
			BaseURL: baseURL,
			Model:   model,
		}
	}
	if len(m) == 0 {
		delete(raw, V2GenOverridesField)
	} else {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		raw[V2GenOverridesField] = b
	}
	return s.saveRawUnlocked(raw)
}

// EffectiveCharactersState returns the active character ID and all stored profiles.
func (s *LocalSettingsStore) EffectiveCharactersState(defaultCharacterID string) (CharactersState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.effectiveCharactersStateUnlocked(defaultCharacterID)
}

func (s *LocalSettingsStore) effectiveCharactersStateUnlocked(defaultCharacterID string) (CharactersState, error) {
	raw, err := s.loadRawUnlocked()
	if err != nil {
		return CharactersState{}, err
	}
	defaultCID := strings.TrimSpace(defaultCharacterID)
	if defaultCID == "" {
		defaultCID = DefaultCharacterID
	}

	profiles := make(map[string]CharacterProfile)
	if charsRaw, ok := raw[CharactersField]; ok {
		var stored map[string]map[string]any
		if json.Unmarshal(charsRaw, &stored) == nil {
			for rawCID, entry := range stored {
				if entry == nil {
					continue
				}
				idCandidate := rawCID
				if v, ok := entry["id"].(string); ok && strings.TrimSpace(v) != "" {
					idCandidate = v
				}
				cid, err := NormalizeCharacterID(idCandidate)
				if err != nil {
					continue
				}
				name := cid
				if v, ok := entry["name"].(string); ok && strings.TrimSpace(v) != "" {
					name = strings.TrimSpace(v)
				}
				styleAnchor := ""
				if v, ok := entry["style_anchor"].(string); ok {
					styleAnchor = strings.TrimSpace(v)
				}
				refImage := ""
				if v, ok := entry["reference_image"].(string); ok {
					refImage = strings.TrimSpace(v)
				}
				profiles[cid] = CharacterProfile{
					ID:             cid,
					Name:           name,
					StyleAnchor:    styleAnchor,
					ReferenceImage: refImage,
				}
			}
		}
	}
	if _, ok := profiles[defaultCID]; !ok {
		name := defaultCID
		if defaultCID == DefaultCharacterID {
			name = DefaultCharacterName
		}
		profiles[defaultCID] = CharacterProfile{ID: defaultCID, Name: name}
	}

	activeCID := defaultCID
	if activeRaw, ok := raw[ActiveCharacterField]; ok {
		var activeStr string
		if json.Unmarshal(activeRaw, &activeStr) == nil && strings.TrimSpace(activeStr) != "" {
			if norm, err := NormalizeCharacterID(activeStr); err == nil {
				activeCID = norm
			}
		}
	}
	if _, ok := profiles[activeCID]; !ok {
		profiles[activeCID] = CharacterProfile{ID: activeCID, Name: activeCID}
	}
	return CharactersState{
		ActiveCharacterID: activeCID,
		Characters:        profiles,
	}, nil
}

// UpsertCharacterProfile inserts or updates a character profile and optionally marks it active.
func (s *LocalSettingsStore) UpsertCharacterProfile(
	characterID, name string,
	styleAnchor, referenceImage *string,
	setActive bool,
	defaultCharacterID string,
) (CharactersState, error) {
	cid, err := NormalizeCharacterID(characterID)
	if err != nil {
		return CharactersState{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	raw, err := s.loadRawUnlocked()
	if err != nil {
		return CharactersState{}, err
	}
	state, err := s.effectiveCharactersStateUnlocked(defaultCharacterID)
	if err != nil {
		return CharactersState{}, err
	}
	existing, ok := state.Characters[cid]
	if !ok {
		existing = CharacterProfile{ID: cid, Name: cid}
	}
	if strings.TrimSpace(name) != "" {
		existing.Name = strings.TrimSpace(name)
	}
	if styleAnchor != nil {
		existing.StyleAnchor = strings.TrimSpace(*styleAnchor)
	}
	if referenceImage != nil {
		existing.ReferenceImage = strings.TrimSpace(*referenceImage)
	}
	state.Characters[cid] = existing

	charsBytes, err := json.Marshal(state.Characters)
	if err != nil {
		return CharactersState{}, err
	}
	raw[CharactersField] = charsBytes

	if setActive {
		b, _ := json.Marshal(cid)
		raw[ActiveCharacterField] = b
	} else if _, hasActive := raw[ActiveCharacterField]; !hasActive {
		b, _ := json.Marshal(state.ActiveCharacterID)
		raw[ActiveCharacterField] = b
	}

	if err := s.saveRawUnlocked(raw); err != nil {
		return CharactersState{}, err
	}
	return s.effectiveCharactersStateUnlocked(defaultCharacterID)
}

// EffectiveReplenishConfig returns the clamped, normalized async replenishment settings.
func (s *LocalSettingsStore) EffectiveReplenishConfig(envName string) (ReplenishConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.effectiveReplenishConfigUnlocked(envName)
}

func (s *LocalSettingsStore) effectiveReplenishConfigUnlocked(envName string) (ReplenishConfig, error) {
	if envName == "" {
		envName = "ARK_API_KEY"
	}
	raw, err := s.loadRawUnlocked()
	if err != nil {
		return ReplenishConfig{}, err
	}
	stored := make(map[string]any)
	if repRaw, ok := raw[ReplenishField]; ok {
		_ = json.Unmarshal(repRaw, &stored)
	}
	preset := "conservative"
	if v, ok := stored["preset"].(string); ok && strings.TrimSpace(v) != "" {
		preset = strings.ToLower(strings.TrimSpace(v))
	}
	if _, ok := ReplenishPresets[preset]; !ok && preset != "custom" {
		preset = "conservative"
	}
	base, ok := ReplenishPresets[preset]
	if !ok {
		base = ReplenishPresets["conservative"]
	}

	maxDailyCount := clampIntAny(stored["max_daily_count"], 1, 50, base.MaxDailyCount)
	minInterval := clampIntAny(stored["min_interval_minutes"], 5, 1440, base.MinIntervalMinutes)
	maxDailyCNY := clampFloatAny(stored["max_daily_cny"], 0.1, 100.0, base.MaxDailyCNY)

	model := DefaultReplenishModel
	if v, ok := stored["model"].(string); ok && strings.TrimSpace(v) != "" {
		model = strings.TrimSpace(v)
	}
	if !AllowedReplenishModels[model] {
		model = DefaultReplenishModel
	}

	key, _, _ := s.effectiveKeyUnlocked(envName, SeedreamProvider)
	enabled := false
	if v, ok := stored["enabled"].(bool); ok {
		enabled = v
	}
	enabled = enabled && key != ""

	acked := false
	if v, ok := stored["acknowledged_billing"].(bool); ok {
		acked = v
	}

	return ReplenishConfig{
		Enabled:             enabled && acked,
		Preset:              preset,
		MaxDailyCount:       maxDailyCount,
		MinIntervalMinutes:  minInterval,
		MaxDailyCNY:         maxDailyCNY,
		Model:               model,
		AcknowledgedBilling: acked,
	}, nil
}

// SaveReplenishConfig validates and persists a patch to async_replenish settings.
func (s *LocalSettingsStore) SaveReplenishConfig(patch ReplenishConfigPatch, envName string) (ReplenishConfig, error) {
	if envName == "" {
		envName = "ARK_API_KEY"
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	raw, err := s.loadRawUnlocked()
	if err != nil {
		return ReplenishConfig{}, err
	}
	current, err := s.effectiveReplenishConfigUnlocked(envName)
	if err != nil {
		return ReplenishConfig{}, err
	}
	key, _, err := s.effectiveKeyUnlocked(envName, SeedreamProvider)
	if err != nil {
		return ReplenishConfig{}, err
	}

	preset := current.Preset
	presetProvided := false
	if patch.Preset != nil && strings.TrimSpace(*patch.Preset) != "" {
		preset = strings.ToLower(strings.TrimSpace(*patch.Preset))
		presetProvided = true
	}
	if _, ok := ReplenishPresets[preset]; !ok && preset != "custom" {
		return ReplenishConfig{}, errors.New("不支持的补图频率档位。")
	}

	baseCount := current.MaxDailyCount
	baseInterval := current.MinIntervalMinutes
	baseCNY := current.MaxDailyCNY
	if pdef, ok := ReplenishPresets[preset]; ok && presetProvided {
		baseCount = pdef.MaxDailyCount
		baseInterval = pdef.MinIntervalMinutes
		baseCNY = pdef.MaxDailyCNY
	}

	maxDailyCount := baseCount
	if patch.MaxDailyCount != nil {
		maxDailyCount = clampInt(*patch.MaxDailyCount, 1, 50)
	}
	minInterval := baseInterval
	if patch.MinIntervalMinutes != nil {
		minInterval = clampInt(*patch.MinIntervalMinutes, 5, 1440)
	}
	maxDailyCNY := baseCNY
	if patch.MaxDailyCNY != nil {
		maxDailyCNY = clampFloat(*patch.MaxDailyCNY, 0.1, 100.0)
	}

	model := current.Model
	if patch.Model != nil && strings.TrimSpace(*patch.Model) != "" {
		model = strings.TrimSpace(*patch.Model)
	}
	if IsDeprecatedFlashModel(model) {
		model = DefaultReplenishModel
	}
	if !AllowedReplenishModels[model] {
		return ReplenishConfig{}, errors.New("不支持的异步补图模型。")
	}

	wantEnabled := current.Enabled
	if patch.Enabled != nil {
		wantEnabled = *patch.Enabled
	}
	if wantEnabled && key == "" {
		return ReplenishConfig{}, errors.New("请先配置有效的火山方舟 API Key，再开启异步自动补图。")
	}

	acked := current.AcknowledgedBilling
	if patch.AcknowledgedBilling != nil {
		acked = *patch.AcknowledgedBilling
	}
	if wantEnabled && (!acked || (patch.Enabled != nil && patch.AcknowledgedBilling == nil)) {
		return ReplenishConfig{}, errors.New("开启自动补图前请明确确认计费。")
	}
	acked = acked && wantEnabled

	newCfg := ReplenishConfig{
		Enabled:             wantEnabled,
		Preset:              preset,
		MaxDailyCount:       maxDailyCount,
		MinIntervalMinutes:  minInterval,
		MaxDailyCNY:         maxDailyCNY,
		Model:               model,
		AcknowledgedBilling: acked,
	}
	b, err := json.Marshal(newCfg)
	if err != nil {
		return ReplenishConfig{}, err
	}
	raw[ReplenishField] = b
	if err := s.saveRawUnlocked(raw); err != nil {
		return ReplenishConfig{}, err
	}
	return newCfg, nil
}

func clampInt(v, low, high int) int {
	if v < low {
		return low
	}
	if v > high {
		return high
	}
	return v
}

func clampFloat(v, low, high float64) float64 {
	if v < low {
		v = low
	}
	if v > high {
		v = high
	}
	return math.Round(v*100) / 100
}

func clampIntAny(raw any, low, high, def int) int {
	switch v := raw.(type) {
	case float64:
		return clampInt(int(v), low, high)
	case int:
		return clampInt(v, low, high)
	default:
		return def
	}
}

func clampFloatAny(raw any, low, high, def float64) float64 {
	switch v := raw.(type) {
	case float64:
		return clampFloat(v, low, high)
	case int:
		return clampFloat(float64(v), low, high)
	default:
		return def
	}
}
