package replenish

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/assets"
	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/imagegen"
	"github.com/frameless-lab/tokilife/internal/server"
)

func makeGradientPNG(t *testing.T, w, h int, variant int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var r, g, b uint8
			switch variant {
			case 0:
				// Left-to-right bright-to-dark horizontal gradient
				v := uint8(255 - (x*255)/max(1, w-1))
				r, g, b = v, v, v
			case 1:
				// Right-to-left dark-to-bright horizontal gradient (opposite dHash bits!)
				v := uint8((x * 255) / max(1, w-1))
				r, g, b = v, uint8(v/2), 200
			default:
				// Checkerboard pattern
				if ((x/32)+(y/32))%2 == 0 {
					r, g, b = 240, 220, 200
				} else {
					r, g, b = 30, 40, 60
				}
			}
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func setupReplenishFixture(t *testing.T, mockHandler http.HandlerFunc) (*Manager, *httptest.Server, string, string) {
	t.Helper()
	root := t.TempDir()
	assetsDir := filepath.Join(root, "assets")
	dataDir := filepath.Join(root, "data")
	scenesDir := filepath.Join(root, "scenes")
	settingsPath := filepath.Join(root, ".local_settings.json")

	if err := os.MkdirAll(filepath.Join(scenesDir, "day"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(scenesDir, "try_on"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write scene plates: day/balcony.png and try_on/mirror_empty.png (time_slot="any")
	if err := os.WriteFile(filepath.Join(scenesDir, "day", "balcony.png"), makeGradientPNG(t, 64, 64, 0), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scenesDir, "try_on", "mirror_empty.png"), makeGradientPNG(t, 64, 64, 1), 0o644); err != nil {
		t.Fatal(err)
	}

	// Write character reference + character-specific style anchor
	charRef := filepath.Join(root, "luna_ref.png")
	styleAnchor := filepath.Join(root, "luna_style.png")
	if err := os.WriteFile(charRef, makeGradientPNG(t, 64, 64, 2), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(styleAnchor, makeGradientPNG(t, 64, 64, 0), 0o644); err != nil {
		t.Fatal(err)
	}

	// Configure .local_settings.json with API key, enabled replenish, library_paths, and luna profile
	settingsJSON := map[string]any{
		"volcengine_api_key": "mock-ark-secret-1234",
		"library_paths": map[string]string{
			"scenes_dir": scenesDir,
		},
		"async_replenish": map[string]any{
			"enabled":              true,
			"preset":               "frequent",
			"max_daily_count":      10,
			"min_interval_minutes": 5,
			"max_daily_cny":        10.0,
			"model":                "doubao-seedream-5-5-261028",
			"acknowledged_billing": true,
		},
		"active_character_id": "luna",
		"characters": map[string]any{
			"luna": map[string]string{
				"id":              "luna",
				"name":            "露娜",
				"reference_image": charRef,
				"style_anchor":    styleAnchor,
			},
		},
	}
	rawSettings, _ := json.MarshalIndent(settingsJSON, "", "  ")
	if err := os.WriteFile(settingsPath, rawSettings, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServiceConfig{
		DataDir:        dataDir,
		CharacterOrder: []string{"dafeyu"},
		Characters: map[string]config.CharacterSettings{
			"dafeyu": {AssetsDir: assetsDir, Timezone: "Asia/Shanghai"},
		},
		Owners: map[string]config.OwnerSettings{
			"owner-alpha": {TokenEnv: "T1", CharacterIDs: []string{"dafeyu"}},
		},
	}

	mockSrv := httptest.NewServer(mockHandler)
	t.Cleanup(mockSrv.Close)

	provCfg := imagegen.DefaultProvidersConfig()
	pc := provCfg.Providers[config.SeedreamProvider]
	pc.BaseURL = mockSrv.URL
	pc.MaxRetries = 0
	provCfg.Providers[config.SeedreamProvider] = pc

	mgr, err := NewManager(cfg, Options{
		SettingsPath:   settingsPath,
		ProviderConfig: provCfg,
		HTTPClient:     mockSrv.Client(),
		WorkerCount:    2,
		QueueSize:      8,
		MinImageDim:    512,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(mgr.Shutdown)
	return mgr, mockSrv, root, dataDir
}

func waitForTaskStatus(t *testing.T, mgr *Manager, wantStatuses ...string) map[string]any {
	t.Helper()
	want := make(map[string]bool, len(wantStatuses))
	for _, s := range wantStatuses {
		want[s] = true
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snap := mgr.StatusSnapshot()
		if tasks, ok := snap["recent_tasks"].([]any); ok && len(tasks) > 0 {
			last, _ := tasks[len(tasks)-1].(map[string]any)
			if st, _ := last["status"].(string); want[st] {
				return last
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for task status %v; snapshot=%+v", wantStatuses, mgr.StatusSnapshot())
	return nil
}

func TestConcurrentDedupAndStyleAnchorAndTryOnNightFallback(t *testing.T) {
	genPNG := makeGradientPNG(t, 512, 512, 1)
	genB64 := base64.StdEncoding.EncodeToString(genPNG)

	var callCount atomic.Int32
	var capturedMu sync.Mutex
	var capturedPrompt string
	var capturedRefCount int

	mgr, _, _, dataDir := setupReplenishFixture(t, func(w http.ResponseWriter, r *http.Request) {
		callCount.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		capturedMu.Lock()
		capturedPrompt, _ = body["prompt"].(string)
		if imgs, ok := body["image"].([]any); ok {
			capturedRefCount = len(imgs)
		}
		capturedMu.Unlock()
		time.Sleep(80 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]string{{"b64_json": genB64}},
		})
	})

	req := server.ReplenishGapRequest{
		CharacterID: "luna",
		OwnerID:     "owner-alpha",
		ReqMode:     "try_on",
		Result: map[string]any{
			"should_send_image": false,
			"reason":            "scene_unavailable",
			"mode":              "try_on",
			"room":              "home",
			"time_slot":         "late_night",
			"outfit_id":         "coat",
			"scene_tag":         "mirror",
		},
		Catalog: map[string]assets.Asset{},
	}

	// Fire 8 concurrent PlanGap hooks with identical gap key -> only 1 Mock Provider call allowed!
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hook := mgr.PlanGap(req)
			hook()
		}()
	}
	wg.Wait()

	task := waitForTaskStatus(t, mgr, "passed")
	if callCount.Load() != 1 {
		t.Fatalf("expected exactly 1 mock provider call under 8x concurrency, got %d", callCount.Load())
	}

	// Verify character-specific style anchor (3 refs) + late_night warm-light fallback prompt
	capturedMu.Lock()
	prompt := capturedPrompt
	refCount := capturedRefCount
	capturedMu.Unlock()

	if refCount != 3 {
		t.Errorf("expected 3 ref images (char + scene + style_anchor), got %d", refCount)
	}
	if !strings.Contains(prompt, "以图3锁定该角色自有画风与上色质感") {
		t.Errorf("prompt missing style anchor note: %s", prompt)
	}
	if !strings.Contains(prompt, "柔和暖黄室内灯光") || !strings.Contains(prompt, "微暗夜景") {
		t.Errorf("prompt missing late_night warm-light fallback correction: %s", prompt)
	}

	// Verify try_on fallback did NOT pollute missing_plates
	snap := mgr.StatusSnapshot()
	if mp, _ := snap["missing_plates"].([]any); len(mp) != 0 {
		t.Errorf("expected empty missing_plates on try_on fallback, got %+v", mp)
	}

	// Verify generated manifest.json strictly carries owner_id and character_id
	manifestPath := filepath.Join(dataDir, "generated", "luna", "manifest.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read generated manifest: %v", err)
	}
	var mf assets.ManifestFile
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal generated manifest: %v", err)
	}
	if len(mf.Items) != 1 {
		t.Fatalf("expected 1 generated item, got %d", len(mf.Items))
	}
	it := mf.Items[0]
	if it.OwnerID != "owner-alpha" || it.CharacterID != "luna" || it.Mode != "try_on" {
		t.Errorf("unexpected generated manifest entry: %+v (task=%+v)", it, task)
	}
}

func TestPureGoDHashNearDuplicateRejection(t *testing.T) {
	// Unit-level dHash distance check
	dir := t.TempDir()
	p0 := filepath.Join(dir, "grad0.png")
	p0Copy := filepath.Join(dir, "grad0_copy.png")
	p1 := filepath.Join(dir, "grad1.png")
	_ = os.WriteFile(p0, makeGradientPNG(t, 512, 512, 0), 0o644)
	_ = os.WriteFile(p0Copy, makeGradientPNG(t, 512, 512, 0), 0o644)
	_ = os.WriteFile(p1, makeGradientPNG(t, 512, 512, 1), 0o644)

	if !IsNearDuplicate(p0Copy, []string{p0}, DefaultDHashThreshold) {
		t.Fatalf("expected identical image to be flagged as near duplicate")
	}
	if IsNearDuplicate(p1, []string{p0}, DefaultDHashThreshold) {
		t.Fatalf("expected opposite gradient image NOT to be flagged as near duplicate")
	}

	// End-to-end manager quality gate rejects near-duplicate generated image
	dupB64 := base64.StdEncoding.EncodeToString(makeGradientPNG(t, 512, 512, 0))
	mgr, _, root, _ := setupReplenishFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]string{{"b64_json": dupB64}},
		})
	})

	peerPath := filepath.Join(root, "peer_balcony.png")
	if err := os.WriteFile(peerPath, makeGradientPNG(t, 512, 512, 0), 0o644); err != nil {
		t.Fatal(err)
	}

	// Repeat-scene threshold is 2 hits: fire 2 calls so 2nd triggers generation
	req := server.ReplenishGapRequest{
		CharacterID: "luna",
		OwnerID:     "owner-alpha",
		ReqMode:     "daily",
		Result: map[string]any{
			"should_send_image": true,
			"room":              "home",
			"time_slot":         "day",
			"daily_outfit":      "coat",
			"scene_tag":         "balcony",
		},
		Catalog: map[string]assets.Asset{
			"peer_1": {
				ID: "peer_1", CharacterID: "luna", MediaType: "image", Room: "home",
				TimeSlot: "day", Outfit: "coat", SceneTag: "balcony", Mode: "daily", AbsPath: peerPath,
			},
		},
	}
	mgr.PlanGap(req)()
	mgr.PlanGap(req)()

	task := waitForTaskStatus(t, mgr, "rejected")
	if task["reason"] != "near_duplicate" {
		t.Fatalf("expected rejection reason near_duplicate, got %+v", task)
	}
}

