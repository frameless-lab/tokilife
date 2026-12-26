package manage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/frameless-lab/tokilife/internal/legacyalbum"
	"github.com/frameless-lab/tokilife/internal/studio"
)

const (
	manageCookieName   = "tokilife_manage"
	internalTicketPath = "/internal/manage/entry-ticket"
	maxJSONBody        = 64 * 1024
	maxCoreBody        = 2 * 1024 * 1024
	coreMePageLimit    = 100
	maxCoreMePages     = 100
)

// Options carries test seams and optional dependencies. Production callers use
// zero values (60s ticket, 30m idle, 8h absolute lifetime).
type Options struct {
	Now               func() time.Time
	Logger            *slog.Logger
	TicketTTL         time.Duration
	SessionIdle       time.Duration
	SessionLifetime   time.Duration
	CoreHTTPClient    *http.Client
	HostCheckTimeout  time.Duration
	HandoffTimeout    time.Duration
	CoreConfigFile    string
	SettingsFile      string
	StudioWorkDir     string
	ArkTestHTTPClient *http.Client
	ArkTestBaseURL    string
	LegacyUpgrade     *legacyalbum.UpgradeRunner
	PreviewStagingDir string
	PreviewTTL        time.Duration
}

type Server struct {
	cfg               Config
	managerID         string
	managerToken      string
	coreBaseURL       string
	publicBaseURL     string
	spaceID           string
	installationsPath string
	tickets           *ticketStore
	sessions          *sessionStore
	nonces            *nonceGuard
	pending           *pendingStore
	now               func() time.Time
	logger            *slog.Logger
	ticketTTL         time.Duration
	sessionIdle       time.Duration
	sessionLifetime   time.Duration
	coreHTTP          *http.Client

	authz            *authzStore
	handoff          *handoffBroker
	authzMu          sync.Mutex
	authzPreparing   map[string]bool
	authzProofs      map[string]string
	authzWaitMu      sync.Mutex
	authzWaiters     map[string]chan struct{}
	hostCheckTimeout time.Duration
	handoffTimeout   time.Duration
	coreConfigFile   string
	settingsFile     string
	studioWorkDir    string
	arkTestHTTP      *http.Client
	arkTestBaseURL   string

	studioMu  sync.Mutex
	studioSrv *studio.StudioServer
	studioErr error
	closed    bool
	closeOnce sync.Once

	upgradeMu       sync.Mutex
	upgradeRunner   *legacyalbum.UpgradeRunner
	upgradeSnapshot *legacyalbum.UpgradeReport
	upgradeStart    sync.Once
	upgradeCancel   context.CancelFunc
	upgradeWG       sync.WaitGroup

	packPreviews *packPreviewStore
	packImports  *packImportStore
}

