package manage

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func makeValidPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeMultipartPackRequest(t *testing.T, targetURL string, zipBytes []byte, albumID string, includeFile bool) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if includeFile {
		fw, err := mw.CreateFormFile("file", "character-pack.zip")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(zipBytes); err != nil {
			t.Fatal(err)
		}
	}
	if albumID != "" {
		if err := mw.WriteField("album_id", albumID); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, targetURL, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func buildCustomZIP(t *testing.T, mutate func(zw *zip.Writer)) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	mutate(zw)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func countStagingEntries(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func makeStandardPackZIP(t *testing.T, pngDaily, pngTryOn []byte, withCameraID, withSceneID bool) []byte {
	t.Helper()
	dailyPhoto := packPhoto{
		File:          "photos/daily_001.png",
		Sha256:        sha256Hex(pngDaily),
		Purpose:       "daily",
		VisualSummary: "午后窗边自拍",
		MediaType:     "image",
	}
	if withCameraID {
		dailyPhoto.CameraID = "camera_001"
	}
	if withSceneID {
		dailyPhoto.SceneID = "scene_001"
	}
	tryOnPhoto := packPhoto{
		File:          "photos/try_on_001.png",
		Sha256:        sha256Hex(pngTryOn),
		Purpose:       "try_on",
		VisualSummary: "米色风衣对镜试穿",
		MediaType:     "image",
		OutfitID:      "outfit_001",
	}
	manifest := packManifest{
		SchemaVersion: 1,
		Profile:       "standard",
		Character:     packCharacter{DisplayName: "林晚"},
		Cover:         "photos/try_on_001.png",
		Photos:        []packPhoto{dailyPhoto, tryOnPhoto},
		References:    []any{},
	}
	mb, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	return buildCustomZIP(t, func(zw *zip.Writer) {
		w, _ := zw.Create("manifest.json")
		_, _ = w.Write(mb)
		pd, _ := zw.Create("photos/daily_001.png")
		_, _ = pd.Write(pngDaily)
		pt, _ := zw.Create("photos/try_on_001.png")
		_, _ = pt.Write(pngTryOn)
	})
}

type previewTestEnv struct {
	server     *Server
	handler    http.Handler
	stagingDir string
	origin     string
	session    *http.Cookie
	csrf       string

	mu            sync.Mutex
	sharingOn     bool
	genOn         bool
	r04Status     int
	r09Status     int
	r09Daily      []map[string]any
	r09TryOn      []map[string]any
	r09InvRev     string
	writeAttempts int
}

func newPreviewTestEnv(t *testing.T, ttl time.Duration, nowFn func() time.Time) *previewTestEnv {
	t.Helper()
	spaceID := "space-041c"
	charID := "ch_target"
	albumID := "alb_target"
	stagingDir := filepath.Join(t.TempDir(), "staging")

	env := &previewTestEnv{
		stagingDir: stagingDir,
		r04Status:  http.StatusOK,
		r09Status:  http.StatusOK,
		r09InvRev:  "inv_rev_1",
	}

	coreMux := http.NewServeMux()
	coreMux.HandleFunc("/v2/me", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"identity": map[string]any{
					"type":       "admin",
					"manager_id": testManagerID,
					"owner_id":   spaceID,
					"space_ids":  []string{spaceID},
				},
				"characters": []map[string]any{{
					"revision": 1, "character_id": charID,
					"space_id":     spaceID,
					"display_name": "林晚",
					"album_id":     albumID,
				}},
				"bindings":    []any{},
				"next_cursor": "",
			},
		})
	})
	coreMux.HandleFunc("/v2/characters/"+charID+"/album", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			env.mu.Lock()
			env.writeAttempts++
			env.mu.Unlock()
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		env.mu.Lock()
		st := env.r04Status
		sh := env.sharingOn
		gn := env.genOn
		env.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if st != http.StatusOK {
			w.WriteHeader(st)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "core_error"}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"active_grant_count": 1, "effective": map[string]any{"generation": map[string]any{"available": true}}, "configured": map[string]any{
					"sharing":    map[string]any{"enabled": sh},
					"generation": map[string]any{"agent_enabled": gn},
				},
			},
		})
	})
	coreMux.HandleFunc("/v2/albums/"+albumID+"/photos/search", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Projection string `json:"projection"`
			Purpose    string `json:"purpose"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		env.mu.Lock()
		st := env.r09Status
		inv := env.r09InvRev
		var items []map[string]any
		if body.Purpose == "daily" {
			items = env.r09Daily
		} else if body.Purpose == "try_on" {
			items = env.r09TryOn
		}
		env.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if st != http.StatusOK {
			w.WriteHeader(st)
			code := "core_error"
			if st == http.StatusConflict {
				code = "album_changed"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code}})
			return
		}
		if items == nil {
			items = []map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"projection":         "character_pack",
				"items":              items,
				"next_cursor":        "",
				"inventory_revision": inv,
			},
		})
	})
	coreMux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			env.mu.Lock()
			env.writeAttempts++
			env.mu.Unlock()
		}
		w.WriteHeader(http.StatusNotFound)
	})
	coreSrv := httptest.NewServer(coreMux)
	t.Cleanup(coreSrv.Close)

	dir := t.TempDir()
	managerFile := filepath.Join(dir, "v2_manager.local.json")
	installationsFile := filepath.Join(dir, "manage_installations.json")
	writeJSON(t, managerFile, map[string]any{
		"manager_id": testManagerID, "space_id": spaceID,
		"token_env": "TEST_MANAGE_MANAGER_TOKEN", "token": testManagerToken,
	})
	writeJSON(t, installationsFile, InstallationsFile{Installations: []Installation{{
		InstanceID: testInstanceID, CoreBaseURL: coreSrv.URL, SpaceID: spaceID, InstanceSecret: testInstanceSecret,
	}}})
	cfg := &Config{
		Listen:                "127.0.0.1:18999",
		PublicBaseURL:         "http://127.0.0.1:18999",
		CoreBaseURL:           coreSrv.URL,
		SpaceID:               spaceID,
		ManagerCredentialFile: managerFile,
		InstallationsFile:     installationsFile,
	}
	srv, err := New(cfg, Options{
		Now:               nowFn,
		CoreHTTPClient:    coreSrv.Client(),
		PreviewStagingDir: stagingDir,
		PreviewTTL:        ttl,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.packPreviews.stop)
	sid, snap, err := srv.sessions.create(testInstanceID, spaceID, coreSrv.URL, srv.now())
	if err != nil {
		t.Fatal(err)
	}
	env.server = srv
	env.handler = srv.Handler()
	env.origin = cfg.PublicBaseURL
	env.session = &http.Cookie{Name: manageCookieName, Value: sid}
	env.csrf = snap.csrf
	return env
}

func (e *previewTestEnv) doPreview(t *testing.T, zipBytes []byte, albumID string, includeFile bool) *httptest.ResponseRecorder {
	t.Helper()
	req := makeMultipartPackRequest(t, e.origin+"/manage/api/character-packs/preview", zipBytes, albumID, includeFile)
	req.Host = strings.TrimPrefix(e.origin, "http://")
	req.AddCookie(e.session)
	req.Header.Set("Origin", e.origin)
	req.Header.Set("X-Tokilife-CSRF", e.csrf)
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func TestCharacterPackPreviewAuthAndCSRF(t *testing.T) {
	env := newPreviewTestEnv(t, 15*time.Minute, nil)
	pngA := makeValidPNG(t, 8, 8, color.RGBA{R: 100, G: 120, B: 140, A: 255})
	zipBytes := makeStandardPackZIP(t, pngA, pngA, false, false)

	// Unauthenticated -> 401
	req := makeMultipartPackRequest(t, env.origin+"/manage/api/character-packs/preview", zipBytes, "", true)
	req.Host = strings.TrimPrefix(env.origin, "http://")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", rec.Code)
	}

	// Missing CSRF -> 403
	req2 := makeMultipartPackRequest(t, env.origin+"/manage/api/character-packs/preview", zipBytes, "", true)
	req2.Host = strings.TrimPrefix(env.origin, "http://")
	req2.AddCookie(env.session)
	req2.Header.Set("Origin", env.origin)
	rec2 := httptest.NewRecorder()
	env.handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 missing csrf, got %d", rec2.Code)
	}

	// Wrong Origin -> 403
	req3 := makeMultipartPackRequest(t, env.origin+"/manage/api/character-packs/preview", zipBytes, "", true)
	req3.Host = strings.TrimPrefix(env.origin, "http://")
	req3.AddCookie(env.session)
	req3.Header.Set("Origin", "http://evil.example")
	req3.Header.Set("X-Tokilife-CSRF", env.csrf)
	rec3 := httptest.NewRecorder()
	env.handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusForbidden {
		t.Fatalf("expected 403 bad origin, got %d", rec3.Code)
	}

	// Cross-space / unknown album_id -> 404
	rec4 := env.doPreview(t, zipBytes, "alb_other_space", true)
	if rec4.Code != http.StatusNotFound {
		t.Fatalf("expected 404 unknown album, got %d body=%s", rec4.Code, rec4.Body.String())
	}

	if n := countStagingEntries(t, env.stagingDir); n != 0 {
		t.Fatalf("expected 0 staging leftovers, got %d", n)
	}
}

func TestW3IPackKindValidation(t *testing.T) {
	for _, c := range []struct{ purpose, kind string }{{"daily", "face"}, {"try_on", "character_art"}, {"reference", ""}, {"reference", "scene_camera"}} {
		p := packPhoto{Purpose: c.purpose, ReferenceKind: c.kind, File: "photos/a.png", MediaType: "image", VisualSummary: "图", Sha256: strings.Repeat("a", 64), OutfitID: "o"}
		raw, err := json.Marshal(packManifest{SchemaVersion: 1, Profile: "standard", Character: packCharacter{DisplayName: "小蓝"}, Cover: p.File, Photos: []packPhoto{p}, References: []any{}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseAndValidateManifest(raw); err == nil {
			t.Fatalf("accepted invalid reference metadata: %+v", c)
		}
	}
	index := buildInventoryReconcileIndex([]r09ProjectionItem{{Purpose: "reference", ReferenceKind: "face", Availability: "current", Sha256: "same"}})
	if action, _ := index.classify(packPhoto{Purpose: "reference", ReferenceKind: "character_art", Sha256: "same"}); action != "conflict" {
		t.Fatal(action)
	}
}

func TestCharacterPackPreviewValidation422(t *testing.T) {
	env := newPreviewTestEnv(t, 15*time.Minute, nil)
	pngA := makeValidPNG(t, 8, 8, color.RGBA{R: 50, G: 100, B: 150, A: 255})
	shaA := sha256Hex(pngA)

	validManifestBytes := func(m map[string]any) []byte {
		b, _ := json.Marshal(m)
		return b
	}
	baseManifest := func() map[string]any {
		return map[string]any{
			"schema_version": 1,
			"profile":        "standard",
			"character":      map[string]any{"display_name": "林晚"},
			"cover":          "photos/daily_001.png",
			"photos": []map[string]any{{
				"file":           "photos/daily_001.png",
				"sha256":         shaA,
				"purpose":        "daily",
				"visual_summary": "自拍",
				"media_type":     "image",
			}},
			"references": []any{},
		}
	}

	cases := []struct {
		name     string
		wantCode string
		zipData  []byte
	}{
		{
			name:     "corrupted zip",
			wantCode: "invalid_pack",
			zipData:  []byte("not a zip archive at all"),
		},
		{
			name:     "zip slip dotdot",
			wantCode: "invalid_pack",
			zipData: buildCustomZIP(t, func(zw *zip.Writer) {
				w, _ := zw.Create("manifest.json")
				_, _ = w.Write(validManifestBytes(baseManifest()))
				p, _ := zw.Create("photos/daily_001.png")
				_, _ = p.Write(pngA)
				e, _ := zw.Create("../evil.txt")
				_, _ = e.Write([]byte("x"))
			}),
		},
		{
			name:     "zip slip absolute path",
			wantCode: "invalid_pack",
			zipData: buildCustomZIP(t, func(zw *zip.Writer) {
				w, _ := zw.Create("/etc/passwd")
				_, _ = w.Write([]byte("x"))
			}),
		},
		{
			name:     "zip slip backslash",
			wantCode: "invalid_pack",
			zipData: buildCustomZIP(t, func(zw *zip.Writer) {
				w, _ := zw.Create(`photos\daily_001.png`)
				_, _ = w.Write(pngA)
			}),
		},
		{
			name:     "symlink entry",
			wantCode: "invalid_pack",
			zipData: buildCustomZIP(t, func(zw *zip.Writer) {
				hdr := &zip.FileHeader{Name: "photos/link.png", Method: zip.Store}
				hdr.SetMode(fs.ModeSymlink | 0o777)
				w, _ := zw.CreateHeader(hdr)
				_, _ = w.Write([]byte("/etc/passwd"))
			}),
		},
		{
			name:     "duplicate case-colliding entries",
			wantCode: "invalid_pack",
			zipData: buildCustomZIP(t, func(zw *zip.Writer) {
				w, _ := zw.Create("manifest.json")
				_, _ = w.Write(validManifestBytes(baseManifest()))
				p1, _ := zw.Create("photos/daily_001.png")
				_, _ = p1.Write(pngA)
				p2, _ := zw.Create("photos/Daily_001.png")
				_, _ = p2.Write(pngA)
			}),
		},
		{
			name:     "references directory rejected",
			wantCode: "invalid_pack",
			zipData: buildCustomZIP(t, func(zw *zip.Writer) {
				w, _ := zw.Create("manifest.json")
				_, _ = w.Write(validManifestBytes(baseManifest()))
				p, _ := zw.Create("photos/daily_001.png")
				_, _ = p.Write(pngA)
				r, _ := zw.Create("references/identity.png")
				_, _ = r.Write(pngA)
			}),
		},
		{
			name:     "undeclared orphan file rejected",
			wantCode: "invalid_pack",
			zipData: buildCustomZIP(t, func(zw *zip.Writer) {
				w, _ := zw.Create("manifest.json")
				_, _ = w.Write(validManifestBytes(baseManifest()))
				p, _ := zw.Create("photos/daily_001.png")
				_, _ = p.Write(pngA)
				o, _ := zw.Create("photos/orphan.png")
				_, _ = o.Write(pngA)
			}),
		},
		{
			name:     "non-empty references array rejected",
			wantCode: "invalid_pack",
			zipData: buildCustomZIP(t, func(zw *zip.Writer) {
				m := baseManifest()
				m["references"] = []any{map[string]any{"file": "references/id.png"}}
				w, _ := zw.Create("manifest.json")
				_, _ = w.Write(validManifestBytes(m))
				p, _ := zw.Create("photos/daily_001.png")
				_, _ = p.Write(pngA)
			}),
		},
		{
			name:     "profile full unsupported_profile",
			wantCode: "unsupported_profile",
			zipData: buildCustomZIP(t, func(zw *zip.Writer) {
				m := baseManifest()
				m["profile"] = "full"
				w, _ := zw.Create("manifest.json")
				_, _ = w.Write(validManifestBytes(m))
				p, _ := zw.Create("photos/daily_001.png")
				_, _ = p.Write(pngA)
			}),
		},
		{
			name:     "invalid schema_version",
			wantCode: "invalid_argument",
			zipData: buildCustomZIP(t, func(zw *zip.Writer) {
				m := baseManifest()
				m["schema_version"] = 2
				w, _ := zw.Create("manifest.json")
				_, _ = w.Write(validManifestBytes(m))
				p, _ := zw.Create("photos/daily_001.png")
				_, _ = p.Write(pngA)
			}),
		},
		{
			name:     "try_on missing outfit_id",
			wantCode: "invalid_argument",
			zipData: buildCustomZIP(t, func(zw *zip.Writer) {
				m := baseManifest()
				m["photos"] = []map[string]any{{
					"file":           "photos/daily_001.png",
					"sha256":         shaA,
					"purpose":        "try_on",
					"visual_summary": "试穿",
					"media_type":     "image",
				}}
				w, _ := zw.Create("manifest.json")
				_, _ = w.Write(validManifestBytes(m))
				p, _ := zw.Create("photos/daily_001.png")
				_, _ = p.Write(pngA)
			}),
		},
		{
			name:     "cover not in photos",
			wantCode: "invalid_pack",
			zipData: buildCustomZIP(t, func(zw *zip.Writer) {
				m := baseManifest()
				m["cover"] = "https://example.com/evil.png"
				w, _ := zw.Create("manifest.json")
				_, _ = w.Write(validManifestBytes(m))
				p, _ := zw.Create("photos/daily_001.png")
				_, _ = p.Write(pngA)
			}),
		},
		{
			name:     "svg disguised as png",
			wantCode: "invalid_pack",
			zipData: buildCustomZIP(t, func(zw *zip.Writer) {
				fake := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
				m := baseManifest()
				m["photos"] = []map[string]any{{
					"file":           "photos/daily_001.png",
					"sha256":         sha256Hex(fake),
					"purpose":        "daily",
					"visual_summary": "伪装图",
					"media_type":     "image",
				}}
				w, _ := zw.Create("manifest.json")
				_, _ = w.Write(validManifestBytes(m))
				p, _ := zw.Create("photos/daily_001.png")
				_, _ = p.Write(fake)
			}),
		},
		{
			name:     "sha256 mismatch",
			wantCode: "invalid_pack",
			zipData: buildCustomZIP(t, func(zw *zip.Writer) {
				m := baseManifest()
				m["photos"] = []map[string]any{{
					"file":           "photos/daily_001.png",
					"sha256":         strings.Repeat("0", 64),
					"purpose":        "daily",
					"visual_summary": "摘要不符",
					"media_type":     "image",
				}}
				w, _ := zw.Create("manifest.json")
				_, _ = w.Write(validManifestBytes(m))
				p, _ := zw.Create("photos/daily_001.png")
				_, _ = p.Write(pngA)
			}),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := env.doPreview(t, tc.zipData, "", true)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("expected 422, got %d body=%s", rec.Code, rec.Body.String())
			}
			var body manageErrorBody
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("invalid error json: %v", err)
			}
			if body.Error.Code != tc.wantCode {
				t.Fatalf("expected code %q, got %q", tc.wantCode, body.Error.Code)
			}
			if n := countStagingEntries(t, env.stagingDir); n != 0 {
				t.Fatalf("expected 0 staging files after rejection, got %d", n)
			}
		})
	}
}

func TestCharacterPackPreviewLimits413(t *testing.T) {
	env := newPreviewTestEnv(t, 15*time.Minute, nil)
	pngA := makeValidPNG(t, 8, 8, color.RGBA{R: 10, G: 20, B: 30, A: 255})

	// 1. Entry count limit (> maxPackEntries)
	t.Run("too many entries", func(t *testing.T) {
		zipData := buildCustomZIP(t, func(zw *zip.Writer) {
			for i := 0; i <= maxPackEntries; i++ {
				w, _ := zw.Create(fmt.Sprintf("photos/f_%04d.png", i))
				_, _ = w.Write([]byte("x"))
			}
		})
		rec := env.doPreview(t, zipData, "", true)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413 for too many entries, got %d body=%s", rec.Code, rec.Body.String())
		}
		if n := countStagingEntries(t, env.stagingDir); n != 0 {
			t.Fatalf("expected 0 staging leftovers, got %d", n)
		}
	})

	// 2. Single uncompressed file limit (compression bomb: zeros > 20 MiB)
	t.Run("single file uncompressed bomb", func(t *testing.T) {
		bomb := bytes.Repeat([]byte{0}, int(maxPackSingleFileBytes)+1)
		zipData := buildCustomZIP(t, func(zw *zip.Writer) {
			m, _ := json.Marshal(packManifest{
				SchemaVersion: 1,
				Profile:       "standard",
				Character:     packCharacter{DisplayName: "炸弹"},
				Cover:         "photos/daily_001.png",
				Photos: []packPhoto{{
					File:          "photos/daily_001.png",
					Sha256:        sha256Hex(pngA),
					Purpose:       "daily",
					VisualSummary: "test",
					MediaType:     "image",
				}},
				References: []any{},
			})
			mw, _ := zw.Create("manifest.json")
			_, _ = mw.Write(m)
			pw, _ := zw.Create("photos/daily_001.png")
			_, _ = pw.Write(bomb)
		})
		rec := env.doPreview(t, zipData, "", true)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413 for uncompressed bomb, got %d body=%s", rec.Code, rec.Body.String())
		}
		if n := countStagingEntries(t, env.stagingDir); n != 0 {
			t.Fatalf("expected 0 staging leftovers, got %d", n)
		}
	})

	// 3. Oversized image pixel dimensions (9000x1 PNG)
	t.Run("oversized pixel dimensions", func(t *testing.T) {
		widePNG := makeValidPNG(t, maxPackImageWidth+1, 1, color.RGBA{R: 255, G: 0, B: 0, A: 255})
		zipData := buildCustomZIP(t, func(zw *zip.Writer) {
			m, _ := json.Marshal(packManifest{
				SchemaVersion: 1,
				Profile:       "standard",
				Character:     packCharacter{DisplayName: "巨图"},
				Cover:         "photos/daily_001.png",
				Photos: []packPhoto{{
					File:          "photos/daily_001.png",
					Sha256:        sha256Hex(widePNG),
					Purpose:       "daily",
					VisualSummary: "超宽图",
					MediaType:     "image",
				}},
				References: []any{},
			})
			mw, _ := zw.Create("manifest.json")
			_, _ = mw.Write(m)
			pw, _ := zw.Create("photos/daily_001.png")
			_, _ = pw.Write(widePNG)
		})
		rec := env.doPreview(t, zipData, "", true)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413 for oversized image, got %d body=%s", rec.Code, rec.Body.String())
		}
		if n := countStagingEntries(t, env.stagingDir); n != 0 {
			t.Fatalf("expected 0 staging leftovers, got %d", n)
		}
	})
}

func TestCharacterPackPreviewPolicyReconcileWarningsAndLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	env := newPreviewTestEnv(t, 10*time.Minute, func() time.Time { return now })

	pngDaily := makeValidPNG(t, 10, 10, color.RGBA{R: 120, G: 130, B: 140, A: 255})
	pngTryOn := makeValidPNG(t, 10, 10, color.RGBA{R: 200, G: 180, B: 160, A: 255})
	zipWithCam := makeStandardPackZIP(t, pngDaily, pngTryOn, true, true)
	zipClean := makeStandardPackZIP(t, pngDaily, pngTryOn, false, false)

	// A. No target album -> append_allowed/reason/duplicate/conflict strictly null
	recNoTarget := env.doPreview(t, zipWithCam, "", true)
	if recNoTarget.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", recNoTarget.Code, recNoTarget.Body.String())
	}
	var rawMap map[string]any
	if err := json.Unmarshal(recNoTarget.Body.Bytes(), &rawMap); err != nil {
		t.Fatal(err)
	}
	for _, nullField := range []string{"target_album_id", "append_allowed", "append_blocked_reason", "duplicate_count", "conflict_count"} {
		val, exists := rawMap[nullField]
		if !exists || val != nil {
			t.Fatalf("expected %s to be explicit null, got exists=%v val=%v", nullField, exists, val)
		}
	}
	warnings, _ := rawMap["warnings"].([]any)
	if len(warnings) != 2 {
		t.Fatalf("expected 2 warnings (camera_id + scene_id), got %d: %#v", len(warnings), warnings)
	}
	previewID, _ := rawMap["preview_id"].(string)
	coverURL, _ := rawMap["cover_preview_url"].(string)
	if previewID == "" || coverURL == "" {
		t.Fatalf("missing preview_id or cover_preview_url")
	}

	// Cover route returns image with private, no-store and nosniff
	coverReq := httptest.NewRequest(http.MethodGet, env.origin+coverURL, nil)
	coverReq.Host = strings.TrimPrefix(env.origin, "http://")
	coverReq.AddCookie(env.session)
	coverRec := httptest.NewRecorder()
	env.handler.ServeHTTP(coverRec, coverReq)
	if coverRec.Code != http.StatusOK {
		t.Fatalf("expected 200 cover, got %d", coverRec.Code)
	}
	if cc := coverRec.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("unexpected Cache-Control: %q", cc)
	}
	if xcto := coverRec.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Fatalf("unexpected X-Content-Type-Options: %q", xcto)
	}

	// Cross-session access to cover and delete -> 404
	sid2, snap2, err := env.server.sessions.create(testInstanceID, "space-041c", env.server.coreBaseURL, env.server.now())
	if err != nil {
		t.Fatal(err)
	}
	photos := rawMap["photos"].([]any)
	if len(photos) != 2 {
		t.Fatal(photos)
	}
	for i, item := range photos {
		ph := item.(map[string]any)
		if status, exists := ph["status"]; !exists || status != nil || ph["index"] != float64(i) || ph["purpose"] != []string{"daily", "try_on"}[i] || ph["media_type"] != "image" || ph["visual_summary"] == "" || len(ph) != 5 {
			t.Fatal(ph)
		}
	}
	photoGET := func(id, index string, cookie *http.Cookie, want int) {
		req := httptest.NewRequest("GET", env.origin+"/manage/api/character-packs/previews/"+id+"/photos/"+index, nil)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rr := httptest.NewRecorder()
		env.handler.ServeHTTP(rr, req)
		// Unauthenticated requests terminate in the shared session middleware before routing.
		cacheControl := "private, no-store"
		if want == http.StatusUnauthorized {
			cacheControl = "no-store"
		}
		if rr.Header().Get("Cache-Control") != cacheControl || rr.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Error(rr.Header())
		}
		if rr.Code != want {
			t.Errorf("photo %s want %d got %d", index, want, rr.Code)
		}
		if want == 200 && (!bytes.Equal(rr.Body.Bytes(), pngTryOn) || rr.Header().Get("Content-Type") != "image/png") {
			t.Error("wrong photo or headers")
		}
	}
	photoGET(previewID, "1", nil, 401)
	photoGET(previewID, "1", &http.Cookie{Name: manageCookieName, Value: sid2}, 404)
	for _, bad := range []string{"-1", "2", "x", "01", "+1"} {
		photoGET(previewID, bad, env.session, 404)
	}
	ps := env.server.packPreviews
	ps.mu.Lock()
	owner := ps.items[previewID].OwnerKey
	space := ps.items[previewID].SpaceID
	ps.mu.Unlock()
	if _, _, status := ps.readPhoto(previewID, owner, "another-space", 1); status != 404 {
		t.Fatal(status)
	}
	if _, ok := ps.acquireForOwner(previewID, owner, space); !ok {
		t.Fatal("lease")
	}
	var readers sync.WaitGroup
	for i := 0; i < 6; i++ {
		readers.Add(1)
		go func() { defer readers.Done(); photoGET(previewID, "1", env.session, 200) }()
	}
	ps.mu.Lock()
	ps.cleanupExpiredLocked(ps.now())
	ps.mu.Unlock()
	ps.releaseForOwner(previewID, owner, space, false, true)
	readers.Wait()
	otherCoverReq := httptest.NewRequest(http.MethodGet, env.origin+coverURL, nil)
	otherCoverReq.Host = strings.TrimPrefix(env.origin, "http://")
	otherCoverReq.AddCookie(&http.Cookie{Name: manageCookieName, Value: sid2})
	otherCoverRec := httptest.NewRecorder()
	env.handler.ServeHTTP(otherCoverRec, otherCoverReq)
	if otherCoverRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-session cover read, got %d", otherCoverRec.Code)
	}
	otherDelReq := httptest.NewRequest(http.MethodDelete, env.origin+"/manage/api/character-packs/previews/"+previewID, nil)
	otherDelReq.Host = strings.TrimPrefix(env.origin, "http://")
	otherDelReq.AddCookie(&http.Cookie{Name: manageCookieName, Value: sid2})
	otherDelReq.Header.Set("Origin", env.origin)
	otherDelReq.Header.Set("X-Tokilife-CSRF", snap2.csrf)
	otherDelRec := httptest.NewRecorder()
	env.handler.ServeHTTP(otherDelRec, otherDelReq)
	if otherDelRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-session delete, got %d", otherDelRec.Code)
	}

	// Delete preview cleans up staging directory
	delReq := httptest.NewRequest(http.MethodDelete, env.origin+"/manage/api/character-packs/previews/"+previewID, nil)
	delReq.Host = strings.TrimPrefix(env.origin, "http://")
	delReq.AddCookie(env.session)
	delReq.Header.Set("Origin", env.origin)
	delReq.Header.Set("X-Tokilife-CSRF", env.csrf)
	delRec := httptest.NewRecorder()
	env.handler.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("expected 200 delete, got %d", delRec.Code)
	}
	if n := countStagingEntries(t, env.stagingDir); n != 0 {
		t.Fatalf("expected 0 staging files after delete, got %d", n)
	}

	// B. Policy flags matrix (R04) + reconciliation (R09)
	env.mu.Lock()
	env.r09Daily = []map[string]any{
		{
			"photo_id": "ph_dup", "version_id": "v1", "revision": 1,
			"purpose": "daily", "sha256": sha256Hex(pngDaily), "availability": "current",
		},
	}
	env.r09TryOn = []map[string]any{
		{
			"photo_id": "ph_revoked", "version_id": "v2", "revision": 2,
			"purpose": "try_on", "sha256": sha256Hex(pngTryOn), "availability": "removed",
		},
	}
	env.mu.Unlock()

	policyCases := []struct {
		name        string
		sharing     bool
		gen         bool
		wantAllowed bool
		wantReason  string
	}{
		{"sharing_only", true, false, false, "sharing_enabled"},
		{"gen_only", false, true, false, "generation_enabled"},
		{"both", true, true, false, "both_enabled"},
		{"both_off", false, false, true, ""},
	}
	for _, tc := range policyCases {
		t.Run("policy_"+tc.name, func(t *testing.T) {
			env.mu.Lock()
			env.sharingOn = tc.sharing
			env.genOn = tc.gen
			env.mu.Unlock()
			rec := env.doPreview(t, zipClean, "alb_target", true)
			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
			}
			var resp packPreviewResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if resp.AppendAllowed == nil || *resp.AppendAllowed != tc.wantAllowed {
				t.Fatalf("want append_allowed=%v, got %v", tc.wantAllowed, resp.AppendAllowed)
			}
			if tc.wantReason == "" {
				if resp.AppendBlockedReason != nil {
					t.Fatalf("want nil blocked reason, got %v", *resp.AppendBlockedReason)
				}
			} else if resp.AppendBlockedReason == nil || *resp.AppendBlockedReason != tc.wantReason {
				t.Fatalf("want blocked reason %q, got %v", tc.wantReason, resp.AppendBlockedReason)
			}
			if len(resp.Photos) != 2 || *resp.Photos[0].Status != "duplicate" || *resp.Photos[1].Status != "conflict" {
				t.Fatal(resp.Photos)
			}
			if resp.DuplicateCount == nil || *resp.DuplicateCount != 1 {
				t.Fatalf("want duplicate_count=1, got %v", resp.DuplicateCount)
			}
			if resp.ConflictCount == nil || *resp.ConflictCount != 1 {
				t.Fatalf("want conflict_count=1 (removed), got %v", resp.ConflictCount)
			}
			if len(resp.Warnings) != 0 {
				t.Fatalf("expected 0 warnings for clean pack, got %#v", resp.Warnings)
			}
		})
	}

	// C. Revoked takes precedence even if same-purpose current exists
	t.Run("removed_priority_and_cross_purpose", func(t *testing.T) {
		env.mu.Lock()
		env.sharingOn = false
		env.genOn = false
		env.r09Daily = []map[string]any{
			{"photo_id": "p1", "version_id": "v1", "revision": 1, "purpose": "daily", "sha256": sha256Hex(pngDaily), "availability": "current"},
			{"photo_id": "p2", "version_id": "v2", "revision": 2, "purpose": "daily", "sha256": sha256Hex(pngDaily), "availability": "removed"},
			// Cross-purpose match for try_on photo in daily
			{"photo_id": "p3", "version_id": "v3", "revision": 1, "purpose": "daily", "sha256": sha256Hex(pngTryOn), "availability": "current"},
		}
		env.r09TryOn = nil
		env.mu.Unlock()
		rec := env.doPreview(t, zipClean, "alb_target", true)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		var resp packPreviewResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if *resp.DuplicateCount != 0 || *resp.ConflictCount != 2 {
			t.Fatalf("expected dup=0 conflict=2, got dup=%d conflict=%d", *resp.DuplicateCount, *resp.ConflictCount)
		}
	})

	// D. R04 or R09 failure fails closed (never allows append)
	t.Run("r04_fail_closed", func(t *testing.T) {
		env.mu.Lock()
		env.r04Status = http.StatusInternalServerError
		env.mu.Unlock()
		defer func() {
			env.mu.Lock()
			env.r04Status = http.StatusOK
			env.mu.Unlock()
		}()
		rec := env.doPreview(t, zipClean, "alb_target", true)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("expected 502 when R04 fails, got %d", rec.Code)
		}
	})

	t.Run("r09_album_changed_fail_closed", func(t *testing.T) {
		env.mu.Lock()
		env.r09Status = http.StatusConflict
		env.mu.Unlock()
		defer func() {
			env.mu.Lock()
			env.r09Status = http.StatusOK
			env.mu.Unlock()
		}()
		rec := env.doPreview(t, zipClean, "alb_target", true)
		if rec.Code != http.StatusConflict {
			t.Fatalf("expected 409 when R09 reports album_changed, got %d", rec.Code)
		}
	})

	// E. TTL expiration cleans up staged files automatically
	t.Run("ttl_expiry_cleanup", func(t *testing.T) {
		rec := env.doPreview(t, zipClean, "", true)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		var resp packPreviewResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		now = now.Add(11 * time.Minute)
		ps.mu.Lock()
		ps.cleanupExpiredLocked(now)
		ps.mu.Unlock()
		photoGET(resp.PreviewID, "1", env.session, 410)
		coverReq := httptest.NewRequest(http.MethodGet, env.origin+resp.CoverPreviewURL, nil)
		coverReq.Host = strings.TrimPrefix(env.origin, "http://")
		coverReq.AddCookie(env.session)
		coverRec := httptest.NewRecorder()
		env.handler.ServeHTTP(coverRec, coverReq)
		if coverRec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 after TTL expiry, got %d", coverRec.Code)
		}
	})

	// F. Zero writes to Core throughout preview lifecycle
	env.mu.Lock()
	writes := env.writeAttempts
	env.mu.Unlock()
	if writes != 0 {
		t.Fatalf("expected 0 Core write attempts, got %d", writes)
	}
	_ = io.Discard
}

func TestCharacterPackRoundTripFrom041BExport(t *testing.T) {
	// Export a real standard pack via 041-B handler, then feed it directly into 041-C preview.
	spaceID := "space-rt"
	charID := "ch_rt"
	albumID := "alb_rt"
	jpgRaw := makeTestJPEGWithPrivacy(t)
	pngRaw := makeValidPNG(t, 12, 12, color.RGBA{R: 20, G: 180, B: 90, A: 255})

	coreMux := http.NewServeMux()
	coreMux.HandleFunc("/v2/me", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"identity": map[string]any{
					"type": "admin", "manager_id": testManagerID, "owner_id": spaceID, "space_ids": []string{spaceID},
				},
				"characters": []map[string]any{{
					"revision": 1, "character_id": charID, "space_id": spaceID, "display_name": "林晚", "album_id": albumID,
				}},
				"bindings": []any{}, "next_cursor": "",
			},
		})
	})
	coreMux.HandleFunc("/v2/albums/"+albumID+"/photos/search", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Purpose string `json:"purpose"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		items := []map[string]any{}
		if body.Purpose == "daily" {
			items = append(items, map[string]any{
				"photo_id": "ph_d1", "version_id": "ver_d1", "revision": 1, "purpose": "daily",
				"sha256": sha256Hex(jpgRaw), "availability": "current",
				"visual_summary": "日常自拍", "media_type": "image",
				"camera_id": "cam_internal_1",
			})
		} else if body.Purpose == "try_on" {
			items = append(items, map[string]any{
				"photo_id": "ph_t1", "version_id": "ver_t1", "revision": 1, "purpose": "try_on",
				"sha256": sha256Hex(pngRaw), "availability": "current",
				"visual_summary": "对镜试穿", "media_type": "image",
				"outfit_id": "outfit_internal_1",
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"projection": "character_pack", "items": items, "next_cursor": "", "inventory_revision": "inv_rt_1",
			},
		})
	})
	coreMux.HandleFunc("/v2/albums/"+albumID+"/photos/ver_d1/media", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpgRaw)
	})
	coreMux.HandleFunc("/v2/albums/"+albumID+"/photos/ver_t1/media", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngRaw)
	})
	coreSrv := httptest.NewServer(coreMux)
	t.Cleanup(coreSrv.Close)

	dir := t.TempDir()
	managerFile := filepath.Join(dir, "v2_manager.local.json")
	installationsFile := filepath.Join(dir, "manage_installations.json")
	writeJSON(t, managerFile, map[string]any{
		"manager_id": testManagerID, "space_id": spaceID,
		"token_env": "TEST_MANAGE_MANAGER_TOKEN", "token": testManagerToken,
	})
	writeJSON(t, installationsFile, InstallationsFile{Installations: []Installation{{
		InstanceID: testInstanceID, CoreBaseURL: coreSrv.URL, SpaceID: spaceID, InstanceSecret: testInstanceSecret,
	}}})
	cfg := &Config{
		Listen:                "127.0.0.1:18998",
		PublicBaseURL:         "http://127.0.0.1:18998",
		CoreBaseURL:           coreSrv.URL,
		SpaceID:               spaceID,
		ManagerCredentialFile: managerFile,
		InstallationsFile:     installationsFile,
	}
	stagingDir := filepath.Join(t.TempDir(), "rt-staging")
	srv, err := New(cfg, Options{
		CoreHTTPClient:    coreSrv.Client(),
		PreviewStagingDir: stagingDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.packPreviews.stop)
	handler := srv.Handler()
	sid, snap, err := srv.sessions.create(testInstanceID, spaceID, coreSrv.URL, srv.now())
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: manageCookieName, Value: sid}
	csrf := snap.csrf
	host := strings.TrimPrefix(cfg.PublicBaseURL, "http://")

	// Export via 041-B
	expReq := httptest.NewRequest(http.MethodGet, cfg.PublicBaseURL+"/manage/api/albums/"+albumID+"/character-pack", nil)
	expReq.Host = host
	expReq.AddCookie(cookie)
	expRec := httptest.NewRecorder()
	handler.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK {
		t.Fatalf("041-B export failed: %d %s", expRec.Code, expRec.Body.String())
	}

	// Preview via 041-C
	prevReq := makeMultipartPackRequest(t, cfg.PublicBaseURL+"/manage/api/character-packs/preview", expRec.Body.Bytes(), "", true)
	prevReq.Host = host
	prevReq.AddCookie(cookie)
	prevReq.Header.Set("Origin", cfg.PublicBaseURL)
	prevReq.Header.Set("X-Tokilife-CSRF", csrf)
	prevRec := httptest.NewRecorder()
	handler.ServeHTTP(prevRec, prevReq)
	if prevRec.Code != http.StatusOK {
		t.Fatalf("041-C roundtrip preview failed: %d %s", prevRec.Code, prevRec.Body.String())
	}
	var resp packPreviewResponse
	if err := json.Unmarshal(prevRec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.DisplayName != "林晚" || resp.DailyCount != 1 || resp.TryOnCount != 1 || resp.TotalCount != 2 {
		t.Fatalf("unexpected roundtrip counts: %+v", resp)
	}
	if len(resp.Warnings) != 1 || resp.Warnings[0].Code != "camera_id_not_writable" {
		t.Fatalf("expected camera_id_not_writable warning, got %#v", resp.Warnings)
	}
}