func TestGracefulShutdownCancelsInFlightWithoutCorruptingManifest(t *testing.T) {
	started := make(chan struct{}, 1)
	unblock := make(chan struct{})
	defer close(unblock)
	mgr, _, _, dataDir := setupReplenishFixture(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-unblock:
		}
	})

	req := server.ReplenishGapRequest{
		CharacterID: "luna",
		OwnerID:     "owner-alpha",
		ReqMode:     "daily",
		Result: map[string]any{
			"should_send_image": false,
			"reason":            "scene_unavailable",
			"room":              "home",
			"time_slot":         "day",
			"daily_outfit":      "coat",
			"scene_tag":         "balcony",
		},
		Catalog: map[string]assets.Asset{},
	}
	mgr.PlanGap(req)()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatalf("mock provider was never called")
	}

	// Shutdown while provider is blocked must cancel context and finish promptly
	done := make(chan struct{})
	go func() {
		mgr.Shutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("Shutdown blocked instead of cancelling in-flight provider")
	}

	// Verify no partial/corrupt manifest.json was created
	manifestPath := filepath.Join(dataDir, "generated", "luna", "manifest.json")
	if _, err := os.Stat(manifestPath); err == nil {
		t.Fatalf("expected no manifest.json to be written for cancelled task")
	}
}

