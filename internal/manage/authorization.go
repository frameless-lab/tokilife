package manage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	internalHandoffPollPath   = "/internal/manage/host-handoff/poll"
	internalHandoffResultPath = "/internal/manage/host-handoff/result"

	handoffPollWaitMax = 10 * time.Second
	handoffCoreTimeout = 12 * time.Second
)

var errHandoffQueueFull = errors.New("handoff queue full")

type authzAPIError struct {
	status    int
	code      string
	retryable bool
	reason    string
}

func (e *authzAPIError) Error() string { return e.code }

func newAuthzAPIError(status int, code string, retryable bool, reason string) *authzAPIError {
	return &authzAPIError{status: status, code: code, retryable: retryable, reason: reason}
}

type handoffAuth struct {
	inst  *Installation
	body  []byte
	now   time.Time
	nonce string
}

func (s *Server) authenticateHandoffRequest(w http.ResponseWriter, r *http.Request) (*handoffAuth, bool) {
	if !s.hostAllowed(r) {
		sendError(w, http.StatusForbidden, "host_rejected")
		return nil, false
	}
	if r.Method != http.MethodPost {
		sendError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBody+1))
	if err != nil || len(body) > maxJSONBody {
		sendError(w, http.StatusRequestEntityTooLarge, "body_too_large")
		return nil, false
	}
	instanceID := strings.TrimSpace(r.Header.Get("X-Tokilife-Instance"))
	timestampRaw := strings.TrimSpace(r.Header.Get("X-Tokilife-Timestamp"))
	nonce := strings.TrimSpace(r.Header.Get("X-Tokilife-Nonce"))
	signature := strings.TrimSpace(r.Header.Get("X-Tokilife-Signature"))
	if !instanceIDRe.MatchString(instanceID) || timestampRaw == "" || !validNonce(nonce) || len(signature) != 64 {
		sendError(w, http.StatusUnauthorized, "manage_instance_unauthorized")
		return nil, false
	}
	tsUnix, err := strconv.ParseInt(timestampRaw, 10, 64)
	if err != nil {
		sendError(w, http.StatusUnauthorized, "manage_instance_unauthorized")
		return nil, false
	}
	now := s.now()
	if skew := now.Unix() - tsUnix; skew > int64(signingClockSkew/time.Second) || skew < -int64(signingClockSkew/time.Second) {
		sendError(w, http.StatusUnauthorized, "manage_instance_unauthorized")
		return nil, false
	}
	list, err := LoadInstallations(s.installationsPath)
	if err != nil {
		sendError(w, http.StatusForbidden, "manage_forbidden")
		return nil, false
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
		return nil, false
	}
	if !verifyInstallationSignature(found.InstanceSecret, r.Method, r.URL.Path, timestampRaw, nonce, body, signature) {
		sendError(w, http.StatusUnauthorized, "manage_instance_unauthorized")
		return nil, false
	}
	if found.Revoked || found.CoreBaseURL != s.coreBaseURL || found.SpaceID != s.spaceID {
		sendError(w, http.StatusForbidden, "manage_forbidden")
		return nil, false
	}
	return &handoffAuth{inst: found, body: body, now: now, nonce: nonce}, true
}

func decodeStrictHandoffJSON(w http.ResponseWriter, raw []byte, dst any) bool {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		sendError(w, http.StatusBadRequest, "invalid_argument")
		return false
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		sendError(w, http.StatusBadRequest, "invalid_argument")
		return false
	}
	return true
}

type handoffPollRequest struct {
	WaitMs      int    `json:"wait_ms"`
	CoreBaseURL string `json:"core_base_url"`
	SpaceID     string `json:"space_id"`
}

func (s *Server) handleHandoffPoll(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateHandoffRequest(w, r)
	if !ok {
		return
	}
	var req handoffPollRequest
	if !decodeStrictHandoffJSON(w, auth.body, &req) {
		return
	}
	core, err := NormalizeLoopbackBaseURL(req.CoreBaseURL)
	if err != nil || core != s.coreBaseURL || req.SpaceID != s.spaceID {
		sendError(w, http.StatusForbidden, "manage_forbidden")
		return
	}
	if !s.nonces.use(auth.inst.InstanceID, auth.nonce, auth.now, defaultReplayWindow) {
		sendError(w, http.StatusUnauthorized, "manage_instance_unauthorized")
		return
	}
	wait := time.Duration(req.WaitMs) * time.Millisecond
	if wait < 0 {
		wait = 0
	}
	if wait > handoffPollWaitMax {
		wait = handoffPollWaitMax
	}
	task := s.handoff.poll(r.Context(), auth.inst.InstanceID, wait)
	noStore(w)
	sendJSON(w, http.StatusOK, map[string]any{"task": task})
}

func sanitizeHandoffCode(raw string) string {
	raw = strings.TrimSpace(strings.ToLower(raw))
	if raw == "" {
		return ""
	}
	out := make([]byte, 0, 64)
	for i := 0; i < len(raw) && len(out) < 64; i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			out = append(out, c)
		}
	}
	return string(out)
}

