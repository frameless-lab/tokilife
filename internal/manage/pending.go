package manage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/frameless-lab/tokilife/internal/media"
)

const (
	pendingStageCharacter = "character"
	pendingStageAlbum     = "album"
	pendingStagePhoto     = "photo"

	pendingStoreVersion = 1
	pendingStoreFile    = "manage_pending.local.json"
)

// pendingOperation is the server-side record for one logical write whose
// result may not have reached the browser yet. It is scoped to the
// installation-fixed instance, Core origin and space, and contains only the
// original request content needed to retry with the same Idempotency-Key. It
// never contains manager/host credentials, entry tickets or photo bytes.
type pendingOperation struct {
	ID            string    `json:"id"`
	Stage         string    `json:"stage"`
	Key           string    `json:"key"`
	CharacterID   string    `json:"character_id,omitempty"`
	AlbumID       string    `json:"album_id,omitempty"`
	Body          string    `json:"body,omitempty"`
	Purpose       string    `json:"purpose,omitempty"`
	ReferenceKind string    `json:"reference_kind,omitempty"`
	SourceRef     string    `json:"source_ref,omitempty"`
	SHA256        string    `json:"sha256,omitempty"`
	VisualSummary string    `json:"visual_summary,omitempty"`
	Tags          []string  `json:"tags,omitempty"`
	FileName      string    `json:"file_name,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`

	ResultKnown       bool   `json:"result_known"`
	ResultCharacterID string `json:"result_character_id,omitempty"`
	ResultAlbumID     string `json:"result_album_id,omitempty"`
	ResultPhotoID     string `json:"result_photo_id,omitempty"`
	ResultVersionID   string `json:"result_version_id,omitempty"`
}

type pendingSpec struct {
	Stage         string
	Key           string
	CharacterID   string
	AlbumID       string
	Body          string
	Purpose       string
	ReferenceKind string
	SourceRef     string
	SHA256        string
	VisualSummary string
	Tags          []string
	FileName      string
}

func (op pendingOperation) matchesSpec(spec pendingSpec) bool {
	if op.Stage != spec.Stage || op.Key != spec.Key {
		return false
	}
	switch op.Stage {
	case pendingStageCharacter:
		return op.Body == spec.Body
	case pendingStageAlbum:
		return op.CharacterID == spec.CharacterID && op.Body == spec.Body
	case pendingStagePhoto:
		return op.AlbumID == spec.AlbumID &&
			op.Purpose == spec.Purpose &&
			op.ReferenceKind == spec.ReferenceKind &&
			op.SourceRef == spec.SourceRef &&
			op.SHA256 == spec.SHA256 &&
			op.VisualSummary == spec.VisualSummary && slices.Equal(op.Tags, spec.Tags)
	default:
		return false
	}
}

func (op pendingOperation) view() map[string]any {
	out := map[string]any{
		"id":              op.ID,
		"stage":           op.Stage,
		"idempotency_key": op.Key,
		"result_known":    op.ResultKnown,
		"created_at":      op.CreatedAt.UTC().Format(time.RFC3339),
		"updated_at":      op.UpdatedAt.UTC().Format(time.RFC3339),
	}
	switch op.Stage {
	case pendingStageCharacter:
		if op.Body != "" {
			out["body"] = op.Body
		}
	case pendingStageAlbum:
		out["character_id"] = op.CharacterID
		if op.Body != "" {
			out["body"] = op.Body
		}
	case pendingStagePhoto:
		out["album_id"] = op.AlbumID
		out["purpose"] = op.Purpose
		if op.ReferenceKind != "" {
			out["reference_kind"] = op.ReferenceKind
		}
		out["source_ref"] = op.SourceRef
		out["sha256"] = op.SHA256
		out["visual_summary"] = op.VisualSummary
		if len(op.Tags) > 0 {
			out["tags"] = op.Tags
		}
		if op.FileName != "" {
			out["file_name"] = op.FileName
		}
	}
	if result := op.resultView(); len(result) > 0 {
		out["result"] = result
	}
	return out
}

func (op pendingOperation) resultView() map[string]any {
	out := map[string]any{}
	if op.ResultCharacterID != "" {
		out["character_id"] = op.ResultCharacterID
	}
	if op.ResultAlbumID != "" {
		out["album_id"] = op.ResultAlbumID
	}
	if op.ResultPhotoID != "" {
		out["photo_id"] = op.ResultPhotoID
	}
	if op.ResultVersionID != "" {
		out["version_id"] = op.ResultVersionID
	}
	return out
}

type pendingStore struct {
	mu   sync.Mutex
	path string
}

