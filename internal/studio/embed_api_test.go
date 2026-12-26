package studio

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife/internal/config"
)

func embedTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{R: 10 + byte(x), G: 40 + byte(y), B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// U2-09: the standalone Studio handler keeps serving its own page, static
// assets and headless API, while APIHandler() exposes the API and canvas assets so
// the manage console can mount the studio same-origin without a second shell.
func TestUX01StudioStandaloneHandlerAndAPIHandler(t *testing.T) {
	tmp := t.TempDir()
	work := filepath.Join(tmp, "work")
	srv, err := New(Options{
		DefaultWorkDir: work,
		SettingsStore:  config.NewLocalSettingsStore(filepath.Join(tmp, "settings.json")),
	})
	if err != nil {
		t.Fatalf("studio.New: %v", err)
	}
	t.Cleanup(srv.Shutdown)

	// 1. Standalone Handler: page + static + API all work as before.
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	get := func(client *http.Client, base, path string) (int, http.Header, []byte) {
		t.Helper()
		resp, err := client.Get(base + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, resp.Header, raw
	}

	status, header, page := get(ts.Client(), ts.URL, "/")
	if status != http.StatusOK || !strings.Contains(string(page), "/static/") || !strings.Contains(strings.ToLower(header.Get("Content-Type")), "text/html") {
		t.Fatalf("standalone page: status=%d ct=%q len=%d", status, header.Get("Content-Type"), len(page))
	}
	// Pull the first referenced static asset from the page and confirm it is served.
	staticPath := ""
	if idx := strings.Index(string(page), "/static/"); idx >= 0 {
		rest := string(page)[idx:]
		if end := strings.IndexAny(rest, "\"'? "); end > 0 {
			staticPath = rest[:end]
		}
	}
	if staticPath == "" {
		t.Fatalf("standalone page has no /static/ asset reference")
	}
	status, _, staticBody := get(ts.Client(), ts.URL, staticPath)
	if status != http.StatusOK || len(staticBody) == 0 {
		t.Fatalf("standalone static %s: status=%d len=%d", staticPath, status, len(staticBody))
	}
	status, _, bootstrapRaw := get(ts.Client(), ts.URL, "/api/studio/bootstrap")
	if status != http.StatusOK || !strings.Contains(string(bootstrapRaw), `"ok":true`) {
		t.Fatalf("standalone bootstrap: status=%d body=%s", status, bootstrapRaw)
	}
	status, _, presetsRaw := get(ts.Client(), ts.URL, "/api/presets")
	if status != http.StatusOK {
		t.Fatalf("standalone presets: status=%d", status)
	}
	var presetsPayload struct {
		OK      bool             `json:"ok"`
		Presets []map[string]any `json:"presets"`
	}
	if err := json.Unmarshal(presetsRaw, &presetsPayload); err != nil || !presetsPayload.OK || len(presetsPayload.Presets) == 0 {
		t.Fatalf("standalone presets payload unexpected: %v %s", err, presetsRaw)
	}

	// 2. APIHandler: API and fragment assets only; there is no second page/shell.
	apiTS := httptest.NewServer(srv.APIHandler())
	t.Cleanup(apiTS.Close)

	status, header, _ = get(apiTS.Client(), apiTS.URL, "/")
	if status != http.StatusNotFound {
		t.Fatalf("APIHandler / must be 404, got %d", status)
	}
	if strings.Contains(strings.ToLower(header.Get("Content-Type")), "text/html") {
		t.Fatalf("APIHandler / must not return the studio HTML shell")
	}
	status, _, _ = get(apiTS.Client(), apiTS.URL, "/static/index.html")
	if status != http.StatusNotFound {
		t.Fatalf("APIHandler /static/... must be 404, got %d", status)
	}
	for _, token := range []string{"class=\"top\"", "/static/theme.js", "/static/app.js", "keySettingsBtn"} {
		if !strings.Contains(string(page), token) {
			t.Fatalf("standalone missing %q", token)
		}
	}
	for asset, tokens := range map[string][]string{
		"index.html": {"refShowcaseGrid", "refFileInput", "galleryGrid", "stageImage", "stagePromoteBtn", "runJobBtn"},
		"styles.css": {".studio-root[data-theme=", ".studio-root .top { display: none; }"},
		"app.js":     {"mountStudioCanvas", "media(item.thumb_url)", "refs/upload", "saveToAlbum(item)"},
	} {
		code, _, raw := get(apiTS.Client(), apiTS.URL, "/canvas/"+asset)
		if code != 200 || strings.Contains(string(raw), "<script") || strings.Contains(string(raw), "<iframe") {
			t.Fatalf("invalid canvas asset %s: %d", asset, code)
		}
		for _, token := range tokens {
			if !strings.Contains(string(raw), token) {
				t.Fatalf("%s missing %q", asset, token)
			}
		}
	}
	code, _, thumbs := get(apiTS.Client(), apiTS.URL, "/api/studio/ref-thumbs")
	var index map[string]json.RawMessage
	if code != 200 || json.Unmarshal(thumbs, &index) != nil {
		t.Fatal("thumbnail index unavailable")
	}
	for group, count := range map[string]int{"outfits": 18, "scenes": 24} {
		var items []struct {
			URL string `json:"thumb_url"`
		}
		if json.Unmarshal(index[group], &items) != nil || len(items) != count {
			t.Fatalf("%s: got %d thumbnails", group, len(items))
		}
		for _, item := range items {
			status, _, image := get(apiTS.Client(), apiTS.URL, item.URL)
			if status != 200 || len(image) == 0 {
				t.Fatalf("missing thumbnail %s", item.URL)
			}
		}
	}
	status, _, body := get(apiTS.Client(), apiTS.URL, "/api/studio/bootstrap")
	if status != http.StatusOK || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("APIHandler bootstrap: status=%d body=%s", status, body)
	}
	if strings.Contains(string(body), "<!doctype html") || strings.Contains(string(body), "<html") {
		t.Fatalf("APIHandler bootstrap leaked an HTML shell")
	}
	status, _, body = get(apiTS.Client(), apiTS.URL, "/api/presets")
	if status != http.StatusOK || !strings.Contains(string(body), "face_anchor") {
		t.Fatalf("APIHandler presets: status=%d body=%s", status, body)
	}
	// Gallery API is reachable and reports an empty work dir without creating a shell.
	status, _, body = get(apiTS.Client(), apiTS.URL, "/api/studio/gallery")
	if status != http.StatusOK || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("APIHandler gallery: status=%d body=%s", status, body)
	}
}
