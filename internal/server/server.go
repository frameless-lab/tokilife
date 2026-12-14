// Package server implements the standard-library net/http Core API service (12 routes).
package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/frameless-lab/tokilife/internal/assets"
	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/media"
	"github.com/frameless-lab/tokilife/internal/state"
)

var (
	requestIDRe  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:-]{0,127}$`)
	deliveryIDRe = regexp.MustCompile(`^([a-z0-9][a-z0-9_-]{0,63})\.[0-9a-f]{32}$`)
)

// Options configures CoreServer construction.
type Options struct {
	SettingsPath  string
	SettingsStore *config.LocalSettingsStore
	Replenish     ReplenishService
	Logger        *slog.Logger
}

// CoreServer implements all 12 Core HTTP API routes with zero external web frameworks.
type CoreServer struct {
	cfg        *config.ServiceConfig
	auth       *config.OwnerAuth
	signer     *media.MediaSigner
	opaque     *media.OpaqueMediaStore
	storage    *state.StateStorage
	settings   *config.LocalSettingsStore
	replenish  ReplenishService
	logger     *slog.Logger
	ready      atomic.Bool
	writerLock *state.WriterLock
	mux        *http.ServeMux
}

// New constructs a CoreServer and wires all 12 HTTP routes.
func New(cfg *config.ServiceConfig, opts Options) (*CoreServer, error) {
	auth, err := config.NewOwnerAuth(cfg.Owners)
	if err != nil {
		return nil, err
	}
	signer, err := media.NewMediaSigner(os.Getenv(cfg.MediaSigningKeyEnv), cfg.MediaURLTTLSeconds)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", cfg.MediaSigningKeyEnv, err)
	}
	opaquePath, err := cfg.ManagedPath("opaque_media.json")
	if err != nil {
		return nil, err
	}
	opaqueStore := media.NewOpaqueMediaStore(opaquePath)
	storage := state.NewStateStorage(cfg)

	settingsStore := opts.SettingsStore
	if settingsStore == nil {
		settingsPath := opts.SettingsPath
		if settingsPath == "" {
			settingsPath = filepath.Join(cfg.DataDir, ".local_settings.json")
		}
		settingsStore = config.NewLocalSettingsStore(settingsPath)
	}

	rep := opts.Replenish
	if rep == nil {
		rep, err = NewPhase1ReplenishService(cfg, settingsStore)
		if err != nil {
			return nil, err
		}
	}

	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}

	s := &CoreServer{
		cfg:       cfg,
		auth:      auth,
		signer:    signer,
		opaque:    opaqueStore,
		storage:   storage,
		settings:  settingsStore,
		replenish: rep,
		logger:    logger,
		mux:       http.NewServeMux(),
	}
	s.registerRoutes()
	return s, nil
}

// Start acquires the cross-process .writer.lock and marks the server ready.
func (s *CoreServer) Start() error {
	wl, err := state.AcquireWriterLock(s.cfg)
	if err != nil {
		return err
	}
	s.writerLock = wl
	s.ready.Store(true)
	return nil
}

// Stop marks the server not-ready, shuts down replenishment, and releases .writer.lock.
func (s *CoreServer) Stop() {
	s.ready.Store(false)
	if s.replenish != nil {
		s.replenish.Shutdown()
	}
	if s.writerLock != nil {
		_ = s.writerLock.Release()
		s.writerLock = nil
	}
}

// Handler returns the root http.Handler.
func (s *CoreServer) Handler() http.Handler {
	return s.mux
}

// ListenAndServe starts the HTTP server on addr and gracefully shuts down when ctx is cancelled.
func (s *CoreServer) ListenAndServe(ctx context.Context, addr string) error {
	if err := s.Start(); err != nil {
		return err
	}
	defer s.Stop()

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		s.logger.Info("tokilife core listening", "addr", addr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		s.logger.Info("shutting down tokilife core")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
		return <-errCh
	}
}

func (s *CoreServer) registerRoutes() {
	// 10 Bearer-authenticated routes
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /v1/characters", s.handleListCharacters)
	s.mux.HandleFunc("POST /v1/characters/active", s.handleSetActiveCharacter)
	s.mux.HandleFunc("GET /v1/replenish/status", s.handleReplenishStatus)
	s.mux.HandleFunc("POST /v1/replenish/config", s.handleReplenishConfig)
	s.mux.HandleFunc("POST /v1/life/evaluate", s.handleEvaluate)
	s.mux.HandleFunc("GET /v1/deliveries/{delivery_id}", s.handleDeliveryStatus)
	s.mux.HandleFunc("POST /v1/deliveries/{delivery_id}/confirm", s.handleConfirmDelivery)
	s.mux.HandleFunc("POST /v1/deliveries/{delivery_id}/release", s.handleReleaseDelivery)
	s.mux.HandleFunc("POST /v1/deliveries/{delivery_id}/unknown", s.handleUnknownDelivery)

	// 2 media delivery routes
	s.mux.HandleFunc("GET /v1/characters/{character_id}/owners/{owner_id}/media/{item_id...}", s.handleSignedMedia)
	s.mux.HandleFunc("GET /v1/media/{opaque_id}", s.handleOpaqueMedia)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		http.Error(w, `{"detail":"Internal serialization error"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func writeError(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail})
}

