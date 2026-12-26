package studio

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/assets"
	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/imagegen"
	"github.com/frameless-lab/tokilife/internal/server"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.SetRGBA(0, 0, color.RGBA{R: 120, G: 180, B: 230, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func doJSON(t *testing.T, method, targetURL string, body any, headers map[string]string) (*http.Response, map[string]any) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, targetURL, r)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, targetURL, err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var parsed map[string]any
	_ = json.Unmarshal(raw, &parsed)
	return resp, parsed
}

func TestStudioFullPipelineAndSharedCoreSync(t *testing.T) {
	t.Setenv("ARK_API_KEY", "")
	t.Setenv("TEST_STUDIO_SIGN_KEY", strings.Repeat("3c", 32))
	t.Setenv("TEST_STUDIO_OWNER_TOKEN", "studio-sync-tok-001")

	root := t.TempDir()
	workDir := filepath.Join(root, "work")
	assetsDir := filepath.Join(root, "assets")
	dataDir := filepath.Join(root, "data")
	settingsPath := filepath.Join(root, ".local_settings.json")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	sharedSettings := config.NewLocalSettingsStore(settingsPath)

	// Mock cloud image provider
	mockPNG := makeTestPNG(t, 64, 64)
	mockB64 := base64.StdEncoding.EncodeToString(mockPNG)
	mockProviderSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]string{{"b64_json": mockB64}},
		})
	}))
	defer mockProviderSrv.Close()

	provCfg := imagegen.DefaultProvidersConfig()
	pc := provCfg.Providers[config.SeedreamProvider]
	pc.BaseURL = mockProviderSrv.URL
	pc.MaxRetries = 0
	provCfg.Providers[config.SeedreamProvider] = pc

	// Start Studio + Core sharing the exact same LocalSettingsStore
	studioSrv, err := New(Options{
		DefaultWorkDir: workDir,
		SettingsStore:  sharedSettings,
		ProviderConfig: provCfg,
		HTTPClient:     mockProviderSrv.Client(),
	})
	if err != nil {
		t.Fatalf("studio.New: %v", err)
	}
	defer studioSrv.Shutdown()
	studioTS := httptest.NewServer(studioSrv.Handler())
	defer studioTS.Close()

	coreCfgPath := filepath.Join(root, "core.json")
	coreJSON := `{"data_dir":"./data","media_signing_key_env":"TEST_STUDIO_SIGN_KEY","media_url_ttl_seconds":120,"characters":{"dafeyu":{"assets_dir":"./assets","timezone":"Asia/Shanghai"}},"owners":{"owner-1":{"token_env":"TEST_STUDIO_OWNER_TOKEN","character_ids":["dafeyu"]}}}`
	if err := os.WriteFile(coreCfgPath, []byte(coreJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	coreCfg, err := config.Load(coreCfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	_ = dataDir
	coreSrv, err := server.New(coreCfg, server.Options{SettingsStore: sharedSettings})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := coreSrv.Start(); err != nil {
		t.Fatalf("coreSrv.Start: %v", err)
	}
	defer coreSrv.Stop()
	coreTS := httptest.NewServer(coreSrv.Handler())
	defer coreTS.Close()

	// 1. Embedded frontend GET / and GET /static/app.js
	resp, err := http.Get(studioTS.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	indexBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(indexBytes), "/static/app.js?v=") {
		t.Fatalf("GET / failed: %d", resp.StatusCode)
	}
	jsResp, err := http.Get(studioTS.URL + "/static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	_ = jsResp.Body.Close()
	if jsResp.StatusCode != 200 {
		t.Fatalf("GET /static/app.js = %d, want 200", jsResp.StatusCode)
	}

	// 2. Bootstrap, presets, builtin scenes & outfits
	resp, body := doJSON(t, "GET", studioTS.URL+"/api/studio/bootstrap", nil, nil)
	if resp.StatusCode != 200 || body["ok"] != true {
		t.Fatalf("bootstrap failed: %d %+v", resp.StatusCode, body)
	}
	resp, body = doJSON(t, "GET", studioTS.URL+"/api/presets", nil, nil)
	if resp.StatusCode != 200 || body["ok"] != true {
		t.Fatalf("presets failed: %d", resp.StatusCode)
	}
	scFileResp, _ := http.Get(studioTS.URL + "/api/studio/scenes/living_room_afternoon/file")
	_ = scFileResp.Body.Close()
	if scFileResp.StatusCode != 200 {
		t.Fatalf("builtin scene file = %d, want 200", scFileResp.StatusCode)
	}
	ofFileResp, _ := http.Get(studioTS.URL + "/api/studio/outfits/casual_cardigan/file")
	_ = ofFileResp.Body.Close()
	if ofFileResp.StatusCode != 404 {
		t.Fatalf("legacy builtin outfit file = %d, want 404", ofFileResp.StatusCode)
	}
	resp, body = doJSON(t, "GET", studioTS.URL+"/api/studio/outfits", nil, nil)
	outfits, ok := body["outfits"].([]any)
	if resp.StatusCode != 200 || !ok || len(outfits) != 3 {
		t.Fatalf("builtin outfit list = %d %+v", resp.StatusCode, body)
	}
	for _, item := range outfits {
		preview := item.(map[string]any)["preview_url"].(string)
		of, err := http.Get(studioTS.URL + preview)
		if err != nil {
			t.Fatal(err)
		}
		of.Body.Close()
		if of.StatusCode != 200 || of.Header.Get("Content-Type") != "image/webp" {
			t.Fatalf("outfit preview %q = %d %s", preview, of.StatusCode, of.Header.Get("Content-Type"))
		}
	}

	// 3. Settings save + library config + replenish config
	resp, body = doJSON(t, "POST", studioTS.URL+"/api/settings", map[string]any{"api_key": "ark-studio-test-5678"}, nil)
	if resp.StatusCode != 200 || body["has_api_key"] != true || body["api_key_masked"] != "****5678" {
		t.Fatalf("POST /api/settings failed: %d %+v", resp.StatusCode, body)
	}
	resp, _ = doJSON(t, "POST", studioTS.URL+"/api/studio/library/config", map[string]any{"target_assets_dir": assetsDir}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("POST /api/studio/library/config = %d", resp.StatusCode)
	}
	resp, body = doJSON(t, "POST", studioTS.URL+"/api/studio/replenish", map[string]any{"enabled": true, "acknowledged_billing": true, "preset": "standard"}, nil)
	if resp.StatusCode != 200 || body["ok"] != true {
		t.Fatalf("POST /api/studio/replenish = %d %+v", resp.StatusCode, body)
	}

	// 4. Switch active character in Studio -> verify Core immediately observes it!
	resp, body = doJSON(t, "POST", studioTS.URL+"/api/studio/characters/active", map[string]any{
		"character_id": "luna", "name": "露娜", "set_active": true,
	}, nil)
	if resp.StatusCode != 200 || body["active_character_id"] != "luna" {
		t.Fatalf("Studio set active character failed: %d %+v", resp.StatusCode, body)
	}
	coreCharResp, coreCharBody := doJSON(t, "GET", coreTS.URL+"/v1/characters", nil, map[string]string{
		"Authorization": "Bearer studio-sync-tok-001",
	})
	if coreCharResp.StatusCode != 200 || coreCharBody["active_character_id"] != "luna" {
		t.Fatalf("Core did not observe Studio active character switch: %d %+v", coreCharResp.StatusCode, coreCharBody)
	}

	// 5. Refs upload + promote + /api/studio/file (allowed vs traversal 403)
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("work_dir", workDir)
	fw, _ := mw.CreateFormFile("files", "ref_test.png")
	_, _ = fw.Write(mockPNG)
	_ = mw.Close()
	upReq, _ := http.NewRequest("POST", studioTS.URL+"/api/studio/refs/upload", &mpBuf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upResp, err := http.DefaultClient.Do(upReq)
	if err != nil {
		t.Fatal(err)
	}
	upRaw, _ := io.ReadAll(upResp.Body)
	_ = upResp.Body.Close()
	var upBody map[string]any
	_ = json.Unmarshal(upRaw, &upBody)
	if upResp.StatusCode != 200 || upBody["ok"] != true {
		t.Fatalf("refs upload failed: %d %s", upResp.StatusCode, string(upRaw))
	}
	uploadedPath := upBody["files"].([]any)[0].(map[string]any)["path"].(string)

	resp, _ = doJSON(t, "POST", studioTS.URL+"/api/studio/refs/promote", map[string]any{"path": uploadedPath}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("refs promote = %d, want 200", resp.StatusCode)
	}
	allowedFileResp, _ := http.Get(studioTS.URL + "/api/studio/file?path=" + url.QueryEscape(uploadedPath))
	_ = allowedFileResp.Body.Close()
	if allowedFileResp.StatusCode != 200 {
		t.Fatalf("allowed /api/studio/file = %d, want 200", allowedFileResp.StatusCode)
	}
	// Traversal outside allowed roots -> 403
	outsideFile := filepath.Join(root, "secret.png")
	_ = os.WriteFile(outsideFile, mockPNG, 0o644)
	travResp, _ := http.Get(studioTS.URL + "/api/studio/file?path=" + url.QueryEscape(outsideFile))
	_ = travResp.Body.Close()
	if travResp.StatusCode != 403 {
		t.Fatalf("traversal /api/studio/file = %d, want 403", travResp.StatusCode)
	}

	// 6. Estimate + async Mock Job + poll until done (legacy flash ID silently falls back to 5.5 flagship)
	resp, estBody := doJSON(t, "POST", studioTS.URL+"/api/studio/estimate", map[string]any{
		"mode": "single", "model": legacyModelFlash, "size": "1920x1080", "prompt": "test shot",
	}, nil)
	if resp.StatusCode != 200 || estBody["ok"] != true {
		t.Fatalf("estimate failed: %d %+v", resp.StatusCode, estBody)
	}
	resp, jobBody := doJSON(t, "POST", studioTS.URL+"/api/studio/jobs", map[string]any{
		"mode": "single", "work_dir": workDir, "model": legacyModelFlash, "size": "1920x1080",
		"shot_id": "shot_01", "prompt": "test shot", "plan_id": estBody["plan_id"],
	}, map[string]string{"Idempotency-Key": "idem-key-001"})
	if resp.StatusCode != 200 || jobBody["ok"] != true {
		t.Fatalf("create job failed: %d %+v", resp.StatusCode, jobBody)
	}
	jobID := jobBody["job_id"].(string)

	deadline := time.Now().Add(5 * time.Second)
	jobDone := false
	for time.Now().Before(deadline) {
		_, jBody := doJSON(t, "GET", studioTS.URL+"/api/studio/jobs/"+jobID+"?work_dir="+url.QueryEscape(workDir), nil, nil)
		jobObj := jBody["job"].(map[string]any)
		if jobObj["status"] == "done" {
			jobDone = true
			break
		}
		if jobObj["status"] == "error" {
			t.Fatalf("job failed: %+v", jobObj)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !jobDone {
		t.Fatalf("timed out waiting for studio job %s", jobID)
	}

	// 7. Gallery publish with owner_id -> verify scan preserves owner_id & character_id
	shotPath := filepath.Join(workDir, "shot_01.png")
	resp, pubBody := doJSON(t, "POST", studioTS.URL+"/api/studio/gallery/publish", map[string]any{
		"source_path":       shotPath,
		"library_target":    "life",
		"target_assets_dir": assetsDir,
		"character_id":      "luna",
		"owner_id":          "owner-1",
		"mode":              "daily",
		"room":              "home",
		"time_slot":         "day",
		"outfit":            "coat",
		"scene_tag":         "sofa",
	}, nil)
	if resp.StatusCode != 200 || pubBody["ok"] != true {
		t.Fatalf("publish failed: %d %+v", resp.StatusCode, pubBody)
	}
	manifestPath := filepath.Join(assetsDir, "manifest.json")
	if _, err := assets.ScanDirectory(assetsDir, manifestPath); err != nil {
		t.Fatalf("ScanDirectory after publish: %v", err)
	}
	rawM, _ := os.ReadFile(manifestPath)
	if !strings.Contains(string(rawM), `"owner_id":"owner-1"`) && !strings.Contains(string(rawM), `"owner_id": "owner-1"`) {
		t.Fatalf("owner_id lost after rescan: %s", string(rawM))
	}
	if !strings.Contains(string(rawM), `"character_id":"luna"`) && !strings.Contains(string(rawM), `"character_id": "luna"`) {
		t.Fatalf("character_id lost after rescan: %s", string(rawM))
	}

	// 8. Plugin import + gallery list + rebuild + output/open guard
	badPlugReq, _ := http.NewRequest("POST", studioTS.URL+"/api/studio/gallery/plugin", strings.NewReader(mockB64))
	badPlugReq.Header.Set("Origin", "http://evil.example")
	badPlugReq.Header.Set("X-Tokilife-Import", "dsh-image-gen")
	badPlugResp, _ := http.DefaultClient.Do(badPlugReq)
	_ = badPlugResp.Body.Close()
	if badPlugResp.StatusCode != 403 {
		t.Fatalf("plugin import with Origin = %d, want 403", badPlugResp.StatusCode)
	}

	plugReq, _ := http.NewRequest("POST", studioTS.URL+"/api/studio/gallery/plugin", strings.NewReader(mockB64))
	plugReq.Header.Set("X-Tokilife-Import", "dsh-image-gen")
	plugResp, _ := http.DefaultClient.Do(plugReq)
	_ = plugResp.Body.Close()
	if plugResp.StatusCode != 200 {
		t.Fatalf("plugin import = %d, want 200", plugResp.StatusCode)
	}

	resp, galBody := doJSON(t, "GET", studioTS.URL+"/api/studio/gallery?work_dir="+url.QueryEscape(workDir), nil, nil)
	if resp.StatusCode != 200 || galBody["ok"] != true {
		t.Fatalf("GET gallery failed: %d", resp.StatusCode)
	}
	resp, rebBody := doJSON(t, "POST", studioTS.URL+"/api/studio/gallery/rebuild", map[string]any{"work_dir": workDir}, nil)
	if resp.StatusCode != 200 || rebBody["ok"] != true {
		t.Fatalf("rebuild gallery failed: %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, "POST", studioTS.URL+"/api/studio/output/open", map[string]any{"work_dir": workDir}, map[string]string{
		"Origin": "http://evil.example",
	})
	if resp.StatusCode != 403 {
		t.Fatalf("open output with bad origin = %d, want 403", resp.StatusCode)
	}
}
