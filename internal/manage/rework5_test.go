package manage

// Stage 3 rework: an R06 may only be submitted while the confirmation that
// asked for it still stands. These tests cover the four rows of
// the confirmation matrix and their contrasting cases.

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

// manualStage3Host plays the DSH handoff worker by hand so a test can decide
// exactly when the host proof result reaches the management service.
type manualStage3Host struct {
	fx   *stage3Fixture
	host *stage3FakeHost
}

func newManualStage3Host(fx *stage3Fixture) *manualStage3Host {
	return &manualStage3Host{fx: fx, host: &stage3FakeHost{fx: fx}}
}

func (h *manualStage3Host) next(kind string) map[string]any {
	h.fx.t.Helper()
	task := h.fx.srv.handoff.poll(context.Background(), testInstanceID, 2*time.Second)
	if task == nil || task.Kind != kind {
		h.fx.t.Fatalf("expected handoff task %s, got %+v", kind, task)
	}
	raw, err := json.Marshal(task)
	if err != nil {
		h.fx.t.Fatal(err)
	}
	return decodeMap(h.fx.t, raw)
}

func (h *manualStage3Host) post(result map[string]any) int {
	h.fx.t.Helper()
	status, _, err := h.host.signedDo(http.MethodPost, internalHandoffResultPath, []byte(mustJSON(result)))
	if err != nil {
		h.fx.t.Fatal(err)
	}
	return status
}

func readAuthzStore(t *testing.T, root string) authzDiskFile {
	t.Helper()
	raw, err := readFileIfExists(filepath.Join(root, authzStoreFile))
	if err != nil || len(raw) == 0 {
		t.Fatalf("authorization store missing: %v", err)
	}
	var store authzDiskFile
	if err := json.Unmarshal(raw, &store); err != nil {
		t.Fatalf("decode authorization store: %v", err)
	}
	return store
}

func singleOperation(t *testing.T, store authzDiskFile) *authzOperation {
	t.Helper()
	if len(store.Records) != 1 || store.Records[0].Operation == nil {
		t.Fatalf("expected exactly one stored operation, got %d", len(store.Records))
	}
	return store.Records[0].Operation
}

