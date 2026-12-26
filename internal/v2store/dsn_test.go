package v2store

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBuildSQLiteDSNEscapesSpecialChars verifies P1-05 (pure DSN construction):
// paths containing '#', '?', '%', spaces, and Windows separators/drive letters
// must be URI-escaped so _txlock and _pragma query parameters are never
// truncated into a URI fragment or corrupted query string.
func TestBuildSQLiteDSNEscapesSpecialChars(t *testing.T) {
	cases := []string{
		filepath.Join("dir#hash", "sub?query", "pct%20space dir", "tokilife_v2.db"),
		filepath.Join("C#Projects", "app?v=1", "100% ready", "v2", "tokilife_v2.db"),
	}
	for _, rawPath := range cases {
		dsn, err := buildSQLiteDSN(rawPath)
		if err != nil {
			t.Fatalf("buildSQLiteDSN(%q): %v", rawPath, err)
		}
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", dsn, err)
		}
		if u.Scheme != "file" {
			t.Fatalf("scheme = %q, want file (dsn=%q)", u.Scheme, dsn)
		}
		if u.Fragment != "" {
			t.Fatalf("DSN leaked into fragment %q (dsn=%q)", u.Fragment, dsn)
		}
		q := u.Query()
		if got := q.Get("_txlock"); got != "immediate" {
			t.Fatalf("_txlock = %q, want immediate (dsn=%q)", got, dsn)
		}
		pragmas := q["_pragma"]
		joined := strings.Join(pragmas, ",")
		for _, want := range []string{"foreign_keys=1", "busy_timeout=5000", "journal_mode=WAL", "synchronous=FULL"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("_pragma %v missing %q (dsn=%q)", pragmas, want, dsn)
			}
		}
		// Raw escaped path must not contain unescaped '#' or '?'.
		escapedPath := u.EscapedPath()
		if strings.Contains(escapedPath, "#") || strings.Contains(escapedPath, "?") {
			t.Fatalf("escaped path still contains '#' or '?': %q", escapedPath)
		}
	}
}

// TestOpenSpecialCharPathPragmasEffective verifies P1-05 (real SQLite Open):
// opening a database under a Windows-legal directory containing '#', '%',
// spaces, and non-ASCII characters must create the DB at the exact path and
// activate foreign_keys=1, journal_mode=wal, busy_timeout=5000, synchronous=2.
func TestOpenSpecialCharPathPragmasEffective(t *testing.T) {
	base := t.TempDir()
	specialDir := filepath.Join(base, "dir #1 %20 中文")
	dbPath := filepath.Join(specialDir, "v2", "tokilife_v2.db")

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(%q): %v", dbPath, err)
	}
	defer st.Close()

	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("expected DB file at exact path %q: %v", dbPath, err)
	}

	var fk, busy, syncMode int
	var journal string
	if err := st.DB().QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d (err=%v), want 1", fk, err)
	}
	if err := st.DB().QueryRow("PRAGMA journal_mode").Scan(&journal); err != nil || strings.ToLower(journal) != "wal" {
		t.Fatalf("PRAGMA journal_mode = %q (err=%v), want wal", journal, err)
	}
	if err := st.DB().QueryRow("PRAGMA busy_timeout").Scan(&busy); err != nil || busy != 5000 {
		t.Fatalf("PRAGMA busy_timeout = %d (err=%v), want 5000", busy, err)
	}
	if err := st.DB().QueryRow("PRAGMA synchronous").Scan(&syncMode); err != nil || syncMode != 2 {
		t.Fatalf("PRAGMA synchronous = %d (err=%v), want 2 (FULL)", syncMode, err)
	}
}
