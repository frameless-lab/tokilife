package v2store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// openTestStore opens a store on a fresh temporary file.
func openTestStore(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "v2", "tokilife_v2.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// TestMigrateFreshDatabase verifies a brand-new database lands exactly on the
// seven business tables at the current schema version, with foreign keys on
// and integrity checks passing.
func TestMigrateFreshDatabase(t *testing.T) {
	s := openTestStore(t)
	ver, err := s.SchemaVersion()
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if ver != schemaVersion {
		t.Fatalf("schema version = %d, want %d", ver, schemaVersion)
	}
	tables, err := s.TableNames()
	if err != nil {
		t.Fatalf("TableNames: %v", err)
	}
	want := []string{"assets", "bindings", "characters", "deliveries", "generations", "grants", "operations"}
	if len(tables) != len(want) {
		t.Fatalf("tables = %v, want exactly %v", tables, want)
	}
	for i, name := range want {
		if tables[i] != name {
			t.Fatalf("tables = %v, want %v", tables, want)
		}
	}
	if err := verifyIntegrity(s.db); err != nil {
		t.Fatalf("integrity after fresh migrate: %v", err)
	}
	var fk int
	if err := s.db.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys pragma = %d, err %v; want 1", fk, err)
	}
}

// TestMigrateReopen verifies that reopening an already-migrated database keeps
// the version and the tables intact, and does not re-run DDL.
func TestMigrateReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2", "tokilife_v2.db")
	s1, err := Open(path)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	if _, err := s1.db.Exec(`INSERT INTO characters (character_id, owner_id, display_name, created_ms, updated_ms)
		VALUES ('c1', 'o1', '小蓝', 1, 1)`); err != nil {
		t.Fatalf("seed character: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	ver, err := s2.SchemaVersion()
	if err != nil || ver != schemaVersion {
		t.Fatalf("reopened version = %d err %v, want %d", ver, err, schemaVersion)
	}
	var name string
	if err := s2.db.QueryRow(`SELECT display_name FROM characters WHERE character_id = 'c1'`).Scan(&name); err != nil || name != "小蓝" {
		t.Fatalf("data survived reopen? name=%q err=%v", name, err)
	}
	tables, _ := s2.TableNames()
	if len(tables) != 7 {
		t.Fatalf("reopened tables = %v, want 7 business tables", tables)
	}
}

// TestMigrateFailureRollback injects a failure in the middle of migration v1
// and verifies the retry succeeds with no partial schema left behind.
func TestMigrateFailureRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2", "tokilife_v2.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys%3d1&_pragma=busy_timeout%3d5000")
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	defer db.Close()

	injected := errors.New("injected migration failure")
	called := false
	err = migrate(db, func(version, stmtIdx int) error {
		if stmtIdx == 3 && !called {
			called = true
			return injected
		}
		return nil
	})
	if !errors.Is(err, injected) {
		t.Fatalf("migrate err = %v, want injected failure", err)
	}
	var ver int
	if err := db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != 0 {
		t.Fatalf("user_version after rollback = %d err %v, want 0", ver, err)
	}
	tables, err := listBusinessTables(db)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	if len(tables) != 0 {
		t.Fatalf("tables left after rollback = %v, want none", tables)
	}
	// Retry without the hook must now succeed.
	if err := migrate(db, nil); err != nil {
		t.Fatalf("retry migrate: %v", err)
	}
	if err := db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != schemaVersion {
		t.Fatalf("version after retry = %d err %v, want %d", ver, err, schemaVersion)
	}
	tables, err = listBusinessTables(db)
	if err != nil {
		t.Fatalf("list tables after retry: %v", err)
	}
	if len(tables) != 7 {
		t.Fatalf("tables after retry = %v, want 7", tables)
	}
}