// Row 1 and the row-2 contrast: a proof that arrives after the original
// session ended must not reach R06, the page must ask for a new confirmation,
// and an explicit confirmation from a fresh session then grants read only.
func TestStage3ReworkExpiredSessionDropsLateProofThenReconfirmGrants(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	fx.srv.sessionIdle = time.Minute
	cookie, csrf := fx.session()
	host := newManualStage3Host(fx)

	type confirmResult struct {
		status int
		raw    []byte
	}
	completed := make(chan confirmResult, 1)
	headers := fx.writeHeaders(cookie, csrf)
	headers["Content-Type"] = "application/json"
	go func() {
		resp, raw := fx.do(http.MethodPost, "/manage/api/authorization/confirm",
			[]byte(mustJSON(map[string]any{"album_id": stage3Album1, "confirm": true})), headers)
		completed <- confirmResult{status: resp.StatusCode, raw: raw}
	}()

	if status := host.post(host.host.execute(host.next(handoffKindHostCheck))); status != http.StatusOK {
		t.Fatalf("host check result status=%d", status)
	}
	proof := host.host.execute(host.next(handoffKindProofCreate))
	if proof["ok"] != true {
		t.Fatalf("isolated Core fixture did not issue a proof: %v", proof)
	}

	// The original management session idles out before the proof comes back.
	fx.clock.Advance(time.Minute)
	if resp, raw := fx.do(http.MethodGet, "/manage/api/me", nil, map[string]string{"Cookie": manageCookieName + "=" + cookie}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("original session should have expired, got %d %s", resp.StatusCode, raw)
	}
	if status := host.post(proof); status != http.StatusOK {
		t.Fatalf("late proof result must be acknowledged without write, got %d", status)
	}
	if first := <-completed; first.status != http.StatusOK {
		t.Fatalf("confirm must settle without an error: %d %s", first.status, first.raw)
	} else {
		assertNoSecretLeak(t, "expired-session confirm response", first.raw,
			testManagerToken, testHostToken, testInstanceSecret, "manage-authz-proof-", "manage-authz-r06-")
	}

	fx.ext.mu.Lock()
	r06Calls := fx.ext.r06Calls
	bindingCount := len(fx.ext.bindings)
	fx.ext.mu.Unlock()
	if r06Calls != 0 || bindingCount != 0 {
		t.Fatalf("late proof after session expiry must not reach R06: r06=%d bindings=%d", r06Calls, bindingCount)
	}

	failed := singleOperation(t, readAuthzStore(t, fx.root))
	if failed.Phase != authzPhaseFailed || failed.Code != "manage_session_expired" ||
		!failed.ResultKnown || !failed.NeedsReconfirm || failed.R06Attempted {
		t.Fatalf("expired-session attempt must be a known, unsubmitted failure needing reconfirm: %+v", failed)
	}
	abandonedID := failed.ID

	// A new session reads the failed attempt but must not continue it.
	cookie2, csrf2 := fx.session()
	headers2 := fx.writeHeaders(cookie2, csrf2)
	checkOut := postCheck(t, fx, headers2, stage3Album1)
	opView, _ := checkOut["operation"].(map[string]any)
	if opView["phase"] != "failed" || opView["code"] != "manage_session_expired" || opView["needs_reconfirm"] != true {
		t.Fatalf("check must only read the abandoned attempt: %v", opView)
	}
	if len(fx.ext.r05Keys) != 1 {
		t.Fatalf("a new session must not re-issue a proof for the abandoned attempt: %v", fx.ext.r05Keys)
	}
	if st := getStatus(t, fx, headers2, stage3Album1); st["requires_reconfirm"] != true {
		t.Fatalf("page status must ask for a new confirmation: %v", st)
	}

	// Explicit confirmation from the fresh session grants read only.
	fx.startHost()
	status, out, raw := postConfirm(t, fx, headers2, stage3Album1, true)
	if status != http.StatusOK {
		t.Fatalf("reconfirm: %d %s", status, raw)
	}
	op := out["operation"].(map[string]any)
	if op["phase"] != "done" || op["outcome"] != "granted" || op["id"] == abandonedID {
		t.Fatalf("reconfirmation must succeed as a new operation: %v", op)
	}
	fx.ext.mu.Lock()
	r06After := fx.ext.r06Calls
	bindingID := fx.ext.hostBound
	var b stage3BindingState
	if cur := fx.ext.bindings[bindingID]; cur != nil {
		b = *cur
		b.Grants = append([]stage3GrantState(nil), cur.Grants...)
	}
	fx.ext.mu.Unlock()
	if r06After != 1 {
		t.Fatalf("expected exactly one R06 after reconfirm, got %d", r06After)
	}
	if b.BindingID == "" || b.Revision != 1 || len(b.Grants) != 1 ||
		b.Grants[0].AlbumID != stage3Album1 || len(b.Grants[0].Scopes) != 1 ||
		b.Grants[0].Scopes[0] != "read" || !b.Grants[0].IsDefault {
		t.Fatalf("reconfirmed binding must be target album read default: %+v", b)
	}
}

