package studio

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/frameless-lab/tokilife"
	"github.com/frameless-lab/tokilife/internal/assets"
	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/imagegen"
	"github.com/frameless-lab/tokilife/internal/media"
	"github.com/frameless-lab/tokilife/internal/studio/webui"
)

var (
	jobIDRe          = regexp.MustCompile(`^[0-9a-f]{32}$`)
	idempotencyKeyRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	shotNumRe        = regexp.MustCompile(`(?i)^shot_(\d+)\.png$`)
	safeFilenameRe   = regexp.MustCompile(`[^A-Za-z0-9._\-\p{Han}]+`)
	safeShotIDRe     = regexp.MustCompile(`[^A-Za-z0-9._\-]+`)
)

var builtinSceneLabels = []struct {
	ID       string
	Name     string
	TimeSlot string
	SceneTag string
}{
	{"living_room_afternoon", "客厅午后", "day", "sofa"},
	{"study_desk_day", "书桌傍晚", "evening", "desk"},
	{"bedroom_cozy_night", "卧室柔光", "late_night", "bed"},
}

var builtinOutfitLabels = []struct {
	ID   string
	Name string
}{
	{"beige_coat_gray_skirt", "米色外套深灰长裙"},
	{"dark_vest_light_skirt", "深色马甲浅色长裙"},
	{"home_casual", "居家休闲风"},
}

// Options configures StudioServer construction.
type Options struct {
	DefaultCharacterID string
	DefaultWorkDir     string
	SettingsPath       string
	SettingsStore      *config.LocalSettingsStore
	StaticDir          string // optional override for dev mode; empty uses //go:embed
	ProviderConfig     *imagegen.ProvidersConfigFile
	HTTPClient         *http.Client
	Channel            *StudioChannel
	Logger             *slog.Logger
}

// StudioServer implements all 27 Studio WebUI HTTP routes using net/http and //go:embed.
type StudioServer struct {
	defaultCharacterID string
	workDir            string
	staticDir          string
	settings           *config.LocalSettingsStore
	channel            StudioChannel
	providerCfg        *imagegen.ProvidersConfigFile
	httpClient         *http.Client
	logger             *slog.Logger
	serverID           string
	embedVer           string

	mux *http.ServeMux

	submitMu sync.Mutex
	busy     map[string]string
	jobsMu   sync.Mutex
	jobs     map[string]map[string]any
	jobsCtx  context.Context
	cancelFn context.CancelFunc
	jobsCh   chan func()
	jobsWG   sync.WaitGroup
	closed   bool
	refPack  refPackState
}

// New constructs a StudioServer and starts its bounded background job workers.
func New(opts Options) (*StudioServer, error) {
	workDir := strings.TrimSpace(opts.DefaultWorkDir)
	if workDir == "" {
		workDir = filepath.Join(".", "studio-out")
	}
	absWork, err := filepath.Abs(workDir)
	if err != nil {
		return nil, err
	}

	settingsStore := opts.SettingsStore
	if settingsStore == nil {
		sp := strings.TrimSpace(opts.SettingsPath)
		if sp == "" {
			sp = filepath.Join(absWork, ".local_settings.json")
		}
		settingsStore = config.NewLocalSettingsStore(sp)
	}

	ch := DefaultChannel
	if opts.Channel != nil {
		ch = *opts.Channel
	}
	provCfg := opts.ProviderConfig
	if provCfg == nil {
		provCfg, _ = imagegen.LoadProviderConfig("")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}

	ctx, cancel := context.WithCancel(context.Background())
	s := &StudioServer{
		workDir:            absWork,
		defaultCharacterID: firstNonEmpty(opts.DefaultCharacterID, config.DefaultCharacterID),
		busy:               map[string]string{},
		staticDir:          strings.TrimSpace(opts.StaticDir),
		settings:           settingsStore,
		channel:            ch,
		providerCfg:        provCfg,
		httpClient:         opts.HTTPClient,
		logger:             logger,
		serverID:           randomHex16(),
		embedVer:           strconv.FormatInt(time.Now().Unix(), 10),
		mux:                http.NewServeMux(),
		jobs:               make(map[string]map[string]any),
		jobsCtx:            ctx,
		cancelFn:           cancel,
		jobsCh:             make(chan func(), 32),
	}
	for i := 0; i < 2; i++ {
		s.jobsWG.Add(1)
		go func() {
			defer s.jobsWG.Done()
			for fn := range s.jobsCh {
				func() {
					defer func() {
						if r := recover(); r != nil && s.logger != nil {
							s.logger.Error("studio worker panic", "panic", r, "stack", string(debug.Stack()))
						}
					}()
					fn()
				}()
			}
		}()
	}
	s.registerRoutes()
	return s, nil
}

// Handler returns the root http.Handler for Studio.
func (s *StudioServer) Handler() http.Handler {
	return s.mux
}

// Shutdown cancels in-flight Studio jobs and waits for background workers to exit cleanly.
func (s *StudioServer) Shutdown() {
	s.jobsMu.Lock()
	if s.closed {
		s.jobsMu.Unlock()
		return
	}
	s.closed = true
	close(s.jobsCh)
	s.jobsMu.Unlock()

	s.cancelFn()
	done := make(chan struct{})
	go func() {
		s.jobsWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
}

// ListenAndServe serves Studio on addr and shuts down gracefully when ctx is cancelled.
func (s *StudioServer) ListenAndServe(ctx context.Context, addr string) error {
	defer s.Shutdown()
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		s.logger.Info("tokilife studio listening", "addr", addr)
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
		s.logger.Info("shutting down tokilife studio")
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		return <-errCh
	}
}

func (s *StudioServer) registerRoutes() {
	// 1-2. Frontend static & index
	s.mux.HandleFunc("GET /{$}", s.handleIndex)
	s.mux.HandleFunc("GET /static/{filepath...}", s.handleStatic)
	s.registerAPIRoutes(s.mux)
}

// APIHandler serves the JSON/media routes and isolated canvas assets without the
// standalone page shell or static assets. The management console mounts it
// behind its own authenticated same-origin prefix so the embedded, same-skin
// studio canvas reuses these capabilities without a second top bar.
func (s *StudioServer) APIHandler() http.Handler {
	mux := http.NewServeMux()
	s.registerAPIRoutes(mux)
	mux.HandleFunc("GET /canvas/{asset}", serveCanvasAsset)
	return mux
}

// Only the console uses this fragment. Never serve a second standalone page.
func serveCanvasAsset(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("asset")
	switch name {
	case "index.html", "styles.css", "app.js", "seaside.webp", "moonlit-studio.webp":
	default:
		http.NotFound(w, r)
		return
	}
	raw, err := webui.StaticFS.ReadFile("static/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch name {
	case "index.html":
		_, body, start := strings.Cut(string(raw), "<body>")
		body, _, end := strings.Cut(body, "<script")
		if !start || !end {
			http.Error(w, "studio canvas unavailable", http.StatusInternalServerError)
			return
		}
		// Keep hidden status elements for the shared controller, omit the logo request.
		body = strings.ReplaceAll(body, `src="/static/tokilife.svg"`, "")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		raw = []byte(body)
	case "styles.css":
		css := strings.NewReplacer(":root", ".studio-root", "\nbody {", "\n.studio-root {").Replace(string(raw))
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		raw = []byte(css)
	case "app.js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	default:
		w.Header().Set("Content-Type", "image/webp")
	}
	_, _ = w.Write(raw)
}

