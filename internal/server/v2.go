package server

// V1.2 slice 1: six V2 routes (R01–R06) on top of the seven-table store.
// Identity rules follow the frozen contract:
//   - space managers prove control with explicitly configured v2_managers
//     credentials bound to concrete space_id values; v1 owner credentials are
//     recognized only to be refused for V2 management;
//   - host adapters prove the host instance + stable account with dedicated
//     configured host tokens (v2_hosts section);
//   - binding proofs live in memory only (digest form), bind intent and link
//     target space, and die on restart.
// No login service, no extra routes beyond the whitelist, no v1 changes.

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
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/v2store"
)

const bindingProofTTL = 10 * time.Minute

// Hard ceilings for the configurable daily sharing window keep an accidental
// or looping caller from turning sharing into an unbounded stream.
const (
	sharingDailyLimitMax     = 100
	sharingDailyWindowMinMax = 1440
)

// V2Service wires the store, explicit manager/host credentials and the
// in-memory proof table.
type V2Service struct {
	store       *v2store.Store
	hostAuth    *config.HostAuth
	managerAuth *config.ManagerAuth
	auth        *config.OwnerAuth // v1 owner auth, recognized but not promoted
	ready       *atomic.Bool
	dataDir     string
	logger      *slog.Logger

	mu         sync.Mutex
	proofs     map[string]*bindingProof // digest -> proof metadata; plaintext never stored
	proofTTLMs int64

	// importHooks are test-only injection points for deterministic failure
	// recovery scenarios. Production code leaves them nil.
	importHooks v2ImportHooks

	// Slice 3 delivery timing knobs. Defaults follow the frozen single-image
	// lease and recent same-session resend rules; tests override these fields
	// directly (same package) and production uses the defaults.
	leaseTTLMs     int64
	resendWindowMs int64
	maxResends     int
	nowMsFn        func() int64

	// Slice 4 generation execution: outbound channels, lease/poll knobs,
	// background wake/stop plumbing and deterministic test hooks.
	genMu          sync.RWMutex
	genChannels    map[string]GenerationChannel
	genSettings    *config.LocalSettingsStore
	genConfig      generationConfig
	genWorkerID    string
	genWake        chan struct{}
	genStop        chan struct{}
	genDone        chan struct{}
	genLifecycleMu sync.Mutex
	genStarted     bool
	genStopped     bool
	genCtx         context.Context
	genCancel      context.CancelFunc
	genDrainCtx    context.Context
	genDrainCancel context.CancelFunc
	genLoopEnded   atomic.Bool
	genManual      atomic.Bool
	genHooks       generationHooks

	// genRecoverCursor tracks the bounded keyset position of late local
	// original recovery across ticks. It is instance-private and intentionally
	// resets on restart; no database column is added.
	genRecoverCursorMu   sync.Mutex
	genRecoverCursorMs   int64
	genRecoverCursorTask string

	// projCursorKey signs R09 character_pack projection cursors (HMAC-SHA256).
	projCursorKeyOnce sync.Once
	projCursorKey     []byte
}

type bindingProof struct {
	digest        string
	bindingID     string
	hostID        string
	subjectDigest string
	intent        string // "isolated" | "link"
	targetSpaceID string // required for link, empty for isolated
	expiresMs     int64
	consumed      bool
}

// newV2Service constructs the V2 service. Space managers authenticate with
// explicitly configured v2_managers credentials; v1 owner credentials are held
// only to recognize and reject them for V2 management.
func newV2Service(store *v2store.Store, auth *config.OwnerAuth, managerAuth *config.ManagerAuth, hostAuth *config.HostAuth, ready *atomic.Bool, dataDirArgs ...string) *V2Service {
	dataDir := ""
	if len(dataDirArgs) > 0 {
		dataDir = dataDirArgs[0]
	}
	genCtx, genCancel := context.WithCancel(context.Background())
	genDrainCtx, genDrainCancel := context.WithCancel(context.Background())
	return &V2Service{
		store:          store,
		hostAuth:       hostAuth,
		managerAuth:    managerAuth,
		auth:           auth,
		ready:          ready,
		dataDir:        dataDir,
		proofs:         make(map[string]*bindingProof),
		proofTTLMs:     bindingProofTTL.Milliseconds(),
		leaseTTLMs:     (5 * time.Minute).Milliseconds(),
		resendWindowMs: (30 * time.Minute).Milliseconds(),
		maxResends:     2,
		nowMsFn:        v2store.NowMs,
		genChannels:    map[string]GenerationChannel{},
		genConfig:      defaultGenerationConfig(),
		genWorkerID:    v2store.NewID("worker"),
		genWake:        make(chan struct{}, 1),
		genStop:        make(chan struct{}),
		genDone:        make(chan struct{}),
		genCtx:         genCtx,
		genCancel:      genCancel,
		genDrainCtx:    genDrainCtx,
		genDrainCancel: genDrainCancel,
	}
}

func (v *V2Service) nowMs() int64 {
	v.genMu.RLock()
	fn := v.nowMsFn
	v.genMu.RUnlock()
	if fn != nil {
		return fn()
	}
	return v2store.NowMs()
}

func (v *V2Service) setNowMsFn(fn func() int64) {
	v.genMu.Lock()
	v.nowMsFn = fn
	v.genMu.Unlock()
}

func (v *V2Service) setGenChannel(name string, ch GenerationChannel) {
	v.genMu.Lock()
	if v.genChannels == nil {
		v.genChannels = map[string]GenerationChannel{}
	}
	v.genChannels[name] = ch
	v.genMu.Unlock()
}

func (v *V2Service) deleteGenChannel(name string) {
	v.genMu.Lock()
	delete(v.genChannels, name)
	v.genMu.Unlock()
}

func (v *V2Service) getGenChannel(name string) GenerationChannel {
	v.genMu.RLock()
	ch := v.genChannels[name]
	v.genMu.RUnlock()
	return ch
}

func (v *V2Service) snapshotGenChannels() map[string]GenerationChannel {
	v.genMu.RLock()
	out := make(map[string]GenerationChannel, len(v.genChannels))
	for k, ch := range v.genChannels {
		out[k] = ch
	}
	v.genMu.RUnlock()
	return out
}

func (v *V2Service) getGenConfig() generationConfig {
	v.genMu.RLock()
	cfg := v.genConfig
	v.genMu.RUnlock()
	return cfg
}

func (v *V2Service) updateGenConfig(fn func(*generationConfig)) {
	v.genMu.Lock()
	fn(&v.genConfig)
	v.genMu.Unlock()
}

func (v *V2Service) getGenHooks() generationHooks {
	v.genMu.RLock()
	h := v.genHooks
	v.genMu.RUnlock()
	return h
}

func (v *V2Service) setGenHooks(h generationHooks) {
	v.genMu.Lock()
	v.genHooks = h
	v.genMu.Unlock()
}

// v2Identity is the resolved caller identity for one request.
type v2Identity struct {
	kind       string // "admin" | "host" | "unbound_host" | "legacy_owner"
	managerID  string // admin
	ownerID    string // admin primary space
	spaces     map[string]struct{}
	binding    *v2store.BindingRow
	hostID     string
	subjDigest string
}

func (id *v2Identity) principalKey() string {
	switch id.kind {
	case "admin":
		return v2store.ManagerPrincipal(id.managerID)
	case "host":
		return v2store.BoundHostPrincipal(id.binding.BindingID)
	default:
		return v2store.UnboundHostPrincipal(id.hostID, id.subjDigest)
	}
}

