package studio

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/imagegen"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func newTestZipBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	// Minimal valid 1x1 PNG bytes
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
		0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41, 0x54,
		0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05, 0x00, 0x01,
		0x0d, 0x0a, 0x2d, 0xb4, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44,
		0xae, 0x42, 0x60, 0x82,
	}
	for _, name := range []string{
		"outfits/01_test_outfit.png",
		"scenes/day/test_scene.png",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(pngBytes); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestV11RefThumbsEndpoints(t *testing.T) {
	tmp := t.TempDir()
	srv, err := New(Options{
		DefaultWorkDir: filepath.Join(tmp, "work"),
		SettingsStore:  config.NewLocalSettingsStore(filepath.Join(tmp, "settings.json")),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Shutdown)

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/studio/ref-thumbs")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/studio/ref-thumbs = %d", resp.StatusCode)
	}
	var payload struct {
		OK      bool             `json:"ok"`
		Outfits []refThumbOutfit `json:"outfits"`
		Scenes  []refThumbScene  `json:"scenes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if !payload.OK || len(payload.Outfits) != 18 || len(payload.Scenes) != 24 {
		t.Fatalf("unexpected ref-thumbs counts: ok=%v outfits=%d scenes=%d", payload.OK, len(payload.Outfits), len(payload.Scenes))
	}

	// Verify first outfit and first scene thumbnail bytes are served as image/webp
	for _, u := range []string{payload.Outfits[0].ThumbURL, payload.Scenes[0].ThumbURL} {
		r2, err := http.Get(ts.URL + u)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r2.Body)
		_ = r2.Body.Close()
		if r2.StatusCode != http.StatusOK || r2.Header.Get("Content-Type") != "image/webp" || len(b) == 0 {
			t.Fatalf("unexpected thumb response for %s: status=%d ct=%s len=%d", u, r2.StatusCode, r2.Header.Get("Content-Type"), len(b))
		}
	}
}

func TestV11SettingsTestFriendlyErrors(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		netErr   error
		wantOK   bool
		wantCode string
	}{
		{"invalid_key_401", 401, `{"error":{"code":"InvalidApiKey"}}`, nil, false, "invalid_key"},
		{"model_404", 404, `{"error":{"code":"ModelNotFound"}}`, nil, false, "model_not_enabled"},
		{"quota_429", 429, `{"error":{"code":"QuotaExceeded"}}`, nil, false, "insufficient_quota"},
		{"network_err", 0, "", errors.New("dial tcp: timeout"), false, "network_error"},
		{"valid_400_probe", 400, `{"error":{"code":"InvalidParameter","message":"size invalid"}}`, nil, true, "ok"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			client := &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if tc.netErr != nil {
						return nil, tc.netErr
					}
					return &http.Response{
						StatusCode: tc.status,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(tc.body)),
					}, nil
				}),
			}
			srv, err := New(Options{
				DefaultWorkDir: filepath.Join(tmp, "work"),
				SettingsStore:  config.NewLocalSettingsStore(filepath.Join(tmp, "settings.json")),
				HTTPClient:     client,
				ProviderConfig: &imagegen.ProvidersConfigFile{
					Providers: map[string]imagegen.ProviderConfig{
						config.SeedreamProvider: {BaseURL: "https://mock.ark.local/images/generations"},
					},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(srv.Shutdown)

			ts := httptest.NewServer(srv.Handler())
			defer ts.Close()

			resp, err := http.Post(ts.URL+"/api/settings/test", "application/json", strings.NewReader(`{"api_key":"ark-test-key-123456"}`))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			var res map[string]any
			if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
				t.Fatal(err)
			}
			if gotOK, _ := res["ok"].(bool); gotOK != tc.wantOK {
				t.Fatalf("ok=%v, want %v, res=%+v", gotOK, tc.wantOK, res)
			}
			if gotCode, _ := res["error_code"].(string); gotCode != tc.wantCode {
				t.Fatalf("error_code=%q, want %q, res=%+v", gotCode, tc.wantCode, res)
			}
			if friendly, _ := res["friendly"].(string); strings.TrimSpace(friendly) == "" {
				t.Fatalf("expected non-empty friendly message")
			}
		})
	}
}

func TestV11RefPackDownloadMagicCheckAndLocalImport(t *testing.T) {
	zipBytes := newTestZipBytes(t)

	// 1. Test HTML error page interception (magic header check) + fallback to valid mirror
	tmp := t.TempDir()
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.String(), "bad-html") {
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
					Body:       io.NopCloser(strings.NewReader("<html><body>Login Required</body></html>")),
				}, nil
			}
			return &http.Response{
				StatusCode:    200,
				ContentLength: int64(len(zipBytes)),
				Header:        http.Header{"Content-Type": []string{"application/zip"}},
				Body:          io.NopCloser(bytes.NewReader(zipBytes)),
			}, nil
		}),
	}
	srv, err := New(Options{
		DefaultWorkDir: filepath.Join(tmp, "work"),
		SettingsStore:  config.NewLocalSettingsStore(filepath.Join(tmp, "settings.json")),
		HTTPClient:     client,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Shutdown)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Bad HTML URL only -> must fail with magic/HTML validation error
	resp, err := http.Post(ts.URL+"/api/studio/refpack/download", "application/json", strings.NewReader(`{"url":"https://mock.local/bad-html.zip"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	deadline := time.Now().Add(3 * time.Second)
	var st map[string]any
	for time.Now().Before(deadline) {
		r2, _ := http.Get(ts.URL + "/api/studio/refpack/status")
		_ = json.NewDecoder(r2.Body).Decode(&st)
		_ = r2.Body.Close()
		if st["status"] == "error" || st["status"] == "ready" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if st["status"] != "error" {
		t.Fatalf("expected error status on HTML response, got %+v", st)
	}

	// 2. Test local .zip import rejection for invalid file & acceptance for valid zip
	var badBody bytes.Buffer
	mwBad := multipart.NewWriter(&badBody)
	fwBad, _ := mwBad.CreateFormFile("file", "fake.zip")
	_, _ = fwBad.Write([]byte("<html>not a zip</html>"))
	_ = mwBad.Close()
	rBad, err := http.Post(ts.URL+"/api/studio/refpack/import", mwBad.FormDataContentType(), &badBody)
	if err != nil {
		t.Fatal(err)
	}
	_ = rBad.Body.Close()
	if rBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for fake zip import, got %d", rBad.StatusCode)
	}

	var goodBody bytes.Buffer
	mwGood := multipart.NewWriter(&goodBody)
	fwGood, _ := mwGood.CreateFormFile("file", "tokilife-studio-references.zip")
	_, _ = fwGood.Write(zipBytes)
	_ = mwGood.Close()
	rGood, err := http.Post(ts.URL+"/api/studio/refpack/import", mwGood.FormDataContentType(), &goodBody)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rGood.Body.Close() }()
	if rGood.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for valid zip import, got %d", rGood.StatusCode)
	}
	var importRes map[string]any
	_ = json.NewDecoder(rGood.Body).Decode(&importRes)
	if importRes["status"] != "ready" {
		t.Fatalf("expected status=ready after import, got %+v", importRes)
	}
}