func (s *StudioServer) registerAPIRoutes(mux *http.ServeMux) {
	// 3-12. Bootstrap, settings, presets, library, replenish, characters
	mux.HandleFunc("GET /api/studio/bootstrap", s.handleBootstrap)
	mux.HandleFunc("GET /api/settings", s.handleGetSettings)
	mux.HandleFunc("POST /api/settings", s.handlePostSettings)
	mux.HandleFunc("POST /api/settings/test", s.handleTestSettings)
	mux.HandleFunc("GET /api/presets", s.handlePresets)
	mux.HandleFunc("GET /api/studio/ref-thumbs", s.handleRefThumbs)
	mux.HandleFunc("GET /api/studio/ref-thumbs/file/{category}/{filename}", s.handleRefThumbFile)
	mux.HandleFunc("GET /api/studio/refpack/original", s.handleRefOriginal)
	mux.HandleFunc("GET /api/studio/refpack/status", s.handleRefPackStatus)
	mux.HandleFunc("POST /api/studio/refpack/download", s.handleRefPackDownload)
	mux.HandleFunc("POST /api/studio/refpack/import", s.handleRefPackImport)
	mux.HandleFunc("GET /api/studio/library", s.handleGetLibrary)
	mux.HandleFunc("POST /api/studio/library/config", s.handlePostLibraryConfig)
	mux.HandleFunc("GET /api/studio/replenish", s.handleGetReplenish)
	mux.HandleFunc("POST /api/studio/replenish", s.handlePostReplenish)
	mux.HandleFunc("GET /api/studio/characters", s.handleGetCharacters)
	mux.HandleFunc("POST /api/studio/characters/active", s.handlePostActiveCharacter)

	// 13-20. Publish, builtin scenes/outfits, refs upload/promote, secure file preview
	mux.HandleFunc("POST /api/studio/gallery/publish", s.handleGalleryPublish)
	mux.HandleFunc("GET /api/studio/scenes", s.handleBuiltinScenes)
	mux.HandleFunc("GET /api/studio/scenes/{scene_id}/file", s.handleBuiltinSceneFile)
	mux.HandleFunc("GET /api/studio/outfits", s.handleBuiltinOutfits)
	mux.HandleFunc("GET /api/studio/outfits/{outfit_id}/file", s.handleBuiltinOutfitFile)
	mux.HandleFunc("GET /api/studio/style-anchor/file", s.handleStyleAnchorFile)
	mux.HandleFunc("POST /api/studio/refs/upload", s.handleRefsUpload)
	mux.HandleFunc("POST /api/studio/refs/promote", s.handleRefsPromote)
	mux.HandleFunc("GET /api/studio/file", s.handleServeFile)

	// 21-27. Estimate, jobs, plugin import, gallery, rebuild, open output
	mux.HandleFunc("POST /api/studio/estimate", s.handleEstimate)
	mux.HandleFunc("POST /api/studio/jobs", s.handleCreateJob)
	mux.HandleFunc("GET /api/studio/jobs/{job_id}", s.handleGetJob)
	mux.HandleFunc("POST /api/studio/gallery/plugin", s.handlePluginImport)
	mux.HandleFunc("GET /api/studio/gallery", s.handleGetGallery)
	mux.HandleFunc("POST /api/studio/gallery/rebuild", s.handleRebuildGallery)
	mux.HandleFunc("POST /api/studio/output/open", s.handleOpenOutput)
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

func (s *StudioServer) workPath(raw string) string {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return s.workDir
	}
	if abs, err := filepath.Abs(cleaned); err == nil {
		return abs
	}
	return cleaned
}

func (s *StudioServer) allowedRoots(extraDirs ...string) []string {
	roots := []string{s.workDir}
	if s.staticDir != "" {
		roots = append(roots, s.staticDir)
	}
	for _, d := range extraDirs {
		if strings.TrimSpace(d) != "" {
			roots = append(roots, d)
		}
	}
	if lp, err := s.settings.EffectiveLibraryPaths(); err == nil {
		for _, d := range []string{lp.CharactersDir, lp.ScenesDir, lp.WhiteboxDir, lp.OutfitsDir, lp.TargetAssetsDir} {
			if strings.TrimSpace(d) != "" {
				roots = append(roots, d)
			}
		}
	}
	out := make([]string, 0, len(roots))
	for _, r := range roots {
		abs, err := filepath.Abs(r)
		if err != nil {
			continue
		}
		if eval, err := filepath.EvalSymlinks(abs); err == nil {
			abs = eval
		}
		out = append(out, filepath.Clean(abs))
	}
	return out
}

// resolveAllowedFile strictly validates target against allowedRoots using media.UnlinkedPath
// (rejecting path traversal, symlinks, and Windows reparse points).
func (s *StudioServer) resolveAllowedFile(rawPath string, extraDirs ...string) (string, bool) {
	cleaned := strings.TrimSpace(rawPath)
	if cleaned == "" || strings.ContainsRune(cleaned, '\x00') {
		return "", false
	}
	absTarget, err := filepath.Abs(cleaned)
	if err != nil {
		return "", false
	}
	for _, root := range s.allowedRoots(extraDirs...) {
		rel, err := filepath.Rel(root, absTarget)
		if err != nil {
			continue
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if runtime.GOOS == "windows" && !strings.EqualFold(filepath.VolumeName(root), filepath.VolumeName(absTarget)) {
			continue
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		var nonEmpty []string
		for _, p := range parts {
			if p != "" && p != "." {
				nonEmpty = append(nonEmpty, p)
			}
		}
		safePath, err := media.UnlinkedPath(root, nonEmpty...)
		if err == nil {
			return safePath, true
		}
	}
	return "", false
}

// 1. GET /
func (s *StudioServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	var raw []byte
	var err error
	if s.staticDir != "" {
		raw, err = os.ReadFile(filepath.Join(s.staticDir, "index.html"))
	} else {
		raw, err = webui.StaticFS.ReadFile("static/index.html")
	}
	if err != nil {
		writeError(w, http.StatusNotFound, "WebUI index.html not found")
		return
	}
	htmlStr := string(raw)
	for _, asset := range []string{"styles.css", "app.js", "theme.js"} {
		ver := s.embedVer
		if s.staticDir != "" {
			if info, statErr := os.Stat(filepath.Join(s.staticDir, asset)); statErr == nil {
				ver = strconv.FormatInt(info.ModTime().UnixNano(), 10)
			}
		}
		htmlStr = strings.ReplaceAll(htmlStr, "/static/"+asset, "/static/"+asset+"?v="+ver)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(htmlStr))
}

// studioStaticContentType maps common web asset extensions explicitly before
// falling back to mime.TypeByExtension so polluted Windows registry entries
// (e.g. HKCR\.js -> text/plain) cannot break Studio script execution.
func studioStaticContentType(rel string, data []byte) string {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".ico":
		return "image/x-icon"
	case ".woff":
		return "font/woff"
	case ".woff2":
		return "font/woff2"
	}
	if ct := mime.TypeByExtension(filepath.Ext(rel)); ct != "" {
		return ct
	}
	if len(data) > 0 {
		return http.DetectContentType(data)
	}
	return ""
}

// 2. GET /static/{filepath...}
func (s *StudioServer) handleStatic(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimLeft(r.PathValue("filepath"), "/")
	if rel == "" || strings.Contains(rel, "..") || strings.ContainsRune(rel, '\x00') {
		writeError(w, http.StatusNotFound, "Not found")
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if s.staticDir != "" {
		safePath, err := media.UnlinkedPath(s.staticDir, strings.Split(rel, "/")...)
		if err != nil {
			writeError(w, http.StatusNotFound, "Not found")
			return
		}
		if ct := studioStaticContentType(rel, nil); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		http.ServeFile(w, r, safePath)
		return
	}
	sub, err := fs.Sub(webui.StaticFS, "static")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Static FS unavailable")
		return
	}
	f, err := sub.Open(rel)
	if err != nil {
		writeError(w, http.StatusNotFound, "Not found")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		writeError(w, http.StatusNotFound, "Not found")
		return
	}
	ct := studioStaticContentType(rel, data)
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *StudioServer) settingsStatus() (map[string]any, error) {
	key, source, err := s.settings.EffectiveKey(s.channel.KeyEnv, s.channel.ID)
	if err != nil {
		return nil, err
	}
	masked := ""
	if key != "" {
		if len(key) > 4 {
			masked = "****" + key[len(key)-4:]
		} else {
			masked = "****"
		}
	}
	return map[string]any{
		"provider":       s.channel.Provider,
		"has_api_key":    key != "",
		"api_key_masked": masked,
		"source":         source,
	}, nil
}

func (s *StudioServer) libraryPayload() map[string]any {
	lp, _ := s.settings.EffectiveLibraryPaths()
	return ScanLibraryPayload(lp)
}

func (s *StudioServer) replenishPayload() map[string]any {
	st, err := s.settingsStatus()
	if err != nil {
		st = map[string]any{"has_api_key": false, "api_key_masked": "", "source": "none"}
	}
	repCfg, err := s.settings.EffectiveReplenishConfig(s.channel.KeyEnv)
	if err != nil {
		repCfg = config.ReplenishConfig{
			Preset:             "conservative",
			MaxDailyCount:      2,
			MinIntervalMinutes: 120,
			MaxDailyCNY:        1.0,
			Model:              config.DefaultReplenishModel,
		}
	}
	presets := make(map[string]map[string]any, len(config.ReplenishPresets))
	for k, p := range config.ReplenishPresets {
		presets[k] = map[string]any{
			"max_daily_count":      p.MaxDailyCount,
			"min_interval_minutes": p.MinIntervalMinutes,
			"max_daily_cny":        p.MaxDailyCNY,
		}
	}
	return map[string]any{
		"has_api_key":    st["has_api_key"],
		"api_key_masked": st["api_key_masked"],
		"api_key_source": st["source"],
		"config":         repCfg,
		"presets":        presets,
	}
}

func listBuiltinScenes() []map[string]any {
	out := make([]map[string]any, 0, len(builtinSceneLabels))
	for _, sc := range builtinSceneLabels {
		out = append(out, map[string]any{
			"id":          sc.ID,
			"name":        sc.Name,
			"time_slot":   sc.TimeSlot,
			"scene_tag":   sc.SceneTag,
			"preview_url": fmt.Sprintf("/api/studio/scenes/%s/file", sc.ID),
		})
	}
	return out
}

func listBuiltinOutfits() []map[string]any {
	out := make([]map[string]any, 0, len(builtinOutfitLabels))
	for _, outfit := range builtinOutfitLabels {
		out = append(out, map[string]any{
			"id":          outfit.ID,
			"name":        outfit.Name,
			"preview_url": fmt.Sprintf("/api/studio/outfits/%s/file", outfit.ID),
		})
	}
	return out
}

func readBuiltinOutfit(id string) ([]byte, error) {
	return webui.BuiltinOutfitsFS.ReadFile("builtin_outfits/" + id + ".webp")
}

// effectiveChannel returns s.channel augmented with any custom non-Flash model ID
// configured in .local_settings.json (advanced settings).
func (s *StudioServer) effectiveChannel() StudioChannel {
	ch := s.channel
	models := make([]StudioModel, len(s.channel.Models))
	copy(models, s.channel.Models)
	if s.settings != nil {
		if ov, err := s.settings.EffectiveGenerationOverride(config.DefaultV2GenerationProfileID); err == nil {
			customModel := strings.TrimSpace(ov.Model)
			if customModel != "" && !config.IsDeprecatedFlashModel(customModel) {
				exists := false
				for _, m := range models {
					if m.ID == customModel {
						exists = true
						break
					}
				}
				if !exists {
					models = append(models, StudioModel{
						ID:             customModel,
						Label:          "自定义模型 (" + customModel + ")",
						ETAMin:         20,
						ETAMax:         30,
						HasTransparent: true,
						TransETAMin:    60,
						TransETAMax:    90,
					})
				}
			}
		}
	}
	ch.Models = models
	return ch
}

// 3. GET /api/studio/bootstrap
func (s *StudioServer) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	st, _ := s.settingsStatus()
	hasKey, _ := st["has_api_key"].(bool)
	ch := s.effectiveChannel()
	res := ch.Public()
	res["ok"] = true
	res["default_work_dir"] = s.workDir
	res["presets"] = GetStages(ch)
	res["traffic_light"] = TrafficLightRules
	res["builtin_scenes"] = listBuiltinScenes()
	res["builtin_outfits"] = listBuiltinOutfits()
	res["library"] = s.libraryPayload()
	res["replenish"] = s.replenishPayload()
	res["has_api_key"] = hasKey
	res["has_ark_key"] = ch.ID == config.SeedreamProvider && hasKey
	if idx, err := loadRefThumbIndex(); err == nil {
		res["ref_thumbs"] = idx
	}
	res["refpack"] = s.refPackStatusPayload()
	writeJSON(w, http.StatusOK, res)
}