func (id *v2Identity) sortedSpaces() []string {
	seen := map[string]struct{}{id.ownerID: {}}
	for s := range id.spaces {
		seen[s] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func (id *v2Identity) managesSpace(spaceID string) bool {
	if spaceID == "" {
		return false
	}
	if _, ok := id.spaces[spaceID]; ok {
		return true
	}
	return spaceID == id.ownerID
}

// resolveV2Identity authenticates the caller. Explicit V2 manager tokens map
// to admin principals, host tokens map to host principals, and legacy v1
// owner credentials are recognized only so they can be explicitly refused.
func (v *V2Service) resolveV2Identity(r *http.Request) (*v2Identity, string) {
	token, _ := extractBearer(r)
	if token != "" {
		if mi, ok := v.managerAuth.Lookup(token); ok {
			spaces, err := v.store.ListManagedSpaces(v2store.ManagerPrincipal(mi.ManagerID), mi.SpaceID)
			if err != nil {
				return nil, "identity lookup failed"
			}
			return &v2Identity{kind: "admin", managerID: mi.ManagerID, ownerID: mi.SpaceID, spaces: spaces}, ""
		}
		if hostID, digest := v.hostAuth.Lookup(token); hostID != "" {
			binding, err := v.store.FindLiveBinding(hostID, digest)
			if errors.Is(err, v2store.ErrNotFound) {
				return &v2Identity{kind: "unbound_host", hostID: hostID, subjDigest: digest}, ""
			}
			if err != nil {
				return nil, "identity lookup failed"
			}
			return &v2Identity{kind: "host", binding: binding, hostID: hostID, subjDigest: digest}, ""
		}
		if v.auth.HasToken(token) {
			return &v2Identity{kind: "legacy_owner"}, ""
		}
	}
	return nil, ""
}

// findManagerCharacter resolves a character in any space managed by the
// authenticated manager; characters in other spaces remain 404-invisible.
func (v *V2Service) findManagerCharacter(id *v2Identity, characterID string) (*v2store.CharacterRow, error) {
	for _, spaceID := range id.sortedSpaces() {
		row, err := v.store.GetActiveCharacterDB(spaceID, characterID)
		if err == nil {
			return row, nil
		}
		if !errors.Is(err, v2store.ErrNotFound) {
			return nil, err
		}
	}
	return nil, v2store.ErrNotFound
}

// --- request/response plumbing -------------------------------------------------

type v2Error struct {
	Code              string `json:"code"`
	Retryable         bool   `json:"retryable"`
	Field             string `json:"field,omitempty"`
	Reason            string `json:"reason,omitempty"`
	RetryAt           string `json:"retry_at,omitempty"`
	ActiveGrantCount  *int   `json:"active_grant_count,omitempty"`
	SharingEnabled    *bool  `json:"sharing_enabled,omitempty"`
	GenerationEnabled *bool  `json:"generation_enabled,omitempty"`
}

type v2Envelope struct {
	Data any      `json:"data,omitempty"`
	Err  *v2Error `json:"error,omitempty"`
}

// writeV2Error emits the frozen V2 error envelope.
func writeV2Error(w http.ResponseWriter, status int, code string) {
	writeV2ErrorFull(w, status, code, false, "", "")
}

func writeV2ErrorFull(w http.ResponseWriter, status int, code string, retryable bool, field, reason string) {
	writeV2JSON(w, status, v2Envelope{Err: &v2Error{
		Code: code, Retryable: retryable, Field: field, Reason: reason,
	}})
}

func writeV2ErrorRetry(w http.ResponseWriter, status int, code, retryAt string) {
	writeV2JSON(w, status, v2Envelope{Err: &v2Error{
		Code: code, Retryable: false, RetryAt: retryAt,
	}})
}

func writeV2JSON(w http.ResponseWriter, status int, env v2Envelope) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(env)
}

func v2RequestID(w http.ResponseWriter) string {
	id := v2store.NewID("req")
	w.Header().Set("X-Request-Id", id)
	return id
}

func v2ReadyGate(v *V2Service, w http.ResponseWriter, r *http.Request) (*v2Identity, bool) {
	if !v.ready.Load() {
		writeV2Error(w, http.StatusServiceUnavailable, "service_unavailable")
		return nil, false
	}
	id, internalErr := v.resolveV2Identity(r)
	if internalErr != "" {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return nil, false
	}
	if id == nil {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeV2Error(w, http.StatusUnauthorized, "authentication_required")
		return nil, false
	}
	if id.kind == "legacy_owner" {
		// V1 owner credentials keep their v1 scope and never become V2
		// space managers implicitly.
		writeV2Error(w, http.StatusForbidden, "forbidden")
		return nil, false
	}
	return id, true
}

func readV2Body(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) bool {
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		writeV2Error(w, http.StatusBadRequest, "invalid_argument")
		return false
	}
	if int64(len(body)) > maxBytes {
		writeV2Error(w, http.StatusRequestEntityTooLarge, "payload_too_large")
		return false
	}
	if len(body) == 0 {
		return true // empty body allowed for callers without payload
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "", "unknown or malformed field")
		return false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "", "trailing data")
		return false
	}
	return true
}

func v2IdempotencyKey(r *http.Request) (string, bool) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" || len(key) > 200 {
		return "", false
	}
	return key, true
}

// canonicalJSON re-encodes the parsed struct with stable field order.
func canonicalJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// parseETag parses a quoted integer revision ETag such as "2".
func parseETag(raw string) (int64, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	trimmed = strings.Trim(trimmed, `"`)
	if trimmed == "" || strings.ContainsAny(trimmed, `" `) {
		return 0, false
	}
	n, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}

func msToRFC3339(ms int64) string {
	if ms == 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

// --- R01 · GET /v2/me -----------------------------------------------------------

type v2GrantView struct {
	AlbumID   string `json:"album_id"`
	Scopes    string `json:"scopes"`
	IsDefault bool   `json:"is_default"`
	Revision  int64  `json:"revision"`
	RevokedAt string `json:"revoked_at,omitempty"`
}

func (v *V2Service) handleGetMe(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	switch id.kind {
	case "admin":
		v.handleGetMeAdmin(w, r, id)
	case "host":
		v.handleGetMeHost(w, id)
	default:
		// Verified but unbound host: nothing to enumerate, binding required.
		writeV2Error(w, http.StatusForbidden, "binding_required")
	}
}

func (v *V2Service) handleGetMeAdmin(w http.ResponseWriter, r *http.Request, id *v2Identity) {
	limit := 20
	if s := r.URL.Query().Get("limit"); s != "" {
		parsed, err := strconv.Atoi(s)
		if err != nil || parsed < 1 || parsed > 100 {
			writeV2Error(w, http.StatusUnprocessableEntity, "invalid_argument")
			return
		}
		limit = parsed
	}
	after := r.URL.Query().Get("cursor")
	filterCharacter := strings.TrimSpace(r.URL.Query().Get("character_id"))
	spaces := id.sortedSpaces()
	var chars []v2store.CharacterRow
	for _, spaceID := range spaces {
		list, err := v.store.ListCharactersByOwnerFiltered(spaceID, filterCharacter, 100, after)
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return
		}
		chars = append(chars, list...)
	}
	sort.Slice(chars, func(i, j int) bool { return chars[i].CharacterID < chars[j].CharacterID })
	nextCursor := ""
	if len(chars) > limit {
		chars = chars[:limit]
		nextCursor = chars[limit-1].CharacterID
	}
	charViews := make([]map[string]any, 0, len(chars))
	for _, c := range chars {
		view := map[string]any{
			"character_id":     c.CharacterID,
			"space_id":         c.OwnerID,
			"display_name":     c.DisplayName,
			"revision":         c.ProfileRevision,
			"cover_photo_id":   lifeString(c.CoverPhotoID),
			"cover_version_id": lifeString(c.CoverVersionID),
			"album_id":         nil,
			"album_revision":   0,
		}
		count, err := activeGrantCount(v.store.DB(), c.OwnerID, c.AlbumID.String)
		if err != nil {
			writeV2Error(w, 500, "internal_error")
			return
		}
		view["active_grant_count"] = count
		if c.AlbumID.Valid {
			view["album_id"] = c.AlbumID.String
			view["album_revision"] = c.AlbumRevision
			view["mode"] = c.AlbumMode.String
			view["timezone"] = c.AlbumTimezone.String
		}
		charViews = append(charViews, view)
	}
	var bindings []v2store.BindingRow
	for _, spaceID := range spaces {
		list, err := v.store.ListBindingsByOwner(spaceID)
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return
		}
		bindings = append(bindings, list...)
	}
	sort.Slice(bindings, func(i, j int) bool { return bindings[i].BindingID < bindings[j].BindingID })
	bindingViews := make([]map[string]any, 0, len(bindings))
	for _, b := range bindings {
		grants, err := v.store.ListGrants(b.BindingID)
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return
		}
		pending, err := v.store.CountPendingDeliveries(b.BindingID)
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return
		}
		bv := map[string]any{
			"binding_id":    b.BindingID,
			"space_id":      b.OwnerID,
			"host_label":    b.HostID,
			"status":        "active",
			"revision":      b.Revision,
			"granted_at":    msToRFC3339(b.GrantedMs),
			"grants":        grantViews(grants),
			"pending_count": pending,
		}
		if b.RevokedMs.Valid {
			bv["status"] = "revoked"
			bv["revoked_at"] = msToRFC3339(b.RevokedMs.Int64)
		}
		bindingViews = append(bindingViews, bv)
	}
	writeV2JSON(w, http.StatusOK, v2Envelope{Data: map[string]any{
		"identity": map[string]any{
			"type":       "admin",
			"manager_id": id.managerID,
			"owner_id":   id.ownerID,
			"space_ids":  spaces,
		},
		"characters":  charViews,
		"bindings":    bindingViews,
		"next_cursor": nextCursor,
	}})
}

func grantViews(grants []v2store.GrantRow) []v2GrantView {
	out := make([]v2GrantView, 0, len(grants))
	for _, g := range grants {
		gv := v2GrantView{
			AlbumID:   g.AlbumID,
			Scopes:    g.Scopes,
			IsDefault: g.IsDefault,
			Revision:  g.Revision,
		}
		if g.RevokedMs.Valid {
			gv.RevokedAt = msToRFC3339(g.RevokedMs.Int64)
		}
		out = append(out, gv)
	}
	return out
}

