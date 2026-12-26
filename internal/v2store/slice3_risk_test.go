package v2store

import (
	"database/sql"
	"strings"
	"testing"
)

// TestSlice3RiskHandedOffStatusAccepted verifies the deliveries.status CHECK
// accepts handed_off after the slice 3 schema migration. Before migration v3
// this insert is rejected by the v1 CHECK constraint.
func TestSlice3RiskHandedOffStatusAccepted(t *testing.T) {
	s := openTestStore(t)
	albumID := seedSpace(t, s, "o1", "c1")
	seedBinding(t, s, "o1", "b1", "host-1", "subj-1")
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if wtx != nil {
			wtx.Rollback()
		}
	}()
	_, err = wtx.Tx().Exec(
		`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
			photo_id, kind, status, handed_off_ms, evidence_level, created_ms, updated_ms)
		 VALUES ('d-handoff', 'o1', 'c1', ?, 'b1', 'v-1', 'p-1', 'daily', 'handed_off', 10, 'best_effort', 1, 1)`,
		albumID)
	if err != nil {
		t.Fatalf("handed_off delivery rejected: %v", err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	wtx = nil
}

// TestSlice3RiskLogicalPhotoOccupancyAcrossVersions verifies an in-flight
// reservation on one version of a logical photo blocks a new reservation for
// a replacement version of the same logical photo. The v1 unique index keyed
// only by version_id let the second version bypass the single-photo lease.
func TestSlice3RiskLogicalPhotoOccupancyAcrossVersions(t *testing.T) {
	s := openTestStore(t)
	albumID := seedSpace(t, s, "o1", "c1")
	seedBinding(t, s, "o1", "b1", "host-1", "subj-1")

	// Two immutable versions for the same logical photo: v-old archived and
	// v-new current.
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
			media_type, purpose, source_ref, visual_summary, availability, created_ms, updated_ms)
		 VALUES ('v-old', 'o1', 'c1', ?, 'p-shared', '` + strings.Repeat("ab", 32) + `',
			'storage/o1/c1/assets/daily/old.png', 'image', 'daily', 'src-old', 'old', 'archived', 1, 1)`,
		`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
			media_type, purpose, source_ref, visual_summary, availability, created_ms, updated_ms)
		 VALUES ('v-new', 'o1', 'c1', ?, 'p-shared', '` + strings.Repeat("cd", 32) + `',
			'storage/o1/c1/assets/daily/new.png', 'image', 'daily', 'src-new', 'new', 'current', 1, 1)`,
		`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
			photo_id, kind, status, lease_expires_ms, occupied, created_ms, updated_ms)
		 VALUES ('d-old', 'o1', 'c1', ?, 'b1', 'v-old', 'p-shared', 'daily', 'reserved', 9999999999999, 1, 1, 1)`,
	} {
		if _, err := wtx.Tx().Exec(stmt, albumID); err != nil {
			wtx.Rollback()
			t.Fatalf("seed: %v", err)
		}
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}

	wtx, err = s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	_, err = wtx.Tx().Exec(
		`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
			photo_id, kind, status, lease_expires_ms, occupied, created_ms, updated_ms)
		 VALUES ('d-new', 'o1', 'c1', ?, 'b1', 'v-new', 'p-shared', 'daily', 'reserved', 9999999999999, 1, 1, 1)`,
		albumID)
	if err == nil {
		wtx.Rollback()
		t.Fatal("second in-flight reservation for another version of the same logical photo succeeded")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "unique") {
		t.Logf("second reservation rejected by: %v", err)
	}
	wtx.Rollback()
	_ = sql.ErrNoRows
}