// 4. GET /api/settings
func (s *StudioServer) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	st, err := s.settingsStatus()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "无法读取 Studio 本地 Key 设置。")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// 5. POST /api/settings
func (s *StudioServer) handlePostSettings(w http.ResponseWriter, r *http.Request) {
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0]))
	if ct != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "请使用 application/json 提交 Key 设置。")
		return
	}
	var payload map[string]any
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload == nil {
		writeError(w, http.StatusBadRequest, "Key 设置请求必须是有效的 JSON。")
		return
	}
	if chVal, ok := payload["channel"]; ok {
		if chStr, ok := chVal.(string); !ok || chStr != s.channel.ID {
			writeError(w, http.StatusBadRequest, "请检查当前渠道并刷新页面。")
			return
		}
		delete(payload, "channel")
	}
	field := "api_key"
	if s.channel.ID == config.SeedreamProvider {
		if _, hasLegacy := payload[config.KeyField]; hasLegacy {
			field = config.KeyField
		}
	}
	if len(payload) != 1 {
		writeError(w, http.StatusBadRequest, "请提交 api_key 字段。")
		return
	}
	rawKey, ok := payload[field].(string)
	if !ok {
		writeError(w, http.StatusBadRequest, "API Key 必须是字符串。")
		return
	}
	key, err := config.NormalizeKey(rawKey)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if err := s.settings.SaveKey(key, s.channel.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "无法保存 Studio 本地 Key 设置。")
		return
	}
	st, err := s.settingsStatus()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "无法读取 Studio 本地 Key 设置。")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// POST /api/settings/test
func (s *StudioServer) handleTestSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		APIKey string `json:"api_key"`
		Model  string `json:"model"`
		Save   bool   `json:"save"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}

	rawKey := strings.TrimSpace(req.APIKey)
	if rawKey != "" {
		norm, err := config.NormalizeKey(rawKey)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"ok":         false,
				"error_code": "invalid_key",
				"friendly":   "API Key 格式无效：" + err.Error(),
				"detail":     err.Error(),
			})
			return
		}
		rawKey = norm
	} else {
		k, _, _ := s.settings.EffectiveKey(s.channel.KeyEnv, s.channel.ID)
		rawKey = strings.TrimSpace(k)
	}

	if rawKey == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":         false,
			"error_code": "invalid_key",
			"friendly":   "尚未填写 API Key，请先输入后再测试连通。",
			"detail":     "missing api key",
		})
		return
	}

	endpoint := "https://ark.cn-beijing.volces.com/api/v3/images/generations"
	modelID := strings.TrimSpace(req.Model)
	if modelID == "" && len(s.channel.Models) > 0 {
		modelID = s.channel.Models[0].ID
	}
	if s.providerCfg != nil {
		if pcfg, ok := s.providerCfg.Providers[s.channel.Provider]; ok {
			if strings.TrimSpace(pcfg.BaseURL) != "" {
				endpoint = strings.TrimSpace(pcfg.BaseURL)
			}
			if modelID == "" && strings.TrimSpace(pcfg.Model) != "" {
				modelID = strings.TrimSpace(pcfg.Model)
			}
		}
	}
	modelID = config.NormalizeGenerationModel(modelID)

	// Zero-cost connectivity probe: valid model/prompt/size with invalid response_format.
	// Gateway checks Auth (401) -> Model/Endpoint access (404) -> Quota (402/429) -> response_format (400 InvalidParameter).
	probeBody, _ := json.Marshal(map[string]any{
		"model":           modelID,
		"prompt":          "tokilife connectivity probe",
		"size":            "1024x1024",
		"response_format": "__probe__",
	})
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(probeBody))
	if err != nil {
		code, friendly := imagegen.ClassifyProviderError(err)
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":         false,
			"error_code": code,
			"friendly":   friendly,
			"detail":     err.Error(),
		})
		return
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+rawKey)

	client := s.httpClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		code, friendly := imagegen.ClassifyProviderError(err)
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":         false,
			"error_code": code,
			"friendly":   friendly,
			"detail":     strings.ReplaceAll(err.Error(), rawKey, "****"),
		})
		return
	}
	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()

	respText := strings.TrimSpace(string(rawResp))
	lowResp := strings.ToLower(respText)

	// 2xx or 400 InvalidParameter on response_format proves auth, model access, and network are all valid at zero cost.
	if (resp.StatusCode >= 200 && resp.StatusCode < 300) ||
		(resp.StatusCode == http.StatusBadRequest &&
			(strings.Contains(lowResp, "invalidparameter") || strings.Contains(lowResp, "response_format")) &&
			!strings.Contains(lowResp, "invalidapikey") &&
			!strings.Contains(lowResp, "unauthorized") &&
			!strings.Contains(lowResp, "authentication") &&
			!strings.Contains(lowResp, "modelnotfound") &&
			!strings.Contains(lowResp, "invalidendpointormodel") &&
			!strings.Contains(lowResp, "quota") &&
			!strings.Contains(lowResp, "insufficient")) {
		if req.Save && strings.TrimSpace(req.APIKey) != "" {
			_ = s.settings.SaveKey(rawKey, s.channel.ID)
		}
		st, _ := s.settingsStatus()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"error_code":  "ok",
			"friendly":    "API 连通测试通过！Key 与网络均正常，可以开始解锁高清资源包或生成图片。",
			"has_api_key": st["has_api_key"],
			"refpack":     s.refPackStatusPayload(),
		})
		return
	}

	probeErr := fmt.Errorf("HTTP %d from %s: %s", resp.StatusCode, endpoint, respText)
	code, friendly := imagegen.ClassifyProviderError(probeErr)
	writeJSON(w, http.StatusBadGateway, map[string]any{
		"ok":         false,
		"error_code": code,
		"friendly":   friendly,
		"detail":     strings.ReplaceAll(probeErr.Error(), rawKey, "****"),
	})
}

// 6. GET /api/presets
func (s *StudioServer) handlePresets(w http.ResponseWriter, r *http.Request) {
	ch := s.effectiveChannel()
	res := ch.Public()
	res["ok"] = true
	res["presets"] = GetStarterPresets(ch, s.providerCfg)
	res["builtin_scenes"] = listBuiltinScenes()
	res["builtin_outfits"] = listBuiltinOutfits()
	res["library"] = s.libraryPayload()
	writeJSON(w, http.StatusOK, res)
}

// 7. GET /api/studio/library
func (s *StudioServer) handleGetLibrary(w http.ResponseWriter, r *http.Request) {
	res := s.libraryPayload()
	res["ok"] = true
	writeJSON(w, http.StatusOK, res)
}

// 8. POST /api/studio/library/config
func (s *StudioServer) handlePostLibraryConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CharactersDir   *string `json:"characters_dir"`
		ScenesDir       *string `json:"scenes_dir"`
		WhiteboxDir     *string `json:"whitebox_dir"`
		OutfitsDir      *string `json:"outfits_dir"`
		TargetAssetsDir *string `json:"target_assets_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "无效的 JSON 请求")
		return
	}
	updates := make(map[string]string)
	if req.CharactersDir != nil {
		updates["characters_dir"] = *req.CharactersDir
	}
	if req.ScenesDir != nil {
		updates["scenes_dir"] = *req.ScenesDir
	}
	if req.WhiteboxDir != nil {
		updates["whitebox_dir"] = *req.WhiteboxDir
	}
	if req.OutfitsDir != nil {
		updates["outfits_dir"] = *req.OutfitsDir
	}
	if req.TargetAssetsDir != nil {
		updates["target_assets_dir"] = *req.TargetAssetsDir
	}
	if _, err := s.settings.SaveLibraryPaths(updates); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	res := s.libraryPayload()
	res["ok"] = true
	writeJSON(w, http.StatusOK, res)
}

