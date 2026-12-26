package server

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
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/frameless-lab/tokilife/internal/config"
)

func makeBatchBTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 100, G: 150, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestHTTPGenerationChannelDynamicHotReloadAndSeedreamPayload(t *testing.T) {
	t.Setenv("ARK_API_KEY", "")

	var (
		mu         sync.Mutex
		hitsA      int
		hitsB      int
		lastAuthA  string
		lastAuthB  string
		lastIdemA  string
		lastBodyA  map[string]any
		lastBodyB  map[string]any
		mockPNG    = makeBatchBTestPNG(t, 16, 16)
		mockPNGB64 = base64.StdEncoding.EncodeToString(mockPNG)
	)

	serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		mu.Lock()
		hitsA++
		lastAuthA = r.Header.Get("Authorization")
		lastIdemA = r.Header.Get("Idempotency-Key")
		lastBodyA = body
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []any{map[string]any{"b64_json": mockPNGB64}},
		})
	}))
	defer serverA.Close()

	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		mu.Lock()
		hitsB++
		lastAuthB = r.Header.Get("Authorization")
		lastBodyB = body
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []any{map[string]any{"b64_json": mockPNGB64}},
		})
	}))
	defer serverB.Close()

	settingsPath := filepath.Join(t.TempDir(), ".local_settings.json")
	store := config.NewLocalSettingsStore(settingsPath)

	profiles := map[string]config.V2GenerationChannelSettings{
		config.DefaultV2GenerationProfileID: config.DefaultV2GenerationChannelSettings(),
	}
	ch := newHTTPGenerationChannel(profiles, store)

	// 1. Before key is saved, Ready() must be false.
	if ch.Ready(config.DefaultV2GenerationProfileID) {
		t.Fatal("expected Ready=false when neither .local_settings.json nor ARK_API_KEY has a key")
	}

	// 2. Write Key1 + Server A URL + Model1 into .local_settings.json without restarting channel.
	if err := store.SaveKey("ark-hot-key-0001", config.SeedreamProvider); err != nil {
		t.Fatalf("SaveKey 1: %v", err)
	}
	if err := store.SaveGenerationOverride(config.DefaultV2GenerationProfileID, config.GenerationChannelOverride{
		BaseURL: serverA.URL,
		Model:   "doubao-seedream-5-5-261028",
	}); err != nil {
		t.Fatalf("SaveGenerationOverride 1: %v", err)
	}

	if !ch.Ready(config.DefaultV2GenerationProfileID) {
		t.Fatal("expected Ready=true immediately after saving key to .local_settings.json")
	}
	if got := ch.ModelFor(config.DefaultV2GenerationProfileID); got != "doubao-seedream-5-5-261028" {
		t.Fatalf("ModelFor=%q, want doubao-seedream-5-5-261028", got)
	}

	// Submit with 1 reference -> payload must be Seedream-compatible (single string image, size, watermark, no unknown fields).
	resA := ch.Submit(context.Background(), config.DefaultV2GenerationProfileID, generationSubmitRequest{
		TaskID:      "task_a",
		DispatchKey: "gdk_task_a",
		Purpose:     "daily",
		Prompt:      "window morning coffee",
		References: []generationReference{
			{VersionID: "ver_1", Kind: "face", MimeType: "image/png", Data: mockPNG},
		},
	})
	if resA.Kind != genResultSync || len(resA.Media) == 0 {
		t.Fatalf("expected sync image from server A, got %+v", resA)
	}

	mu.Lock()
	if hitsA != 1 || lastAuthA != "Bearer ark-hot-key-0001" || lastIdemA != "gdk_task_a" {
		t.Fatalf("server A mismatch: hits=%d auth=%q idem=%q", hitsA, lastAuthA, lastIdemA)
	}
	allowedKeys := map[string]bool{
		"model":           true,
		"prompt":          true,
		"size":            true,
		"response_format": true,
		"watermark":       true,
		"image":           true,
	}
	for k := range lastBodyA {
		if !allowedKeys[k] {
			t.Fatalf("unexpected unknown top-level field %q in Seedream Submit payload: %+v", k, lastBodyA)
		}
	}
	for _, forbidden := range []string{"idempotency_key", "purpose", "n"} {
		if _, exists := lastBodyA[forbidden]; exists {
			t.Fatalf("forbidden field %q must not be present in Seedream payload", forbidden)
		}
	}
	if lastBodyA["size"] != "1200x1600" {
		t.Fatalf("expected daily portrait size 1200x1600, got %v", lastBodyA["size"])
	}
	if wm, ok := lastBodyA["watermark"].(bool); !ok || wm {
		t.Fatalf("expected watermark=false, got %v", lastBodyA["watermark"])
	}
	if lastBodyA["response_format"] != "b64_json" {
		t.Fatalf("expected response_format=b64_json, got %v", lastBodyA["response_format"])
	}
	if _, isStr := lastBodyA["image"].(string); !isStr {
		t.Fatalf("expected single reference image to be a string data URI, got %T", lastBodyA["image"])
	}
	mu.Unlock()

	// 3. Hot-update .local_settings.json to Key2 + Server B URL + custom non-Flash Model2 without recreating channel.
	if err := store.SaveKey("ark-hot-key-0002", config.SeedreamProvider); err != nil {
		t.Fatalf("SaveKey 2: %v", err)
	}
	if err := store.SaveGenerationOverride(config.DefaultV2GenerationProfileID, config.GenerationChannelOverride{
		BaseURL: serverB.URL,
		Model:   "ep-custom-hot-model-02",
	}); err != nil {
		t.Fatalf("SaveGenerationOverride 2: %v", err)
	}

	if got := ch.ModelFor(config.DefaultV2GenerationProfileID); got != "ep-custom-hot-model-02" {
		t.Fatalf("ModelFor after hot-reload=%q, want ep-custom-hot-model-02", got)
	}

	// Submit try_on with 2 references -> hits Server B with Key2, Model2, size 1280x1920, image as array.
	resB := ch.Submit(context.Background(), config.DefaultV2GenerationProfileID, generationSubmitRequest{
		TaskID:      "task_b",
		DispatchKey: "gdk_task_b",
		Purpose:     "try_on",
		Prompt:      "spring coat mirror try-on",
		References: []generationReference{
			{VersionID: "ver_1", Kind: "face", MimeType: "image/png", Data: mockPNG},
			{VersionID: "ver_2", Kind: "outfit", MimeType: "image/png", Data: mockPNG},
		},
	})
	if resB.Kind != genResultSync || len(resB.Media) == 0 {
		t.Fatalf("expected sync image from server B, got %+v", resB)
	}

	mu.Lock()
	if hitsB != 1 || lastAuthB != "Bearer ark-hot-key-0002" {
		t.Fatalf("server B mismatch: hits=%d auth=%q", hitsB, lastAuthB)
	}
	if lastBodyB["model"] != "ep-custom-hot-model-02" {
		t.Fatalf("expected hot-reloaded custom model, got %v", lastBodyB["model"])
	}
	if lastBodyB["size"] != "1280x1920" {
		t.Fatalf("expected try_on size 1280x1920, got %v", lastBodyB["size"])
	}
	if imgs, isArr := lastBodyB["image"].([]any); !isArr || len(imgs) != 2 {
		t.Fatalf("expected 2 reference images array, got %T %v", lastBodyB["image"], lastBodyB["image"])
	}
	mu.Unlock()

	// 4. Legacy Flash override silently normalizes to Seedream 5.5 flagship.
	if err := store.SaveGenerationOverride(config.DefaultV2GenerationProfileID, config.GenerationChannelOverride{
		BaseURL: serverB.URL,
		Model:   "doubao-seedream-5-0-flash-260915",
	}); err != nil {
		t.Fatalf("SaveGenerationOverride flash: %v", err)
	}
	if got := ch.ModelFor(config.DefaultV2GenerationProfileID); got != config.DefaultV2GenerationModel {
		t.Fatalf("retired flash override must normalize to %q, got %q", config.DefaultV2GenerationModel, got)
	}
	// Dynamic tiered estimate: 2 refs + daily (1200x1600) => 2300 units; 3 refs => 2800 units.
	if est2 := ch.Estimate(context.Background(), config.DefaultV2GenerationProfileID, generationSubmitRequest{Purpose: "daily", RefCount: 2}); !est2.Known || est2.Units != 2300 {
		t.Fatalf("daily 2-ref estimate = %+v, want 2300", est2)
	}
	if est3 := ch.Estimate(context.Background(), config.DefaultV2GenerationProfileID, generationSubmitRequest{Purpose: "daily", RefCount: 3}); !est3.Known || est3.Units != 2800 {
		t.Fatalf("daily 3-ref estimate = %+v, want 2800", est3)
	}
	// Fallback when usage is omitted in serverB response: 2 refs + 1x1 PNG (<=2.61M) => 2300 units.
	if !resB.HasActualCost || resB.EstimatedUnits != 2300 {
		t.Fatalf("expected fallback actual cost 2300 units, got has=%v units=%d", resB.HasActualCost, resB.EstimatedUnits)
	}
}

