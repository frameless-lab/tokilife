package manage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func readFileIfExists(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return raw, err
}

// ---- stage 3 Core extension (host R01, R05, R06, receipts, fault injection) --

type stage3GrantState struct {
	AlbumID   string
	Scopes    []string
	IsDefault bool
	Revision  int64
	Revoked   bool
}

type stage3BindingState struct {
	BindingID string
	SpaceID   string
	HostLabel string
	Status    string
	Revision  int64
	Grants    []stage3GrantState
}

type stage3ProofState struct {
	Value     string
	BindingID string
	SpaceID   string
	Expires   time.Time
	Consumed  bool
	Voided    bool
}

type stage3R06Receipt struct {
	Fingerprint string
	Status      int
	Body        []byte
	Headers     map[string]string
}

type stage3CoreExt struct {
	core *stage2Core

	mu               sync.Mutex
	bindings         map[string]*stage3BindingState
	hostBound        string // binding id for the configured host token
	proofs           map[string]*stage3ProofState
	proofByKey       map[string]string // idempotency key -> proof value (first issue)
	proofReceipts    map[string]stage3R06Receipt
	r06Receipts      map[string]*stage3R06Receipt
	nextBinding      int
	nextProof        int
	proofTTL         time.Duration
	r05Calls         int
	r06Calls         int
	r06Keys          []string
	r05Keys          []string
	issuedProofs     []string
	dropR05After     int
	dropR06After     int
	dropR06Before    int
	alwaysFailR06    bool
	beforeR06Create  func()
	beforeR06Update  func()
	managerSpaceID   string
	allowOtherSpaces bool
}

func newStage3Core(t *testing.T, core *stage2Core) *stage3CoreExt {
	t.Helper()
	ext := &stage3CoreExt{
		core:           core,
		bindings:       map[string]*stage3BindingState{},
		proofs:         map[string]*stage3ProofState{},
		proofByKey:     map[string]string{},
		proofReceipts:  map[string]stage3R06Receipt{},
		r06Receipts:    map[string]*stage3R06Receipt{},
		proofTTL:       5 * time.Minute,
		managerSpaceID: testSpaceID,
	}
	core.stage3 = ext
	return ext
}

func (e *stage3CoreExt) addBinding(bindingID, spaceID, hostLabel, status string, revision int64, grants []stage3GrantState) {
	e.mu.Lock()
	defer e.mu.Unlock()
	cp := make([]stage3GrantState, len(grants))
	copy(cp, grants)
	e.bindings[bindingID] = &stage3BindingState{
		BindingID: bindingID, SpaceID: spaceID, HostLabel: hostLabel, Status: status, Revision: revision, Grants: cp,
	}
	e.hostBound = bindingID
}

func (e *stage3CoreExt) clearProofs() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.proofs = map[string]*stage3ProofState{}
}

func (e *stage3CoreExt) binding(bindingID string) *stage3BindingState {
	e.mu.Lock()
	defer e.mu.Unlock()
	b := e.bindings[bindingID]
	if b == nil {
		return nil
	}
	cp := *b
	cp.Grants = append([]stage3GrantState(nil), b.Grants...)
	return &cp
}

func (e *stage3CoreExt) liveGrantsLocked(b *stage3BindingState) []stage3GrantState {
	out := make([]stage3GrantState, 0, len(b.Grants))
	for _, g := range b.Grants {
		if !g.Revoked {
			out = append(out, g)
		}
	}
	return out
}

func scopeString(list []string) string {
	if list == nil {
		list = []string{}
	}
	raw, _ := json.Marshal(list)
	return string(raw)
}

func grantViewsFromState(grants []stage3GrantState, includeRevoked bool) []map[string]any {
	out := make([]map[string]any, 0, len(grants))
	for _, g := range grants {
		if g.Revoked && !includeRevoked {
			continue
		}
		item := map[string]any{
			"album_id": g.AlbumID, "scopes": scopeString(g.Scopes), "is_default": g.IsDefault, "revision": g.Revision,
		}
		if g.Revoked {
			item["revoked_at"] = "2026-12-18T09:00:00Z"
		}
		out = append(out, item)
	}
	return out
}

func (e *stage3CoreExt) writeErr(w http.ResponseWriter, status int, code string) {
	writeTestJSON(w, status, fmt.Sprintf(`{"error":{"code":%q}}`, code))
}

func (e *stage3CoreExt) validateGrantsLocked(spaceID string, raw []v2GrantRequest) string {
	albums := map[string]bool{}
	seen := map[string]bool{}
	defaults := 0
	for _, g := range raw {
		if g.AlbumID == "" || seen[g.AlbumID] {
			return "invalid_argument"
		}
		seen[g.AlbumID] = true
		if al := e.core.albums[g.AlbumID]; al == nil {
			return "invalid_argument"
		}
		// All stage-3 test albums live in the manager space; album space is
		// tracked via characters.
		okAlbum := false
		for _, ch := range e.core.chars {
			if aid, _ := ch["album_id"].(string); aid == g.AlbumID {
				if sid, _ := ch["space_id"].(string); sid == spaceID {
					okAlbum = true
				}
			}
		}
		if !okAlbum {
			return "invalid_argument"
		}
		albums[g.AlbumID] = true
		var scopes []string
		if err := json.Unmarshal([]byte(g.Scopes), &scopes); err != nil {
			return "invalid_argument"
		}
		if len(scopes) == 0 {
			return "invalid_argument"
		}
		for _, s := range scopes {
			if s != "read" && s != "share" && s != "request" && s != "deliver" && s != "request_image" {
				return "invalid_argument"
			}
		}
		if g.IsDefault {
			defaults++
		}
	}
	if len(seen) == 0 || defaults > 1 {
		return "invalid_argument"
	}
	return ""
}

func (e *stage3CoreExt) handle(w http.ResponseWriter, r *http.Request, bodyText string) bool {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	isHost := token == e.core.hostToken
	isManager := token == e.core.managerToken
	if r.URL.Path == "/v2/me" && r.Method == http.MethodGet && isHost {
		e.handleHostMe(w)
		return true
	}
	if r.URL.Path == "/v2/me" && r.Method == http.MethodGet && isManager {
		e.handleAdminMe(w)
		return true
	}
	if r.URL.Path == "/v2/me/binding-proofs" && r.Method == http.MethodPost && isHost {
		e.handleR05(w, r, bodyText)
		return true
	}
	if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v2/me/bindings/") && isManager {
		e.handleR06(w, r, bodyText)
		return true
	}
	if r.URL.Path == "/v2/me" || strings.HasPrefix(r.URL.Path, "/v2/me/bindings") || r.URL.Path == "/v2/me/binding-proofs" {
		if token == "" {
			e.writeErr(w, http.StatusUnauthorized, "authentication_required")
		} else {
			e.writeErr(w, http.StatusForbidden, "forbidden")
		}
		return true
	}
	return false
}

func (e *stage3CoreExt) charsForSpace(spaceID string) []map[string]any {
	ids := make([]string, 0, len(e.core.chars))
	for id, ch := range e.core.chars {
		if sid, _ := ch["space_id"].(string); sid == spaceID {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, e.core.chars[id])
	}
	return out
}

func (e *stage3CoreExt) handleAdminMe(w http.ResponseWriter) {
	e.mu.Lock()
	defer e.mu.Unlock()
	bindingViews := make([]map[string]any, 0, len(e.bindings))
	for _, b := range e.bindings {
		bindingViews = append(bindingViews, map[string]any{
			"binding_id": b.BindingID, "space_id": b.SpaceID, "host_label": b.HostLabel,
			"status": b.Status, "revision": b.Revision, "granted_at": "2026-12-18T00:00:00Z",
			"grants": grantViewsFromState(b.Grants, true), "pending_count": 0,
		})
	}
	sort.Slice(bindingViews, func(i, j int) bool {
		return bindingViews[i]["binding_id"].(string) < bindingViews[j]["binding_id"].(string)
	})
	payload := map[string]any{"data": map[string]any{
		"identity": map[string]any{
			"type": "admin", "manager_id": e.core.managerID, "owner_id": e.managerSpaceID,
			"space_ids": []string{e.managerSpaceID},
		},
		"characters": e.charsForSpace(e.managerSpaceID), "bindings": bindingViews, "next_cursor": "",
	}}
	writeTestJSON(w, http.StatusOK, mustJSON(payload))
}

func (e *stage3CoreExt) handleHostMe(w http.ResponseWriter) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var b *stage3BindingState
	if e.hostBound != "" {
		b = e.bindings[e.hostBound]
	}
	if b == nil || b.Status != "active" {
		e.writeErr(w, http.StatusForbidden, "binding_required")
		return
	}
	live := e.liveGrantsLocked(b)
	byAlbum := map[string]stage3GrantState{}
	for _, g := range live {
		byAlbum[g.AlbumID] = g
	}
	chars := e.charsForSpace(b.SpaceID)
	hostChars := make([]map[string]any, 0, len(chars))
	albumIDs := make([]string, 0, len(chars))
	for _, ch := range chars {
		item := map[string]any{}
		for k, v := range ch {
			item[k] = v
		}
		aid, _ := ch["album_id"].(string)
		if g, ok := byAlbum[aid]; ok && aid != "" {
			item["scopes"] = scopeString(g.Scopes)
			item["is_default"] = g.IsDefault
			albumIDs = append(albumIDs, aid)
		}
		hostChars = append(hostChars, item)
	}
	sort.Strings(albumIDs)
	payload := map[string]any{"data": map[string]any{
		"identity": map[string]any{
			"type": "host", "binding_id": b.BindingID, "host_label": b.HostLabel,
			"subject_hint": "host-subject", "album_ids": albumIDs, "status": b.Status, "revision": b.Revision,
		},
		"characters": hostChars,
	}}
	writeTestJSON(w, http.StatusOK, mustJSON(payload))
}