func (s *Server) handleHandoffResult(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateHandoffRequest(w, r)
	if !ok {
		return
	}
	var res handoffResult
	if !decodeStrictHandoffJSON(w, auth.body, &res) {
		return
	}
	if res.TaskID == "" || (res.Kind != handoffKindHostCheck &&
		res.Kind != handoffKindProofCreate &&
		res.Kind != handoffKindSessionsSnapshot &&
		res.Kind != handoffKindSessionBindingMutate) {
		sendError(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	if !s.nonces.use(auth.inst.InstanceID, auth.nonce, auth.now, defaultReplayWindow) {
		sendError(w, http.StatusUnauthorized, "manage_instance_unauthorized")
		return
	}
	task, status := s.handoff.claimResult(auth.inst.InstanceID, res.TaskID, res.Kind)
	switch status {
	case "unknown_task":
		sendError(w, http.StatusNotFound, "handoff_task_not_found")
		return
	case "task_mismatch":
		sendError(w, http.StatusForbidden, "handoff_task_mismatch")
		return
	case "duplicate":
		noStore(w)
		sendJSON(w, http.StatusOK, map[string]any{"accepted": true, "duplicate": true})
		return
	case "in_progress":
		sendCoreStyleError(w, http.StatusServiceUnavailable, "handoff_result_in_progress", true, "", "")
		return
	case "ok":
	default:
		sendError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if res.Kind == handoffKindHostCheck {
		if res.OK && res.State == "bound" {
			if res.Binding == nil || !validManageBindingID(res.Binding.BindingID) || res.Binding.Revision < 0 {
				res.OK = false
				res.State = ""
				res.Binding = nil
				res.Code = "invalid_host_result"
			}
		} else if res.OK && res.State != "unbound" {
			res.OK = false
			res.Code = "invalid_host_result"
		}
		if !res.OK {
			res.Binding = nil
			res.Code = sanitizeHandoffCode(res.Code)
			if res.Code == "" {
				res.Code = "host_check_failed"
			}
		}
		s.handoff.storeHostResult(task, &res)
		s.handoff.finishResult(task.ID)
		noStore(w)
		sendJSON(w, http.StatusOK, map[string]any{"accepted": true})
		return
	}
	if res.Kind == handoffKindSessionsSnapshot || res.Kind == handoffKindSessionBindingMutate {
		if !res.OK {
			res.Code = sanitizeHandoffCode(res.Code)
			if res.Code == "" {
				res.Code = "handoff_failed"
			}
			res.Sessions = nil
			res.Bindings = nil
			res.SessionBinding = nil
		}
		s.handoff.storeHostResult(task, &res)
		s.handoff.finishResult(task.ID)
		noStore(w)
		sendJSON(w, http.StatusOK, map[string]any{"accepted": true})
		return
	}
	codeStatus, release := s.processProofResult(auth.inst, task, &res)
	if release {
		s.handoff.releaseResult(task.ID)
	} else {
		s.handoff.finishResult(task.ID)
	}
	if codeStatus != http.StatusOK {
		sendCoreStyleError(w, codeStatus, "handoff_result_retry", true, "", "")
		return
	}
	noStore(w)
	sendJSON(w, http.StatusOK, map[string]any{"accepted": true})
}

func validManageBindingID(raw string) bool {
	if len(raw) == 0 || len(raw) > 128 {
		return false
	}
	_, ok := validManageID(raw)
	return ok
}

func (s *Server) processProofResult(inst *Installation, task *handoffTask, res *handoffResult) (int, bool) {
	scope := pendingScopeKey(inst.InstanceID, s.coreBaseURL, s.spaceID)
	s.authzMu.Lock()
	defer s.authzMu.Unlock()
	op, ok, err := s.authz.get(scope)
	if err != nil {
		s.logger.Warn("manage authorization store read failed", "code", "authorization_store_unavailable")
		return http.StatusServiceUnavailable, true
	}
	if !ok || op == nil || op.ID != task.OpID || op.Phase != authzPhaseAwaitingProof ||
		op.Mode != authzModeCreate || op.ProofKey != task.IdempotencyKey || op.AlbumID != task.AlbumID {
		// A stale result for an operation that already advanced or was replaced
		// is acknowledged without side effects.
		return http.StatusOK, false
	}
	now := s.now()
	if !res.OK {
		code := sanitizeHandoffCode(res.Code)
		if code == "" {
			code = "handoff_failed"
		}
		switch code {
		case "core_unavailable", "network_error", "timeout", "handoff_timeout":
			op.Code = code
			op.Outcome = "pending"
			op.ResultKnown = false
			op.UpdatedAt = now
			if err := s.authz.put(scope, op); err != nil {
				s.logger.Warn("manage authorization store write failed", "code", "authorization_store_unavailable")
				return http.StatusServiceUnavailable, true
			}
		default:
			op.Phase = authzPhaseFailed
			op.ResultKnown = true
			op.Outcome = "failed"
			op.Code = code
			op.NeedsReconfirm = proofReconfirmCode(code)
			op.UpdatedAt = now
			delete(s.authzProofs, op.ID)
			if err := s.authz.put(scope, op); err != nil {
				s.logger.Warn("manage authorization store write failed", "code", "authorization_store_unavailable")
				return http.StatusServiceUnavailable, true
			}
		}
		s.authzNotify(scope)
		return http.StatusOK, false
	}
	proof := strings.TrimSpace(res.Proof)
	if proof == "" || len(proof) > 512 || !validManageBindingID(res.BindingID) || strings.TrimSpace(res.ExpiresAt) == "" {
		op.Phase = authzPhaseFailed
		op.ResultKnown = true
		op.Outcome = "failed"
		op.Code = "invalid_handoff_result"
		op.NeedsReconfirm = true
		op.UpdatedAt = now
		delete(s.authzProofs, op.ID)
		if err := s.authz.put(scope, op); err != nil {
			s.logger.Warn("manage authorization store write failed", "code", "authorization_store_unavailable")
			return http.StatusServiceUnavailable, true
		}
		s.authzNotify(scope)
		return http.StatusOK, false
	}
	// The host proof may arrive after the confirmation that asked for it is gone.
	// Re-check that confirmation before the first R06; a stale proof is dropped
	// without any Core write and the user has to enter again and confirm.
	if code := s.authzPreR06GateLocked(inst, op); code != "" {
		delete(s.authzProofs, op.ID)
		s.finishKnownFailureLocked(scope, op, code)
		s.logger.Warn("manage authorization pre-r06 check rejected", "code", code)
		return http.StatusOK, false
	}
	op.BindingID = res.BindingID
	op.ProofExpires = strings.TrimSpace(res.ExpiresAt)
	op.Phase = authzPhaseR06Unknown
	op.Outcome = "pending"
	op.ResultKnown = false
	op.Code = ""
	op.NeedsReconfirm = false
	op.UpdatedAt = now
	if err := s.authz.put(scope, op); err != nil {
		s.logger.Warn("manage authorization store write failed", "code", "authorization_store_unavailable")
		return http.StatusServiceUnavailable, true
	}
	s.authzProofs[op.ID] = proof
	if authzProofExpired(op, s.now()) {
		delete(s.authzProofs, op.ID)
		s.resolveLostProofLocked(context.Background(), scope, op, "proof_expired")
		return http.StatusOK, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), handoffCoreTimeout)
	defer cancel()
	if err := s.performCreateR06Locked(ctx, scope, op, proof); err != nil {
		// The r06_attempted marker could not be persisted, so R06 was not
		// sent. The operation stays unsubmitted and recoverable; report a
		// retryable failure so the host may redeliver the proof result.
		return http.StatusServiceUnavailable, true
	}
	return http.StatusOK, false
}

func proofReconfirmCode(code string) bool {
	switch code {
	case "proof_unavailable", "proof_invalid", "proof_expired", "proof_lost", "invalid_handoff_result",
		"manage_session_expired", "manage_installation_revoked", "manage_installation_mismatch", "target_mismatch":
		return true
	default:
		return false
	}
}

type v2GrantRequest struct {
	AlbumID   string `json:"album_id"`
	Scopes    string `json:"scopes"`
	IsDefault bool   `json:"is_default,omitempty"`
}

func grantRequests(grants []authzStoredGrant) []v2GrantRequest {
	out := make([]v2GrantRequest, 0, len(grants))
	for _, g := range grants {
		scopes := strings.TrimSpace(g.Scopes)
		if scopes == "" {
			scopes = "[]"
		}
		out = append(out, v2GrantRequest{AlbumID: g.AlbumID, Scopes: scopes, IsDefault: g.IsDefault})
	}
	return out
}

// authzPreR06GateLocked re-checks, immediately before the first R06 submission,
// the confirmation this operation came from: the originating management
// session, the installation authorization, the fixed Core origin and space, and
// the stored target. An operation whose R06 may already have been submitted is
// exempt from the session check: that attempt is an original confirmation and
// may be recovered from any valid management session with its original key.
func (s *Server) authzPreR06GateLocked(inst *Installation, op *authzOperation) string {
	if inst == nil || inst.Revoked || inst.CoreBaseURL != s.coreBaseURL || inst.SpaceID != s.spaceID {
		return "manage_installation_mismatch"
	}
	if !InstallationAuthorized(s.loadInstallations(), inst.InstanceID, s.coreBaseURL, s.spaceID) {
		return "manage_installation_revoked"
	}
	if !op.R06Attempted {
		if !s.sessions.alive(op.SessionID, s.now(), s.sessionIdle, s.sessionLifetime) {
			return "manage_session_expired"
		}
	}
	if op.Mode == authzModeCreate {
		if op.AlbumID == "" || len(op.Grants) != 1 || op.Grants[0].AlbumID != op.AlbumID {
			return "target_mismatch"
		}
		scopes := grantScopes(op.Grants[0].Scopes)
		if op.ExplicitScopes {
			if !isNonEmptyWhitelistedScopes(scopes) {
				return "target_mismatch"
			}
		} else {
			if len(scopes) != 1 || scopes[0] != authzScopeRead {
				return "target_mismatch"
			}
		}
	}
	return ""
}

// authzAbandonUnsubmittedLocked drops an unsubmitted create operation whose
// originating session is gone or is not the one asking. A late host proof for
// it can no longer authorize anything, and only a fresh explicit confirmation
// starts a new attempt with new keys. It reports whether it abandoned the
// operation.
func (s *Server) authzAbandonUnsubmittedLocked(scope string, op *authzOperation, currentSessionID string) bool {
	if op == nil || op.Mode != authzModeCreate || op.R06Attempted {
		return false
	}
	if op.Phase != authzPhaseAwaitingProof && op.Phase != authzPhaseR06Unknown {
		return false
	}
	if op.SessionID != "" && op.SessionID == currentSessionID &&
		s.sessions.alive(op.SessionID, s.now(), s.sessionIdle, s.sessionLifetime) {
		return false
	}
	if parts := strings.Split(scope, "\x00"); len(parts) == 3 {
		if task := s.handoff.pendingForOp(parts[0], op.ID, handoffKindProofCreate); task != nil {
			s.handoff.cancelTask(task.ID)
		}
	}
	delete(s.authzProofs, op.ID)
	s.finishKnownFailureLocked(scope, op, "manage_session_expired")
	return true
}

// markR06AttemptLocked durably records, before the Core call, that this
// operation's R06 may have been submitted, so recovery with the original key is
// never mistaken for a first authorization. The in-memory flag only advances
// once the marker is on disk: if the store rejects the write, the operation is
// restored to its persisted state (a first attempt keeps R06Attempted=false)
// and the error is returned so callers do not submit R06 without the marker.
func (s *Server) markR06AttemptLocked(scope string, op *authzOperation) error {
	prev := *op
	op.R06Attempted = true
	op.Phase = authzPhaseR06Unknown
	op.Outcome = "pending"
	op.UpdatedAt = s.now()
	if err := s.authz.put(scope, op); err != nil {
		*op = prev
		s.logger.Warn("manage authorization store write failed", "code", "authorization_store_unavailable")
		return err
	}
	return nil
}

// performCreateR06Locked submits the first R06 for a create operation only
// after the r06_attempted marker is durably persisted. A persistence failure
// returns the error without calling Core, leaving the operation unsubmitted
// and recoverable.
func (s *Server) performCreateR06Locked(ctx context.Context, scope string, op *authzOperation, proof string) error {
	if err := s.markR06AttemptLocked(scope, op); err != nil {
		return err
	}
	body, err := json.Marshal(struct {
		Proof  string           `json:"proof"`
		Mode   string           `json:"mode"`
		Grants []v2GrantRequest `json:"grants"`
	}{Proof: proof, Mode: "link", Grants: grantRequests(op.Grants)})
	if err != nil {
		s.finishKnownFailureLocked(scope, op, "invalid_argument")
		return nil
	}
	headers := map[string]string{
		"Content-Type":    "application/json",
		"Idempotency-Key": op.R06Key,
		"If-None-Match":   "*",
	}
	status, respHeaders, raw, err := s.callCoreCtx(ctx, http.MethodPut, "/v2/me/bindings/"+url.PathEscape(op.BindingID), body, headers, 0)
	s.applyR06OutcomeLocked(ctx, scope, op, status, respHeaders, raw, err)
	return nil
}

// performUpdateR06Locked submits an update R06 only after the r06_attempted
// marker is durably persisted; on a persistence failure it returns the error
// without calling Core, leaving the operation unsubmitted and recoverable.
func (s *Server) performUpdateR06Locked(ctx context.Context, scope string, op *authzOperation) error {
	if err := s.markR06AttemptLocked(scope, op); err != nil {
		return err
	}
	body, err := json.Marshal(struct {
		Grants []v2GrantRequest `json:"grants"`
	}{Grants: grantRequests(op.Grants)})
	if err != nil {
		s.finishKnownFailureLocked(scope, op, "invalid_argument")
		return nil
	}
	headers := map[string]string{
		"Content-Type":    "application/json",
		"Idempotency-Key": op.R06Key,
		"If-Match":        `"` + strconv.FormatInt(op.BaseRevision, 10) + `"`,
	}
	status, respHeaders, raw, err := s.callCoreCtx(ctx, http.MethodPut, "/v2/me/bindings/"+url.PathEscape(op.BindingID), body, headers, 0)
	s.applyR06OutcomeLocked(ctx, scope, op, status, respHeaders, raw, err)
	return nil
}

func parseCoreErrorCode(raw []byte) string {
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return ""
	}
	return sanitizeHandoffCode(body.Error.Code)
}

type coreBindingResponse struct {
	Data *struct {
		BindingID string          `json:"binding_id"`
		OwnerID   string          `json:"owner_id"`
		Status    string          `json:"status"`
		Revision  int64           `json:"revision"`
		Mode      string          `json:"mode"`
		Grants    []coreGrantView `json:"grants"`
	} `json:"data"`
}

type coreGrantView struct {
	AlbumID   string `json:"album_id"`
	Scopes    string `json:"scopes"`
	IsDefault bool   `json:"is_default"`
	Revision  int64  `json:"revision"`
	RevokedAt string `json:"revoked_at"`
}

func canonicalGrantViews(raw []coreGrantView) ([]authzStoredGrant, bool) {
	out := make([]authzStoredGrant, 0, len(raw))
	for _, g := range raw {
		if strings.TrimSpace(g.RevokedAt) != "" || strings.TrimSpace(g.AlbumID) == "" {
			continue
		}
		var list []string
		scopesRaw := strings.TrimSpace(g.Scopes)
		if scopesRaw == "" {
			list = []string{}
		} else if err := json.Unmarshal([]byte(scopesRaw), &list); err != nil {
			return nil, false
		}
		norm, err := json.Marshal(list)
		if err != nil {
			return nil, false
		}
		if list == nil {
			norm = []byte("[]")
		}
		out = append(out, authzStoredGrant{AlbumID: g.AlbumID, Scopes: string(norm), IsDefault: g.IsDefault})
	}
	return out, true
}

func (s *Server) markDoneLocked(scope string, op *authzOperation, code string, revision int64, grants []authzStoredGrant) {
	now := s.now()
	op.Phase = authzPhaseDone
	op.ResultKnown = true
	op.Outcome = "granted"
	op.Code = code
	op.NeedsReconfirm = false
	op.ResultBinding = op.BindingID
	op.ResultRevision = revision
	op.ResultGrants = append([]authzStoredGrant(nil), grants...)
	op.UpdatedAt = now
	delete(s.authzProofs, op.ID)
	if err := s.authz.put(scope, op); err != nil {
		s.logger.Warn("manage authorization store write failed", "code", "authorization_store_unavailable")
	}
	s.authzNotify(scope)
}

func (s *Server) finishKnownFailureLocked(scope string, op *authzOperation, code string) {
	now := s.now()
	op.Phase = authzPhaseFailed
	op.ResultKnown = true
	op.Outcome = "failed"
	op.Code = sanitizeHandoffCode(code)
	if op.Code == "" {
		op.Code = "authorization_failed"
	}
	op.NeedsReconfirm = proofReconfirmCode(op.Code)
	op.UpdatedAt = now
	delete(s.authzProofs, op.ID)
	if err := s.authz.put(scope, op); err != nil {
		s.logger.Warn("manage authorization store write failed", "code", "authorization_store_unavailable")
	}
	s.authzNotify(scope)
}

func (s *Server) markR06UnknownLocked(scope string, op *authzOperation, code string) {
	now := s.now()
	op.Phase = authzPhaseR06Unknown
	op.ResultKnown = false
	op.Outcome = "pending"
	op.Code = code
	op.NeedsReconfirm = false
	op.UpdatedAt = now
	if err := s.authz.put(scope, op); err != nil {
		s.logger.Warn("manage authorization store write failed", "code", "authorization_store_unavailable")
	}
	s.authzNotify(scope)
}

func (s *Server) applyR06OutcomeLocked(ctx context.Context, scope string, op *authzOperation, status int, respHeaders http.Header, raw []byte, callErr error) {
	if callErr != nil || status == 0 || status >= 500 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests {
		s.markR06UnknownLocked(scope, op, "r06_result_unknown")
		return
	}
	if status == http.StatusOK || status == http.StatusCreated {
		var decoded coreBindingResponse
		if err := json.Unmarshal(raw, &decoded); err != nil || decoded.Data == nil {
			s.resolveAmbiguousR06Locked(ctx, scope, op)
			return
		}
		data := decoded.Data
		if !validManageBindingID(data.BindingID) || data.BindingID != op.BindingID || data.OwnerID != s.spaceID {
			s.resolveAmbiguousR06Locked(ctx, scope, op)
			return
		}
		if data.Status != "active" {
			s.finishKnownFailureLocked(scope, op, "binding_revoked")
			return
		}
		if op.Mode == authzModeCreate {
			if status != http.StatusCreated || data.Revision < 1 || (data.Mode != "" && data.Mode != "link") {
				s.resolveAmbiguousR06Locked(ctx, scope, op)
				return
			}
			grants := op.grantsCopy()
			s.markDoneLocked(scope, op, "granted", data.Revision, grants)
			return
		}
		if status != http.StatusOK || data.Revision <= op.BaseRevision {
			s.resolveAmbiguousR06Locked(ctx, scope, op)
			return
		}
		grants, ok := canonicalGrantViews(data.Grants)
		if !ok || (len(grants) == 0 && len(op.Grants) > 0) {
			s.resolveAmbiguousR06Locked(ctx, scope, op)
			return
		}
		s.markDoneLocked(scope, op, "granted", data.Revision, grants)
		return
	}
	code := parseCoreErrorCode(raw)
	switch {
	case status == http.StatusPreconditionFailed && code == "revision_conflict":
		s.finishKnownFailureLocked(scope, op, "revision_conflict")
		op.NeedsReconfirm = true
		op.UpdatedAt = s.now()
		_ = s.authz.put(scope, op)
		return
	case status == http.StatusConflict && code == "binding_exists":
		s.finishKnownFailureLocked(scope, op, "binding_exists")
		return
	case status == http.StatusConflict && code == "binding_revoked":
		s.finishKnownFailureLocked(scope, op, "binding_revoked")
		return
	case status == http.StatusNotFound:
		s.finishKnownFailureLocked(scope, op, "not_found")
		return
	case status == http.StatusForbidden && strings.HasPrefix(code, "proof_"):
		s.resolveProofRejectedLocked(ctx, scope, op, code)
		return
	case status == http.StatusForbidden && code == "forbidden":
		s.finishKnownFailureLocked(scope, op, "forbidden")
		return
	case status == http.StatusUnprocessableEntity || status == http.StatusBadRequest || status == http.StatusUnsupportedMediaType:
		if code == "" {
			code = "invalid_argument"
		}
		s.finishKnownFailureLocked(scope, op, code)
		return
	case status == http.StatusConflict && code == "key_conflict":
		s.markR06UnknownLocked(scope, op, "key_conflict")
		return
	case status >= 400 && status < 500:
		if status == http.StatusUnauthorized {
			s.finishKnownFailureLocked(scope, op, "authentication_required")
			return
		}
		if code == "" {
			code = "r06_rejected"
		}
		s.finishKnownFailureLocked(scope, op, code)
		return
	default:
		s.markR06UnknownLocked(scope, op, "r06_result_unknown")
		return
	}
}

// resolveProofRejectedLocked handles a 403 proof_* rejection from R06. The
// replay probe in Core precedes proof validation, so a 403 means this R06 key
// was not applied; still confirm via R01 before asking the user to re-confirm
// with a new key, per the recovery contract.
func (s *Server) resolveProofRejectedLocked(ctx context.Context, scope string, op *authzOperation, code string) {
	verifyCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	state, snap := s.verifyCommittedViaR01(verifyCtx, op)
	switch state {
	case "committed":
		grants := op.grantsCopy()
		if snap != nil && len(snap.RawLiveGrants) > 0 {
			grants = snap.RawLiveGrants
		}
		revision := op.ResultRevision
		if snap != nil {
			revision = snap.Revision
		}
		s.markDoneLocked(scope, op, "recovered_by_r01", revision, grants)
	case "not_committed":
		s.finishKnownFailureLocked(scope, op, code)
		op.NeedsReconfirm = true
		op.UpdatedAt = s.now()
		_ = s.authz.put(scope, op)
	default:
		s.markR06UnknownLocked(scope, op, "r06_result_unknown")
	}
}

func (s *Server) resolveAmbiguousR06Locked(ctx context.Context, scope string, op *authzOperation) {
	verifyCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	state, snap := s.verifyCommittedViaR01(verifyCtx, op)
	if state == "committed" {
		grants := op.grantsCopy()
		if snap != nil && len(snap.RawLiveGrants) > 0 {
			grants = snap.RawLiveGrants
		}
		revision := op.ResultRevision
		if snap != nil {
			revision = snap.Revision
		}
		s.markDoneLocked(scope, op, "recovered_by_r01", revision, grants)
		return
	}
	// Even when R01 shows the target is not yet changed, an ambiguous 2xx or
	// malformed response keeps the operation pending until the original key
	// or a later explicit check resolves it.
	s.markR06UnknownLocked(scope, op, "r06_result_unknown")
}

func (s *Server) resolveLostProofLocked(ctx context.Context, scope string, op *authzOperation, code string) {
	verifyCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	state, snap := s.verifyCommittedViaR01(verifyCtx, op)
	switch state {
	case "committed":
		grants := op.grantsCopy()
		if snap != nil && len(snap.RawLiveGrants) > 0 {
			grants = snap.RawLiveGrants
		}
		revision := op.ResultRevision
		if snap != nil {
			revision = snap.Revision
		}
		s.markDoneLocked(scope, op, "recovered_by_r01", revision, grants)
	case "not_committed":
		s.finishKnownFailureLocked(scope, op, code)
		op.NeedsReconfirm = true
		op.UpdatedAt = s.now()
		_ = s.authz.put(scope, op)
	default:
		s.markR06UnknownLocked(scope, op, "r06_result_unknown")
	}
}

// authzBindingSnapshot is the manager-R01 view of one binding including its
// live grants. Revoked grant rows are excluded.
type authzBindingSnapshot struct {
	BindingID     string
	SpaceID       string
	HostLabel     string
	Status        string
	Revision      int64
	LiveGrants    []authzGrantView
	RawLiveGrants []authzStoredGrant
}

func jsonInt64(raw any) int64 {
	switch v := raw.(type) {
	case float64:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	case int64:
		return v
	case int:
		return int64(v)
	default:
		return 0
	}
}

func parseBindingGrants(raw any) ([]authzGrantView, []authzStoredGrant, bool) {
	list, ok := raw.([]any)
	if !ok && raw != nil {
		return nil, nil, false
	}
	views := make([]authzGrantView, 0, len(list))
	stored := make([]authzStoredGrant, 0, len(list))
	for _, item := range list {
		gm, ok := item.(map[string]any)
		if !ok {
			return nil, nil, false
		}
		if revoked, _ := gm["revoked_at"].(string); strings.TrimSpace(revoked) != "" {
			continue
		}
		albumID, _ := gm["album_id"].(string)
		if albumID == "" {
			continue
		}
		var scopes []string
		switch sv := gm["scopes"].(type) {
		case string:
			rawScopes := strings.TrimSpace(sv)
			if rawScopes == "" {
				scopes = []string{}
			} else if err := json.Unmarshal([]byte(rawScopes), &scopes); err != nil {
				return nil, nil, false
			}
		case []any:
			for _, s := range sv {
				str, ok := s.(string)
				if !ok {
					return nil, nil, false
				}
				scopes = append(scopes, str)
			}
		case nil:
			scopes = []string{}
		default:
			return nil, nil, false
		}
		if scopes == nil {
			scopes = []string{}
		}
		norm, err := json.Marshal(scopes)
		if err != nil {
			return nil, nil, false
		}
		isDefault, _ := gm["is_default"].(bool)
		views = append(views, authzGrantView{AlbumID: albumID, Scopes: append([]string(nil), scopes...), IsDefault: isDefault})
		stored = append(stored, authzStoredGrant{AlbumID: albumID, Scopes: string(norm), IsDefault: isDefault})
	}
	return views, stored, true
}

// fetchCoreBindingsFull pages the manager R01 view and returns every visible
// binding keyed by binding_id. Identity/space validation matches the shared
// management check.
func (s *Server) fetchCoreBindingsFull(ctx context.Context) (map[string]*authzBindingSnapshot, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	bindings := make(map[string]*authzBindingSnapshot)
	seenCursors := make(map[string]struct{})
	cursor := ""
	for pageNum := 0; pageNum < maxCoreMePages; pageNum++ {
		endpoint := s.coreBaseURL + "/v2/me?limit=" + strconv.Itoa(coreMePageLimit)
		if cursor != "" {
			endpoint += "&cursor=" + url.QueryEscape(cursor)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, "", errors.New("build core request")
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "Bearer "+s.managerToken)
		resp, err := s.coreHTTP.Do(req)
		if err != nil {
			s.logger.Warn("manage authorization core request failed", "code", "core_management_unavailable")
			return nil, "", errors.New("core request failed")
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxCoreBody))
		resp.Body.Close()
		if readErr != nil {
			return nil, "", errors.New("read core response")
		}
		if resp.StatusCode != http.StatusOK {
			s.logger.Warn("manage authorization core rejected", "status", resp.StatusCode)
			return nil, "", errors.New("core rejected")
		}
		var page coreMePage
		if err := json.Unmarshal(raw, &page); err != nil || page.Data == nil {
			return nil, "", errors.New("decode core response")
		}
		if code := s.validateCoreMeIdentity(page.Data.Identity); code != "" {
			s.logger.Warn("manage authorization core identity rejected", "code", code)
			return nil, code, nil
		}
		for _, b := range page.Data.Bindings {
			bindingID, _ := b["binding_id"].(string)
			spaceID, _ := b["space_id"].(string)
			if bindingID == "" || spaceID == "" {
				continue
			}
			views, stored, ok := parseBindingGrants(b["grants"])
			if !ok {
				return nil, "", errors.New("decode core grants")
			}
			hostLabel, _ := b["host_label"].(string)
			status, _ := b["status"].(string)
			if status == "" {
				status = "active"
			}
			bindings[bindingID] = &authzBindingSnapshot{
				BindingID:     bindingID,
				SpaceID:       spaceID,
				HostLabel:     hostLabel,
				Status:        status,
				Revision:      jsonInt64(b["revision"]),
				LiveGrants:    views,
				RawLiveGrants: stored,
			}
		}
		next := strings.TrimSpace(page.Data.NextCursor)
		if next == "" {
			return bindings, "", nil
		}
		if _, dup := seenCursors[next]; dup {
			return nil, "", errors.New("core cursor loop")
		}
		seenCursors[next] = struct{}{}
		cursor = next
	}
	return nil, "", errors.New("core page limit exceeded")
}