type pendingDiskRecord struct {
	InstanceID  string           `json:"instance_id"`
	CoreBaseURL string           `json:"core_base_url"`
	SpaceID     string           `json:"space_id"`
	Operation   pendingOperation `json:"operation"`
}

type pendingDiskFile struct {
	Version int                 `json:"version"`
	Records []pendingDiskRecord `json:"records"`
}

func pendingStorePath(cfg Config) string {
	return filepath.Join(filepath.Dir(cfg.InstallationsFile), pendingStoreFile)
}

func newPendingStore(path string) *pendingStore {
	return &pendingStore{path: path}
}

func pendingScope(auth sessionAuth) string {
	return pendingScopeKey(auth.snap.instanceID, auth.snap.coreBaseURL, auth.snap.spaceID)
}

func pendingScopeKey(instanceID, coreBaseURL, spaceID string) string {
	return instanceID + "\x00" + coreBaseURL + "\x00" + spaceID
}

func newPendingID() (string, error) {
	raw, err := randomToken(18)
	if err != nil {
		return "", err
	}
	return "op_" + raw, nil
}

// readLocked loads the durable pending records. A missing file is an empty
// store; a malformed or unreadable file is an error so callers fail closed
// instead of treating an unconfirmed operation as absent.
func (s *pendingStore) readLocked() (map[string]*pendingOperation, error) {
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]*pendingOperation), nil
	}
	if err != nil {
		return nil, err
	}
	var file pendingDiskFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		return nil, fmt.Errorf("decode pending store: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("pending store has trailing content")
	}
	if file.Version != pendingStoreVersion {
		return nil, fmt.Errorf("unsupported pending store version %d", file.Version)
	}
	ops := make(map[string]*pendingOperation, len(file.Records))
	for _, rec := range file.Records {
		if rec.InstanceID == "" || rec.CoreBaseURL == "" || rec.SpaceID == "" {
			return nil, errors.New("pending store record has empty scope")
		}
		if rec.Operation.ID == "" || rec.Operation.Key == "" || rec.Operation.Stage == "" {
			return nil, errors.New("pending store record is incomplete")
		}
		scope := pendingScopeKey(rec.InstanceID, rec.CoreBaseURL, rec.SpaceID)
		if _, dup := ops[scope]; dup {
			return nil, errors.New("pending store has duplicate scope")
		}
		op := rec.Operation
		ops[scope] = &op
	}
	return ops, nil
}

