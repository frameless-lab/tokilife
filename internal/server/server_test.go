package server

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife/internal/config"
)

func writePNGFile(t *testing.T, path string) []byte {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.Set(0, 0, color.RGBA{R: 120, G: 175, B: 225, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func setupTestServer(t *testing.T) (*CoreServer, *httptest.Server, []byte) {
	t.Helper()
	root := t.TempDir()
	assetsDir := filepath.Join(root, "assets")
	settingsPath := filepath.Join(root, ".local_settings.json")

	pngBytes := writePNGFile(t, filepath.Join(assetsDir, "home", "day", "coat", "sofa.png"))
	writePNGFile(t, filepath.Join(assetsDir, "home", "evening", "coat", "desk.png"))
	writePNGFile(t, filepath.Join(assetsDir, "home", "late_night", "home_pajama", "bed.png"))
	writePNGFile(t, filepath.Join(assetsDir, "try_on", "coat.png"))

	manifest := `{
		"version": "1.0",
		"items": [
			{
				"id": "day_sofa",
				"character_id": "dafeyu",
				"rel_path": "home/day/coat/sofa.png",
				"media_type": "image",
				"room": "home",
				"time_slot": "day",
				"outfit": "coat",
				"outfit_name": "卡其风衣",
				"scene_tag": "sofa",
				"activity": "沙发休息"
			},
			{
				"id": "eve_desk",
				"character_id": "dafeyu",
				"rel_path": "home/evening/coat/desk.png",
				"media_type": "image",
				"room": "home",
				"time_slot": "evening",
				"outfit": "coat",
				"outfit_name": "卡其风衣",
				"scene_tag": "desk",
				"activity": "书桌学习"
			},
			{
				"id": "night_bed",
				"character_id": "dafeyu",
				"rel_path": "home/late_night/home_pajama/bed.png",
				"media_type": "image",
				"room": "home",
				"time_slot": "late_night",
				"outfit": "home_pajama",
				"outfit_name": "软糯睡衣",
				"scene_tag": "bed",
				"activity": "卧室刷手机"
			}
		],
		"try_on_items": [
			{
				"id": "try_coat",
				"character_id": "dafeyu",
				"rel_path": "try_on/coat.png",
				"media_type": "image",
				"room": "home",
				"time_slot": "day",
				"outfit": "coat",
				"outfit_name": "卡其风衣",
				"scene_tag": "mirror",
				"mode": "try_on",
				"occasion": "outing",
				"activity": "全身镜试穿卡其风衣"
			}
		]
	}`
	if err := os.WriteFile(filepath.Join(assetsDir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(root, "core_service.json")
	cfgJSON := `{
		"data_dir": "./data",
		"media_signing_key_env": "TEST_CORE_SIGN_KEY",
		"media_url_ttl_seconds": 120,
		"characters": {
			"dafeyu": {
				"assets_dir": "./assets",
				"timezone": "Asia/Shanghai",
				"cooldown_minutes": 0,
				"photo_limit": 3
			}
		},
		"owners": {
			"owner-trusted": {
				"token_env": "TEST_OWNER_TRUSTED_TOKEN",
				"character_ids": ["dafeyu"],
				"trusted_local_paths": true
			},
			"owner-basic": {
				"token_env": "TEST_OWNER_BASIC_TOKEN",
				"character_ids": ["dafeyu"],
				"trusted_local_paths": false
			}
		}
	}`
	if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("ARK_API_KEY", "")
	t.Setenv("TEST_CORE_SIGN_KEY", strings.Repeat("1a", 32))
	t.Setenv("TEST_OWNER_TRUSTED_TOKEN", "tok-trusted-001")
	t.Setenv("TEST_OWNER_BASIC_TOKEN", "tok-basic-002")

	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	srv, err := New(cfg, Options{SettingsPath: settingsPath})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		srv.Stop()
	})
	return srv, ts, pngBytes
}

func doJSON(t *testing.T, method, url, token string, body any) (*http.Response, map[string]any) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var parsed map[string]any
	_ = json.Unmarshal(raw, &parsed)
	return resp, parsed
}

func TestAll12RoutesContract(t *testing.T) {
	_, ts, _ := setupTestServer(t)
	tok := "tok-trusted-001"
	basicTok := "tok-basic-002"

	// Route 1: GET /healthz
	resp, _ := doJSON(t, "GET", ts.URL+"/healthz", "", nil)
	if resp.StatusCode != 401 {
		t.Fatalf("GET /healthz without auth = %d, want 401", resp.StatusCode)
	}
	resp, body := doJSON(t, "GET", ts.URL+"/healthz", tok, nil)
	if resp.StatusCode != 200 || body["ok"] != true {
		t.Fatalf("GET /healthz with auth = %d %+v", resp.StatusCode, body)
	}

	// Route 2: GET /v1/characters
	resp, body = doJSON(t, "GET", ts.URL+"/v1/characters", tok, nil)
	if resp.StatusCode != 200 || body["active_character_id"] != "dafeyu" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /v1/characters failed: %d %+v", resp.StatusCode, body)
	}

	// Route 4: GET /v1/replenish/status
	resp, body = doJSON(t, "GET", ts.URL+"/v1/replenish/status", tok, nil)
	if resp.StatusCode != 200 || body["ok"] != true || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /v1/replenish/status failed: %d %+v", resp.StatusCode, body)
	}
	for _, key := range []string{"has_api_key", "api_key_masked", "api_key_source", "config", "today", "recent_tasks", "missing_plates", "recent_shares", "active_character_id", "characters"} {
		if _, ok := body[key]; !ok {
			t.Errorf("replenish status missing key %q", key)
		}
	}

	// Route 5: POST /v1/replenish/config (enable without key -> 400; with key -> 200)
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/replenish/config", tok, map[string]any{"enabled": true})
	if resp.StatusCode != 400 {
		t.Fatalf("enable replenish without key = %d, want 400", resp.StatusCode)
	}
	resp, body = doJSON(t, "POST", ts.URL+"/v1/replenish/config", tok, map[string]any{
		"api_key": "ark-test-key-9999",
		"enabled": true, "acknowledged_billing": true,
		"preset": "standard",
	})
	if resp.StatusCode != 200 || body["has_api_key"] != true || body["api_key_masked"] != "****9999" {
		t.Fatalf("POST /v1/replenish/config failed: %d %+v", resp.StatusCode, body)
	}

	// Route 6: POST /v1/life/evaluate validation & auth guards
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "req-bad-extra", "unknown_field": 1,
	})
	if resp.StatusCode != 422 {
		t.Fatalf("evaluate extra field = %d, want 422", resp.StatusCode)
	}
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "owner_id": "owner-basic", "request_id": "req-wrong-owner",
	})
	if resp.StatusCode != 403 {
		t.Fatalf("evaluate mismatched owner = %d, want 403", resp.StatusCode)
	}
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/life/evaluate", basicTok, map[string]any{
		"character_id": "dafeyu", "request_id": "req-untrusted", "include_verified_local_path": true,
	})
	if resp.StatusCode != 403 {
		t.Fatalf("evaluate untrusted local path = %d, want 403", resp.StatusCode)
	}

	// Route 6: Happy path with verified_local_path + opaque_media_url + signed media_url
	evalReq := map[string]any{
		"character_id":                "active",
		"request_id":                  "req-001",
		"user_text":                   "发张自拍看看",
		"allow_media":                 true,
		"include_verified_local_path": true,
	}
	resp, evalBody := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, evalReq)
	if resp.StatusCode != 200 || resp.Header.Get("Idempotency-Replayed") != "false" {
		t.Fatalf("evaluate failed: %d hdr=%q body=%+v", resp.StatusCode, resp.Header.Get("Idempotency-Replayed"), evalBody)
	}
	if evalBody["should_send_image"] != true {
		t.Fatalf("expected should_send_image=true, got %+v", evalBody)
	}
	deliveryID, _ := evalBody["delivery_id"].(string)
	mediaURL, _ := evalBody["media_url"].(string)
	opaqueURL, _ := evalBody["opaque_media_url"].(string)
	if deliveryID == "" || mediaURL == "" || opaqueURL == "" {
		t.Fatalf("missing delivery/media URLs: %+v", evalBody)
	}

	// Idempotent replay -> 200 + Idempotency-Replayed: true
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, evalReq)
	if resp.StatusCode != 200 || resp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("idempotent replay failed: %d hdr=%q", resp.StatusCode, resp.Header.Get("Idempotency-Replayed"))
	}
	// Conflicting replay -> 409
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "active", "request_id": "req-001", "user_text": "different text",
	})
	if resp.StatusCode != 409 {
		t.Fatalf("conflicting request_id = %d, want 409", resp.StatusCode)
	}

	// Route 11: GET signed media URL (valid + tampered sig + wrong Bearer)
	mResp, err := http.Get(ts.URL + mediaURL)
	if err != nil {
		t.Fatal(err)
	}
	mData, _ := io.ReadAll(mResp.Body)
	_ = mResp.Body.Close()
	if mResp.StatusCode != 200 || mResp.Header.Get("Content-Type") != "image/png" ||
		mResp.Header.Get("Cache-Control") != "no-store" ||
		mResp.Header.Get("X-Content-Type-Options") != "nosniff" || len(mData) == 0 {
		t.Fatalf("signed media failed: %d ct=%q len=%d", mResp.StatusCode, mResp.Header.Get("Content-Type"), len(mData))
	}
	badSigResp, _ := http.Get(ts.URL + mediaURL + "0")
	_ = badSigResp.Body.Close()
	if badSigResp.StatusCode != 403 {
		t.Fatalf("tampered sig = %d, want 403", badSigResp.StatusCode)
	}
	wrongBearerReq, _ := http.NewRequest("GET", ts.URL+mediaURL, nil)
	wrongBearerReq.Header.Set("Authorization", "Bearer "+basicTok)
	wrongBearerResp, _ := http.DefaultClient.Do(wrongBearerReq)
	_ = wrongBearerResp.Body.Close()
	if wrongBearerResp.StatusCode != 403 {
		t.Fatalf("wrong bearer on signed media = %d, want 403", wrongBearerResp.StatusCode)
	}

	// Route 12: GET /v1/media/{opaque_id}
	oResp, err := http.Get(ts.URL + opaqueURL)
	if err != nil {
		t.Fatal(err)
	}
	oData, _ := io.ReadAll(oResp.Body)
	_ = oResp.Body.Close()
	if oResp.StatusCode != 200 || oResp.Header.Get("Cache-Control") != "private, max-age=86400" || len(oData) == 0 {
		t.Fatalf("opaque media failed: %d cc=%q len=%d", oResp.StatusCode, oResp.Header.Get("Cache-Control"), len(oData))
	}
	badOpaqueResp, _ := http.Get(ts.URL + "/v1/media/not-valid")
	_ = badOpaqueResp.Body.Close()
	if badOpaqueResp.StatusCode != 404 {
		t.Fatalf("bad opaque id = %d, want 404", badOpaqueResp.StatusCode)
	}

	// Route 7: GET /v1/deliveries/{delivery_id}
	resp, dBody := doJSON(t, "GET", ts.URL+"/v1/deliveries/"+deliveryID, tok, nil)
	if resp.StatusCode != 200 || dBody["status"] != "RESERVED" {
		t.Fatalf("GET delivery = %d %+v", resp.StatusCode, dBody)
	}

	// Route 8: POST /v1/deliveries/{delivery_id}/confirm (+ idempotent + conflict on release)
	resp, dBody = doJSON(t, "POST", ts.URL+"/v1/deliveries/"+deliveryID+"/confirm", tok, nil)
	if resp.StatusCode != 200 || dBody["status"] != "CONFIRMED" {
		t.Fatalf("confirm delivery = %d %+v", resp.StatusCode, dBody)
	}
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/deliveries/"+deliveryID+"/confirm", tok, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("idempotent confirm = %d, want 200", resp.StatusCode)
	}
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/deliveries/"+deliveryID+"/release", tok, nil)
	if resp.StatusCode != 409 {
		t.Fatalf("release after confirm = %d, want 409", resp.StatusCode)
	}

	// Route 10 (UNKNOWN blocks new reservations) & Route 9 (RELEASE clears pending & invalidates media)
	resp, evalBody2 := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "req-002", "user_text": "试穿一件出门的衣服", "mode": "try_on",
	})
	if resp.StatusCode != 200 || evalBody2["should_send_image"] != true {
		t.Fatalf("try_on evaluate = %d %+v", resp.StatusCode, evalBody2)
	}
	deliv2 := evalBody2["delivery_id"].(string)
	mediaURL2 := evalBody2["media_url"].(string)

	resp, dBody = doJSON(t, "POST", ts.URL+"/v1/deliveries/"+deliv2+"/unknown", tok, nil)
	if resp.StatusCode != 200 || dBody["status"] != "UNKNOWN" {
		t.Fatalf("mark unknown = %d %+v", resp.StatusCode, dBody)
	}
	// Next evaluate must report blocking_delivery_id = deliv2 and not send image
	resp, blockedBody := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "req-003", "user_text": "看看你",
	})
	if resp.StatusCode != 200 || blockedBody["blocking_delivery_id"] != deliv2 || blockedBody["should_send_image"] != false {
		t.Fatalf("expected blocked evaluation, got %+v", blockedBody)
	}
	// Release deliv2 -> media URL must now return 404
	resp, dBody = doJSON(t, "POST", ts.URL+"/v1/deliveries/"+deliv2+"/release", tok, nil)
	if resp.StatusCode != 200 || dBody["status"] != "RELEASED" {
		t.Fatalf("release after unknown = %d %+v", resp.StatusCode, dBody)
	}
	relMediaResp, _ := http.Get(ts.URL + mediaURL2)
	_ = relMediaResp.Body.Close()
	if relMediaResp.StatusCode != 404 {
		t.Fatalf("released delivery media = %d, want 404", relMediaResp.StatusCode)
	}

	// Route 3: POST /v1/characters/active -> switch to empty custom character "luna" -> zero cross-character fallback
	resp, charBody := doJSON(t, "POST", ts.URL+"/v1/characters/active", tok, map[string]any{
		"character_id": "luna",
		"name":         "露娜",
	})
	if resp.StatusCode != 200 || charBody["active_character_id"] != "luna" {
		t.Fatalf("set active character failed: %d %+v", resp.StatusCode, charBody)
	}
	resp, lunaEval := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "active",
		"request_id":   "req-luna-1",
		"user_text":    "在干嘛呢",
	})
	if resp.StatusCode != 200 || lunaEval["ok"] != false || lunaEval["should_send_image"] != false {
		t.Fatalf("expected zero cross-character fallback for luna, got %d %+v", resp.StatusCode, lunaEval)
	}
}