func (e *stage3CoreExt) handleR05(w http.ResponseWriter, r *http.Request, bodyText string) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		e.writeErr(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.r05Calls++
	e.r05Keys = append(e.r05Keys, key)
	if e.hostBound != "" {
		e.writeErr(w, http.StatusConflict, "binding_exists")
		return
	}
	if rec, ok := e.proofReceipts[key]; ok {
		if rec.Fingerprint != bodyText {
			e.writeErr(w, http.StatusConflict, "key_conflict")
			return
		}
		proofVal := e.proofByKey[key]
		proof := e.proofs[proofVal]
		bindingID := ""
		if proof != nil {
			bindingID = proof.BindingID
		}
		if bindingID == "" {
			var stored map[string]map[string]any
			_ = json.Unmarshal(rec.Body, &stored)
			if d, ok := stored["data"]; ok {
				bindingID, _ = d["binding_id"].(string)
			}
		}
		w.Header().Set("Idempotency-Replayed", "true")
		writeTestJSON(w, http.StatusCreated, mustJSON(map[string]any{"data": map[string]any{
			"binding_id": bindingID, "proof": nil,
		}}))
		return
	}
	var body struct {
		Intent        string `json:"intent"`
		TargetSpaceID string `json:"target_space_id"`
	}
	if err := json.Unmarshal([]byte(bodyText), &body); err != nil || body.Intent != "link" || body.TargetSpaceID == "" {
		e.writeErr(w, http.StatusUnprocessableEntity, "invalid_argument")
		return
	}
	e.nextBinding++
	bindingID := fmt.Sprintf("b%032x", e.nextBinding)
	e.nextProof++
	proofValue := fmt.Sprintf("proofsecret%024x", e.nextProof)
	for _, p := range e.proofs {
		if !p.Consumed {
			p.Voided = true
		}
	}
	expires := time.Now().UTC().Add(e.proofTTL)
	e.proofs[proofValue] = &stage3ProofState{
		Value: proofValue, BindingID: bindingID, SpaceID: body.TargetSpaceID, Expires: expires,
	}
	e.proofByKey[key] = proofValue
	e.issuedProofs = append(e.issuedProofs, proofValue)
	resp := map[string]any{"data": map[string]any{
		"proof": proofValue, "binding_id": bindingID, "expires_at": expires.Format(time.RFC3339),
	}}
	respBytes, _ := json.Marshal(resp)
	e.proofReceipts[key] = stage3R06Receipt{Fingerprint: bodyText, Status: http.StatusCreated, Body: respBytes}
	if e.dropR05After > 0 {
		e.dropR05After--
		e.writeErr(w, http.StatusBadGateway, "upstream_response_lost")
		return
	}
	writeTestJSON(w, http.StatusCreated, string(respBytes))
}

type stage3R06Body struct {
	Proof  string           `json:"proof"`
	Mode   string           `json:"mode"`
	Grants []v2GrantRequest `json:"grants"`
}