func TestUncertainChargePausesWithoutRetry(t *testing.T) {
	var calls atomic.Int32
	mgr, _, _, _ := setupReplenishFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(503) })
	req := server.ReplenishGapRequest{CharacterID: "luna", OwnerID: "owner-alpha", ReqMode: "daily", Result: map[string]any{
		"should_send_image": false, "reason": "scene_unavailable", "room": "home", "time_slot": "day", "daily_outfit": "coat", "scene_tag": "balcony",
	}, Catalog: map[string]assets.Asset{}}
	mgr.PlanGap(req)()
	waitForTaskStatus(t, mgr, "unknown")
	cfg, err := mgr.settings.EffectiveReplenishConfig(mgr.keyEnv)
	if err != nil || cfg.Enabled || cfg.AcknowledgedBilling || calls.Load() != 1 {
		t.Fatal("ambiguous result should stop paid requests")
	}
}

func TestRevokedAuthorizationCancelsQueuedJob(t *testing.T) {
	var calls atomic.Int32
	mgr, _, _, _ := setupReplenishFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	approved, _ := mgr.settings.EffectiveReplenishConfig(mgr.keyEnv)
	key, _, _ := mgr.settings.EffectiveKey(mgr.keyEnv, config.SeedreamProvider)
	off := false
	if _, err := mgr.settings.SaveReplenishConfig(config.ReplenishConfigPatch{Enabled: &off}, mgr.keyEnv); err != nil {
		t.Fatal(err)
	}
	mgr.executeTask(shotPlan{Task: map[string]any{"task_id": "queued", "character_id": "luna", "model": approved.Model}}, key, approved)
	if calls.Load() != 0 {
		t.Fatal("charged a revoked job")
	}
}