func extractBearer(r *http.Request) (string, bool) {
	authHeader := r.Header.Get("Authorization")
	if authHeader == "" {
		return "", false
	}
	parts := strings.SplitN(authHeader, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", true
	}
	return strings.TrimSpace(parts[1]), true
}

func (s *CoreServer) requireOwner(w http.ResponseWriter, r *http.Request) (string, bool) {
	token, _ := extractBearer(r)
	ownerID := s.auth.Lookup(token)
	if ownerID == "" {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "Valid bearer token required")
		return "", false
	}
	if !s.ready.Load() {
		writeError(w, http.StatusServiceUnavailable, "Core service is not ready")
		return "", false
	}
	return ownerID, true
}

func (s *CoreServer) defaultCharacterFor(ownerID string) string {
	owner := s.cfg.Owners[ownerID]
	sorted := owner.SortedCharacterIDs()
	if len(sorted) > 0 {
		return sorted[0]
	}
	return s.cfg.DefaultCharacterID()
}

func (s *CoreServer) resolveCharacter(requestedID, ownerID string) (string, string, int, string) {
	defaultCID := s.defaultCharacterFor(ownerID)
	charState, err := s.settings.EffectiveCharactersState(defaultCID)
	if err != nil {
		return "", "", http.StatusServiceUnavailable, "Core state is unavailable"
	}
	cid := requestedID
	if cid == "active" {
		cid = charState.ActiveCharacterID
	}
	owner := s.cfg.Owners[ownerID]
	if owner.HasCharacter(cid) {
		return cid, cid, 0, ""
	}
	if _, isStatic := s.cfg.Characters[cid]; isStatic {
		return "", "", http.StatusNotFound, "Character not found"
	}
	if _, isDynamic := charState.Characters[cid]; isDynamic && len(owner.CharacterIDs) > 0 {
		return cid, defaultCID, 0, ""
	}
	return "", "", http.StatusNotFound, "Character not found"
}

func (s *CoreServer) deliveryCharacter(deliveryID, ownerID string) (string, string, bool) {
	m := deliveryIDRe.FindStringSubmatch(deliveryID)
	if m == nil {
		return "", "", false
	}
	cid, baseCID, errCode, _ := s.resolveCharacter(m[1], ownerID)
	if errCode != 0 {
		return "", "", false
	}
	return cid, baseCID, true
}