// New loads the management credential once. The credential token is retained
// only in memory on this server and is never exposed by handlers or logs.
func New(cfg *Config, opts Options) (*Server, error) {
	if cfg == nil {
		return nil, errors.New("manage config is required")
	}
	c := *cfg
	if err := c.Normalize(); err != nil {
		return nil, err
	}
	cred, err := LoadManagerCredential(c.ManagerCredentialFile, c.SpaceID)
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:               c,
		managerID:         cred.ManagerID,
		managerToken:      cred.Token,
		coreBaseURL:       c.CoreBaseURL,
		publicBaseURL:     c.PublicBaseURL,
		spaceID:           c.SpaceID,
		installationsPath: c.InstallationsFile,
		tickets:           newTicketStore(),
		sessions:          newSessionStore(),
		nonces:            newNonceGuard(),
		pending:           newPendingStore(pendingStorePath(c)),
		now:               opts.Now,
		logger:            opts.Logger,
		ticketTTL:         opts.TicketTTL,
		sessionIdle:       opts.SessionIdle,
		sessionLifetime:   opts.SessionLifetime,
		coreHTTP:          opts.CoreHTTPClient,
		authz:             newAuthzStore(authorizationStorePath(c)),
		handoff:           newHandoffBroker(),
		authzPreparing:    make(map[string]bool),
		authzProofs:       make(map[string]string),
		authzWaiters:      make(map[string]chan struct{}),
		hostCheckTimeout:  opts.HostCheckTimeout,
		handoffTimeout:    opts.HandoffTimeout,
		coreConfigFile:    opts.CoreConfigFile,
		settingsFile:      opts.SettingsFile,
		studioWorkDir:     opts.StudioWorkDir,
		arkTestHTTP:       opts.ArkTestHTTPClient,
		arkTestBaseURL:    opts.ArkTestBaseURL,
		upgradeRunner:     opts.LegacyUpgrade,
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.ticketTTL <= 0 {
		s.ticketTTL = DefaultTicketTTL
	}
	if s.sessionIdle <= 0 {
		s.sessionIdle = DefaultSessionIdle
	}
	if s.sessionLifetime <= 0 {
		s.sessionLifetime = DefaultSessionLifetime
	}
	if s.coreHTTP == nil {
		s.coreHTTP = &http.Client{Timeout: 10 * time.Second}
	}
	if s.hostCheckTimeout <= 0 {
		s.hostCheckTimeout = 4 * time.Second
	}
	if s.handoffTimeout <= 0 {
		s.handoffTimeout = 10 * time.Second
	}
	if s.logger == nil {
		s.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	previewDir := opts.PreviewStagingDir
	if strings.TrimSpace(previewDir) == "" && strings.TrimSpace(c.InstallationsFile) != "" {
		previewDir = filepath.Join(filepath.Dir(c.InstallationsFile), "pack-previews")
	}
	s.packPreviews = newPackPreviewStore(previewDir, opts.PreviewTTL, s.now)
	s.packImports = newPackImportStore(s.now)
	return s, nil
}

// Handler returns the HTTP handler for the management origin.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/manage/healthz", s.handleHealth)
	mux.HandleFunc(internalTicketPath, s.handleEntryTicket)
	mux.HandleFunc(internalHandoffPollPath, s.handleHandoffPoll)
	mux.HandleFunc(internalHandoffResultPath, s.handleHandoffResult)
	mux.Handle("/manage/api/", s.manageMiddleware(http.HandlerFunc(s.handleManageAPI)))
	mux.Handle("/manage/static/", s.manageSessionLight(http.StripPrefix("/manage/static/", manageStaticHandler())))
	mux.Handle("/manage/studio-api/", s.handleStudioAPI())
	mux.HandleFunc("/manage", s.handleManageEntry)
	return s.logRequests(mux)
}

// Close releases all background resources owned by the management server:
// cancels and drains the background legacy upgrade goroutine, shuts down any
// lazily initialized embedded StudioServer, and stops the pack preview cleanup
// ticker. It is safe to call multiple times.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		s.upgradeMu.Lock()
		cancel := s.upgradeCancel
		s.upgradeMu.Unlock()
		if cancel != nil {
			cancel()
		}
		s.upgradeWG.Wait()

		s.studioMu.Lock()
		s.closed = true
		studioSrv := s.studioSrv
		s.studioMu.Unlock()
		if studioSrv != nil {
			studioSrv.Shutdown()
		}

		if s.packPreviews != nil {
			s.packPreviews.stop()
		}
	})
	return nil
}

// ListenAndServe runs the management HTTP server until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context, addr string) error {
	if addr == "" {
		addr = s.cfg.Listen
	}
	upgradeCtx, cancelUpgrade := context.WithCancel(ctx)
	defer cancelUpgrade()
	defer func() { _ = s.Close() }()
	s.startLegacyUpgradeOnce(upgradeCtx)

	srv := &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		return nil
	case err := <-errCh:
		return err
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = 200
	}
	return r.ResponseWriter.Write(b)
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = 200
		}
		// Only method, path (no query string) and status are logged. Tickets,
		// cookies, headers, bodies and credentials never reach the log.
		s.logger.Info("manage request", "method", r.Method, "path", r.URL.Path, "status", status)
	})
}

func (s *Server) hostAllowed(r *http.Request) bool {
	want := strings.TrimPrefix(s.publicBaseURL, "http://")
	return strings.EqualFold(r.Host, want)
}

func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