// 9. GET /api/studio/replenish
func (s *StudioServer) handleGetReplenish(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	res := s.replenishPayload()
	res["ok"] = true
	writeJSON(w, http.StatusOK, res)
}

// 10. POST /api/studio/replenish
func (s *StudioServer) handlePostReplenish(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var patch config.ReplenishConfigPatch
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			switch typeErr.Field {
			case "max_daily_count":
				writeError(w, http.StatusBadRequest, "「每天最多拍几张」必须是整数（1–50）。")
				return
			case "min_interval_minutes":
				writeError(w, http.StatusBadRequest, "「至少间隔（分钟）」必须是整数（5–1440）。")
				return
			case "max_daily_cny":
				writeError(w, http.StatusBadRequest, "「每天预算上限（¥）」必须是数字（0.1–100）。")
				return
			}
		}
		writeError(w, http.StatusBadRequest, "无效的 JSON 请求")
		return
	}
	if _, err := s.settings.SaveReplenishConfig(patch, s.channel.KeyEnv); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	res := s.replenishPayload()
	res["ok"] = true
	writeJSON(w, http.StatusOK, res)
}

func (s *StudioServer) charactersSnapshot() map[string]any {
	charState, err := s.settings.EffectiveCharactersState(s.defaultCharacterID)
	if err != nil {
		charState = config.CharactersState{
			ActiveCharacterID: s.defaultCharacterID,
			Characters:        map[string]config.CharacterProfile{},
		}
	}
	profiles := make(map[string]config.CharacterProfile, len(charState.Characters))
	for k, v := range charState.Characters {
		profiles[k] = v
	}
	lp, _ := s.settings.EffectiveLibraryPaths()
	repCfg, _ := s.settings.EffectiveReplenishConfig(s.channel.KeyEnv)

	itemsByCID := make(map[string][]assets.ManifestEntry)
	if lp.TargetAssetsDir != "" {
		mPath := filepath.Join(lp.TargetAssetsDir, "manifest.json")
		if rawM, err := os.ReadFile(mPath); err == nil {
			rawM = bytes.TrimPrefix(rawM, []byte{0xEF, 0xBB, 0xBF})
			var mf assets.ManifestFile
			if json.Unmarshal(rawM, &mf) == nil {
				allEntries := append(append([]assets.ManifestEntry{}, mf.Items...), mf.TryOnItems...)
				for _, entry := range allEntries {
					cid := strings.TrimSpace(entry.CharacterID)
					if cid == "" {
						cid = s.defaultCharacterID
					}
					itemsByCID[cid] = append(itemsByCID[cid], entry)
					if _, exists := profiles[cid]; !exists {
						profiles[cid] = config.CharacterProfile{ID: cid, Name: cid}
					}
				}
			}
		}
	}

	cids := make([]string, 0, len(profiles))
	for cid := range profiles {
		cids = append(cids, cid)
	}
	sort.Strings(cids)

	rows := make([]map[string]any, 0, len(cids))
	for _, cid := range cids {
		prof := profiles[cid]
		entries := itemsByCID[cid]
		var dailyCount, tryOnCount int
		var hasDay, hasEveOrNight bool
		for _, e := range entries {
			if e.Mode == "try_on" {
				tryOnCount++
			} else {
				dailyCount++
				if e.TimeSlot == "day" {
					hasDay = true
				}
				if e.TimeSlot == "evening" || e.TimeSlot == "late_night" {
					hasEveOrNight = true
				}
			}
		}
		hasMirror := tryOnCount > 0
		ready := hasDay && hasEveOrNight && hasMirror
		var missing []string
		if !hasDay {
			missing = append(missing, "日间居家照")
		}
		if !hasEveOrNight {
			missing = append(missing, "傍晚/深夜照")
		}
		if !hasMirror {
			missing = append(missing, "1 张试衣镜图")
		}
		var hint string
		if ready {
			hint = "基础图库已就绪"
		} else if repCfg.Enabled {
			hint = fmt.Sprintf("建议补充%s（已开启边聊边补图）", strings.Join(missing, "、"))
		} else {
			hint = fmt.Sprintf("建议先补齐%s，或开启边聊边补图", strings.Join(missing, "、"))
		}
		name := prof.Name
		if name == "" {
			name = cid
		}
		rows = append(rows, map[string]any{
			"id":                   cid,
			"name":                 name,
			"active":               cid == charState.ActiveCharacterID,
			"total_assets":         len(entries),
			"daily_count":          dailyCount,
			"try_on_count":         tryOnCount,
			"has_day":              hasDay,
			"has_evening_or_night": hasEveOrNight,
			"has_mirror":           hasMirror,
			"ready":                ready,
			"readiness_hint":       hint,
			"style_anchor":         prof.StyleAnchor,
			"reference_image":      prof.ReferenceImage,
		})
	}
	return map[string]any{
		"active_character_id": charState.ActiveCharacterID,
		"characters":          rows,
	}
}

// 11. GET /api/studio/characters
func (s *StudioServer) handleGetCharacters(w http.ResponseWriter, r *http.Request) {
	res := s.charactersSnapshot()
	res["ok"] = true
	writeJSON(w, http.StatusOK, res)
}