func (e *stage3CoreExt) handleR06(w http.ResponseWriter, r *http.Request, bodyText string) {
	bindingID := strings.TrimPrefix(r.URL.Path, "/v2/me/bindings/")
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		e.writeErr(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	e.mu.Lock()
	e.r06Calls++
	e.r06Keys = append(e.r06Keys, key)
	if e.alwaysFailR06 {
		e.mu.Unlock()
		e.writeErr(w, http.StatusServiceUnavailable, "service_unavailable")
		return
	}
	cond := ""
	if v := strings.TrimSpace(r.Header.Get("If-None-Match")); v != "" {
		cond = "If-None-Match:" + v
	}
	if v := strings.TrimSpace(r.Header.Get("If-Match")); v != "" {
		cond = "If-Match:" + v
	}
	fp := r.Method + " " + r.URL.Path + "\x00" + bodyText + "\x00" + cond
	if rec, ok := e.r06Receipts[key]; ok {
		if rec.Fingerprint != fp {
			e.mu.Unlock()
			e.writeErr(w, http.StatusConflict, "key_conflict")
			return
		}
		status := rec.Status
		body := append([]byte(nil), rec.Body...)
		headers := map[string]string{}
		for k, v := range rec.Headers {
			headers[k] = v
		}
		e.mu.Unlock()
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.Header().Set("Idempotency-Replayed", "true")
		writeTestJSON(w, status, string(body))
		return
	}
	if e.dropR06Before > 0 {
		e.dropR06Before--
		e.mu.Unlock()
		e.writeErr(w, http.StatusBadGateway, "upstream_response_lost")
		return
	}
	if r.Header.Get("If-None-Match") == "*" {
		var body stage3R06Body
		if err := json.Unmarshal([]byte(bodyText), &body); err != nil {
			e.mu.Unlock()
			e.writeErr(w, http.StatusBadRequest, "invalid_argument")
			return
		}
		hook := e.beforeR06Create
		e.beforeR06Create = nil
		if hook != nil {
			hook()
		}
		proof := e.proofs[body.Proof]
		if proof == nil || proof.Consumed || proof.Voided || time.Now().UTC().After(proof.Expires) {
			e.mu.Unlock()
			e.writeErr(w, http.StatusForbidden, "proof_invalid")
			return
		}
		if proof.BindingID != bindingID {
			e.mu.Unlock()
			e.writeErr(w, http.StatusForbidden, "proof_target_mismatch")
			return
		}
		if proof.SpaceID != e.managerSpaceID {
			e.mu.Unlock()
			e.writeErr(w, http.StatusForbidden, "proof_target_mismatch")
			return
		}
		if e.hostBound != "" {
			e.mu.Unlock()
			e.writeErr(w, http.StatusConflict, "binding_exists")
			return
		}
		if msg := e.validateGrantsLocked(proof.SpaceID, body.Grants); msg != "" {
			e.mu.Unlock()
			e.writeErr(w, http.StatusUnprocessableEntity, msg)
			return
		}
		proof.Consumed = true
		grants := make([]stage3GrantState, 0, len(body.Grants))
		for _, g := range body.Grants {
			var scopes []string
			_ = json.Unmarshal([]byte(g.Scopes), &scopes)
			grants = append(grants, stage3GrantState{AlbumID: g.AlbumID, Scopes: scopes, IsDefault: g.IsDefault, Revision: 1})
		}
		e.bindings[bindingID] = &stage3BindingState{
			BindingID: bindingID, SpaceID: proof.SpaceID, HostLabel: "test-instance",
			Status: "active", Revision: 1, Grants: grants,
		}
		e.hostBound = bindingID
		payload, _ := json.Marshal(map[string]any{"data": map[string]any{
			"binding_id": bindingID, "owner_id": proof.SpaceID, "status": "active", "revision": 1, "mode": "link",
		}})
		headers := map[string]string{"ETag": `"1"`}
		e.r06Receipts[key] = &stage3R06Receipt{Fingerprint: fp, Status: http.StatusCreated, Body: payload, Headers: headers}
		drop := e.dropR06After > 0
		if drop {
			e.dropR06After--
		}
		e.mu.Unlock()
		if drop {
			e.writeErr(w, http.StatusBadGateway, "upstream_response_lost")
			return
		}
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		writeTestJSON(w, http.StatusCreated, string(payload))
		return
	}
	// update with If-Match
	var body struct {
		Grants []v2GrantRequest `json:"grants"`
	}
	if err := json.Unmarshal([]byte(bodyText), &body); err != nil {
		e.mu.Unlock()
		e.writeErr(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	if e.beforeR06Update != nil {
		hook := e.beforeR06Update
		e.beforeR06Update = nil
		hook()
	}
	b := e.bindings[bindingID]
	if b == nil {
		e.mu.Unlock()
		e.writeErr(w, http.StatusNotFound, "not_found")
		return
	}
	if b.Status != "active" {
		e.mu.Unlock()
		e.writeErr(w, http.StatusConflict, "binding_revoked")
		return
	}
	wantRev := fmt.Sprintf(`"%d"`, b.Revision)
	if strings.TrimSpace(r.Header.Get("If-Match")) != wantRev {
		e.mu.Unlock()
		e.writeErr(w, http.StatusPreconditionFailed, "revision_conflict")
		return
	}
	if msg := e.validateGrantsLocked(b.SpaceID, body.Grants); msg != "" {
		e.mu.Unlock()
		e.writeErr(w, http.StatusUnprocessableEntity, msg)
		return
	}
	b.Revision++
	for i := range b.Grants {
		b.Grants[i].Revoked = true
	}
	for _, g := range body.Grants {
		var scopes []string
		_ = json.Unmarshal([]byte(g.Scopes), &scopes)
		b.Grants = append(b.Grants, stage3GrantState{AlbumID: g.AlbumID, Scopes: scopes, IsDefault: g.IsDefault, Revision: b.Revision})
	}
	live := e.liveGrantsLocked(b)
	payload, _ := json.Marshal(map[string]any{"data": map[string]any{
		"binding_id": bindingID, "owner_id": b.SpaceID, "status": "active", "revision": b.Revision,
		"grants": grantViewsFromState(live, false),
	}})
	headers := map[string]string{"ETag": fmt.Sprintf(`"%d"`, b.Revision)}
	e.r06Receipts[key] = &stage3R06Receipt{Fingerprint: fp, Status: http.StatusOK, Body: payload, Headers: headers}
	drop := e.dropR06After > 0
	if drop {
		e.dropR06After--
	}
	e.mu.Unlock()
	if drop {
		e.writeErr(w, http.StatusBadGateway, "upstream_response_lost")
		return
	}
	for k, v := range headers {
		w.Header().Set(k, v)
	}
	writeTestJSON(w, http.StatusOK, string(payload))
}

// ---- stage 3 fixture (real manage server + fake DSH host poller) -----------

type stage3Fixture struct {
	t      *testing.T
	root   string
	core   *stage2Core
	ext    *stage3CoreExt
	ts     *httptest.Server
	holder *atomic.Value
	srv    *Server
	clock  *testClock
	logs   *syncBuffer
	host   *stage3FakeHost
}

func newStage3Fixture(t *testing.T) *stage3Fixture {
	t.Helper()
	root := t.TempDir()
	clock := &testClock{now: time.Now().UTC()}
	core := newStage2Core(t)
	ext := newStage3Core(t, core)
	managerFile := filepath.Join(root, "v2_manager.local.json")
	installationsFile := filepath.Join(root, "manage_installations.json")
	writeJSON(t, managerFile, map[string]any{
		"manager_id": testManagerID, "space_id": testSpaceID,
		"token_env": "TEST_MANAGE_MANAGER_TOKEN", "token": testManagerToken,
	})
	writeJSON(t, installationsFile, InstallationsFile{Installations: []Installation{{
		InstanceID: testInstanceID, CoreBaseURL: core.ts.URL, SpaceID: testSpaceID, InstanceSecret: testInstanceSecret,
	}}})
	holder := &atomic.Value{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		holder.Load().(http.Handler).ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	logs := &syncBuffer{}
	cfg := &Config{
		Listen: ts.Listener.Addr().String(), PublicBaseURL: ts.URL, CoreBaseURL: core.ts.URL,
		SpaceID: testSpaceID, ManagerCredentialFile: managerFile, InstallationsFile: installationsFile,
	}
	srv, err := New(cfg, Options{
		Now: clock.Now, Logger: newTestLogger(logs),
		HostCheckTimeout: 700 * time.Millisecond, HandoffTimeout: 1500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	holder.Store(srv.Handler())
	return &stage3Fixture{t: t, root: root, core: core, ext: ext, ts: ts, holder: holder, srv: srv, clock: clock, logs: logs}
}

func (fx *stage3Fixture) do(method, path string, body []byte, headers map[string]string) (*http.Response, []byte) {
	fx.t.Helper()
	req, err := http.NewRequest(method, fx.ts.URL+path, bytes.NewReader(body))
	if err != nil {
		fx.t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		fx.t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, raw
}

func (fx *stage3Fixture) session() (cookie, csrf string) {
	fx.t.Helper()
	body, _ := json.Marshal(map[string]any{"core_base_url": fx.core.ts.URL, "space_id": testSpaceID})
	headers := signRequestHeaders(http.MethodPost, internalTicketPath, testInstanceSecret, body, fx.clock.Now(), randomNonce())
	headers["X-Tokilife-Instance"] = testInstanceID
	resp, raw := fx.do(http.MethodPost, internalTicketPath, body, headers)
	if resp.StatusCode != http.StatusCreated {
		fx.t.Fatalf("ticket: %d %s", resp.StatusCode, raw)
	}
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	entryURL, _ := out["entry_url"].(string)
	fxResp, fxRaw := fx.do(http.MethodGet, strings.TrimPrefix(entryURL, fx.ts.URL), nil, nil)
	if fxResp.StatusCode != http.StatusSeeOther {
		fx.t.Fatalf("redeem: %d %s", fxResp.StatusCode, fxRaw)
	}
	c := sessionCookieFrom(fxResp)
	if c == nil {
		fx.t.Fatal("no session cookie")
	}
	pageResp, pageRaw := fx.do(http.MethodGet, "/manage", nil, map[string]string{"Cookie": manageCookieName + "=" + c.Value})
	if pageResp.StatusCode != http.StatusOK {
		fx.t.Fatalf("page: %d %s", pageResp.StatusCode, pageRaw)
	}
	return c.Value, extractCSRF(fx.t, pageRaw)
}

func (fx *stage3Fixture) writeHeaders(cookie, csrf string) map[string]string {
	return map[string]string{
		"Cookie": manageCookieName + "=" + cookie, "Origin": fx.ts.URL,
		"Sec-Fetch-Site": "same-origin", "X-Tokilife-CSRF": csrf,
	}
}

func (fx *stage3Fixture) startHost() *stage3FakeHost {
	if fx.host == nil {
		fx.host = &stage3FakeHost{fx: fx, stop: make(chan struct{})}
		fx.host.wg.Add(1)
		go fx.host.loop()
		fx.t.Cleanup(fx.host.stopHost)
	}
	return fx.host
}

func (fx *stage3Fixture) currentCoreViews(bindingID string) map[string]any {
	req, _ := http.NewRequest(http.MethodGet, fx.core.ts.URL+"/v2/me", nil)
	req.Header.Set("Authorization", "Bearer "+testManagerToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fx.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	data, _ := out["data"].(map[string]any)
	list, _ := data["bindings"].([]any)
	for _, item := range list {
		m, _ := item.(map[string]any)
		if m["binding_id"] == bindingID {
			return m
		}
	}
	return nil
}

// stage3FakeHost mimics the DSH plugin handoff worker over signed HTTP.
type stage3FakeHost struct {
	fx   *stage3Fixture
	stop chan struct{}
	wg   sync.WaitGroup
	once sync.Once
}

func (h *stage3FakeHost) stopHost() {
	h.once.Do(func() { close(h.stop) })
	h.wg.Wait()
}

func (h *stage3FakeHost) signedDo(method, path string, body []byte) (int, []byte, error) {
	headers := signRequestHeaders(method, path, testInstanceSecret, body, h.fx.clock.Now(), randomNonce())
	headers["X-Tokilife-Instance"] = testInstanceID
	headers["Content-Type"] = "application/json"
	req, err := http.NewRequest(method, h.fx.ts.URL+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw, nil
}

func (h *stage3FakeHost) coreCall(method, path, token string, body []byte, headers map[string]string) (int, []byte, error) {
	req, err := http.NewRequest(method, h.fx.core.ts.URL+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw, nil
}

func (h *stage3FakeHost) execute(task map[string]any) map[string]any {
	taskID, _ := task["task_id"].(string)
	kind, _ := task["kind"].(string)
	out := map[string]any{"task_id": taskID, "kind": kind}
	if kind == "host_check" {
		status, raw, err := h.coreCall(http.MethodGet, "/v2/me", testHostToken, nil, nil)
		if err != nil {
			out["ok"] = false
			out["code"] = "core_unavailable"
			return out
		}
		var body map[string]map[string]any
		_ = json.Unmarshal(raw, &body)
		if status == 200 && body["data"] != nil {
			data := body["data"]
			identity, _ := data["identity"].(map[string]any)
			if identity["type"] == "host" {
				rev, _ := identity["revision"].(float64)
				out["ok"] = true
				out["state"] = "bound"
				out["binding"] = map[string]any{
					"binding_id": identity["binding_id"], "revision": int64(rev),
				}
				return out
			}
		}
		var eb map[string]map[string]any
		_ = json.Unmarshal(raw, &eb)
		code := ""
		if eb["error"] != nil {
			code, _ = eb["error"]["code"].(string)
		}
		if status == 403 && code == "binding_required" {
			out["ok"] = true
			out["state"] = "unbound"
			return out
		}
		out["ok"] = false
		out["code"] = code
		if out["code"] == "" {
			out["code"] = "host_check_rejected"
		}
		return out
	}
	// proof_create
	key, _ := task["idempotency_key"].(string)
	body, _ := json.Marshal(map[string]any{"intent": "link", "target_space_id": task["target_space_id"]})
	status, raw, err := h.coreCall(http.MethodPost, "/v2/me/binding-proofs", testHostToken, body, map[string]string{"Idempotency-Key": key})
	if err != nil {
		out["ok"] = false
		out["code"] = "core_unavailable"
		return out
	}
	var resp map[string]map[string]any
	_ = json.Unmarshal(raw, &resp)
	data := resp["data"]
	if status == 201 && data != nil {
		if proof, ok := data["proof"].(string); ok && strings.TrimSpace(proof) != "" {
			out["ok"] = true
			out["proof"] = proof
			out["binding_id"], _ = data["binding_id"].(string)
			out["expires_at"], _ = data["expires_at"].(string)
			return out
		}
		out["ok"] = false
		out["code"] = "proof_unavailable"
		out["binding_id"], _ = data["binding_id"].(string)
		return out
	}
	code := ""
	if resp["error"] != nil {
		code, _ = resp["error"]["code"].(string)
	}
	if status >= 500 || status == 408 || status == 429 {
		out["ok"] = false
		out["code"] = "core_unavailable"
		return out
	}
	out["ok"] = false
	out["code"] = code
	if out["code"] == "" {
		out["code"] = "r05_rejected"
	}
	return out
}

func (h *stage3FakeHost) loop() {
	defer h.wg.Done()
	for {
		select {
		case <-h.stop:
			return
		default:
		}
		body, _ := json.Marshal(map[string]any{"wait_ms": 200, "core_base_url": h.fx.core.ts.URL, "space_id": testSpaceID})
		status, raw, err := h.signedDo(http.MethodPost, internalHandoffPollPath, body)
		if err != nil || status != http.StatusOK {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		var out struct {
			Task map[string]any `json:"task"`
		}
		_ = json.Unmarshal(raw, &out)
		if out.Task == nil {
			continue
		}
		result := h.execute(out.Task)
		resultBody, _ := json.Marshal(result)
		for attempt := 0; attempt < 10; attempt++ {
			select {
			case <-h.stop:
				return
			default:
			}
			st, rraw, err := h.signedDo(http.MethodPost, internalHandoffResultPath, resultBody)
			if err == nil && st == http.StatusOK {
				break
			}
			if err == nil && st >= 400 && st < 500 {
				break
			}
			_ = rraw
			time.Sleep(30 * time.Millisecond)
		}
	}
}

func decodeMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode json: %v (%s)", err, raw)
	}
	return out
}

func getStatus(t *testing.T, fx *stage3Fixture, headers map[string]string, albumID string) map[string]any {
	t.Helper()
	path := "/manage/api/authorization/status"
	if albumID != "" {
		path += "?album_id=" + albumID
	}
	resp, raw := fx.do(http.MethodGet, path, nil, headers)
	if resp.StatusCode != 200 {
		t.Fatalf("status: %d %s", resp.StatusCode, raw)
	}
	return decodeMap(t, raw)
}

func postConfirm(t *testing.T, fx *stage3Fixture, headers map[string]string, albumID string, confirm bool) (int, map[string]any, []byte) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"album_id": albumID, "confirm": confirm})
	h := map[string]string{}
	for k, v := range headers {
		h[k] = v
	}
	h["Content-Type"] = "application/json"
	resp, raw := fx.do(http.MethodPost, "/manage/api/authorization/confirm", body, h)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, raw
}

func postCheck(t *testing.T, fx *stage3Fixture, headers map[string]string, albumID string) map[string]any {
	t.Helper()
	body := map[string]any{}
	if albumID != "" {
		body["album_id"] = albumID
	}
	rawBody, _ := json.Marshal(body)
	h := map[string]string{}
	for k, v := range headers {
		h[k] = v
	}
	h["Content-Type"] = "application/json"
	resp, raw := fx.do(http.MethodPost, "/manage/api/authorization/check", rawBody, h)
	if resp.StatusCode != 200 {
		t.Fatalf("check: %d %s", resp.StatusCode, raw)
	}
	return decodeMap(t, raw)
}

func fastClock(t *testing.T, fx *stage3Fixture) {
	t.Helper()
	// The fake host signs with the fixture clock, so keep both on real now.
	now := time.Now().UTC()
	fx.clock.mu.Lock()
	fx.clock.now = now
	fx.clock.mu.Unlock()
}

const (
	stage3Char1  = "c-stage3-1"
	stage3Album1 = "a-stage3-1"
	stage3Char2  = "c-stage3-2"
	stage3Album2 = "a-stage3-2"
	stage3Char3  = "c-stage3-3"
	stage3Album3 = "a-stage3-3"
	stage3Char4  = "c-stage3-4"
	stage3Album4 = "a-stage3-4"
)

func seedStage3Albums(core *stage2Core) {
	core.addCharacter(stage3Char1, "角色一")
	core.addAlbum(stage3Char1, stage3Album1, "standalone", "Asia/Shanghai", "角色一")
	core.addCharacter(stage3Char2, "角色二")
	core.addAlbum(stage3Char2, stage3Album2, "standalone", "Asia/Shanghai", "角色二")
	core.addCharacter(stage3Char3, "角色三")
	core.addAlbum(stage3Char3, stage3Album3, "standalone", "Asia/Shanghai", "角色三")
	core.addCharacter(stage3Char4, "角色四")
	core.addAlbum(stage3Char4, stage3Album4, "standalone", "Asia/Shanghai", "角色四")
}

func assertNoSecretLeak(t *testing.T, label string, raw []byte, secrets ...string) {
	t.Helper()
	text := string(raw)
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("%s leaked secret %q in output: %s", label, secret, text)
		}
	}
}

// ---- C06: read-only grant, explicit confirmation and no writes before it ----

func TestStage3UnboundStatusRequiresConfirmAndCancelWritesNothing(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	fx.startHost()
	cookie, csrf := fx.session()
	headers := fx.writeHeaders(cookie, csrf)

	st := getStatus(t, fx, headers, stage3Album1)
	if st["host_state"] != "unbound" || st["action"] != "create_link" || st["can_confirm"] != true {
		t.Fatalf("unexpected unbound status: %v", st)
	}
	if st["instance_id"] != testInstanceID || st["core_base_url"] != fx.core.ts.URL || st["space_id"] != testSpaceID || st["scope"] != "read" || st["read_only"] != true {
		t.Fatalf("mapping fields mismatch: %v", st)
	}
	if len(st["planned_grants"].([]any)) != 1 {
		t.Fatalf("planned grants should only include target read: %v", st["planned_grants"])
	}
	if n := len(fx.core.snapshotRequests()); n != 0 {
		// host_check R01 is the only Core call before confirmation; no writes.
	}
	for _, req := range fx.core.snapshotRequests() {
		if req.method != http.MethodGet || req.path != "/v2/me" {
			t.Fatalf("before confirmation must only read host R01, got %s %s", req.method, req.path)
		}
	}
	if len(fx.ext.issuedProofs) != 0 || len(fx.ext.bindings) != 0 {
		t.Fatalf("no proof or binding before confirmation")
	}

	// explicit confirm flag is mandatory
	status, _, raw := postConfirm(t, fx, headers, stage3Album1, false)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("confirm:false must be rejected, got %d %s", status, raw)
	}
	if len(fx.ext.issuedProofs) != 0 || len(fx.ext.bindings) != 0 {
		t.Fatalf("confirm:false must not write")
	}

	// target album outside the fixed space
	status, _, _ = postConfirm(t, fx, headers, "a-not-in-space", true)
	if status != http.StatusNotFound {
		t.Fatalf("foreign album must be 404, got %d", status)
	}
}

func TestStage3ConfirmCreateReadOnlySingleInFlightAndNoSecretLeak(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	fx.startHost()
	cookie, csrf := fx.session()
	headers := fx.writeHeaders(cookie, csrf)

	// Two concurrent confirmations for the same confirmed action: only one
	// proof request and one R06 write may occur.
	type res struct {
		status int
		body   map[string]any
		raw    []byte
	}
	var wg sync.WaitGroup
	results := make(chan res, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body, _ := json.Marshal(map[string]any{"album_id": stage3Album1, "confirm": true})
			h := map[string]string{}
			for k, v := range headers {
				h[k] = v
			}
			h["Content-Type"] = "application/json"
			resp, raw := fx.do(http.MethodPost, "/manage/api/authorization/confirm", body, h)
			var out map[string]any
			_ = json.Unmarshal(raw, &out)
			results <- res{status: resp.StatusCode, body: out, raw: raw}
		}()
	}
	wg.Wait()
	close(results)
	var combined []byte
	doneCount := 0
	for r := range results {
		combined = append(combined, r.raw...)
		if r.status != http.StatusOK {
			t.Fatalf("confirm failed: %d %s", r.status, r.raw)
		}
		if op, ok := r.body["operation"].(map[string]any); ok && op["phase"] == "done" {
			doneCount++
			if op["result_known"] != true || op["outcome"] != "granted" {
				t.Fatalf("done op not known: %v", op)
			}
			grants, _ := op["grants"].([]any)
			if len(grants) != 1 {
				t.Fatalf("done grants mismatch: %v", grants)
			}
			g := grants[0].(map[string]any)
			scopes := g["scopes"].([]any)
			if g["album_id"] != stage3Album1 || len(scopes) != 1 || scopes[0] != "read" {
				t.Fatalf("target grant must be read only: %v", g)
			}
		}
	}
	if doneCount == 0 {
		t.Fatalf("no confirmation observed done state")
	}
	if len(fx.ext.r05Keys) != 1 || len(fx.ext.r06Keys) != 1 {
		t.Fatalf("duplicate in-flight proof/R06: r05=%v r06=%v", fx.ext.r05Keys, fx.ext.r06Keys)
	}
	// Locate binding and check Core state.
	var bindingID string
	fx.ext.mu.Lock()
	bindingID = fx.ext.hostBound
	b := fx.ext.bindings[bindingID]
	fx.ext.mu.Unlock()
	if b == nil || b.Revision != 1 || b.SpaceID != testSpaceID || len(b.Grants) != 1 { // #1 grant row is active; #2 none
		t.Fatalf("unexpected binding state: %+v", b)
	}
	if b.Grants[0].AlbumID != stage3Album1 || len(b.Grants[0].Scopes) != 1 || b.Grants[0].Scopes[0] != "read" || !b.Grants[0].IsDefault {
		t.Fatalf("binding grants must be target album read default: %+v", b.Grants)
	}
	// Verify R06 request carried If-None-Match:* and mode link via recorded core requests.
	var createReq *stage2CoreRequest
	for i := range fx.core.snapshotRequests() {
		req := fx.core.snapshotRequests()[i]
		if req.method == http.MethodPut && req.path == "/v2/me/bindings/"+bindingID {
			createReq = &req
		}
	}
	if createReq == nil || createReq.ifNoneMatch != "*" {
		t.Fatalf("R06 create must use If-None-Match:*: %+v", createReq)
	}
	// Re-read status: already granted read, no confirmation possible.
	st := getStatus(t, fx, headers, stage3Album1)
	if st["action"] != "already_granted" || st["can_confirm"] != false {
		t.Fatalf("bound status mismatch: %v", st)
	}
	target := st["target"].(map[string]any)
	if target["granted"] != true || target["higher"] == true {
		t.Fatalf("target read state mismatch: %v", target)
	}

	// Secret hygiene: browser responses, persisted authorization store and logs.
	secrets := append([]string{testManagerToken, testHostToken, testInstanceSecret}, fx.ext.issuedProofs...)
	secrets = append(secrets, "manage-authz-proof-", "manage-authz-r06-")
	assertNoSecretLeak(t, "confirm response", combined, secrets...)
	storeRaw, _ := readFileIfExists(filepath.Join(fx.root, authzStoreFile))
	assertNoSecretLeak(t, "authorization store", storeRaw, fx.ext.issuedProofs...)
	assertNoSecretLeak(t, "logs", []byte(fx.logs.String()), secrets...)
	// Status response must not contain proof keys/values either.
	resp, statusRaw := fx.do(http.MethodGet, "/manage/api/authorization/status?album_id="+stage3Album1, nil, headers)
	if resp.StatusCode != 200 {
		t.Fatalf("status: %s", statusRaw)
	}
	assertNoSecretLeak(t, "status response", statusRaw, secrets...)
	if strings.Contains(string(statusRaw), "\"proof\"") {
		t.Fatalf("status response must not expose proof material: %s", statusRaw)
	}
}

func TestStage3UpdateGrantsPreservesOthersAndHigherPermissionUntouched(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	const bindingID = "b1111111111111111111111111111111111"
	fx.ext.addBinding(bindingID, testSpaceID, "host-a", "active", 2, []stage3GrantState{
		{AlbumID: stage3Album1, Scopes: []string{"read"}, IsDefault: true, Revision: 1},
		{AlbumID: stage3Album3, Scopes: []string{"read", "share"}, IsDefault: false, Revision: 2},
		{AlbumID: stage3Album4, Scopes: []string{"request"}, IsDefault: false, Revision: 1, Revoked: true},
	})
	fx.startHost()
	cookie, csrf := fx.session()
	headers := fx.writeHeaders(cookie, csrf)

	st := getStatus(t, fx, headers, stage3Album2)
	if st["host_state"] != "bound" || st["action"] != "update_grants" || st["can_confirm"] != true {
		t.Fatalf("unexpected bound update status: %v", st)
	}
	planned, _ := st["planned_grants"].([]any)
	if len(planned) != 3 {
		t.Fatalf("planned grants must preserve live grants + target (revoked excluded): %v", planned)
	}
	// higher permission view must not be changeable
	high := getStatus(t, fx, headers, stage3Album3)
	if high["action"] != "already_granted" || high["can_confirm"] != false {
		t.Fatalf("higher permission must not be confirmable: %v", high)
	}
	ht := high["target"].(map[string]any)
	if ht["higher"] != true || len(ht["scopes"].([]any)) != 2 {
		t.Fatalf("higher permission must show actual scopes: %v", ht)
	}
	status, out, raw := postConfirm(t, fx, headers, stage3Album3, true)
	if status != http.StatusOK || out["already_granted"] != true || out["wrote"] != false {
		t.Fatalf("higher permission confirm must not write: %d %s", status, raw)
	}
	if len(fx.ext.r06Keys) != 0 {
		t.Fatalf("higher permission confirm must not call R06")
	}

	// Now update for album 2.
	status, out, raw = postConfirm(t, fx, headers, stage3Album2, true)
	if status != http.StatusOK {
		t.Fatalf("update confirm: %d %s", status, raw)
	}
	op := out["operation"].(map[string]any)
	if op["phase"] != "done" || op["outcome"] != "granted" || op["mode"] != "update" {
		t.Fatalf("update op not done: %v", op)
	}
	b := fx.ext.binding(bindingID)
	if b == nil || b.Revision != 3 {
		t.Fatalf("binding revision should advance to 3: %+v", b)
	}
	live := map[string][]string{}
	defaults := 0
	for _, g := range b.Grants {
		if g.Revoked {
			continue
		}
		live[g.AlbumID] = g.Scopes
		if g.IsDefault {
			defaults++
		}
	}
	if len(live) != 3 || live[stage3Album1][0] != "read" || strings.Join(live[stage3Album3], ",") != "read,share" ||
		len(live[stage3Album2]) != 1 || live[stage3Album2][0] != "read" {
		t.Fatalf("other album grants not preserved: %+v", live)
	}
	if defaults != 1 {
		t.Fatalf("default grant must remain unique, got %d", defaults)
	}
	// old revoked grant stayed revoked
	for _, g := range b.Grants {
		if g.AlbumID == stage3Album4 && !g.Revoked {
			t.Fatalf("revoked grant must not be resurrected")
		}
	}
	// Verify If-Match base revision was sent.
	var updates int
	for _, req := range fx.core.snapshotRequests() {
		if req.method == http.MethodPut && req.path == "/v2/me/bindings/"+bindingID {
			updates++
		}
	}
	if updates != 1 {
		t.Fatalf("expected one R06 update, got %d", updates)
	}
}

func TestStage3OtherSpaceStopsAndPreservesBinding(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	const bindingID = "b2222222222222222222222222222222222"
	fx.ext.allowOtherSpaces = true
	fx.ext.addBinding(bindingID, "space-other", "host-other", "active", 4, []stage3GrantState{
		{AlbumID: "a-other-space", Scopes: []string{"read", "share"}, IsDefault: true, Revision: 1},
	})
	fx.startHost()
	cookie, csrf := fx.session()
	headers := fx.writeHeaders(cookie, csrf)

	st := getStatus(t, fx, headers, stage3Album1)
	if st["action"] != "stop_other_space" || st["can_confirm"] != false {
		t.Fatalf("other space binding must stop: %v", st)
	}
	if _, hasGrants := st["binding"].(map[string]any)["grants"]; hasGrants {
		t.Fatalf("other space grants must not be exposed: %v", st["binding"])
	}
	status, _, raw := postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusConflict || !strings.Contains(string(raw), "stop_other_space") {
		t.Fatalf("confirm must stop with 409 stop_other_space: %d %s", status, raw)
	}
	if len(fx.ext.r05Keys) != 0 || len(fx.ext.r06Keys) != 0 {
		t.Fatalf("no proof or R06 allowed when stopped")
	}
	if b := fx.ext.binding(bindingID); b == nil || b.Revision != 4 || b.SpaceID != "space-other" || len(b.Grants) != 1 {
		t.Fatalf("existing binding must be preserved: %+v", b)
	}
}

func TestStage3HostMismatchAndHandoffAuthentication(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	// No host worker: handoff poll/reply is exercised directly.
	body, _ := json.Marshal(map[string]any{"wait_ms": 100, "core_base_url": fx.core.ts.URL, "space_id": testSpaceID})

	// Wrong space / wrong core signed with the right secret => 403.
	bad := map[string]any{"wait_ms": 100, "core_base_url": fx.core.ts.URL, "space_id": "space-wrong"}
	badBody, _ := json.Marshal(bad)
	headers := signRequestHeaders(http.MethodPost, internalHandoffPollPath, testInstanceSecret, badBody, fx.clock.Now(), randomNonce())
	headers["X-Tokilife-Instance"] = testInstanceID
	resp, _ := fx.do(http.MethodPost, internalHandoffPollPath, badBody, headers)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong space poll should be 403, got %d", resp.StatusCode)
	}
	// Tampered body/signature => 401.
	headers = signRequestHeaders(http.MethodPost, internalHandoffPollPath, testInstanceSecret, body, fx.clock.Now(), randomNonce())
	headers["X-Tokilife-Instance"] = testInstanceID
	resp, _ = fx.do(http.MethodPost, internalHandoffPollPath, append(body, ' '), headers)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad signature poll should be 401, got %d", resp.StatusCode)
	}
	// Unknown instance => 403.
	headers = signRequestHeaders(http.MethodPost, internalHandoffPollPath, testInstanceSecret, body, fx.clock.Now(), randomNonce())
	headers["X-Tokilife-Instance"] = "inst-unknown"
	resp, _ = fx.do(http.MethodPost, internalHandoffPollPath, body, headers)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unknown instance poll should be 403, got %d", resp.StatusCode)
	}
	// Revoked installation cannot poll.
	instFile := filepath.Join(fx.root, "manage_installations.json")
	writeJSON(t, instFile, InstallationsFile{Installations: []Installation{{
		InstanceID: testInstanceID, CoreBaseURL: fx.core.ts.URL, SpaceID: testSpaceID,
		InstanceSecret: testInstanceSecret, Revoked: true,
	}}})
	headers = signRequestHeaders(http.MethodPost, internalHandoffPollPath, testInstanceSecret, body, fx.clock.Now(), randomNonce())
	headers["X-Tokilife-Instance"] = testInstanceID
	resp, _ = fx.do(http.MethodPost, internalHandoffPollPath, body, headers)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("revoked instance poll should be 403, got %d", resp.StatusCode)
	}
	// restore installation
	writeJSON(t, instFile, InstallationsFile{Installations: []Installation{{
		InstanceID: testInstanceID, CoreBaseURL: fx.core.ts.URL, SpaceID: testSpaceID, InstanceSecret: testInstanceSecret,
	}}})
	cookie, csrf := fx.session()
	clientHeaders := fx.writeHeaders(cookie, csrf)

	// Start status request in background; answer the host_check manually.
	type statusRes struct {
		status int
		raw    []byte
	}
	statusCh := make(chan statusRes, 1)
	go func() {
		h := map[string]string{"Cookie": clientHeaders["Cookie"]}
		req, _ := http.NewRequest(http.MethodGet, fx.ts.URL+"/manage/api/authorization/status?album_id="+stage3Album1, nil)
		for k, v := range h {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			statusCh <- statusRes{status: 0, raw: []byte(err.Error())}
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		statusCh <- statusRes{status: resp.StatusCode, raw: raw}
	}()
	// Poll with valid signature to get the host_check task.
	var task map[string]any
	pollHeaders := signRequestHeaders(http.MethodPost, internalHandoffPollPath, testInstanceSecret, body, fx.clock.Now(), randomNonce())
	pollHeaders["X-Tokilife-Instance"] = testInstanceID
	pollHeaders["Content-Type"] = "application/json"
	for i := 0; i < 100 && task == nil; i++ {
		req, _ := http.NewRequest(http.MethodPost, fx.ts.URL+internalHandoffPollPath, bytes.NewReader(body))
		for k, v := range pollHeaders {
			req.Header.Set(k, v)
		}
		p, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(p.Body)
		p.Body.Close()
		if p.StatusCode == 200 {
			var parsed struct {
				Task map[string]any `json:"task"`
			}
			_ = json.Unmarshal(raw, &parsed)
			task = parsed.Task
		}
		if task == nil {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if task == nil || task["kind"] != "host_check" {
		t.Fatalf("expected host_check task: %v", task)
	}
	taskID, _ := task["task_id"].(string)
	// Wrong kind for the same task => 403 task_mismatch.
	wrongKind, _ := json.Marshal(map[string]any{"task_id": taskID, "kind": "proof_create", "ok": true})
	rheaders := signRequestHeaders(http.MethodPost, internalHandoffResultPath, testInstanceSecret, wrongKind, fx.clock.Now(), randomNonce())
	rheaders["X-Tokilife-Instance"] = testInstanceID
	rheaders["Content-Type"] = "application/json"
	req, _ := http.NewRequest(http.MethodPost, fx.ts.URL+internalHandoffResultPath, bytes.NewReader(wrongKind))
	for k, v := range rheaders {
		req.Header.Set(k, v)
	}
	rr, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rr.Body.Close()
	if rr.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong task kind should be 403, got %d", rr.StatusCode)
	}
	// Unknown task => 404.
	unknown, _ := json.Marshal(map[string]any{"task_id": "task-unknown", "kind": "host_check", "ok": true})
	rheaders = signRequestHeaders(http.MethodPost, internalHandoffResultPath, testInstanceSecret, unknown, fx.clock.Now(), randomNonce())
	rheaders["X-Tokilife-Instance"] = testInstanceID
	rheaders["Content-Type"] = "application/json"
	req, _ = http.NewRequest(http.MethodPost, fx.ts.URL+internalHandoffResultPath, bytes.NewReader(unknown))
	for k, v := range rheaders {
		req.Header.Set(k, v)
	}
	rr, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rr.Body.Close()
	if rr.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown task should be 404, got %d", rr.StatusCode)
	}
	// Correct unbound result.
	unbound, _ := json.Marshal(map[string]any{"task_id": taskID, "kind": "host_check", "ok": true, "state": "unbound"})
	rheaders = signRequestHeaders(http.MethodPost, internalHandoffResultPath, testInstanceSecret, unbound, fx.clock.Now(), randomNonce())
	rheaders["X-Tokilife-Instance"] = testInstanceID
	rheaders["Content-Type"] = "application/json"
	req, _ = http.NewRequest(http.MethodPost, fx.ts.URL+internalHandoffResultPath, bytes.NewReader(unbound))
	for k, v := range rheaders {
		req.Header.Set(k, v)
	}
	rr, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rr.Body.Close()
	if rr.StatusCode != http.StatusOK {
		t.Fatalf("valid result should be 200, got %d", rr.StatusCode)
	}
	sr := <-statusCh
	if sr.status != 200 {
		t.Fatalf("status endpoint: %d %s", sr.status, sr.raw)
	}
	st := decodeMap(t, sr.raw)
	if st["host_state"] != "unbound" || st["action"] != "create_link" {
		t.Fatalf("unexpected status after candidate host result: %v", st)
	}
}

