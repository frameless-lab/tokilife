package manage

import (
	"net/http"
	"strings"
)

func (s *Server) lifecycleWrite(w http.ResponseWriter, r *http.Request, path string) {
	key, ok := requireIdempotencyKey(w, r)
	if !ok {
		return
	}
	if r.URL.RawQuery != "" || len(r.Header.Values("If-Match")) > 1 || len(r.Header.Values("Idempotency-Key")) != 1 {
		sendCoreStyleError(w, 422, "invalid_argument", false, "", "")
		return
	}
	raw, ok, status, code, reason := readLimitedRequestBody(r, maxJSONBody)
	if !ok {
		sendCoreStyleError(w, status, code, false, "", reason)
		return
	}
	if len(raw) > 0 && !requireJSONContentType(r) {
		sendCoreStyleError(w, 415, "content_type_required", false, "", "")
		return
	}
	s.proxyCoreJSON(w, r, r.Method, path, raw, map[string]string{"Content-Type": "application/json", "Idempotency-Key": key, "If-Match": r.Header.Get("If-Match"), "If-None-Match": r.Header.Get("If-None-Match")}, 0)
}

func (s *Server) handleRecycle(w http.ResponseWriter, r *http.Request, p []string) {
	for _, part := range p {
		if _, ok := validManageID(part); !ok {
			sendCoreStyleError(w, 404, "not_found", false, "", "")
			return
		}
	}
	path := "/v2/" + strings.Join(p, "/")
	method := http.MethodGet
	switch {
	case len(p) == 1:
	case len(p) == 6 && p[1] == "albums" && p[3] == "photos" && p[5] == "media":
		path = "/v2/" + strings.Join(p[1:], "/") + "?include_removed=1"
	case len(p) == 2 && p[1] == "purge", len(p) == 4 && (p[1] == "characters" || p[1] == "photos") && p[3] == "restore":
		method = http.MethodPost
	default:
		sendCoreStyleError(w, 404, "not_found", false, "", "")
		return
	}
	if r.Method != method {
		sendCoreStyleError(w, 405, "method_not_allowed", false, "", "")
		return
	}
	if method == http.MethodPost {
		s.lifecycleWrite(w, r, path)
		return
	}
	if r.URL.RawQuery != "" {
		sendCoreStyleError(w, 422, "invalid_argument", false, "", "")
		return
	}
	status, h, raw, err := s.callCore(r, method, path, nil, nil, 0)
	if err != nil {
		sendCoreStyleError(w, 502, "core_management_unavailable", true, "", "")
		return
	}
	noStore(w)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", h.Get("Content-Type"))
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
