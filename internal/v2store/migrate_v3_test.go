package v2store

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// buildRawSchemaDB creates a database at the given schema version by running
// the historical migration statements directly, without calling Open (so no
// later migration runs yet). It returns an open raw handle.
func buildRawSchemaDB(t *testing.T, path string, upTo int) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys%3d1&_pragma=busy_timeout%3d5000")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.version > upTo {
			continue
		}
		for _, stmt := range m.up {
			if _, err := tx.Exec(strings.ReplaceAll(stmt, migrationNowPlaceholder, "1797490800000")); err != nil {
				_ = tx.Rollback()
				_ = db.Close()
				t.Fatalf("apply v%d stmt: %v", m.version, err)
			}
		}
	}
	if _, err := tx.Exec("PRAGMA user_version = " + itoa(upTo)); err != nil {
		_ = tx.Rollback()
		_ = db.Close()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	return db
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func seedV2MigrationFixtures(t *testing.T, db *sql.DB) {
	t.Helper()
	stmts := []string{
		`INSERT INTO characters (character_id, owner_id, display_name, album_id, album_name, album_mode, album_timezone, album_revision, created_ms, updated_ms)
		 VALUES ('c1','o1','灏忚摑','a1','','standalone','Asia/Shanghai',1,1,1)`,
		`INSERT INTO bindings (binding_id, owner_id, host_id, subject_digest, granted_ms, revision, created_ms, updated_ms)
		 VALUES ('b1','o1','host-1','subj-1',1,1,1,1)`,
		`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
			media_type, purpose, source_ref, visual_summary, availability, created_ms, updated_ms)
		 VALUES ('v-old','o1','c1','a1','p-shared',?, 'storage/o1/c1/assets/daily/old.png',
			'image','daily','src-old','old','archived',1,1)`,
		`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
			media_type, purpose, source_ref, visual_summary, availability, created_ms, updated_ms)
		 VALUES ('v-new','o1','c1','a1','p-shared',?, 'storage/o1/c1/assets/daily/new.png',
			'image','daily','src-new','new','current',1,1)`,
		`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
			media_type, purpose, source_ref, visual_summary, availability, created_ms, updated_ms)
		 VALUES ('v-other','o1','c1','a1','p-other',?, 'storage/o1/c1/assets/daily/other.png',
			'image','daily','src-other','other','current',1,1)`,
		`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
			kind, status, lease_expires_ms, created_ms, updated_ms)
		 VALUES ('d-old','o1','c1','a1','b1','v-old','daily','reserved',9999999999999,10,10)`,
		`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
			kind, status, evidence_level, handed_off_ms, confirmed_ms, created_ms, updated_ms)
		 VALUES ('d-confirmed','o1','c1','a1','b1','v-new','daily','confirmed','channel',100,200,20,20)`,
		`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
			kind, status, created_ms, updated_ms)
		 VALUES ('d-legacy-reserved','o1','c1','a1','b1','v-other','daily','reserved',30,30)`,
	}
	shas := []string{
		strings.Repeat("aa", 32), strings.Repeat("bb", 32), strings.Repeat("cc", 32),
	}
	for i, stmt := range stmts {
		if i >= 2 && i <= 4 {
			if _, err := db.Exec(stmt, shas[i-2]); err != nil {
				t.Fatalf("seed asset %d: %v", i, err)
			}
			continue
		}
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed stmt %d: %v", i, err)
		}
	}
}

