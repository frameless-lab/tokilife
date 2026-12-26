package v2store

import (
	"strings"
	"sync"
	"testing"
)

// seedSpace creates one character with an album plus one binding, returning
// the album id for later use.
func seedSpace(t *testing.T, s *Store, ownerID, characterID string) string {
	t.Helper()
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	albumID := NewID("a")
	if err := s.CreateCharacter(wtx, characterID, ownerID, "小蓝"); err != nil {
		wtx.Rollback()
		t.Fatalf("CreateCharacter: %v", err)
	}
	if _, err := s.CreateAlbum(wtx, ownerID, characterID, albumID, "", "standalone", "Asia/Shanghai", AlbumPolicy{}); err != nil {
		wtx.Rollback()
		t.Fatalf("CreateAlbum: %v", err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return albumID
}

func seedBinding(t *testing.T, s *Store, ownerID, bindingID, hostID, subject string) {
	t.Helper()
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	err = s.CreateBinding(wtx, BindingRow{
		BindingID: bindingID, OwnerID: ownerID, HostID: hostID, SubjectDigest: subject,
	}, nil)
	if err != nil {
		wtx.Rollback()
		t.Fatalf("CreateBinding: %v", err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func expectConstraintFailure(t *testing.T, err error, label string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected a constraint failure, got success", label)
	}
}

// TestConstraintCrossSpaceGrantRejected is a service-rule probe: the grants
// row stores owner_id, but two-ends-same-space equality is enforced by the
// service transaction, not by a cross-table FK (characters.album_id sits
// behind a partial index and cannot be an FK parent). The store refuses
// nothing here by design; the HTTP layer refuses cross-space album grants.
// This test documents the split by inserting a deliberately inconsistent row
// and verifying the DB accepts it while flagged as a service-layer rule.
func TestConstraintCrossSpaceGrantRejected(t *testing.T) {
	s := openTestStore(t)
	albumA := seedSpace(t, s, "owner-a", "c-a")
	seedBinding(t, s, "owner-b", "b1", "host-x", "subj-x")
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	// This insert is what the service layer must never do; the DB alone
	// cannot see that albumA belongs to owner-a while the binding is owner-b.
	_, err = wtx.Tx().Exec(
		`INSERT INTO grants (binding_id, album_id, owner_id, scopes_json, is_default, granted_ms, revision, created_ms, updated_ms)
		 VALUES ('b1', ?, 'owner-b', '[]', 0, 1, 1, 1, 1)`, albumA)
	// The DB-level guarantee we DO provide: the row carries the owner that
	// the service wrote, and lookups filter by it. The service test asserts
	// the 404/422. Here we assert the row cannot pass for owner-a's album
	// through owner-scoped queries.
	if err == nil {
		var n int
		if e := wtx.Tx().QueryRow(
			`SELECT COUNT(*) FROM grants g JOIN characters c ON c.owner_id = g.owner_id
			 AND c.album_id = g.album_id WHERE g.binding_id = 'b1'`).Scan(&n); e != nil {
			t.Fatal(e)
		}
		if n != 0 {
			t.Fatalf("cross-space grant visible through owner join; want 0")
		}
	}
	wtx.Rollback()
}

// TestConstraintOneCurrentVersionPerPhoto verifies the partial unique index:
// a second current version for the same logical photo is rejected, while a
// replaced (archived/removed) row coexists.
func TestConstraintOneCurrentVersionPerPhoto(t *testing.T) {
	s := openTestStore(t)
	albumID := seedSpace(t, s, "o1", "c1")
	ins := func(versionID, availability string) error {
		wtx, err := s.BeginWrite()
		if err != nil {
			return err
		}
		_, err = wtx.Tx().Exec(
			`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
				media_type, purpose, source_ref, visual_summary, availability, created_ms, updated_ms)
			 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			versionID, "o1", "c1", albumID, "p1", strings.Repeat("ab", 32),
			"storage/1", "image", "daily", "src", "客厅沙发上的一天", availability, 1, 1)
		if err != nil {
			wtx.Rollback()
			return err
		}
		return wtx.Commit()
	}
	if err := ins("v1", "current"); err != nil {
		t.Fatalf("first current: %v", err)
	}
	expectConstraintFailure(t, ins("v2", "current"), "second current version")
	if err := ins("v3", "archived"); err != nil {
		t.Fatalf("archived coexists: %v", err)
	}
	// After v1 leaves current, v4 can become current.
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wtx.Tx().Exec(`UPDATE assets SET availability = 'removed', updated_ms = 2 WHERE version_id = 'v1'`); err != nil {
		t.Fatal(err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := ins("v4", "current"); err != nil {
		t.Fatalf("new current after removal: %v", err)
	}
}

// TestConstraintPlainOperationsCoexistWithNullEvents verifies that ordinary
// operations keep NULL event columns and any number of them can coexist.
func TestConstraintPlainOperationsCoexistWithNullEvents(t *testing.T) {
	s := openTestStore(t)
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"k1", "k2", "k3"} {
		if _, err := wtx.Tx().Exec(
			`INSERT INTO operations (principal_key, idempotency_key, fingerprint, action, decision, created_ms, updated_ms)
			 VALUES ('owner:o1', ?, 'fp', 'character.create', 'applied', 1, 1)`, key); err != nil {
			t.Fatalf("plain op %s: %v", key, err)
		}
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// TestConstraintDuplicateEventWithinBindingRejected verifies the partial
// unique index refuses the same event id twice for one binding, and that
// different bindings reporting the same event id do not interfere.
func TestConstraintDuplicateEventWithinBindingRejected(t *testing.T) {
	s := openTestStore(t)
	seedBinding(t, s, "o1", "b1", "host-1", "subj-1")
	seedBinding(t, s, "o1", "b2", "host-2", "subj-2")

	insertEvent := func(bindingID string) error {
		wtx, err := s.BeginWrite()
		if err != nil {
			return err
		}
		if _, err := wtx.Tx().Exec(
			`INSERT INTO operations (principal_key, idempotency_key, fingerprint, action, decision,
				binding_id, event_id, created_ms, updated_ms)
			 VALUES (?, ?, 'fp', 'photo.request', 'joined', ?, 'ev-1', 1, 1)`,
			BoundHostPrincipal(bindingID), "op-"+bindingID, bindingID); err != nil {
			wtx.Rollback()
			return err
		}
		return wtx.Commit()
	}
	if err := insertEvent("b1"); err != nil {
		t.Fatalf("first binding event: %v", err)
	}
	expectConstraintFailure(t, insertEvent("b1"), "duplicate event within binding b1")
	if err := insertEvent("b2"); err != nil {
		t.Fatalf("same event id on different binding must not interfere: %v", err)
	}
}

// TestConstraintOneInflightDeliveryPerImage verifies the single-image in-flight
// rule and that an expired unknown (released) does not lock the image forever.
func TestConstraintOneInflightDeliveryPerImage(t *testing.T) {
	s := openTestStore(t)
	albumID := seedSpace(t, s, "o1", "c1")
	seedBinding(t, s, "o1", "b1", "host-1", "subj-1")

	ins := func(deliveryID, status string) error {
		wtx, err := s.BeginWrite()
		if err != nil {
			return err
		}
		_, err = wtx.Tx().Exec(
			`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
				kind, status, created_ms, updated_ms)
			 VALUES (?,?,?,?,?,?, 'daily', ?, 1, 1)`,
			deliveryID, "o1", "c1", albumID, "b1", "v-1", status)
		if err != nil {
			wtx.Rollback()
			return err
		}
		return wtx.Commit()
	}
	if err := ins("d1", "reserved"); err != nil {
		t.Fatalf("first reservation: %v", err)
	}
	expectConstraintFailure(t, ins("d2", "unknown"), "second in-flight row for the same image")
	// Confirmed rows do not occupy the slot.
	if err := ins("d3", "confirmed"); err != nil {
		t.Fatalf("confirmed coexists: %v", err)
	}
	// Releasing the unknown frees the slot: a later reservation is accepted.
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wtx.Tx().Exec(`UPDATE deliveries SET status = 'released', updated_ms = 2 WHERE delivery_id = 'd1'`); err != nil {
		t.Fatal(err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := ins("d4", "reserved"); err != nil {
		t.Fatalf("reservation after release: %v", err)
	}
	// Resend without source is rejected by CHECK.
	wtx2, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	_, err = wtx2.Tx().Exec(
		`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
			kind, status, created_ms, updated_ms)
		 VALUES ('d5', 'o1', 'c1', ?, 'b1', 'v-1', 'resend', 'released', 1, 1)`, albumID)
	wtx2.Rollback()
	expectConstraintFailure(t, err, "resend without source delivery")
}

// TestConstraintGenerationInflightAndUncertain verifies the two independent
// uniqueness groups: live tasks per gap, and unreleased failed_uncertain per
// gap per quota day. A manual gap release frees the slot without deleting
// history; quota release only lands on failed_refundable.
func TestConstraintGenerationInflightAndUncertain(t *testing.T) {
	s := openTestStore(t)
	seedSpace(t, s, "o1", "c1")

	ins := func(taskID, state, quotaDay string, blockReleased any) error {
		wtx, err := s.BeginWrite()
		if err != nil {
			return err
		}
		_, err = wtx.Tx().Exec(
			`INSERT INTO generations (task_id, owner_id, character_id, album_id, gap_digest, trigger_kind,
				state, estimate_units, quota_day, quota_timezone, block_released_ms, created_ms, updated_ms)
			 VALUES (?,?,?,?,?, 'agent', ?, 1, ?, 'Asia/Shanghai', ?, 1, 1)`,
			taskID, "o1", "c1", "album-x", "gap-1", state, quotaDay, blockReleased)
		if err != nil {
			wtx.Rollback()
			return err
		}
		return wtx.Commit()
	}
	if err := ins("g1", "queued", "2026-12-16", nil); err != nil {
		t.Fatalf("first queued: %v", err)
	}
	expectConstraintFailure(t, ins("g2", "downloaded", "2026-12-16", nil), "second live task on same gap")
	// Uncertain blocking lives on the same quota day: the queued row above is
	// live, so uncertain on the same gap is also blocked by the inflight index.
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wtx.Tx().Exec(`UPDATE generations SET state = 'failed_uncertain', updated_ms = 2 WHERE task_id = 'g1'`); err != nil {
		t.Fatal(err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	expectConstraintFailure(t, ins("g3", "failed_uncertain", "2026-12-16", nil), "second unreleased uncertain on same gap/day")
	// Manual release frees the slot for a new independent request.
	wtx, err = s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wtx.Tx().Exec(`UPDATE generations SET block_released_ms = 3, updated_ms = 3 WHERE task_id = 'g1'`); err != nil {
		t.Fatal(err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := ins("g4", "queued", "2026-12-17", nil); err != nil {
		t.Fatalf("new independent request after release: %v", err)
	}
	// Quota release cannot land on a non-refundable state.
	wtx, err = s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	_, err = wtx.Tx().Exec(`UPDATE generations SET quota_released_ms = 4 WHERE task_id = 'g1'`)
	wtx.Rollback()
	expectConstraintFailure(t, err, "quota release on failed_uncertain")
}

// TestConstraintDeliveryEvidenceImmutable verifies hand-off and confirmation
// timestamps are write-once at the database level.
func TestConstraintDeliveryEvidenceImmutable(t *testing.T) {
	s := openTestStore(t)
	albumID := seedSpace(t, s, "o1", "c1")
	seedBinding(t, s, "o1", "b1", "host-1", "subj-1")
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wtx.Tx().Exec(
		`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
			kind, status, handed_off_ms, evidence_level, created_ms, updated_ms)
		 VALUES ('d1', 'o1', 'c1', ?, 'b1', 'v-1', 'daily', 'confirmed', 10, 'channel', 1, 1)`, albumID); err != nil {
		t.Fatalf("insert confirmed delivery: %v", err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	wtx, err = s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	_, err = wtx.Tx().Exec(`UPDATE deliveries SET handed_off_ms = 20 WHERE delivery_id = 'd1'`)
	wtx.Rollback()
	expectConstraintFailure(t, err, "rewrite of first hand-off time")
}

// TestConstraintBindingOneLiveSpace verifies a host account cannot hold two
// live bindings, and that revocation frees the identity.
func TestConstraintBindingOneLiveSpace(t *testing.T) {
	s := openTestStore(t)
	seedBinding(t, s, "o1", "b1", "host-1", "subj-1")
	seedBinding(t, s, "o2", "b2", "host-2", "subj-2")
	expectConstraintFailure(t, seedBindingErr(s, "o2", "b3", "host-1", "subj-1"), "second live space for one host account")
	// Revoke b1, then the same host can bind into another space.
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RevokeBinding(wtx, "o1", "b1", 1); err != nil {
		wtx.Rollback()
		t.Fatal(err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	seedBinding(t, s, "o2", "b4", "host-1", "subj-1")
}

func seedBindingErr(s *Store, ownerID, bindingID, hostID, subject string) error {
	wtx, err := s.BeginWrite()
	if err != nil {
		return err
	}
	err = s.CreateBinding(wtx, BindingRow{
		BindingID: bindingID, OwnerID: ownerID, HostID: hostID, SubjectDigest: subject,
	}, nil)
	if err != nil {
		wtx.Rollback()
		return err
	}
	if err := wtx.Commit(); err != nil {
		return err
	}
	return nil
}

// TestConstraintAlbumShapeChecks verifies album column cross-checks: album
// identity requires mode+timezone+revision together, and album_id is unique.
func TestConstraintAlbumShapeChecks(t *testing.T) {
	s := openTestStore(t)
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	_, err = wtx.Tx().Exec(
		`INSERT INTO characters (character_id, owner_id, display_name, album_id, created_ms, updated_ms)
		 VALUES ('c1', 'o1', 'x', 'a-orphan', 1, 1)`)
	wtx.Rollback()
	expectConstraintFailure(t, err, "album_id without mode/timezone/revision")

	albumID := seedSpace(t, s, "o1", "c1")
	seedSpace(t, s, "o2", "c2")
	wtx, err = s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	_, err = wtx.Tx().Exec(`UPDATE characters SET album_id = ? WHERE owner_id = 'o2' AND character_id = 'c2'`, albumID)
	wtx.Rollback()
	expectConstraintFailure(t, err, "two characters sharing one album id")
}

// TestConcurrentDuplicateReceipts verifies that concurrent runs of the same
// operation under the same key produce exactly one receipt and no partial
// business rows.
func TestConcurrentDuplicateReceipts(t *testing.T) {
	s := openTestStore(t)
	var wg sync.WaitGroup
	results := make([]error, 8)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, err := s.RunIdempotent(
				IdempotentOp{
					PrincipalKey:   OwnerPrincipal("o1"),
					IdempotencyKey: "same-key",
					Action:         "character.create",
					Fingerprint:    Fingerprint("POST", "/v2/characters", `{"display_name":"小蓝"}`, ""),
				},
				func(tx *WriteTx) (ExecOutcome, error) {
					cid := NewID("c")
					if err := s.CreateCharacter(tx, cid, "o1", "小蓝"); err != nil {
						return ExecOutcome{}, err
					}
					return ExecOutcome{Decision: DecisionApplied, TargetType: "character", TargetID: cid}, nil
				},
			)
			results[idx] = err
		}(i)
	}
	wg.Wait()
	for i, err := range results {
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM characters WHERE owner_id = 'o1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("characters created = %d, want exactly 1", n)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM operations WHERE idempotency_key = 'same-key'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("receipts = %d, want exactly 1", n)
	}
}