func subjectHint(digest string) string {
	if len(digest) <= 8 {
		return digest
	}
	return digest[:8] + "…"
}

func (v *V2Service) handleGetMeHost(w http.ResponseWriter, id *v2Identity) {
	grants, err := v.store.ListLiveGrants(id.binding.BindingID)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	albumViews := make([]map[string]any, 0, len(grants))
	albumIDs := make([]string, 0, len(grants))
	for _, g := range grants {
		c, err := v.store.GetCharacterByAlbum(g.OwnerID, g.AlbumID)
		if errors.Is(err, v2store.ErrNotFound) {
			continue
		}
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return
		}
		albumIDs = append(albumIDs, g.AlbumID)
		albumViews = append(albumViews, map[string]any{
			"character_id":   c.CharacterID,
			"display_name":   c.DisplayName,
			"album_id":       g.AlbumID,
			"album_revision": c.AlbumRevision,
			"scopes":         g.Scopes,
			"is_default":     g.IsDefault,
		})
	}
	writeV2JSON(w, http.StatusOK, v2Envelope{Data: map[string]any{
		"identity": map[string]any{
			"type":         "host",
			"binding_id":   id.binding.BindingID,
			"host_label":   id.binding.HostID,
			"subject_hint": subjectHint(id.subjDigest),
			"album_ids":    albumIDs,
			"status":       "active",
			"revision":     id.binding.Revision,
		},
		"characters": albumViews,
	}})
}

// --- R02 · POST /v2/characters ---------------------------------------------------

type v2CreateCharacterBody struct {
	DisplayName string `json:"display_name"`
}