func TestLateNightDailyRejectsNonLoungeGap(t *testing.T) {
	base := server.ReplenishGapRequest{
		CharacterID: "dafeyu",
		OwnerID:     "owner-alpha",
		ReqMode:     "daily",
		Catalog:     map[string]assets.Asset{},
		Result: map[string]any{
			"should_send_image": false,
			"reason":            "scene_unavailable",
			"room":              "home",
			"time_slot":         "late_night",
			"daily_outfit":      "02_plaid",
			"scene_tag":         "desk",
		},
	}
	if gap := detectGap(base); gap != nil {
		t.Fatalf("expected nil gap for late_night non-lounge daily outfit, got %+v", gap)
	}

	lounge := base
	lounge.Result = map[string]any{
		"should_send_image": false,
		"reason":            "scene_unavailable",
		"room":              "home",
		"time_slot":         "late_night",
		"daily_outfit":      "12_home_casual",
		"scene_tag":         "desk",
	}
	if gap := detectGap(lounge); gap == nil || gap.Outfit != "12_home_casual" {
		t.Fatalf("expected valid gap for late_night home lounge outfit, got %+v", gap)
	}

	tryOn := base
	tryOn.ReqMode = "try_on"
	if gap := detectGap(tryOn); gap == nil || gap.Mode != "try_on" {
		t.Fatalf("expected try_on to remain allowed in late_night, got %+v", gap)
	}
}