// Row 3: the installation authorization changes while the proof is pending.
// The first commit is refused with no Core write and the original state kept.
func TestStage3ReworkInstallationRevokedDuringProofBlocksFirstCommit(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	cookie, csrf := fx.session()
	host := newManualStage3Host(fx)

	completed := make(chan int, 1)
	headers := fx.writeHeaders(cookie, csrf)
	headers["Content-Type"] = "application/json"
	go func() {
		resp, _ := fx.do(http.MethodPost, "/manage/api/authorization/confirm",
			[]byte(mustJSON(map[string]any{"album_id": stage3Album1, "confirm": true})), headers)
		completed <- resp.StatusCode
	}()

	if status := host.post(host.host.execute(host.next(handoffKindHostCheck))); status != http.StatusOK {
		t.Fatalf("host check result status=%d", status)
	}
	proof := host.host.execute(host.next(handoffKindProofCreate))
	if proof["ok"] != true {
		t.Fatalf("isolated Core fixture did not issue a proof: %v", proof)
	}

	installsPath := filepath.Join(fx.root, "manage_installations.json")
	revoked := InstallationsFile{Installations: []Installation{{
		InstanceID: testInstanceID, CoreBaseURL: fx.core.ts.URL, SpaceID: testSpaceID,
		InstanceSecret: testInstanceSecret, Revoked: true,
	}}}
	writeJSON(t, installsPath, revoked)
	if status := host.post(proof); status == http.StatusOK {
		t.Fatalf("a proof from a revoked installation must be rejected")
	}
	if status := <-completed; status != http.StatusOK {
		t.Fatalf("confirm must settle without an error, got %d", status)
	}

	fx.ext.mu.Lock()
	r06Calls := fx.ext.r06Calls
	bindingCount := len(fx.ext.bindings)
	fx.ext.mu.Unlock()
	if r06Calls != 0 || bindingCount != 0 {
		t.Fatalf("revoked installation must not reach R06: r06=%d bindings=%d", r06Calls, bindingCount)
	}
	if resp, _ := fx.do(http.MethodGet, "/manage/api/me", nil, map[string]string{"Cookie": manageCookieName + "=" + cookie}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an existing session must stop working once the installation is revoked, got %d", resp.StatusCode)
	}

	// Re-authorizing the installation and confirming again starts a new attempt.
	writeJSON(t, installsPath, InstallationsFile{Installations: []Installation{{
		InstanceID: testInstanceID, CoreBaseURL: fx.core.ts.URL, SpaceID: testSpaceID,
		InstanceSecret: testInstanceSecret,
	}}})
	cookie2, csrf2 := fx.session()
	fx.startHost()
	status, out, raw := postConfirm(t, fx, fx.writeHeaders(cookie2, csrf2), stage3Album1, true)
	if status != http.StatusOK {
		t.Fatalf("confirm after re-authorizing: %d %s", status, raw)
	}
	op := out["operation"].(map[string]any)
	if op["phase"] != "done" || op["outcome"] != "granted" {
		t.Fatalf("re-confirmation must grant: %v", op)
	}
	fx.ext.mu.Lock()
	r06After := fx.ext.r06Calls
	bindingID := fx.ext.hostBound
	live := 0
	var target *stage3GrantState
	if b := fx.ext.bindings[bindingID]; b != nil {
		for i := range b.Grants {
			if b.Grants[i].Revoked {
				continue
			}
			live++
			if b.Grants[i].AlbumID == stage3Album1 {
				target = &b.Grants[i]
			}
		}
	}
	fx.ext.mu.Unlock()
	if r06After != 1 || live != 1 || target == nil || len(target.Scopes) != 1 || target.Scopes[0] != "read" {
		t.Fatalf("expected one read-only binding: r06=%d live=%d target=%+v", r06After, live, target)
	}
}

// Row 4: R06 was already submitted and its response was lost. The session then
// expires. A valid session resumes the original request with the original key.
func TestStage3ReworkSubmittedR06RecoversWithOriginalKeyAfterSessionExpiry(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	fx.srv.sessionIdle = time.Minute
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
		t.Fatalf("lost R06 response must stay pending: %v", op)
	}
	opID := op["id"].(string)

	fx.ext.mu.Lock()
	firstKey := fx.ext.r06Keys[0]
	bindingID := fx.ext.hostBound
	fx.ext.mu.Unlock()

	fx.clock.Advance(time.Minute)
	if resp, _ := fx.do(http.MethodGet, "/manage/api/me", nil, map[string]string{"Cookie": manageCookieName + "=" + cookie}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("original session should have expired, got %d", resp.StatusCode)
	}

	cookie2, csrf2 := fx.session()
	checkOut := postCheck(t, fx, fx.writeHeaders(cookie2, csrf2), stage3Album1)
	op2 := checkOut["operation"].(map[string]any)
	if op2["id"] != opID || op2["phase"] != "done" || op2["outcome"] != "granted" || op2["result_known"] != true {
		t.Fatalf("an already submitted R06 must recover from a valid session with the original key: %v", op2)
	}

	fx.ext.mu.Lock()
	r06Keys := append([]string(nil), fx.ext.r06Keys...)
	bindingCount := len(fx.ext.bindings)
	live, revision := 0, int64(0)
	if b := fx.ext.bindings[bindingID]; b != nil {
		revision = b.Revision
		for _, g := range b.Grants {
			if !g.Revoked {
				live++
			}
		}
	}
	fx.ext.mu.Unlock()
	if len(r06Keys) != 2 || r06Keys[0] != firstKey || r06Keys[1] != firstKey {
		t.Fatalf("recovery must reuse the original R06 key: %v", r06Keys)
	}
	if bindingCount != 1 || live != 1 || revision != 1 {
		t.Fatalf("recovery must not duplicate the binding: bindings=%d live=%d rev=%d", bindingCount, live, revision)
	}
}

