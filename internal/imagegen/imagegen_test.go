package imagegen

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
	"sync/atomic"
	"testing"
	"time"
)

func makeSolidPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestLoadProviderYAMLAndSeedreamPricing(t *testing.T) {
	examplePath := filepath.Join("..", "..", "config", "image_providers.example.yaml")
	cfg, err := LoadProviderConfig(examplePath)
	if err != nil {
		t.Fatalf("LoadProviderConfig: %v", err)
	}
	if cfg.DefaultProvider != "volcengine_seedream" {
		t.Fatalf("DefaultProvider = %q, want volcengine_seedream", cfg.DefaultProvider)
	}

	p55, err := CreateProvider("volcengine_seedream", cfg, "doubao-seedream-5-5-261028")
	if err != nil {
		t.Fatal(err)
	}
	// 1200x1600 (1,920,000 px <= 2,610,000): 0/1/2/3 refs => ¥0.13 / ¥0.18 / ¥0.23 / ¥0.28
	want1K := []struct {
		refs  int
		cny   float64
		units int64
	}{
		{0, 0.13, 1300},
		{1, 0.18, 1800},
		{2, 0.23, 2300},
		{3, 0.28, 2800},
	}
	for _, tc := range want1K {
		est, err := p55.EstimateCost(1, "1200x1600", false, tc.refs)
		if err != nil || est.UnitPriceCNY != tc.cny || est.UnitPriceUnits != tc.units {
			t.Fatalf("1200x1600 refs=%d got %+v err=%v, want cny=%.2f units=%d", tc.refs, est, err, tc.cny, tc.units)
		}
	}
	// Transparent 1280x1920 (2,457,600 px <= 2,610,000) with 2 refs => ¥0.23 (2300 units)
	estT, err := p55.EstimateCost(1, "1280x1920", true, 2)
	if err != nil || estT.UnitPriceCNY != 0.23 || estT.UnitPriceUnits != 2300 {
		t.Fatalf("Seedream 5.5 transparent estimate = %+v err=%v", estT, err)
	}
	// 2K tier: 2048x2048 (4,194,304 px) with 1/2 refs => ¥0.28 / ¥0.33
	if est2K1, err := p55.EstimateCost(1, "2048x2048", false, 1); err != nil || est2K1.UnitPriceCNY != 0.28 || est2K1.UnitPriceUnits != 2800 {
		t.Fatalf("2048x2048 refs=1 got %+v err=%v", est2K1, err)
	}
	if est2K2, err := p55.EstimateCost(1, "2048x2048", false, 2); err != nil || est2K2.UnitPriceCNY != 0.33 || est2K2.UnitPriceUnits != 3300 {
		t.Fatalf("2048x2048 refs=2 got %+v err=%v", est2K2, err)
	}
	// UHD tier (> 4,630,000 px): 3840x2160 (8,294,400 px) with 2 refs => ¥0.52 + ¥0.10 = ¥0.62
	if estUHD, err := p55.EstimateCost(1, "3840x2160", false, 2); err != nil || estUHD.UnitPriceCNY != 0.62 || estUHD.UnitPriceUnits != 6200 {
		t.Fatalf("3840x2160 refs=2 got %+v err=%v", estUHD, err)
	}
	// Above 8,300,000 px: 4096x4096 falls back to top tier ¥0.52 + input refs with warning
	if estCap, err := p55.EstimateCost(1, "4096x4096", false, 1); err != nil || estCap.UnitPriceCNY != 0.57 || estCap.UnitPriceUnits != 5700 || len(estCap.Warnings) == 0 {
		t.Fatalf("4096x4096 refs=1 got %+v err=%v", estCap, err)
	}
	// 0 generated images => 0 cost
	if zero := EstimateSeedream55Units(3, 0, 1200*1600); zero.TotalUnits != 0 || zero.TotalCNY != 0 {
		t.Fatalf("0 generated must cost 0, got %+v", zero)
	}

	// Retired Flash model silently falls back to Seedream 5.5 flagship.
	pFlash, err := CreateProvider("volcengine_seedream", cfg, "doubao-seedream-5-0-flash-260915")
	if err != nil {
		t.Fatal(err)
	}
	if pFlash.Model() != Seedream55DefaultModel {
		t.Fatalf("retired flash model = %q, want fallback %q", pFlash.Model(), Seedream55DefaultModel)
	}
	// Custom non-Flash model ID is preserved with billing disclaimer warning.
	pCustom, err := CreateProvider("volcengine_seedream", cfg, "ep-custom-20261226")
	if err != nil {
		t.Fatal(err)
	}
	if pCustom.Model() != "ep-custom-20261226" {
		t.Fatalf("custom model = %q, want ep-custom-20261226", pCustom.Model())
	}
	if estC, err := pCustom.EstimateCost(1, "1200x1600", false, 1); err != nil || estC.UnitPriceUnits != 1800 || len(estC.Warnings) == 0 {
		t.Fatalf("custom model estimate = %+v err=%v", estC, err)
	}
}