func TestCameraModeAndLivingPrompt(t *testing.T) {
	// 1. Empty slice default -> candid (no eye contact)
	reqCandid := server.ReplenishGapRequest{
		CharacterID: "dafeyu",
		OwnerID:     "owner-alpha",
		ReqMode:     "daily",
		UserText:    "发张你在书桌的照片看看",
		Catalog:     map[string]assets.Asset{},
		Result: map[string]any{
			"should_send_image": false,
			"reason":            "scene_unavailable",
			"room":              "home",
			"time_slot":         "day",
			"daily_outfit":      "03_urban_casual",
			"scene_tag":         "desk",
		},
	}
	g1 := detectGap(reqCandid)
	if g1 == nil || g1.CameraMode != "candid" {
		t.Fatalf("expected candid camera mode for empty daily slice, got %+v", g1)
	}
	p1 := BuildPrompt(map[string]any{"mode": "daily", "time_slot": "day", "scene_tag": "desk", "camera_mode": g1.CameraMode})
	if !strings.Contains(p1, "不看镜头") {
		t.Fatalf("expected candid prompt to enforce no-eye-contact, got %q", p1)
	}

	// 2. Thin slice with 1 existing non-POV photo -> automatically mixes in true POV
	reqPOV := reqCandid
	reqPOV.Result = map[string]any{
		"should_send_image": true,
		"room":              "home",
		"time_slot":         "day",
		"daily_outfit":      "03_urban_casual",
		"scene_tag":         "desk",
	}
	reqPOV.Catalog = map[string]assets.Asset{
		"existing_1": {
			ID: "existing_1", MediaType: "image", Room: "home", TimeSlot: "day",
			Outfit: "03_urban_casual", SceneTag: "desk", Tags: []string{"home", "day", "desk"},
		},
	}
	g2 := detectGap(reqPOV)
	if g2 == nil || g2.CameraMode != "pov" {
		t.Fatalf("expected pov camera mode when slice has 1 non-POV photo, got %+v", g2)
	}
	p2 := BuildPrompt(map[string]any{"mode": "daily", "time_slot": "day", "scene_tag": "desk", "camera_mode": g2.CameraMode})
	if !strings.Contains(p2, "第一人称POV") || !strings.Contains(p2, "不出现人物头部和脸部") {
		t.Fatalf("expected true POV prompt, got %q", p2)
	}

	// 3. Explicit selfie request -> selfie camera mode
	reqSelfie := reqCandid
	reqSelfie.UserText = "发张自拍给我看看你的脸"
	g3 := detectGap(reqSelfie)
	if g3 == nil || g3.CameraMode != "selfie" {
		t.Fatalf("expected selfie camera mode for explicit selfie request, got %+v", g3)
	}
	p3 := BuildPrompt(map[string]any{"mode": "daily", "time_slot": "day", "scene_tag": "desk", "camera_mode": g3.CameraMode})
	if !strings.Contains(p3, "前置自拍机位") {
		t.Fatalf("expected selfie prompt, got %q", p3)
	}
}

func TestDetectGapSisterRefusalUsesFlashSingleAnchor(t *testing.T) {
	req := server.ReplenishGapRequest{
		Result: map[string]any{
			"should_send_image":     false,
			"limit_reached":         true,
			"reason":                "photo_limit",
			"sister_refusal_trigger": true,
			"sister_parent_path":    "/tmp/sofa_1.png",
			"room":                  "home",
			"time_slot":             "late_night",
			"daily_outfit":          "17_bunny_pajama",
			"scene_tag":             "gaming",
		},
		Catalog: map[string]assets.Asset{},
	}
	g := detectGap(req)
	if g == nil || g.ReasonKind != "sister_refusal" || g.ParentPath != "/tmp/sofa_1.png" {
		t.Fatalf("expected sister_refusal gap with parent path, got %+v", g)
	}
	p := BuildPrompt(map[string]any{"reason_kind": g.ReasonKind})
	if !strings.Contains(p, "严禁起身、走动") || !strings.Contains(p, "微动作") {
		t.Fatalf("expected strict small-motion prompt for sister_refusal, got %q", p)
	}
}

