package v2store

import (
	"database/sql"
	"strings"
	"testing"
)

// TestAssetSummaryAndNoteShape verifies the storage shape of assets: the
// model-facing visual_summary is required, the optional character_note is
// stored separately and nullable, and finished photos require an album and a
// storage reference while current.
func TestAssetSummaryAndNoteShape(t *testing.T) {
	s := openTestStore(t)
	albumID := seedSpace(t, s, "o1", "c1")
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wtx.Tx().Exec(
		`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
			media_type, purpose, source_ref, visual_summary, character_note, availability, created_ms, updated_ms)
		 VALUES ('v1','o1','c1',?, 'p1', ?, 'storage/1', 'image', 'daily', 'src1', '客厅沙发上的一天', NULL, 'current', 1, 1)`,
		albumID, strings.Repeat("ab", 32)); err != nil {
		wtx.Rollback()
		t.Fatalf("insert daily asset: %v", err)
	}
	if _, err := wtx.Tx().Exec(
		`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
			media_type, purpose, source_ref, visual_summary, character_note, availability, created_ms, updated_ms)
		 VALUES ('v2','o1','c1',?, 'p2', ?, 'storage/2', 'image', 'reference', 'src2', '正脸参考', '怕冷', 'current', 1, 1)`,
		albumID, strings.Repeat("cd", 32)); err != nil {
		wtx.Rollback()
		t.Fatalf("insert reference asset with note: %v", err)
	}
	var summary string
	var note sql.NullString
	if err := wtx.Tx().QueryRow(`SELECT visual_summary, character_note FROM assets WHERE version_id='v1'`).Scan(&summary, &note); err != nil {
		wtx.Rollback()
		t.Fatal(err)
	}
	if summary != "客厅沙发上的一天" || note.Valid {
		wtx.Rollback()
		t.Fatalf("v1 summary=%q note=%v", summary, note)
	}
	if err := wtx.Tx().QueryRow(`SELECT character_note FROM assets WHERE version_id='v2'`).Scan(&note); err != nil {
		wtx.Rollback()
		t.Fatal(err)
	}
	if !note.Valid || note.String != "怕冷" {
		wtx.Rollback()
		t.Fatalf("v2 note=%v", note)
	}
	// Finished photo without album violates CHECK.
	_, err = wtx.Tx().Exec(
		`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
			media_type, purpose, source_ref, visual_summary, availability, created_ms, updated_ms)
		 VALUES ('v3','o1','c1',NULL, 'p3', ?, 'storage/3', 'image', 'daily', 'src3', 'x', 'current', 1, 1)`,
		strings.Repeat("ef", 32))
	if err == nil {
		wtx.Rollback()
		t.Fatal("daily asset without album must be rejected")
	}
	// Current version without storage_ref violates CHECK.
	_, err = wtx.Tx().Exec(
		`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
			media_type, purpose, source_ref, visual_summary, availability, created_ms, updated_ms)
		 VALUES ('v4','o1','c1',?, 'p4', ?, NULL, 'image', 'daily', 'src4', 'x', 'current', 1, 1)`,
		albumID, strings.Repeat("ab", 32))
	if err == nil {
		wtx.Rollback()
		t.Fatal("current asset without storage_ref must be rejected")
	}
	wtx.Rollback()
}
