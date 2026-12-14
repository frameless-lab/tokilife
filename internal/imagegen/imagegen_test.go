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
	est, err := p55.EstimateCost(1, "1920x1080", false, 2)
	if err != nil || est.UnitPriceCNY != 0.23 {
		t.Fatalf("Seedream 5.5 standard estimate = %+v err=%v", est, err)
	}
	estT, err := p55.EstimateCost(1, "1920x1080", true, 2)
	if err != nil || estT.UnitPriceCNY != 0.30 {
		t.Fatalf("Seedream 5.5 transparent estimate = %+v err=%v", estT, err)
	}

	pFlash, err := CreateProvider("volcengine_seedream", cfg, "doubao-seedream-5-0-flash-260915")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pFlash.EstimateCost(1, "1920x1080", true, 2); err == nil {
		t.Fatalf("expected flash transparent=true to fail validation")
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