func TestSeedreamUsageParsingAndFallback(t *testing.T) {
	// 1. Response with explicit usage.input_images=2, usage.generated_images=1 and actual 2048x2048 PNG => ¥0.33 (3300 units)
	img2K := makeSolidPNG(t, 2048, 2048, color.RGBA{R: 120, G: 160, B: 200, A: 255})
	b642K := base64.StdEncoding.EncodeToString(img2K)
	img1K := makeSolidPNG(t, 64, 64, color.RGBA{R: 90, G: 130, B: 170, A: 255})
	b641K := base64.StdEncoding.EncodeToString(img1K)

	var mode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if mode.Load() == 0 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]string{{"b64_json": b642K}},
				"usage": map[string]any{
					"input_images":     2,
					"generated_images": 1,
				},
			})
			return
		}
		// Missing usage field: must fall back to request ref count + actual pixels
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]string{{"b64_json": b641K}},
		})
	}))
	defer srv.Close()

	cfg := DefaultProvidersConfig()
	pc := cfg.Providers["volcengine_seedream"]
	pc.BaseURL = srv.URL
	pc.APIKey = "mock-usage-key"
	pc.MaxRetries = 0
	cfg.Providers["volcengine_seedream"] = pc

	prov, err := CreateProvider("volcengine_seedream", cfg, Seedream55DefaultModel, WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	ref1 := filepath.Join(dir, "ref1.png")
	if err := os.WriteFile(ref1, img1K, 0o644); err != nil {
		t.Fatal(err)
	}

	// Case A: usage present (overrides ref count=1 with usage.input_images=2) + actual 2048x2048 pixels => ¥0.33
	mode.Store(0)
	resA, err := prov.Generate(context.Background(), GenerateRequest{
		Prompt:     "usage present",
		RefImages:  []string{ref1},
		OutputPath: filepath.Join(dir, "out_a.png"),
		Size:       "1200x1600",
	})
	if err != nil || !resA.OK {
		t.Fatalf("Generate A failed: %v %+v", err, resA)
	}
	if resA.EstimatedCostCNY != 0.33 || resA.Metadata["estimated_units"] != int64(3300) || resA.Metadata["usage_source"] != "response" {
		t.Fatalf("Generate A pricing mismatch: cost=%.4f meta=%+v", resA.EstimatedCostCNY, resA.Metadata)
	}

	// Case B: usage absent => falls back to len(RefImages)=1 + 64x64 (<= 2.61M) => ¥0.18 (1800 units)
	mode.Store(1)
	resB, err := prov.Generate(context.Background(), GenerateRequest{
		Prompt:     "usage absent",
		RefImages:  []string{ref1},
		OutputPath: filepath.Join(dir, "out_b.png"),
		Size:       "1200x1600",
	})
	if err != nil || !resB.OK {
		t.Fatalf("Generate B failed: %v %+v", err, resB)
	}
	if resB.EstimatedCostCNY != 0.18 || resB.Metadata["estimated_units"] != int64(1800) || resB.Metadata["usage_source"] != "fallback" {
		t.Fatalf("Generate B fallback pricing mismatch: cost=%.4f meta=%+v", resB.EstimatedCostCNY, resB.Metadata)
	}
}