func (v *V2Service) handleCreateCharacter(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	if id.kind != "admin" {
		writeV2Error(w, http.StatusForbidden, "forbidden")
		return
	}
	key, ok := v2IdempotencyKey(r)
	if !ok {
		writeV2Error(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	var body v2CreateCharacterBody
	if !readV2Body(w, r, &body, 64<<10) {
		return
	}
	name := strings.TrimSpace(body.DisplayName)
	if name == "" || len(name) > 200 {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "display_name", "must be 1..200 characters after trimming")
		return
	}
	normalized := v2CreateCharacterBody{DisplayName: name}
	fp := v2store.Fingerprint("POST", "/v2/characters", canonicalJSON(normalized), "")
	// Replay is permitted only while the authenticated manager still controls
	// the space that owns the original character.
	if existing, replayed, err := v.store.LookupReceipt(id.principalKey(), key, fp); err != nil {
		if errors.Is(err, v2store.ErrKeyConflict) {
			writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		} else {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
		}
		return
	} else if replayed {
		v.respondCharacterReplay(w, id, existing.TargetID, name)
		return
	}

	receipt, err := v.store.RunIdempotent(
		v2store.IdempotentOp{
			PrincipalKey:   id.principalKey(),
			IdempotencyKey: key,
			Action:         "character.create",
			Fingerprint:    fp,
			Source:         "http",
		},
		func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
			cid := v2store.NewID("c")
			if err := v.store.CreateCharacter(tx, cid, id.ownerID, name); err != nil {
				return v2store.ExecOutcome{}, err
			}
			return v2store.ExecOutcome{
				Decision:   v2store.DecisionApplied,
				TargetType: "character",
				TargetID:   cid,
			}, nil
		},
	)
	if errors.Is(err, v2store.ErrKeyConflict) {
		writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if receipt.Replayed {
		v.respondCharacterReplay(w, id, receipt.TargetID, name)
		return
	}
	resp := map[string]any{
		"character_id": receipt.TargetID,
		"display_name": name,
		"revision":     1,
	}
	writeV2JSON(w, http.StatusCreated, v2Envelope{Data: resp})
}

// respondCharacterReplay re-checks ownership of the recorded character by the
// manager's current space authorization before returning any replay data.
func (v *V2Service) respondCharacterReplay(w http.ResponseWriter, id *v2Identity, characterID, name string) {
	row, err := v.store.GetCharacterByID(characterID)
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !id.managesSpace(row.OwnerID) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	w.Header().Set("Idempotency-Replayed", "true")
	writeV2JSON(w, http.StatusCreated, v2Envelope{Data: map[string]any{
		"character_id": row.CharacterID,
		"display_name": name,
		"revision":     1,
	}})
}

// --- R03 · PUT /v2/characters/{character_id}/album --------------------------------

type v2ConsentBody struct {
	Accepted       bool   `json:"accepted"`
	NoticeVersion  string `json:"notice_version"`
	ReferenceScope string `json:"reference_scope"`
}

type v2SharingPolicyBody struct {
	Enabled        *bool `json:"enabled,omitempty"`
	DailyLimit     *int  `json:"daily_limit,omitempty"`
	DailyWindowMin *int  `json:"daily_window_minutes,omitempty"`
	TryOnLimit     *int  `json:"try_on_limit,omitempty"`
	TryOnWindowMin *int  `json:"try_on_window_minutes,omitempty"`
}

type v2GenerationPolicyBody struct {
	AgentEnabled   *bool          `json:"agent_enabled,omitempty"`
	Preset         *string        `json:"preset,omitempty"`
	MaxDailyCount  *int           `json:"max_daily_count,omitempty"`
	MinIntervalMin *int           `json:"min_interval_minutes,omitempty"`
	MaxDailyUnits  *int           `json:"max_daily_units,omitempty"`
	ProviderRef    *string        `json:"provider_profile_id,omitempty"`
	Consent        *v2ConsentBody `json:"consent,omitempty"`
}

type v2AlbumBody struct {
	Mode       *string                 `json:"mode,omitempty"`
	Timezone   *string                 `json:"timezone,omitempty"`
	Name       *string                 `json:"name,omitempty"`
	Sharing    *v2SharingPolicyBody    `json:"sharing,omitempty"`
	Generation *v2GenerationPolicyBody `json:"generation,omitempty"`
}

type generationPreset struct {
	Name     string
	Count    int
	Interval int
	Units    int
}

var generationPresets = []generationPreset{
	{Name: "conservative", Count: 2, Interval: 120, Units: 10000},
	{Name: "standard", Count: 5, Interval: 60, Units: 20000},
	{Name: "frequent", Count: 10, Interval: 30, Units: 40000},
}

func presetByName(name string) (generationPreset, bool) {
	for _, p := range generationPresets {
		if p.Name == name {
			return p, true
		}
	}
	return generationPreset{}, false
}

func boolPtr(b bool) *bool    { return &b }
func intPtr(i int) *int       { return &i }
func strPtr(s string) *string { return &s }

// buildAlbumPolicy validates the full writable album policy and immutable
// album fields, returning false after writing the frozen HTTP error.
func buildAlbumPolicy(body *v2AlbumBody, existing *v2store.CharacterRow, create bool, w http.ResponseWriter, channelUsable func(string) bool) (v2store.AlbumPolicy, bool) {
	var policy v2store.AlbumPolicy

	// Field value validation (422) precedes immutability checks (409).
	if body.Mode != nil {
		if *body.Mode != "standalone" && *body.Mode != "upstream" {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "mode", "must be standalone or upstream")
			return policy, false
		}
	}
	if body.Timezone != nil {
		if _, err := time.LoadLocation(*body.Timezone); err != nil {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "timezone", "unknown timezone")
			return policy, false
		}
	}
	if existing != nil {
		if body.Mode != nil && *body.Mode != existing.AlbumMode.String {
			writeV2ErrorFull(w, http.StatusConflict, "immutable_field", false, "mode", "album mode cannot change")
			return policy, false
		}
		if body.Timezone != nil && *body.Timezone != existing.AlbumTimezone.String {
			writeV2ErrorFull(w, http.StatusConflict, "immutable_field", false, "timezone", "album timezone cannot change")
			return policy, false
		}
		if body.Name != nil && *body.Name != existing.AlbumName.String {
			writeV2ErrorFull(w, http.StatusConflict, "immutable_field", false, "name", "album name cannot change")
			return policy, false
		}
	}

	// Sharing policy block. Omitted writable fields take the frozen defaults,
	// which keeps PUT a complete replacement without rejecting older callers
	// that only send the fields they are changing.
	if body.Sharing == nil {
		// defaults apply in the store layer
	} else {
		sh := body.Sharing
		if sh.DailyLimit != nil && *sh.DailyLimit <= 0 {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "sharing.daily_limit", "must be positive")
			return policy, false
		}
		if sh.DailyLimit != nil && *sh.DailyLimit > sharingDailyLimitMax {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "sharing.daily_limit",
				fmt.Sprintf("must be at most %d", sharingDailyLimitMax))
			return policy, false
		}
		if sh.DailyWindowMin != nil && *sh.DailyWindowMin <= 0 {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "sharing.daily_window_minutes", "must be positive")
			return policy, false
		}
		if sh.DailyWindowMin != nil && *sh.DailyWindowMin > sharingDailyWindowMinMax {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "sharing.daily_window_minutes",
				fmt.Sprintf("must be at most %d", sharingDailyWindowMinMax))
			return policy, false
		}
		if sh.TryOnLimit != nil && *sh.TryOnLimit <= 0 {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "sharing.try_on_limit", "must be positive")
			return policy, false
		}
		if sh.TryOnWindowMin != nil && *sh.TryOnWindowMin <= 0 {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "sharing.try_on_window_minutes", "must be positive")
			return policy, false
		}
		policy.SharingEnabled = sh.Enabled
		policy.SharingDailyLimit = sh.DailyLimit
		policy.SharingDailyWindowMin = sh.DailyWindowMin
		policy.SharingTryOnLimit = sh.TryOnLimit
		policy.SharingTryOnWindowMin = sh.TryOnWindowMin
	}

	// A full R04 generation round trip during a sharing edit is not a
	// renewal. Only an exact match may retain the previous consent and date.
	if g := body.Generation; existing != nil && body.Sharing != nil && body.Sharing.Enabled != nil &&
		g != nil && g.Consent == nil &&
		g.AgentEnabled != nil && *g.AgentEnabled == existing.GenerationAgentEnabled &&
		g.Preset != nil && *g.Preset == existing.GenerationPreset &&
		g.MaxDailyCount != nil && int64(*g.MaxDailyCount) == existing.GenerationMaxDailyCount &&
		g.MinIntervalMin != nil && int64(*g.MinIntervalMin) == existing.GenerationMinIntervalMin &&
		g.MaxDailyUnits != nil && int64(*g.MaxDailyUnits) == existing.GenerationMaxDailyUnits &&
		g.ProviderRef != nil && *g.ProviderRef == existing.GenerationProviderRef.String {
		policy.GenerationAgentEnabled = g.AgentEnabled
		policy.GenerationPreset = g.Preset
		policy.GenerationMaxDailyCount = g.MaxDailyCount
		policy.GenerationMinIntervalMin = g.MinIntervalMin
		policy.GenerationMaxDailyUnits = g.MaxDailyUnits
		if existing.GenerationProviderRef.Valid {
			policy.GenerationProviderRef = g.ProviderRef
		}
		if existing.ConsentNoticeVersion.Valid {
			policy.ConsentNoticeVersion = &existing.ConsentNoticeVersion.String
		}
		if existing.ConsentReferenceScope.Valid {
			policy.ConsentReferenceScope = &existing.ConsentReferenceScope.String
		}
		policy.PreserveConsentTime = true
		return policy, true
	}

	// Generation policy block.
	if body.Generation == nil {
		// defaults apply in the store layer
	} else {
		gen := body.Generation
		agentEnabled := false
		if gen.AgentEnabled != nil {
			agentEnabled = *gen.AgentEnabled
		}
		presetName := "conservative"
		if gen.Preset != nil {
			presetName = *gen.Preset
		}
		validateGenValue := func(ptr *int, field string, min, max int) bool {
			if ptr == nil {
				return true
			}
			if *ptr < min || *ptr > max {
				writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, field,
					fmt.Sprintf("must be between %d and %d", min, max))
				return false
			}
			return true
		}
		if !validateGenValue(gen.MaxDailyCount, "generation.max_daily_count", 1, 50) {
			return policy, false
		}
		if !validateGenValue(gen.MinIntervalMin, "generation.min_interval_minutes", 5, 1440) {
			return policy, false
		}
		if !validateGenValue(gen.MaxDailyUnits, "generation.max_daily_units", 1000, 1000000) {
			return policy, false
		}
		if presetName == "custom" {
			if gen.MaxDailyCount == nil {
				writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "generation.max_daily_count", "required for custom preset")
				return policy, false
			}
			if gen.MinIntervalMin == nil {
				writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "generation.min_interval_minutes", "required for custom preset")
				return policy, false
			}
			if gen.MaxDailyUnits == nil {
				writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "generation.max_daily_units", "required for custom preset")
				return policy, false
			}
			policy.GenerationPreset = strPtr("custom")
			policy.GenerationMaxDailyCount = gen.MaxDailyCount
			policy.GenerationMinIntervalMin = gen.MinIntervalMin
			policy.GenerationMaxDailyUnits = gen.MaxDailyUnits
		} else {
			preset, ok := presetByName(presetName)
			if !ok {
				writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "generation.preset",
					"must be conservative, standard, frequent or custom")
				return policy, false
			}
			// Named presets are expanded server-side to their canonical triplet.
			policy.GenerationPreset = strPtr(preset.Name)
			policy.GenerationMaxDailyCount = intPtr(preset.Count)
			policy.GenerationMinIntervalMin = intPtr(preset.Interval)
			policy.GenerationMaxDailyUnits = intPtr(preset.Units)
		}
		policy.GenerationAgentEnabled = boolPtr(agentEnabled)
		policy.GenerationProviderRef = gen.ProviderRef

		if agentEnabled {
			if gen.Consent == nil || !gen.Consent.Accepted ||
				strings.TrimSpace(gen.Consent.NoticeVersion) == "" ||
				strings.TrimSpace(gen.Consent.ReferenceScope) == "" {
				writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "generation.consent",
					"consent accepted with notice_version and reference_scope is required to enable generation")
				return policy, false
			}
			// Enabling generation requires an effective provider profile that
			// exists with a model and usable credentials right now; a profile
			// without credentials can neither be turned on nor renewed.
			effectiveProvider := ""
			if gen.ProviderRef != nil {
				effectiveProvider = strings.TrimSpace(*gen.ProviderRef)
			} else if existing != nil {
				effectiveProvider = existing.GenerationProviderRef.String
			}
			if effectiveProvider == "" || (channelUsable != nil && !channelUsable(effectiveProvider)) {
				writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "generation.provider_profile_id",
					"provider profile must exist with a model and usable credentials")
				return policy, false
			}
		}
		if gen.Consent != nil && gen.Consent.Accepted &&
			strings.TrimSpace(gen.Consent.NoticeVersion) != "" &&
			strings.TrimSpace(gen.Consent.ReferenceScope) != "" {
			policy.ConsentNoticeVersion = strPtr(strings.TrimSpace(gen.Consent.NoticeVersion))
			policy.ConsentReferenceScope = strPtr(strings.TrimSpace(gen.Consent.ReferenceScope))
		}
		// Switching the paid channel, changing the reference scope or raising
		// generation limits on an already-enabled generation policy requires an
		// explicit fresh consent in the same request; old preferences or a bare
		// provider/profile key never authorize more spending or wider sharing.
		if existing != nil && existing.GenerationAgentEnabled && agentEnabled {
			consentProvided := policy.ConsentNoticeVersion != nil && policy.ConsentReferenceScope != nil
			if !consentProvided {
				effectiveProvider := existing.GenerationProviderRef.String
				if gen.ProviderRef != nil {
					effectiveProvider = strings.TrimSpace(*gen.ProviderRef)
				}
				count := int64(0)
				if policy.GenerationMaxDailyCount != nil {
					count = int64(*policy.GenerationMaxDailyCount)
				}
				interval := int64(0)
				if policy.GenerationMinIntervalMin != nil {
					interval = int64(*policy.GenerationMinIntervalMin)
				}
				units := int64(0)
				if policy.GenerationMaxDailyUnits != nil {
					units = int64(*policy.GenerationMaxDailyUnits)
				}
				raised := count > existing.GenerationMaxDailyCount ||
					units > existing.GenerationMaxDailyUnits ||
					(existing.GenerationMinIntervalMin > 0 && interval > 0 && interval < existing.GenerationMinIntervalMin) ||
					effectiveProvider != existing.GenerationProviderRef.String
				if raised {
					writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "generation.consent",
						"explicit consent is required to change the generation channel, reference scope or raise limits")
					return policy, false
				}
			}
		}
	}
	return policy, true
}