func TestWaitInflightCompletionTimeoutAndCancel(t *testing.T) {
	gate := make(chan struct{})
	var closeOnce sync.Once
	defer closeOnce.Do(func() { close(gate) })

	validPNG := makeGradientPNG(t, 512, 512, 2)
	mgr, srv, _, _ := setupReplenishFixture(t, func(w http.ResponseWriter, r *http.Request) {
		<-gate
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString(validPNG)}},
		})
	})
	defer srv.Close()
	defer mgr.Shutdown()

	parentFile := filepath.Join(t.TempDir(), "sofa_1.png")
	if err := os.WriteFile(parentFile, makeGradientPNG(t, 512, 512, 0), 0o644); err != nil {
		t.Fatal(err)
	}

	req := server.ReplenishGapRequest{
		CharacterID: "luna",
		OwnerID:     "owner1",
		Result: map[string]any{
			"should_send_image":      false,
			"limit_reached":          true,
			"reason":                 "photo_limit",
			"sister_refusal_trigger": true,
			"sister_parent_path":     parentFile,
			"room":                   "home",
			"time_slot":              "day",
			"daily_outfit":           "03_urban_casual",
			"scene_tag":              "sofa",
		},
		Catalog: map[string]assets.Asset{},
	}
	gapKey := BuildGapKey("luna", "owner1", "daily", "day", "sofa", "03_urban_casual")

	// Not inflight yet -> returns (false, false) immediately.
	if inf, ok := mgr.WaitInflight(context.Background(), gapKey, 50*time.Millisecond); inf || ok {
		t.Fatalf("expected (false, false) when not inflight, got (%v, %v)", inf, ok)
	}

	// Enqueue job while blocked on gate.
	mgr.PlanGap(req)()

	// 1. Timeout returns (true, false).
	if inf, ok := mgr.WaitInflight(context.Background(), gapKey, 30*time.Millisecond); !inf || ok {
		t.Fatalf("expected (true, false) on timeout, got (%v, %v)", inf, ok)
	}

	// 2. Cancelled context returns (true, false) immediately.
	ctxCancel, cancel := context.WithCancel(context.Background())
	cancel()
	if inf, ok := mgr.WaitInflight(ctxCancel, gapKey, 2*time.Second); !inf || ok {
		t.Fatalf("expected (true, false) on cancelled ctx, got (%v, %v)", inf, ok)
	}

	// 3. Unblock worker -> WaitInflight returns (true, true).
	closeOnce.Do(func() { close(gate) })
	if inf, ok := mgr.WaitInflight(context.Background(), gapKey, 2*time.Second); !inf || !ok {
		t.Fatalf("expected (true, true) after worker completes, got (%v, %v)", inf, ok)
	}
}