func (s *CoreServer) buildEngine(characterID, baseCharacterID string, store state.LifeStateStore, catalog map[string]assets.Asset) (*state.LifeEngine, error) {
	templateID := baseCharacterID
	if templateID == "" {
		if _, ok := s.cfg.Characters[characterID]; ok {
			templateID = characterID
		} else {
			templateID = s.cfg.DefaultCharacterID()
		}
	}
	charCfg := s.cfg.Characters[templateID]
	var loader func() []assets.Asset
	if catalog != nil {
		list := make([]assets.Asset, 0, len(catalog))
		for _, item := range catalog {
			list = append(list, item)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
		loader = func() []assets.Asset { return list }
	}
	return state.NewLifeEngine(state.LifeConfig{
		AssetsDir:            charCfg.AssetsDir,
		StateDir:             s.cfg.DataDir,
		Timezone:             charCfg.Timezone,
		CooldownMinutes:      charCfg.CooldownMinutes,
		TryOnMinutes:         charCfg.TryOnMinutes,
		TryOnLimit:           charCfg.TryOnLimit,
		PhotoLimit:           charCfg.PhotoLimit,
		OnboardingPhotoLimit: charCfg.OnboardingPhotoLimit,
		StickyTTLSeconds:     charCfg.PhotoWindowMinutes * 60,
		ManifestPath:         charCfg.ManifestPath,
		CharacterID:          characterID,
		DefaultCharacterID:   templateID,
	}, store, loader)
}

func (s *CoreServer) charactersSummary(ownerID string) map[string]any {
	defaultCID := s.defaultCharacterFor(ownerID)
	charState, err := s.settings.EffectiveCharactersState(defaultCID)
	if err != nil {
		charState = config.CharactersState{
			ActiveCharacterID: defaultCID,
			Characters:        map[string]config.CharacterProfile{},
		}
	}
	profiles := make(map[string]config.CharacterProfile, len(charState.Characters))
	for k, v := range charState.Characters {
		profiles[k] = v
	}
	owner := s.cfg.Owners[ownerID]
	for _, staticCID := range owner.SortedCharacterIDs() {
		if _, exists := profiles[staticCID]; !exists {
			profiles[staticCID] = config.CharacterProfile{ID: staticCID, Name: staticCID}
		}
	}
	repCfg, _ := s.settings.EffectiveReplenishConfig("ARK_API_KEY")
	repEnabled := repCfg.Enabled

	cids := make([]string, 0, len(profiles))
	for cid := range profiles {
		cids = append(cids, cid)
	}
	sort.Strings(cids)

	rows := make([]map[string]any, 0, len(cids))
	for _, cid := range cids {
		if _, isStatic := s.cfg.Characters[cid]; isStatic && !owner.HasCharacter(cid) {
			continue
		}
		profile := profiles[cid]
		baseCID := defaultCID
		if _, isStatic := s.cfg.Characters[cid]; isStatic {
			baseCID = cid
		}
		cat, err := assets.LoadCatalog(s.cfg, cid, ownerID, baseCID)
		var items []assets.Asset
		if err == nil {
			for _, it := range cat {
				items = append(items, it)
			}
		}
		var dailyCount, tryOnCount int
		var hasDay, hasEveOrNight bool
		for _, it := range items {
			if it.Mode == "try_on" {
				tryOnCount++
			} else {
				dailyCount++
				if it.TimeSlot == "day" {
					hasDay = true
				}
				if it.TimeSlot == "evening" || it.TimeSlot == "late_night" {
					hasEveOrNight = true
				}
			}
		}
		hasMirror := tryOnCount > 0
		ready := hasDay && hasEveOrNight && hasMirror
		var missingHints []string
		if !hasDay {
			missingHints = append(missingHints, "日间居家照")
		}
		if !hasEveOrNight {
			missingHints = append(missingHints, "傍晚/深夜照")
		}
		if !hasMirror {
			missingHints = append(missingHints, "1 张试衣镜图")
		}
		var hint string
		if ready {
			hint = "基础图库已就绪"
		} else if repEnabled {
			hint = fmt.Sprintf("建议补充%s（已开启边聊边补图）", strings.Join(missingHints, "、"))
		} else {
			hint = fmt.Sprintf("建议先补齐%s，或开启边聊边补图", strings.Join(missingHints, "、"))
		}
		name := profile.Name
		if name == "" {
			name = cid
		}
		rows = append(rows, map[string]any{
			"id":                   cid,
			"name":                 name,
			"active":               cid == charState.ActiveCharacterID,
			"total_assets":         len(items),
			"daily_count":          dailyCount,
			"try_on_count":         tryOnCount,
			"has_day":              hasDay,
			"has_evening_or_night": hasEveOrNight,
			"has_mirror":           hasMirror,
			"ready":                ready,
			"readiness_hint":       hint,
			"style_anchor":         profile.StyleAnchor,
			"reference_image":      profile.ReferenceImage,
		})
	}
	return map[string]any{
		"active_character_id": charState.ActiveCharacterID,
		"characters":          rows,
	}
}

func (s *CoreServer) photoStatus(ownerID string) (map[string]any, error) {
	status := s.replenish.StatusSnapshot()
	// Filter recent_tasks to this owner
	var ownerTasks []any
	if tasks, ok := status["recent_tasks"].([]any); ok {
		for _, t := range tasks {
			if m, ok := t.(map[string]any); ok {
				if oid, _ := m["owner_id"].(string); oid == ownerID {
					ownerTasks = append(ownerTasks, m)
				}
			}
		}
	}
	if ownerTasks == nil {
		ownerTasks = []any{}
	}
	status["recent_tasks"] = ownerTasks

	type shareRow struct {
		At     string `json:"at"`
		Scene  any    `json:"scene"`
		Origin string `json:"origin"`
	}
	var shares []shareRow
	owner := s.cfg.Owners[ownerID]
	for _, cid := range owner.SortedCharacterIDs() {
		err := s.storage.WithTransaction(cid, ownerID, func(tx *state.Transaction) error {
			for _, row := range tx.Deliveries {
				if stStr, _ := row["status"].(string); stStr == "CONFIRMED" {
					at, _ := row["updated_at"].(string)
					origin, _ := row["photo_origin"].(string)
					if origin == "" {
						origin = "unknown"
					}
					shares = append(shares, shareRow{
						At:     at,
						Scene:  row["scene_tag"],
						Origin: origin,
					})
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(shares, func(i, j int) bool { return shares[i].At > shares[j].At })
	if len(shares) > 5 {
		shares = shares[:5]
	}
	if shares == nil {
		shares = []shareRow{}
	}
	status["recent_shares"] = shares

	summary := s.charactersSummary(ownerID)
	for k, v := range summary {
		status[k] = v
	}
	return status, nil
}

// 1. GET /healthz
func (s *CoreServer) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwner(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// 2. GET /v1/characters
func (s *CoreServer) handleListCharacters(w http.ResponseWriter, r *http.Request) {
	ownerID, ok := s.requireOwner(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	res := s.charactersSummary(ownerID)
	res["ok"] = true
	writeJSON(w, http.StatusOK, res)
}

type activeCharacterRequest struct {
	CharacterID    string  `json:"character_id"`
	Name           string  `json:"name"`
	StyleAnchor    *string `json:"style_anchor"`
	ReferenceImage *string `json:"reference_image"`
}

// 3. POST /v1/characters/active
func (s *CoreServer) handleSetActiveCharacter(w http.ResponseWriter, r *http.Request) {
	ownerID, ok := s.requireOwner(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")

	var req activeCharacterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "Invalid JSON body")
		return
	}
	if !config.IdentifierRe.MatchString(req.CharacterID) {
		writeError(w, http.StatusUnprocessableEntity, "Invalid character_id")
		return
	}
	owner := s.cfg.Owners[ownerID]
	if _, isStatic := s.cfg.Characters[req.CharacterID]; isStatic && !owner.HasCharacter(req.CharacterID) {
		writeError(w, http.StatusNotFound, "Character not found")
		return
	}
	defaultCID := s.defaultCharacterFor(ownerID)
	if _, err := s.settings.UpsertCharacterProfile(
		req.CharacterID, req.Name, req.StyleAnchor, req.ReferenceImage, true, defaultCID,
	); err != nil {
		if errors.Is(err, os.ErrPermission) {
			writeError(w, http.StatusInternalServerError, "无法保存当前角色设置。")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	res := s.charactersSummary(ownerID)
	res["ok"] = true
	writeJSON(w, http.StatusOK, res)
}

// 4. GET /v1/replenish/status
func (s *CoreServer) handleReplenishStatus(w http.ResponseWriter, r *http.Request) {
	ownerID, ok := s.requireOwner(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	status, err := s.photoStatus(ownerID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Core state is unavailable")
		return
	}
	status["ok"] = true
	writeJSON(w, http.StatusOK, status)
}

type replenishConfigRequest struct {
	Enabled             *bool    `json:"enabled"`
	Preset              *string  `json:"preset"`
	MaxDailyCount       *int     `json:"max_daily_count"`
	MinIntervalMinutes  *int     `json:"min_interval_minutes"`
	MaxDailyCNY         *float64 `json:"max_daily_cny"`
	Model               *string  `json:"model"`
	AcknowledgedBilling *bool    `json:"acknowledged_billing"`
	APIKey              *string  `json:"api_key"`
}

// 5. POST /v1/replenish/config
func (s *CoreServer) handleReplenishConfig(w http.ResponseWriter, r *http.Request) {
	ownerID, ok := s.requireOwner(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var req replenishConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "Invalid JSON body")
		return
	}
	if req.Enabled != nil && *req.Enabled && (req.AcknowledgedBilling == nil || !*req.AcknowledgedBilling) {
		writeError(w, http.StatusBadRequest, "开启自动补图前请明确确认计费。")
		return
	}
	if req.APIKey != nil {
		normKey, err := config.NormalizeKey(*req.APIKey)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := s.settings.SaveKey(normKey, config.SeedreamProvider); err != nil {
			writeError(w, http.StatusInternalServerError, "无法保存异步补图设置。")
			return
		}
	}
	hasUpdates := req.Enabled != nil || req.Preset != nil || req.MaxDailyCount != nil ||
		req.MinIntervalMinutes != nil || req.MaxDailyCNY != nil || req.Model != nil || req.AcknowledgedBilling != nil
	if hasUpdates {
		patch := config.ReplenishConfigPatch{
			Enabled:             req.Enabled,
			Preset:              req.Preset,
			MaxDailyCount:       req.MaxDailyCount,
			MinIntervalMinutes:  req.MinIntervalMinutes,
			MaxDailyCNY:         req.MaxDailyCNY,
			Model:               req.Model,
			AcknowledgedBilling: req.AcknowledgedBilling,
		}
		if _, err := s.settings.SaveReplenishConfig(patch, "ARK_API_KEY"); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	status, err := s.photoStatus(ownerID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Core state is unavailable")
		return
	}
	status["ok"] = true
	writeJSON(w, http.StatusOK, status)
}

type evaluateRequest struct {
	CharacterID              string  `json:"character_id"`
	OwnerID                  *string `json:"owner_id"`
	RequestID                string  `json:"request_id"`
	UserText                 string  `json:"user_text"`
	AllowMedia               *bool   `json:"allow_media"`
	IncludeVerifiedLocalPath *bool   `json:"include_verified_local_path"`
	Mode                     *string `json:"mode"`
	SceneHint                *string `json:"scene_hint"`
	OutfitHint               *string `json:"outfit_hint"`
	Occasion                 *string `json:"occasion"`
	PreferGIF                *bool   `json:"prefer_gif"`
}

// fingerprintPayload matches Python Pydantic's EvaluateRequest.model_dump_json(exclude=excluded)
// field order and omitempty rules for 100% cross-restart compatibility.
type fingerprintPayload struct {
	CharacterID              string  `json:"character_id"`
	UserText                 string  `json:"user_text"`
	AllowMedia               bool    `json:"allow_media"`
	IncludeVerifiedLocalPath bool    `json:"include_verified_local_path"`
	Mode                     *string `json:"mode,omitempty"`
	SceneHint                *string `json:"scene_hint,omitempty"`
	OutfitHint               *string `json:"outfit_hint,omitempty"`
	Occasion                 *string `json:"occasion,omitempty"`
	PreferGIF                bool    `json:"prefer_gif,omitempty"`
}

func computeEvaluateFingerprint(req evaluateRequest, allowMedia, includeVerified, preferGIF bool) string {
	fp := fingerprintPayload{
		CharacterID:              req.CharacterID,
		UserText:                 req.UserText,
		AllowMedia:               allowMedia,
		IncludeVerifiedLocalPath: includeVerified,
		Mode:                     req.Mode,
		SceneHint:                req.SceneHint,
		OutfitHint:               req.OutfitHint,
		Occasion:                 req.Occasion,
		PreferGIF:                preferGIF,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(fp)
	raw := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// 6. POST /v1/life/evaluate
func (s *CoreServer) handleEvaluate(w http.ResponseWriter, r *http.Request) {
	ownerID, ok := s.requireOwner(w, r)
	if !ok {
		return
	}

	var req evaluateRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "Invalid request payload: "+err.Error())
		return
	}
	if err := dec.Decode(&struct{}{}); err == nil {
		writeError(w, http.StatusUnprocessableEntity, "Trailing JSON data")
		return
	}

	// Strict field validation matching Pydantic EvaluateRequest
	if !config.IdentifierRe.MatchString(req.CharacterID) {
		writeError(w, http.StatusUnprocessableEntity, "Invalid character_id")
		return
	}
	if req.OwnerID != nil && !config.IdentifierRe.MatchString(*req.OwnerID) {
		writeError(w, http.StatusUnprocessableEntity, "Invalid owner_id")
		return
	}
	if !requestIDRe.MatchString(req.RequestID) {
		writeError(w, http.StatusUnprocessableEntity, "Invalid request_id")
		return
	}
	if len(req.UserText) > 16384 {
		writeError(w, http.StatusUnprocessableEntity, "user_text exceeds max_length")
		return
	}
	if req.Mode != nil {
		switch *req.Mode {
		case "daily", "scene", "wardrobe", "try_on", "wear", "context":
		default:
			writeError(w, http.StatusUnprocessableEntity, "Invalid mode")
			return
		}
	}
	if req.SceneHint != nil && len(*req.SceneHint) > 128 {
		writeError(w, http.StatusUnprocessableEntity, "scene_hint exceeds max_length")
		return
	}
	if req.OutfitHint != nil && len(*req.OutfitHint) > 128 {
		writeError(w, http.StatusUnprocessableEntity, "outfit_hint exceeds max_length")
		return
	}
	if req.Occasion != nil {
		switch *req.Occasion {
		case "outing", "lounge", "casual":
		default:
			writeError(w, http.StatusUnprocessableEntity, "Invalid occasion")
			return
		}
	}

	allowMedia := true
	if req.AllowMedia != nil {
		allowMedia = *req.AllowMedia
	}
	includeVerified := false
	if req.IncludeVerifiedLocalPath != nil {
		includeVerified = *req.IncludeVerifiedLocalPath
	}
	preferGIF := false
	if req.PreferGIF != nil {
		preferGIF = *req.PreferGIF
	}

	if req.OwnerID != nil && *req.OwnerID != ownerID {
		writeError(w, http.StatusForbidden, "Owner does not match bearer token")
		return
	}
	if includeVerified && !s.cfg.Owners[ownerID].TrustedLocalPaths {
		writeError(w, http.StatusForbidden, "Trusted local media is not enabled for this owner")
		return
	}

	characterID, baseCID, errCode, errMsg := s.resolveCharacter(req.CharacterID, ownerID)
	if errCode != 0 {
		writeError(w, errCode, errMsg)
		return
	}

	fingerprint := computeEvaluateFingerprint(req, allowMedia, includeVerified, preferGIF)

	var postCommitHook func()
	var responsePayload map[string]any
	replayed := false
	httpErrCode := 0
	httpErrMsg := ""

	err := s.storage.WithTransaction(characterID, ownerID, func(tx *state.Transaction) error {
		if receipt, exists := tx.Requests[req.RequestID]; exists {
			if receipt.Fingerprint != fingerprint {
				httpErrCode = http.StatusConflict
				httpErrMsg = "request_id already used for different content"
				return nil
			}
			replayed = true
			responsePayload = receipt.Response
			return nil
		}

		catalog, err := assets.LoadCatalog(s.cfg, characterID, ownerID, baseCID)
		if err != nil {
			httpErrCode = http.StatusServiceUnavailable
			httpErrMsg = "Asset catalogue is unavailable"
			return nil
		}

		if sticky, ok := tx.State["sticky_state"].(map[string]any); ok && sticky != nil {
			itemID, _ := sticky["item_id"].(string)
			mediaPath, _ := sticky["media_path"].(string)
			if catItem, exists := catalog[itemID]; !exists || catItem.AbsPath != mediaPath {
				tx.State["sticky_state"] = nil
			}
		}

		intent := state.ParseLifeIntent(req.UserText)
		reqMode := ""
		if req.Mode != nil {
			reqMode = *req.Mode
		}
		sceneHint := ""
		if req.SceneHint != nil {
			sceneHint = *req.SceneHint
		}
		outfitHint := ""
		if req.OutfitHint != nil {
			outfitHint = *req.OutfitHint
		}
		occasion := ""
		if req.Occasion != nil {
			occasion = *req.Occasion
		}

		contextOnly := reqMode == "context"
		canSend := !contextOnly && allowMedia && tx.PendingDeliveryID == nil

		var storeForEngine state.LifeStateStore = tx
		var contextTx *state.Transaction
		if contextOnly {
			contextTx = &state.Transaction{State: deepCopyMap(tx.State)}
			storeForEngine = contextTx
		}

		engine, err := s.buildEngine(characterID, baseCID, storeForEngine, catalog)
		if err != nil {
			httpErrCode = http.StatusServiceUnavailable
			httpErrMsg = "Core state is unavailable"
			return nil
		}

		result := engine.Evaluate(state.EvaluateOptions{
			Mode:                     reqMode,
			UserText:                 req.UserText,
			RecordSend:               canSend,
			DeferSend:                true,
			ExplicitMediaRequest:     intent.ExplicitMedia,
			ForceNewPlace:            intent.ChangePlace,
			ForceNewPose:             intent.ChangePose,
			PreferChibi:              intent.PreferChibi,
			PreferGIF:                intent.PreferGIF,
			SceneHint:                sceneHint,
			OutfitHint:               outfitHint,
			Occasion:                 occasion,
			SoftGIF:                  preferGIF,
			AllowSceneOutfitFallback: false,
		})

		if contextOnly && contextTx != nil && shouldPersistContextState(tx.State, contextTx.State, result, float64(time.Now().UTC().UnixNano())/1e9) {
			tx.State = contextTx.State
		}

		if canSend && s.replenish != nil {
			postCommitHook = s.replenish.PlanGap(ReplenishGapRequest{
				CharacterID: characterID,
				OwnerID:     ownerID,
				Result:      result,
				Catalog:     catalog,
				ReqMode:     reqMode,
				SceneHint:   sceneHint,
				OutfitHint:  outfitHint,
				UserText:    req.UserText,
			})
		}

		mediaPathStr, _ := result["media_path"].(string)
		delete(result, "media_path")
		delete(result, "raw_media_path")
		delete(result, "sister_parent_path")
		delete(result, "sister_refusal_trigger")
		delete(result, "bonus_sister")

		var blocking any = nil
		if allowMedia && tx.PendingDeliveryID != nil {
			blocking = *tx.PendingDeliveryID
		}
		result["delivery_id"] = nil
		result["media_url"] = nil
		result["verified_local_path"] = nil
		result["blocking_delivery_id"] = blocking

		if shouldSend, _ := result["should_send_image"].(bool); shouldSend {
			deliveryID := fmt.Sprintf("%s.%s", characterID, randomHex16())
			itemID, _ := result["item_id"].(string)
			catItem := catalog[itemID]
			tx.PendingDeliveryID = &deliveryID

			nowUTC := time.Now().UTC()
			resMode, _ := result["mode"].(string)
			if resMode == "" {
				resMode = "daily"
			}
			selectedAt := float64(nowUTC.UnixNano()) / 1e9
			if resMode != "try_on" {
				if sticky, ok := tx.State["sticky_state"].(map[string]any); ok && sticky != nil {
					selectedAt = toFloat64Any(sticky["rolled_at"])
				}
			}

			tx.Deliveries[deliveryID] = map[string]any{
				"delivery_id":  deliveryID,
				"character_id": characterID,
				"request_id":   req.RequestID,
				"status":       "RESERVED",
				"item_id":      itemID,
				"media_path":   mediaPathStr,
				"photo_origin": catItem.PhotoOrigin,
				"scene_tag":    result["scene_tag"],
				"mode":         resMode,
				"outfit":       result["outfit_id"],
				"resend":       result["resend"],
				"selected_at":  selectedAt,
				"updated_at":   nowUTC.Format(time.RFC3339Nano),
			}
			result["delivery_id"] = deliveryID
			result["media_url"] = s.signer.URL(characterID, ownerID, itemID, deliveryID)

			if includeVerified {
				if f, _, openErr := media.OpenMedia(catItem.Root, catItem.RelPath, catItem.AbsPath); openErr == nil {
					_ = f.Close()
					result["verified_local_path"] = mediaPathStr
					if opaqueURL, opErr := s.opaque.Issue(characterID, ownerID, itemID, deliveryID); opErr == nil {
						result["opaque_media_url"] = opaqueURL
					}
				}
			}
		}

		tx.Requests[req.RequestID] = state.RequestReceipt{
			Fingerprint: fingerprint,
			Response:    result,
		}
		if err := s.storage.Commit(characterID, ownerID, tx); err != nil {
			return err
		}
		responsePayload = result
		return nil
	})

	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Core state is unavailable")
		return
	}
	if httpErrCode != 0 {
		writeError(w, httpErrCode, httpErrMsg)
		return
	}
	if postCommitHook != nil {
		postCommitHook()
	}
	if replayed {
		w.Header().Set("Idempotency-Replayed", "true")
	} else {
		w.Header().Set("Idempotency-Replayed", "false")
	}
	writeJSON(w, http.StatusOK, responsePayload)
}

func deliveryOutput(d map[string]any) map[string]any {
	return map[string]any{
		"delivery_id":  d["delivery_id"],
		"character_id": d["character_id"],
		"request_id":   d["request_id"],
		"item_id":      d["item_id"],
		"status":       d["status"],
		"updated_at":   d["updated_at"],
	}
}

// 7. GET /v1/deliveries/{delivery_id}
func (s *CoreServer) handleDeliveryStatus(w http.ResponseWriter, r *http.Request) {
	ownerID, ok := s.requireOwner(w, r)
	if !ok {
		return
	}
	deliveryID := r.PathValue("delivery_id")
	characterID, _, valid := s.deliveryCharacter(deliveryID, ownerID)
	if !valid {
		writeError(w, http.StatusNotFound, "Delivery not found")
		return
	}
	var out map[string]any
	notFound := false
	err := s.storage.WithTransaction(characterID, ownerID, func(tx *state.Transaction) error {
		d, exists := tx.Deliveries[deliveryID]
		if !exists {
			notFound = true
			return nil
		}
		out = deliveryOutput(d)
		return nil
	})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Core state is unavailable")
		return
	}
	if notFound {
		writeError(w, http.StatusNotFound, "Delivery not found")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *CoreServer) handleUpdateDelivery(w http.ResponseWriter, r *http.Request, destination string) {
	ownerID, ok := s.requireOwner(w, r)
	if !ok {
		return
	}
	deliveryID := r.PathValue("delivery_id")
	characterID, baseCID, valid := s.deliveryCharacter(deliveryID, ownerID)
	if !valid {
		writeError(w, http.StatusNotFound, "Delivery not found")
		return
	}

	var out map[string]any
	errCode := 0
	errMsg := ""
	err := s.storage.WithTransaction(characterID, ownerID, func(tx *state.Transaction) error {
		d, exists := tx.Deliveries[deliveryID]
		if !exists {
			errCode = http.StatusNotFound
			errMsg = "Delivery not found"
			return nil
		}
		curStatus, _ := d["status"].(string)
		if curStatus == destination {
			out = deliveryOutput(d)
			return nil
		}
		if curStatus != "RESERVED" && curStatus != "UNKNOWN" {
			errCode = http.StatusConflict
			errMsg = "Delivery already resolved with a different outcome"
			return nil
		}
		nowUTC := time.Now().UTC()
		if destination == "CONFIRMED" {
			eng, err := s.buildEngine(characterID, baseCID, tx, nil)
			if err != nil {
				return state.ErrStoredState
			}
			mediaPath, _ := d["media_path"].(string)
			sceneTag, _ := d["scene_tag"].(string)
			mode, _ := d["mode"].(string)
			outfit, _ := d["outfit"].(string)
			resend, _ := d["resend"].(bool)
			eng.ConfirmDelivery(state.ConfirmDeliveryOptions{
				MediaPath:  mediaPath,
				SceneTag:   sceneTag,
				SelectedAt: toFloat64Any(d["selected_at"]),
				Mode:       mode,
				Outfit:     outfit,
				Resend:     resend,
				NowDT:      &nowUTC,
			})
		}
		d["status"] = destination
		d["updated_at"] = nowUTC.Format(time.RFC3339Nano)
		if destination != "UNKNOWN" {
			tx.PendingDeliveryID = nil
		}
		if err := s.storage.Commit(characterID, ownerID, tx); err != nil {
			return err
		}
		out = deliveryOutput(d)
		return nil
	})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Core state is unavailable")
		return
	}
	if errCode != 0 {
		writeError(w, errCode, errMsg)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// 8. POST /v1/deliveries/{delivery_id}/confirm
func (s *CoreServer) handleConfirmDelivery(w http.ResponseWriter, r *http.Request) {
	s.handleUpdateDelivery(w, r, "CONFIRMED")
}

// 9. POST /v1/deliveries/{delivery_id}/release
func (s *CoreServer) handleReleaseDelivery(w http.ResponseWriter, r *http.Request) {
	s.handleUpdateDelivery(w, r, "RELEASED")
}

// 10. POST /v1/deliveries/{delivery_id}/unknown
func (s *CoreServer) handleUnknownDelivery(w http.ResponseWriter, r *http.Request) {
	s.handleUpdateDelivery(w, r, "UNKNOWN")
}

// 11. GET /v1/characters/{character_id}/owners/{owner_id}/media/{item_id...}
func (s *CoreServer) handleSignedMedia(w http.ResponseWriter, r *http.Request) {
	characterID := r.PathValue("character_id")
	ownerID := r.PathValue("owner_id")
	itemID := r.PathValue("item_id")

	if !config.IdentifierRe.MatchString(characterID) || !config.IdentifierRe.MatchString(ownerID) {
		writeError(w, http.StatusUnprocessableEntity, "Invalid identifier")
		return
	}

	if token, hasAuth := extractBearer(r); hasAuth {
		if s.auth.Lookup(token) != ownerID {
			writeError(w, http.StatusForbidden, "Owner does not match media signature")
			return
		}
	}

	q := r.URL.Query()
	deliveryID := q.Get("delivery_id")
	expires, _ := strconv.ParseInt(q.Get("expires"), 10, 64)
	sig := q.Get("sig")

	if !s.signer.Valid(characterID, ownerID, itemID, deliveryID, expires, sig) {
		writeError(w, http.StatusForbidden, "Invalid or expired media signature")
		return
	}
	if !s.ready.Load() {
		writeError(w, http.StatusServiceUnavailable, "Core service is not ready")
		return
	}
	s.serveDeliveryMedia(w, characterID, ownerID, itemID, deliveryID, "no-store")
}

// 12. GET /v1/media/{opaque_id}
func (s *CoreServer) handleOpaqueMedia(w http.ResponseWriter, r *http.Request) {
	if !s.ready.Load() {
		writeError(w, http.StatusServiceUnavailable, "Core service is not ready")
		return
	}
	opaqueID := r.PathValue("opaque_id")
	rec := s.opaque.Lookup(opaqueID)
	if rec == nil {
		writeError(w, http.StatusNotFound, "Image not found")
		return
	}
	s.serveDeliveryMedia(w, rec.CharacterID, rec.OwnerID, rec.ItemID, rec.DeliveryID, "private, max-age=86400")
}

func (s *CoreServer) serveDeliveryMedia(w http.ResponseWriter, characterID, ownerID, itemID, deliveryID, cacheControl string) {
	if _, ok := s.cfg.Owners[ownerID]; !ok {
		writeError(w, http.StatusNotFound, "Image not found")
		return
	}
	resolvedCID, baseCID, errCode, _ := s.resolveCharacter(characterID, ownerID)
	if errCode != 0 {
		writeError(w, http.StatusNotFound, "Image not found")
		return
	}
	catalog, err := assets.LoadCatalog(s.cfg, resolvedCID, ownerID, baseCID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Asset catalogue is unavailable")
		return
	}
	item, exists := catalog[itemID]
	if !exists {
		writeError(w, http.StatusNotFound, "Image not found")
		return
	}

	deliveryValid := false
	err = s.storage.WithTransaction(characterID, ownerID, func(tx *state.Transaction) error {
		d, ok := tx.Deliveries[deliveryID]
		if !ok {
			return nil
		}
		dItemID, _ := d["item_id"].(string)
		dMediaPath, _ := d["media_path"].(string)
		dStatus, _ := d["status"].(string)
		if dItemID == itemID && dMediaPath == item.AbsPath && (dStatus == "RESERVED" || dStatus == "CONFIRMED") {
			deliveryValid = true
		}
		return nil
	})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Core state is unavailable")
		return
	}
	if !deliveryValid {
		writeError(w, http.StatusNotFound, "Image not found for this delivery")
		return
	}

	f, contentType, err := media.OpenMedia(item.Root, item.RelPath, item.AbsPath)
	if err != nil {
		writeError(w, http.StatusNotFound, "Image not found")
		return
	}
	defer f.Close()

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)

	buf := make([]byte, 64*1024)
	_, _ = io.CopyBuffer(w, f, buf)
}

func randomHex16() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func deepCopyMap(src map[string]any) map[string]any {
	if src == nil {
		return map[string]any{}
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = deepCopyAny(v)
	}
	return dst
}

func deepCopyAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return deepCopyMap(x)
	case []any:
		cp := make([]any, len(x))
		for i, item := range x {
			cp[i] = deepCopyAny(item)
		}
		return cp
	case []string:
		cp := make([]string, len(x))
		copy(cp, x)
		return cp
	default:
		return v
	}
}

// shouldPersistContextState returns true when mode="context" rolled a valid new sticky_state
// because the previous sticky_state was missing, expired, or invalidated by a date/slot/outfit change.
// When an active sticky_state is still valid, context calls remain strictly read-only.
func shouldPersistContextState(prevState, nextState, result map[string]any, nowTS float64) bool {
	if ok, _ := result["ok"].(bool); !ok {
		return false
	}
	nextSticky, _ := nextState["sticky_state"].(map[string]any)
	if nextSticky == nil {
		return false
	}
	prevSticky, _ := prevState["sticky_state"].(map[string]any)
	if prevSticky == nil {
		return true
	}
	if toFloat64Any(prevSticky["locked_until"]) <= nowTS {
		return true
	}
	prevDate, _ := prevState["date"].(string)
	nextDate, _ := nextState["date"].(string)
	if prevDate != nextDate {
		return true
	}
	prevSlot, _ := prevSticky["time_slot"].(string)
	nextSlot, _ := nextSticky["time_slot"].(string)
	if prevSlot != nextSlot {
		return true
	}
	prevOutfit, _ := prevSticky["outfit"].(string)
	curOutfit, _ := prevState["daily_outfit"].(string)
	if curOutfit != "" && prevOutfit != curOutfit {
		return true
	}
	return false
}