func sendJSON(w http.ResponseWriter, status int, payload any) {
	noStore(w)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func sendError(w http.ResponseWriter, status int, code string) {
	sendJSON(w, status, map[string]any{"error": map[string]any{"code": code}})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !s.hostAllowed(r) {
		sendError(w, http.StatusForbidden, "host_rejected")
		return
	}
	if r.Method != http.MethodGet {
		sendError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	sendJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) loadInstallations() []Installation {
	list, err := LoadInstallations(s.installationsPath)
	if err != nil {
		return nil
	}
	return list
}

type entryTicketRequest struct {
	CoreBaseURL string `json:"core_base_url"`
	SpaceID     string `json:"space_id"`
}

func (s *Server) handleEntryTicket(w http.ResponseWriter, r *http.Request) {
	if !s.hostAllowed(r) {
		sendError(w, http.StatusForbidden, "host_rejected")
		return
	}
	if r.Method != http.MethodPost {
		sendError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBody+1))
	if err != nil || len(body) > maxJSONBody {
		sendError(w, http.StatusRequestEntityTooLarge, "body_too_large")
		return
	}
	instanceID := strings.TrimSpace(r.Header.Get("X-Tokilife-Instance"))
	timestampRaw := strings.TrimSpace(r.Header.Get("X-Tokilife-Timestamp"))
	nonce := strings.TrimSpace(r.Header.Get("X-Tokilife-Nonce"))
	signature := strings.TrimSpace(r.Header.Get("X-Tokilife-Signature"))
	if !instanceIDRe.MatchString(instanceID) || timestampRaw == "" || !validNonce(nonce) || len(signature) != 64 {
		sendError(w, http.StatusUnauthorized, "manage_instance_unauthorized")
		return
	}
	tsUnix, err := strconv.ParseInt(timestampRaw, 10, 64)
	if err != nil {
		sendError(w, http.StatusUnauthorized, "manage_instance_unauthorized")
		return
	}
	now := s.now()
	if skew := now.Unix() - tsUnix; skew > int64(signingClockSkew/time.Second) || skew < -int64(signingClockSkew/time.Second) {
		sendError(w, http.StatusUnauthorized, "manage_instance_unauthorized")
		return
	}
	list, err := LoadInstallations(s.installationsPath)
	if err != nil {
		sendError(w, http.StatusForbidden, "manage_forbidden")
		return
	}
	var found *Installation
	for i := range list {
		if list[i].InstanceID == instanceID {
			found = &list[i]
			break
		}
	}
	if found == nil {
		sendError(w, http.StatusForbidden, "manage_forbidden")
		return
	}
	if !verifyInstallationSignature(found.InstanceSecret, r.Method, r.URL.Path, timestampRaw, nonce, body, signature) {
		sendError(w, http.StatusUnauthorized, "manage_instance_unauthorized")
		return
	}
	if found.Revoked || found.CoreBaseURL != s.coreBaseURL || found.SpaceID != s.spaceID {
		sendError(w, http.StatusForbidden, "manage_forbidden")
		return
	}
	var req entryTicketRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		sendError(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		sendError(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	reqCore, err := NormalizeLoopbackBaseURL(req.CoreBaseURL)
	if err != nil || reqCore != s.coreBaseURL || req.SpaceID != s.spaceID {
		sendError(w, http.StatusForbidden, "manage_forbidden")
		return
	}
	if !s.nonces.use(instanceID, nonce, now, defaultReplayWindow) {
		sendError(w, http.StatusUnauthorized, "manage_instance_unauthorized")
		return
	}
	ticket, expiresAt, err := s.tickets.issue(instanceID, s.spaceID, s.coreBaseURL, now, s.ticketTTL)
	if err != nil {
		sendError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	noStore(w)
	sendJSON(w, http.StatusCreated, map[string]any{
		"ticket":     ticket,
		"entry_url":  s.publicBaseURL + "/manage?ticket=" + ticket,
		"expires_at": expiresAt.UTC().Format(time.RFC3339),
	})
}

type coreManagementData struct {
	chars        []map[string]any
	bindingCount int
}

// authorizeCoreManagement is the shared Core R01 identity/space check used by
// ticket redemption, the clean /manage page, management reads and protected
// writes. Any identity or space mismatch returns a reject code; Core outages
// return an error so callers can keep the session and allow a retry.
func (s *Server) authorizeCoreManagement(ctx context.Context) (coreManagementData, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	chars, bindingCount, rejectCode, err := s.fetchCoreMe(ctx)
	if rejectCode != "" {
		return coreManagementData{}, rejectCode, nil
	}
	if err != nil {
		return coreManagementData{}, "", err
	}
	return coreManagementData{chars: chars, bindingCount: bindingCount}, "", nil
}

func (s *Server) authorizeSession(ctx context.Context, rawCookie string) (sessionAuth, string, error) {
	if rawCookie == "" {
		return sessionAuth{}, "manage_session_required", nil
	}
	snap, ok := s.sessions.lookup(rawCookie, s.now(), s.sessionIdle, s.sessionLifetime)
	if !ok {
		return sessionAuth{}, "manage_session_required", nil
	}
	if snap.coreBaseURL != s.coreBaseURL || snap.spaceID != s.spaceID {
		s.sessions.delete(rawCookie)
		return sessionAuth{}, "manage_session_required", nil
	}
	installs := s.loadInstallations()
	if !InstallationAuthorized(installs, snap.instanceID, s.coreBaseURL, s.spaceID) {
		s.sessions.delete(rawCookie)
		return sessionAuth{}, "manage_session_required", nil
	}
	coreData, rejectCode, err := s.authorizeCoreManagement(ctx)
	if rejectCode != "" {
		s.sessions.delete(rawCookie)
		return sessionAuth{}, rejectCode, nil
	}
	if err != nil {
		return sessionAuth{}, "core_management_unavailable", err
	}
	return sessionAuth{rawCookie: rawCookie, snap: snap, core: coreData}, "", nil
}

func (s *Server) clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     manageCookieName,
		Value:    "",
		Path:     "/manage",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) setSessionCookie(w http.ResponseWriter, sid string) {
	http.SetCookie(w, &http.Cookie{
		Name:     manageCookieName,
		Value:    sid,
		Path:     "/manage",
		MaxAge:   int(s.sessionLifetime / time.Second),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

func redirectClean(w http.ResponseWriter) {
	noStore(w)
	w.Header().Set("Location", "/manage")
	w.WriteHeader(http.StatusSeeOther)
}

func (s *Server) handleManageEntry(w http.ResponseWriter, r *http.Request) {
	if !s.hostAllowed(r) {
		sendError(w, http.StatusForbidden, "host_rejected")
		return
	}
	if r.Method != http.MethodGet {
		sendError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	query := r.URL.Query()
	if _, hasTicket := query["ticket"]; hasTicket {
		now := s.now()
		ticket := query.Get("ticket")
		if rec, ok := s.tickets.redeem(ticket, now); ok {
			installs := s.loadInstallations()
			if rec.spaceID == s.spaceID && rec.coreBaseURL == s.coreBaseURL &&
				InstallationAuthorized(installs, rec.instanceID, s.coreBaseURL, s.spaceID) {
				_, rejectCode, authErr := s.authorizeCoreManagement(r.Context())
				if rejectCode == "" && authErr == nil {
					existingRaw := ""
					if c, err := r.Cookie(manageCookieName); err == nil && c != nil {
						existingRaw = c.Value
					}
					if existingRaw != "" {
						if _, reused := s.sessions.reuse(existingRaw, rec.instanceID, rec.spaceID, rec.coreBaseURL, now, s.sessionIdle, s.sessionLifetime); reused {
							s.setSessionCookie(w, existingRaw)
							redirectClean(w)
							return
						}
					}
					sid, _, err := s.sessions.create(rec.instanceID, rec.spaceID, rec.coreBaseURL, now)
					if err == nil {
						s.setSessionCookie(w, sid)
					}
				} else if rejectCode != "" {
					s.logger.Warn("manage entry core identity rejected", "code", rejectCode)
				}
			}
		}
		// Always redirect to the clean address so the ticket never stays in the
		// address bar, history, page or logs. A still-valid existing session is
		// evaluated by the clean /manage request.
		redirectClean(w)
		return
	}
	cookie, _ := r.Cookie(manageCookieName)
	raw := ""
	if cookie != nil {
		raw = cookie.Value
	}
	auth, rejectCode, authErr := s.authorizeSession(r.Context(), raw)
	if authErr != nil {
		s.renderUnavailable(w)
		return
	}
	if rejectCode != "" {
		if raw != "" {
			s.clearCookie(w)
		}
		s.renderUnauthorized(w)
		return
	}
	s.renderManagePage(w, auth.snap.csrf)
}

func (s *Server) handleManageAPI(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	auth, ok := ctx.Value(sessionContextKey{}).(sessionAuth)
	if !ok {
		sendError(w, http.StatusUnauthorized, "manage_session_required")
		return
	}
	switch r.URL.Path {
	case "/manage/api/me":
		if r.Method != http.MethodGet {
			sendError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		s.handleManageMe(w, r)
	case "/manage/api/session/probe":
		if r.Method != http.MethodPost {
			sendError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		ct := r.Header.Get("Content-Type")
		if !strings.HasPrefix(strings.ToLower(ct), "application/json") {
			sendError(w, http.StatusUnsupportedMediaType, "content_type_required")
			return
		}
		seq, writtenAt, ok := s.sessions.recordWrite(auth.rawCookie, s.now())
		if !ok {
			sendError(w, http.StatusUnauthorized, "manage_session_required")
			return
		}
		sendJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"write_seq":  seq,
			"written_at": writtenAt.UTC().Format(time.RFC3339),
			"space_id":   s.spaceID,
		})
	case "/manage/api/pending/ack":
		s.handlePendingAckAPI(w, r)
	case "/manage/api/authorization/status":
		s.handleAuthorizationStatusAPI(w, r)
	case "/manage/api/authorization/confirm":
		s.handleAuthorizationConfirmAPI(w, r)
	case "/manage/api/authorization/check":
		s.handleAuthorizationCheckAPI(w, r)
	case "/manage/api/sessions/snapshot":
		s.handleSessionsSnapshotAPI(w, r)
	case "/manage/api/sessions/bindings":
		s.handleSessionBindingMutateAPI(w, r)
	case "/manage/api/settings":
		s.handleGetSettingsAPI(w, r)
	case "/manage/api/settings/api-key":
		s.handleAPIKeyAPI(w, r)
	case "/manage/api/settings/api-key/test":
		s.handleTestAPIKeyAPI(w, r)
	case "/manage/api/settings/generation/test":
		s.handleTestGenerationAPI(w, r)
	case "/manage/api/legacy-album/status":
		s.handleLegacyAlbumStatusAPI(w, r)
	case "/manage/api/legacy-album/probe":
		s.handleLegacyAlbumProbeAPI(w, r)
	case "/manage/api/legacy-album/preview":
		s.handleLegacyAlbumPreviewAPI(w, r)
	case "/manage/api/legacy-album/apply":
		s.handleLegacyAlbumApplyAPI(w, r)
	default:
		if s.handleManageWorkflowAPI(w, r) {
			return
		}
		sendError(w, http.StatusNotFound, "not_found")
	}
}

type sessionContextKey struct{}

type sessionAuth struct {
	rawCookie string
	snap      sessionSnapshot
	core      coreManagementData
}

func (s *Server) manageMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		if !s.hostAllowed(r) {
			sendError(w, http.StatusForbidden, "host_rejected")
			return
		}
		cookie, err := r.Cookie(manageCookieName)
		if err != nil || cookie.Value == "" {
			sendError(w, http.StatusUnauthorized, "manage_session_required")
			return
		}
		auth, rejectCode, authErr := s.authorizeSession(r.Context(), cookie.Value)
		if authErr != nil {
			// Core is unavailable: do not read data or execute writes, but keep
			// the local session so the user can retry after Core recovers.
			sendError(w, http.StatusBadGateway, "core_management_unavailable")
			return
		}
		if rejectCode != "" {
			s.clearCookie(w)
			if rejectCode == "manage_identity_mismatch" || rejectCode == "manage_space_mismatch" {
				sendError(w, http.StatusForbidden, rejectCode)
				return
			}
			sendError(w, http.StatusUnauthorized, "manage_session_required")
			return
		}
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			origin := r.Header.Get("Origin")
			if origin != s.publicBaseURL {
				sendError(w, http.StatusForbidden, "manage_origin_rejected")
				return
			}
			if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
				sendError(w, http.StatusForbidden, "manage_origin_rejected")
				return
			}
			csrf := r.Header.Get("X-Tokilife-CSRF")
			if !equalCSRF(auth.snap.csrf, csrf) {
				sendError(w, http.StatusForbidden, "manage_csrf_rejected")
				return
			}
		}
		ctx := context.WithValue(r.Context(), sessionContextKey{}, auth)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// coreMePage is the subset of the Core R01 response needed by the manage
// service. The identity is verified against the installation-fixed manager and
// target space before any data is returned to the browser.
type coreMePage struct {
	Data *struct {
		Identity   map[string]any   `json:"identity"`
		Characters []map[string]any `json:"characters"`
		Bindings   []map[string]any `json:"bindings"`
		NextCursor string           `json:"next_cursor"`
	} `json:"data"`
}

func identitySpaceIDs(raw any) []string {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// validateCoreMeIdentity checks that Core authenticated the installation-fixed
// management identity for the fixed target space. Any mismatch rejects access.
func (s *Server) validateCoreMeIdentity(identity map[string]any) string {
	if identity == nil {
		return "manage_identity_mismatch"
	}
	typ, _ := identity["type"].(string)
	managerID, _ := identity["manager_id"].(string)
	if typ != "admin" || managerID != s.managerID {
		return "manage_identity_mismatch"
	}
	ownerID, _ := identity["owner_id"].(string)
	if ownerID != s.spaceID || !containsString(identitySpaceIDs(identity["space_ids"]), s.spaceID) {
		return "manage_space_mismatch"
	}
	return ""
}

func (s *Server) fetchCoreMe(ctx context.Context) (chars []map[string]any, bindingCount int, rejectCode string, err error) {
	chars = make([]map[string]any, 0)
	seenChars := make(map[string]struct{})
	seenBindings := make(map[string]struct{})
	cursor := ""
	seenCursors := make(map[string]struct{})
	for pageNum := 0; pageNum < maxCoreMePages; pageNum++ {
		endpoint := s.coreBaseURL + "/v2/me?limit=" + strconv.Itoa(coreMePageLimit)
		if cursor != "" {
			endpoint += "&cursor=" + url.QueryEscape(cursor)
		}
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if reqErr != nil {
			return nil, 0, "", errors.New("build core request")
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "Bearer "+s.managerToken)
		resp, doErr := s.coreHTTP.Do(req)
		if doErr != nil {
			s.logger.Warn("manage core request failed", "code", "core_management_unavailable")
			return nil, 0, "", errors.New("core request failed")
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxCoreBody))
		resp.Body.Close()
		if readErr != nil {
			return nil, 0, "", errors.New("read core response")
		}
		if resp.StatusCode != http.StatusOK {
			s.logger.Warn("manage core rejected", "status", resp.StatusCode)
			return nil, 0, "", errors.New("core rejected")
		}
		var page coreMePage
		if jsonErr := json.Unmarshal(body, &page); jsonErr != nil || page.Data == nil {
			return nil, 0, "", errors.New("decode core response")
		}
		if code := s.validateCoreMeIdentity(page.Data.Identity); code != "" {
			s.logger.Warn("manage core identity rejected", "code", code)
			return nil, 0, code, nil
		}
		for _, item := range page.Data.Characters {
			space, _ := item["space_id"].(string)
			if space != s.spaceID {
				continue
			}
			charID, _ := item["character_id"].(string)
			key := space + "\x00" + charID
			if charID != "" {
				if _, dup := seenChars[key]; dup {
					continue
				}
				seenChars[key] = struct{}{}
			}
			out := map[string]any{}
			for _, field := range []string{"character_id", "space_id", "display_name", "revision", "cover_photo_id", "cover_version_id", "active_grant_count", "album_id", "album_revision", "mode", "timezone"} {
				if v, ok := item[field]; ok {
					out[field] = v
				}
			}
			chars = append(chars, out)
		}
		for idx, b := range page.Data.Bindings {
			space, _ := b["space_id"].(string)
			if space != s.spaceID {
				continue
			}
			bindingID, _ := b["binding_id"].(string)
			if bindingID == "" {
				bindingID = "#" + strconv.Itoa(idx)
			}
			seenBindings[bindingID] = struct{}{}
		}
		next := strings.TrimSpace(page.Data.NextCursor)
		if next == "" {
			return chars, len(seenBindings), "", nil
		}
		if _, dup := seenCursors[next]; dup {
			return nil, 0, "", errors.New("core cursor loop")
		}
		seenCursors[next] = struct{}{}
		cursor = next
	}
	return nil, 0, "", errors.New("core page limit exceeded")
}

func (s *Server) handleManageMe(w http.ResponseWriter, r *http.Request) {
	auth, ok := r.Context().Value(sessionContextKey{}).(sessionAuth)
	if !ok {
		sendError(w, http.StatusUnauthorized, "manage_session_required")
		return
	}
	pendingView, err := s.pendingViewFor(auth)
	if err != nil {
		s.logger.Warn("manage pending record read failed", "code", "pending_store_unavailable")
		sendCoreStyleError(w, http.StatusServiceUnavailable, "pending_store_unavailable", true, "", "pending state could not be read; retry reload")
		return
	}
	sendJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"space_id":   s.spaceID,
		"manager_id": s.managerID,
		"identity": map[string]any{
			"type":       "admin",
			"manager_id": s.managerID,
			"owner_id":   s.spaceID,
			"space_ids":  []string{s.spaceID},
		},
		"characters": auth.core.chars,
		"bindings":   map[string]any{"count": auth.core.bindingCount},
		"pending":    pendingView,
	})
}

var manageUnauthorizedTemplate = template.Must(template.New("manage-unauthorized").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>朝夕见相册中心</title>
<style>
body{margin:0;background:#f6f7f9;color:#1f2430;font-family:system-ui,-apple-system,"Segoe UI","Microsoft YaHei",sans-serif}
main{max-width:560px;margin:56px auto;padding:28px 30px;background:#fff;border:1px solid #e6e8ee;border-radius:14px}
h1{font-size:20px;margin:0 0 8px}
p{font-size:14px;line-height:1.75;color:#3f4654}
.hint{font-size:12px;color:#6b7280}
</style>
</head>
<body>
<main>
<h1>请从 DSH 设置打开相册中心</h1>
<p>请打开 DSH 设置 → TokiLife，点击「打开相册中心」进入。当前页面链接可能已过期，重新打开即可。</p>
<p class="hint">若仍无法进入，请确认 DSH 中的 TokiLife 配置仍然有效，或重新打开相册中心。</p>
</main>
</body>
</html>`))

var manageUnavailableTemplate = template.Must(template.New("manage-unavailable").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>朝夕见相册中心</title>
<style>
body{margin:0;background:#f6f7f9;color:#1f2430;font-family:system-ui,-apple-system,"Segoe UI","Microsoft YaHei",sans-serif}
main{max-width:560px;margin:56px auto;padding:28px 30px;background:#fff;border:1px solid #e6e8ee;border-radius:14px}
h1{font-size:20px;margin:0 0 8px}
p{font-size:14px;line-height:1.75;color:#3f4654}
.hint{font-size:12px;color:#6b7280}
</style>
</head>
<body>
<main>
<h1>相册中心暂时离线</h1>
<p>本地相册服务暂时离线。请稍候片刻，再从 DSH 设置 → TokiLife 重新点击「打开相册中心」进入。</p>
<p class="hint">当前页面会自动保留，服务恢复后刷新页面或重新打开即可。</p>
</main>
</body>
</html>`))

func (s *Server) renderUnavailable(w http.ResponseWriter) {
	var buf bytes.Buffer
	_ = manageUnavailableTemplate.Execute(&buf, nil)
	noStore(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(http.StatusBadGateway)
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) renderManagePage(w http.ResponseWriter, csrf string) {
	nonce, err := randomToken(16)
	if err != nil {
		sendError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	page, err := renderManageConsolePage(csrf, s.spaceID, nonce)
	if err != nil {
		sendError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	noStore(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", fmt.Sprintf("default-src 'none'; script-src 'nonce-%s'; style-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; font-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'", nonce))
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(page)
}

func (s *Server) renderUnauthorized(w http.ResponseWriter) {
	var buf bytes.Buffer
	_ = manageUnauthorizedTemplate.Execute(&buf, nil)
	noStore(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write(buf.Bytes())
}