// 12. POST /api/studio/characters/active
func (s *StudioServer) handlePostActiveCharacter(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CharacterID    string  `json:"character_id"`
		Name           string  `json:"name"`
		StyleAnchor    *string `json:"style_anchor"`
		ReferenceImage *string `json:"reference_image"`
		SetActive      *bool   `json:"set_active"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "无效的 JSON 请求")
		return
	}
	setActive := true
	if req.SetActive != nil {
		setActive = *req.SetActive
	}
	if req.StyleAnchor != nil && strings.TrimSpace(*req.StyleAnchor) != "" {
		safe, ok := s.resolveAllowedFile(*req.StyleAnchor)
		if !ok || !isRegularFile(safe) {
			writeError(w, http.StatusForbidden, "画风锚点图必须位于 Studio 工作目录或已配置素材库内")
			return
		}
	}
	if req.ReferenceImage != nil && strings.TrimSpace(*req.ReferenceImage) != "" {
		safe, ok := s.resolveAllowedFile(*req.ReferenceImage)
		if !ok || !isRegularFile(safe) {
			writeError(w, http.StatusForbidden, "角色参考图必须位于 Studio 工作目录或已配置素材库内")
			return
		}
	}
	if _, err := s.settings.UpsertCharacterProfile(
		req.CharacterID, req.Name, req.StyleAnchor, req.ReferenceImage, setActive, s.defaultCharacterID,
	); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	res := s.charactersSnapshot()
	res["ok"] = true
	writeJSON(w, http.StatusOK, res)
}

// 13. POST /api/studio/gallery/publish
func (s *StudioServer) handleGalleryPublish(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SourcePath        string   `json:"source_path"`
		LibraryTarget     string   `json:"library_target"`
		AssetName         string   `json:"asset_name"`
		TargetAssetsDir   string   `json:"target_assets_dir"`
		CharacterID       string   `json:"character_id"`
		CharacterName     string   `json:"character_name"`
		OwnerID           string   `json:"owner_id"`
		ActivateCharacter bool     `json:"activate_character"`
		StyleAnchor       *string  `json:"style_anchor"`
		Mode              string   `json:"mode"`
		Room              string   `json:"room"`
		TimeSlot          string   `json:"time_slot"`
		Outfit            string   `json:"outfit"`
		SceneTag          string   `json:"scene_tag"`
		Activity          string   `json:"activity"`
		Keywords          []string `json:"keywords"`
		OutfitName        string   `json:"outfit_name"`
		OutfitType        string   `json:"outfit_type"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "无效的 JSON 请求")
		return
	}
	safeSrc, ok := s.resolveAllowedFile(req.SourcePath)
	if !ok {
		writeError(w, http.StatusForbidden, "待入库图片必须位于 Studio 工作目录或已配置素材库内")
		return
	}
	lp, _ := s.settings.EffectiveLibraryPaths()
	kind := strings.ToLower(strings.TrimSpace(req.LibraryTarget))
	if kind == "" {
		kind = "life"
	}
	if kind == "characters" || kind == "outfits" || kind == "scenes" {
		targetRaw := strings.TrimSpace(req.TargetAssetsDir)
		if targetRaw == "" {
			switch kind {
			case "characters":
				targetRaw = lp.CharactersDir
			case "outfits":
				targetRaw = lp.OutfitsDir
			case "scenes":
				targetRaw = lp.ScenesDir
			}
		}
		if targetRaw == "" {
			writeError(w, http.StatusBadRequest, "请先在「配置管理」中设置目标素材库目录。")
			return
		}
		res, err := PublishToReferenceLibrary(safeSrc, targetRaw, kind, req.AssetName, req.TimeSlot)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	targetRaw := strings.TrimSpace(req.TargetAssetsDir)
	if targetRaw == "" {
		targetRaw = lp.TargetAssetsDir
	}
	if targetRaw == "" {
		writeError(w, http.StatusBadRequest, "请先在「配置管理」中设置目标生活照素材库目录（target_assets_dir）。")
		return
	}
	charState, _ := s.settings.EffectiveCharactersState(s.defaultCharacterID)
	targetCID := strings.TrimSpace(req.CharacterID)
	if targetCID == "" {
		targetCID = charState.ActiveCharacterID
	}
	normCID, err := config.NormalizeCharacterID(targetCID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.StyleAnchor != nil && strings.TrimSpace(*req.StyleAnchor) != "" {
		if safeStyle, ok := s.resolveAllowedFile(*req.StyleAnchor); !ok || !isRegularFile(safeStyle) {
			writeError(w, http.StatusForbidden, "画风锚点图必须位于 Studio 工作目录或已配置素材库内")
			return
		}
	}

	res, err := PublishToAssetsLibrary(PublishLifeParams{
		SourcePath:      safeSrc,
		TargetAssetsDir: targetRaw,
		CharacterID:     normCID,
		OwnerID:         req.OwnerID,
		Mode:            req.Mode,
		Room:            req.Room,
		TimeSlot:        req.TimeSlot,
		Outfit:          req.Outfit,
		SceneTag:        req.SceneTag,
		Activity:        req.Activity,
		Keywords:        req.Keywords,
		OutfitName:      req.OutfitName,
		OutfitType:      req.OutfitType,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.settings.UpsertCharacterProfile(
		normCID, req.CharacterName, req.StyleAnchor, nil, req.ActivateCharacter, s.defaultCharacterID,
	)
	for k, v := range s.charactersSnapshot() {
		res[k] = v
	}
	writeJSON(w, http.StatusOK, res)
}

// 14. GET /api/studio/scenes
func (s *StudioServer) handleBuiltinScenes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "scenes": listBuiltinScenes()})
}

// 15. GET /api/studio/scenes/{scene_id}/file
func (s *StudioServer) handleBuiltinSceneFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("scene_id")
	for _, sc := range builtinSceneLabels {
		if sc.ID == id {
			data, err := webui.BuiltinScenesFS.ReadFile("builtin_scenes/" + id + ".png")
			if err != nil {
				writeError(w, http.StatusNotFound, "内置空镜不存在")
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return
		}
	}
	writeError(w, http.StatusNotFound, "内置空镜不存在")
}

// 16. GET /api/studio/outfits
func (s *StudioServer) handleBuiltinOutfits(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "outfits": listBuiltinOutfits()})
}

// 17. GET /api/studio/outfits/{outfit_id}/file
func (s *StudioServer) handleBuiltinOutfitFile(w http.ResponseWriter, r *http.Request) {
	data, err := readBuiltinOutfit(r.PathValue("outfit_id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "内置参考穿搭不存在")
		return
	}
	w.Header().Set("Content-Type", "image/webp")
	_, _ = w.Write(data)
}

// 17b. GET /api/studio/style-anchor/file
func (s *StudioServer) handleStyleAnchorFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "仅支持 GET 或 HEAD 请求")
		return
	}
	if len(tokilife.StyleAnchorPNG) == 0 {
		writeError(w, http.StatusNotFound, "内置画风锚图不可用")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Length", strconv.Itoa(len(tokilife.StyleAnchorPNG)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(tokilife.StyleAnchorPNG)
}

// 18. POST /api/studio/refs/upload
func (s *StudioServer) handleRefsUpload(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "无效的上传请求")
		return
	}
	targetRoot := s.workPath(r.FormValue("work_dir"))
	uploadDir := filepath.Join(targetRoot, "_refs_upload")
	if err := os.MkdirAll(uploadDir, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "无法创建上传目录")
		return
	}
	headers := r.MultipartForm.File["files"]
	if len(headers) == 0 {
		writeError(w, http.StatusBadRequest, "未提供上传文件")
		return
	}
	uploaded := make([]map[string]any, 0, len(headers))
	for _, fh := range headers {
		safeName := safeFilename(fh.Filename)
		ext := strings.ToLower(filepath.Ext(safeName))
		if _, ok := media.SupportedImageTypes[ext]; !ok {
			writeError(w, http.StatusBadRequest, "不支持的图片格式: "+safeName)
			return
		}
		f, err := fh.Open()
		if err != nil {
			writeError(w, http.StatusBadRequest, "无法读取上传文件")
			return
		}
		data, readErr := io.ReadAll(f)
		_ = f.Close()
		if readErr != nil {
			writeError(w, http.StatusBadRequest, "读取上传文件失败")
			return
		}
		dest := filepath.Join(uploadDir, randomHex6()+"_"+safeName)
		if err := media.WriteBytesAtomic(dest, data); err != nil {
			writeError(w, http.StatusInternalServerError, "保存上传文件失败")
			return
		}
		val := imagegen.ValidateImageFile(dest)
		uploaded = append(uploaded, map[string]any{
			"name":   safeName,
			"path":   dest,
			"url":    filePreviewURL(dest),
			"bytes":  len(data),
			"width":  val.Width,
			"height": val.Height,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "files": uploaded})
}

// 19. POST /api/studio/refs/promote
func (s *StudioServer) handleRefsPromote(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "无效的 JSON 请求")
		return
	}
	safePath, ok := s.resolveAllowedFile(req.Path)
	if !ok {
		writeError(w, http.StatusForbidden, "不允许访问工作目录与素材库之外的文件")
		return
	}
	ext := strings.ToLower(filepath.Ext(safePath))
	if _, supported := media.SupportedImageTypes[ext]; !supported || !isRegularFile(safePath) {
		writeError(w, http.StatusNotFound, "图片不存在或格式不支持: "+req.Path)
		return
	}
	val := imagegen.ValidateImageFile(safePath)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"file": map[string]any{
			"name":   filepath.Base(safePath),
			"path":   safePath,
			"url":    filePreviewURL(safePath),
			"bytes":  val.Bytes,
			"width":  val.Width,
			"height": val.Height,
		},
	})
}