// makePNGHeaderOnly builds a valid PNG signature + IHDR chunk with arbitrary dimensions
// without allocating a huge pixel buffer (for fast total-pixel-limit 413 testing).
func makePNGHeaderOnly(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'})
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 6 // RGBA
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], 13)
	buf.Write(lenBuf[:])
	buf.WriteString("IHDR")
	buf.Write(ihdr[:])
	crc := crc32.NewIEEE()
	crc.Write([]byte("IHDR"))
	crc.Write(ihdr[:])
	binary.BigEndian.PutUint32(lenBuf[:], crc.Sum32())
	buf.Write(lenBuf[:])
	return buf.Bytes()
}

func TestCharacterPackPreviewB05AdditionalCoverage(t *testing.T) {
	pngDaily := makeValidPNG(t, 10, 10, color.RGBA{R: 120, G: 130, B: 140, A: 255})
	pngTryOn := makeValidPNG(t, 10, 10, color.RGBA{R: 200, G: 180, B: 160, A: 255})

	// (a) 413 paths: upload size limit, total uncompressed limit, total pixel limit.
	t.Run("413_upload_size_limit", func(t *testing.T) {
		dir := t.TempDir()
		dst := filepath.Join(dir, "oversize.zip")
		// Stream a synthetic reader slightly larger than maxPackUploadBytes without allocating 128 MiB in RAM.
		src := io.LimitReader(zeroReader{}, maxPackUploadBytes+1)
		_, _, err := writeLimitedFileWithSHA256(dst, src, maxPackUploadBytes)
		if err != errSizeLimitExceeded {
			t.Fatalf("expected errSizeLimitExceeded, got %v", err)
		}
		if n := countStagingEntries(t, dir); n != 0 {
			t.Fatalf("expected 0 leftovers after upload size rejection, got %d", n)
		}
	})

	t.Run("413_total_uncompressed_limit", func(t *testing.T) {
		env := newPreviewTestEnv(t, 15*time.Minute, nil)
		// 14 files x 19 MiB = 266 MiB > 256 MiB maxPackTotalUncompressedBytes (each < 20 MiB single-file limit).
		const fileCount = 14
		const eachSize = 19 << 20
		chunk := bytes.Repeat([]byte{0}, 1<<20)
		zipData := buildCustomZIP(t, func(zw *zip.Writer) {
			photos := make([]packPhoto, 0, fileCount)
			for i := 0; i < fileCount; i++ {
				photos = append(photos, packPhoto{
					File:          fmt.Sprintf("photos/d_%02d.png", i),
					Sha256:        sha256Hex(pngDaily),
					Purpose:       "daily",
					VisualSummary: "bomb",
					MediaType:     "image",
				})
			}
			m, _ := json.Marshal(packManifest{
				SchemaVersion: 1, Profile: "standard", Character: packCharacter{DisplayName: "总量炸弹"},
				Cover: "photos/d_00.png", Photos: photos, References: []any{},
			})
			mw, _ := zw.Create("manifest.json")
			_, _ = mw.Write(m)
			for i := 0; i < fileCount; i++ {
				pw, _ := zw.Create(fmt.Sprintf("photos/d_%02d.png", i))
				for written := 0; written < eachSize; written += len(chunk) {
					_, _ = pw.Write(chunk)
				}
			}
		})
		rec := env.doPreview(t, zipData, "", true)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413 for total uncompressed limit, got %d body=%s", rec.Code, rec.Body.String())
		}
		if n := countStagingEntries(t, env.stagingDir); n != 0 {
			t.Fatalf("expected 0 staging leftovers, got %d", n)
		}
	})

	t.Run("413_total_pixel_limit", func(t *testing.T) {
		env := newPreviewTestEnv(t, 15*time.Minute, nil)
		// 6500 x 6500 = 42,250,000 > 40,000,000 maxPackImagePixels, while each dimension <= 8192.
		hugePNG := makePNGHeaderOnly(6500, 6500)
		zipData := buildCustomZIP(t, func(zw *zip.Writer) {
			m, _ := json.Marshal(packManifest{
				SchemaVersion: 1, Profile: "standard", Character: packCharacter{DisplayName: "总像素超限"},
				Cover: "photos/d_01.png",
				Photos: []packPhoto{{
					File: "photos/d_01.png", Sha256: sha256Hex(hugePNG), Purpose: "daily", VisualSummary: "巨像素", MediaType: "image",
				}},
				References: []any{},
			})
			mw, _ := zw.Create("manifest.json")
			_, _ = mw.Write(m)
			pw, _ := zw.Create("photos/d_01.png")
			_, _ = pw.Write(hugePNG)
		})
		rec := env.doPreview(t, zipData, "", true)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413 for total pixel limit, got %d body=%s", rec.Code, rec.Body.String())
		}
		if n := countStagingEntries(t, env.stagingDir); n != 0 {
			t.Fatalf("expected 0 staging leftovers, got %d", n)
		}
	})

	// (b) 422 paths: truncated/corrupted PNG with valid sha256, PNG bytes with .jpg extension.
	t.Run("422_truncated_png_and_ext_mismatch", func(t *testing.T) {
		env := newPreviewTestEnv(t, 15*time.Minute, nil)
		truncated := pngDaily[:len(pngDaily)-12] // drop IEND chunk
		zipTrunc := buildCustomZIP(t, func(zw *zip.Writer) {
			m, _ := json.Marshal(packManifest{
				SchemaVersion: 1, Profile: "standard", Character: packCharacter{DisplayName: "损坏图"},
				Cover: "photos/d_01.png",
				Photos: []packPhoto{{
					File: "photos/d_01.png", Sha256: sha256Hex(truncated), Purpose: "daily", VisualSummary: "截断PNG", MediaType: "image",
				}},
				References: []any{},
			})
			mw, _ := zw.Create("manifest.json")
			_, _ = mw.Write(m)
			pw, _ := zw.Create("photos/d_01.png")
			_, _ = pw.Write(truncated)
		})
		recTrunc := env.doPreview(t, zipTrunc, "", true)
		if recTrunc.Code != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 for truncated png, got %d body=%s", recTrunc.Code, recTrunc.Body.String())
		}
		if n := countStagingEntries(t, env.stagingDir); n != 0 {
			t.Fatalf("expected 0 staging leftovers after truncated png, got %d", n)
		}

		zipExt := buildCustomZIP(t, func(zw *zip.Writer) {
			m, _ := json.Marshal(packManifest{
				SchemaVersion: 1, Profile: "standard", Character: packCharacter{DisplayName: "后缀不符"},
				Cover: "photos/d_01.jpg",
				Photos: []packPhoto{{
					File: "photos/d_01.jpg", Sha256: sha256Hex(pngDaily), Purpose: "daily", VisualSummary: "PNG冒充JPG", MediaType: "image",
				}},
				References: []any{},
			})
			mw, _ := zw.Create("manifest.json")
			_, _ = mw.Write(m)
			pw, _ := zw.Create("photos/d_01.jpg")
			_, _ = pw.Write(pngDaily)
		})
		recExt := env.doPreview(t, zipExt, "", true)
		if recExt.Code != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 for ext mismatch, got %d body=%s", recExt.Code, recExt.Body.String())
		}
		if n := countStagingEntries(t, env.stagingDir); n != 0 {
			t.Fatalf("expected 0 staging leftovers after ext mismatch, got %d", n)
		}
	})

	// (c) R09 revision checks: empty revision, cross-page change, cross-purpose change.
	t.Run("r09_empty_and_changed_revisions", func(t *testing.T) {
		spaceID := "space-r09"
		charID := "ch_r09"
		albumID := "alb_r09"
		var mu sync.Mutex
		mode := "empty"

		coreMux := http.NewServeMux()
		coreMux.HandleFunc("/v2/me", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"identity":   map[string]any{"type": "admin", "manager_id": testManagerID, "owner_id": spaceID, "space_ids": []string{spaceID}},
					"characters": []map[string]any{{"revision": 1, "character_id": charID, "space_id": spaceID, "display_name": "林晚", "album_id": albumID}},
					"bindings":   []any{}, "next_cursor": "",
				},
			})
		})
		coreMux.HandleFunc("/v2/characters/"+charID+"/album", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"active_grant_count": 1, "effective": map[string]any{"generation": map[string]any{"available": true}}, "configured": map[string]any{"sharing": map[string]any{"enabled": false}, "generation": map[string]any{"agent_enabled": false}}},
			})
		})
		coreMux.HandleFunc("/v2/albums/"+albumID+"/photos/search", func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Purpose string `json:"purpose"`
				Cursor  string `json:"cursor"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			m := mode
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch m {
			case "empty":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{"projection": "character_pack", "items": []any{}, "next_cursor": "", "inventory_revision": ""},
				})
			case "cross_page":
				if req.Purpose == "daily" && req.Cursor == "" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"data": map[string]any{"projection": "character_pack", "items": []any{}, "next_cursor": "p2", "inventory_revision": "rev_1"},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{"projection": "character_pack", "items": []any{}, "next_cursor": "", "inventory_revision": "rev_2"},
				})
			case "cross_purpose":
				rev := "rev_daily"
				if req.Purpose == "try_on" {
					rev = "rev_tryon"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{"projection": "character_pack", "items": []any{}, "next_cursor": "", "inventory_revision": rev},
				})
			}
		})
		coreSrv := httptest.NewServer(coreMux)
		t.Cleanup(coreSrv.Close)

		dir := t.TempDir()
		mf := filepath.Join(dir, "v2_manager.local.json")
		inf := filepath.Join(dir, "manage_installations.json")
		writeJSON(t, mf, map[string]any{"manager_id": testManagerID, "space_id": spaceID, "token_env": "TEST_MANAGE_MANAGER_TOKEN", "token": testManagerToken})
		writeJSON(t, inf, InstallationsFile{Installations: []Installation{{InstanceID: testInstanceID, CoreBaseURL: coreSrv.URL, SpaceID: spaceID, InstanceSecret: testInstanceSecret}}})
		cfg := &Config{
			Listen: "127.0.0.1:18997", PublicBaseURL: "http://127.0.0.1:18997", CoreBaseURL: coreSrv.URL,
			SpaceID: spaceID, ManagerCredentialFile: mf, InstallationsFile: inf,
		}
		stagingDir := filepath.Join(t.TempDir(), "r09-staging")
		srv, err := New(cfg, Options{CoreHTTPClient: coreSrv.Client(), PreviewStagingDir: stagingDir})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(srv.packPreviews.stop)
		handler := srv.Handler()
		sid, snap, err := srv.sessions.create(testInstanceID, spaceID, coreSrv.URL, srv.now())
		if err != nil {
			t.Fatal(err)
		}
		zipClean := makeStandardPackZIP(t, pngDaily, pngTryOn, false, false)

		send := func(m string, want int) {
			mu.Lock()
			mode = m
			mu.Unlock()
			req := makeMultipartPackRequest(t, cfg.PublicBaseURL+"/manage/api/character-packs/preview", zipClean, albumID, true)
			req.Host = strings.TrimPrefix(cfg.PublicBaseURL, "http://")
			req.AddCookie(&http.Cookie{Name: manageCookieName, Value: sid})
			req.Header.Set("Origin", cfg.PublicBaseURL)
			req.Header.Set("X-Tokilife-CSRF", snap.csrf)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != want {
				t.Fatalf("mode %s: expected %d, got %d body=%s", m, want, rec.Code, rec.Body.String())
			}
			if n := countStagingEntries(t, stagingDir); n != 0 {
				t.Fatalf("mode %s: expected 0 staging leftovers, got %d", m, n)
			}
		}
		send("empty", http.StatusBadGateway)
		send("cross_page", http.StatusConflict)
		send("cross_purpose", http.StatusConflict)
	})

	// (d) Archived and missing independent conflict assertions + (e) full staging binding verification.
	t.Run("archived_missing_conflicts_and_binding", func(t *testing.T) {
		env := newPreviewTestEnv(t, 15*time.Minute, nil)
		env.mu.Lock()
		env.r09InvRev = "inv_bind_1"
		env.r09Daily = []map[string]any{
			{"photo_id": "p_arch", "version_id": "v_arch", "revision": 1, "purpose": "daily", "sha256": sha256Hex(pngDaily), "availability": "archived"},
		}
		env.r09TryOn = []map[string]any{
			{"photo_id": "p_miss", "version_id": "v_miss", "revision": 1, "purpose": "try_on", "sha256": sha256Hex(pngTryOn), "availability": "missing"},
		}
		env.mu.Unlock()
		zipClean := makeStandardPackZIP(t, pngDaily, pngTryOn, false, false)
		rec := env.doPreview(t, zipClean, "alb_target", true)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
		}
		var resp packPreviewResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if *resp.DuplicateCount != 0 || *resp.ConflictCount != 2 {
			t.Fatalf("expected dup=0 conflict=2 (archived+missing), got dup=%d conflict=%d", *resp.DuplicateCount, *resp.ConflictCount)
		}

		// Verify full staging binding metadata.
		env.server.packPreviews.mu.Lock()
		stored, ok := env.server.packPreviews.items[resp.PreviewID]
		env.server.packPreviews.mu.Unlock()
		if !ok {
			t.Fatalf("expected staged record to exist")
		}
		if stored.OwnerKey == "" || stored.SpaceID != "space-041c" ||
			stored.PackSHA256 != sha256Hex(zipClean) ||
			stored.TargetAlbumID != "alb_target" ||
			stored.TargetInventoryRevision != "inv_bind_1" {
			t.Fatalf("unexpected staging binding: %+v", stored)
		}
		// Cross-space lookup must be rejected.
		if _, found := env.server.packPreviews.getForOwner(resp.PreviewID, stored.OwnerKey, "other-space"); found {
			t.Fatalf("cross-space lookup must return false")
		}
	})

	// (f) Idle TTL auto-cleanup (no subsequent requests), restart orphan reclamation, and concurrent cover/cancel safety.
	t.Run("idle_ttl_restart_reclaim_and_concurrency", func(t *testing.T) {
		baseDir := filepath.Join(t.TempDir(), "idle-staging")
		// Seed an orphaned staging dir matching preview ID pattern + an unrelated file that must NOT be deleted.
		orphanID := strings.Repeat("a", 32)
		orphanDir := filepath.Join(baseDir, orphanID)
		if err := os.MkdirAll(orphanDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(orphanDir, "pack.zip"), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		unrelated := filepath.Join(baseDir, "keep-unrelated.txt")
		if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}

		// Constructing a new store simulates restart reclamation.
		ps := newPackPreviewStore(baseDir, 60*time.Millisecond, time.Now)
		defer ps.stop()
		if _, err := os.Stat(orphanDir); !os.IsNotExist(err) {
			t.Fatalf("expected orphan staging dir to be reclaimed on startup")
		}
		if _, err := os.Stat(unrelated); err != nil {
			t.Fatalf("unrelated file must NOT be deleted on startup: %v", err)
		}

		// Add a live preview record with 60ms TTL and wait without issuing any requests.
		liveID := strings.Repeat("b", 32)
		liveDir, err := ps.createStagingDir(liveID)
		if err != nil {
			t.Fatal(err)
		}
		coverPath := filepath.Join(liveDir, "cover.png")
		if err := os.WriteFile(coverPath, pngDaily, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := ps.put(&packPreviewRecord{
			PreviewID: liveID, OwnerKey: "owner1", SpaceID: "sp1",
			StagingDir: liveDir, CoverPath: coverPath, CoverContentType: "image/png",
			ExpiresAt: time.Now().Add(60 * time.Millisecond),
		}); err != nil {
			t.Fatal(err)
		}

		// Concurrent cover reads while TTL expires and delete runs (race detector checks safety).
		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 20; j++ {
					_, _, _ = ps.readCoverForOwner(liveID, "owner1", "sp1")
					time.Sleep(2 * time.Millisecond)
				}
			}()
		}
		wg.Wait()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(liveDir); os.IsNotExist(err) {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if _, err := os.Stat(liveDir); !os.IsNotExist(err) {
			t.Fatalf("expected expired staging dir to be cleaned automatically without requests")
		}
	})
}

func TestCharacterPackPreviewR201AndR202(t *testing.T) {
	pngDaily := makeValidPNG(t, 10, 10, color.RGBA{R: 120, G: 130, B: 140, A: 255})
	pngTryOn := makeValidPNG(t, 10, 10, color.RGBA{R: 200, G: 180, B: 160, A: 255})
	zipClean := makeStandardPackZIP(t, pngDaily, pngTryOn, false, false)

	// R2-01: valid inventory_revision + R04 both off + invalid/incomplete R09 items must fail closed with 0 leftovers.
	r09Cases := []struct {
		name       string
		daily      []map[string]any
		nilIt      bool
		omitCursor bool
		nullCursor bool
	}{
		{name: "missing_cursor", daily: []map[string]any{}, omitCursor: true},
		{name: "null_cursor", daily: []map[string]any{}, nullCursor: true},
		{
			name:  "removed_missing_sha256",
			daily: []map[string]any{{"photo_id": "p_rem", "version_id": "v_rem", "revision": 2, "purpose": "daily", "sha256": "", "availability": "removed"}},
		},
		{
			name:  "invalid_sha256_uppercase",
			daily: []map[string]any{{"photo_id": "p_bad", "version_id": "v_bad", "revision": 1, "purpose": "daily", "sha256": strings.ToUpper(sha256Hex(pngDaily)), "availability": "current"}},
		},
		{
			name:  "invalid_availability",
			daily: []map[string]any{{"photo_id": "p_av", "version_id": "v_av", "revision": 1, "purpose": "daily", "sha256": sha256Hex(pngDaily), "availability": "unknown_state"}},
		},
		{
			name:  "purpose_mismatch",
			daily: []map[string]any{{"photo_id": "p_pm", "version_id": "v_pm", "revision": 1, "purpose": "try_on", "sha256": sha256Hex(pngDaily), "availability": "current"}},
		},
		{
			name:  "null_items_array",
			nilIt: true,
		},
	}

	for _, tc := range r09Cases {
		t.Run("r201_"+tc.name, func(t *testing.T) {
			spaceID := "space-r201"
			charID := "ch_r201"
			albumID := "alb_r201"
			coreMux := http.NewServeMux()
			coreMux.HandleFunc("/v2/me", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"identity":   map[string]any{"type": "admin", "manager_id": testManagerID, "owner_id": spaceID, "space_ids": []string{spaceID}},
						"characters": []map[string]any{{"revision": 1, "character_id": charID, "space_id": spaceID, "display_name": "林晚", "album_id": albumID}},
						"bindings":   []any{}, "next_cursor": "",
					},
				})
			})
			coreMux.HandleFunc("/v2/characters/"+charID+"/album", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{"active_grant_count": 1, "effective": map[string]any{"generation": map[string]any{"available": true}}, "configured": map[string]any{"sharing": map[string]any{"enabled": false}, "generation": map[string]any{"agent_enabled": false}}},
				})
			})
			coreMux.HandleFunc("/v2/albums/"+albumID+"/photos/search", func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Purpose string `json:"purpose"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				w.Header().Set("Content-Type", "application/json")
				if req.Purpose == "daily" {
					var itemsVal any = tc.daily
					if tc.nilIt {
						itemsVal = nil
					}
					data := map[string]any{"projection": "character_pack", "items": itemsVal, "inventory_revision": "inv_valid_1"}
					if tc.nullCursor {
						data["next_cursor"] = nil
					} else if !tc.omitCursor {
						data["next_cursor"] = ""
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{"projection": "character_pack", "items": []any{}, "next_cursor": "", "inventory_revision": "inv_valid_1"},
				})
			})
			coreSrv := httptest.NewServer(coreMux)
			t.Cleanup(coreSrv.Close)

			dir := t.TempDir()
			mf := filepath.Join(dir, "v2_manager.local.json")
			inf := filepath.Join(dir, "manage_installations.json")
			writeJSON(t, mf, map[string]any{"manager_id": testManagerID, "space_id": spaceID, "token_env": "TEST_MANAGE_MANAGER_TOKEN", "token": testManagerToken})
			writeJSON(t, inf, InstallationsFile{Installations: []Installation{{InstanceID: testInstanceID, CoreBaseURL: coreSrv.URL, SpaceID: spaceID, InstanceSecret: testInstanceSecret}}})
			cfg := &Config{
				Listen: "127.0.0.1:18996", PublicBaseURL: "http://127.0.0.1:18996", CoreBaseURL: coreSrv.URL,
				SpaceID: spaceID, ManagerCredentialFile: mf, InstallationsFile: inf,
			}
			stagingDir := filepath.Join(t.TempDir(), "r201-staging")
			srv, err := New(cfg, Options{CoreHTTPClient: coreSrv.Client(), PreviewStagingDir: stagingDir})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(srv.packPreviews.stop)
			handler := srv.Handler()
			sid, snap, err := srv.sessions.create(testInstanceID, spaceID, coreSrv.URL, srv.now())
			if err != nil {
				t.Fatal(err)
			}
			req := makeMultipartPackRequest(t, cfg.PublicBaseURL+"/manage/api/character-packs/preview", zipClean, albumID, true)
			req.Host = strings.TrimPrefix(cfg.PublicBaseURL, "http://")
			req.AddCookie(&http.Cookie{Name: manageCookieName, Value: sid})
			req.Header.Set("Origin", cfg.PublicBaseURL)
			req.Header.Set("X-Tokilife-CSRF", snap.csrf)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("case %s: expected 502 fail-closed, got %d body=%s", tc.name, rec.Code, rec.Body.String())
			}
			if n := countStagingEntries(t, stagingDir); n != 0 {
				t.Fatalf("case %s: expected 0 staging leftovers, got %d", tc.name, n)
			}
		})
	}

	// R2-02: real HTTP handler streaming MaxBytesReader enforcement returns 413 for oversized file and oversized album_id.
	t.Run("r202_http_maxbytes_file_and_album_id", func(t *testing.T) {
		origUpload := packUploadLimitBytes
		origOverhead := packMultipartOverheadCap
		// Keep the outer cap above the 512-byte album_id read so overflow
		// occurs while draining the rest of the part, as in production.
		packUploadLimitBytes = 4096
		packMultipartOverheadCap = 128
		t.Cleanup(func() {
			packUploadLimitBytes = origUpload
			packMultipartOverheadCap = origOverhead
		})

		env := newPreviewTestEnv(t, 15*time.Minute, nil)

		// Oversized file field through real HTTP handler -> 413 payload_too_large
		bigFile := bytes.Repeat([]byte("A"), 8192)
		recFile := env.doPreview(t, bigFile, "", true)
		if recFile.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized file: expected 413, got %d body=%s", recFile.Code, recFile.Body.String())
		}
		var errBody manageErrorBody
		_ = json.Unmarshal(recFile.Body.Bytes(), &errBody)
		if errBody.Error.Code != "payload_too_large" {
			t.Fatalf("oversized file: expected payload_too_large, got %q", errBody.Error.Code)
		}
		if n := countStagingEntries(t, env.stagingDir); n != 0 {
			t.Fatalf("oversized file: expected 0 staging leftovers, got %d", n)
		}

		// Oversized album_id field through real HTTP handler -> 413 payload_too_large (not 422)
		if rec := env.doPreview(t, []byte("PK"), strings.Repeat("x", 512), true); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("invalid album_id within body cap: expected 422, got %d", rec.Code)
		}
		bigAlbumID := strings.Repeat("x", 8192)
		recAlbum := env.doPreview(t, []byte("PK"), bigAlbumID, true)
		if recAlbum.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized album_id: expected 413, got %d body=%s", recAlbum.Code, recAlbum.Body.String())
		}
		var errAlbum manageErrorBody
		_ = json.Unmarshal(recAlbum.Body.Bytes(), &errAlbum)
		if errAlbum.Error.Code != "payload_too_large" {
			t.Fatalf("oversized album_id: expected payload_too_large, got %q", errAlbum.Error.Code)
		}
		if n := countStagingEntries(t, env.stagingDir); n != 0 {
			t.Fatalf("oversized album_id: expected 0 staging leftovers, got %d", n)
		}
	})
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}
