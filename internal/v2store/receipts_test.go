package v2store

import (
	"errors"
	"sync"
	"testing"
)

// TestReceiptReplayConflictAndIsolation verifies the receipt ledger order:
// replay returns the original target without re-running exec, different args
// under the same key conflict, and different principals are isolated.
func TestReceiptReplayConflictAndIsolation(t *testing.T) {
	s := openTestStore(t)
	var mu sync.Mutex
	calls := 0
	fp := Fingerprint("POST", "/v2/characters", `{"display_name":"小蓝"}`, "")
	op := IdempotentOp{
		PrincipalKey:   OwnerPrincipal("o1"),
		IdempotencyKey: "k1",
		Action:         "character.create",
		Fingerprint:    fp,
		Source:         "http",
	}
	exec := func(tx *WriteTx) (ExecOutcome, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		cid := NewID("c")
		if err := s.CreateCharacter(tx, cid, "o1", "小蓝"); err != nil {
			return ExecOutcome{}, err
		}
		return ExecOutcome{Decision: DecisionApplied, TargetType: "character", TargetID: cid}, nil
	}
	r1, err := s.RunIdempotent(op, exec)
	if err != nil || r1.Replayed {
		t.Fatalf("first run = %+v err %v", r1, err)
	}
	r2, err := s.RunIdempotent(op, exec)
	if err != nil || !r2.Replayed || r2.TargetID != r1.TargetID {
		t.Fatalf("replay = %+v err %v; want target %s", r2, err, r1.TargetID)
	}
	if calls != 1 {
		t.Fatalf("exec called %d times on replay, want 1", calls)
	}
	opConflict := op
	opConflict.Fingerprint = Fingerprint("POST", "/v2/characters", `{"display_name":"小蓝"}`, "diff")
	if _, err := s.RunIdempotent(opConflict, exec); !errors.Is(err, ErrKeyConflict) {
		t.Fatalf("conflict err = %v, want ErrKeyConflict", err)
	}
	if calls != 1 {
		t.Fatalf("conflict invoked exec; calls=%d", calls)
	}
	opOther := op
	opOther.PrincipalKey = OwnerPrincipal("o2")
	r3, err := s.RunIdempotent(opOther, exec)
	if err != nil || r3.TargetID == r1.TargetID {
		t.Fatalf("other principal same key = %+v err %v", r3, err)
	}
	if calls != 2 {
		t.Fatalf("different principal should execute; calls=%d", calls)
	}
}

// TestReceiptInsertFailureRollsBackBusiness verifies business writes and the
// receipt share one transaction: if the receipt insert fails, no partial
// business row remains.
func TestReceiptInsertFailureRollsBackBusiness(t *testing.T) {
	s := openTestStore(t)
	seedBinding(t, s, "o1", "b1", "host-1", "subj-1")

	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wtx.Tx().Exec(
		`INSERT INTO operations (principal_key, idempotency_key, fingerprint, action, decision,
			binding_id, event_id, created_ms, updated_ms)
		 VALUES ('owner:seed', 'seed-key', 'fp', 'photo.request', 'joined', 'b1', 'ev-1', 1, 1)`); err != nil {
		wtx.Rollback()
		t.Fatalf("seed event receipt: %v", err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}

	op := IdempotentOp{
		PrincipalKey:   OwnerPrincipal("o1"),
		IdempotencyKey: "k-fail",
		Action:         "character.create",
		Fingerprint:    "fp",
		Source:         "http",
		BindingID:      "b1",
		EventID:        "ev-1", // duplicates the partial event index
	}
	_, err = s.RunIdempotent(op, func(tx *WriteTx) (ExecOutcome, error) {
		if err := s.CreateCharacter(tx, "c-partial", "o1", "小蓝"); err != nil {
			return ExecOutcome{}, err
		}
		return ExecOutcome{Decision: DecisionApplied, TargetType: "character", TargetID: "c-partial"}, nil
	})
	if err == nil {
		t.Fatal("expected receipt insert failure, got nil")
	}
	var chars, receipts int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM characters WHERE character_id = 'c-partial'`).Scan(&chars); err != nil {
		t.Fatal(err)
	}
	if chars != 0 {
		t.Fatalf("character row leaked after failed receipt: %d", chars)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM operations`).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if receipts != 1 {
		t.Fatalf("receipt count = %d, want 1 (seed only)", receipts)
	}
}