func (v *V2Service) handlePutAlbum(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	if id.kind != "admin" {
		writeV2Error(w, http.StatusForbidden, "forbidden")
		return
	}
	key, ok := v2IdempotencyKey(r)
	if !ok {
		writeV2Error(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	characterID := r.PathValue("character_id")
	var body v2AlbumBody
	if !readV2Body(w, r, &body, 256<<10) {
		return
	}

	row, err := v.findManagerCharacter(id, characterID)
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}

	ifNoneMatch := strings.TrimSpace(r.Header.Get("If-None-Match"))
	ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
	if ifNoneMatch != "" && ifMatch != "" {
		writeV2Error(w, http.StatusPreconditionRequired, "precondition_required")
		return
	}
	create := ifNoneMatch == "*"
	if !create && (ifNoneMatch != "" || ifMatch == "") {
		writeV2Error(w, http.StatusPreconditionRequired, "precondition_required")
		return
	}
	versionCond := "*"
	if !create {
		versionCond = ifMatch
	}

	fp := v2store.Fingerprint("PUT", "/v2/characters/"+characterID+"/album", canonicalJSON(body), versionCond)
	action := "album.update"
	if create {
		action = "album.create"
	}

	// Replay probe precedes first-write preconditions.
	_, replayed, err := v.store.LookupReceipt(id.principalKey(), key, fp)
	if errors.Is(err, v2store.ErrKeyConflict) {
		writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}

	var policy v2store.AlbumPolicy
	var expectedRev int64
	if !replayed {
		if create {
			if body.Mode == nil || body.Timezone == nil {
				writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false,
					firstMissing(body.Mode == nil, "mode", body.Timezone == nil, "timezone"),
					"required on album creation")
				return
			}
			if row.AlbumID.Valid {
				writeV2Error(w, http.StatusPreconditionFailed, "album_exists")
				return
			}
		} else {
			if !row.AlbumID.Valid {
				writeV2Error(w, http.StatusNotFound, "album_not_created")
				return
			}
			etagRev, okETag := parseETag(ifMatch)
			if !okETag || etagRev != row.AlbumRevision {
				writeV2Error(w, http.StatusPreconditionFailed, "revision_conflict")
				return
			}
			expectedRev = etagRev
		}
		var existing *v2store.CharacterRow
		if !create {
			existing = row
		}
		var okPolicy bool
		policy, okPolicy = buildAlbumPolicy(&body, existing, create, w, func(ref string) bool {
			return v.genChannelRejectReason(ref) == ""
		})
		if !okPolicy {
			return
		}
	}

	receipt, err := v.store.RunIdempotent(
		v2store.IdempotentOp{
			PrincipalKey:   id.principalKey(),
			IdempotencyKey: key,
			Action:         action,
			Fingerprint:    fp,
			Source:         "http",
		},
		func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
			if _, err := v.store.GetActiveCharacter(tx, row.OwnerID, characterID); err != nil {
				return v2store.ExecOutcome{}, err
			}
			if create {
				albumID := v2store.NewID("a")
				if _, err := v.store.CreateAlbum(tx, row.OwnerID, characterID, albumID,
					deref(body.Name), *body.Mode, *body.Timezone, policy); err != nil {
					return v2store.ExecOutcome{}, err
				}
				return v2store.ExecOutcome{
					Decision:   v2store.DecisionApplied,
					TargetType: "album",
					TargetID:   albumID,
				}, nil
			}
			if _, err := v.store.UpdateAlbumPolicy(tx, row.OwnerID, characterID, expectedRev, policy); err != nil {
				return v2store.ExecOutcome{}, err
			}
			return v2store.ExecOutcome{
				Decision:   v2store.DecisionApplied,
				TargetType: "album",
				TargetID:   row.AlbumID.String,
			}, nil
		},
	)
	switch {
	case errors.Is(err, v2store.ErrKeyConflict):
		writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		return
	case errors.Is(err, v2store.ErrAlbumExists):
		writeV2Error(w, http.StatusPreconditionFailed, "album_exists")
		return
	case errors.Is(err, v2store.ErrRevisionConflict):
		writeV2Error(w, http.StatusPreconditionFailed, "revision_conflict")
		return
	case errors.Is(err, v2store.ErrAlbumNotCreated):
		writeV2Error(w, http.StatusNotFound, "album_not_created")
		return
	case errors.Is(err, v2store.ErrNotFound):
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	case err != nil:
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}

	fresh, err := v.store.GetActiveCharacterDB(row.OwnerID, characterID)
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, 404, "not_found")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	w.Header().Set("ETag", fmt.Sprintf(`"%d"`, fresh.AlbumRevision))
	if receipt.Replayed {
		w.Header().Set("Idempotency-Replayed", "true")
	}
	status := http.StatusOK
	if action == "album.create" {
		status = http.StatusCreated
	}
	writeV2JSON(w, status, v2Envelope{Data: v.albumView(fresh, true)})
}

func firstMissing(cond1 bool, name1 string, cond2 bool, name2 string) string {
	if cond1 {
		return name1
	}
	if cond2 {
		return name2
	}
	return ""
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func presetsView() []map[string]any {
	out := make([]map[string]any, 0, len(generationPresets))
	for _, p := range generationPresets {
		out = append(out, map[string]any{
			"preset":               p.Name,
			"max_daily_count":      p.Count,
			"min_interval_minutes": p.Interval,
			"max_daily_units":      p.Units,
		})
	}
	return out
}

// albumView renders the album configuration view. admin=true includes
// management-only fields; host views never see them.
func (v *V2Service) albumView(c *v2store.CharacterRow, admin bool) map[string]any {
	sharing := map[string]any{
		"enabled":               c.SharingEnabled,
		"daily_limit":           c.SharingDailyLimit,
		"daily_window_minutes":  c.SharingDailyWindowMin,
		"try_on_limit":          c.SharingTryOnLimit,
		"try_on_window_minutes": c.SharingTryOnWindowMin,
	}
	configured := map[string]any{"sharing": sharing}
	effective := map[string]any{"sharing": sharing}
	data := map[string]any{
		"character_id": c.CharacterID,
		"album_id":     c.AlbumID.String,
		"name":         c.AlbumName.String,
		"mode":         c.AlbumMode.String,
		"timezone":     c.AlbumTimezone.String,
		"revision":     c.AlbumRevision,
		"configured":   configured,
		"effective":    effective,
		"blocks":       []any{},
		"presets":      presetsView(),
	}
	if admin {
		generation := map[string]any{
			"agent_enabled":        c.GenerationAgentEnabled,
			"preset":               c.GenerationPreset,
			"max_daily_count":      c.GenerationMaxDailyCount,
			"min_interval_minutes": c.GenerationMinIntervalMin,
			"max_daily_units":      c.GenerationMaxDailyUnits,
			"provider_profile_id":  c.GenerationProviderRef.String,
		}
		if c.ConsentNoticeVersion.Valid || c.ConsentReferenceScope.Valid {
			generation["consent"] = map[string]any{
				"notice_version":  c.ConsentNoticeVersion.String,
				"reference_scope": c.ConsentReferenceScope.String,
			}
		}
		configured["generation"] = generation
		effectiveGeneration := make(map[string]any, len(generation)+1)
		for key, value := range generation {
			effectiveGeneration[key] = value
		}
		effectiveGeneration["available"] = v.genChannelRejectReason(c.GenerationProviderRef.String) == ""
		effective["generation"] = effectiveGeneration
	}
	return data
}

// --- R04 · GET /v2/characters/{character_id}/album ---------------------------------

func (v *V2Service) handleGetAlbum(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	characterID := r.PathValue("character_id")
	day := strings.TrimSpace(r.URL.Query().Get("day"))

	var ownerID string
	admin := id.kind == "admin"
	if admin {
		// Resolve through the manager's explicit space set below.
	} else if id.kind == "host" {
		ownerID = id.binding.OwnerID
		if day != "" {
			// Day usage views are admin-only.
			writeV2Error(w, http.StatusForbidden, "forbidden")
			return
		}
	} else {
		writeV2Error(w, http.StatusForbidden, "binding_required")
		return
	}
	if day != "" {
		if _, err := time.Parse("2006-01-02", day); err != nil {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "day", "must be YYYY-MM-DD")
			return
		}
	}

	var row *v2store.CharacterRow
	var err error
	if admin {
		row, err = v.findManagerCharacter(id, characterID)
	} else {
		row, err = v.store.GetActiveCharacterDB(ownerID, characterID)
	}
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !row.AlbumID.Valid {
		if admin {
			writeV2Error(w, http.StatusNotFound, "album_not_created")
		} else {
			// Unauthorized hosts cannot distinguish an uncreated album from an
			// unknown character.
			writeV2Error(w, http.StatusNotFound, "not_found")
		}
		return
	}
	ownerID = row.OwnerID

	if !admin {
		// Host must hold a live grant for this album.
		grants, err := v.store.ListLiveGrants(id.binding.BindingID)
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return
		}
		allowed := false
		for _, g := range grants {
			if g.AlbumID == row.AlbumID.String && g.OwnerID == ownerID {
				allowed = true
				break
			}
		}
		if !allowed {
			writeV2Error(w, http.StatusNotFound, "not_found")
			return
		}
	}

	w.Header().Set("ETag", fmt.Sprintf(`"%d"`, row.AlbumRevision))
	data := v.albumView(row, admin)
	if admin {
		count, err := activeGrantCount(v.store.DB(), row.OwnerID, row.AlbumID.String)
		if err != nil {
			writeV2Error(w, 500, "internal_error")
			return
		}
		data["active_grant_count"] = count
	}
	if admin && day != "" {
		usage, err := v.store.AlbumUsageDay(ownerID, row.AlbumID.String, day)
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return
		}
		recent := make([]map[string]any, 0, len(usage.RecentTasks))
		for _, t := range usage.RecentTasks {
			item := map[string]any{
				"task_id":           t.TaskID,
				"state":             t.State,
				"trigger_kind":      t.TriggerKind,
				"estimate_units":    t.EstimateUnits,
				"quota_day":         t.QuotaDay,
				"quota_timezone":    t.QuotaTimezone,
				"created_at":        msToRFC3339(t.CreatedMs),
				"updated_at":        msToRFC3339(t.UpdatedMs),
				"block_released_at": nil,
				"quota_released_at": nil,
			}
			if t.BlockReleasedMs.Valid {
				item["block_released_at"] = msToRFC3339(t.BlockReleasedMs.Int64)
			}
			if t.QuotaReleasedMs.Valid {
				item["quota_released_at"] = msToRFC3339(t.QuotaReleasedMs.Int64)
			}
			recent = append(recent, item)
		}
		shareWindowRows, err := v.store.ListDeliveriesByAlbum(ownerID, row.AlbumID.String)
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return
		}
		nowMs := v.nowMs()
		dailyWindow := v2store.ComputeShareWindow(shareWindowRows, "daily",
			int(row.SharingDailyLimit), int(row.SharingDailyWindowMin), nowMs)
		tryOnWindow := v2store.ComputeShareWindow(shareWindowRows, "try_on",
			int(row.SharingTryOnLimit), int(row.SharingTryOnWindowMin), nowMs)
		shareWindows := map[string]any{
			"daily":  shareWindowView(dailyWindow, nowMs),
			"try_on": shareWindowView(tryOnWindow, nowMs),
		}
		var nextShareMs int64
		if dailyWindow.Used >= dailyWindow.Limit && dailyWindow.NextEligibleMs > nowMs {
			nextShareMs = dailyWindow.NextEligibleMs
		}
		if tryOnWindow.Used >= tryOnWindow.Limit && tryOnWindow.NextEligibleMs > nowMs &&
			(nextShareMs == 0 || tryOnWindow.NextEligibleMs < nextShareMs) {
			nextShareMs = tryOnWindow.NextEligibleMs
		}
		var nextShare any
		if nextShareMs > 0 {
			nextShare = msToRFC3339(nextShareMs)
		}
		data["usage"] = map[string]any{
			"day":              day,
			"sampled_at":       msToRFC3339(nowMs),
			"share_windows":    shareWindows,
			"generation_count": usage.GenerationCount,
			"estimated_units":  usage.EstimatedUnits,
			"uncertain_count":  usage.UncertainCount,
			"next_eligible_at": nextShare,
			"recent_tasks":     recent,
		}
	}
	writeV2JSON(w, http.StatusOK, v2Envelope{Data: data})
}