// Row 3, target half: the durable attempt no longer matches its target. The
// first commit is refused instead of writing a drifted grant set.
func TestStage3ReworkStoredTargetDriftBlocksFirstCommit(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	cookie, csrf := fx.session()
	host := newManualStage3Host(fx)

	completed := make(chan int, 1)
	headers := fx.writeHeaders(cookie, csrf)
	headers["Content-Type"] = "application/json"
	go func() {
		resp, _ := fx.do(http.MethodPost, "/manage/api/authorization/confirm",
			[]byte(mustJSON(map[string]any{"album_id": stage3Album1, "confirm": true})), headers)
		completed <- resp.StatusCode
	}()

	if status := host.post(host.host.execute(host.next(handoffKindHostCheck))); status != http.StatusOK {
		t.Fatalf("host check result status=%d", status)
	}
	proof := host.host.execute(host.next(handoffKindProofCreate))
	if proof["ok"] != true {
		t.Fatalf("isolated Core fixture did not issue a proof: %v", proof)
	}

	store := readAuthzStore(t, fx.root)
	stored := singleOperation(t, store)
	if stored.AlbumID != stage3Album1 || len(stored.Grants) != 1 {
		t.Fatalf("unexpected stored attempt: %+v", stored)
	}
	stored.Grants[0].AlbumID = stage3Album2
	writeJSON(t, filepath.Join(fx.root, authzStoreFile), store)

	if status := host.post(proof); status != http.StatusOK {
		t.Fatalf("proof result must be acknowledged without write, got %d", status)
	}
	if status := <-completed; status != http.StatusOK {
		t.Fatalf("confirm must settle without an error, got %d", status)
	}

	fx.ext.mu.Lock()
	r06Calls := fx.ext.r06Calls
	bindingCount := len(fx.ext.bindings)
	fx.ext.mu.Unlock()
	if r06Calls != 0 || bindingCount != 0 {
		t.Fatalf("a drifted target must not reach R06: r06=%d bindings=%d", r06Calls, bindingCount)
	}
	failed := singleOperation(t, readAuthzStore(t, fx.root))
	if failed.Phase != authzPhaseFailed || failed.Code != "target_mismatch" ||
		!failed.NeedsReconfirm || failed.R06Attempted {
		t.Fatalf("drifted target must fail closed and ask for reconfirm: %+v", failed)
	}
}

