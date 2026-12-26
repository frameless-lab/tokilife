package v2store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func testPNGSHA() string { return strings.Repeat("ab", 32) }

func TestW3HReconcileStudioAnchors(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "anchors.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	want := map[string]*AssetRow{}
	for _, tc := range []struct{ id, source, purpose, summary, kind string }{
		{"11", "studio:shot_11", "daily", "正脸锚图", "face"},
		{"12", "studio:shot_12", "daily", "全身透明立绘", "character_art"},
		{"13", "studio:shot_13", "daily", "午后 · 窗边 · 第一人称自拍", ""},
		{"14", "studio:shot_14", "daily", "以全身透明立绘为参考的生活照", ""},
		{"15", "studio:shot_15", "daily", "portrait_anchor_selfie", ""},
		{"16", "upload:shot_16", "daily", "正脸锚图", ""},
		{"17", "studio:shot_17", "reference", "portrait_anchor front bust", "face"},
		{"18", "studio:shot_18", "daily", "fullbody_transparent rgba", "character_art"},
		{"19", "studio:shot_19", "daily", "正脸锚图参考自拍", ""},
	} {
		seedAssetRow(t, s, "space", "char", "album", tc.id, "p"+tc.id, tc.purpose, testPNGSHA())
		if _, err := s.DB().Exec("UPDATE assets SET source_ref=?, visual_summary=? WHERE version_id=?", tc.source, tc.summary, tc.id); err != nil {
			t.Fatal(err)
		}
		row, err := s.GetAssetByVersion(tc.id)
		if err != nil {
			t.Fatal(err)
		}
		if tc.kind != "" {
			row.Purpose = "reference"
			row.ReferenceKind = sql.NullString{String: tc.kind, Valid: true}
		}
		want[tc.id] = row
	}
	for _, count := range []int64{4, 0} {
		if n, err := reconcileStudioAnchors(s.DB()); err != nil || n != count {
			t.Fatalf("changed %d rows, want %d: %v", n, count, err)
		}
		for id, expected := range want {
			if got, err := s.GetAssetByVersion(id); err != nil || !reflect.DeepEqual(got, expected) {
				t.Fatalf("asset %s: got %+v, want %+v: %v", id, got, expected, err)
			}
		}
	}
	if _, err := s.DB().Exec("UPDATE assets SET purpose='daily' WHERE version_id='11'"); err == nil {
		t.Fatal("v5 identity trigger must remain active")
	}
}

