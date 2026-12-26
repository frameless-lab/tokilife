package manage

import (
	"errors"
	"io/fs"
	"net/http"
	"path"
	"path/filepath"
	"strings"

	"github.com/frameless-lab/tokilife/internal/manage/webui"
	"github.com/frameless-lab/tokilife/internal/studio"
)

// manageStaticHandler serves the embedded admin console assets under
// /manage/static/. Only regular embedded files are served; directories and
// unknown paths return JSON not_found.
func manageStaticHandler() http.Handler {
	sub, err := fs.Sub(webui.StaticFS, "static")
	if err != nil {
		panic("manage webui: static assets missing: " + err.Error())
	}
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			sendError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		cleaned := path.Clean("/" + strings.TrimPrefix(r.URL.Path, "/"))
		if cleaned == "/" {
			sendError(w, http.StatusNotFound, "not_found")
			return
		}
		info, statErr := fs.Stat(sub, strings.TrimPrefix(cleaned, "/"))
		if statErr != nil || info.IsDir() {
			sendError(w, http.StatusNotFound, "not_found")
			return
		}
		switch strings.ToLower(path.Ext(cleaned)) {
		case ".css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		case ".js":
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		case ".svg":
			w.Header().Set("Content-Type", "image/svg+xml")
		case ".png":
			w.Header().Set("Content-Type", "image/png")
		case ".webp":
			w.Header().Set("Content-Type", "image/webp")
		default:
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-cache")
		r2 := r.Clone(r.Context())
		r2.URL.Path = cleaned
		files.ServeHTTP(w, r2)
	})
}

// manageSessionLight verifies a live manage session locally for this
// installation, space and Core without re-reading Core R01. It protects
// read-only console assets and studio preview files; every state-changing call
// still passes manageMiddleware (Core re-check, Origin and CSRF validation).
func (s *Server) manageSessionLight(next http.Handler) http.Handler {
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
		snap, ok := s.sessions.lookup(cookie.Value, s.now(), s.sessionIdle, s.sessionLifetime)
		if !ok || snap.spaceID != s.spaceID || snap.coreBaseURL != s.coreBaseURL {
			sendError(w, http.StatusUnauthorized, "manage_session_required")
			return
		}
		if !InstallationAuthorized(s.loadInstallations(), snap.instanceID, s.coreBaseURL, s.spaceID) {
			sendError(w, http.StatusUnauthorized, "manage_session_required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// studioEmbedded lazily constructs the Studio server that backs the embedded,
// same-origin headless studio API. It shares the local settings file with the
// settings tab so API key and library paths stay consistent.
func (s *Server) studioEmbedded() (*studio.StudioServer, error) {
	s.studioMu.Lock()
	defer s.studioMu.Unlock()
	if s.closed {
		return nil, errors.New("manage server is closed")
	}
	if s.studioSrv != nil || s.studioErr != nil {
		return s.studioSrv, s.studioErr
	}
	workDir := strings.TrimSpace(s.studioWorkDir)
	if workDir == "" {
		dataDir, _, _ := s.resolveSettingsPaths()
		if strings.TrimSpace(dataDir) != "" {
			workDir = filepath.Join(dataDir, "studio-out")
		} else {
			workDir = filepath.Join(".", "studio-out")
		}
	}
	srv, err := studio.New(studio.Options{
		DefaultWorkDir: workDir,
		SettingsStore:  s.localSettingsStore(),
		Logger:         s.logger,
	})
	if err != nil {
		s.studioErr = err
		return nil, err
	}
	s.studioSrv = srv
	return s.studioSrv, nil
}

// handleStudioAPI mounts Studio's headless API under /manage/studio-api/.
// Reads require a live manage session; writes additionally require same-origin
// and the manage CSRF token through manageMiddleware.
func (s *Server) handleStudioAPI() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv, err := s.studioEmbedded()
		if err != nil {
			s.logger.Warn("manage studio embedded unavailable", "error", err)
			sendCoreStyleError(w, http.StatusServiceUnavailable, "studio_unavailable", true, "", "studio service could not be started")
			return
		}
		mounted := http.StripPrefix("/manage/studio-api", srv.APIHandler())
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			s.manageSessionLight(mounted).ServeHTTP(w, r)
		default:
			s.manageMiddleware(mounted).ServeHTTP(w, r)
		}
	})
}