func findLiveGrant(grants []authzGrantView, albumID string) *authzGrantView {
	for i := range grants {
		if grants[i].AlbumID == albumID {
			return &grants[i]
		}
	}
	return nil
}

func scopeListContains(scopes []string, want string) bool {
	for _, s := range scopes {
		if s == want {
			return true
		}
	}
	return false
}

func equalScopeLists(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func findStoredGrant(grants []authzStoredGrant, albumID string) *authzStoredGrant {
	for i := range grants {
		if grants[i].AlbumID == albumID {
			return &grants[i]
		}
	}
	return nil
}

// verifyCommittedViaR01 reads the manager R01 binding state to decide whether
// an ambiguous R06 create/update actually landed.
func (s *Server) verifyCommittedViaR01(ctx context.Context, op *authzOperation) (string, *authzBindingSnapshot) {
	bindings, reject, err := s.fetchCoreBindingsFull(ctx)
	if err != nil || reject != "" {
		return "unknown", nil
	}
	b := bindings[op.BindingID]
	if b == nil || b.SpaceID != s.spaceID || b.Status != "active" {
		if op.Mode == authzModeCreate {
			return "not_committed", nil
		}
		return "unknown", nil
	}
	target := findLiveGrant(b.LiveGrants, op.AlbumID)
	if op.Mode == authzModeCreate {
		if target != nil && scopeListContains(target.Scopes, authzScopeRead) {
			if op.ExplicitScopes {
				if equalScopeLists(target.Scopes, op.TargetScopes) {
					return "committed", b
				}
				return "unknown", nil
			}
			return "committed", b
		}
		return "unknown", nil
	}
	wantTarget := findStoredGrant(op.Grants, op.AlbumID)
	if wantTarget == nil {
		// Revoke update: target album must no longer be present in live grants.
		if target != nil {
			if b.Revision == op.BaseRevision {
				return "not_committed", nil
			}
			return "unknown", nil
		}
		for _, want := range op.Grants {
			cur := findLiveGrant(b.LiveGrants, want.AlbumID)
			if cur == nil || !equalScopeLists(cur.Scopes, grantScopes(want.Scopes)) || cur.IsDefault != want.IsDefault {
				return "unknown", nil
			}
		}
		return "committed", b
	}
	if target == nil || !scopeListContains(target.Scopes, authzScopeRead) {
		if b.Revision == op.BaseRevision {
			return "not_committed", nil
		}
		return "unknown", nil
	}
	for _, want := range op.Grants {
		cur := findLiveGrant(b.LiveGrants, want.AlbumID)
		if cur == nil {
			return "unknown", nil
		}
		if !equalScopeLists(cur.Scopes, grantScopes(want.Scopes)) || cur.IsDefault != want.IsDefault {
			return "unknown", nil
		}
	}
	return "committed", b
}

type authzGrantView struct {
	AlbumID   string   `json:"album_id"`
	Scopes    []string `json:"scopes"`
	IsDefault bool     `json:"is_default,omitempty"`
}

type authzBindingView struct {
	BindingID string           `json:"binding_id"`
	SpaceID   string           `json:"space_id"`
	HostLabel string           `json:"host_label,omitempty"`
	Status    string           `json:"status"`
	Revision  int64            `json:"revision"`
	Grants    []authzGrantView `json:"grants,omitempty"`
}

type authzTargetView struct {
	AlbumID   string   `json:"album_id"`
	Granted   bool     `json:"granted"`
	Scopes    []string `json:"scopes,omitempty"`
	Higher    bool     `json:"higher,omitempty"`
	IsDefault bool     `json:"is_default,omitempty"`
}

type authzAlbumView struct {
	AlbumID     string `json:"album_id"`
	CharacterID string `json:"character_id"`
	DisplayName string `json:"display_name"`
	Mode        string `json:"mode,omitempty"`
	Timezone    string `json:"timezone,omitempty"`
}

type authzStatusPayload struct {
	OK                bool                `json:"ok"`
	InstanceID        string              `json:"instance_id"`
	InstanceLabel     string              `json:"instance_label,omitempty"`
	CoreBaseURL       string              `json:"core_base_url"`
	SpaceID           string              `json:"space_id"`
	Scope             string              `json:"scope"`
	ReadOnly          bool                `json:"read_only"`
	Albums            []authzAlbumView    `json:"albums"`
	AlbumID           string              `json:"album_id,omitempty"`
	HostState         string              `json:"host_state"`
	HostCode          string              `json:"host_code,omitempty"`
	Binding           *authzBindingView   `json:"binding,omitempty"`
	Target            *authzTargetView    `json:"target,omitempty"`
	Action            string              `json:"action,omitempty"`
	PlannedGrants     []authzGrantView    `json:"planned_grants,omitempty"`
	CanConfirm        bool                `json:"can_confirm"`
	Operation         *authzOperationView `json:"operation,omitempty"`
	RequiresReconfirm bool                `json:"requires_reconfirm,omitempty"`
	Message           string              `json:"message,omitempty"`

	plannedRaw []authzStoredGrant
}

func spaceAlbums(auth sessionAuth) []authzAlbumView {
	out := make([]authzAlbumView, 0, len(auth.core.chars))
	for _, item := range auth.core.chars {
		albumID, _ := item["album_id"].(string)
		if albumID == "" {
			continue
		}
		charID, _ := item["character_id"].(string)
		name, _ := item["display_name"].(string)
		mode, _ := item["mode"].(string)
		tz, _ := item["timezone"].(string)
		out = append(out, authzAlbumView{
			AlbumID: albumID, CharacterID: charID, DisplayName: name, Mode: mode, Timezone: tz,
		})
	}
	return out
}

func authzAlbumExists(auth sessionAuth, albumID string) bool {
	for _, item := range auth.core.chars {
		if v, _ := item["album_id"].(string); v == albumID && v != "" {
			return true
		}
	}
	return false
}

func (s *Server) instanceLabel(instanceID string) string {
	for _, inst := range s.loadInstallations() {
		if inst.InstanceID == instanceID {
			return inst.Label
		}
	}
	return ""
}

func buildPlannedGrants(live []authzStoredGrant, albumID string) []authzStoredGrant {
	return buildPlannedGrantsWithScopes(live, albumID, []string{authzScopeRead})
}

func buildPlannedGrantsWithScopes(live []authzStoredGrant, albumID string, targetScopes []string) []authzStoredGrant {
	out := make([]authzStoredGrant, 0, len(live)+1)
	hasDefault := false
	replaced := false
	for _, g := range live {
		if g.AlbumID == albumID {
			replaced = true
			if len(targetScopes) == 0 {
				// Revoke: omit target album from the complete grant set.
				continue
			}
			scopesRaw, _ := json.Marshal(targetScopes)
			if g.IsDefault {
				hasDefault = true
			}
			out = append(out, authzStoredGrant{AlbumID: albumID, Scopes: string(scopesRaw), IsDefault: g.IsDefault})
			continue
		}
		if g.IsDefault {
			hasDefault = true
		}
		out = append(out, g)
	}
	if !replaced && len(targetScopes) > 0 {
		scopesRaw, _ := json.Marshal(targetScopes)
		out = append(out, authzStoredGrant{AlbumID: albumID, Scopes: string(scopesRaw), IsDefault: !hasDefault})
	}
	return out
}

func parseStatusScopesQuery(r *http.Request) ([]string, bool, string) {
	q := r.URL.Query()
	rawTier := strings.TrimSpace(q.Get("tier"))
	rawScopes, hasScopes := q["scopes"]
	if rawTier == "" && !hasScopes {
		return []string{authzScopeRead}, false, ""
	}
	var tierScopes []string
	if rawTier != "" {
		var ok bool
		tierScopes, ok = scopesForTier(rawTier)
		if !ok {
			return nil, false, "权限档位无效，请重新选择。"
		}
	}
	if !hasScopes {
		return tierScopes, true, ""
	}
	rawVal := strings.TrimSpace(strings.Join(rawScopes, ","))
	var parts []string
	if rawVal == "" || rawVal == authzTierNone {
		parts = []string{}
	} else {
		for _, p := range strings.Split(rawVal, ",") {
			parts = append(parts, strings.TrimSpace(p))
		}
	}
	norm, ok := normalizeRequestedScopes(parts)
	if !ok {
		return nil, false, "权限范围无效，请重新选择。"
	}
	if rawTier != "" && !equalScopeLists(tierScopes, norm) {
		return nil, false, "权限档位与权限范围不一致，请刷新后重试。"
	}
	return norm, true, ""
}

func resolveConfirmScopes(tier string, rawScopes *[]string) ([]string, bool, string) {
	tier = strings.TrimSpace(tier)
	if tier == "" && rawScopes == nil {
		return []string{authzScopeRead}, false, ""
	}
	var tierScopes []string
	if tier != "" {
		var ok bool
		tierScopes, ok = scopesForTier(tier)
		if !ok {
			return nil, false, "权限档位无效，请重新选择。"
		}
	}
	if rawScopes == nil {
		return tierScopes, true, ""
	}
	norm, ok := normalizeRequestedScopes(*rawScopes)
	if !ok {
		return nil, false, "权限范围无效，请重新选择。"
	}
	if tier != "" && !equalScopeLists(tierScopes, norm) {
		return nil, false, "权限档位与权限范围不一致，请刷新后重试。"
	}
	return norm, true, ""
}

func (s *Server) computeAuthzStatus(ctx context.Context, auth sessionAuth, albumID string) (*authzStatusPayload, *authzAPIError) {
	return s.computeAuthzStatusWithScopes(ctx, auth, albumID, []string{authzScopeRead}, false)
}

func (s *Server) computeAuthzStatusWithScopes(ctx context.Context, auth sessionAuth, albumID string, reqScopes []string, explicitScopes bool) (*authzStatusPayload, *authzAPIError) {
	scope := pendingScope(auth)
	op, exists, err := s.authz.get(scope)
	if err != nil {
		s.logger.Warn("manage authorization store read failed", "code", "authorization_store_unavailable")
		return nil, newAuthzAPIError(http.StatusServiceUnavailable, "authorization_store_unavailable", true, "读取权限状态失败，请刷新重试。")
	}
	scopeLabel := tierForScopes(reqScopes)
	if scopeLabel == "" {
		scopeLabel = authzScopeRead
	}
	payload := &authzStatusPayload{
		OK:            true,
		InstanceID:    auth.snap.instanceID,
		InstanceLabel: s.instanceLabel(auth.snap.instanceID),
		CoreBaseURL:   s.coreBaseURL,
		SpaceID:       s.spaceID,
		Scope:         scopeLabel,
		ReadOnly:      !explicitScopes || (len(reqScopes) == 1 && reqScopes[0] == authzScopeRead),
		Albums:        spaceAlbums(auth),
		AlbumID:       albumID,
	}
	var opView *authzOperationView
	if exists && op != nil {
		opView = op.view()
	}
	payload.Operation = opView
	if opView != nil {
		if opView.NeedsReconfirm {
			payload.RequiresReconfirm = true
		}
	}

	task, created, enqErr := s.handoff.enqueueHostCheck(auth.snap.instanceID, s.coreBaseURL, s.spaceID, s.now())
	if enqErr != nil {
		payload.HostState = "unavailable"
		payload.HostCode = "host_handoff_unavailable"
		payload.Action = "wait_host"
		payload.Message = "暂时无法核对聊天接入状态，没有改动任何权限，请稍后刷新重试。"
		return payload, nil
	}
	res := s.handoff.waitTaskResult(ctx, task, s.hostCheckTimeout)
	if res == nil {
		if created {
			s.handoff.cancelTask(task.ID)
		}
		payload.HostState = "timeout"
		payload.HostCode = "host_handoff_timeout"
		payload.Action = "wait_host"
		payload.Message = "DSH 没有在限定时间内响应，没有改动任何权限，请刷新重试。"
		return payload, nil
	}
	if !res.OK {
		code := sanitizeHandoffCode(res.Code)
		if code == "" {
			code = "host_unavailable"
		}
		payload.HostState = "error"
		payload.HostCode = code
		payload.Action = "wait_host"
		payload.Message = "读取 DSH 状态失败，没有改动任何权限，请刷新重试。"
		return payload, nil
	}
	switch res.State {
	case "unbound":
		payload.HostState = "unbound"
		if albumID != "" {
			if explicitScopes && len(reqScopes) == 0 {
				payload.Action = "already_revoked"
				payload.CanConfirm = false
				payload.Message = "当前还没有开启聊天权限，无需关闭。"
				break
			}
			payload.Action = "create_link"
			payload.CanConfirm = true
			scopes, _ := json.Marshal(reqScopes)
			payload.plannedRaw = []authzStoredGrant{{AlbumID: albumID, Scopes: string(scopes), IsDefault: true}}
			payload.PlannedGrants = storedGrantViews(payload.plannedRaw)
			if explicitScopes {
				payload.Message = "当前还没有开启聊天权限；确认后会保存权限并开放「" + authzTierDisplayLabel(reqScopes) + "」。"
			} else {
				payload.Message = "当前还没有开启聊天权限；确认后会保存权限并开放「仅查看相册」。"
			}
		} else {
			payload.Message = "请先选择目标相册。"
		}
	case "bound":
		if res.Binding == nil || !validManageBindingID(res.Binding.BindingID) {
			payload.HostState = "error"
			payload.HostCode = "invalid_host_result"
			payload.Action = "wait_host"
			payload.Message = "DSH 返回的状态无效，没有改动任何权限，请刷新重试。"
			return payload, nil
		}
		payload.HostState = "bound"
		bindings, reject, err := s.fetchCoreBindingsFull(ctx)
		if err != nil || reject != "" {
			return nil, newAuthzAPIError(http.StatusBadGateway, "core_management_unavailable", true, "本地相册服务暂时不可用，请稍后重试。")
		}
		b := bindings[res.Binding.BindingID]
		if b == nil {
			payload.Action = "stop_unconfirmed"
			payload.Message = "暂时无法确认当前聊天接入的绑定归属，已停止操作，原有权限保持不变。"
			return payload, nil
		}
		if b.SpaceID != s.spaceID {
			payload.Binding = &authzBindingView{
				BindingID: b.BindingID, SpaceID: b.SpaceID, HostLabel: b.HostLabel,
				Status: b.Status, Revision: b.Revision,
			}
			payload.Action = "stop_other_space"
			payload.Message = "这个 DSH 已经接入了另一个相册中心，已停止操作，原有权限保持不变。"
			return payload, nil
		}
		payload.Binding = &authzBindingView{
			BindingID: b.BindingID, SpaceID: b.SpaceID, HostLabel: b.HostLabel,
			Status: b.Status, Revision: b.Revision,
			Grants: append([]authzGrantView(nil), b.LiveGrants...),
		}
		if b.Status != "active" {
			payload.Action = "stop_unconfirmed"
			payload.Message = "当前聊天接入状态不是有效状态，已停止操作，原有权限保持不变。"
			return payload, nil
		}
		if res.Binding.Revision > 0 && b.Revision != res.Binding.Revision {
			payload.Action = "refresh_binding"
			payload.Message = "DSH 与相册中心的绑定版本不一致，请刷新后重试。"
			return payload, nil
		}
		if albumID == "" {
			payload.Message = "当前 DSH 已接入相册中心，请选择目标相册核对权限。"
			return payload, nil
		}
		target := findLiveGrant(b.LiveGrants, albumID)
		if explicitScopes {
			if len(reqScopes) == 0 {
				// Revoke request.
				if target == nil {
					payload.Target = &authzTargetView{AlbumID: albumID, Granted: false}
					payload.Action = "already_revoked"
					payload.CanConfirm = false
					payload.Message = "当前相册还没有开启聊天权限，无需关闭。"
				} else {
					payload.plannedRaw = buildPlannedGrantsWithScopes(b.RawLiveGrants, albumID, reqScopes)
					payload.PlannedGrants = storedGrantViews(payload.plannedRaw)
					payload.Target = &authzTargetView{
						AlbumID: albumID, Granted: true, Scopes: append([]string(nil), target.Scopes...),
						IsDefault: target.IsDefault,
					}
					payload.Action = "update_grants"
					payload.CanConfirm = true
					payload.Message = "确认后会关闭当前相册的聊天访问，并保留其他相册原有权限。"
				}
			} else if target != nil && equalScopeLists(target.Scopes, reqScopes) {
				payload.Target = &authzTargetView{
					AlbumID: albumID, Granted: true, Scopes: append([]string(nil), target.Scopes...),
					Higher:    !(len(target.Scopes) == 1 && target.Scopes[0] == authzScopeRead),
					IsDefault: target.IsDefault,
				}
				payload.Action = "already_granted"
				payload.CanConfirm = false
				payload.Message = "当前相册已经拥有所选权限：「" + authzTierDisplayLabel(target.Scopes) + "」，无需重复保存。"
			} else {
				payload.plannedRaw = buildPlannedGrantsWithScopes(b.RawLiveGrants, albumID, reqScopes)
				payload.PlannedGrants = storedGrantViews(payload.plannedRaw)
				if target != nil {
					payload.Target = &authzTargetView{
						AlbumID: albumID, Granted: true, Scopes: append([]string(nil), target.Scopes...),
						Higher:    !(len(target.Scopes) == 1 && target.Scopes[0] == authzScopeRead),
						IsDefault: target.IsDefault,
					}
				} else {
					payload.Target = &authzTargetView{AlbumID: albumID, Granted: false}
				}
				payload.Action = "update_grants"
				payload.CanConfirm = true
				payload.Message = "确认后会把当前相册的聊天权限更新为「" + authzTierDisplayLabel(reqScopes) + "」，并保留其他相册原有权限。"
			}
		} else if target != nil {
			higher := !(len(target.Scopes) == 1 && target.Scopes[0] == authzScopeRead)
			payload.Target = &authzTargetView{
				AlbumID: albumID, Granted: true, Scopes: append([]string(nil), target.Scopes...),
				Higher: higher, IsDefault: target.IsDefault,
			}
			payload.Action = "already_granted"
			payload.CanConfirm = false
			payload.Message = "当前相册已有权限：「" + authzTierDisplayLabel(target.Scopes) + "」，会保持原样，不会重复保存。"
		} else {
			payload.plannedRaw = buildPlannedGrants(b.RawLiveGrants, albumID)
			payload.PlannedGrants = storedGrantViews(payload.plannedRaw)
			payload.Target = &authzTargetView{AlbumID: albumID, Granted: false}
			payload.Action = "update_grants"
			payload.CanConfirm = true
			payload.Message = "当前 DSH 已接入相册中心；确认后会为当前相册补充「仅查看相册」权限，并保留其他相册原有权限。"
		}
	default:
		payload.HostState = "error"
		payload.HostCode = "invalid_host_result"
		payload.Action = "wait_host"
		payload.Message = "读取 DSH 状态失败，没有改动任何权限，请刷新重试。"
	}
	if opView != nil && opView.InFlight {
		// A pending attempt has the final say: nothing may be confirmed on top of it.
		payload.CanConfirm = false
	}
	return payload, nil
}

func (s *Server) handleAuthorizationStatusAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	auth, ok := r.Context().Value(sessionContextKey{}).(sessionAuth)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	albumID := strings.TrimSpace(r.URL.Query().Get("album_id"))
	if albumID != "" {
		id, okID := validManageID(albumID)
		if !okID || !authzAlbumExists(auth, id) {
			sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
			return
		}
		albumID = id
	}
	reqScopes, explicitScopes, scopeErr := parseStatusScopesQuery(r)
	if scopeErr != "" {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "scopes", scopeErr)
		return
	}
	payload, apiErr := s.computeAuthzStatusWithScopes(r.Context(), auth, albumID, reqScopes, explicitScopes)
	if apiErr != nil {
		if apiErr.code == "core_management_unavailable" || apiErr.code == "authorization_store_unavailable" {
			s.logger.Warn("manage authorization status unavailable", "code", apiErr.code)
		}
		sendCoreStyleError(w, apiErr.status, apiErr.code, apiErr.retryable, "", apiErr.reason)
		return
	}
	sendJSON(w, http.StatusOK, payload)
}