func TestStage3HostTimeoutUsesNoWrite(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	cookie, csrf := fx.session()
	headers := fx.writeHeaders(cookie, csrf)
	st := getStatus(t, fx, headers, stage3Album1)
	if st["host_state"] != "timeout" || st["can_confirm"] != false {
		t.Fatalf("missing host worker should timeout without confirm: %v", st)
	}
	status, _, raw := postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusConflict || !strings.Contains(string(raw), "authorization_not_ready") {
		t.Fatalf("confirm without host state must be 409, got %d %s", status, raw)
	}
	if len(fx.ext.r05Keys) != 0 || len(fx.ext.r06Keys) != 0 {
		t.Fatalf("timeout must not write")
	}
}

// ---- C07: failure/retry semantics -----------------------------------------

func TestStage3R05ProofLostThenReconfirmWithNewKey(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	fx.ext.dropR05After = 1
	fx.startHost()
	cookie, csrf := fx.session()
	headers := fx.writeHeaders(cookie, csrf)

	status, out, raw := postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusOK {
		t.Fatalf("first confirm: %d %s", status, raw)
	}
	op := out["operation"].(map[string]any)
	if op["phase"] != "awaiting_proof" || op["in_flight"] != true || op["code"] != "core_unavailable" {
		t.Fatalf("lost R05 response should remain awaiting with core_unavailable: %v", op)
	}
	opID := op["id"].(string)
	firstProofKeys := append([]string(nil), fx.ext.r05Keys...)
	if len(firstProofKeys) != 1 {
		t.Fatalf("expected one R05 key, got %v", firstProofKeys)
	}

	// Check replays the same proof key (not yet submitted), Core returns proof:null.
	checkOut := postCheck(t, fx, headers, stage3Album1)
	op2 := checkOut["operation"].(map[string]any)
	if op2["phase"] != "failed" || op2["result_known"] != true || op2["code"] != "proof_unavailable" || op2["needs_reconfirm"] != true {
		t.Fatalf("same-key replay proof:null must fail proof_unavailable needing reconfirm: %v", op2)
	}
	if op2["id"] != opID {
		t.Fatalf("must keep same operation record until definitive end")
	}
	if len(fx.ext.r05Keys) != 2 || fx.ext.r05Keys[0] != fx.ext.r05Keys[1] {
		t.Fatalf("check must replay the same R05 key, got %v", fx.ext.r05Keys)
	}
	if len(fx.ext.bindings) != 0 {
		t.Fatalf("must not create binding when proof unavailable")
	}

	// New user confirmation creates a new operation and new R05/R06 keys.
	st := getStatus(t, fx, headers, stage3Album1)
	if st["host_state"] != "unbound" || st["requires_reconfirm"] != true {
		t.Fatalf("status after proof_unavailable should require reconfirm: %v", st)
	}
	status, out, raw = postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusOK {
		t.Fatalf("second confirm: %d %s", status, raw)
	}
	op3 := out["operation"].(map[string]any)
	if op3["phase"] != "done" || op3["outcome"] != "granted" || op3["id"] == opID {
		t.Fatalf("new confirmation must succeed with new operation: %v", op3)
	}
	if len(fx.ext.r06Keys) != 1 {
		t.Fatalf("expected exactly one R06 call after new confirm, got %v", fx.ext.r06Keys)
	}
	if len(fx.ext.r05Keys) < 3 || fx.ext.r05Keys[2] == fx.ext.r05Keys[0] {
		t.Fatalf("new confirmation must use a new R05 key: %v", fx.ext.r05Keys)
	}
	// Old proof must not be usable for R06 (voided by new R05).
	oldProof := fx.ext.issuedProofs[0]
	if oldProof == "" {
		t.Fatalf("expected first proof value")
	}
	fx.ext.mu.Lock()
	oldState := fx.ext.proofs[oldProof]
	fx.ext.mu.Unlock()
	if oldState != nil && !oldState.Voided && !oldState.Consumed {
		t.Fatalf("old proof should have been voided by new R05")
	}
}

