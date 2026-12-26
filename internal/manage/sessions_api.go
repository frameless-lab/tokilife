package manage

import (
	"net/http"
	"strconv"
	"strings"
)

func (s *Server) handleSessionsSnapshotAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	auth, ok := r.Context().Value(sessionContextKey{}).(sessionAuth)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	limit := handoffDefaultSessionsLimit
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed <= 0 {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "limit", "must be a positive integer")
			return
		}
		limit = normalizeSessionsLimit(parsed)
	}
	currentSessionID := strings.TrimSpace(r.URL.Query().Get("current_session_id"))
	if len(currentSessionID) > 256 || strings.ContainsRune(currentSessionID, '\x00') {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "current_session_id", "invalid session id")
		return
	}
	task, created, err := s.handoff.enqueueSessionsSnapshot(auth.snap.instanceID, s.coreBaseURL, s.spaceID, limit, currentSessionID, s.now())
	if err != nil {
		sendCoreStyleError(w, http.StatusServiceUnavailable, "host_handoff_unavailable", true, "", "host handoff queue unavailable")
		return
	}
	res := s.handoff.waitTaskResult(r.Context(), task, s.handoffTimeout)
	if res == nil {
		if created {
			s.handoff.cancelTask(task.ID)
		}
		sendCoreStyleError(w, http.StatusGatewayTimeout, "host_handoff_timeout", true, "", "DSH host did not respond in time")
		return
	}
	if !res.OK {
		code := sanitizeHandoffCode(res.Code)
		if code == "" {
			code = "host_sessions_unavailable"
		}
		sendCoreStyleError(w, http.StatusBadGateway, code, true, "", "failed to read sessions snapshot from DSH host")
		return
	}
	sessions := res.Sessions
	if sessions == nil {
		sessions = []handoffSessionItem{}
	}
	bindings := res.Bindings
	if bindings == nil {
		bindings = []handoffSessionBindingItem{}
	}
	respLimit := res.Limit
	if respLimit <= 0 {
		respLimit = limit
	}
	sendJSON(w, http.StatusOK, map[string]any{
		"ok":                    true,
		"limit":                 respLimit,
		"total":                 res.Total,
		"has_more":              res.HasMore,
		"current_session_known": res.CurrentSessionKnown,
		"sessions":              sessions,
		"bindings":              bindings,
	})
}

func (s *Server) handleSessionBindingMutateAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	var body struct {
		Action          string `json:"action"`
		SessionID       string `json:"session_id"`
		AlbumID         string `json:"album_id,omitempty"`
		BindingID       string `json:"binding_id,omitempty"`
		BindingRevision int64  `json:"binding_revision,omitempty"`
		FromAlbumID     string `json:"from_album_id,omitempty"`
	}
	if _, ok := decodeStrictJSONBody(w, r, &body, maxJSONBody); !ok {
		return
	}
	auth, ok := r.Context().Value(sessionContextKey{}).(sessionAuth)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	action := strings.TrimSpace(strings.ToLower(body.Action))
	if action != "bind" && action != "rebind" && action != "unbind" {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "action", "must be bind, rebind, or unbind")
		return
	}
	sessionID := strings.TrimSpace(body.SessionID)
	if action == "bind" || action == "rebind" {
		if sessionID == "" || len(sessionID) > 256 || strings.ContainsRune(sessionID, '\x00') {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "session_id", "session_id is required")
			return
		}
		albumID, okID := validManageID(strings.TrimSpace(body.AlbumID))
		if !okID || !authzAlbumExists(auth, albumID) {
			sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "album_id", "album not found in space")
			return
		}
		body.AlbumID = albumID
	}
	if action == "unbind" && strings.TrimSpace(body.BindingID) == "" && sessionID == "" {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "binding_id", "binding_id or session_id is required")
		return
	}
	if body.BindingRevision < 0 {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "binding_revision", "must be non-negative")
		return
	}
	req := sessionBindingMutateRequest{
		Action:          action,
		SessionID:       sessionID,
		AlbumID:         strings.TrimSpace(body.AlbumID),
		BindingID:       strings.TrimSpace(body.BindingID),
		BindingRevision: body.BindingRevision,
		FromAlbumID:     strings.TrimSpace(body.FromAlbumID),
	}
	task, created, err := s.handoff.enqueueSessionBindingMutate(auth.snap.instanceID, s.coreBaseURL, s.spaceID, req, s.now())
	if err != nil {
		sendCoreStyleError(w, http.StatusServiceUnavailable, "host_handoff_unavailable", true, "", "host handoff queue unavailable")
		return
	}
	res := s.handoff.waitTaskResult(r.Context(), task, s.handoffTimeout)
	if res == nil {
		if created {
			s.handoff.cancelTask(task.ID)
		}
		sendCoreStyleError(w, http.StatusGatewayTimeout, "host_handoff_timeout", true, "", "DSH host did not respond in time")
		return
	}
	if !res.OK {
		code := sanitizeHandoffCode(res.Code)
		if code == "" {
			code = "session_binding_failed"
		}
		status := http.StatusBadGateway
		switch code {
		case "revision_conflict", "binding_exists", "conflict", "binding_changed", "already_bound":
			status = http.StatusConflict
		case "not_found", "binding_not_found":
			status = http.StatusNotFound
		case "forbidden", "album_not_granted":
			status = http.StatusForbidden
		case "invalid_argument", "album_not_authorized", "session_not_found":
			status = http.StatusUnprocessableEntity
		case "same_album", "binding_basis_required":
			status = http.StatusBadRequest
		}
		sendCoreStyleError(w, status, code, status >= 500, "", "session binding operation rejected by host")
		return
	}
	bindings := res.Bindings
	if bindings == nil {
		bindings = []handoffSessionBindingItem{}
	}
	sendJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"action":          action,
		"session_binding": res.SessionBinding,
		"bindings":        bindings,
	})
}