// --- R05 · POST /v2/me/binding-proofs -----------------------------------------------

type v2ProofBody struct {
	Intent        string `json:"intent"`
	TargetSpaceID string `json:"target_space_id,omitempty"`
}

// validateProofRequest enforces the binding proof's purpose and, for a shared
// link, the concrete target space. Invalid requests never issue a proof.
func (v *V2Service) validateProofRequest(body *v2ProofBody, w http.ResponseWriter) bool {
	switch body.Intent {
	case "isolated":
		if body.TargetSpaceID != "" {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "target_space_id",
				"must be omitted for isolated intent")
			return false
		}
		return true
	case "link":
		target := strings.TrimSpace(body.TargetSpaceID)
		if target == "" {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "target_space_id",
				"required for link intent")
			return false
		}
		if !config.IdentifierRe.MatchString(target) {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "target_space_id",
				"invalid target space")
			return false
		}
		known := v.managerAuth.HasConfiguredSpace(target)
		if !known {
			exists, err := v.store.SpaceExists(target)
			if err != nil {
				writeV2Error(w, http.StatusInternalServerError, "internal_error")
				return false
			}
			known = exists
		}
		if !known {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "target_space_id",
				"unknown target space")
			return false
		}
		body.TargetSpaceID = target
		return true
	default:
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "intent",
			"must be isolated or link")
		return false
	}
}

func proofDigestOf(proof string) string {
	sum := sha256.Sum256([]byte(proof))
	return hex.EncodeToString(sum[:])
}

// gcProofsLocked drops entries past their expiry. Consumed entries stay until
// expiry so replay/audit resolution of the pending binding id stays possible;
// after expiry or restart the proof is permanently unusable.
func (v *V2Service) gcProofsLocked(now int64) {
	for d, p := range v.proofs {
		if p.expiresMs < now {
			delete(v.proofs, d)
		}
	}
}

func (v *V2Service) handleCreateBindingProof(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	if id.kind == "admin" {
		writeV2Error(w, http.StatusForbidden, "forbidden")
		return
	}
	key, ok := v2IdempotencyKey(r)
	if !ok {
		writeV2Error(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	var body v2ProofBody
	if !readV2Body(w, r, &body, 16<<10) {
		return
	}
	fp := v2store.Fingerprint("POST", "/v2/me/binding-proofs", canonicalJSON(body), "")

	if id.kind == "host" {
		// Already-bound account: refuse; rebinding must first revoke.
		_, err := v.store.RunIdempotent(
			v2store.IdempotentOp{
				PrincipalKey:   id.principalKey(),
				IdempotencyKey: key,
				Action:         "binding.proof.create",
				Fingerprint:    fp,
				Source:         "http",
			},
			func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
				return v2store.ExecOutcome{
					Decision:   v2store.DecisionRejected,
					ResultCode: "binding_exists",
				}, nil
			},
		)
		if errors.Is(err, v2store.ErrKeyConflict) {
			writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
			return
		}
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return
		}
		writeV2Error(w, http.StatusConflict, "binding_exists")
		return
	}
	if !v.validateProofRequest(&body, w) {
		return
	}

	bindingID := v2store.NewID("b")
	proofBytes := make([]byte, 32)
	if _, err := rand.Read(proofBytes); err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	proof := hex.EncodeToString(proofBytes)
	digest := proofDigestOf(proof)
	var expiresMs int64

	receipt, err := v.store.RunIdempotent(
		v2store.IdempotentOp{
			PrincipalKey:   id.principalKey(),
			IdempotencyKey: key,
			Action:         "binding.proof.create",
			Fingerprint:    fp,
			Source:         "http",
		},
		func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
			now := v2store.NowMs()
			v.mu.Lock()
			v.gcProofsLocked(now)
			// Reissuing voids any earlier unconsumed proof for this account
			// ("response lost: void and reapply").
			for d, p := range v.proofs {
				if p.hostID == id.hostID && p.subjectDigest == id.subjDigest && !p.consumed {
					delete(v.proofs, d)
				}
			}
			expiresMs = now + v.proofTTLMs
			v.proofs[digest] = &bindingProof{
				digest:        digest,
				bindingID:     bindingID,
				hostID:        id.hostID,
				subjectDigest: id.subjDigest,
				intent:        body.Intent,
				targetSpaceID: body.TargetSpaceID,
				expiresMs:     expiresMs,
			}
			v.mu.Unlock()
			return v2store.ExecOutcome{
				Decision:   v2store.DecisionApplied,
				TargetType: "binding",
				TargetID:   bindingID,
				Evidence:   `{"proof":"redacted"}`,
			}, nil
		},
	)
	if errors.Is(err, v2store.ErrKeyConflict) {
		writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		return
	}
	if err != nil {
		v.mu.Lock()
		if p, ok := v.proofs[digest]; ok && p.bindingID == bindingID {
			delete(v.proofs, digest)
		}
		v.mu.Unlock()
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}

	if receipt.Replayed {
		// A proof is delivered exactly once; a replay finds the pending
		// binding id but never the proof itself.
		w.Header().Set("Idempotency-Replayed", "true")
		writeV2JSON(w, http.StatusCreated, v2Envelope{Data: map[string]any{
			"binding_id": receipt.TargetID,
			"proof":      nil,
		}})
		return
	}

	writeV2JSON(w, http.StatusCreated, v2Envelope{Data: map[string]any{
		"proof":      proof,
		"binding_id": receipt.TargetID,
		"expires_at": msToRFC3339(expiresMs),
	}})
}

// proofMeta is the validated in-memory metadata of a binding proof.
type proofMeta struct {
	HostID        string
	SubjectDigest string
	BindingID     string
	Intent        string
	TargetSpaceID string
}

func validProofMeta(p *bindingProof, bindingID string) (proofMeta, string) {
	if p == nil || p.consumed || p.expiresMs < v2store.NowMs() {
		return proofMeta{}, "proof_invalid"
	}
	if bindingID != "" && p.bindingID != bindingID {
		return proofMeta{}, "proof_target_mismatch"
	}
	return proofMeta{
		HostID:        p.hostID,
		SubjectDigest: p.subjectDigest,
		BindingID:     p.bindingID,
		Intent:        p.intent,
		TargetSpaceID: p.targetSpaceID,
	}, ""
}