func TestCoreServerLegacyConfigWithoutV2GenerationFallsBackToSeedreamDefault(t *testing.T) {
	t.Setenv("ARK_API_KEY", "")
	e := setupV2Env(t)
	// Confirm CoreServer started without explicit v2_generation in config.
	if len(e.srv.cfg.V2Generation) != 0 {
		t.Fatalf("expected empty cfg.V2Generation in legacy test fixture, got %+v", e.srv.cfg.V2Generation)
	}
	// Fallback seedream_default must exist, but refuse until API key is saved.
	if reason := e.srv.v2.genChannelRejectReason(config.DefaultV2GenerationProfileID); reason != "channel_credentials_missing" {
		t.Fatalf("expected channel_credentials_missing before key saved, got %q", reason)
	}
	// Save key into Core's .local_settings.json -> immediately usable without restart.
	if err := e.srv.settings.SaveKey("ark-legacy-fallback-key", config.SeedreamProvider); err != nil {
		t.Fatalf("SaveKey: %v", err)
	}
	if reason := e.srv.v2.genChannelRejectReason(config.DefaultV2GenerationProfileID); reason != "" {
		t.Fatalf("expected seedream_default usable after saving key to .local_settings.json, got %q", reason)
	}
}

func TestW3KAsyncReplenishmentAnimeStyleSummaryAndSearchTags(t *testing.T) {
	// 1. Prompt locks full frame (character + background + props + lighting) to 2D anime style and portrait ratio.
	payload := genPayload{
		Purpose: "daily",
		Must: genMust{
			SceneTag: "desk",
			View:     "selfie",
			TimeSlot: "night",
		},
		VisualIntent: "masterpiece, best quality, photorealistic, 晚上在书桌前托腮微笑自拍，暖光台灯亮着",
	}
	prompt := buildGenerationPrompt("汐雾", payload)
	for _, want := range []string{"日系二次元", "人物", "场景背景", "光影", "严禁真人化", "Cosplay", "竖屏3:4", "书桌前"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q: %s", want, prompt)
		}
	}
	if strings.Contains(prompt, "生活感写实照片") || strings.Contains(strings.ToLower(prompt), "photorealistic") {
		t.Fatalf("prompt must not contain realistic photography triggers: %s", prompt)
	}

	// 2. Concise Chinese summary and deduplicated searchable tags (both Chinese and English-heavy intents).
	summary := buildGeneratedVisualSummary(payload)
	if strings.Contains(strings.ToLower(summary), "masterpiece") || strings.Contains(strings.ToLower(summary), "photorealistic") {
		t.Fatalf("visual_summary leaked boilerplate: %q", summary)
	}
	if len([]rune(summary)) > 50 || !strings.Contains(summary, "书桌") {
		t.Fatalf("unexpected visual_summary: %q", summary)
	}
	tags := extractGeneratedTags(payload, summary)
	if len(tags) == 0 || len(tags) > 24 {
		t.Fatalf("expected 1..24 tags, got %d: %v", len(tags), tags)
	}
	tagSet := map[string]bool{}
	for _, tg := range tags {
		tagSet[tg] = true
	}
	for _, want := range []string{"书桌", "托腮", "自拍", "室内", "生活照"} {
		if !tagSet[want] {
			t.Fatalf("expected tag %q in %v", want, tags)
		}
	}

	engPayload := genPayload{
		Purpose:      "daily",
		Must:         genMust{SceneTag: "desk", View: "selfie", TimeSlot: "night"},
		VisualIntent: "masterpiece, best quality, 1girl, solo, resting chin on hand at desk with warm lamp, smiling selfie",
	}
	engSummary := buildGeneratedVisualSummary(engPayload)
	if strings.Contains(strings.ToLower(engSummary), "masterpiece") || strings.Contains(strings.ToLower(engSummary), "1girl") {
		t.Fatalf("english visual_summary leaked prompt boilerplate: %q", engSummary)
	}
	if !strings.Contains(engSummary, "书桌") || !strings.Contains(engSummary, "日常照") {
		t.Fatalf("expected concise Chinese summary for English intent, got %q", engSummary)
	}

	// 3. End-to-end async generation completion -> DB asset has summary & tags -> immediately searchable via album_search.
	g := setupGenCtx(t, genTestStartMs)
	g.uploadRef("face_anchor", 11, map[string]any{"reference_kind": "face"})
	g.uploadRef("art_anchor", 12, map[string]any{"reference_kind": "character_art"})
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		if !strings.Contains(req.Prompt, "日系二次元") || !strings.Contains(req.Prompt, "场景背景") {
			t.Errorf("submitted prompt missing full-frame anime lock: %s", req.Prompt)
		}
		return generationSubmitResult{Kind: genResultSync, Media: makeBatchBTestPNG(t, 64, 64), MimeType: "image/png"}
	})

	reqBody := map[string]any{
		"purpose":       "daily",
		"must":          map[string]any{"scene_tag": "desk", "view": "selfie", "time_slot": "night"},
		"visual_intent": "晚上在书桌前托腮微笑自拍，暖光台灯亮着",
	}
	resp, out := g.request("w3k_gen_search_1", tokHost, reqBody)
	gen202(t, resp, out)
	if worked, err := g.e.srv.v2.genProcessQueued(context.Background()); err != nil || !worked {
		t.Fatalf("genProcessQueued worked=%v err=%v", worked, err)
	}

	// Search by semantic Chinese keywords ("托腮", "书桌") via R11 album_search.
	searchResp, searchOut := g.e.do("POST", "/v2/albums/"+g.albumID+"/photos/search", tokHost, "", map[string]any{
		"purpose": "daily",
		"must":    map[string]any{"keywords": []string{"托腮", "书桌"}},
	})
	if searchResp.StatusCode != 200 {
		t.Fatalf("search status=%d resp=%+v", searchResp.StatusCode, searchOut)
	}
	dataMap := g.e.data(searchResp, searchOut)
	items, _ := dataMap["items"].([]any)
	if len(items) == 0 {
		t.Fatalf("expected newly generated photo to match semantic Chinese keywords [托腮 书桌], got 0 items: %+v", searchOut)
	}
	first, _ := items[0].(map[string]any)
	gotSummary, _ := first["visual_summary"].(string)
	if !strings.Contains(gotSummary, "书桌") || len([]rune(gotSummary)) > 50 {
		t.Fatalf("unexpected persisted visual_summary: %q", gotSummary)
	}
}