// writeLocked atomically replaces the durable pending file. Callers hold s.mu.
func (s *pendingStore) writeLocked(ops map[string]*pendingOperation) error {
	records := make([]pendingDiskRecord, 0, len(ops))
	for scope, op := range ops {
		parts := strings.Split(scope, "\x00")
		if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			return errors.New("invalid pending scope")
		}
		records = append(records, pendingDiskRecord{
			InstanceID: parts[0], CoreBaseURL: parts[1], SpaceID: parts[2], Operation: *op,
		})
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].InstanceID != records[j].InstanceID {
			return records[i].InstanceID < records[j].InstanceID
		}
		if records[i].CoreBaseURL != records[j].CoreBaseURL {
			return records[i].CoreBaseURL < records[j].CoreBaseURL
		}
		return records[i].SpaceID < records[j].SpaceID
	})
	raw, err := json.MarshalIndent(pendingDiskFile{Version: pendingStoreVersion, Records: records}, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".manage-pending-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := media.RenameAtomicWithRetry(tmpPath, s.path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// begin returns the existing pending record for a same-key/same-content retry,
// or durably records a new pending write before its Core request is attempted.
// A different key is rejected while an unresolved operation exists; a completed
// operation whose result Core already returned does not block a new operation.
func (s *pendingStore) begin(scope string, spec pendingSpec, now time.Time) (pendingOperation, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ops, err := s.readLocked()
	if err != nil {
		return pendingOperation{}, "", err
	}
	if existing := ops[scope]; existing != nil {
		if existing.matchesSpec(spec) {
			existing.UpdatedAt = now
			if err := s.writeLocked(ops); err != nil {
				return pendingOperation{}, "", err
			}
			return *existing, "", nil
		}
		if existing.Key == spec.Key {
			return pendingOperation{}, "key_conflict", nil
		}
		if !existing.ResultKnown {
			return pendingOperation{}, "pending_operation_exists", nil
		}
		delete(ops, scope)
	}
	id, err := newPendingID()
	if err != nil {
		return pendingOperation{}, "", err
	}
	op := &pendingOperation{
		ID:            id,
		Stage:         spec.Stage,
		Key:           spec.Key,
		CharacterID:   spec.CharacterID,
		AlbumID:       spec.AlbumID,
		Body:          spec.Body,
		Purpose:       spec.Purpose,
		ReferenceKind: spec.ReferenceKind,
		SourceRef:     spec.SourceRef,
		SHA256:        spec.SHA256,
		VisualSummary: spec.VisualSummary,
		Tags:          spec.Tags,
		FileName:      spec.FileName,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	ops[scope] = op
	if err := s.writeLocked(ops); err != nil {
		return pendingOperation{}, "", err
	}
	return *op, "", nil
}

func (s *pendingStore) current(scope string) (pendingOperation, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ops, err := s.readLocked()
	if err != nil {
		return pendingOperation{}, false, err
	}
	op := ops[scope]
	if op == nil {
		return pendingOperation{}, false, nil
	}
	return *op, true, nil
}

func (op pendingOperation) hasTrustedResult() bool {
	if !op.ResultKnown {
		return false
	}
	switch op.Stage {
	case pendingStageCharacter:
		return op.ResultCharacterID != ""
	case pendingStageAlbum:
		return op.ResultAlbumID != ""
	case pendingStagePhoto:
		return op.ResultPhotoID != "" && op.ResultVersionID != ""
	default:
		return false
	}
}

func (s *pendingStore) ack(scope, id, key string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ops, err := s.readLocked()
	if err != nil {
		return false, err
	}
	op := ops[scope]
	if op == nil {
		return false, nil
	}
	if id != "" && op.ID != id {
		return false, nil
	}
	if key != "" && op.Key != key {
		return false, nil
	}
	if id == "" && key == "" {
		return false, nil
	}
	// A generic acknowledgement only clears an operation after the server has
	// durably recorded a trusted Core result for that stage. An unknown outcome
	// must stay pending and be recovered with the original key/request (or the
	// explicit R03 readback path), never silently discarded by a client ack.
	if !op.hasTrustedResult() {
		return false, nil
	}
	delete(ops, scope)
	if err := s.writeLocked(ops); err != nil {
		return false, err
	}
	return true, nil
}

func pendingDefinitiveReject(status int) bool {
	if status < 400 || status >= 500 {
		return false
	}
	return status != http.StatusRequestTimeout && status != http.StatusTooManyRequests
}

func (s *pendingStore) recordCoreResponse(scope string, op pendingOperation, status int, raw []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ops, err := s.readLocked()
	if err != nil {
		return err
	}
	cur := ops[scope]
	if cur == nil || cur.ID != op.ID || cur.Key != op.Key {
		return nil
	}
	if status >= 200 && status < 300 {
		var env struct {
			Data struct {
				CharacterID string `json:"character_id"`
				AlbumID     string `json:"album_id"`
				PhotoID     string `json:"photo_id"`
				VersionID   string `json:"version_id"`
			} `json:"data"`
		}
		// Only one complete, decodable Core response carrying every identifier
		// required by this stage may update the pending record. A partial or
		// malformed response leaves the existing record (including any earlier
		// trusted result), key and request untouched.
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil
		}
		updated := *cur
		switch cur.Stage {
		case pendingStageCharacter:
			if env.Data.CharacterID == "" {
				return nil
			}
			updated.ResultCharacterID = env.Data.CharacterID
		case pendingStageAlbum:
			if env.Data.AlbumID == "" {
				return nil
			}
			updated.ResultAlbumID = env.Data.AlbumID
		case pendingStagePhoto:
			if env.Data.PhotoID == "" || env.Data.VersionID == "" {
				return nil
			}
			updated.ResultPhotoID = env.Data.PhotoID
			updated.ResultVersionID = env.Data.VersionID
		default:
			return nil
		}
		updated.ResultKnown = true
		updated.UpdatedAt = time.Now()
		ops[scope] = &updated
		return s.writeLocked(ops)
	}
	if pendingDefinitiveReject(status) {
		delete(ops, scope)
		return s.writeLocked(ops)
	}
	return nil
}

// resolveAlbumReadback explicitly resolves an album-creation pending record
// only when R01 readback for the exact target character_id proves the album
// already exists. Character creation and photo import cannot be resolved from
// a same-name row or a similar photo entry; those require the original request.
func (s *pendingStore) resolveAlbumReadback(scope, characterID, albumID string) (bool, error) {
	if characterID == "" || albumID == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ops, err := s.readLocked()
	if err != nil {
		return false, err
	}
	op := ops[scope]
	if op == nil || op.Stage != pendingStageAlbum || op.CharacterID != characterID {
		return false, nil
	}
	delete(ops, scope)
	if err := s.writeLocked(ops); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Server) authFromRequest(r *http.Request) (sessionAuth, bool) {
	auth, ok := r.Context().Value(sessionContextKey{}).(sessionAuth)
	return auth, ok
}

func (s *Server) pendingViewFor(auth sessionAuth) (any, error) {
	op, ok, err := s.pending.current(pendingScope(auth))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return op.view(), nil
}

func (s *Server) beginPendingWrite(w http.ResponseWriter, r *http.Request, spec pendingSpec) (pendingOperation, bool) {
	auth, ok := s.authFromRequest(r)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return pendingOperation{}, false
	}
	op, code, err := s.pending.begin(pendingScope(auth), spec, s.now())
	if err != nil {
		s.logger.Warn("manage pending record save failed", "code", "pending_store_unavailable")
		sendCoreStyleError(w, http.StatusServiceUnavailable, "pending_store_unavailable", true, "", "pending state could not be saved; retry the same request")
		return pendingOperation{}, false
	}
	if code == "key_conflict" {
		sendCoreStyleError(w, http.StatusConflict, "key_conflict", false, "Idempotency-Key", "same key with different request")
		return pendingOperation{}, false
	}
	if code == "pending_operation_exists" {
		sendCoreStyleError(w, http.StatusConflict, "pending_operation_exists", true, "", "resolve the pending operation before starting a new one")
		return pendingOperation{}, false
	}
	return op, true
}