// inspectProof validates existence, one-shot state and pending binding target
// without consuming the proof.
func (v *V2Service) inspectProof(proof, bindingID string) (proofMeta, string) {
	digest := proofDigestOf(proof)
	v.mu.Lock()
	defer v.mu.Unlock()
	v.gcProofsLocked(v2store.NowMs())
	p, ok := v.proofs[digest]
	if !ok {
		return proofMeta{}, "proof_invalid"
	}
	return validProofMeta(p, bindingID)
}

// consumeProof atomically re-validates purpose, shared target and one-shot
// state, then marks the proof consumed. A mismatch never consumes it.
func (v *V2Service) consumeProof(proof, bindingID, expectedIntent, targetSpaceID string) (proofMeta, string) {
	digest := proofDigestOf(proof)
	v.mu.Lock()
	defer v.mu.Unlock()
	v.gcProofsLocked(v2store.NowMs())
	p, ok := v.proofs[digest]
	if !ok {
		return proofMeta{}, "proof_invalid"
	}
	meta, fail := validProofMeta(p, bindingID)
	if fail != "" {
		return proofMeta{}, fail
	}
	if meta.Intent != expectedIntent {
		return proofMeta{}, "proof_intent_mismatch"
	}
	if expectedIntent == "link" && meta.TargetSpaceID != targetSpaceID {
		return proofMeta{}, "proof_target_mismatch"
	}
	p.consumed = true
	return meta, ""
}

// restoreProof releases a proof consumed by an operation that failed before
// its business transaction committed, so a transient failure does not burn it.
func (v *V2Service) restoreProof(proof string) {
	digest := proofDigestOf(proof)
	v.mu.Lock()
	defer v.mu.Unlock()
	if p, ok := v.proofs[digest]; ok && p.expiresMs >= v2store.NowMs() {
		p.consumed = false
	}
}

// --- R06 · PUT /v2/me/bindings/{binding_id} ------------------------------------------

type v2GrantBody struct {
	AlbumID   string  `json:"album_id"`
	Scopes    *string `json:"scopes,omitempty"`
	IsDefault bool    `json:"is_default,omitempty"`
}

type v2BindingBody struct {
	Proof  *string        `json:"proof,omitempty"`
	Mode   *string        `json:"mode,omitempty"`
	Grants *[]v2GrantBody `json:"grants,omitempty"`
	Status *string        `json:"status,omitempty"`
}

func (v *V2Service) handlePutBinding(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	key, ok := v2IdempotencyKey(r)
	if !ok {
		writeV2Error(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	bindingID := r.PathValue("binding_id")
	var body v2BindingBody
	if !readV2Body(w, r, &body, 256<<10) {
		return
	}
	ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
	ifNoneMatch := strings.TrimSpace(r.Header.Get("If-None-Match"))
	if ifMatch != "" && ifNoneMatch != "" {
		writeV2Error(w, http.StatusPreconditionRequired, "precondition_required")
		return
	}
	if ifMatch != "" {
		v.handlePutBindingUpdate(w, r, id, key, bindingID, ifMatch, &body)
		return
	}
	if ifNoneMatch != "*" {
		writeV2Error(w, http.StatusPreconditionRequired, "precondition_required")
		return
	}
	v.handlePutBindingCreate(w, r, id, key, bindingID, &body)
}

func (v *V2Service) handlePutBindingCreate(w http.ResponseWriter, r *http.Request, id *v2Identity, key, bindingID string, body *v2BindingBody) {
	if body.Proof == nil {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "proof", "required")
		return
	}
	if body.Mode == nil {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "mode", "required")
		return
	}
	if body.Grants == nil {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "grants", "full grant set required")
		return
	}
	mode := *body.Mode
	if mode != "isolated" && mode != "link" {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "mode", "must be isolated or link")
		return
	}
	if mode == "link" && id.kind != "admin" {
		writeV2Error(w, http.StatusForbidden, "forbidden")
		return
	}
	if mode == "isolated" && len(*body.Grants) > 0 {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "grants", "isolated spaces start with an empty grant set")
		return
	}

	fp := v2store.Fingerprint("PUT", "/v2/me/bindings/"+bindingID, canonicalJSON(body), "If-None-Match:*")

	// The principal is derived from the verified caller (plus pending binding
	// id for host self-isolation) and remains stable across restarts.
	var principal string
	if id.kind == "admin" {
		principal = id.principalKey()
	} else {
		principal = v2store.UnboundHostPrincipal(id.hostID, id.subjDigest)
	}

	// Replay probe precedes proof validation and first-write preconditions.
	if receipt, replayed, err := v.store.LookupReceipt(principal, key, fp); err != nil {
		if errors.Is(err, v2store.ErrKeyConflict) {
			writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		} else {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
		}
		return
	} else if replayed {
		v.respondBindingReplay(w, id, receipt.TargetID, mode)
		return
	}

	meta, fail := v.inspectProof(*body.Proof, bindingID)
	if fail != "" {
		writeV2Error(w, http.StatusForbidden, fail)
		return
	}
	if meta.Intent != mode {
		writeV2Error(w, http.StatusForbidden, "proof_intent_mismatch")
		return
	}
	hostID, subjectDigest := meta.HostID, meta.SubjectDigest
	var ownerID string
	if mode == "isolated" {
		if id.kind == "host" || id.kind == "unbound_host" {
			if id.hostID != hostID || id.subjDigest != subjectDigest {
				writeV2Error(w, http.StatusForbidden, "proof_invalid")
				return
			}
		}
	} else {
		// A shared link is only valid for the proof's target space and only
		// when the calling manager explicitly controls that space.
		if !id.managesSpace(meta.TargetSpaceID) {
			writeV2Error(w, http.StatusForbidden, "proof_target_mismatch")
			return
		}
		ownerID = meta.TargetSpaceID
	}

	if _, err := v.store.GetBinding(bindingID); err == nil {
		writeV2Error(w, http.StatusConflict, "binding_exists")
		return
	} else if !errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if _, err := v.store.FindLiveBinding(hostID, subjectDigest); err == nil {
		writeV2Error(w, http.StatusConflict, "binding_exists")
		return
	} else if !errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}

	var grants []v2store.GrantInput
	if mode == "isolated" {
		grants = []v2store.GrantInput{}
		ownerID = v2store.NewID("sp")
		principal = HostOrManagerIsolatedPrincipal(id, hostID, subjectDigest)
	} else {
		var ok bool
		grants, ok = v.validateGrantInputsForSpace(ownerID, *body.Grants, w)
		if !ok {
			return
		}
	}

	expectedTarget := ""
	if mode == "link" {
		expectedTarget = ownerID
	}
	consumed, fail := v.consumeProof(*body.Proof, bindingID, mode, expectedTarget)
	if fail != "" {
		writeV2Error(w, http.StatusForbidden, fail)
		return
	}
	if consumed.HostID != hostID || consumed.SubjectDigest != subjectDigest {
		v.restoreProof(*body.Proof)
		writeV2Error(w, http.StatusForbidden, "proof_invalid")
		return
	}

	receipt, err := v.store.RunIdempotent(
		v2store.IdempotentOp{
			PrincipalKey:   principal,
			IdempotencyKey: key,
			Action:         "binding.create",
			Fingerprint:    fp,
			Source:         "http",
		},
		func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
			err := v.store.CreateBinding(tx, v2store.BindingRow{
				BindingID:     bindingID,
				OwnerID:       ownerID,
				HostID:        hostID,
				SubjectDigest: subjectDigest,
			}, grants)
			if err != nil {
				return v2store.ExecOutcome{}, err
			}
			if mode == "isolated" && id.kind == "admin" {
				// An explicit manager creating an isolated space keeps a
				// persisted management association across restarts.
				if err := v2store.RecordSpaceCreated(tx, principal, bindingID, fp, ownerID, v2store.NowMs()); err != nil {
					return v2store.ExecOutcome{}, err
				}
			}
			return v2store.ExecOutcome{
				Decision:   v2store.DecisionApplied,
				TargetType: "binding",
				TargetID:   bindingID,
			}, nil
		},
	)
	if err != nil {
		v.restoreProof(*body.Proof)
		switch {
		case errors.Is(err, v2store.ErrKeyConflict):
			writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		case errors.Is(err, v2store.ErrBindingExists):
			writeV2Error(w, http.StatusConflict, "binding_exists")
		case errors.Is(err, v2store.ErrInvalidGrants):
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "grants", "invalid grant set")
		default:
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
		}
		return
	}
	if receipt.Replayed {
		v.respondBindingReplay(w, id, bindingID, mode)
		return
	}

	fresh, err := v.store.GetBinding(bindingID)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	w.Header().Set("ETag", fmt.Sprintf(`"%d"`, fresh.Revision))
	writeV2JSON(w, http.StatusCreated, v2Envelope{Data: bindingCreateView(fresh, mode)})
}