func (s *Server) authzWaiter(scope string) chan struct{} {
	s.authzWaitMu.Lock()
	defer s.authzWaitMu.Unlock()
	ch := s.authzWaiters[scope]
	if ch == nil {
		ch = make(chan struct{})
		s.authzWaiters[scope] = ch
	}
	return ch
}

func (s *Server) authzNotify(scope string) {
	s.authzWaitMu.Lock()
	defer s.authzWaitMu.Unlock()
	if ch := s.authzWaiters[scope]; ch != nil {
		close(ch)
		delete(s.authzWaiters, scope)
	}
}

func authzSettled(op *authzOperation) bool {
	if op == nil {
		return true
	}
	if op.Phase == authzPhaseDone || op.Phase == authzPhaseFailed {
		return true
	}
	if op.Phase == authzPhaseR06Unknown && (op.ResultKnown || op.Code != "") {
		return true
	}
	if op.Phase == authzPhaseAwaitingProof && op.Code != "" {
		return true
	}
	return false
}

func (s *Server) waitAuthzProgress(ctx context.Context, scope, opID string, timeout time.Duration) (*authzOperationView, bool) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var lastView *authzOperationView
	for {
		ch := s.authzWaiter(scope)
		s.authzMu.Lock()
		cur, ok, err := s.authz.get(scope)
		if err != nil || !ok || cur == nil || cur.ID != opID {
			s.authzMu.Unlock()
			return lastView, true
		}
		settled := authzSettled(cur)
		lastView = cur.view()
		s.authzMu.Unlock()
		if settled {
			return lastView, false
		}
		select {
		case <-ch:
		case <-timer.C:
			return lastView, true
		case <-ctx.Done():
			return lastView, true
		}
	}
}

func (s *Server) handleAuthorizationConfirmAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	var body struct {
		AlbumID string    `json:"album_id"`
		Confirm bool      `json:"confirm"`
		Scopes  *[]string `json:"scopes,omitempty"`
		Tier    string    `json:"tier,omitempty"`
	}
	if _, ok := decodeStrictJSONBody(w, r, &body, maxJSONBody); !ok {
		return
	}
	if !body.Confirm {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "confirm", "请先点击确认，再保存权限。")
		return
	}
	reqScopes, explicitScopes, scopeErr := resolveConfirmScopes(body.Tier, body.Scopes)
	if scopeErr != "" {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "scopes", scopeErr)
		return
	}
	auth, ok := r.Context().Value(sessionContextKey{}).(sessionAuth)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	albumID, okID := validManageID(body.AlbumID)
	if !okID || !authzAlbumExists(auth, albumID) {
		sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
		return
	}
	scope := pendingScope(auth)
	s.authzMu.Lock()
	if s.authzPreparing[scope] {
		s.authzMu.Unlock()
		sendJSON(w, http.StatusOK, map[string]any{"ok": true, "in_progress": true, "message": "上一次权限操作还在处理中，请稍候。"})
		return
	}
	existing, exists, err := s.authz.get(scope)
	if err != nil {
		s.authzMu.Unlock()
		s.logger.Warn("manage authorization store read failed", "code", "authorization_store_unavailable")
		sendCoreStyleError(w, http.StatusServiceUnavailable, "authorization_store_unavailable", true, "", "读取权限状态失败，请刷新重试。")
		return
	}
	if exists && existing != nil && existing.inFlight() {
		if !s.authzAbandonUnsubmittedLocked(scope, existing, auth.snap.id) {
			view := existing.view()
			s.authzMu.Unlock()
			sendJSON(w, http.StatusOK, map[string]any{"ok": true, "in_progress": true, "operation": view})
			return
		}
		// The unsubmitted attempt belonged to a session that is gone; this
		// explicit confirmation starts a new one below with fresh keys.
	}
	s.authzPreparing[scope] = true
	s.authzMu.Unlock()

	clearPreparing := func() {
		s.authzMu.Lock()
		delete(s.authzPreparing, scope)
		s.authzMu.Unlock()
	}

	statusPayload, apiErr := s.computeAuthzStatusWithScopes(r.Context(), auth, albumID, reqScopes, explicitScopes)
	if apiErr != nil {
		clearPreparing()
		if apiErr.code == "core_management_unavailable" || apiErr.code == "authorization_store_unavailable" {
			s.logger.Warn("manage authorization preflight unavailable", "code", apiErr.code)
		}
		sendCoreStyleError(w, apiErr.status, apiErr.code, apiErr.retryable, "", apiErr.reason)
		return
	}
	action := statusPayload.Action
	switch action {
	case "already_granted", "already_revoked":
		clearPreparing()
		sendJSON(w, http.StatusOK, map[string]any{
			"ok": true, "already_granted": action == "already_granted", "already_revoked": action == "already_revoked",
			"wrote":  false,
			"target": statusPayload.Target, "binding": statusPayload.Binding,
			"operation": statusPayload.Operation, "action": action,
		})
		return
	case "create_link", "update_grants":
	case "stop_other_space", "stop_unconfirmed", "refresh_binding":
		clearPreparing()
		sendCoreStyleError(w, http.StatusConflict, action, false, "", statusPayload.Message)
		return
	default:
		clearPreparing()
		sendCoreStyleError(w, http.StatusConflict, "authorization_not_ready", false, "", statusPayload.Message)
		return
	}

	now := s.now()
	opID, idErr := newAuthzID()
	r06Raw, keyErr := randomToken(24)
	proofRaw, proofErr := randomToken(24)
	if idErr != nil || keyErr != nil || proofErr != nil {
		clearPreparing()
		sendCoreStyleError(w, http.StatusInternalServerError, "internal_error", false, "", "")
		return
	}
	r06Key := "manage-authz-r06-" + r06Raw

	if action == "create_link" {
		scopesRaw, _ := json.Marshal(reqScopes)
		op := &authzOperation{
			ID:             opID,
			AlbumID:        albumID,
			Mode:           authzModeCreate,
			Phase:          authzPhaseAwaitingProof,
			SessionID:      auth.snap.id,
			ProofKey:       "manage-authz-proof-" + proofRaw,
			R06Key:         r06Key,
			TargetScopes:   append([]string(nil), reqScopes...),
			ExplicitScopes: explicitScopes,
			Grants:         []authzStoredGrant{{AlbumID: albumID, Scopes: string(scopesRaw), IsDefault: true}},
			Outcome:        "pending",
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		s.authzMu.Lock()
		if err := s.authz.put(scope, op); err != nil {
			delete(s.authzPreparing, scope)
			s.authzMu.Unlock()
			s.logger.Warn("manage authorization store write failed", "code", "authorization_store_unavailable")
			sendCoreStyleError(w, http.StatusServiceUnavailable, "authorization_store_unavailable", true, "", "保存权限状态失败，请稍后重试。")
			return
		}
		_, _, enqErr := s.handoff.enqueueProofCreate(auth.snap.instanceID, s.coreBaseURL, s.spaceID, albumID, op.ID, op.ProofKey, now)
		if enqErr != nil {
			op.Code = "handoff_unavailable"
			op.UpdatedAt = s.now()
			_ = s.authz.put(scope, op)
		}
		delete(s.authzPreparing, scope)
		view := op.view()
		s.authzMu.Unlock()
		s.authzNotify(scope)
		finalView, timedOut := s.waitAuthzProgress(r.Context(), scope, opID, s.handoffTimeout)
		if finalView == nil {
			finalView = view
		}
		sendJSON(w, http.StatusOK, map[string]any{
			"ok": true, "operation": finalView, "timed_out": timedOut,
		})
		return
	}

	// update_grants on an existing same-space binding: use If-Match with the
	// complete live grant set plus target change (or removal for revoke).
	isRevoke := explicitScopes && len(reqScopes) == 0
	if statusPayload.Binding == nil || !validManageBindingID(statusPayload.Binding.BindingID) || (!isRevoke && len(statusPayload.plannedRaw) == 0) {
		clearPreparing()
		sendCoreStyleError(w, http.StatusConflict, "authorization_not_ready", false, "", "绑定状态已变化，请刷新后重试。")
		return
	}
	planned := append([]authzStoredGrant(nil), statusPayload.plannedRaw...)
	if planned == nil {
		planned = []authzStoredGrant{}
	}
	targetScopesCopy := append([]string(nil), reqScopes...)
	if targetScopesCopy == nil {
		targetScopesCopy = []string{}
	}
	op := &authzOperation{
		ID:             opID,
		AlbumID:        albumID,
		Mode:           authzModeUpdate,
		Phase:          authzPhaseR06Unknown,
		SessionID:      auth.snap.id,
		R06Key:         r06Key,
		BindingID:      statusPayload.Binding.BindingID,
		BaseRevision:   statusPayload.Binding.Revision,
		TargetScopes:   targetScopesCopy,
		ExplicitScopes: explicitScopes,
		Grants:         planned,
		Outcome:        "pending",
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	s.authzMu.Lock()
	if err := s.authz.put(scope, op); err != nil {
		delete(s.authzPreparing, scope)
		s.authzMu.Unlock()
		s.logger.Warn("manage authorization store write failed", "code", "authorization_store_unavailable")
		sendCoreStyleError(w, http.StatusServiceUnavailable, "authorization_store_unavailable", true, "", "保存权限状态失败，请稍后重试。")
		return
	}
	delete(s.authzPreparing, scope)
	ctx, cancel := context.WithTimeout(context.Background(), handoffCoreTimeout)
	r06Err := s.performUpdateR06Locked(ctx, scope, op)
	cancel()
	if r06Err != nil {
		s.authzMu.Unlock()
		sendCoreStyleError(w, http.StatusServiceUnavailable, "authorization_store_unavailable", true, "", "保存权限状态失败，请稍后重试。")
		return
	}
	view := op.view()
	s.authzMu.Unlock()
	s.authzNotify(scope)
	sendJSON(w, http.StatusOK, map[string]any{"ok": true, "operation": view})
}

func (s *Server) handleAuthorizationCheckAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	var body struct {
		AlbumID string `json:"album_id"`
	}
	if _, ok := decodeStrictJSONBody(w, r, &body, maxJSONBody); !ok {
		return
	}
	auth, ok := r.Context().Value(sessionContextKey{}).(sessionAuth)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	if strings.TrimSpace(body.AlbumID) != "" {
		albumID, okID := validManageID(body.AlbumID)
		if !okID || !authzAlbumExists(auth, albumID) {
			sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
			return
		}
	}
	scope := pendingScope(auth)
	s.authzMu.Lock()
	op, exists, err := s.authz.get(scope)
	if err != nil {
		s.authzMu.Unlock()
		s.logger.Warn("manage authorization store read failed", "code", "authorization_store_unavailable")
		sendCoreStyleError(w, http.StatusServiceUnavailable, "authorization_store_unavailable", true, "", "读取权限状态失败，请刷新重试。")
		return
	}
	if !exists || op == nil {
		s.authzMu.Unlock()
		sendJSON(w, http.StatusOK, map[string]any{"ok": true, "operation": nil, "message": "没有待处理的权限操作。"})
		return
	}
	if !op.inFlight() {
		view := op.view()
		s.authzMu.Unlock()
		sendJSON(w, http.StatusOK, map[string]any{"ok": true, "operation": view})
		return
	}
	switch op.Phase {
	case authzPhaseAwaitingProof:
		if s.authzAbandonUnsubmittedLocked(scope, op, auth.snap.id) {
			view := op.view()
			s.authzMu.Unlock()
			sendJSON(w, http.StatusOK, map[string]any{"ok": true, "operation": view})
			return
		}
		task := s.handoff.pendingForOp(auth.snap.instanceID, op.ID, handoffKindProofCreate)
		if task == nil {
			if op.ProofKey == "" || op.Mode != authzModeCreate {
				s.finishKnownFailureLocked(scope, op, "invalid_argument")
				view := op.view()
				s.authzMu.Unlock()
				sendJSON(w, http.StatusOK, map[string]any{"ok": true, "operation": view})
				return
			}
			if _, _, enqErr := s.handoff.enqueueProofCreate(auth.snap.instanceID, s.coreBaseURL, s.spaceID, op.AlbumID, op.ID, op.ProofKey, s.now()); enqErr != nil {
				op.Code = "handoff_unavailable"
				op.UpdatedAt = s.now()
				_ = s.authz.put(scope, op)
				view := op.view()
				s.authzMu.Unlock()
				sendJSON(w, http.StatusOK, map[string]any{"ok": true, "operation": view})
				return
			}
			if op.Code != "" {
				op.Code = ""
				op.UpdatedAt = s.now()
				_ = s.authz.put(scope, op)
			}
		}
		opID := op.ID
		s.authzMu.Unlock()
		s.authzNotify(scope)
		finalView, timedOut := s.waitAuthzProgress(r.Context(), scope, opID, s.handoffTimeout)
		if finalView == nil {
			s.authzMu.Lock()
			if cur, ok, _ := s.authz.get(scope); ok && cur != nil {
				finalView = cur.view()
			}
			s.authzMu.Unlock()
		}
		sendJSON(w, http.StatusOK, map[string]any{"ok": true, "operation": finalView, "timed_out": timedOut})
		return
	case authzPhaseR06Unknown:
		if s.authzAbandonUnsubmittedLocked(scope, op, auth.snap.id) {
			view := op.view()
			s.authzMu.Unlock()
			sendJSON(w, http.StatusOK, map[string]any{"ok": true, "operation": view})
			return
		}
		if op.Mode == authzModeUpdate {
			ctx, cancel := context.WithTimeout(context.Background(), handoffCoreTimeout)
			r06Err := s.performUpdateR06Locked(ctx, scope, op)
			cancel()
			if r06Err != nil {
				s.authzMu.Unlock()
				sendCoreStyleError(w, http.StatusServiceUnavailable, "authorization_store_unavailable", true, "", "保存权限状态失败，请稍后重试。")
				return
			}
			view := op.view()
			s.authzMu.Unlock()
			s.authzNotify(scope)
			sendJSON(w, http.StatusOK, map[string]any{"ok": true, "operation": view})
			return
		}
		proof, hasProof := s.authzProofs[op.ID]
		if hasProof && !authzProofExpired(op, s.now()) {
			ctx, cancel := context.WithTimeout(context.Background(), handoffCoreTimeout)
			r06Err := s.performCreateR06Locked(ctx, scope, op, proof)
			cancel()
			if r06Err != nil {
				s.authzMu.Unlock()
				sendCoreStyleError(w, http.StatusServiceUnavailable, "authorization_store_unavailable", true, "", "保存权限状态失败，请稍后重试。")
				return
			}
			view := op.view()
			s.authzMu.Unlock()
			s.authzNotify(scope)
			sendJSON(w, http.StatusOK, map[string]any{"ok": true, "operation": view})
			return
		}
		delete(s.authzProofs, op.ID)
		code := "proof_lost"
		if hasProof {
			code = "proof_expired"
		}
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		s.resolveLostProofLocked(ctx, scope, op, code)
		cancel()
		view := op.view()
		s.authzMu.Unlock()
		s.authzNotify(scope)
		sendJSON(w, http.StatusOK, map[string]any{"ok": true, "operation": view})
		return
	default:
		view := op.view()
		s.authzMu.Unlock()
		sendJSON(w, http.StatusOK, map[string]any{"ok": true, "operation": view})
		return
	}
}