func TestContextPersistsExpiredStickyState(t *testing.T) {
	_, ts, _ := setupTestServer(t)
	tok := "tok-trusted-001"

	// 1st context call with empty sticky_state -> rolls new state and persists it (no media sent)
	resp, first := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu",
		"request_id":   "ctx-1",
		"user_text":    "今天好累啊",
		"mode":         "context",
		"allow_media":  false,
	})
	if resp.StatusCode != 200 || first["ok"] != true || first["should_send_image"] != false || first["is_sticky"] != false {
		t.Fatalf("first context = %d %+v", resp.StatusCode, first)
	}
	if first["delivery_id"] != nil {
		t.Fatalf("context must not reserve delivery: %+v", first)
	}
	firstItemID, _ := first["item_id"].(string)
	if firstItemID == "" {
		t.Fatalf("expected non-empty item_id on first context: %+v", first)
	}

	// 2nd context call -> reuses the persisted sticky_state instead of re-rolling
	resp, second := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu",
		"request_id":   "ctx-2",
		"user_text":    "晚饭想吃啥",
		"mode":         "context",
		"allow_media":  false,
	})
	if resp.StatusCode != 200 || second["ok"] != true || second["should_send_image"] != false || second["is_sticky"] != true {
		t.Fatalf("second context should reuse sticky_state, got %d %+v", resp.StatusCode, second)
	}
	if second["item_id"] != firstItemID {
		t.Fatalf("second context item_id = %v, want %s", second["item_id"], firstItemID)
	}

	// 3rd context call with active sticky_state and change-place wording -> remains read-only on disk
	resp, third := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu",
		"request_id":   "ctx-3",
		"user_text":    "换个地方逛逛吧",
		"mode":         "context",
		"allow_media":  false,
	})
	if resp.StatusCode != 200 || third["ok"] != true {
		t.Fatalf("third context = %d %+v", resp.StatusCode, third)
	}
	// Verify disk sticky_state was not overwritten by ctx-3
	resp, fourth := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu",
		"request_id":   "ctx-4",
		"user_text":    "继续聊聊",
		"mode":         "context",
		"allow_media":  false,
	})
	if resp.StatusCode != 200 || fourth["is_sticky"] != true || fourth["item_id"] != firstItemID {
		t.Fatalf("active sticky_state should remain intact after ctx-3, got %d %+v", resp.StatusCode, fourth)
	}
}