func TestMockProviderRetryAndContextCancel(t *testing.T) {
	pngBytes := makeSolidPNG(t, 64, 64, color.RGBA{R: 80, G: 140, B: 210, A: 255})
	b64 := base64.StdEncoding.EncodeToString(pngBytes)

	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"transient 502"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]string{{"b64_json": b64}},
		})
	}))
	defer srv.Close()

	cfg := DefaultProvidersConfig()
	pc := cfg.Providers["volcengine_seedream"]
	pc.BaseURL = srv.URL
	pc.APIKey = "mock-secret-key-xyz"
	pc.MaxRetries = 2
	cfg.Providers["volcengine_seedream"] = pc

	prov, err := CreateProvider("volcengine_seedream", cfg, "doubao-seedream-5-5-261028",
		WithHTTPClient(srv.Client()),
		WithRetryBaseDuration(10*time.Millisecond),
	)
	if err != nil {
		t.Fatal(err)
	}

	outPath := filepath.Join(t.TempDir(), "gen.png")
	res, err := prov.Generate(context.Background(), GenerateRequest{
		Prompt:     "test prompt",
		OutputPath: outPath,
		Size:       "1920x1080",
	})
	if err != nil || !res.OK {
		t.Fatalf("Generate failed: %v %+v", err, res)
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected 2 attempts (1 retry), got %d", attempts.Load())
	}
	val := ValidateImageFile(outPath)
	if !val.Valid || val.Width != 64 || val.Height != 64 {
		t.Fatalf("ValidateImageFile = %+v", val)
	}

	// Context cancellation
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := prov.Generate(ctx, GenerateRequest{
		Prompt:     "cancelled",
		OutputPath: filepath.Join(t.TempDir(), "cancel.png"),
		Size:       "1920x1080",
	}); err == nil {
		t.Fatalf("expected cancelled context to return error")
	}
}

func TestDownsampleOversizedImageAndContactSheet(t *testing.T) {
	dir := t.TempDir()
	// Test pure Go downsampling (600x300 -> maxDim 200 -> 200x100)
	bigPNG := makeSolidPNG(t, 600, 300, color.RGBA{R: 200, G: 100, B: 50, A: 255})
	resized, outMime, err := DownsampleImageBytes(bigPNG, "image/png", 200, false)
	if err != nil {
		t.Fatalf("DownsampleImageBytes: %v", err)
	}
	if outMime != "image/png" {
		t.Fatalf("expected image/png for RGBA PNG, got %q", outMime)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(resized))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Width != 200 || cfg.Height != 100 {
		t.Fatalf("downsampled dims = %dx%d, want 200x100", cfg.Width, cfg.Height)
	}

	// Test Data URI encoding
	refPath := filepath.Join(dir, "ref.png")
	if err := os.WriteFile(refPath, bigPNG, 0o644); err != nil {
		t.Fatal(err)
	}
	uri, err := EncodeImageToDataURI(refPath, 2048, DefaultMaxRefBytes)
	if err != nil || !strings.HasPrefix(uri, "data:image/png;base64,") {
		t.Fatalf("EncodeImageToDataURI failed: err=%v prefix=%q", err, uri[:min(30, len(uri))])
	}

	// Test pure Go Contact Sheet generation with Chinese labels
	shotRel := "shot_01.png"
	if err := os.WriteFile(filepath.Join(dir, shotRel), makeSolidPNG(t, 128, 96, color.RGBA{R: 60, G: 180, B: 120, A: 255}), 0o644); err != nil {
		t.Fatal(err)
	}
	sheetPath := filepath.Join(dir, "contact_sheet.png")
	err = BuildContactSheet([]ArchiveRecord{
		{ShotID: "shot_01_中文标签", SceneTag: "sofa", ShotMode: "standard", Status: "ok", OutputRelPath: shotRel, Width: 128, Height: 96, Valid: true},
		{ShotID: "shot_02_缺图", SceneTag: "desk", ShotMode: "try_on", Status: "missing", Valid: false},
	}, dir, sheetPath, ContactSheetOptions{Cols: 2, ThumbW: 160, ThumbH: 120})
	if err != nil {
		t.Fatalf("BuildContactSheet: %v", err)
	}
	val := ValidateImageFile(sheetPath)
	if !val.Valid || val.Width <= 0 || val.Height <= 0 {
		t.Fatalf("contact sheet invalid: %+v", val)
	}
}