// TestConstraintOperationsEventShape verifies ordinary NULL event columns
// coexist while event receipts must fill both binding_id and event_id.
func TestConstraintOperationsEventShape(t *testing.T) {
	s := openTestStore(t)
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wtx.Tx().Exec(
		`INSERT INTO operations (principal_key, idempotency_key, fingerprint, action, decision, created_ms, updated_ms)
		 VALUES ('owner:o1', 'k1', 'fp', 'character.create', 'applied', 1, 1)`); err != nil {
		wtx.Rollback()
		t.Fatal(err)
	}
	if _, err := wtx.Tx().Exec(
		`INSERT INTO operations (principal_key, idempotency_key, fingerprint, action, decision,
			binding_id, created_ms, updated_ms)
		 VALUES ('owner:o1', 'k2', 'fp', 'photo.request', 'joined', 'b1', 1, 1)`); err == nil {
		wtx.Rollback()
		t.Fatal("event receipt with only binding_id must be rejected")
	}
	wtx.Rollback()
}

// TestReplaceGrantsVersionedAndSpaceScoped verifies the service-layer grant
// rules inside the transaction: default swap order, cross-space rejection,
// stale revision rejection, and soft revoke keeping characters.
func TestReplaceGrantsVersionedAndSpaceScoped(t *testing.T) {
	s := openTestStore(t)
	album1 := seedSpace(t, s, "o1", "c1")
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateCharacter(wtx, "c2", "o1", "小白"); err != nil {
		wtx.Rollback()
		t.Fatal(err)
	}
	album2 := NewID("a")
	if _, err := s.CreateAlbum(wtx, "o1", "c2", album2, "", "standalone", "Asia/Shanghai", AlbumPolicy{}); err != nil {
		wtx.Rollback()
		t.Fatal(err)
	}
	if err := s.CreateBinding(wtx, BindingRow{
		BindingID: "b1", OwnerID: "o1", HostID: "host-1", SubjectDigest: "subj-1",
	}, []GrantInput{{AlbumID: album1, Scopes: `["read"]`, IsDefault: true}}); err != nil {
		wtx.Rollback()
		t.Fatal(err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Default swap: new default listed first must not trip the partial index.
	wtx, _ = s.BeginWrite()
	rev, err := s.ReplaceGrants(wtx, "o1", "b1", 1, []GrantInput{
		{AlbumID: album2, Scopes: `["read"]`, IsDefault: true},
		{AlbumID: album1, Scopes: `["read","share"]`},
	})
	if err != nil {
		wtx.Rollback()
		t.Fatalf("default swap: %v", err)
	}
	if rev != 2 {
		t.Fatalf("revision = %d, want 2", rev)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	live, err := s.ListLiveGrants("b1")
	if err != nil || len(live) != 2 {
		t.Fatalf("live grants = %v err %v", live, err)
	}
	for _, g := range live {
		if g.AlbumID == album2 && !g.IsDefault {
			t.Fatal("album2 should be default")
		}
		if g.AlbumID == album1 && g.IsDefault {
			t.Fatal("album1 should no longer be default")
		}
	}

	// Stale revision is rejected without partial writes.
	wtx, _ = s.BeginWrite()
	if _, err := s.ReplaceGrants(wtx, "o1", "b1", 1, nil); !errors.Is(err, ErrRevisionConflict) {
		wtx.Rollback()
		t.Fatalf("stale revision err = %v, want ErrRevisionConflict", err)
	}
	wtx.Rollback()

	// Cross-space album is rejected inside the transaction.
	albumOther := seedSpace(t, s, "o2", "c9")
	wtx, _ = s.BeginWrite()
	if _, err := s.ReplaceGrants(wtx, "o1", "b1", 2, []GrantInput{{AlbumID: albumOther, Scopes: `[]`}}); !errors.Is(err, ErrInvalidGrants) {
		wtx.Rollback()
		t.Fatalf("cross-space grant err = %v, want ErrInvalidGrants", err)
	}
	wtx.Rollback()

	// CreateBinding also rejects cross-space grants and duplicate defaults.
	wtx, _ = s.BeginWrite()
	err = s.CreateBinding(wtx, BindingRow{
		BindingID: "b2", OwnerID: "o1", HostID: "host-2", SubjectDigest: "subj-2",
	}, []GrantInput{{AlbumID: albumOther, Scopes: `[]`}})
	wtx.Rollback()
	if !errors.Is(err, ErrInvalidGrants) {
		t.Fatalf("CreateBinding cross-space err = %v", err)
	}

	// Soft revoke requires the right revision and never deletes characters.
	wtx, _ = s.BeginWrite()
	if _, err := s.RevokeBinding(wtx, "o1", "b1", 1); !errors.Is(err, ErrRevisionConflict) {
		wtx.Rollback()
		t.Fatalf("stale revoke err = %v, want ErrRevisionConflict", err)
	}
	wtx.Rollback()
	wtx, _ = s.BeginWrite()
	if _, err := s.RevokeBinding(wtx, "o1", "b1", 2); err != nil {
		wtx.Rollback()
		t.Fatal(err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	live, _ = s.ListLiveGrants("b1")
	if len(live) != 0 {
		t.Fatalf("revoked binding still has live grants: %v", live)
	}
	chars, _ := s.ListCharactersByOwner("o1", 10, "")
	if len(chars) != 2 {
		t.Fatalf("characters after unbind = %d, want 2", len(chars))
	}

	// Foreign key enforcement: a grant for an unknown binding is rejected.
	wtx, _ = s.BeginWrite()
	_, err = wtx.Tx().Exec(
		`INSERT INTO grants (binding_id, album_id, owner_id, scopes_json, is_default, granted_ms, revision, created_ms, updated_ms)
		 VALUES ('b-missing', ?, 'o1', '[]', 0, 1, 1, 1, 1)`, album1)
	wtx.Rollback()
	if err == nil {
		t.Fatal("grant with unknown binding must fail the foreign key")
	}
}

// TestDeliveryEvidenceUpgradeAndGenerationWriteOnce verifies evidence may
// upgrade best_effort -> channel but never downgrade, and generation dispatch
// / release timestamps are write-once.
func TestDeliveryEvidenceUpgradeAndGenerationWriteOnce(t *testing.T) {
	s := openTestStore(t)
	albumID := seedSpace(t, s, "o1", "c1")
	seedBinding(t, s, "o1", "b1", "host-1", "subj-1")
	wtx, _ := s.BeginWrite()
	if _, err := wtx.Tx().Exec(
		`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
			kind, status, created_ms, updated_ms)
		 VALUES ('d1', 'o1', 'c1', ?, 'b1', 'v-1', 'daily', 'reserved', 1, 1)`, albumID); err != nil {
		wtx.Rollback()
		t.Fatal(err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	wtx, _ = s.BeginWrite()
	if _, err := wtx.Tx().Exec(
		`UPDATE deliveries SET status='confirmed', handed_off_ms=10, confirmed_ms=20, evidence_level='best_effort'
		 WHERE delivery_id='d1'`); err != nil {
		wtx.Rollback()
		t.Fatalf("handoff: %v", err)
	}
	if _, err := wtx.Tx().Exec(`UPDATE deliveries SET evidence_level='channel' WHERE delivery_id='d1'`); err != nil {
		wtx.Rollback()
		t.Fatalf("evidence upgrade: %v", err)
	}
	if _, err := wtx.Tx().Exec(`UPDATE deliveries SET evidence_level='best_effort' WHERE delivery_id='d1'`); err == nil {
		wtx.Rollback()
		t.Fatal("evidence downgrade must be rejected")
	}
	if _, err := wtx.Tx().Exec(`UPDATE deliveries SET handed_off_ms=11 WHERE delivery_id='d1'`); err == nil {
		wtx.Rollback()
		t.Fatal("hand-off timestamp rewrite must be rejected")
	}
	wtx.Rollback()

	// Generation dispatch/release facts are write-once.
	wtx, _ = s.BeginWrite()
	if _, err := wtx.Tx().Exec(
		`INSERT INTO generations (task_id, owner_id, character_id, album_id, gap_digest, trigger_kind,
			state, estimate_units, quota_day, quota_timezone, created_ms, updated_ms)
		 VALUES ('g1', 'o1', 'c1', ?, 'gap-1', 'agent', 'queued', 1, '2026-12-16', 'Asia/Shanghai', 1, 1)`, albumID); err != nil {
		wtx.Rollback()
		t.Fatal(err)
	}
	if _, err := wtx.Tx().Exec(
		`UPDATE generations SET state='dispatched', dispatched_ms=5 WHERE task_id='g1'`); err != nil {
		wtx.Rollback()
		t.Fatalf("dispatch: %v", err)
	}
	if _, err := wtx.Tx().Exec(`UPDATE generations SET dispatched_ms=6 WHERE task_id='g1'`); err == nil {
		wtx.Rollback()
		t.Fatal("dispatch permit rewrite must be rejected")
	}
	if _, err := wtx.Tx().Exec(`UPDATE generations SET state='queued' WHERE task_id='g1'`); err == nil {
		wtx.Rollback()
		t.Fatal("dispatched task must not return to queued")
	}
	wtx.Rollback()
}
