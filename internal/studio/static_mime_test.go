package studio

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStudioStaticExplicitMIMETypes verifies P2-04:
// StudioServer.handleStatic serves explicit MIME types (.js, .css, .svg, etc.)
// with X-Content-Type-Options: nosniff instead of relying on Windows registry
// mime.TypeByExtension lookups.
func TestStudioStaticExplicitMIMETypes(t *testing.T) {
	// 1. Embedded static FS mode.
	srv, err := New(Options{DefaultWorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("studio.New: %v", err)
	}
	defer srv.Shutdown()

	for _, tc := range []struct {
		path       string
		wantPrefix string
	}{
		{"/static/app.js", "application/javascript"},
		{"/static/styles.css", "text/css"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", tc.path, rr.Code)
		}
		if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, tc.wantPrefix) {
			t.Fatalf("GET %s Content-Type = %q, want prefix %q", tc.path, ct, tc.wantPrefix)
		}
		if nosniff := rr.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
			t.Fatalf("GET %s X-Content-Type-Options = %q, want nosniff", tc.path, nosniff)
		}
	}

	// 2. External staticDir mode.
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "demo.js"), []byte("console.log(1);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srvDisk, err := New(Options{DefaultWorkDir: t.TempDir(), StaticDir: staticDir})
	if err != nil {
		t.Fatalf("studio.New disk: %v", err)
	}
	defer srvDisk.Shutdown()

	req := httptest.NewRequest(http.MethodGet, "/static/demo.js", nil)
	rr := httptest.NewRecorder()
	srvDisk.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /static/demo.js = %d", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/javascript") {
		t.Fatalf("disk /static/demo.js Content-Type = %q, want application/javascript", ct)
	}
}
