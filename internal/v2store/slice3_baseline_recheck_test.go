package v2store

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestSlice3V2SchemaRisksReproduced documents the two pre-upgrade engineering
// risks required by the slice 3 task: the v2 deliveries.status CHECK rejects
// handed_off, and the v2 version_id-based in-flight unique index allows a
// replacement version of the same logical photo to bypass the lease.
func TestSlice3V2SchemaRisksReproduced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2", "tokilife_v2.db")
	db := buildRawSchemaDB(t, path, 2)
	defer db.Close()

	if _, err := db.Exec(`INSERT INTO characters (character_id, owner_id, display_name, album_id, album_name, album_mode, album_timezone, album_revision, created_ms, updated_ms)
		VALUES ('c1','o1','小蓝','a1','','standalone','Asia/Shanghai',1,1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO bindings (binding_id, owner_id, host_id, subject_digest, granted_ms, revision, created_ms, updated_ms)
		VALUES ('b1','o1','host-1','subj-1',1,1,1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
		media_type, purpose, source_ref, visual_summary, availability, created_ms, updated_ms)
		VALUES ('v-old','o1','c1','a1','p-shared',?,'storage/o1/c1/assets/daily/old.png','image','daily','src-old','old','archived',1,1)`,
		strings.Repeat("aa", 32)); err != nil {
		t.Fatal(err)
	}
	_, err := db.Exec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		kind, status, handed_off_ms, evidence_level, created_ms, updated_ms)
		VALUES ('d-handoff','o1','c1','a1','b1','v-old','daily','handed_off',1,'best_effort',1,1)`)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "check constraint") {
		t.Fatalf("v2 schema handed_off insert err = %v, want CHECK constraint failure", err)
	}
	// Old in-flight unique index keyed only by version_id accepts another
	// version of the same logical photo.
	if _, err := db.Exec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		kind, status, lease_expires_ms, created_ms, updated_ms)
		VALUES ('d-old','o1','c1','a1','b1','v-old','daily','reserved',9999999999999,1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		kind, status, lease_expires_ms, created_ms, updated_ms)
		VALUES ('d-new','o1','c1','a1','b1','v-new','daily','reserved',9999999999999,1,1)`); err != nil {
		t.Fatalf("v2 same-photo new-version bypass should have been accepted: %v", err)
	}
}