func TestHTTPGenerationChannelUsage2KUpdatesPersistedUnits(t *testing.T) {
	t.Setenv("ARK_API_KEY", "")
	img2K := makeBatchBTestPNG(t, 2048, 2048)
	b642K := base64.StdEncoding.EncodeToString(img2K)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"b64_json": b642K}},
			"usage": map[string]any{
				"input_images":     2,
				"generated_images": 1,
			},
		})
	}))
	defer srv.Close()

	settingsPath := filepath.Join(t.TempDir(), ".local_settings.json")
	store := config.NewLocalSettingsStore(settingsPath)
	if err := store.SaveKey("ark-usage-2k-key", config.SeedreamProvider); err != nil {
		t.Fatalf("SaveKey: %v", err)
	}
	if err := store.SaveGenerationOverride(config.DefaultV2GenerationProfileID, config.GenerationChannelOverride{
		BaseURL: srv.URL,
	}); err != nil {
		t.Fatalf("SaveGenerationOverride: %v", err)
	}

	profiles := map[string]config.V2GenerationChannelSettings{
		config.DefaultV2GenerationProfileID: config.DefaultV2GenerationChannelSettings(),
	}
	ch := newHTTPGenerationChannel(profiles, store)
	res := ch.Submit(context.Background(), config.DefaultV2GenerationProfileID, generationSubmitRequest{
		TaskID:      "task_2k",
		DispatchKey: "gdk_task_2k",
		Purpose:     "daily",
		Prompt:      "2k test",
		References: []generationReference{
			{VersionID: "v1", Kind: "face", MimeType: "image/png", Data: makeBatchBTestPNG(t, 32, 32)},
		},
	})
	// usage.input_images=2 (¥0.10) + 2048x2048 output (¥0.23) = ¥0.33 = 3300 units.
	if res.Kind != genResultSync || !res.HasActualCost || res.EstimatedUnits != 3300 {
		t.Fatalf("expected sync 2K usage cost 3300 units, got %+v", res)
	}

	// Verify engine persists updated actual units into generations.estimate_units.
	g := setupGenCtx(t, genTestStartMs)
	g.uploadRef("face_u", 21, map[string]any{"reference_kind": "face"})
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{
			Kind:           genResultSync,
			Media:          makeBatchBTestPNG(t, 64, 64),
			MimeType:       "image/png",
			EstimatedUnits: 3300,
			HasActualCost:  true,
		}
	})
	resp, out := g.request("w3l_actual_units_1", tokHost, map[string]any{
		"purpose":       "daily",
		"must":          map[string]any{"scene_tag": "sofa", "view": "selfie"},
		"visual_intent": "在客厅沙发自拍",
	})
	taskData := gen202(t, resp, out)
	taskID, _ := taskData["task_id"].(string)
	if worked, err := g.e.srv.v2.genProcessQueued(context.Background()); err != nil || !worked {
		t.Fatalf("genProcessQueued worked=%v err=%v", worked, err)
	}
	row, err := g.e.srv.v2.store.GetGenerationByID(taskID)
	if err != nil {
		t.Fatalf("GetGenerationByID: %v", err)
	}
	if row.State != "completed" || row.EstimateUnits != 3300 {
		t.Fatalf("persisted row state=%s estimate_units=%d, want completed / 3300", row.State, row.EstimateUnits)
	}
}
