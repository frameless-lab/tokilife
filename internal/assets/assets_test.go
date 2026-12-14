package assets

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTinyPNG(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 100, G: 150, B: 200, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanPreservesUnknownFieldsAndTryOn(t *testing.T) {
	dir := t.TempDir()
	writeTinyPNG(t, filepath.Join(dir, "home", "day", "coat", "sofa_1.png"))
	writeTinyPNG(t, filepath.Join(dir, "try_on", "coat.png"))

	manifestPath := filepath.Join(dir, "manifest.json")
	initial := `{
		"version": "1.0",
		"custom_top_level": "keep-me",
		"items": [
			{
				"id": "d1",
				"rel_path": "home/day/coat/sofa_1.png",
				"media_type": "image",
				"room": "home",
				"time_slot": "day",
				"outfit": "coat",
				"scene_tag": "sofa",
				"activity": "沙发看书",
				"occasion": "outing",
				"owner_id": "owner-a",
				"source": "studio",
				"model": "seedream-5-5",
				"custom_meta": {"score": 99}
			}
		],
		"try_on_items": [
			{
				"id": "t1",
				"rel_path": "try_on/coat.png",
				"outfit": "coat",
				"outfit_name": "卡其风衣",
				"occasion": "outing",
				"extra_note": "preserve-tryon"
			}
		]
	}`
	if err := os.WriteFile(manifestPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	mf, err := ScanDirectory(dir, manifestPath)
	if err != nil {
		t.Fatalf("ScanDirectory: %v", err)
	}
	if len(mf.Items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(mf.Items))
	}

	// Re-read raw JSON and verify unknown fields & custom fields survived.
	rawBytes, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(rawBytes)
	for _, want := range []string{"custom_top_level", "keep-me", "occasion", "owner-a", "studio", "seedream-5-5", "custom_meta", "preserve-tryon"} {
		if !strings.Contains(text, want) {
			t.Errorf("expected rescan output to preserve %q, got:\n%s", want, text)
		}
	}

	// Verify LoadManifest picks up both items and defaults missing character_id.
	loaded := LoadManifest(dir, LoadManifestOptions{DefaultCharacterID: "dafeyu"})
	if len(loaded) != 2 {
		t.Fatalf("LoadManifest returned %d items, want 2", len(loaded))
	}
	for _, it := range loaded {
		if it.CharacterID != "dafeyu" {
			t.Errorf("item %s CharacterID = %q, want dafeyu", it.ID, it.CharacterID)
		}
	}

	// Verify ManifestEntry round-trip JSON marshaling keeps unknown fields.
	var roundTrip ManifestEntry
	if err := json.Unmarshal([]byte(`{"id":"x","rel_path":"a.png","my_field":123}`), &roundTrip); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(roundTrip)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"my_field":123`) {
		t.Errorf("round-trip lost unknown field: %s", string(out))
	}
}