// 20. GET /api/studio/file
func (s *StudioServer) handleServeFile(w http.ResponseWriter, r *http.Request) {
	rawPath := r.URL.Query().Get("path")
	safePath, ok := s.resolveAllowedFile(rawPath)
	if !ok {
		writeError(w, http.StatusForbidden, "不允许访问工作目录与素材库之外的文件")
		return
	}
	if !isRegularFile(safePath) {
		writeError(w, http.StatusNotFound, "文件不存在")
		return
	}
	ext := strings.ToLower(filepath.Ext(safePath))
	imgType, supported := media.SupportedImageTypes[ext]
	if !supported {
		writeError(w, http.StatusForbidden, "仅允许预览图片文件")
		return
	}
	w.Header().Set("Content-Type", imgType.ContentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, safePath)
}

type jobRequest struct {
	Mode                  string           `json:"mode"`
	WorkDir               string           `json:"work_dir"`
	Provider              string           `json:"provider"`
	Channel               string           `json:"channel"`
	Model                 string           `json:"model"`
	Size                  string           `json:"size"`
	Transparent           bool             `json:"transparent"`
	DryRun                bool             `json:"dry_run"`
	ShotID                string           `json:"shot_id"`
	ShotMode              string           `json:"shot_mode"`
	SceneTag              string           `json:"scene_tag"`
	TimeSlot              string           `json:"time_slot,omitempty"`
	Prompt                string           `json:"prompt"`
	RefImages             []string         `json:"ref_images"`
	RefCount              int              `json:"ref_count"`
	BatchShots            []map[string]any `json:"batch_shots"`
	Force                 bool             `json:"force"`
	AsNewVersion          bool             `json:"as_new_version"`
	PresetID              string           `json:"preset_id"`
	UseBuiltinStyleAnchor *bool            `json:"use_builtin_style_anchor"`
	RerunOutput           string           `json:"rerun_output"`
	PlanID                string           `json:"plan_id"`
}

// 21. POST /api/studio/estimate
func (s *StudioServer) handleEstimate(w http.ResponseWriter, r *http.Request) {
	var req jobRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "error": "无效的 JSON 请求", "total_cny": 0.0, "eta_text": "参数校验未通过",
		})
		return
	}
	_, est, err := s.plan(req)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "error": err.Error(), "total_cny": 0.0, "eta_text": "参数校验未通过",
		})
		return
	}
	writeJSON(w, http.StatusOK, est)
}

func jobFilePath(workPath, jobID string) string {
	return filepath.Join(workPath, "_jobs", "job_"+jobID+".json")
}

func saveJobAtomic(workPath string, job map[string]any) error {
	return writePrettyJSONAtomic(jobFilePath(workPath, job["job_id"].(string)), job)
}

// 22. POST /api/studio/jobs
func (s *StudioServer) handleCreateJob(w http.ResponseWriter, r *http.Request) {
	var req jobRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "无效的 JSON 请求")
		return
	}
	if req.Mode == "" {
		req.Mode = "single"
	}
	if req.Mode != "single" && req.Mode != "batch" && req.Mode != "rerun" {
		writeError(w, http.StatusBadRequest, "不支持的任务模式："+req.Mode)
		return
	}
	if req.Mode != "batch" && req.PresetID == "" && strings.TrimSpace(req.Prompt) == "" {
		writeError(w, http.StatusBadRequest, "Prompt 不能为空。")
		return
	}
	workPath := s.workPath(req.WorkDir)
	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idemKey != "" && !idempotencyKeyRe.MatchString(idemKey) {
		writeError(w, http.StatusBadRequest, "无效的提交幂等键。")
		return
	}

	s.submitMu.Lock()
	defer s.submitMu.Unlock()
	var jobID, fingerprint string
	if idemKey != "" {
		jobID = stableDigest([]string{strings.ToLower(workPath), idemKey})[:32]
		reqCopy := req
		reqCopy.WorkDir = ""
		fingerprint = stableDigest(reqCopy)
		if rawPrev, err := os.ReadFile(jobFilePath(workPath, jobID)); err != nil && !os.IsNotExist(err) {
			writeError(w, http.StatusConflict, "无法读取上次提交记录，请核对任务后再试。")
			return
		} else if err == nil {
			var prev map[string]any
			if json.Unmarshal(rawPrev, &prev) != nil || prev == nil {
				writeError(w, http.StatusConflict, "提交记录损坏，请先核对生成结果。")
				return
			} else {
				if prevFP, _ := prev["request_fingerprint"].(string); prevFP != fingerprint {
					writeError(w, http.StatusConflict, "此提交幂等键已用于其他生成参数。")
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"ok": true, "job_id": jobID, "eta_text": prev["eta_text"], "replayed": true,
				})
				return
			}
		}
	} else {
		jobID = randomHex16()
	}

	dirKey := strings.ToLower(filepath.Clean(workPath))
	if s.busy[dirKey] != "" {
		writeError(w, http.StatusConflict, "此目录有任务进行中，请等待完成后再提交。")
		return
	}
	shots, est, err := s.plan(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if (!req.DryRun || req.PlanID != "") && req.PlanID != est["plan_id"] {
		writeError(w, http.StatusConflict, "执行计划已变化，请重新估价并确认。")
		return
	}

	apiKey := ""
	if !req.DryRun && est["count"].(int) > 0 {
		k, _, err := s.settings.EffectiveKey(s.channel.KeyEnv, s.channel.ID)
		if err != nil || k == "" {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("缺少%s API Key，请在 Studio 设置中保存 Key，或设置 %s。", s.channel.Label, s.channel.KeyEnv))
			return
		}
		apiKey = k
	}

	total := est["count"].(int)
	etaText, _ := est["eta_text"].(string)
	job := map[string]any{
		"job_id":              jobID,
		"mode":                req.Mode,
		"status":              "queued",
		"dry_run":             req.DryRun,
		"created_at":          float64(time.Now().UnixNano()) / 1e9,
		"elapsed_seconds":     0.0,
		"eta_text":            etaText,
		"total":               total,
		"completed":           0,
		"logs":                []string{"任务已入队，准备执行…"},
		"result":              nil,
		"error":               nil,
		"request_fingerprint": fingerprint,
		"server_id":           s.serverID,
	}
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	if s.closed || len(s.jobsCh) == cap(s.jobsCh) {
		writeError(w, http.StatusServiceUnavailable, "Studio 正忙或正在停机")
		return
	}
	if err := saveJobAtomic(workPath, job); err != nil {
		s.logger.Warn("Studio job storage unavailable", "error", err)
		writeError(w, http.StatusBadRequest, "无法写入工作目录的 _jobs 文件夹。请检查写入权限和剩余空间，未开始生成。")
		return
	}
	s.busy[dirKey] = jobID
	s.jobs[jobID] = job
	s.jobsCh <- func() {
		defer func() {
			s.submitMu.Lock()
			if s.busy[dirKey] == jobID {
				delete(s.busy, dirKey)
			}
			s.submitMu.Unlock()
		}()
		s.executeJob(jobID, dirKey, req, workPath, apiKey, shots)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"job_id":   jobID,
		"eta_text": etaText,
	})
}