// HostOrManagerIsolatedPrincipal picks the stable principal used for an
// isolated binding: manager principal for explicit managers, unbound-host
// principal for host self-isolation.
func HostOrManagerIsolatedPrincipal(id *v2Identity, hostID, subjectDigest string) string {
	if id.kind == "admin" {
		return id.principalKey()
	}
	return v2store.UnboundHostPrincipal(hostID, subjectDigest)
}

func (v *V2Service) respondBindingReplay(w http.ResponseWriter, id *v2Identity, bindingID, mode string) {
	fresh, err := v.store.GetBinding(bindingID)
	if errors.Is(err, v2store.ErrNotFound) {
		// A recorded receipt whose target no longer exists must not fabricate
		// a success or trigger a new write.
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if id.kind == "admin" && !id.managesSpace(fresh.OwnerID) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	w.Header().Set("ETag", fmt.Sprintf(`"%d"`, fresh.Revision))
	w.Header().Set("Idempotency-Replayed", "true")
	writeV2JSON(w, http.StatusCreated, v2Envelope{Data: bindingCreateView(fresh, mode)})
}

func bindingStatus(b *v2store.BindingRow) string {
	if b.RevokedMs.Valid {
		return "revoked"
	}
	return "active"
}

func bindingCreateView(b *v2store.BindingRow, mode string) map[string]any {
	data := map[string]any{
		"binding_id": b.BindingID,
		"owner_id":   b.OwnerID,
		"status":     bindingStatus(b),
		"revision":   b.Revision,
		"mode":       mode,
	}
	if b.RevokedMs.Valid {
		data["revoked_at"] = msToRFC3339(b.RevokedMs.Int64)
	}
	return data
}

// validateGrantInputsForSpace validates and normalizes the incoming complete
// grant set against the target space before any write happens.
func (v *V2Service) validateGrantInputsForSpace(ownerID string, src []v2GrantBody, w http.ResponseWriter) ([]v2store.GrantInput, bool) {
	grants := make([]v2store.GrantInput, 0, len(src))
	seen := map[string]struct{}{}
	defaultCount := 0
	for _, g := range src {
		if strings.TrimSpace(g.AlbumID) == "" {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "grants", "empty album_id")
			return nil, false
		}
		if _, dup := seen[g.AlbumID]; dup {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "grants", "duplicate album")
			return nil, false
		}
		seen[g.AlbumID] = struct{}{}
		scopes := "[]"
		if g.Scopes != nil {
			raw := strings.TrimSpace(*g.Scopes)
			if !strings.HasPrefix(raw, "[") {
				writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "grants", "scopes must be a JSON string array")
				return nil, false
			}
			var list []string
			if err := json.Unmarshal([]byte(raw), &list); err != nil {
				writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "grants", "scopes must be a JSON string array")
				return nil, false
			}
			for _, s := range list {
				if strings.TrimSpace(s) == "" {
					writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "grants", "scopes must not contain empty entries")
					return nil, false
				}
			}
			norm, _ := json.Marshal(list)
			scopes = string(norm)
		}
		if g.IsDefault {
			defaultCount++
		}
		if _, err := v.store.GetCharacterByAlbum(ownerID, g.AlbumID); errors.Is(err, v2store.ErrNotFound) {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "grants", "album not in target space")
			return nil, false
		} else if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return nil, false
		}
		grants = append(grants, v2store.GrantInput{AlbumID: g.AlbumID, Scopes: scopes, IsDefault: g.IsDefault})
	}
	if defaultCount > 1 {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "grants", "at most one default album")
		return nil, false
	}
	return grants, true
}

func (v *V2Service) handlePutBindingUpdate(w http.ResponseWriter, r *http.Request, id *v2Identity, key, bindingID, ifMatch string, body *v2BindingBody) {
	existing, err := v.store.GetBinding(bindingID)
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if id.kind != "admin" {
		if id.kind == "host" && id.binding.BindingID == existing.BindingID {
			writeV2Error(w, http.StatusForbidden, "forbidden")
		} else {
			writeV2Error(w, http.StatusNotFound, "not_found")
		}
		return
	}
	if !id.managesSpace(existing.OwnerID) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	etagRev, okETag := parseETag(ifMatch)
	versionCond := ifMatch
	if okETag {
		versionCond = strconv.FormatInt(etagRev, 10)
	}
	fp := v2store.Fingerprint("PUT", "/v2/me/bindings/"+existing.BindingID, canonicalJSON(body), versionCond)

	// Replay probe precedes version precondition checks: replays return the
	// recorded decision with the latest visible state and never restore access.
	_, replayed, err := v.store.LookupReceipt(id.principalKey(), key, fp)
	if errors.Is(err, v2store.ErrKeyConflict) {
		writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	isRevoke := false
	var action string
	var grants []v2store.GrantInput
	if !replayed {
		if !okETag {
			writeV2Error(w, http.StatusPreconditionFailed, "revision_conflict")
			return
		}
		if etagRev != existing.Revision {
			writeV2Error(w, http.StatusPreconditionFailed, "revision_conflict")
			return
		}
		if existing.RevokedMs.Valid {
			writeV2Error(w, http.StatusConflict, "binding_revoked")
			return
		}
		if body.Mode != nil || body.Proof != nil {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "mode", "binding mode/proof cannot be changed on update")
			return
		}
		if body.Status != nil {
			if *body.Status != "revoked" {
				writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "status", "only revoked updates are supported")
				return
			}
			if body.Grants != nil {
				writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "grants", "cannot combine grant replacement with revocation")
				return
			}
			isRevoke = true
			action = "binding.revoke"
		} else {
			if body.Grants == nil {
				writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "grants", "full grant set required")
				return
			}
			var ok bool
			grants, ok = v.validateGrantInputsForSpace(existing.OwnerID, *body.Grants, w)
			if !ok {
				return
			}
			action = "binding.grants.replace"
		}
	} else {
		// Replays of an update use the body shape to label the action; the
		// stored receipt is never re-executed.
		if body.Status != nil && *body.Status == "revoked" {
			isRevoke = true
		}
		action = "binding.grants.replace"
		if isRevoke {
			action = "binding.revoke"
		}
	}

	receipt, err := v.store.RunIdempotent(
		v2store.IdempotentOp{
			PrincipalKey:   id.principalKey(),
			IdempotencyKey: key,
			Action:         action,
			Fingerprint:    fp,
			Source:         "http",
		},
		func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
			if isRevoke {
				if _, err := v.store.RevokeBinding(tx, existing.OwnerID, existing.BindingID, etagRev); err != nil {
					return v2store.ExecOutcome{}, err
				}
				return v2store.ExecOutcome{
					Decision:   v2store.DecisionApplied,
					TargetType: "binding",
					TargetID:   existing.BindingID,
					ResultCode: "revoked",
				}, nil
			}
			if _, err := v.store.ReplaceGrants(tx, existing.OwnerID, existing.BindingID, etagRev, grants); err != nil {
				return v2store.ExecOutcome{}, err
			}
			return v2store.ExecOutcome{
				Decision:   v2store.DecisionApplied,
				TargetType: "binding",
				TargetID:   existing.BindingID,
			}, nil
		},
	)
	switch {
	case errors.Is(err, v2store.ErrKeyConflict):
		writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		return
	case errors.Is(err, v2store.ErrRevisionConflict):
		writeV2Error(w, http.StatusPreconditionFailed, "revision_conflict")
		return
	case errors.Is(err, v2store.ErrBindingRevoked):
		writeV2Error(w, http.StatusConflict, "binding_revoked")
		return
	case errors.Is(err, v2store.ErrInvalidGrants):
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "grants", "invalid grant set")
		return
	case errors.Is(err, v2store.ErrNotFound):
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	case err != nil:
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if receipt.Replayed {
		w.Header().Set("Idempotency-Replayed", "true")
	}

	fresh, err := v.store.GetBinding(existing.BindingID)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	w.Header().Set("ETag", fmt.Sprintf(`"%d"`, fresh.Revision))
	if fresh.RevokedMs.Valid {
		pending, err := v.store.CountPendingDeliveries(fresh.BindingID)
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return
		}
		writeV2JSON(w, http.StatusOK, v2Envelope{Data: map[string]any{
			"binding_id":    fresh.BindingID,
			"status":        "revoked",
			"revision":      fresh.Revision,
			"revoked_at":    msToRFC3339(fresh.RevokedMs.Int64),
			"pending_count": pending,
		}})
		return
	}
	liveGrants, err := v.store.ListLiveGrants(fresh.BindingID)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeV2JSON(w, http.StatusOK, v2Envelope{Data: map[string]any{
		"binding_id": fresh.BindingID,
		"owner_id":   fresh.OwnerID,
		"status":     "active",
		"revision":   fresh.Revision,
		"grants":     grantViews(liveGrants),
	}})
}
