package manage

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/frameless-lab/tokilife/internal/config"
)

func testImagePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := png.Encode(&out, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestGenerationImageValidation(t *testing.T) {
	var jpg, lossless, extended bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewGray(image.Rect(0, 0, 1024, 1024)), nil); err != nil {
		t.Fatal(err)
	}
	vp8l := []byte{0x2f, 0, 0, 0, 0, 0x88, 0x88, 0x08}
	binary.LittleEndian.PutUint32(vp8l[1:], 1023|1023<<14)
	writeWebPChunk(&lossless, "VP8L", vp8l)
	vp8x := make([]byte, 10)
	putUint24LE(vp8x[4:], 1023)
	putUint24LE(vp8x[7:], 1023)
	writeWebPChunk(&extended, "VP8X", vp8x)
	good := testImagePNG(t, 1024, 1024)
	check := func(label string, data []byte, want bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"b64_json": base64.StdEncoding.EncodeToString(data)})
		ok, code, _ := classifyGenerationTestStatus(200, raw, "")
		if ok != want || !ok && code != "invalid_provider_response" {
			t.Errorf("%s: ok=%v code=%s", label, ok, code)
		}
	}
	check("png", good, true)
	check("jpeg", jpg.Bytes(), true)
	check("VP8L", webpTestContainer(lossless.Bytes()), true)
	check("VP8X", webpTestContainer(extended.Bytes(), lossless.Bytes()), true)
	check("no frame", webpTestContainer(extended.Bytes()), false)
	extended.Bytes()[12] = 0
	check("mismatched canvas", webpTestContainer(extended.Bytes(), lossless.Bytes()), false)
	var bad bytes.Buffer
	writeWebPChunk(&bad, "VP8 ", []byte{0, 0, 0, 0x9d, 1, 0x2a, 0, 0, 0, 4})
	check("zero width", webpTestContainer(bad.Bytes()), false)
	check("wrong size", testImagePNG(t, 1024, 1), false)
	check("truncated", good[:len(good)-20], false)
	check("garbage", []byte("not an image"), false)
	check("empty", nil, false)
	for _, raw := range []string{"", "{}", `{"data":[{"url":"https://example.org/image"}]}`, `{"base64":"!!!"}`} {
		if hasGenerationImageOutput([]byte(raw)) {
			t.Fatal("accepted empty, URL-only or invalid base64 response")
		}
	}
}

func TestGenerationOrigin(t *testing.T) {
	for endpoint, want := range map[string]string{
		"http://localhost:80/a": "http://localhost", "http://127.0.0.1:5000": "http://127.0.0.1:5000",
		"http://[::1]:123": "http://[::1]:123", "https://EXAMPLE.org:443/a": "https://example.org",
		"http://localhost.example.org": "", "http://127.0.0.2": "", "http://example.org": "", "https://user@example.org": "",
	} {
		if got := generationOrigin(endpoint); got != want {
			t.Errorf("origin %q got %q", endpoint, got)
		}
	}
}