func (s *StudioServer) executeJob(jobID, dirKey string, req jobRequest, workPath, apiKey string, shots []plannedShot) {
	started := time.Now()
	update := func(fields map[string]any, logMsg string) {
		s.jobsMu.Lock()
		job := s.jobs[jobID]
		for k, v := range fields {
			job[k] = v
		}
		if logMsg != "" {
			logs, _ := job["logs"].([]string)
			job["logs"] = append(logs, logMsg)
		}
		snap := cloneAnyMap(job)
		s.jobsMu.Unlock()
		saveJobAtomic(workPath, snap)
	}
	// Persist terminal state and clear s.busy[dirKey] before exposing "done"/"error"
	// to handleGetJob, keeping canonical submitMu -> jobsMu lock order.
	finish := func(fields map[string]any, logMsg string) {
		s.jobsMu.Lock()
		snap := cloneAnyMap(s.jobs[jobID])
		for k, v := range fields {
			snap[k] = v
		}
		if logMsg != "" {
			logs, _ := snap["logs"].([]string)
			nextLogs := make([]string, len(logs)+1)
			copy(nextLogs, logs)
			nextLogs[len(logs)] = logMsg
			snap["logs"] = nextLogs
		}
		s.jobsMu.Unlock()
		if err := saveJobAtomic(workPath, snap); err != nil {
			s.logger.Warn("Studio failed to persist terminal job state", "job_id", jobID, "error", err)
		}

		s.submitMu.Lock()
		s.jobsMu.Lock()
		if s.busy[dirKey] == jobID {
			delete(s.busy, dirKey)
		}
		job := s.jobs[jobID]
		for k, v := range fields {
			job[k] = v
		}
		if logMsg != "" {
			logs, _ := job["logs"].([]string)
			job["logs"] = append(logs, logMsg)
		}
		s.jobsMu.Unlock()
		s.submitMu.Unlock()
	}

	update(map[string]any{"status": "running"}, "任务启动")

	cfgCopy := *s.providerCfg
	cfgCopy.Providers = make(map[string]imagegen.ProviderConfig, len(s.providerCfg.Providers))
	for k, v := range s.providerCfg.Providers {
		cfgCopy.Providers[k] = v
	}
	pc := cfgCopy.Providers[s.channel.Provider]
	pc.MaxRetries = -1 // Paid requests must not be replayed on ambiguous transport errors.
	if apiKey != "" {
		pc.APIKey = apiKey
	}
	cfgCopy.Providers[s.channel.Provider] = pc

	var provOpts []imagegen.ProviderOption
	if s.httpClient != nil {
		provOpts = append(provOpts, imagegen.WithHTTPClient(s.httpClient))
	}
	completed := 0
	fail := func(err error) {
		msg := err.Error()
		if apiKey != "" {
			msg = strings.ReplaceAll(msg, apiKey, "****")
		}
		finish(map[string]any{"status": "error", "error": msg, "elapsed_seconds": round2(time.Since(started).Seconds())}, "[错误] "+msg)
	}
	var results []*imagegen.GenerateResult
	var summary map[string]any
	for _, shot := range shots {
		if shot.Action == "skip" {
			continue
		}
		if err := s.jobsCtx.Err(); err != nil {
			fail(err)
			return
		}
		refs := []string{}
		for i, src := range shot.Sources {
			rel, err := s.reference(workPath, src, true)
			if err != nil {
				fail(err)
				return
			}
			if rel != shot.Refs[i] {
				fail(errors.New("参考图已变化，请重新估价"))
				return
			}
			refs = append(refs, filepath.Join(workPath, rel))
		}
		driver, err := imagegen.CreateProvider(s.channel.Provider, &cfgCopy, shot.Model, provOpts...)
		if err != nil {
			fail(err)
			return
		}
		dest, err := localOutput(workPath, shot.Output)
		if err != nil {
			fail(err)
			return
		}
		if !shot.destinationUnchanged(dest) {
			fail(errors.New("目标文件已变化，请重新估价"))
			return
		}
		tmp, err := media.UnlinkedPath(workPath, "_jobs", jobID+"-candidate.png")
		if err != nil {
			fail(err)
			return
		}
		res, err := driver.Generate(s.jobsCtx, imagegen.GenerateRequest{Prompt: shot.Prompt, RefImages: refs, OutputPath: tmp, Size: shot.Size, Transparent: shot.Transparent, DryRun: req.DryRun})
		if err != nil {
			fail(err)
			return
		}
		if res == nil || !res.OK {
			fail(errors.New("生图服务未返回成功结果，请核对账单"))
			return
		}
		if !req.DryRun {
			summary, err = shot.publish(workPath, tmp, dest, s.channel)
			if err != nil {
				fail(fmt.Errorf("生成结果未完成归档，请核对成品后再试：%w", err))
				return
			}
		}
		res.OutputPath = dest
		results = append(results, res)
		completed++
		update(map[string]any{"completed": completed}, "已处理 "+shot.ID)
	}
	result := map[string]any{"ok": true, "mode": req.Mode, "dry_run": req.DryRun, "channel": s.channel.ID, "archive": summary, "results": results, "skipped": len(shots) - completed}
	if len(results) == 1 && len(shots) == 1 {
		result["shot_id"] = shots[0].ID
		result["result"] = results[0]
	}
	elapsed := round2(time.Since(started).Seconds())
	finish(map[string]any{"status": "done", "completed": completed, "elapsed_seconds": elapsed, "result": result}, fmt.Sprintf("任务完成（耗时 %.2fs）", elapsed))
}

// 23. GET /api/studio/jobs/{job_id}
func (s *StudioServer) handleGetJob(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("job_id")
	if !jobIDRe.MatchString(jobID) {
		writeError(w, http.StatusNotFound, "任务不存在")
		return
	}
	workPath := s.workPath(r.URL.Query().Get("work_dir"))

	var snap map[string]any
	s.jobsMu.Lock()
	if job, ok := s.jobs[jobID]; ok {
		snap = cloneAnyMap(job)
		if st, _ := snap["status"].(string); st == "queued" || st == "running" {
			if created, ok := snap["created_at"].(float64); ok && created > 0 {
				nowSec := float64(time.Now().UnixNano()) / 1e9
				snap["elapsed_seconds"] = round2(nowSec - created)
			}
		}
	}
	s.jobsMu.Unlock()

	if snap == nil {
		raw, err := os.ReadFile(jobFilePath(workPath, jobID))
		if err != nil {
			writeError(w, http.StatusNotFound, "任务不存在")
			return
		}
		if err := json.Unmarshal(raw, &snap); err != nil {
			writeError(w, http.StatusNotFound, "任务不存在")
			return
		}
		sid, _ := snap["server_id"].(string)
		st, _ := snap["status"].(string)
		if sid != s.serverID && (st == "queued" || st == "running") {
			snap["status"] = "error"
			snap["error"] = "服务已重启。任务未自动重提，请核对已完成镜头及账单后再继续。"
		}
	}
	delete(snap, "created_at")
	delete(snap, "request_fingerprint")
	delete(snap, "server_id")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": snap})
}

// 24. POST /api/studio/gallery/plugin
func (s *StudioServer) handlePluginImport(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "" || r.Header.Get("X-Tokilife-Import") != "dsh-image-gen" {
		writeError(w, http.StatusForbidden, "仅允许本机插件导入")
		return
	}
	const limit = 16 * 1024 * 1024
	limited := io.LimitReader(r.Body, limit+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		writeError(w, http.StatusBadRequest, "读取请求失败")
		return
	}
	if len(body) > limit {
		writeError(w, http.StatusRequestEntityTooLarge, "图片过大")
		return
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(body)))
	if err != nil {
		writeError(w, http.StatusBadRequest, "需要有效的 PNG、JPEG 或 WebP 静态图片")
		return
	}
	info, err := media.ValidateImageBytes(raw, "", true)
	if err != nil {
		writeError(w, http.StatusBadRequest, "需要有效的 PNG、JPEG 或 WebP 静态图片")
		return
	}
	ext := ""
	switch info.Format {
	case "png":
		ext = "png"
	case "jpeg":
		ext = "jpg"
	case "webp":
		ext = "webp"
	default:
		writeError(w, http.StatusBadRequest, "需要有效的 PNG、JPEG 或 WebP 静态图片")
		return
	}
	if err := os.MkdirAll(s.workDir, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "无法创建工作目录")
		return
	}
	sum := sha256.Sum256(raw)
	name := "dsh_image_gen_" + hex.EncodeToString(sum[:])[:24] + "." + ext
	dest := filepath.Join(s.workDir, name)
	if _, err := os.Stat(dest); os.IsNotExist(err) {
		if err := media.WriteBytesAtomic(dest, raw); err != nil {
			writeError(w, http.StatusInternalServerError, "保存导入图片失败")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": name})
}

// 25. GET /api/studio/gallery
func (s *StudioServer) handleGetGallery(w http.ResponseWriter, r *http.Request) {
	target := s.workPath(r.URL.Query().Get("work_dir"))
	if info, err := os.Stat(target); err != nil || !info.IsDir() {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "work_dir": target, "exists": false, "items": []any{}, "next_shot_id": "shot_01",
		})
		return
	}
	records, err := readBatchRecords(target)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "无法读取归档："+err.Error())
		return
	}
	items := make([]map[string]any, 0, len(records))
	known := make(map[string]bool)
	for _, rec := range records {
		relOut, _ := rec["output_rel_path"].(string)
		if relOut == "" {
			relOut, _ = rec["output_path"].(string)
		}
		item := cloneAnyMap(rec)
		if relOut != "" {
			abs := filepath.Join(target, filepath.FromSlash(relOut))
			item["abs_path"] = abs
			if isRegularFile(abs) {
				known[strings.ToLower(filepath.ToSlash(abs))] = true
				item["url"] = filePreviewURL(abs)
			} else {
				item["url"] = ""
			}
		} else {
			item["abs_path"] = ""
			item["url"] = ""
		}
		items = append(items, item)
	}

	if entries, err := os.ReadDir(target); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(e.Name()))
			if _, ok := media.SupportedImageTypes[ext]; !ok {
				continue
			}
			if strings.EqualFold(e.Name(), "contact_sheet.png") {
				continue
			}
			abs := filepath.Join(target, e.Name())
			if known[strings.ToLower(filepath.ToSlash(abs))] {
				continue
			}
			val := imagegen.ValidateImageFile(abs)
			stem := strings.TrimSuffix(e.Name(), ext)
			srcLabel := "本地照片"
			if strings.HasPrefix(stem, "dsh_image_gen_") {
				srcLabel = "插件制作"
			}
			status := "invalid"
			if val.Valid {
				status = "ok"
			}
			items = append(items, map[string]any{
				"shot_id":         stem,
				"source_label":    srcLabel,
				"shot_mode":       "standard",
				"scene_tag":       "standalone",
				"prompt":          "",
				"output_rel_path": e.Name(),
				"ref_rel_paths":   []string{},
				"model":           "",
				"size":            fmt.Sprintf("%dx%d", val.Width, val.Height),
				"transparent":     false,
				"valid":           val.Valid,
				"width":           val.Width,
				"height":          val.Height,
				"status":          status,
				"abs_path":        abs,
				"url":             filePreviewURL(abs),
			})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"work_dir":     target,
		"exists":       true,
		"items":        items,
		"next_shot_id": nextStandardShotID(target),
	})
}