func seedAssetRow(t *testing.T, s *Store, ownerID, characterID, albumID, versionID, photoID, purpose, sha string) string {
	t.Helper()
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InsertAsset(wtx, AssetRow{
		VersionID: versionID, OwnerID: ownerID, CharacterID: characterID,
		AlbumID: sql.NullString{String: albumID, Valid: true}, PhotoID: photoID,
		Sha256: sha, StorageRef: sql.NullString{String: "storage/" + ownerID + "/" + characterID + "/assets/" + purpose + "/" + sha + ".png", Valid: true},
		MediaType: "image", Purpose: purpose, SourceRef: "src-" + versionID,
		VisualSummary: "summary " + versionID, Availability: "current", Revision: 1,
		Tags: []string{"tag-" + versionID}, CreatedMs: 1, UpdatedMs: 1,
	}); err != nil {
		wtx.Rollback()
		t.Fatal(err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	return versionID
}

// TestMigrateUpgradeFromV1ToV2 verifies an existing seven-table v1 database
// upgrades in place to v2 with data preserved, defaults populated, and no
// eighth table introduced.
func TestMigrateUpgradeFromV1ToV2(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2", "tokilife_v2.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys%3d1&_pragma=busy_timeout%3d5000")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range migrations[0].up {
		if _, err := tx.Exec(stmt); err != nil {
			t.Fatalf("apply v1 stmt: %v", err)
		}
	}
	if _, err := tx.Exec("PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO characters (character_id, owner_id, display_name, album_id, album_name, album_mode, album_timezone, album_revision, created_ms, updated_ms)
		VALUES ('c1','o1','小蓝','a1','','standalone','Asia/Shanghai',1,1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
		media_type, purpose, source_ref, visual_summary, availability, created_ms, updated_ms)
		VALUES ('v1','o1','c1','a1','p1',?, 'storage/o1/c1/assets/daily/a.png','image','daily','s1','旧照','current',1,1)`,
		testPNGSHA()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open upgrade: %v", err)
	}
	defer s.Close()
	ver, err := s.SchemaVersion()
	if err != nil || ver != schemaVersion {
		t.Fatalf("schema version = %d err=%v, want %d", ver, err, schemaVersion)
	}
	tables, err := s.TableNames()
	if err != nil || len(tables) != 7 {
		t.Fatalf("tables = %v err=%v, want 7", tables, err)
	}
	row, err := s.GetAssetByVersion("v1")
	if err != nil {
		t.Fatalf("read upgraded asset: %v", err)
	}
	if row.Revision != 1 || row.Tags == nil || len(row.Tags) != 0 || row.VisualSummary != "旧照" {
		t.Fatalf("upgraded defaults = revision %d tags %v summary %q", row.Revision, row.Tags, row.VisualSummary)
	}
	if err := verifyIntegrity(s.db); err != nil {
		t.Fatalf("integrity after upgrade: %v", err)
	}
}

// TestMigrateV2FailureRollback verifies a failure while adding slice 2 columns
// leaves the database at v1 with no partial schema and a retry succeeds.
func TestMigrateV2FailureRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2", "tokilife_v2.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys%3d1&_pragma=busy_timeout%3d5000")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range migrations[0].up {
		if _, err := tx.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec("PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected v2 failure")
	err = migrate(db, func(version, stmtIdx int) error {
		if version == 2 && stmtIdx == 1 {
			return injected
		}
		return nil
	})
	if !errors.Is(err, injected) {
		t.Fatalf("migrate err = %v, want injected", err)
	}
	var ver int
	if err := db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != 1 {
		t.Fatalf("version after rollback = %d err=%v, want 1", ver, err)
	}
	var cols int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('assets') WHERE name IN ('revision','tags_json')`).Scan(&cols); err != nil {
		t.Fatal(err)
	}
	if cols != 0 {
		t.Fatalf("partial v2 columns leaked after rollback: %d", cols)
	}
	if err := migrate(db, nil); err != nil {
		t.Fatalf("retry migrate: %v", err)
	}
	if err := db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != schemaVersion {
		t.Fatalf("version after retry = %d err=%v, want %d", ver, err, schemaVersion)
	}
	_ = db.Close()
}

func TestAssetRemovedCanRestore(t *testing.T) {
	s := openTestStore(t)
	albumID := seedSpace(t, s, "o1", "c1")
	seedAssetRow(t, s, "o1", "c1", albumID, "v1", "p1", "daily", testPNGSHA())

	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := s.RevokeAssetTx(wtx, "o1", "c1", albumID, "v1", 1, 100)
	if err != nil {
		wtx.Rollback()
		t.Fatalf("revoke: %v", err)
	}
	if revoked.Availability != "removed" || revoked.Revision != 2 || revoked.UpdatedMs != 100 ||
		!revoked.RemovedMs.Valid || revoked.RemovedMs.Int64 != 100 {
		t.Fatalf("revoked row = %+v", revoked)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	if row, err := s.GetAssetByVersion("v1"); err != nil || row.RemovedMs != revoked.RemovedMs {
		t.Fatalf("stored revoke = %+v, err=%v", row, err)
	}
	// A second revoke loses the revision race as an explicit error.
	wtx, err = s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.RevokeAssetTx(wtx, "o1", "c1", albumID, "v1", 2, 101)
	wtx.Rollback()
	if !errors.Is(err, ErrAssetRemoved) {
		t.Fatalf("second revoke err = %v, want ErrAssetRemoved", err)
	}
	if _, err := s.DB().Exec(`UPDATE assets SET availability='current', removed_ms=NULL, revision=revision+1,
		updated_ms=102 WHERE version_id='v1' AND availability='removed' AND purged_ms IS NULL`); err != nil {
		t.Fatal(err)
	}
	if row, err := s.GetAssetByVersion("v1"); err != nil || row.Availability != "current" || row.RemovedMs.Valid || row.Revision != 3 {
		t.Fatalf("restored = %+v, err=%v", row, err)
	}
}

func TestAssetPurgedIsTerminal(t *testing.T) {
	s := openTestStore(t)
	albumID := seedSpace(t, s, "o1", "c1")
	seedAssetRow(t, s, "o1", "c1", albumID, "v1", "p1", "daily", testPNGSHA())
	db := s.DB()
	for _, stmt := range []string{
		`UPDATE assets SET purged_ms=10 WHERE version_id='v1'`,
		`INSERT INTO assets(version_id,owner_id,character_id,photo_id,sha256,media_type,purpose,source_ref,
			visual_summary,availability,created_ms,updated_ms,purged_ms)
			SELECT 'v2',owner_id,character_id,'p2',sha256,media_type,'reference','src2','test','missing',1,1,10 FROM assets`,
	} {
		if _, err := db.Exec(stmt); err == nil || !strings.Contains(err.Error(), "only removed asset can be purged") {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if _, err := db.Exec(`UPDATE assets SET availability='removed', removed_ms=10, delete_batch_id='b', purged_ms=11`); err != nil {
		t.Fatal(err)
	}
	for _, set := range []string{"availability='current'", "availability='archived'", "purged_ms=NULL", "purged_ms=NULL, availability='current'"} {
		if _, err := db.Exec("UPDATE assets SET " + set); err == nil || !strings.Contains(err.Error(), "purged asset is terminal") {
			t.Fatalf("%s: %v", set, err)
		}
	}
	if row, err := s.GetAssetByVersion("v1"); err != nil || row.PurgedMs.Int64 != 11 || row.DeleteBatchID.String != "b" {
		t.Fatalf("purged = %+v, err=%v", row, err)
	}
}

func TestAssetIdentityAndOneCurrent(t *testing.T) {
	s := openTestStore(t)
	albumID := seedSpace(t, s, "o1", "c1")
	// Archiving and replacing another photo keeps archived history readable.
	seedAssetRow(t, s, "o1", "c1", albumID, "v2", "p2", "daily", strings.Repeat("cd", 32))
	for _, col := range []string{"owner_id", "character_id", "photo_id", "sha256", "version_id", "purpose"} {
		value := strings.Repeat("a", 64)
		if col == "purpose" {
			value = "reference"
		}
		if _, err := s.DB().Exec("UPDATE assets SET "+col+"=?", value); err == nil || !strings.Contains(err.Error(), "immutable version identity") {
			t.Fatalf("changing %s: %v", col, err)
		}
	}
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ArchiveCurrentForPhotoTx(wtx, "o1", "c1", albumID, "p2", 200); err != nil {
		wtx.Rollback()
		t.Fatal(err)
	}
	if err := s.InsertAsset(wtx, AssetRow{
		VersionID: "v3", OwnerID: "o1", CharacterID: "c1",
		AlbumID: sql.NullString{String: albumID, Valid: true}, PhotoID: "p2",
		Sha256:     strings.Repeat("ef", 32),
		StorageRef: sql.NullString{String: "storage/o1/c1/assets/daily/" + strings.Repeat("ef", 32) + ".png", Valid: true},
		MediaType:  "image", Purpose: "daily", SourceRef: "src-v3", VisualSummary: "replacement",
		Availability: "current", Revision: 1, Tags: []string{}, CreatedMs: 3, UpdatedMs: 3,
	}); err != nil {
		wtx.Rollback()
		t.Fatal(err)
	}
	// Inserting another current row for the same photo violates the unique index.
	_, err = wtx.Tx().Exec(`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
		media_type, purpose, source_ref, visual_summary, availability, revision, tags_json, created_ms, updated_ms)
		VALUES ('v4','o1','c1',?, 'p2', ?, 'storage/o1/c1/assets/daily/x.png','image','daily','src-v4','dup','current',1,'[]',4,4)`,
		albumID, strings.Repeat("11", 32))
	if err == nil || !strings.Contains(err.Error(), "UNIQUE constraint failed: assets.owner_id, assets.character_id, assets.photo_id") {
		wtx.Rollback()
		t.Fatalf("second current version for same photo: %v", err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	old, err := s.GetAssetInAlbum("o1", albumID, "v2")
	if err != nil || old.Availability != "archived" || old.Revision != 2 {
		t.Fatalf("archived old version = %+v err=%v", old, err)
	}
}