func TestStage3R06LostResponseRecoversWithOriginalKeyAndR01(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	fx.ext.dropR06After = 1
	fx.startHost()
	cookie, csrf := fx.session()
	headers := fx.writeHeaders(cookie, csrf)

	status, out, raw := postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusOK {
		t.Fatalf("confirm: %d %s", status, raw)
	}
	op := out["operation"].(map[string]any)
	if op["phase"] != "r06_unknown" || op["result_known"] != false || op["code"] != "r06_result_unknown" {
		t.Fatalf("lost R06 response must stay r06_unknown pending: %v", op)
	}
	opID := op["id"].(string)
	fx.ext.mu.Lock()
	bindingID := fx.ext.hostBound
	firstR06Key := fx.ext.r06Keys[0]
	var b stage3BindingState
	if cur := fx.ext.bindings[bindingID]; cur != nil {
		b = *cur
		b.Grants = append([]stage3GrantState(nil), cur.Grants...)
	}
	fx.ext.mu.Unlock()
	if b.BindingID == "" || b.Revision != 1 || len(b.Grants) != 1 || b.Grants[0].AlbumID != stage3Album1 {
		t.Fatalf("R06 applied before response loss: %+v", b)
	}
	// Duplicate confirm while pending must not start a new authorization.
	status, out, raw = postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusOK || out["in_progress"] != true {
		t.Fatalf("repeat confirm during pending must return in_progress: %d %s", status, raw)
	}
	if len(fx.ext.r05Keys) != 1 {
		t.Fatalf("pending op must not issue another proof")
	}
	// Check retries original R06 key/body; Core replays receipt, no double apply.
	checkOut := postCheck(t, fx, headers, stage3Album1)
	op2 := checkOut["operation"].(map[string]any)
	if op2["id"] != opID || op2["phase"] != "done" || op2["outcome"] != "granted" || op2["result_known"] != true {
		t.Fatalf("check should recover done via original key: %v", op2)
	}
	fx.ext.mu.Lock()
	r06Keys := append([]string(nil), fx.ext.r06Keys...)
	b2 := fx.ext.bindings[bindingID]
	fx.ext.mu.Unlock()
	if len(r06Keys) != 2 || r06Keys[0] != firstR06Key || r06Keys[1] != firstR06Key {
		t.Fatalf("recovery must reuse original R06 key: %v", r06Keys)
	}
	if b2.Revision != 1 || len(b2.Grants) != 2 { // original applied grant + no duplicate live row
		// Grants slice retains revoked rows on update only; create should have 1.
	}
	live := 0
	for _, g := range b2.Grants {
		if !g.Revoked {
			live++
		}
	}
	if b2.Revision != 1 || live != 1 {
		t.Fatalf("replay must not create duplicate grants: rev=%d live=%d", b2.Revision, live)
	}
}

