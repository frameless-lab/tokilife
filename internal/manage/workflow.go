package manage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/frameless-lab/tokilife/internal/config"
)

const (
	maxPhotoImportBytes    = 20 << 20 // Core R07 single-file limit (20 MiB)
	maxPhotoMultipartBytes = maxPhotoImportBytes + 2<<20
	maxPreviewBytes        = 64 << 20
)

var manageIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var manageSHA256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

type manageErrorBody struct {
	Error manageErrorDetail `json:"error"`
}

type manageErrorDetail struct {
	Code      string `json:"code"`
	Retryable bool   `json:"retryable,omitempty"`
	Field     string `json:"field,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func sendCoreStyleError(w http.ResponseWriter, status int, code string, retryable bool, field, reason string) {
	sendJSON(w, status, manageErrorBody{Error: manageErrorDetail{
		Code: code, Retryable: retryable, Field: field, Reason: reason,
	}})
}

func validManageID(raw string) (string, bool) {
	if raw == "" || raw == "." || raw == ".." || strings.ContainsAny(raw, `/\`) {
		return "", false
	}
	if !manageIDRe.MatchString(raw) {
		return "", false
	}
	return raw, true
}

func escapedID(raw string) (string, bool) {
	id, ok := validManageID(raw)
	if !ok {
		return "", false
	}
	return url.PathEscape(id), true
}

func readLimitedRequestBody(r *http.Request, limit int64) ([]byte, bool, int, string, string) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, false, http.StatusBadRequest, "invalid_argument", "could not read request body"
	}
	if int64(len(raw)) > limit {
		return nil, false, http.StatusRequestEntityTooLarge, "payload_too_large", "request body too large"
	}
	return raw, true, 0, "", ""
}

func requireJSONContentType(r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return strings.EqualFold(mediaType, "application/json")
}

func requireIdempotencyKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" || len(key) > 200 {
		sendCoreStyleError(w, http.StatusBadRequest, "invalid_argument", false, "Idempotency-Key", "required, at most 200 characters")
		return "", false
	}
	return key, true
}

// callCore forwards a fixed management workflow call to Core using only the
// management credential. It never forwards browser cookies, host credentials,
// Origin, CSRF headers, or other caller headers.
func (s *Server) callCore(r *http.Request, method, corePath string, body []byte, headers map[string]string, clientTimeout time.Duration) (int, http.Header, []byte, error) {
	return s.callCoreCtx(r.Context(), method, corePath, body, headers, clientTimeout)
}

// callCoreCtx is callCore with an explicit context so authorization recovery
// can finish using the original request/key even if a browser or plugin
// connection is interrupted.
func (s *Server) callCoreCtx(ctx context.Context, method, corePath string, body []byte, headers map[string]string, clientTimeout time.Duration) (int, http.Header, []byte, error) {
	if clientTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, clientTimeout)
		defer cancel()
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.coreBaseURL+corePath, reader)
	if err != nil {
		return 0, nil, nil, errors.New("build core request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.managerToken)
	for k, v := range headers {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := s.coreHTTP.Do(req)
	if err != nil {
		return 0, nil, nil, errors.New("core request failed")
	}
	defer resp.Body.Close()
	limit := int64(maxCoreBody)
	if method == http.MethodGet && strings.Contains(corePath, "/media") {
		limit = maxPreviewBytes
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return 0, nil, nil, errors.New("read core response")
	}
	if int64(len(raw)) > limit {
		return 0, nil, nil, errors.New("core response too large")
	}
	return resp.StatusCode, resp.Header.Clone(), raw, nil
}

func (s *Server) proxyCoreJSON(w http.ResponseWriter, r *http.Request, method, corePath string, body []byte, headers map[string]string, timeout time.Duration) {
	status, respHeaders, raw, err := s.callCore(r, method, corePath, body, headers, timeout)
	if err != nil {
		s.logger.Warn("manage workflow core request failed", "code", "core_management_unavailable")
		sendCoreStyleError(w, http.StatusBadGateway, "core_management_unavailable", true, "", "Core request failed; retry the same operation")
		return
	}
	noStore(w)
	ct := respHeaders.Get("Content-Type")
	if ct == "" {
		ct = "application/json; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	if v := respHeaders.Get("Idempotency-Replayed"); v != "" {
		w.Header().Set("Idempotency-Replayed", v)
	}
	if v := respHeaders.Get("ETag"); v != "" {
		w.Header().Set("ETag", v)
	}
	if v := respHeaders.Get("Retry-After"); v != "" {
		w.Header().Set("Retry-After", v)
	}
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func decodeStrictJSONBody(w http.ResponseWriter, r *http.Request, dst any, limit int64) ([]byte, bool) {
	if !requireJSONContentType(r) {
		sendCoreStyleError(w, http.StatusUnsupportedMediaType, "content_type_required", false, "", "application/json required")
		return nil, false
	}
	raw, ok, status, code, reason := readLimitedRequestBody(r, limit)
	if !ok {
		sendCoreStyleError(w, status, code, false, "", reason)
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		sendCoreStyleError(w, http.StatusBadRequest, "invalid_argument", false, "", "invalid JSON body")
		return nil, false
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		sendCoreStyleError(w, http.StatusBadRequest, "invalid_argument", false, "", "invalid JSON body")
		return nil, false
	}
	return raw, true
}

func (s *Server) handleCreateCharacterAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	key, ok := requireIdempotencyKey(w, r)
	if !ok {
		return
	}
	var body struct {
		DisplayName string `json:"display_name"`
	}
	raw, ok := decodeStrictJSONBody(w, r, &body, maxJSONBody)
	if !ok {
		return
	}
	name := strings.TrimSpace(body.DisplayName)
	if name == "" || len(name) > 200 {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "display_name", "must be 1..200 bytes after trimming")
		return
	}
	op, ok := s.beginPendingWrite(w, r, pendingSpec{Stage: pendingStageCharacter, Key: key, Body: string(raw)})
	if !ok {
		return
	}
	s.proxyCoreJSONTracked(w, r, http.MethodPost, "/v2/characters", raw, map[string]string{
		"Content-Type":    "application/json",
		"Idempotency-Key": key,
	}, 0, op)
}

func (s *Server) handleReadCharacterAPI(w http.ResponseWriter, r *http.Request, characterID string) {
	if r.Method != http.MethodGet {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	auth, ok := r.Context().Value(sessionContextKey{}).(sessionAuth)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	for _, item := range auth.core.chars {
		id, _ := item["character_id"].(string)
		if id == characterID && id != "" {
			albumID, _ := item["album_id"].(string)
			if albumID != "" {
				resolved, err := s.pending.resolveAlbumReadback(pendingScope(auth), characterID, albumID)
				if err != nil {
					s.logger.Warn("manage pending album readback failed", "code", "pending_store_unavailable")
					sendCoreStyleError(w, http.StatusServiceUnavailable, "pending_store_unavailable", true, "", "pending state could not be updated; retry readback")
					return
				}
				if resolved {
					s.logger.Info("manage pending album resolved by exact readback", "code", "pending_readback_resolved")
				}
			}
			sendJSON(w, http.StatusOK, map[string]any{"ok": true, "character": item})
			return
		}
	}
	sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
}

func (s *Server) handleCreateAlbumAPI(w http.ResponseWriter, r *http.Request, characterID string) {
	if r.Method != http.MethodPut {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	key, ok := requireIdempotencyKey(w, r)
	if !ok {
		return
	}
	var body struct {
		Mode     string `json:"mode"`
		Timezone string `json:"timezone"`
		Name     string `json:"name,omitempty"`
		Sharing  *struct {
			Enabled *bool `json:"enabled,omitempty"`
		} `json:"sharing,omitempty"`
		Generation *struct {
			AgentEnabled *bool `json:"agent_enabled,omitempty"`
		} `json:"generation,omitempty"`
	}
	raw, ok := decodeStrictJSONBody(w, r, &body, 256<<10)
	if !ok {
		return
	}
	if body.Generation != nil && body.Generation.AgentEnabled != nil && *body.Generation.AgentEnabled {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "generation.agent_enabled", "cannot enable auto-replenishment during initial album creation")
		return
	}
	if body.Mode != "standalone" && body.Mode != "upstream" {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "mode", "must be standalone or upstream")
		return
	}
	if strings.TrimSpace(body.Timezone) == "" {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "timezone", "required on album creation")
		return
	}
	if _, err := time.LoadLocation(body.Timezone); err != nil {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "timezone", "unknown timezone")
		return
	}
	auth, ok := s.authFromRequest(r)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	if !s.spaceHasCharacter(auth, characterID) {
		sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
		return
	}
	op, ok := s.beginPendingWrite(w, r, pendingSpec{
		Stage: pendingStageAlbum, Key: key, CharacterID: characterID, Body: string(raw),
	})
	if !ok {
		return
	}
	coreCharacter, _ := escapedID(characterID)
	s.proxyCoreJSONTracked(w, r, http.MethodPut, "/v2/characters/"+coreCharacter+"/album", raw, map[string]string{
		"Content-Type":    "application/json",
		"Idempotency-Key": key,
		"If-None-Match":   "*",
	}, 0, op)
}

type managePhotoImportFields struct {
	purpose       string
	referenceKind string
	sourceRef     string
	sha256        string
	fileSha       string
	visualSummary string
	tags          []string
	fileName      string
	fileCount     int
	fileSize      int64
	seen          map[string]bool
}

func inspectPhotoImportMultipart(raw []byte, contentType string) (managePhotoImportFields, int, string, string) {
	var info managePhotoImportFields
	info.seen = map[string]bool{}
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || !strings.EqualFold(mediaType, "multipart/form-data") || params["boundary"] == "" {
		return info, http.StatusUnsupportedMediaType, "unsupported_media_type", "multipart/form-data required"
	}
	mr := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return info, http.StatusUnprocessableEntity, "invalid_argument", "invalid multipart body"
		}
		name := part.FormName()
		if info.seen[name] {
			_ = part.Close()
			return info, http.StatusUnprocessableEntity, "invalid_argument", "duplicate field: " + name
		}
		info.seen[name] = true
		switch name {
		case "file":
			info.fileCount++
			if info.fileCount > 1 {
				_ = part.Close()
				return info, http.StatusUnprocessableEntity, "invalid_argument", "exactly one file is required"
			}
			info.fileName = part.FileName()
			if len(info.fileName) > 255 {
				info.fileName = info.fileName[:255]
			}
			data, readErr := io.ReadAll(io.LimitReader(part, maxPhotoImportBytes+1))
			_ = part.Close()
			if readErr != nil {
				return info, http.StatusUnprocessableEntity, "invalid_argument", "could not read file"
			}
			if len(data) > maxPhotoImportBytes {
				return info, http.StatusRequestEntityTooLarge, "payload_too_large", "file too large (20 MiB maximum)"
			}
			info.fileSize = int64(len(data))
			info.fileSha = sha256Hex(data)
		case "purpose", "reference_kind", "source_ref", "sha256", "visual_summary", "tags":
			data, readErr := io.ReadAll(io.LimitReader(part, 64<<10+1))
			_ = part.Close()
			if readErr != nil || len(data) > 64<<10 {
				return info, http.StatusRequestEntityTooLarge, "payload_too_large", "field too large: " + name
			}
			switch name {
			case "purpose":
				info.purpose = strings.TrimSpace(string(data))
			case "reference_kind":
				info.referenceKind = strings.TrimSpace(string(data))
			case "source_ref":
				info.sourceRef = strings.TrimSpace(string(data))
			case "sha256":
				info.sha256 = strings.ToLower(strings.TrimSpace(string(data)))
			case "tags":
				if json.Unmarshal(data, &info.tags) != nil || info.tags == nil || len(info.tags) > 50 {
					return info, http.StatusUnprocessableEntity, "invalid_argument", "expected up to 50 tags"
				}
				for _, tag := range info.tags {
					if strings.TrimSpace(tag) == "" || len(tag) > 64 || strings.ContainsRune(tag, '\x00') {
						return info, http.StatusUnprocessableEntity, "invalid_argument", "invalid tag"
					}
				}
			case "visual_summary":
				info.visualSummary = strings.TrimSpace(string(data))
			}
		default:
			_ = part.Close()
			return info, http.StatusUnprocessableEntity, "invalid_argument", "field not allowed: " + name
		}
	}
	if info.fileCount != 1 || info.fileSize == 0 {
		return info, http.StatusUnprocessableEntity, "invalid_argument", "exactly one nonempty file is required"
	}
	switch info.purpose {
	case "daily":
		if info.seen["reference_kind"] {
			return info, http.StatusUnprocessableEntity, "invalid_argument", "reference_kind not allowed for daily photos"
		}
	case "reference":
		if !strings.HasPrefix(info.sourceRef, "studio:") || strings.TrimSpace(strings.TrimPrefix(info.sourceRef, "studio:")) == "" ||
			(info.referenceKind != "face" && info.referenceKind != "character_art") {
			return info, http.StatusUnprocessableEntity, "invalid_argument", "expected a typed Studio character reference"
		}
	default:
		return info, http.StatusUnprocessableEntity, "invalid_argument", "unsupported photo purpose"
	}
	if info.sourceRef == "" || len(info.sourceRef) > 256 || strings.ContainsRune(info.sourceRef, '\x00') {
		return info, http.StatusUnprocessableEntity, "invalid_argument", "source_ref required (stable, at most 256 characters)"
	}
	if !manageSHA256Re.MatchString(info.sha256) {
		return info, http.StatusUnprocessableEntity, "invalid_argument", "sha256 must be 64 lowercase hex characters"
	}
	if info.fileSha != info.sha256 {
		return info, http.StatusUnprocessableEntity, "invalid_argument", "sha256 does not match uploaded file content"
	}
	if info.visualSummary == "" {
		return info, http.StatusUnprocessableEntity, "invalid_argument", "visual_summary required"
	}
	if utf8.RuneCountInString(info.visualSummary) > 2000 {
		return info, http.StatusUnprocessableEntity, "invalid_argument", "visual_summary must be 1..2000 characters"
	}
	return info, 0, "", ""
}

func (s *Server) handleImportPhotoVersionAPI(w http.ResponseWriter, r *http.Request, albumID string) {
	if r.Method != http.MethodPost {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	key, ok := requireIdempotencyKey(w, r)
	if !ok {
		return
	}
	ct := r.Header.Get("Content-Type")
	mediaType, params, err := mime.ParseMediaType(ct)
	if err != nil || !strings.EqualFold(mediaType, "multipart/form-data") || params["boundary"] == "" {
		sendCoreStyleError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", false, "", "multipart/form-data required")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxPhotoMultipartBytes+1))
	if err != nil {
		sendCoreStyleError(w, http.StatusBadRequest, "invalid_argument", false, "", "could not read upload")
		return
	}
	if int64(len(raw)) > maxPhotoMultipartBytes {
		sendCoreStyleError(w, http.StatusRequestEntityTooLarge, "payload_too_large", false, "", "upload too large")
		return
	}
	info, status, code, reason := inspectPhotoImportMultipart(raw, ct)
	if status != 0 {
		sendCoreStyleError(w, status, code, false, "", reason)
		return
	}
	auth, ok := s.authFromRequest(r)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	if !s.spaceHasAlbum(auth, albumID) {
		sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
		return
	}
	op, ok := s.beginPendingWrite(w, r, pendingSpec{
		Stage: pendingStagePhoto, Key: key, AlbumID: albumID,
		Purpose: info.purpose, ReferenceKind: info.referenceKind, SourceRef: info.sourceRef, SHA256: info.sha256,
		VisualSummary: info.visualSummary, Tags: info.tags, FileName: info.fileName,
	})
	if !ok {
		return
	}
	coreAlbum, _ := escapedID(albumID)
	s.proxyCoreJSONTracked(w, r, http.MethodPost, "/v2/albums/"+coreAlbum+"/photo-versions", raw, map[string]string{
		"Content-Type":    ct,
		"Idempotency-Key": key,
	}, 0, op)
}

func (s *Server) handleSearchPhotosAPI(w http.ResponseWriter, r *http.Request, albumID string) {
	if r.Method != http.MethodPost {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	if !requireJSONContentType(r) {
		sendCoreStyleError(w, http.StatusUnsupportedMediaType, "content_type_required", false, "", "application/json required")
		return
	}
	raw, ok, status, code, reason := readLimitedRequestBody(r, 128<<10)
	if !ok {
		sendCoreStyleError(w, status, code, false, "", reason)
		return
	}
	auth, ok := s.authFromRequest(r)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	if !s.spaceHasAlbum(auth, albumID) {
		sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
		return
	}
	coreAlbum, _ := escapedID(albumID)
	s.proxyCoreJSON(w, r, http.MethodPost, "/v2/albums/"+coreAlbum+"/photos/search", raw, map[string]string{
		"Content-Type": "application/json",
	}, 0)
}

func (s *Server) handlePreviewMediaAPI(w http.ResponseWriter, r *http.Request, albumID, versionID string) {
	if r.Method != http.MethodGet {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	auth, ok := s.authFromRequest(r)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	if !s.spaceHasAlbum(auth, albumID) {
		sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
		return
	}
	coreAlbum, _ := escapedID(albumID)
	coreVersion, _ := escapedID(versionID)
	status, respHeaders, raw, err := s.callCore(r, http.MethodGet, "/v2/albums/"+coreAlbum+"/photos/"+coreVersion+"/media", nil, nil, 0)
	if err != nil {
		s.logger.Warn("manage preview core request failed", "code", "core_management_unavailable")
		sendCoreStyleError(w, http.StatusBadGateway, "core_management_unavailable", true, "", "Core request failed")
		return
	}
	noStore(w)
	ct := respHeaders.Get("Content-Type")
	if ct == "" {
		if status == http.StatusOK {
			ct = "application/octet-stream"
		} else {
			ct = "application/json; charset=utf-8"
		}
	}
	w.Header().Set("Content-Type", ct)
	if v := respHeaders.Get("Content-Length"); v != "" && status == http.StatusOK {
		if n, err := strconv.Atoi(v); err == nil && n == len(raw) {
			w.Header().Set("Content-Length", v)
		}
	}
	if v := respHeaders.Get("X-Content-SHA256"); v != "" && status == http.StatusOK {
		w.Header().Set("X-Content-SHA256", v)
	}
	if status == http.StatusOK {
		w.Header().Set("Content-Disposition", "inline")
	}
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func (s *Server) handleAlbumEndpointAPI(w http.ResponseWriter, r *http.Request, characterID string) {
	switch r.Method {
	case http.MethodGet:
		s.handleReadAlbumAPI(w, r, characterID)
	case http.MethodPut:
		if strings.TrimSpace(r.Header.Get("If-Match")) != "" {
			s.handleUpdateAlbumPolicyAPI(w, r, characterID)
			return
		}
		if strings.TrimSpace(r.Header.Get("If-None-Match")) == "" && requireJSONContentType(r) {
			raw, ok, _, _, _ := readLimitedRequestBody(r, 256<<10)
			if ok {
				r.Body = io.NopCloser(bytes.NewReader(raw))
				var keys map[string]json.RawMessage
				if json.Unmarshal(raw, &keys) == nil {
					_, hasMode := keys["mode"]
					_, hasTimezone := keys["timezone"]
					_, hasGen := keys["generation"]
					_, hasSharing := keys["sharing"]
					_, hasConfirmBilling := keys["confirm_billing"]
					_, hasConfirmRisk := keys["confirm_risk"]
					isCreatePayload := hasMode && hasTimezone && !hasConfirmBilling && !hasConfirmRisk
					if !isCreatePayload && (hasGen || hasSharing || hasConfirmBilling || hasConfirmRisk) {
						sendCoreStyleError(w, http.StatusPreconditionRequired, "precondition_required", false, "If-Match", "ETag revision is required for album policy update")
						return
					}
				}
			}
		}
		s.handleCreateAlbumAPI(w, r, characterID)
	default:
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
	}
}

func (s *Server) handleReadAlbumAPI(w http.ResponseWriter, r *http.Request, characterID string) {
	auth, ok := s.authFromRequest(r)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	if !s.spaceHasCharacter(auth, characterID) {
		sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
		return
	}
	coreCharacter, _ := escapedID(characterID)
	corePath := "/v2/characters/" + coreCharacter + "/album"
	if rawDay := strings.TrimSpace(r.URL.Query().Get("day")); rawDay != "" {
		if _, err := time.Parse("2006-01-02", rawDay); err != nil {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "day", "must be YYYY-MM-DD")
			return
		}
		corePath += "?day=" + url.QueryEscape(rawDay)
	}
	s.proxyCoreJSON(w, r, http.MethodGet, corePath, nil, nil, 0)
}

type manageAlbumGenerationPatch struct {
	AgentEnabled       *bool   `json:"agent_enabled,omitempty"`
	Preset             *string `json:"preset,omitempty"`
	MaxDailyCount      *int    `json:"max_daily_count,omitempty"`
	MinIntervalMinutes *int    `json:"min_interval_minutes,omitempty"`
	MaxDailyUnits      *int    `json:"max_daily_units,omitempty"`
	ProviderProfileID  *string `json:"provider_profile_id,omitempty"`
	Consent            any     `json:"consent,omitempty"`
}

func effectiveGenPreset(name string) (count, interval, units int, ok bool) {
	switch strings.TrimSpace(name) {
	case "conservative":
		return 2, 120, 10000, true
	case "standard":
		return 5, 60, 20000, true
	case "frequent":
		return 10, 30, 40000, true
	default:
		return 0, 0, 0, false
	}
}

func (s *Server) handleUpdateAlbumPolicyAPI(w http.ResponseWriter, r *http.Request, characterID string) {
	key, ok := requireIdempotencyKey(w, r)
	if !ok {
		return
	}
	ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
	if ifMatch == "" {
		sendCoreStyleError(w, http.StatusPreconditionRequired, "precondition_required", false, "If-Match", "ETag revision is required for album policy update")
		return
	}
	if !requireJSONContentType(r) {
		sendCoreStyleError(w, http.StatusUnsupportedMediaType, "content_type_required", false, "", "application/json required")
		return
	}
	raw, ok, status, code, reason := readLimitedRequestBody(r, 256<<10)
	if !ok {
		sendCoreStyleError(w, status, code, false, "", reason)
		return
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope == nil {
		sendCoreStyleError(w, http.StatusBadRequest, "invalid_argument", false, "", "invalid JSON body")
		return
	}
	var confirmBilling, confirmRisk bool
	if v, exists := envelope["confirm_billing"]; exists {
		if err := json.Unmarshal(v, &confirmBilling); err != nil {
			sendCoreStyleError(w, http.StatusBadRequest, "invalid_argument", false, "confirm_billing", "must be boolean")
			return
		}
		delete(envelope, "confirm_billing")
	}
	if v, exists := envelope["confirm_risk"]; exists {
		if err := json.Unmarshal(v, &confirmRisk); err != nil {
			sendCoreStyleError(w, http.StatusBadRequest, "invalid_argument", false, "confirm_risk", "must be boolean")
			return
		}
		delete(envelope, "confirm_risk")
	}
	confirmed := confirmBilling || confirmRisk

	auth, ok := s.authFromRequest(r)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	if !s.spaceHasCharacter(auth, characterID) {
		sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
		return
	}
	coreCharacter, _ := escapedID(characterID)

	if genRaw, hasGen := envelope["generation"]; hasGen && len(bytes.TrimSpace(genRaw)) > 0 && string(bytes.TrimSpace(genRaw)) != "null" {
		var genPatch manageAlbumGenerationPatch
		if err := json.Unmarshal(genRaw, &genPatch); err != nil {
			sendCoreStyleError(w, http.StatusBadRequest, "invalid_argument", false, "generation", "invalid generation policy")
			return
		}
		// Fetch current policy from Core R04 to compare enable/raise transitions.
		curStatus, _, curRaw, curErr := s.callCore(r, http.MethodGet, "/v2/characters/"+coreCharacter+"/album", nil, nil, 0)
		if curErr != nil || curStatus != http.StatusOK {
			sendCoreStyleError(w, http.StatusBadGateway, "core_management_unavailable", true, "", "failed to read current album policy")
			return
		}
		var curResp struct {
			Data *struct {
				Configured *struct {
					Generation *struct {
						AgentEnabled       bool   `json:"agent_enabled"`
						Preset             string `json:"preset"`
						MaxDailyCount      int    `json:"max_daily_count"`
						MinIntervalMinutes int    `json:"min_interval_minutes"`
						MaxDailyUnits      int    `json:"max_daily_units"`
						ProviderProfileID  string `json:"provider_profile_id"`
					} `json:"generation"`
				} `json:"configured"`
			} `json:"data"`
		}
		if err := json.Unmarshal(curRaw, &curResp); err != nil || curResp.Data == nil || curResp.Data.Configured == nil || curResp.Data.Configured.Generation == nil {
			sendCoreStyleError(w, http.StatusBadGateway, "core_management_unavailable", true, "", "invalid current album policy response")
			return
		}
		curGen := curResp.Data.Configured.Generation

		enabling := genPatch.AgentEnabled != nil && *genPatch.AgentEnabled && !curGen.AgentEnabled
		if enabling || (genPatch.AgentEnabled != nil && *genPatch.AgentEnabled) {
			keyConfigured, _, _, kerr := s.arkAPIKeyStatus()
			if kerr != nil {
				sendCoreStyleError(w, http.StatusServiceUnavailable, "settings_unavailable", true, "", "settings file could not be read")
				return
			}
			if !keyConfigured {
				sendCoreStyleError(w, http.StatusUnprocessableEntity, "api_key_required", false, "generation.agent_enabled", "ARK API key must be configured before enabling auto-replenishment")
				return
			}
		}

		nextCount := curGen.MaxDailyCount
		nextInterval := curGen.MinIntervalMinutes
		nextUnits := curGen.MaxDailyUnits
		if genPatch.Preset != nil {
			if pc, pi, pu, okPreset := effectiveGenPreset(*genPatch.Preset); okPreset {
				nextCount, nextInterval, nextUnits = pc, pi, pu
			}
		}
		if genPatch.MaxDailyCount != nil {
			nextCount = *genPatch.MaxDailyCount
		}
		if genPatch.MinIntervalMinutes != nil {
			nextInterval = *genPatch.MinIntervalMinutes
		}
		if genPatch.MaxDailyUnits != nil {
			nextUnits = *genPatch.MaxDailyUnits
		}
		raisingLimits := nextCount > curGen.MaxDailyCount ||
			nextUnits > curGen.MaxDailyUnits ||
			(nextInterval > 0 && curGen.MinIntervalMinutes > 0 && nextInterval < curGen.MinIntervalMinutes)
		if (enabling || raisingLimits) && !confirmed {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "confirmation_required", false, "confirm_billing", "explicit confirmation is required to enable auto-replenishment or raise daily limits")
			return
		}
		if confirmed && genPatch.AgentEnabled != nil && *genPatch.AgentEnabled {
			var genObj map[string]any
			if err := json.Unmarshal(genRaw, &genObj); err == nil && genObj != nil {
				changed := false
				if genPatch.ProviderProfileID == nil || strings.TrimSpace(*genPatch.ProviderProfileID) == "" {
					if strings.TrimSpace(curGen.ProviderProfileID) == "" {
						genObj["provider_profile_id"] = config.DefaultV2GenerationProfileID
						changed = true
					}
				}
				if genPatch.Consent == nil {
					genObj["consent"] = map[string]any{
						"accepted":        true,
						"notice_version":  "v1.2-console-billing",
						"reference_scope": "all",
					}
					changed = true
				}
				if changed {
					if patchedRaw, merr := json.Marshal(genObj); merr == nil {
						envelope["generation"] = patchedRaw
					}
				}
			}
		}
	}

	// R03 replaces both policies. Expand a sharing-only edit from R04 without
	// asking for new billing consent or changing the current generation policy.
	if rawSharing, ok := envelope["sharing"]; ok && len(envelope) == 1 {
		var patch map[string]json.RawMessage
		if json.Unmarshal(rawSharing, &patch) != nil || patch == nil {
			sendCoreStyleError(w, http.StatusBadRequest, "invalid_argument", false, "sharing", "expected object")
			return
		}
		status, _, current, err := s.callCore(r, http.MethodGet, "/v2/characters/"+coreCharacter+"/album", nil, nil, 0)
		var view struct {
			Data struct {
				Configured struct {
					Sharing    map[string]json.RawMessage
					Generation map[string]json.RawMessage
				}
			}
		}
		if err != nil || status != http.StatusOK || json.Unmarshal(current, &view) != nil ||
			view.Data.Configured.Sharing == nil || view.Data.Configured.Generation == nil {
			sendCoreStyleError(w, http.StatusBadGateway, "core_management_unavailable", true, "", "failed to read album policy")
			return
		}
		cfg := view.Data.Configured
		for k, v := range patch {
			cfg.Sharing[k] = v
		}
		delete(cfg.Generation, "consent") // A stored notice is not a new acceptance.
		envelope["sharing"], _ = json.Marshal(cfg.Sharing)
		envelope["generation"], _ = json.Marshal(cfg.Generation)
	}

	forwardBody, err := json.Marshal(envelope)
	if err != nil {
		sendCoreStyleError(w, http.StatusBadRequest, "invalid_argument", false, "", "invalid JSON body")
		return
	}
	s.proxyCoreJSON(w, r, http.MethodPut, "/v2/characters/"+coreCharacter+"/album", forwardBody, map[string]string{
		"Content-Type":    "application/json",
		"Idempotency-Key": key,
		"If-Match":        ifMatch,
	}, 0)
}

func (s *Server) handleDeletePhotoAPI(w http.ResponseWriter, r *http.Request, albumID, versionID string) {
	if r.Method != http.MethodDelete {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	key, ok := requireIdempotencyKey(w, r)
	if !ok {
		return
	}
	ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
	if ifMatch == "" {
		sendCoreStyleError(w, http.StatusPreconditionRequired, "precondition_required", false, "If-Match", "ETag revision is required for photo deletion")
		return
	}
	auth, ok := s.authFromRequest(r)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	if !s.spaceHasAlbum(auth, albumID) {
		sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
		return
	}
	coreAlbum, _ := escapedID(albumID)
	coreVersion, _ := escapedID(versionID)
	s.proxyCoreJSON(w, r, http.MethodDelete, "/v2/albums/"+coreAlbum+"/photos/"+coreVersion, nil, map[string]string{
		"Idempotency-Key": key,
		"If-Match":        ifMatch,
	}, 0)
}

func (s *Server) handleManageWorkflowAPI(w http.ResponseWriter, r *http.Request) bool {
	rest := strings.TrimPrefix(r.URL.Path, "/manage/api/")
	switch {
	case rest == "character-packs/preview":
		s.handlePreviewCharacterPackAPI(w, r)
		return true
	case rest == "character-packs/import":
		s.handleImportCharacterPackAPI(w, r)
		return true
	case strings.HasPrefix(rest, "character-packs/previews/"):
		parts := strings.Split(strings.TrimPrefix(rest, "character-packs/previews/"), "/")
		if len(parts) == 1 && parts[0] != "" {
			s.handleDeleteCharacterPackPreviewAPI(w, r, parts[0])
			return true
		}
		if len(parts) == 3 && parts[1] == "photos" {
			s.handlePackPhoto(w, r, parts[0], parts[2])
			return true
		}
		if len(parts) == 2 && parts[0] != "" && parts[1] == "cover" {
			s.handlePreviewCharacterPackCoverAPI(w, r, parts[0])
			return true
		}
		sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
		return true
	case rest == "recycle-bin" || strings.HasPrefix(rest, "recycle-bin/"):
		s.handleRecycle(w, r, strings.Split(rest, "/"))
		return true
	case rest == "characters":
		s.handleCreateCharacterAPI(w, r)
		return true
	case strings.HasPrefix(rest, "characters/"):
		parts := strings.Split(strings.TrimPrefix(rest, "characters/"), "/")
		if len(parts) == 1 {
			id, ok := validManageID(parts[0])
			if !ok {
				sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
				return true
			}
			if r.Method == http.MethodPatch || r.Method == http.MethodDelete {
				s.lifecycleWrite(w, r, "/v2/characters/"+id)
			} else {
				s.handleReadCharacterAPI(w, r, id)
			}
			return true
		}
		if len(parts) == 2 && parts[1] == "album" {
			id, ok := validManageID(parts[0])
			if !ok {
				sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
				return true
			}
			s.handleAlbumEndpointAPI(w, r, id)
			return true
		}
	case strings.HasPrefix(rest, "albums/"):
		parts := strings.Split(strings.TrimPrefix(rest, "albums/"), "/")
		if len(parts) == 2 && parts[1] == "character-pack" {
			id, ok := validManageID(parts[0])
			if !ok {
				sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
				return true
			}
			s.handleExportCharacterPackAPI(w, r, id)
			return true
		}
		if len(parts) == 2 && parts[1] == "photo-versions" {
			id, ok := validManageID(parts[0])
			if !ok {
				sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
				return true
			}
			s.handleImportPhotoVersionAPI(w, r, id)
			return true
		}
		if len(parts) == 3 && parts[1] == "photos" && parts[2] == "search" {
			id, ok := validManageID(parts[0])
			if !ok {
				sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
				return true
			}
			s.handleSearchPhotosAPI(w, r, id)
			return true
		}
		if len(parts) == 3 && parts[1] == "photos" && parts[2] != "search" {
			albumID, okAlbum := validManageID(parts[0])
			versionID, okVersion := validManageID(parts[2])
			if !okAlbum || !okVersion {
				sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
				return true
			}
			s.handleDeletePhotoAPI(w, r, albumID, versionID)
			return true
		}
		if len(parts) == 4 && parts[1] == "photos" && parts[3] == "media" {
			albumID, okAlbum := validManageID(parts[0])
			versionID, okVersion := validManageID(parts[2])
			if !okAlbum || !okVersion {
				sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
				return true
			}
			s.handlePreviewMediaAPI(w, r, albumID, versionID)
			return true
		}
	}
	return false
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
