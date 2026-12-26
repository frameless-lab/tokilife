package v2store

import (
	"database/sql"
	"strings"
	"testing"
)

// TestMigrateV4UpgradeFromV3KeepsRowsAndConstraints verifies the slice 4
// migration upgrades a v3 seven-table database in place: existing generation
// rows survive with defaults, the table count stays seven, and the new
// single-dispatch and one-time-release invariants hold.
func TestMigrateV4UpgradeFromV3KeepsRowsAndConstraints(t *testing.T) {
	dir := t.TempDir()
	dbPath := dir + "/tokilife_v2.db"
	db := buildRawSchemaDB(t, dbPath, 2)
	// Apply v3 manually (its statements carry the migration timestamp
	// placeholder) so the fixture is a real v3 database with data in it.
	tx3, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.version != 3 {
			continue
		}
		for _, stmt := range m.up {
			stmt = strings.ReplaceAll(stmt, migrationNowPlaceholder, "1797490800000")
			if _, err := tx3.Exec(stmt); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := tx3.Exec("PRAGMA user_version = 3"); err != nil {
		t.Fatal(err)
	}
	if err := tx3.Commit(); err != nil {
		t.Fatal(err)
	}
	now := int64(1797490800000)
	if _, err := db.Exec(`INSERT INTO characters (character_id, owner_id, display_name, profile_revision, created_ms, updated_ms)
		VALUES ('c1','o1','小蓝',1,?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO generations (task_id, owner_id, character_id, album_id, gap_digest, trigger_kind, state, estimate_units, quota_day, quota_timezone, created_ms, updated_ms)
		VALUES ('g-v3','o1','c1','a1','gap1','agent','queued',100,'2026-12-16','Asia/Shanghai',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if err := migrate(db, func(version, stmtIdx int) error { return nil }); err != nil {
		_ = db.Close()
		t.Fatalf("migrate v3→v4→v5: %v", err)
	}
	defer db.Close()
	var ver int
	if err := db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != 5 {
		t.Fatalf("user_version = %d err=%v, want 5", ver, err)
	}
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	if len(tables) != 7 {
		t.Fatalf("tables after v5 = %v, want exactly 7", tables)
	}
	var revision, pollAttempts int64
	var lease, outRef, requestJSON sql.NullString
	if err := db.QueryRow(`SELECT revision, lease_id, output_ref, request_json, poll_attempts FROM generations WHERE task_id='g-v3'`).
		Scan(&revision, &lease, &outRef, &requestJSON, &pollAttempts); err != nil {
		t.Fatal(err)
	}
	if revision != 1 || lease.Valid || outRef.Valid || requestJSON.Valid || pollAttempts != 0 {
		t.Fatalf("v3 row migrated = revision=%d lease=%v out=%v req=%v polls=%d", revision, lease, outRef, requestJSON, pollAttempts)
	}
	// One dispatch key can never be shared by two tasks.
	if _, err := db.Exec(`INSERT INTO generations (task_id, owner_id, character_id, album_id, gap_digest, trigger_kind, state, estimate_units, quota_day, quota_timezone, dispatch_key, dispatched_ms, created_ms, updated_ms)
		VALUES ('g-a','o1','c1','a1','gapA','agent','dispatched',100,'2026-12-16','Asia/Shanghai','gdk_same',?,?,?)`, now, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO generations (task_id, owner_id, character_id, album_id, gap_digest, trigger_kind, state, estimate_units, quota_day, quota_timezone, dispatch_key, created_ms, updated_ms)
		VALUES ('g-b','o1','c1','a1','gap2','agent','dispatched',100,'2026-12-16','Asia/Shanghai','gdk_same',?,?)`, now, now); err == nil {
		t.Fatal("duplicate dispatch_key accepted across tasks")
	}
	// A dispatched task can never return to queued, and its permit is write-once.
	if _, err := db.Exec(`UPDATE generations SET state='dispatched', dispatched_ms=?, dispatch_key='gdk_g-v3' WHERE task_id='g-v3'`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE generations SET state='queued' WHERE task_id='g-v3'`); err == nil {
		t.Fatal("dispatched task returned to queued")
	}
	if _, err := db.Exec(`UPDATE generations SET dispatched_ms = ? WHERE task_id='g-a'`, now+1); err == nil {
		t.Fatal("dispatched_ms was overwritten")
	}
	if _, err := db.Exec(`UPDATE generations SET dispatch_key='gdk_other' WHERE task_id='g-a'`); err == nil {
		t.Fatal("dispatch_key was overwritten")
	}
	// One-time release columns cannot be rewritten once set.
	if _, err := db.Exec(`UPDATE generations SET block_released_ms = ? WHERE task_id='g-a'`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE generations SET block_released_ms = ? WHERE task_id='g-a'`, now+1); err == nil {
		t.Fatal("block_released_ms was overwritten")
	}
	if _, err := db.Exec(`UPDATE generations SET state='failed_uncertain', block_released_ms = ? WHERE task_id='g-v3'`, now); err != nil {
		t.Fatalf("mark uncertain: %v", err)
	}
	if _, err := db.Exec(`UPDATE generations SET quota_released_ms = ? WHERE task_id='g-v3'`, now); err == nil {
		t.Fatal("quota_released_ms allowed while not failed_refundable")
	}
	if _, err := db.Exec(`UPDATE generations SET state='failed_refundable', quota_released_ms = ? WHERE task_id='g-v3'`, now); err != nil {
		t.Fatalf("verified unused: %v", err)
	}
	if _, err := db.Exec(`UPDATE generations SET quota_released_ms = ? WHERE task_id='g-v3'`, now+1); err == nil {
		t.Fatal("quota_released_ms was overwritten")
	}
	// Same-dispatch trigger behaviour is covered by the trigger itself: trying to
	// clear the permit's dispatch_key is rejected because dispatched_ms is already
	// written once.
	var nullDispatch sql.NullInt64
	if err := db.QueryRow(`SELECT dispatched_ms FROM generations WHERE task_id='g-a'`).Scan(&nullDispatch); err != nil {
		t.Fatal(err)
	}
	if !nullDispatch.Valid {
		t.Fatalf("g-a dispatched_ms = %v, want persisted permit time", nullDispatch)
	}
}