// Stage 3 rework 2, create path: the r06_attempted marker must be on disk
// before R06 is sent. When the marker write fails, performCreateR06Locked
// returns the persistence error, R06 is never called, no binding is created
// and the operation keeps R06Attempted=false and stays retryable.
func TestStage3ReworkCreateR06BlocksWhenAttemptMarkerPersistFails(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	scope := pendingScopeKey(testInstanceID, fx.core.ts.URL, testSpaceID)
	const bindingID = "b444444444444444444444444444444444"
	const proofValue = "proofsecret-rework2-create"
	expires := time.Now().UTC().Add(5 * time.Minute)
	fx.ext.mu.Lock()
	fx.ext.proofs[proofValue] = &stage3ProofState{
		Value: proofValue, BindingID: bindingID, SpaceID: testSpaceID, Expires: expires,
	}
	fx.ext.mu.Unlock()

	now := fx.clock.Now()
	op := &authzOperation{
		ID: "az_stage3_rework2_create", AlbumID: stage3Album1, Mode: authzModeCreate,
		Phase: authzPhaseR06Unknown, SessionID: "ms_stage3_rework2",
		R06Key: "manage-authz-r06-rework2-create", BindingID: bindingID,
		ProofExpires: expires.Format(time.RFC3339),
		Grants:       []authzStoredGrant{{AlbumID: stage3Album1, Scopes: `["read"]`, IsDefault: true}},
		Outcome:      "pending", CreatedAt: now, UpdatedAt: now,
	}
	if err := fx.srv.authz.put(scope, op); err != nil {
		t.Fatalf("seed unsubmitted create operation: %v", err)
	}
	storePath := fx.srv.authz.path
	fx.srv.authz.path = filepath.Join(fx.root, "missing-dir", authzStoreFile)

	fx.srv.authzMu.Lock()
	err := fx.srv.performCreateR06Locked(context.Background(), scope, op, proofValue)
	fx.srv.authzMu.Unlock()
	if err == nil {
		t.Fatalf("a failed r06_attempted marker write must return a persistence error")
	}
	if op.R06Attempted {
		t.Fatalf("R06Attempted must remain false when the marker was not persisted: %+v", op)
	}
	fx.ext.mu.Lock()
	r06Calls := fx.ext.r06Calls
	bindingCount := len(fx.ext.bindings)
	fx.ext.mu.Unlock()
	if r06Calls != 0 || bindingCount != 0 {
		t.Fatalf("marker persistence failure must block R06: r06=%d bindings=%d", r06Calls, bindingCount)
	}

	fx.srv.authz.path = storePath
	stored := singleOperation(t, readAuthzStore(t, fx.root))
	if stored.ID != op.ID || stored.R06Attempted || stored.Phase != authzPhaseR06Unknown {
		t.Fatalf("stored operation must remain unsubmitted: %+v", stored)
	}

	// Once the store accepts writes again the same unsubmitted operation can
	// be retried; only then does the marker persist and R06 go out.
	fx.srv.authzMu.Lock()
	err = fx.srv.performCreateR06Locked(context.Background(), scope, op, proofValue)
	fx.srv.authzMu.Unlock()
	if err != nil {
		t.Fatalf("retry after store recovery: %v", err)
	}
	if !op.R06Attempted || op.Phase != authzPhaseDone || op.Outcome != "granted" {
		t.Fatalf("retried create R06 should complete after marker persisted: %+v", op)
	}
	fx.ext.mu.Lock()
	r06After := fx.ext.r06Calls
	bindingAfter := len(fx.ext.bindings)
	fx.ext.mu.Unlock()
	if r06After != 1 || bindingAfter != 1 {
		t.Fatalf("expected exactly one R06 and one binding after recovery: r06=%d bindings=%d", r06After, bindingAfter)
	}
}