func TestMigrateV3UpgradePreservesEvidenceAndFixesOccupancy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2", "tokilife_v2.db")
	db := buildRawSchemaDB(t, path, 2)
	seedV2MigrationFixtures(t, db)

	// Pre-upgrade risks: handed_off rejected by CHECK, and a second in-flight
	// reservation on another version of the same logical photo was accepted.
	if _, err := db.Exec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		kind, status, handed_off_ms, evidence_level, created_ms, updated_ms)
		VALUES ('d-handoff-pre','o1','c1','a1','b1','v-other','daily','handed_off',1,'best_effort',1,1)`); err == nil {
		t.Fatal("v2 schema unexpectedly accepted handed_off")
	}
	if _, err := db.Exec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		kind, status, lease_expires_ms, created_ms, updated_ms)
		VALUES ('d-risk-new','o1','c1','a1','b1','v-new','daily','reserved',9999999999999,1,1)`); err != nil {
		t.Fatalf("v2 same-photo new version risk was not reproduced: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM deliveries WHERE delivery_id = 'd-risk-new'`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open upgrade v2->v3: %v", err)
	}
	ver, err := s.SchemaVersion()
	if err != nil || ver != schemaVersion || schemaVersion != 5 {
		t.Fatalf("schema version after upgrade = %d err=%v, want %d", ver, err, schemaVersion)
	}
	tables, err := s.TableNames()
	if err != nil {
		t.Fatal(err)
	}
	wantTables := []string{"assets", "bindings", "characters", "deliveries", "generations", "grants", "operations"}
	if strings.Join(tables, ",") != strings.Join(wantTables, ",") {
		t.Fatalf("tables after v3 upgrade = %v, want exactly %v", tables, wantTables)
	}
	if err := verifyIntegrity(s.db); err != nil {
		t.Fatalf("integrity after v3 upgrade: %v", err)
	}
	// Existing delivery history preserved with photo_id backfill and evidence
	// timestamps/levels intact.
	oldRow, err := s.GetDeliveryInAlbum("o1", "a1", "d-old")
	if err != nil {
		t.Fatalf("read d-old: %v", err)
	}
	if !oldRow.PhotoID.Valid || oldRow.PhotoID.String != "p-shared" || !oldRow.Occupied ||
		oldRow.Status != "reserved" || !oldRow.LeaseExpiresMs.Valid || oldRow.LeaseExpiresMs.Int64 != 9999999999999 {
		t.Fatalf("d-old after migration = %+v", oldRow)
	}
	confRow, err := s.GetDeliveryInAlbum("o1", "a1", "d-confirmed")
	if err != nil {
		t.Fatalf("read d-confirmed: %v", err)
	}
	if !confRow.PhotoID.Valid || confRow.PhotoID.String != "p-shared" || confRow.Occupied ||
		confRow.Status != "confirmed" || !confRow.HandedOffMs.Valid || confRow.HandedOffMs.Int64 != 100 ||
		!confRow.ConfirmedMs.Valid || confRow.ConfirmedMs.Int64 != 200 ||
		!confRow.EvidenceLevel.Valid || confRow.EvidenceLevel.String != "channel" {
		t.Fatalf("d-confirmed after migration = %+v", confRow)
	}
	legacyRow, err := s.GetDeliveryInAlbum("o1", "a1", "d-legacy-reserved")
	if err != nil {
		t.Fatalf("read d-legacy-reserved: %v", err)
	}
	if !legacyRow.PhotoID.Valid || legacyRow.PhotoID.String != "p-other" || !legacyRow.Occupied {
		t.Fatalf("d-legacy-reserved after migration = %+v", legacyRow)
	}

	// handed_off now accepted.
	wtx, err := s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wtx.Tx().Exec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		photo_id, kind, status, handed_off_ms, evidence_level, occupied, created_ms, updated_ms)
		VALUES ('d-handoff-after','o1','c1','a1','b1','v-other','p-handoff','daily','handed_off',1,'best_effort',0,1,1)`); err != nil {
		wtx.Rollback()
		t.Fatalf("v3 schema rejected handed_off: %v", err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Same logical photo across versions still blocked by the migrated lease.
	wtx, err = s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	_, err = wtx.Tx().Exec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		photo_id, kind, status, lease_expires_ms, occupied, created_ms, updated_ms)
		VALUES ('d-blocked','o1','c1','a1','b1','v-new','p-shared','daily','reserved',9999999999999,1,1,1)`)
	wtx.Rollback()
	expectConstraintFailure(t, err, "new version of in-flight logical photo after v3 migration")
	// Different logical photo succeeds.
	wtx, err = s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wtx.Tx().Exec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		photo_id, kind, status, lease_expires_ms, occupied, created_ms, updated_ms)
		VALUES ('d-other-photo','o1','c1','a1','b1','v-new','p-brand-new','daily','reserved',9999999999999,1,1,1)`); err != nil {
		wtx.Rollback()
		t.Fatalf("different photo reservation: %v", err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Lazy expiry releases occupancy but retains unknown facts for both the
	// leased old reservation and the legacy no-lease row.
	wtx, err = s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ExpireStaleDeliveriesTx(wtx, "o1", "a1", 10000000000000); err != nil {
		wtx.Rollback()
		t.Fatal(err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	oldAfter, _ := s.GetDeliveryInAlbum("o1", "a1", "d-old")
	if oldAfter.Status != "unknown" || oldAfter.Occupied {
		t.Fatalf("expired d-old = %+v", oldAfter)
	}
	legacyAfter, _ := s.GetDeliveryInAlbum("o1", "a1", "d-legacy-reserved")
	if legacyAfter.Status != "unknown" || legacyAfter.Occupied {
		t.Fatalf("expired legacy row = %+v", legacyAfter)
	}
	// Freed slot can be reserved again for the same logical photo.
	wtx, err = s.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wtx.Tx().Exec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		photo_id, kind, status, lease_expires_ms, occupied, created_ms, updated_ms)
		VALUES ('d-freed','o1','c1','a1','b1','v-new','p-shared','daily','reserved',10000000005000,1,1,1)`); err != nil {
		wtx.Rollback()
		t.Fatalf("reserve after expiry: %v", err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Restart/reopen keeps the v3 schema, seven tables and all rows.
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen after v3 upgrade: %v", err)
	}
	defer s2.Close()
	if ver, _ := s2.SchemaVersion(); ver != schemaVersion {
		t.Fatalf("reopened version = %d, want %d", ver, schemaVersion)
	}
	if names, _ := s2.TableNames(); len(names) != 7 {
		t.Fatalf("reopened tables = %v", names)
	}
	if row, err := s2.GetDeliveryInAlbum("o1", "a1", "d-freed"); err != nil || row.Status != "reserved" || !row.Occupied {
		t.Fatalf("freed reservation after restart = %+v err=%v", row, err)
	}
	if row, err := s2.GetDeliveryInAlbum("o1", "a1", "d-handoff-after"); err != nil || row.Status != "handed_off" {
		t.Fatalf("handed_off row after restart = %+v err=%v", row, err)
	}
}

