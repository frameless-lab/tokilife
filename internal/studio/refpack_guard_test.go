package studio

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type syntheticZipEntry struct {
	name string
	data []byte
	mode os.FileMode
}

func buildSyntheticZipBytes(t *testing.T, entries []syntheticZipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:   e.name,
			Method: zip.Deflate,
		}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		} else {
			hdr.SetMode(0o644)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("zip create %s: %v", e.name, err)
		}
		if len(e.data) > 0 {
			if _, err := w.Write(e.data); err != nil {
				t.Fatalf("zip write %s: %v", e.name, err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func writeSyntheticZipFile(t *testing.T, entries []syntheticZipEntry) string {
	t.Helper()
	raw := buildSyntheticZipBytes(t, entries)
	p := filepath.Join(t.TempDir(), "pack.zip")
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatalf("write zip: %v", err)
	}
	return p
}

func newTestRefPackServer(t *testing.T, client *http.Client, limits refPackLimits) *StudioServer {
	t.Helper()
	srv, err := New(Options{
		DefaultWorkDir: t.TempDir(),
		HTTPClient:     client,
	})
	if err != nil {
		t.Fatalf("studio.New: %v", err)
	}
	t.Cleanup(srv.Shutdown)
	srv.refPack.mu.Lock()
	srv.refPack.limits = limits
	srv.refPack.mu.Unlock()
	return srv
}

func TestRefPackDownloadReqURLTakesPrecedenceOverConfiguredPrimary(t *testing.T) {
	validZip := buildSyntheticZipBytes(t, []syntheticZipEntry{
		{name: "outfits/o1.png", data: []byte("fake-outfit")},
		{name: "scenes/s1.png", data: []byte("fake-scene")},
	})

	var primaryHits atomic.Int32
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits.Add(1)
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(validZip)
	}))
	defer primarySrv.Close()

	var overrideHits atomic.Int32
	overrideSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		overrideHits.Add(1)
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(validZip)
	}))
	defer overrideSrv.Close()

	t.Setenv("TOKILIFE_REFPACK_PRIMARY_URL", primarySrv.URL+"/primary.zip")
	t.Setenv("TOKILIFE_REFPACK_MIRROR_URL", primarySrv.URL+"/mirror.zip")

	srv := newTestRefPackServer(t, overrideSrv.Client(), refPackLimits{})

	body := []byte(`{"url":"` + overrideSrv.URL + `/override.zip"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/studio/refpack/download", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.handleRefPackDownload(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body=%s)", rr.Code, rr.Body.String())
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := srv.refPackStatusPayload()
		if st["status"] == "ready" || st["status"] == "error" {
			if st["status"] != "ready" {
				t.Fatalf("download failed: %+v", st)
			}
			if st["source_used"] != overrideSrv.URL+"/override.zip" {
				t.Fatalf("source_used = %v, want override URL", st["source_used"])
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if overrideHits.Load() != 1 {
		t.Fatalf("overrideHits = %d, want 1", overrideHits.Load())
	}
	if primaryHits.Load() != 0 {
		t.Fatalf("primaryHits = %d, want 0 (req.URL must take precedence)", primaryHits.Load())
	}
}

func TestRefPackDownloadRejectsOversizedStreamAndTimeout(t *testing.T) {
	// Chunked response (unknown Content-Length) that exceeds MaxDownloadBytes by 1+ bytes.
	oversized := append([]byte{0x50, 0x4b, 0x03, 0x04}, bytes.Repeat([]byte("A"), 2048)...)
	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/chunked-oversize":
			w.Header().Set("Content-Type", "application/zip")
			flusher, _ := w.(http.Flusher)
			_, _ = w.Write(oversized[:512])
			if flusher != nil {
				flusher.Flush()
			}
			_, _ = w.Write(oversized[512:])
		case "/slow":
			w.Header().Set("Content-Type", "application/zip")
			select {
			case <-time.After(2 * time.Second):
			case <-r.Context().Done():
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer dlSrv.Close()

	limits := refPackLimits{
		DownloadTimeout:  150 * time.Millisecond,
		MaxDownloadBytes: 1024,
	}
	srv := newTestRefPackServer(t, dlSrv.Client(), limits)

	if _, err := srv.downloadZipWithValidation(context.Background(), dlSrv.Client(), dlSrv.URL+"/chunked-oversize", 0, limits.effective()); err == nil || !strings.Contains(err.Error(), "超") {
		t.Fatalf("expected oversized stream error, got %v", err)
	}

	// Ensure no leftover temp zip file remains in references dir.
	if entries, err := os.ReadDir(srv.refPackTargetDir()); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".tokilife-refpack-") {
				t.Fatalf("unexpected leftover temp file: %s", e.Name())
			}
		}
	}

	if _, err := srv.downloadZipWithValidation(context.Background(), dlSrv.Client(), dlSrv.URL+"/slow", 0, limits.effective()); err == nil {
		t.Fatalf("expected timeout error for slow download")
	}
}

func TestRefPackExtractGuardsZipBombEntriesSlipAndSymlink(t *testing.T) {
	t.Run("max_entries_exceeded", func(t *testing.T) {
		srv := newTestRefPackServer(t, nil, refPackLimits{MaxZipEntries: 2})
		zipPath := writeSyntheticZipFile(t, []syntheticZipEntry{
			{name: "outfits/a.png", data: []byte("1")},
			{name: "scenes/b.png", data: []byte("2")},
			{name: "scenes/c.png", data: []byte("3")},
		})
		if _, _, _, err := srv.extractAndMountRefPack(zipPath); err == nil || !strings.Contains(err.Error(), "条目数量") {
			t.Fatalf("expected max entries error, got %v", err)
		}
	})

	t.Run("single_entry_zip_bomb", func(t *testing.T) {
		srv := newTestRefPackServer(t, nil, refPackLimits{MaxEntryBytes: 1024, MaxTotalBytes: 8192})
		// Highly compressible payload: tiny compressed size, > MaxEntryBytes uncompressed.
		zipPath := writeSyntheticZipFile(t, []syntheticZipEntry{
			{name: "outfits/bomb.png", data: bytes.Repeat([]byte{0}, 4096)},
			{name: "scenes/ok.png", data: []byte("ok")},
		})
		if _, _, _, err := srv.extractAndMountRefPack(zipPath); err == nil || !strings.Contains(err.Error(), "单文件") {
			t.Fatalf("expected single-entry limit error, got %v", err)
		}
	})

	t.Run("total_extracted_zip_bomb", func(t *testing.T) {
		srv := newTestRefPackServer(t, nil, refPackLimits{MaxEntryBytes: 1024, MaxTotalBytes: 1500})
		zipPath := writeSyntheticZipFile(t, []syntheticZipEntry{
			{name: "outfits/a.png", data: bytes.Repeat([]byte("a"), 900)},
			{name: "scenes/b.png", data: bytes.Repeat([]byte("b"), 900)},
		})
		if _, _, _, err := srv.extractAndMountRefPack(zipPath); err == nil || !strings.Contains(err.Error(), "累计") {
			t.Fatalf("expected total extracted limit error, got %v", err)
		}
	})

	t.Run("zip_slip_traversal_rejected", func(t *testing.T) {
		srv := newTestRefPackServer(t, nil, refPackLimits{})
		for _, badName := range []string{"../evil.png", "outfits/../../evil.png", "/abs/evil.png", `outfits\evil.png`, "C:/evil.png"} {
			zipPath := writeSyntheticZipFile(t, []syntheticZipEntry{
				{name: badName, data: []byte("evil")},
				{name: "outfits/a.png", data: []byte("1")},
				{name: "scenes/b.png", data: []byte("2")},
			})
			if _, _, _, err := srv.extractAndMountRefPack(zipPath); err == nil || !strings.Contains(err.Error(), "非法归档路径") {
				t.Fatalf("expected Zip Slip error for %q, got %v", badName, err)
			}
		}
	})

	t.Run("zip_symlink_entry_rejected", func(t *testing.T) {
		srv := newTestRefPackServer(t, nil, refPackLimits{})
		zipPath := writeSyntheticZipFile(t, []syntheticZipEntry{
			{name: "outfits/link.png", data: []byte("/etc/passwd"), mode: os.ModeSymlink | 0o777},
			{name: "outfits/a.png", data: []byte("1")},
			{name: "scenes/b.png", data: []byte("2")},
		})
		if _, _, _, err := srv.extractAndMountRefPack(zipPath); err == nil || !strings.Contains(err.Error(), "符号链接") {
			t.Fatalf("expected symlink entry error, got %v", err)
		}
	})
}

func TestRefPackExtractBlocksSymlinkOrJunctionInTargetChain(t *testing.T) {
	srv := newTestRefPackServer(t, nil, refPackLimits{})
	outsideDir := t.TempDir()
	refDir := srv.refPackTargetDir()
	if err := os.MkdirAll(refDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outfitsLink := filepath.Join(refDir, "outfits")

	if runtime.GOOS == "windows" {
		cmd := exec.Command("cmd", "/c", "mklink", "/J", outfitsLink, outsideDir)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
		}
	} else {
		if err := os.Symlink(outsideDir, outfitsLink); err != nil {
			t.Fatalf("os.Symlink failed: %v", err)
		}
	}

	zipPath := writeSyntheticZipFile(t, []syntheticZipEntry{
		{name: "outfits/pwn.png", data: []byte("pwn")},
		{name: "scenes/s1.png", data: []byte("ok")},
	})
	_, _, _, err := srv.extractAndMountRefPack(zipPath)
	if err == nil {
		t.Fatalf("expected extraction through symlink/junction to be rejected")
	}
	if _, statErr := os.Stat(filepath.Join(outsideDir, "pwn.png")); !os.IsNotExist(statErr) {
		t.Fatalf("file must not be written into junction/symlink target dir, stat err=%v", statErr)
	}
	if !strings.Contains(err.Error(), "符号链接") && !strings.Contains(err.Error(), "重解析点") {
		t.Fatalf("unexpected error message: %v", fmt.Sprint(err))
	}
}