func TestStage3R06DetailedBeforeApplyThenSameKeySucceeds(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	fx.ext.dropR06Before = 1
	fx.startHost()
	cookie, csrf := fx.session()
	headers := fx.writeHeaders(cookie, csrf)
	status, out, raw := postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusOK {
		t.Fatalf("confirm: %d %s", status, raw)
	}
	op := out["operation"].(map[string]any)
	if op["phase"] != "r06_unknown" || op["result_known"] != false {
		t.Fatalf("R06 failure before apply must remain pending: %v", op)
	}
	if len(fx.ext.bindings) != 0 {
		t.Fatalf("no binding written yet")
	}
	checkOut := postCheck(t, fx, headers, stage3Album1)
	op2 := checkOut["operation"].(map[string]any)
	if op2["phase"] != "done" || op2["outcome"] != "granted" {
		t.Fatalf("same key retry should succeed: %v", op2)
	}
	fx.ext.mu.Lock()
	keys := append([]string(nil), fx.ext.r06Keys...)
	bound := fx.ext.hostBound
	fx.ext.mu.Unlock()
	if bound == "" || len(keys) != 2 || keys[0] != keys[1] {
		t.Fatalf("expected same R06 key retry: keys=%v bound=%s", keys, bound)
	}
}

func TestStage3ProofInvalidAfterCoreRestartVerifiesR01ThenNewKey(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	fx.startHost()
	// Simulate Core restarting between R05 issue and R06: proofs are gone.
	// Hook runs while the fake Core holds its lock, so mutate directly.
	fx.ext.beforeR06Create = func() { fx.ext.proofs = map[string]*stage3ProofState{} }
	cookie, csrf := fx.session()
	headers := fx.writeHeaders(cookie, csrf)
	status, out, raw := postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusOK {
		t.Fatalf("confirm: %d %s", status, raw)
	}
	op := out["operation"].(map[string]any)
	if op["phase"] != "failed" || op["result_known"] != true || op["code"] != "proof_invalid" || op["needs_reconfirm"] != true {
		t.Fatalf("proof invalid must be confirmed via R01 as not committed and require new key: %v", op)
	}
	if len(fx.ext.bindings) != 0 {
		t.Fatalf("no binding should exist")
	}
	if len(fx.ext.r06Keys) != 1 {
		t.Fatalf("should not auto-retry R06 with new key")
	}
	st := getStatus(t, fx, headers, stage3Album1)
	if st["requires_reconfirm"] != true || st["action"] != "create_link" || st["can_confirm"] != true {
		t.Fatalf("status should allow fresh reconfirm with new key: %v", st)
	}
	status, out, raw = postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusOK {
		t.Fatalf("reconfirm: %d %s", status, raw)
	}
	op2 := out["operation"].(map[string]any)
	if op2["phase"] != "done" || len(fx.ext.r06Keys) != 2 || fx.ext.r06Keys[0] == fx.ext.r06Keys[1] || len(fx.ext.r05Keys) != 2 {
		t.Fatalf("new confirmation must use new proof and R06 keys: %v keys=%v/%v", op2, fx.ext.r05Keys, fx.ext.r06Keys)
	}
}

