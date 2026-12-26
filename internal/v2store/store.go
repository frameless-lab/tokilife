package v2store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, CGO disabled builds only
)

// Store wraps the single SQLite database behind the V1.2 album service.
// All write transactions are serialized through writeMu so short write
// transactions never see SQLITE_BUSY contention inside one process; the
// busy_timeout pragma additionally guards against unexpected cross-process
// access during recovery scenarios.
type Store struct {
	db           *sql.DB
	path         string
	writeMu      sync.Mutex
	writeTxCount atomic.Int64
}

const sqliteDSNQuery = "_txlock=immediate" +
	"&_pragma=foreign_keys%3d1" +
	"&_pragma=busy_timeout%3d5000" +
	"&_pragma=journal_mode%3dWAL" +
	"&_pragma=synchronous%3dFULL"

// buildSQLiteDSN constructs a properly URI-escaped file: DSN for modernc.org/sqlite
// so filesystem paths containing '#', '?', '%', spaces, non-ASCII characters, or
// Windows backslashes/drive letters never truncate _txlock or _pragma options.
func buildSQLiteDSN(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("v2store: empty database path")
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("v2store: resolve database path %q: %w", path, err)
	}
	slash := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	u := url.URL{
		Scheme:   "file",
		Path:     slash,
		RawQuery: sqliteDSNQuery,
	}
	return "file://" + u.EscapedPath() + "?" + u.RawQuery, nil
}

// DefaultDatabasePath returns the managed path of the V2 SQLite database
// relative to the Core data directory.
func DefaultDatabasePath(dataDir string) string {
	return filepath.Join(dataDir, "v2", "tokilife_v2.db")
}

// Open creates or opens the SQLite database at path, applies pending
// migrations and verifies integrity. The parent directory is created on
// demand so a fresh deployment initializes cleanly.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("v2store: create database directory: %w", err)
	}
	dsn, err := buildSQLiteDSN(path)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("v2store: open %s: %w", path, err)
	}
	// One connection serializes all access; SQLite databases are single-writer
	// and the store layer additionally serializes write transactions.
	db.SetMaxOpenConns(1)
	if err := prime(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := migrate(db, nil); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := reconcileStudioAnchors(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("v2store: reconcile Studio anchors: %w", err)
	}
	return &Store{db: db, path: path}, nil
}

// Only repair known Studio labels, never arbitrary mentions of an anchor in a
// daily prompt. Schema v5 forbids UPDATE of purpose. Atomically reinsert the
// same row (including rowid and both unique keys), changing only its classification.
func reconcileStudioAnchors(db *sql.DB) (int64, error) {
	result, err := db.Exec(`
		WITH anchors AS (
			SELECT rowid AS original_id, *, CASE
				WHEN lower(trim(visual_summary)) IN ('正脸锚图','portrait_anchor','portrait_anchor front bust') THEN 'face'
				WHEN lower(trim(visual_summary)) IN ('全身透明立绘','fullbody_transparent','fullbody_transparent rgba') THEN 'character_art'
			END AS kind
			FROM assets
			WHERE purpose IN ('daily','reference') AND reference_kind IS NULL
				AND source_ref GLOB 'studio:?*' AND trim(substr(source_ref, 8)) <> ''
				AND album_id IS NOT NULL AND media_type = 'image' AND purged_ms IS NULL
				AND camera_id IS NULL AND ref_target_id IS NULL AND outfit_id IS NULL AND view IS NULL
		)
		INSERT OR REPLACE INTO assets (rowid, ` + assetColumns + `)
		SELECT original_id, version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
			media_type, 'reference', view, room, time_slot, scene_tag, outfit_id, camera_id,
			kind, ref_target_id, source_ref, visual_summary, character_note,
			availability, revision, tags_json, created_ms, updated_ms, removed_ms, delete_batch_id, purged_ms
		FROM anchors WHERE kind IS NOT NULL
			AND (scene_tag IS NULL OR scene_tag = CASE kind
				WHEN 'face' THEN 'portrait_anchor' ELSE 'fullbody_transparent' END)`)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// Close releases the database handle.
func (s *Store) Close() error {
	return s.db.Close()
}

// Path returns the database file path.
func (s *Store) Path() string { return s.path }

// DB exposes the raw handle for tests only.
func (s *Store) DB() *sql.DB { return s.db }

// TableNames returns the sorted user-table names, for verification tests.
func (s *Store) TableNames() ([]string, error) {
	return listBusinessTables(s.db)
}

// SchemaVersion returns the current user_version.
func (s *Store) SchemaVersion() (int, error) {
	var v int
	err := s.db.QueryRow("PRAGMA user_version").Scan(&v)
	return v, err
}

// WriteTxCount returns the cumulative number of write transactions opened via
// BeginWrite on this Store instance.
func (s *Store) WriteTxCount() int64 { return s.writeTxCount.Load() }

// BeginWrite starts an IMMEDIATE write transaction while holding the store
// write lock. The returned helper releases the lock when committed or rolled
// back. Business writes and their operation receipts share this single short
// transaction per the frozen design.
func (s *Store) BeginWrite() (*WriteTx, error) {
	s.writeMu.Lock()
	// The DSN sets _txlock=immediate so database/sql emits BEGIN IMMEDIATE,
	// serializing writers instead of failing at commit time with SQLITE_BUSY.
	tx, err := s.db.Begin()
	if err != nil {
		s.writeMu.Unlock()
		return nil, fmt.Errorf("v2store: begin write: %w", err)
	}
	s.writeTxCount.Add(1)
	return &WriteTx{tx: tx, store: s}, nil
}

// WriteTx is an in-flight short write transaction.
type WriteTx struct {
	tx    *sql.Tx
	store *Store
}

// Commit finishes the transaction and releases the write lock.
func (w *WriteTx) Commit() error {
	err := w.tx.Commit()
	w.store.writeMu.Unlock()
	return err
}

// Rollback aborts the transaction and releases the write lock. Safe to call
// after Commit failed.
func (w *WriteTx) Rollback() {
	_ = w.tx.Rollback()
	w.store.writeMu.Unlock()
}

// Tx returns the raw transaction for table writers.
func (w *WriteTx) Tx() *sql.Tx { return w.tx }

// NewID returns a fresh opaque identifier with the given prefix, e.g. "c1a2b3...".
func NewID(prefix string) string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic(fmt.Sprintf("v2store: entropy unavailable: %v", err))
	}
	return prefix + hex.EncodeToString(buf[:])
}

// NowMs returns the current wall-clock time in UTC milliseconds.
func NowMs() int64 { return time.Now().UnixMilli() }

// Fingerprint computes the stable request fingerprint over method, target,
// normalized arguments and version condition. Different contents under the
// same idempotency key are rejected by comparing this value.
func Fingerprint(method, target, normalizedArgs, versionCondition string) string {
	h := sha256.New()
	writeField := func(s string) {
		h.Write([]byte(s))
		h.Write([]byte{0x1f}) // unit separator
	}
	writeField(method)
	writeField(target)
	writeField(normalizedArgs)
	writeField(versionCondition)
	return hex.EncodeToString(h.Sum(nil))
}
