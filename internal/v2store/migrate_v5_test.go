package v2store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func execV5Fixture(t *testing.T, db *sql.DB, stmt string, args ...any) {
	t.Helper()
	if _, err := db.Exec(stmt, args...); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func TestMigrateV5RollbackRetryAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v4.db")
	db := buildRawSchemaDB(t, path, 4)
	defer db.Close()
	execV5Fixture(t, db, `INSERT INTO characters(character_id,owner_id,display_name,created_ms,updated_ms)
 VALUES ('c','o','name',1,2)`)
	execV5Fixture(t, db, `INSERT INTO assets(version_id,owner_id,character_id,photo_id,sha256,media_type,purpose,source_ref,
 visual_summary,availability,created_ms,updated_ms,storage_ref)
 VALUES ('old','o','c','p',?,'image','reference','src','old','removed',1,42,'old.png'),
 ('live','o','c','q',?,'image','reference','src2','live','current',1,43,'live.png')`, strings.Repeat("a", 64), strings.Repeat("b", 64))
	execV5Fixture(t, db, `INSERT INTO generations(task_id,owner_id,character_id,album_id,gap_digest,trigger_kind,state,
 estimate_units,quota_day,quota_timezone,created_ms,updated_ms)
 VALUES ('g','o','c','a','gap','agent','queued',1,'2026-12-23','UTC',1,2)`)
	stop := errors.New("interrupt before identity trigger recreation")
	err := migrate(db, func(v, i int) error {
		if v == 5 && i == len(migrations[4].up)-1 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatalf("migration interruption: %v", err)
	}
	var ver int
	if err := db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != 4 {
		t.Fatalf("rollback version=%d err=%v", ver, err)
	}
	if _, err := db.Exec(`UPDATE assets SET availability='current' WHERE version_id='old'`); err == nil || !strings.Contains(err.Error(), "removed asset is terminal") {
		t.Fatalf("old trigger: %v", err)
	}
	if _, err := db.Exec(`UPDATE assets SET photo_id='changed' WHERE version_id='old'`); err == nil || !strings.Contains(err.Error(), "immutable version identity") {
		t.Fatalf("identity trigger: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 2; pass++ {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if ver, err := s.SchemaVersion(); err != nil || ver != 5 {
			t.Fatalf("version=%d err=%v", ver, err)
		}
		if names, err := s.TableNames(); err != nil || len(names) != 7 {
			t.Fatalf("tables=%v err=%v", names, err)
		}
		if err := verifyIntegrity(s.DB()); err != nil {
			t.Fatal(err)
		}
		c, err := s.GetActiveCharacterDB("o", "c")
		if err != nil || c.LifecycleEpoch != 1 || c.CoverPhotoID.Valid || c.CoverVersionID.Valid || c.DeleteBatchID.Valid {
			t.Fatalf("character=%+v err=%v", c, err)
		}
		g, err := s.GetGenerationByID("g")
		if err != nil || g.CharacterLifecycleEpoch != 1 {
			t.Fatalf("generation=%+v err=%v", g, err)
		}
		old, err := s.GetAssetByVersion("old")
		if err != nil || old.RemovedMs.Int64 != 42 || old.PurgedMs.Valid || old.DeleteBatchID.Valid || old.Availability != "removed" {
			t.Fatalf("old=%+v err=%v", old, err)
		}
		live, err := s.GetAssetByVersion("live")
		if err != nil || live.RemovedMs.Valid {
			t.Fatalf("live=%+v err=%v", live, err)
		}
		if pass == 0 {
			execV5Fixture(t, s.DB(), `UPDATE assets SET updated_ms=99 WHERE version_id='old'`)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMigrateV5RejectsPartialSchema(t *testing.T) {
	db := buildRawSchemaDB(t, filepath.Join(t.TempDir(), "partial.db"), 4)
	defer db.Close()
	execV5Fixture(t, db, "ALTER TABLE assets ADD COLUMN removed_ms INTEGER")
	if err := migrate(db, nil); err == nil || !strings.Contains(err.Error(), "duplicate column name: removed_ms") {
		t.Fatalf("partial v4: %v", err)
	}
	execV5Fixture(t, db, "PRAGMA user_version=5")
	if err := migrate(db, nil); err == nil || !strings.Contains(err.Error(), "incomplete schema v5") {
		t.Fatalf("partial v5: %v", err)
	}
	missingTrigger := buildRawSchemaDB(t, filepath.Join(t.TempDir(), "trigger.db"), 5)
	defer missingTrigger.Close()
	execV5Fixture(t, missingTrigger, "DROP TRIGGER assets_purged_terminal")
	if err := migrate(missingTrigger, nil); err == nil || !strings.Contains(err.Error(), "unexpected asset triggers") {
		t.Fatalf("missing trigger: %v", err)
	}
}

func TestV5CharacterLifecycleAndCover(t *testing.T) {
	s := openTestStore(t)
	album := seedSpace(t, s, "o", "z")
	db := s.DB()
	for _, set := range []string{"cover_photo_id='p'", "cover_version_id='v'", "album_revision=0"} {
		if _, err := db.Exec("UPDATE characters SET " + set); err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
			t.Fatalf("%s: %v", set, err)
		}
	}
	execV5Fixture(t, db, `UPDATE characters SET cover_photo_id='p',cover_version_id='v',lifecycle_epoch=3`)
	tx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if tx != nil {
			tx.Rollback()
		}
	}()
	for _, id := range []string{"a", "b"} {
		if err := s.CreateCharacter(tx, id, "o", id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.MarkCharacterDeletedTx(tx, "o", "a", "batch", 1, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetActiveCharacter(tx, "o", "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted profile: %v", err)
	}
	if _, err := tx.Tx().Exec("UPDATE characters SET purged_ms=101 WHERE character_id='b'"); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertGenerationTx(tx, GenerationRow{
		TaskID: "g", OwnerID: "o", CharacterID: "z", AlbumID: album, GapDigest: "gap",
		TriggerKind: "agent", State: "queued", EstimateUnits: 1,
		QuotaDay: "2026-12-23", QuotaTimezone: "UTC", CreatedMs: 1, UpdatedMs: 1,
	}); err != nil {
		t.Fatal(err)
	}
	err = tx.Commit()
	tx = nil
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetActiveCharacterDB("o", "b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("purged profile: %v", err)
	}
	a, err := s.GetCharacterDB("o", "a")
	if err != nil || a.AlbumRevision != 0 || a.LifecycleEpoch != 2 || a.ProfileRevision != 2 || a.DeletedMs.Int64 != 100 || a.DeleteBatchID.String != "batch" {
		t.Fatalf("deleted=%+v err=%v", a, err)
	}
	rows, err := s.ListCharactersByOwner("o", 1, "")
	if err != nil || len(rows) != 1 || rows[0].CharacterID != "z" || rows[0].CoverPhotoID.String != "p" || rows[0].CoverVersionID.String != "v" {
		t.Fatalf("active=%+v err=%v", rows, err)
	}
	g, err := s.GetGenerationByID("g")
	if err != nil || g.CharacterLifecycleEpoch != 3 {
		t.Fatalf("generation=%+v err=%v", g, err)
	}
}