func TestMigrateV3FailureRollbackLeavesV2IntactAndRetrySucceeds(t *testing.T) {
	for _, failAt := range []int{2, 5} {
		path := filepath.Join(t.TempDir(), "v2", "tokilife_v2.db")
		db := buildRawSchemaDB(t, path, 2)
		seedV2MigrationFixtures(t, db)

		injected := sql.ErrConnDone
		err := migrate(db, func(version, stmtIdx int) error {
			if version == 3 && stmtIdx == failAt {
				return injected
			}
			return nil
		})
		if !errorsIs(err, injected) {
			t.Fatalf("failAt=%d migrate err = %v, want injected", failAt, err)
		}
		var ver int
		if err := db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != 2 {
			t.Fatalf("failAt=%d user_version after rollback = %d err=%v, want 2", failAt, ver, err)
		}
		tables, err := listBusinessTables(db)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(tables, ",") != "assets,bindings,characters,deliveries,generations,grants,operations" {
			t.Fatalf("failAt=%d tables after rollback = %v", failAt, tables)
		}
		var colCount int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('deliveries') WHERE name IN ('photo_id','occupied','reason','evidence_json')`).Scan(&colCount); err != nil {
			t.Fatal(err)
		}
		if colCount != 0 {
			t.Fatalf("failAt=%d partial v3 columns leaked after rollback: %d", failAt, colCount)
		}
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM deliveries WHERE delivery_id = 'd-old'`).Scan(&n); err != nil || n != 1 {
			t.Fatalf("failAt=%d v2 delivery data lost after rollback: n=%d err=%v", failAt, n, err)
		}
		// Retry succeeds and preserves data.
		if err := migrate(db, nil); err != nil {
			t.Fatalf("failAt=%d retry migrate: %v", failAt, err)
		}
		if err := db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != schemaVersion {
			t.Fatalf("failAt=%d version after retry = %d err=%v, want %d", failAt, ver, err, schemaVersion)
		}
		row, err := scanDelivery(db.QueryRow(`SELECT ` + deliveryColumns + ` FROM deliveries WHERE delivery_id = 'd-old'`))
		if err != nil || !row.PhotoID.Valid || row.PhotoID.String != "p-shared" || !row.Occupied {
			t.Fatalf("failAt=%d d-old after retry = %+v err=%v", failAt, row, err)
		}
		_ = db.Close()
	}
}