func makeImageWithHammingDistance(t *testing.T, targetDist int) ([]byte, []byte) {
	t.Helper()
	baseBytes := makeGradientPNG(t, 512, 512, 0)
	baseHash, err := ComputeDHashBytes(baseBytes)
	if err != nil {
		t.Fatal(err)
	}
	// Construct a 9x8 synthetic image whose dHash differs from baseHash by exactly targetDist bits.
	var wantHash uint64
	if targetDist > 0 {
		wantHash = baseHash ^ ((uint64(1) << targetDist) - 1)
	} else {
		wantHash = baseHash
	}
	img := image.NewRGBA(image.Rect(0, 0, 512, 512))
	// Paint 8 horizontal bands matching 8 rows, with 9 columns mapped to 512px smoothly via step blocks.
	// Wait: BiLinear scaling averages neighbors, so using sharp 9x8 pixel image scaled cleanly or direct 512x512 blocks works best;
	// verify actual HammingDistance and adjust if needed.
	for row := 0; row < 8; row++ {
		// Build 9 column luminances for this row.
		cols := make([]uint8, 9)
		cols[0] = 128
		for col := 0; col < 8; col++ {
			bitIdx := 63 - (row*8 + col)
			bit := (wantHash >> bitIdx) & 1
			if bit == 1 {
				// left > right
				if cols[col] < 40 {
					cols[col] = 200
				}
				cols[col+1] = cols[col] - 20
			} else {
				// left <= right
				if cols[col] > 215 {
					cols[col] = 50
				}
				cols[col+1] = cols[col] + 20
			}
		}
		y0 := row * 64
		y1 := (row + 1) * 64
		for y := y0; y < y1; y++ {
			for x := 0; x < 512; x++ {
				col := (x * 9) / 512
				if col > 8 {
					col = 8
				}
				v := cols[col]
				img.SetRGBA(x, y, color.RGBA{R: v, G: v, B: v, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	candBytes := buf.Bytes()
	candHash, err := ComputeDHashBytes(candBytes)
	if err != nil {
		t.Fatal(err)
	}
	// Make baseBytes also use the same clean synthetic generator when targetDist==0/2/3 so distance is exact.
	_ = candHash
	return baseBytes, candBytes
}

func TestSisterRefusalDHashThresholdAndDistanceRecorded(t *testing.T) {
	// Use synthetic 9x8-aligned images to get exact Hamming distances 0, 2, 3.
	dir := t.TempDir()
	peerPath := filepath.Join(dir, "peer.png")
	_, peerBytes := makeImageWithHammingDistance(t, 0)
	if err := os.WriteFile(peerPath, peerBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	peerHash, err := ComputeDHash(peerPath)
	if err != nil {
		t.Fatal(err)
	}

	// Build two candidate images with exact distance 2 (should pass sister_refusal, fail repeat_scene) and 0 (should fail sister_refusal).
	buildCandWithExactDist := func(want int) []byte {
		for try := 0; try < 64; try++ {
			var wantHash uint64
			if want == 0 {
				wantHash = peerHash
			} else {
				wantHash = peerHash ^ ((uint64(1) << want) - 1)
			}
			img := image.NewRGBA(image.Rect(0, 0, 512, 512))
			for row := 0; row < 8; row++ {
				cols := make([]uint8, 9)
				cols[0] = 128
				for col := 0; col < 8; col++ {
					bitIdx := 63 - (row*8 + col)
					if ((wantHash >> bitIdx) & 1) == 1 {
						cols[col+1] = cols[col] - 12
					} else {
						cols[col+1] = cols[col] + 12
					}
				}
				for y := row * 64; y < (row+1)*64; y++ {
					for x := 0; x < 512; x++ {
						col := (x * 9) / 512
						v := cols[col]
						img.SetRGBA(x, y, color.RGBA{R: v, G: v, B: v, A: 255})
					}
				}
			}
			var buf bytes.Buffer
			_ = png.Encode(&buf, img)
			h, _ := ComputeDHashBytes(buf.Bytes())
			if HammingDistance(peerHash, h) == want {
				return buf.Bytes()
			}
		}
		t.Fatalf("failed to synthesize image with hamming distance %d", want)
		return nil
	}

	candDist0 := buildCandWithExactDist(0)
	candDist2 := buildCandWithExactDist(2)

	// 1. sister_refusal with distance=2 -> passes (> SisterDHashThreshold=1) and records dhash_distance=2.
	var serveBytes atomic.Value
	serveBytes.Store(candDist2)
	mgr, srv, _, _ := setupReplenishFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString(serveBytes.Load().([]byte))}},
		})
	})
	defer srv.Close()
	defer mgr.Shutdown()

	mgr.PlanGap(server.ReplenishGapRequest{
		CharacterID: "luna",
		OwnerID:     "owner1",
		Result: map[string]any{
			"should_send_image":      false,
			"limit_reached":          true,
			"reason":                 "photo_limit",
			"sister_refusal_trigger": true,
			"sister_parent_path":     peerPath,
			"room":                   "home",
			"time_slot":              "day",
			"daily_outfit":           "03_urban_casual",
			"scene_tag":              "sofa",
		},
		Catalog: map[string]assets.Asset{},
	})()
	taskPassed := waitForTaskStatus(t, mgr, "passed")
	if toInt(taskPassed["dhash_distance"]) != 2 {
		t.Fatalf("expected passed task to record dhash_distance=2, got %+v", taskPassed)
	}

	// 2. sister_refusal with distance=0 -> rejected (<= SisterDHashThreshold=1) and records dhash_distance=0.
	serveBytes.Store(candDist0)
	mgr2, srv2, _, _ := setupReplenishFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString(serveBytes.Load().([]byte))}},
		})
	})
	defer srv2.Close()
	defer mgr2.Shutdown()

	mgr2.PlanGap(server.ReplenishGapRequest{
		CharacterID: "luna",
		OwnerID:     "owner1",
		Result: map[string]any{
			"should_send_image":      false,
			"limit_reached":          true,
			"reason":                 "photo_limit",
			"sister_refusal_trigger": true,
			"sister_parent_path":     peerPath,
			"room":                   "home",
			"time_slot":              "day",
			"daily_outfit":           "03_urban_casual",
			"scene_tag":              "sofa",
		},
		Catalog: map[string]assets.Asset{},
	})()
	taskRej := waitForTaskStatus(t, mgr2, "rejected")
	if taskRej["reason"] != "near_duplicate" || toInt(taskRej["dhash_distance"]) != 0 {
		t.Fatalf("expected rejected task with near_duplicate and dhash_distance=0, got %+v", taskRej)
	}
}