func TestStage3ServiceProofLossVerifiesR01NotCommittedThenFails(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	fx.ext.dropR06Before = 1
	fx.startHost()
	cookie, csrf := fx.session()
	headers := fx.writeHeaders(cookie, csrf)
	status, out, raw := postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusOK {
		t.Fatalf("confirm: %d %s", status, raw)
	}
	op := out["operation"].(map[string]any)
	if op["phase"] != "r06_unknown" {
		t.Fatalf("expected r06_unknown: %v", op)
	}
	opID := op["id"].(string)
	// Simulate management service restart losing in-memory proof (never stored).
	fx.srv.authzMu.Lock()
	delete(fx.srv.authzProofs, opID)
	fx.srv.authzMu.Unlock()
	storeRaw, _ := readFileIfExists(filepath.Join(fx.root, authzStoreFile))
	assertNoSecretLeak(t, "authorization store must not persist proof values", storeRaw, fx.ext.issuedProofs...)

	checkOut := postCheck(t, fx, headers, stage3Album1)
	op2 := checkOut["operation"].(map[string]any)
	if op2["phase"] != "failed" || op2["result_known"] != true || op2["code"] != "proof_lost" || op2["needs_reconfirm"] != true {
		t.Fatalf("lost proof must verify R01 not committed then fail proof_lost: %v", op2)
	}
	if len(fx.ext.r06Keys) != 1 {
		t.Fatalf("no new R06 without new user confirmation")
	}
	// New confirmation with new key succeeds.
	status, out, raw = postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusOK {
		t.Fatalf("reconfirm: %d %s", status, raw)
	}
	op3 := out["operation"].(map[string]any)
	if op3["phase"] != "done" || len(fx.ext.r06Keys) != 2 || fx.ext.r06Keys[0] == fx.ext.r06Keys[1] {
		t.Fatalf("reconfirm must use new key: %v", op3)
	}
}

func TestStage3ExpiredProofWithoutR06SubmitsNewKey(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	fx.ext.proofTTL = -time.Second
	fx.startHost()
	cookie, csrf := fx.session()
	headers := fx.writeHeaders(cookie, csrf)
	status, out, raw := postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusOK {
		t.Fatalf("confirm: %d %s", status, raw)
	}
	op := out["operation"].(map[string]any)
	if op["phase"] != "failed" || op["result_known"] != true || op["code"] != "proof_expired" || op["needs_reconfirm"] != true {
		t.Fatalf("expired proof must fail proof_expired after R01 check: %v", op)
	}
	if len(fx.ext.r06Keys) != 0 || len(fx.ext.bindings) != 0 {
		t.Fatalf("expired proof must not call R06")
	}
	fx.ext.proofTTL = 5 * time.Minute
	status, out, raw = postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusOK {
		t.Fatalf("reconfirm: %d %s", status, raw)
	}
	if out["operation"].(map[string]any)["phase"] != "done" {
		t.Fatalf("new key should succeed")
	}
}