// Stage 3 rework 2, update path: same guarantee for an update R06. A failed
// r06_attempted marker write returns the persistence error, sends no R06,
// leaves the existing binding untouched and keeps R06Attempted=false.
func TestStage3ReworkUpdateR06BlocksWhenAttemptMarkerPersistFails(t *testing.T) {
	fx := newStage3Fixture(t)
	seedStage3Albums(fx.core)
	const bindingID = "b555555555555555555555555555555555"
	fx.ext.addBinding(bindingID, testSpaceID, "host-a", "active", 2, []stage3GrantState{
		{AlbumID: stage3Album1, Scopes: []string{"read"}, IsDefault: true, Revision: 1},
		{AlbumID: stage3Album3, Scopes: []string{"read", "share"}, IsDefault: false, Revision: 2},
	})
	scope := pendingScopeKey(testInstanceID, fx.core.ts.URL, testSpaceID)
	now := fx.clock.Now()
	op := &authzOperation{
		ID: "az_stage3_rework2_update", AlbumID: stage3Album2, Mode: authzModeUpdate,
		Phase: authzPhaseR06Unknown, SessionID: "ms_stage3_rework2",
		R06Key: "manage-authz-r06-rework2-update", BindingID: bindingID, BaseRevision: 2,
		Grants: []authzStoredGrant{
			{AlbumID: stage3Album1, Scopes: `["read"]`, IsDefault: true},
			{AlbumID: stage3Album3, Scopes: `["read","share"]`, IsDefault: false},
			{AlbumID: stage3Album2, Scopes: `["read"]`, IsDefault: false},
		},
		Outcome: "pending", CreatedAt: now, UpdatedAt: now,
	}
	if err := fx.srv.authz.put(scope, op); err != nil {
		t.Fatalf("seed unsubmitted update operation: %v", err)
	}
	storePath := fx.srv.authz.path
	fx.srv.authz.path = filepath.Join(fx.root, "missing-dir", authzStoreFile)

	fx.srv.authzMu.Lock()
	err := fx.srv.performUpdateR06Locked(context.Background(), scope, op)
	fx.srv.authzMu.Unlock()
	if err == nil {
		t.Fatalf("a failed r06_attempted marker write must return a persistence error")
	}
	if op.R06Attempted {
		t.Fatalf("R06Attempted must remain false when the marker was not persisted: %+v", op)
	}
	fx.ext.mu.Lock()
	r06Calls := fx.ext.r06Calls
	bindingCount := len(fx.ext.bindings)
	b := fx.ext.bindings[bindingID]
	revision, liveGrants := int64(0), 0
	targetGranted := false
	if b != nil {
		revision = b.Revision
		for _, g := range b.Grants {
			if g.Revoked {
				continue
			}
			liveGrants++
			if g.AlbumID == stage3Album2 {
				targetGranted = true
			}
		}
	}
	fx.ext.mu.Unlock()
	if r06Calls != 0 || bindingCount != 1 || revision != 2 || liveGrants != 2 || targetGranted {
		t.Fatalf("marker persistence failure must block update R06 and keep the binding unchanged: r06=%d bindings=%d rev=%d live=%d targetGranted=%t",
			r06Calls, bindingCount, revision, liveGrants, targetGranted)
	}

	fx.srv.authz.path = storePath
	stored := singleOperation(t, readAuthzStore(t, fx.root))
	if stored.ID != op.ID || stored.R06Attempted || stored.Phase != authzPhaseR06Unknown {
		t.Fatalf("stored update operation must remain unsubmitted: %+v", stored)
	}

	// Retrying once the store accepts writes again persists the marker and
	// completes the update with all live grants preserved.
	fx.srv.authzMu.Lock()
	err = fx.srv.performUpdateR06Locked(context.Background(), scope, op)
	fx.srv.authzMu.Unlock()
	if err != nil {
		t.Fatalf("retry after store recovery: %v", err)
	}
	if !op.R06Attempted || op.Phase != authzPhaseDone || op.Outcome != "granted" {
		t.Fatalf("retried update R06 should complete after marker persisted: %+v", op)
	}
	fx.ext.mu.Lock()
	r06After := fx.ext.r06Calls
	bindingAfter := len(fx.ext.bindings)
	after := fx.ext.bindings[bindingID]
	afterRev, afterLive := int64(0), 0
	hasTarget := false
	if after != nil {
		afterRev = after.Revision
		for _, g := range after.Grants {
			if g.Revoked {
				continue
			}
			afterLive++
			if g.AlbumID == stage3Album2 && len(g.Scopes) == 1 && g.Scopes[0] == "read" {
				hasTarget = true
			}
		}
	}
	fx.ext.mu.Unlock()
	if r06After != 1 || bindingAfter != 1 || afterRev != 3 || afterLive != 3 || !hasTarget {
		t.Fatalf("expected one update R06 preserving all grants: r06=%d bindings=%d rev=%d live=%d target=%t",
			r06After, bindingAfter, afterRev, afterLive, hasTarget)
	}
}