func (s *Server) recordPendingCoreResponse(r *http.Request, op pendingOperation, status int, raw []byte) error {
	auth, ok := s.authFromRequest(r)
	if !ok {
		return nil
	}
	return s.pending.recordCoreResponse(pendingScope(auth), op, status, raw)
}

func (s *Server) handlePendingAckAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	auth, ok := s.authFromRequest(r)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	var body struct {
		PendingID      string `json:"pending_id"`
		IdempotencyKey string `json:"idempotency_key"`
	}
	if _, ok := decodeStrictJSONBody(w, r, &body, 8<<10); !ok {
		return
	}
	body.PendingID = strings.TrimSpace(body.PendingID)
	body.IdempotencyKey = strings.TrimSpace(body.IdempotencyKey)
	if body.PendingID == "" && body.IdempotencyKey == "" {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "", "pending_id or idempotency_key required")
		return
	}
	if len(body.PendingID) > 200 || len(body.IdempotencyKey) > 200 {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "", "pending identifier too long")
		return
	}
	cleared, err := s.pending.ack(pendingScope(auth), body.PendingID, body.IdempotencyKey)
	if err != nil {
		s.logger.Warn("manage pending record acknowledge failed", "code", "pending_store_unavailable")
		sendCoreStyleError(w, http.StatusServiceUnavailable, "pending_store_unavailable", true, "", "pending state could not be acknowledged; retry")
		return
	}
	sendJSON(w, http.StatusOK, map[string]any{"ok": true, "cleared": cleared})
}

func (s *Server) proxyCoreJSONTracked(w http.ResponseWriter, r *http.Request, method, corePath string, body []byte, headers map[string]string, timeout time.Duration, op pendingOperation) {
	status, respHeaders, raw, err := s.callCore(r, method, corePath, body, headers, timeout)
	if err != nil {
		s.logger.Warn("manage workflow core request failed", "code", "core_management_unavailable")
		sendCoreStyleError(w, http.StatusBadGateway, "core_management_unavailable", true, "", "Core request failed; retry the same operation")
		return
	}
	if err := s.recordPendingCoreResponse(r, op, status, raw); err != nil {
		s.logger.Warn("manage pending record update failed", "code", "pending_store_unavailable")
		sendCoreStyleError(w, http.StatusServiceUnavailable, "pending_store_unavailable", true, "", "pending state could not be recorded; retry the same operation")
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

func (s *Server) spaceHasCharacter(auth sessionAuth, characterID string) bool {
	if characterID == "" {
		return false
	}
	for _, item := range auth.core.chars {
		space, _ := item["space_id"].(string)
		id, _ := item["character_id"].(string)
		if space == s.spaceID && id == characterID {
			return true
		}
	}
	return false
}

func (s *Server) spaceHasAlbum(auth sessionAuth, albumID string) bool {
	if albumID == "" {
		return false
	}
	for _, item := range auth.core.chars {
		space, _ := item["space_id"].(string)
		id, _ := item["album_id"].(string)
		if space == s.spaceID && id == albumID {
			return true
		}
	}
	return false
}