func TestStage3RevisionConflictShowsFreshGrantsAndReconfirmPreservesAll(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	const bindingID = "b3333333333333333333333333333333333"
	fx.ext.addBinding(bindingID, testSpaceID, "host-a", "active", 2, []stage3GrantState{
		{AlbumID: stage3Album1, Scopes: []string{"read"}, IsDefault: true, Revision: 1},
		{AlbumID: stage3Album3, Scopes: []string{"read"}, IsDefault: false, Revision: 2},
	})
	// Concurrent writer adds album 4 after preflight but before R06.
	fx.ext.beforeR06Update = func() {
		b := fx.ext.bindings[bindingID]
		b.Revision = 3
		b.Grants = append(b.Grants, stage3GrantState{AlbumID: stage3Album4, Scopes: []string{"read"}, IsDefault: false, Revision: 3})
	}
	fx.startHost()
	cookie, csrf := fx.session()
	headers := fx.writeHeaders(cookie, csrf)

	st := getStatus(t, fx, headers, stage3Album2)
	if st["action"] != "update_grants" || st["can_confirm"] != true {
		t.Fatalf("preflight status mismatch: %v", st)
	}
	status, out, raw := postConfirm(t, fx, headers, stage3Album2, true)
	if status != http.StatusOK {
		t.Fatalf("confirm: %d %s", status, raw)
	}
	op := out["operation"].(map[string]any)
	if op["phase"] != "failed" || op["result_known"] != true || op["code"] != "revision_conflict" || op["needs_reconfirm"] != true {
		t.Fatalf("412 must be known failure needing reconfirm: %v", op)
	}
	// Re-read status shows fresh revision and newly appeared grant, ready with new key.
	st2 := getStatus(t, fx, headers, stage3Album2)
	if st2["requires_reconfirm"] != true || st2["action"] != "update_grants" || st2["can_confirm"] != true {
		t.Fatalf("status after conflict must show fresh state: %v", st2)
	}
	bv := st2["binding"].(map[string]any)
	if bv["revision"].(float64) != 3 {
		t.Fatalf("fresh revision should be 3: %v", bv)
	}
	planned := st2["planned_grants"].([]any)
	foundAlbum4 := false
	for _, item := range planned {
		m := item.(map[string]any)
		if m["album_id"] == stage3Album4 {
			foundAlbum4 = true
		}
	}
	if len(planned) != 4 || !foundAlbum4 {
		t.Fatalf("fresh planned grants must include concurrent album 4: %v", planned)
	}
	// Reconfirm writes complete set at revision 3, preserving album 4.
	status, out, raw = postConfirm(t, fx, headers, stage3Album2, true)
	if status != http.StatusOK {
		t.Fatalf("reconfirm: %d %s", status, raw)
	}
	op2 := out["operation"].(map[string]any)
	if op2["phase"] != "done" || op2["mode"] != "update" || op2["revision"].(float64) != 4 {
		t.Fatalf("reconfirm should succeed at revision 4: %v", op2)
	}
	b := fx.ext.binding(bindingID)
	live := map[string]bool{}
	for _, g := range b.Grants {
		if !g.Revoked {
			live[g.AlbumID] = true
		}
	}
	if len(live) != 4 || !live[stage3Album1] || !live[stage3Album2] || !live[stage3Album3] || !live[stage3Album4] {
		t.Fatalf("all four albums must be present after reconfirm: %v", live)
	}
	fx.ext.mu.Lock()
	keys := append([]string(nil), fx.ext.r06Keys...)
	fx.ext.mu.Unlock()
	if len(keys) != 2 || keys[0] == keys[1] {
		t.Fatalf("reconfirm must use new R06 key: %v", keys)
	}
}

func TestStage3AmbiguousR06StaysPendingAndBlocksReplacement(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	fx.ext.alwaysFailR06 = true
	fx.startHost()
	cookie, csrf := fx.session()
	headers := fx.writeHeaders(cookie, csrf)
	status, out, raw := postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusOK {
		t.Fatalf("confirm: %d %s", status, raw)
	}
	op := out["operation"].(map[string]any)
	if op["phase"] != "r06_unknown" || op["result_known"] != false || op["in_flight"] != true {
		t.Fatalf("ambiguous R06 must stay pending: %v", op)
	}
	opID := op["id"].(string)
	// Duplicate confirm must not create a replacement operation.
	status, out, raw = postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusOK || out["in_progress"] != true {
		t.Fatalf("repeat confirm during pending must be in_progress: %d %s", status, raw)
	}
	// Status shows pending and not confirmable.
	st := getStatus(t, fx, headers, stage3Album1)
	if st["can_confirm"] != false {
		t.Fatalf("pending op must block confirm: %v", st)
	}
	// Check while Core still failing keeps pending (same op, no alternative authorization).
	checkOut := postCheck(t, fx, headers, stage3Album1)
	op2 := checkOut["operation"].(map[string]any)
	if op2["id"] != opID || op2["phase"] != "r06_unknown" || op2["result_known"] != false {
		t.Fatalf("check while unknown must keep pending: %v", op2)
	}
	if len(fx.ext.r05Keys) != 1 {
		t.Fatalf("no replacement proof may be issued while pending")
	}
	fx.ext.mu.Lock()
	keys := append([]string(nil), fx.ext.r06Keys...)
	fx.ext.mu.Unlock()
	if len(keys) < 2 {
		t.Fatalf("check should retry the original R06 key, got %v", keys)
	}
	for _, k := range keys {
		if k != keys[0] {
			t.Fatalf("all retries must reuse the original key: %v", keys)
		}
	}
	// Once Core is healthy, same key completes.
	fx.ext.mu.Lock()
	fx.ext.alwaysFailR06 = false
	fx.ext.mu.Unlock()
	checkOut = postCheck(t, fx, headers, stage3Album1)
	op3 := checkOut["operation"].(map[string]any)
	if op3["id"] != opID || op3["phase"] != "done" || op3["outcome"] != "granted" {
		t.Fatalf("same key should finish once R06 succeeds: %v", op3)
	}
}

func TestStage3R01VerifyCommittedWhenProofRejected(t *testing.T) {
	// R06 returns 403 proof_invalid but R01 shows the grant already landed:
	// must resolve as committed via R01 rather than asking for a new key.
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	const bindingID = "b4444444444444444444444444444444444"
	fx.ext.addBinding(bindingID, testSpaceID, "host-a", "active", 1, []stage3GrantState{
		{AlbumID: stage3Album1, Scopes: []string{"read"}, IsDefault: true, Revision: 1},
	})
	fx.ext.beforeR06Update = func() {
		// Clear proofs is irrelevant for update; simulate Core revoking access check
		// by forcing R06 403 is not directly injected here, so this test covers
		// R01-committed recovery through the proof-invalid path of create below.
	}
	// Simpler: create flow with hook that pre-creates the same binding grant in R01
	// AND clears proof so R06 rejects proof_invalid.
	fx2 := newStage3Fixture(t)
	seedStage3Albums(fx2.core)
	fx2.startHost()
	fx2.ext.beforeR06Create = func() {
		// Simulate R06 having committed earlier then proof state lost before a retry.
		// Hook runs under the fake Core lock, so mutate directly.
		var proof *stage3ProofState
		for _, p := range fx2.ext.proofs {
			proof = p
			break
		}
		if proof != nil {
			fx2.ext.bindings[proof.BindingID] = &stage3BindingState{
				BindingID: proof.BindingID, SpaceID: proof.SpaceID, HostLabel: "host",
				Status: "active", Revision: 1,
				Grants: []stage3GrantState{{AlbumID: stage3Album1, Scopes: []string{"read"}, IsDefault: true, Revision: 1}},
			}
			fx2.ext.hostBound = proof.BindingID
		}
		fx2.ext.proofs = map[string]*stage3ProofState{}
	}
	cookie, csrf := fx2.session()
	headers := fx2.writeHeaders(cookie, csrf)
	status, out, raw := postConfirm(t, fx2, headers, stage3Album1, true)
	if status != http.StatusOK {
		t.Fatalf("confirm: %d %s", status, raw)
	}
	op := out["operation"].(map[string]any)
	if op["phase"] != "done" || op["outcome"] != "granted" || op["code"] != "recovered_by_r01" {
		t.Fatalf("R01-committed recovery expected: %v", op)
	}
	if op["result_known"] != true {
		t.Fatalf("recovered op must be known")
	}
}

func TestStage3ProofResultValidationRejectsForgedHandoff(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	fx.ext.alwaysFailR06 = true
	fx.startHost()
	cookie, csrf := fx.session()
	headers := fx.writeHeaders(cookie, csrf)
	// Start a confirm in the background and steal the proof_create task via poll
	// to verify a forged/mismatched proof result cannot write authorization.
	status, out, raw := postConfirm(t, fx, headers, stage3Album1, true)
	if status != http.StatusOK {
		t.Fatalf("confirm: %d %s", status, raw)
	}
	op := out["operation"].(map[string]any)
	if op["phase"] != "r06_unknown" && op["phase"] != "awaiting_proof" {
		t.Fatalf("unexpected phase: %v", op)
	}
	// forged result for a made-up task id must be rejected 404
	forged, _ := json.Marshal(map[string]any{
		"task_id": "task-forged", "kind": "proof_create", "ok": true,
		"proof": "forged-proof", "binding_id": "b0000000000000000000000000000000000", "expires_at": time.Now().UTC().Format(time.RFC3339),
	})
	rheaders := signRequestHeaders(http.MethodPost, internalHandoffResultPath, testInstanceSecret, forged, fx.clock.Now(), randomNonce())
	rheaders["X-Tokilife-Instance"] = testInstanceID
	rheaders["Content-Type"] = "application/json"
	resp, _ := fx.do(http.MethodPost, internalHandoffResultPath, forged, rheaders)
	if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusForbidden {
		t.Fatalf("forged task result must be rejected, got %d", resp.StatusCode)
	}
}