// 26. POST /api/studio/gallery/rebuild
func (s *StudioServer) handleRebuildGallery(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WorkDir    string `json:"work_dir"`
		ScanAssets bool   `json:"scan_assets"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "无效的 JSON 请求")
		return
	}
	target := s.workPath(req.WorkDir)
	if info, err := os.Stat(target); err != nil || !info.IsDir() {
		writeError(w, http.StatusBadRequest, "输出目录不存在，请检查路径后再重建归档。")
		return
	}
	s.submitMu.Lock()
	defer s.submitMu.Unlock()
	if s.busy[strings.ToLower(filepath.Clean(target))] != "" {
		writeError(w, http.StatusConflict, "请等待生成完成再重建画廊")
		return
	}
	summary, err := rebuildArchiveGo(target, nil, req.ScanAssets)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

// 27. POST /api/studio/output/open
func (s *StudioServer) handleOpenOutput(w http.ResponseWriter, r *http.Request) {
	hostIP, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		hostIP = r.RemoteAddr
	}
	ip := net.ParseIP(hostIP)
	reqHost := strings.ToLower(strings.Split(r.Host, ":")[0])
	origin := strings.TrimRight(r.Header.Get("Origin"), "/")
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	expectedOrigin := scheme + "://" + r.Host

	if ip == nil || !ip.IsLoopback() ||
		(reqHost != "localhost" && reqHost != "127.0.0.1" && reqHost != "[::1]" && reqHost != "::1") ||
		origin != expectedOrigin {
		writeError(w, http.StatusForbidden, "只能从本机 Studio 页面打开输出目录。")
		return
	}

	var req struct {
		WorkDir string `json:"work_dir"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	rawTarget := strings.TrimSpace(req.WorkDir)
	if rawTarget == "" {
		rawTarget = s.workDir
	}
	if isUNCPath(rawTarget) {
		writeError(w, http.StatusBadRequest, "请选择本机输出目录。")
		return
	}
	absTarget, err := filepath.Abs(rawTarget)
	if err != nil || isUNCPath(absTarget) {
		writeError(w, http.StatusBadRequest, "请选择本机输出目录。")
		return
	}
	info, err := os.Stat(absTarget)
	if err != nil || !info.IsDir() {
		writeError(w, http.StatusBadRequest, "请选择已存在的本机输出目录。")
		return
	}
	if err := openDirectoryInOS(absTarget); err != nil {
		writeError(w, http.StatusBadRequest, "无法打开输出目录，请确认目录存在并可访问。")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func readBatchRecords(batchDir string) ([]map[string]any, error) {
	mPath := filepath.Join(batchDir, "batch_manifest.json")
	raw, err := os.ReadFile(mPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	listAny, ok := payload["shots"].([]any)
	if !ok {
		listAny, _ = payload["tasks"].([]any)
	}
	out := make([]map[string]any, 0, len(listAny))
	for _, elem := range listAny {
		if m, ok := elem.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out, nil
}

func rebuildArchiveGo(batchDir string, additions []map[string]any, scanAssets bool) (map[string]any, error) {
	if err := os.MkdirAll(batchDir, 0o755); err != nil {
		return nil, err
	}
	existing, err := readBatchRecords(batchDir)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]map[string]any)
	var order []string
	merge := func(list []map[string]any) {
		for idx, rec := range list {
			key, _ := rec["shot_id"].(string)
			if key == "" {
				key, _ = rec["task_id"].(string)
			}
			if key == "" {
				key = fmt.Sprintf("shot_%02d", idx+1)
			}
			if _, exists := byID[key]; !exists {
				order = append(order, key)
				byID[key] = make(map[string]any)
			}
			for k, v := range rec {
				byID[key][k] = v
			}
		}
	}
	merge(existing)
	merge(additions)

	updated := make([]map[string]any, 0, len(order))
	sheetRecs := make([]imagegen.ArchiveRecord, 0, len(order))
	validCount := 0
	for _, id := range order {
		rec := byID[id]
		rec["shot_id"] = id
		relOut, _ := rec["output_rel_path"].(string)
		val := imagegen.ValidateImageFile(filepath.Join(batchDir, filepath.FromSlash(relOut)))
		rec["valid"] = val.Valid
		rec["width"] = val.Width
		rec["height"] = val.Height
		rec["sha256"] = val.SHA256
		rec["bytes"] = val.Bytes
		rec["validation_reason"] = val.Reason
		if val.Valid {
			validCount++
			rec["status"] = "ok"
		} else {
			rec["status"] = "missing"
		}
		updated = append(updated, rec)
		sceneTag, _ := rec["scene_tag"].(string)
		shotMode, _ := rec["shot_mode"].(string)
		statusStr, _ := rec["status"].(string)
		sheetRecs = append(sheetRecs, imagegen.ArchiveRecord{
			ShotID: id, SceneTag: sceneTag, ShotMode: shotMode, Status: statusStr,
			OutputRelPath: relOut, Width: val.Width, Height: val.Height, Valid: val.Valid,
		})
	}

	manifestPath := filepath.Join(batchDir, "batch_manifest.json")
	if err := writePrettyJSONAtomic(manifestPath, map[string]any{"version": "1.0", "shots": updated}); err != nil {
		return nil, err
	}

	reportPath := filepath.Join(batchDir, "validation_report.json")
	writePrettyJSONAtomic(reportPath, map[string]any{
		"total": len(updated), "valid_count": validCount, "invalid_count": len(updated) - validCount,
	})

	sheetPath := filepath.Join(batchDir, "contact_sheet.png")
	_ = imagegen.BuildContactSheet(sheetRecs, batchDir, sheetPath, imagegen.ContactSheetOptions{Cols: 3, ThumbW: 360, ThumbH: 240})

	var assetCount any = nil
	if scanAssets {
		if mf, err := assets.ScanDirectory(batchDir, filepath.Join(batchDir, "manifest.json")); err == nil {
			assetCount = len(mf.Items)
		}
	}
	return map[string]any{
		"ok":                   true,
		"batch_dir":            batchDir,
		"total":                len(updated),
		"valid_count":          validCount,
		"batch_manifest":       manifestPath,
		"validation_report":    reportPath,
		"contact_sheet":        sheetPath,
		"asset_manifest_count": assetCount,
	}, nil
}

func writePrettyJSONAtomic(path string, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	return media.WriteBytesAtomic(path, buf.Bytes())
}

func nextStandardShotID(workDir string) string {
	highest := 0
	if entries, err := os.ReadDir(workDir); err == nil {
		for _, e := range entries {
			if m := shotNumRe.FindStringSubmatch(e.Name()); m != nil {
				if n, err := strconv.Atoi(m[1]); err == nil && n > highest {
					highest = n
				}
			}
		}
	}
	return fmt.Sprintf("shot_%02d", highest+1)
}

func safeFilename(name string) string {
	base := filepath.Base(name)
	cleaned := strings.Trim(safeFilenameRe.ReplaceAllString(base, "_"), "._")
	if cleaned == "" {
		return "img_" + randomHex6() + ".png"
	}
	return cleaned
}

func safeShotID(id string) string {
	return strings.Trim(safeShotIDRe.ReplaceAllString(strings.TrimSpace(id), "_"), "._")
}

func stableDigest(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func randomHex16() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func randomHex6() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func isRegularFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func cloneAnyMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		if sl, ok := v.([]string); ok {
			cp := make([]string, len(sl))
			copy(cp, sl)
			out[k] = cp
		} else {
			out[k] = v
		}
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func round2(v float64) float64 {
	return float64(int(v*100+0.5)) / 100
}