func TestGenerationInterfaceTestEndpoint(t *testing.T) {
	t.Setenv("ARK_API_KEY", "")

	var (
		mu             sync.Mutex
		coreWriteCount int
	)
	fx := newStage3Fixture(t)
	fx.srv.settingsFile = filepath.Join(t.TempDir(), ".local_settings.json")
	origHandler := fx.core.ts.Config.Handler
	fx.core.ts.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			mu.Lock()
			coreWriteCount++
			mu.Unlock()
		}
		origHandler.ServeHTTP(w, r)
	})
	cookie, csrf := fx.session()

	// 1. Missing API key (neither in request nor saved) -> 400 api_key_required.
	resp, raw := fxJSONReq(t, fx, http.MethodPost, "/manage/api/settings/generation/test", cookie, csrf, map[string]any{}, nil)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), `"api_key_required"`) || !strings.Contains(string(raw), "请先填写 API Key") {
		t.Fatalf("expected 400 api_key_required, got %d %s", resp.StatusCode, raw)
	}

	// Setup mock upstream Seedream server.
	var (
		upMu       sync.Mutex
		upStatus   = http.StatusOK
		upRespBody map[string]any
		lastAuth   string
		lastBody   map[string]any
		hitCount   int
	)
	realPNG := base64.StdEncoding.EncodeToString(testImagePNG(t, 1024, 1024))
	upRespBody = map[string]any{
		"data": []any{map[string]any{"b64_json": realPNG}},
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		upMu.Lock()
		hitCount++
		lastAuth = r.Header.Get("Authorization")
		lastBody = body
		st := upStatus
		rb := upRespBody
		upMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(st)
		_ = json.NewEncoder(w).Encode(rb)
	}))
	defer upstream.Close()
	fx.srv.arkTestHTTP = upstream.Client()

	// Snapshot files in dataDir before tests to verify zero disk pollution.
	dataDir, settingsPath, _ := fx.srv.resolveSettingsPaths()
	listFiles := func(root string) int {
		count := 0
		_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				count++
			}
			return nil
		})
		return count
	}
	beforeFiles := listFiles(dataDir)

	// 2. Unsaved new Key + Base URL + custom non-Flash Model works, validates Seedream payload, does NOT save or pollute disk/Core.
	unsavedKey := "ark-unsaved-secret-7788"
	resp, raw = fxJSONReq(t, fx, http.MethodPost, "/manage/api/settings/generation/test", cookie, csrf, map[string]any{
		"provider": "volcengine_seedream",
		"base_url": upstream.URL,
		"model":    "ep-custom-seedream-test",
		"api_key":  unsavedKey,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on unsaved config test, got %d %s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), unsavedKey) || strings.Contains(fx.logs.String(), unsavedKey) {
		t.Fatalf("plaintext unsaved API key leaked in response or logs")
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if out["ok"] != true || out["code"] != "ok" || out["size"] != "1024x1024" {
		t.Fatalf("unexpected success payload: %+v", out)
	}
	if _, hasElapsed := out["elapsed_ms"].(float64); !hasElapsed {
		t.Fatalf("expected elapsed_ms in response: %+v", out)
	}

	upMu.Lock()
	if lastAuth != "Bearer "+unsavedKey {
		t.Fatalf("expected Authorization with unsaved key, got %q", lastAuth)
	}
	if lastBody["model"] != "ep-custom-seedream-test" || lastBody["size"] != "1024x1024" || lastBody["response_format"] != "b64_json" || lastBody["watermark"] != false {
		t.Fatalf("unexpected Seedream test payload: %+v", lastBody)
	}
	for _, forbidden := range []string{"idempotency_key", "purpose", "n"} {
		if _, exists := lastBody[forbidden]; exists {
			t.Fatalf("forbidden field %q in test payload", forbidden)
		}
	}
	upMu.Unlock()

	// 2b. Legacy Flash model ID passed to test endpoint silently falls back to Seedream 5.5 flagship.
	resp, raw = fxJSONReq(t, fx, http.MethodPost, "/manage/api/settings/generation/test", cookie, csrf, map[string]any{
		"provider": "volcengine_seedream",
		"base_url": upstream.URL,
		"model":    "doubao-seedream-5-0-flash-260915",
		"api_key":  unsavedKey,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on legacy flash fallback test, got %d %s", resp.StatusCode, raw)
	}
	upMu.Lock()
	if lastBody["model"] != config.DefaultV2GenerationModel {
		t.Fatalf("legacy flash model must fall back to %s, got %v", config.DefaultV2GenerationModel, lastBody["model"])
	}
	upMu.Unlock()

	// Unsaved key must NOT have been persisted to .local_settings.json.
	if _, err := os.Stat(settingsPath); err == nil {
		store := config.NewLocalSettingsStore(settingsPath)
		if k, _, _ := store.EffectiveKey("ARK_API_KEY", config.SeedreamProvider); k != "" {
			t.Fatalf("test endpoint must not auto-save unsaved key to .local_settings.json")
		}
	}
	if listFiles(dataDir) != beforeFiles {
		t.Fatalf("test endpoint must not write any files to dataDir (before=%d after=%d)", beforeFiles, listFiles(dataDir))
	}

	// 3. Save a key to .local_settings.json, then test with empty key AND masked placeholder -> both fallback to saved key.
	savedKey := "ark-saved-secret-9f2a"
	resp, raw = fxJSONReq(t, fx, http.MethodPut, "/manage/api/settings/api-key", cookie, csrf, map[string]any{
		"api_key":  savedKey,
		"base_url": upstream.URL,
		"model":    "doubao-seedream-5-5-261028",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save settings failed: %d %s", resp.StatusCode, raw)
	}
	afterSaveFiles := listFiles(dataDir)

	for _, tc := range []struct {
		name   string
		apiKey string
	}{
		{"empty_key", ""},
		{"masked_placeholder", "ark-****9f2a"},
	} {
		resp, raw = fxJSONReq(t, fx, http.MethodPost, "/manage/api/settings/generation/test", cookie, csrf, map[string]any{
			"api_key": tc.apiKey,
		}, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"ok":true`) {
			t.Fatalf("%s fallback failed: %d %s", tc.name, resp.StatusCode, raw)
		}
		if strings.Contains(string(raw), savedKey) {
			t.Fatalf("%s leaked saved key", tc.name)
		}
		upMu.Lock()
		if lastAuth != "Bearer "+savedKey {
			t.Fatalf("%s did not fallback to saved key, got %q", tc.name, lastAuth)
		}
		upMu.Unlock()
	}

	// An unsaved origin must not silently receive a stored credential.
	other := httptest.NewServer(upstream.Config.Handler)
	defer other.Close()
	upMu.Lock()
	before := hitCount
	upMu.Unlock()
	for _, body := range []map[string]any{
		{"base_url": other.URL}, {"base_url": other.URL, "api_key": "ark-****9f2a"},
		{"base_url": other.URL, "confirm_saved_key_origin": upstream.URL},
		{"base_url": "http://example.org", "api_key": unsavedKey},
	} {
		resp, raw = fxJSONReq(t, fx, http.MethodPost, "/manage/api/settings/generation/test", cookie, csrf, body, nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("unsafe endpoint accepted: %d %s", resp.StatusCode, raw)
		}
	}
	upMu.Lock()
	hits := hitCount
	upMu.Unlock()
	if hits != before {
		t.Fatal("unconfirmed requests reached provider")
	}
	for _, tc := range []struct {
		body map[string]any
		key  string
	}{
		{map[string]any{"base_url": other.URL + "/test", "confirm_saved_key_origin": other.URL}, savedKey},
		{map[string]any{"base_url": other.URL, "api_key": unsavedKey}, unsavedKey},
		{map[string]any{"base_url": upstream.URL + "/other"}, savedKey},
	} {
		resp, raw = fxJSONReq(t, fx, http.MethodPost, "/manage/api/settings/generation/test", cookie, csrf, tc.body, nil)
		upMu.Lock()
		auth := lastAuth
		upMu.Unlock()
		if resp.StatusCode != 200 || auth != "Bearer "+tc.key {
			t.Fatalf("authorized origin failed: %d %s", resp.StatusCode, raw)
		}
	}
	for _, body := range []map[string]any{{"base_url": "http://example.org", "api_key": unsavedKey}, {"base_url": other.URL}} {
		resp, _ = fxJSONReq(t, fx, http.MethodPut, "/manage/api/settings/api-key", cookie, csrf, body, nil)
		if resp.StatusCode != 400 {
			t.Fatal("unsafe save accepted")
		}
	}

	// 4. Upstream 401 -> structured sanitized failure.
	upMu.Lock()
	upStatus = http.StatusUnauthorized
	upRespBody = map[string]any{"error": map[string]any{"message": "invalid api key " + savedKey}}
	upMu.Unlock()
	resp, raw = fxJSONReq(t, fx, http.MethodPost, "/manage/api/settings/generation/test", cookie, csrf, map[string]any{}, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"ok":false`) || !strings.Contains(string(raw), `"invalid_api_key"`) || !strings.Contains(string(raw), `"status_code":401`) {
		t.Fatalf("expected sanitized 401 failure, got %d %s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), savedKey) || strings.Contains(fx.logs.String(), savedKey) {
		t.Fatalf("401 response/logs leaked plaintext key")
	}

	// 5. Upstream 422 size/pixel error -> structured sanitized Chinese diagnostic with ZERO silent retry.
	upMu.Lock()
	hitsBeforeSizeErr := hitCount
	upStatus = http.StatusUnprocessableEntity
	upRespBody = map[string]any{"error": map[string]any{"message": "bad size for key " + savedKey}}
	upMu.Unlock()
	resp, raw = fxJSONReq(t, fx, http.MethodPost, "/manage/api/settings/generation/test", cookie, csrf, map[string]any{}, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"ok":false`) || !strings.Contains(string(raw), `"invalid_request"`) || !strings.Contains(string(raw), `"status_code":422`) {
		t.Fatalf("expected sanitized 422 failure, got %d %s", resp.StatusCode, raw)
	}
	if !strings.Contains(string(raw), "1024x1024") || !strings.Contains(string(raw), "最小像素/分辨率") || !strings.Contains(string(raw), "doubao-seedream-5-5-261028") {
		t.Fatalf("expected actionable Chinese size diagnostic in 422 response, got %s", raw)
	}
	if strings.Contains(string(raw), savedKey) || strings.Contains(fx.logs.String(), savedKey) {
		t.Fatalf("422 response/logs leaked plaintext key")
	}
	upMu.Lock()
	if hitCount != hitsBeforeSizeErr+1 {
		t.Fatalf("size error must not trigger silent retry: before=%d after=%d", hitsBeforeSizeErr, hitCount)
	}
	upMu.Unlock()

	// 5b. Upstream 400 non-size error -> general invalid_request message without false size diagnostic, ZERO retry.
	upMu.Lock()
	hitsBeforeNonSizeErr := hitCount
	upStatus = http.StatusBadRequest
	upRespBody = map[string]any{"error": map[string]any{"message": "prompt rejected by filter " + savedKey}}
	upMu.Unlock()
	resp, raw = fxJSONReq(t, fx, http.MethodPost, "/manage/api/settings/generation/test", cookie, csrf, map[string]any{}, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"ok":false`) || !strings.Contains(string(raw), `"invalid_request"`) || !strings.Contains(string(raw), `"status_code":400`) {
		t.Fatalf("expected sanitized 400 failure, got %d %s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), "上游拒绝了测试尺寸") {
		t.Fatalf("non-size 400 error should not trigger size diagnostic: %s", raw)
	}
	if strings.Contains(string(raw), savedKey) || strings.Contains(fx.logs.String(), savedKey) {
		t.Fatalf("400 response/logs leaked plaintext key")
	}
	upMu.Lock()
	if hitCount != hitsBeforeNonSizeErr+1 {
		t.Fatalf("400 error must not trigger silent retry: before=%d after=%d", hitsBeforeNonSizeErr, hitCount)
	}
	upMu.Unlock()

	// 6. Verify zero disk pollution and zero Core album/asset writes across all test calls.
	if listFiles(dataDir) != afterSaveFiles {
		t.Fatalf("generation test polluted dataDir: before=%d after=%d", afterSaveFiles, listFiles(dataDir))
	}
	mu.Lock()
	if coreWriteCount != 0 {
		t.Fatalf("generation test must not write to Core album/assets, got %d write calls", coreWriteCount)
	}
	mu.Unlock()
}