// TestMigrateV3LegacyHandoffPreservesEffectiveShare reproduces the legacy
// representation where a hand-off was stored as status=unknown with
// evidence_level=best_effort and handed_off_ms set. After upgrade the row must
// still count as an effective share (history shared, used=1 at t=200), while an
// explicitly rejected (released) legacy row stays excluded.
func TestMigrateV3LegacyHandoffPreservesEffectiveShare(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2", "tokilife_v2.db")
	db := buildRawSchemaDB(t, path, 2)
	t.Cleanup(func() { _ = db.Close() })
	seedV2MigrationFixtures(t, db)
	if _, err := db.Exec(`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
		media_type, purpose, source_ref, visual_summary, availability, created_ms, updated_ms)
		VALUES ('v-legacy','o1','c1','a1','p-legacy',?,'storage/o1/c1/assets/daily/legacy.png',
		'image','daily','src-legacy','legacy','archived',1,1)`, strings.Repeat("ee", 32)); err != nil {
		t.Fatalf("seed legacy asset: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		kind, session_ref, status, evidence_level, handed_off_ms, lease_expires_ms, created_ms, updated_ms)
		VALUES ('d-legacy-handoff','o1','c1','a1','b1','v-legacy','daily','sess-L','unknown','best_effort',100,300,60,60)`); err != nil {
		t.Fatalf("seed legacy handoff: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		kind, status, evidence_level, handed_off_ms, created_ms, updated_ms)
		VALUES ('d-legacy-rejected','o1','c1','a1','b1','v-other','daily','released','best_effort',100,70,70)`); err != nil {
		t.Fatalf("seed legacy rejected row: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open upgrade v2->v3: %v", err)
	}
	defer s.Close()
	handoff, err := s.GetDeliveryInAlbum("o1", "a1", "d-legacy-handoff")
	if err != nil {
		t.Fatalf("read legacy handoff: %v", err)
	}
	if handoff.Status != DeliveryStatusHandedOff || handoff.Occupied ||
		handoff.EffectiveStatus(200) != DeliveryStatusHandedOff || !handoff.HasShareEvidence() {
		t.Fatalf("legacy handoff after migration = %+v", handoff)
	}
	at, ok := handoff.EffectiveDeliveryTime()
	if !ok || at != 100 {
		t.Fatalf("legacy handoff effective time = %d ok=%v, want 100", at, ok)
	}
	if got := HistoryForVersion([]DeliveryRow{*handoff}, "v-legacy"); got != "shared" {
		t.Fatalf("legacy history at t=200 = %s, want shared", got)
	}
	u := ComputeShareWindow([]DeliveryRow{*handoff}, DeliveryKindDaily, 1, 35, 200)
	if u.Used != 1 || u.EffectiveDeliveries != 1 || u.NextEligibleMs != 100+35*60000 {
		t.Fatalf("legacy usage at t=200 = %+v, want used=1 NEXT=%d", u, 100+35*60000)
	}
	rejected, err := s.GetDeliveryInAlbum("o1", "a1", "d-legacy-rejected")
	if err != nil {
		t.Fatalf("read legacy rejected: %v", err)
	}
	if rejected.Status != DeliveryStatusReleased || rejected.HasShareEvidence() {
		t.Fatalf("explicitly rejected legacy row after migration = %+v", rejected)
	}
	uRejected := ComputeShareWindow([]DeliveryRow{*rejected}, DeliveryKindDaily, 1, 35, 200)
	if uRejected.Used != 0 || uRejected.EffectiveDeliveries != 0 {
		t.Fatalf("rejected legacy row must not count usage: %+v", uRejected)
	}
}

// TestMigrateV3ResolvesExpiredAndDuplicateOccupancy reproduces the upgrade
// failure when a logical photo has both an expired historical record and a
// still-live duplicate occupancy across versions: migration must mark expired
// rows unoccupied, keep at most one occupied row per logical photo, retain
// every historical row, and build idx_deliveries_one_inflight successfully.
func TestMigrateV3ResolvesExpiredAndDuplicateOccupancy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2", "tokilife_v2.db")
	db := buildRawSchemaDB(t, path, 2)
	t.Cleanup(func() { _ = db.Close() })
	seedV2MigrationFixtures(t, db)

	// Expired unknown on v-new for the same logical photo p-shared as d-old.
	// v2 deliveries has no reason column; the row uses the real v2 columns.
	if _, err := db.Exec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		kind, status, lease_expires_ms, created_ms, updated_ms)
		VALUES ('d-expired','o1','c1','a1','b1','v-new','daily','unknown',300,40,40)`); err != nil {
		t.Fatalf("seed expired unknown: %v", err)
	}
	// Another immutable version of the same photo with a second live lease.
	if _, err := db.Exec(`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
		media_type, purpose, source_ref, visual_summary, availability, created_ms, updated_ms)
		VALUES ('v-extra','o1','c1','a1','p-shared',?,'storage/o1/c1/assets/daily/extra.png',
		'image','daily','src-extra','extra','archived',1,1)`, strings.Repeat("dd", 32)); err != nil {
		t.Fatalf("seed extra version: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		kind, status, lease_expires_ms, created_ms, updated_ms)
		VALUES ('d-active-dup','o1','c1','a1','b1','v-extra','daily','reserved',10000000000000,50,50)`); err != nil {
		t.Fatalf("seed duplicate live reservation: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
		media_type, purpose, source_ref, visual_summary, availability, created_ms, updated_ms)
		VALUES ('v-legacy','o1','c1','a1','p-legacy',?,'storage/o1/c1/assets/daily/legacy.png',
		'image','daily','src-legacy','legacy','archived',1,1)`, strings.Repeat("ee", 32)); err != nil {
		t.Fatalf("seed legacy version: %v", err)
	}
	// Legacy unknown+best_effort+handed_off_ms represents an effective hand-off
	// from before status 'handed_off' existed; migration must keep its meaning.
	if _, err := db.Exec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		kind, session_ref, status, evidence_level, handed_off_ms, lease_expires_ms, created_ms, updated_ms)
		VALUES ('d-legacy-handoff','o1','c1','a1','b1','v-legacy','daily','sess-L','unknown','best_effort',100,300,60,60)`); err != nil {
		t.Fatalf("seed legacy handoff: %v", err)
	}
	// Explicit rejection (released) must stay released even with a hand-off time.
	if _, err := db.Exec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		kind, status, evidence_level, handed_off_ms, created_ms, updated_ms)
		VALUES ('d-legacy-rejected','o1','c1','a1','b1','v-other','daily','released','best_effort',100,70,70)`); err != nil {
		t.Fatalf("seed legacy rejected: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open upgrade v2->v3 with expired+duplicate occupancy: %v", err)
	}
	defer s.Close()
	if ver, err := s.SchemaVersion(); err != nil || ver != schemaVersion {
		t.Fatalf("schema version = %d err=%v, want %d", ver, err, schemaVersion)
	}
	if err := verifyIntegrity(s.db); err != nil {
		t.Fatalf("integrity after v3 upgrade: %v", err)
	}
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM deliveries`).Scan(&total); err != nil || total != 7 {
		t.Fatalf("delivery rows after migration = %d err=%v, want all 7 historical rows retained", total, err)
	}
	var indexed int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_deliveries_one_inflight'`).Scan(&indexed); err != nil || indexed != 1 {
		t.Fatalf("unique occupancy index count = %d err=%v", indexed, err)
	}
	var occupied int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM deliveries WHERE occupied = 1 AND photo_id = 'p-shared'`).Scan(&occupied); err != nil || occupied != 1 {
		t.Fatalf("occupied rows for p-shared = %d err=%v, want exactly 1", occupied, err)
	}

	expired, err := s.GetDeliveryInAlbum("o1", "a1", "d-expired")
	if err != nil || expired.Occupied || expired.Status != "unknown" || expired.Reason.Valid ||
		!expired.LeaseExpiresMs.Valid || expired.LeaseExpiresMs.Int64 != 300 || !expired.PhotoID.Valid || expired.PhotoID.String != "p-shared" {
		t.Fatalf("expired historical row after migration = %+v err=%v", expired, err)
	}
	oldRow, err := s.GetDeliveryInAlbum("o1", "a1", "d-old")
	if err != nil || oldRow.Occupied || oldRow.Status != "reserved" || !oldRow.PhotoID.Valid || oldRow.PhotoID.String != "p-shared" {
		t.Fatalf("deduplicated old reservation after migration = %+v err=%v", oldRow, err)
	}
	dupRow, err := s.GetDeliveryInAlbum("o1", "a1", "d-active-dup")
	if err != nil || !dupRow.Occupied || dupRow.Status != "reserved" || !dupRow.PhotoID.Valid || dupRow.PhotoID.String != "p-shared" {
		t.Fatalf("winning duplicate reservation after migration = %+v err=%v", dupRow, err)
	}
	confirmedRow, err := s.GetDeliveryInAlbum("o1", "a1", "d-confirmed")
	if err != nil || confirmedRow.Occupied || confirmedRow.Status != "confirmed" ||
		!confirmedRow.HandedOffMs.Valid || confirmedRow.HandedOffMs.Int64 != 100 ||
		!confirmedRow.ConfirmedMs.Valid || confirmedRow.ConfirmedMs.Int64 != 200 {
		t.Fatalf("confirmed history after migration = %+v err=%v", confirmedRow, err)
	}
	legacyRow, err := s.GetDeliveryInAlbum("o1", "a1", "d-legacy-reserved")
	if err != nil || !legacyRow.Occupied || legacyRow.Status != "reserved" {
		t.Fatalf("legacy reservation after migration = %+v err=%v", legacyRow, err)
	}
	legacyHandoff, err := s.GetDeliveryInAlbum("o1", "a1", "d-legacy-handoff")
	if err != nil || legacyHandoff.Occupied || legacyHandoff.Status != DeliveryStatusHandedOff ||
		!legacyHandoff.HandedOffMs.Valid || legacyHandoff.HandedOffMs.Int64 != 100 ||
		!legacyHandoff.HasShareEvidence() || legacyHandoff.EffectiveStatus(200) != DeliveryStatusHandedOff {
		t.Fatalf("legacy handoff semantics after migration = %+v err=%v", legacyHandoff, err)
	}
	effAt, okEff := legacyHandoff.EffectiveDeliveryTime()
	if !okEff || effAt != 100 {
		t.Fatalf("legacy handoff effective time = %d ok=%v, want 100", effAt, okEff)
	}
	win := ComputeShareWindow([]DeliveryRow{*legacyHandoff}, DeliveryKindDaily, 1, 35, 200)
	if win.Used != 1 || win.EffectiveDeliveries != 1 || win.NextEligibleMs != 100+35*60000 {
		t.Fatalf("legacy handoff usage at t=200 = %+v, want used=1 effective=1", win)
	}
	if HistoryForVersion([]DeliveryRow{*legacyHandoff}, "v-legacy") != "shared" {
		t.Fatalf("legacy handoff history at t=200 must be shared")
	}
	legacyRejected, err := s.GetDeliveryInAlbum("o1", "a1", "d-legacy-rejected")
	if err != nil || legacyRejected.Status != DeliveryStatusReleased || legacyRejected.HasShareEvidence() {
		t.Fatalf("explicitly rejected legacy row after migration = %+v err=%v", legacyRejected, err)
	}
}

// tiny local wrapper to avoid importing errors twice in helper-heavy file.
func errorsIs(err, target error) bool {
	for err != nil {
		if err == target {
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
