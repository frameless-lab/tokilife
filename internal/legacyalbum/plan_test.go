package legacyalbum

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife/internal/config"
)

func testPNG(t *testing.T, seed byte) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{R: seed + byte(x*3), G: seed + byte(y*5), B: seed + byte(x+y), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func fileSHA(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func TestPlanRealV110Sample(t *testing.T) {
	assetsDir := filepath.Join("..", "..", "assets-sample")
	if _, err := os.Stat(filepath.Join(assetsDir, "manifest.json")); err != nil {
		t.Skipf("assets-sample manifest not present: %v", err)
	}
	plan := BuildCharacterPlan(&config.ServiceConfig{
		Characters:     map[string]config.CharacterSettings{"dafeyu": {AssetsDir: assetsDir, Timezone: "Asia/Shanghai"}},
		CharacterOrder: []string{"dafeyu"},
	}, "dafeyu")
	if plan.DailyReady != 31 || plan.TryOnReady != 6 || plan.Pending != 0 || plan.Excluded != 0 || plan.Rejected != 0 || plan.Conflict != 0 {
		t.Fatalf("unexpected v1.1.0 plan counts: daily=%d try_on=%d pending=%d excluded=%d rejected=%d conflict=%d risks=%v",
			plan.DailyReady, plan.TryOnReady, plan.Pending, plan.Excluded, plan.Rejected, plan.Conflict, plan.Risks)
	}
	if len(plan.Items) != 37 || len(plan.Unregistered) != 0 {
		t.Fatalf("items=%d unregistered=%v", len(plan.Items), plan.Unregistered)
	}
	seenRefs := map[string]bool{}
	totalBytes := int64(0)
	for _, it := range plan.Items {
		if it.Status != StatusReady {
			t.Fatalf("item %s not ready: %s (%s)", it.ItemID, it.Status, it.Reason)
		}
		if it.VisualSummary == "" {
			t.Fatalf("item %s has empty summary", it.ItemID)
		}
		if it.Purpose == PurposeTryOn && it.OutfitID == "" {
			t.Fatalf("try_on item %s has empty outfit_id", it.ItemID)
		}
		if !strings.HasPrefix(it.SourceRef, "legacy-v1:dafeyu:") || strings.Contains(it.SourceRef, "/") {
			t.Fatalf("unexpected source_ref %q", it.SourceRef)
		}
		if seenRefs[it.SourceRef] {
			t.Fatalf("duplicate source_ref %q", it.SourceRef)
		}
		seenRefs[it.SourceRef] = true
		if it.SHA256 == "" || it.Size == 0 {
			t.Fatalf("item %s missing hash/size", it.ItemID)
		}
		totalBytes += it.Size
		switch it.View {
		case "", "selfie", "pov", "mirror":
		default:
			t.Fatalf("unexpected view %q", it.View)
		}
		// tags must be sorted and unique for deterministic R07 fingerprints.
		for i := 1; i < len(it.Tags); i++ {
			if it.Tags[i-1] >= it.Tags[i] {
				t.Fatalf("item %s tags not strictly sorted: %v", it.ItemID, it.Tags)
			}
		}
		// Source bytes must still match their original files on disk.
		if got := fileSHA(t, it.AbsPath); got != it.SHA256 {
			t.Fatalf("item %s file hash mismatch %s != %s", it.ItemID, got, it.SHA256)
		}
	}
	if totalBytes == 0 {
		t.Fatal("expected non-zero total bytes")
	}
}

func TestPlanValidationMatrix(t *testing.T) {
	root := t.TempDir()
	assetsDir := filepath.Join(root, "assets")
	err := os.MkdirAll(filepath.Join(assetsDir, "home", "day"), 0o755)
	if err != nil {
		t.Fatal(err)
	}
	validA := testPNG(t, 1)
	validB := testPNG(t, 2)
	writeTestFile(t, filepath.Join(assetsDir, "home/day/ready.png"), validA)
	writeTestFile(t, filepath.Join(assetsDir, "home/day/ready_try.png"), validB)
	writeTestFile(t, filepath.Join(assetsDir, "home/day/bad.png"), []byte("not an image"))
	writeTestFile(t, filepath.Join(assetsDir, "home/day/unregistered.png"), testPNG(t, 9))
	writeTestFile(t, filepath.Join(root, "outside.png"), testPNG(t, 7))

	manifest := map[string]any{
		"version": "1",
		"items": []map[string]any{
			{"id": "ready_daily", "rel_path": "home/day/ready.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "outfit": "casual", "activity": "她坐在书桌前看书。", "tags": []string{"main", "desk"}, "camera_source": "selfie_front"},
			{"id": "missing_file", "rel_path": "home/day/missing.png", "activity": "她站在窗边。"},
			{"id": "bad_image", "rel_path": "home/day/bad.png", "activity": "她在厨房做饭。"},
			{"id": "missing_summary", "rel_path": "home/day/ready.png", "activity": ""},
			{"id": "traversal", "rel_path": "../outside.png", "activity": "越界文件。"},
			{"id": "dup_id", "rel_path": "home/day/ready.png", "activity": "重复一。"},
			{"id": "dup_id", "rel_path": "home/day/ready.png", "activity": "重复二。"},
			{"id": "other_char", "character_id": "other", "rel_path": "home/day/ready.png", "activity": "别角色。"},
			{"id": "disabled_item", "rel_path": "home/day/ready.png", "activity": "停用。", "disabled": true},
			{"id": "reference_item", "rel_path": "home/day/ready.png", "activity": "参考。", "reference_kind": "scene"},
			{"id": "generated_item", "rel_path": "home/day/ready.png", "activity": "生成图。", "source": "studio"},
		},
		"try_on_items": []map[string]any{
			{"id": "ready_try", "rel_path": "home/day/ready_try.png", "media_type": "image", "scene_tag": "mirror", "room": "home", "time_slot": "day", "outfit": "floral", "activity": "她在镜前试穿。", "tags": []string{"mirror", "try_on"}},
			{"id": "tryon_missing_outfit", "rel_path": "home/day/ready_try.png", "activity": "试穿缺 ID。"},
		},
	}
	raw, _ := json.Marshal(manifest)
	writeTestFile(t, filepath.Join(assetsDir, "manifest.json"), raw)

	plan := BuildCharacterPlan(&config.ServiceConfig{
		Characters:     map[string]config.CharacterSettings{"dafeyu": {AssetsDir: assetsDir, Timezone: "Asia/Shanghai"}},
		CharacterOrder: []string{"dafeyu"},
	}, "dafeyu")
	if plan.DailyReady != 1 || plan.TryOnReady != 1 {
		t.Fatalf("ready counts daily=%d try=%d", plan.DailyReady, plan.TryOnReady)
	}
	if plan.Pending != 4 || plan.Excluded != 4 || plan.Rejected != 1 || plan.Conflict != 2 {
		t.Fatalf("status counts pending=%d excluded=%d rejected=%d conflict=%d", plan.Pending, plan.Excluded, plan.Rejected, plan.Conflict)
	}
	byID := map[string][]ItemPlan{}
	for _, it := range plan.Items {
		byID[it.ItemID] = append(byID[it.ItemID], it)
	}
	check := func(id, status, reason string) {
		t.Helper()
		items := byID[id]
		if len(items) != 1 {
			t.Fatalf("%s entries=%d", id, len(items))
		}
		if items[0].Status != status || (reason != "" && items[0].Reason != reason) {
			t.Fatalf("%s got %s/%s want %s/%s", id, items[0].Status, items[0].Reason, status, reason)
		}
	}
	check("ready_daily", StatusReady, "")
	check("ready_try", StatusReady, "")
	check("missing_file", StatusPending, "missing_file")
	check("bad_image", StatusPending, "invalid_image")
	check("missing_summary", StatusPending, "missing_visual_summary")
	check("tryon_missing_outfit", StatusPending, "missing_outfit_id")
	check("traversal", StatusRejected, "unsafe_path")
	check("other_char", StatusExcluded, "other_character")
	check("disabled_item", StatusExcluded, "disabled_item")
	check("reference_item", StatusExcluded, "reference_item")
	check("generated_item", StatusExcluded, "generated_source")
	if len(byID["dup_id"]) != 2 || byID["dup_id"][0].Status != StatusConflict || byID["dup_id"][1].Status != StatusConflict || byID["dup_id"][0].Reason != "duplicate_source_id" {
		t.Fatalf("duplicate source ids not both conflicted: %+v", byID["dup_id"])
	}
	// view comes only from explicit camera_source.
	if byID["ready_daily"][0].View != "selfie" {
		t.Fatalf("camera_source selfie_front should map to selfie, got %q", byID["ready_daily"][0].View)
	}
	if byID["ready_try"][0].View != "" {
		t.Fatalf("try_on without camera_source must not infer view, got %q", byID["ready_try"][0].View)
	}
	if len(plan.Unregistered) != 1 || plan.Unregistered[0] != "home/day/unregistered.png" {
		t.Fatalf("unregistered=%v", plan.Unregistered)
	}
}

func TestPlanSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	assetsDir := filepath.Join(root, "assets")
	outsideDir := filepath.Join(root, "outside")
	writeTestFile(t, filepath.Join(outsideDir, "secret.png"), testPNG(t, 4))
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(assetsDir, "linked")
	if err := os.Symlink(outsideDir, link); err != nil {
		t.Skipf("symlink unavailable on this host: %v", err)
	}
	manifest := map[string]any{"items": []map[string]any{{"id": "escape", "rel_path": "linked/secret.png", "activity": "逃逸测试。"}}}
	raw, _ := json.Marshal(manifest)
	writeTestFile(t, filepath.Join(assetsDir, "manifest.json"), raw)
	plan := BuildCharacterPlan(&config.ServiceConfig{
		Characters:     map[string]config.CharacterSettings{"dafeyu": {AssetsDir: assetsDir, Timezone: "Asia/Shanghai"}},
		CharacterOrder: []string{"dafeyu"},
	}, "dafeyu")
	if len(plan.Items) != 1 || plan.Items[0].Status != StatusRejected || (plan.Items[0].Reason != "symlink_escape" && plan.Items[0].Reason != "path_outside_root") {
		t.Fatalf("symlink escape not rejected: %+v", plan.Items)
	}
	if plan.Rejected != 1 || plan.DailyReady != 0 {
		t.Fatalf("counts rejected=%d daily=%d", plan.Rejected, plan.DailyReady)
	}
}

func TestStateOverlayContentChanged(t *testing.T) {
	root := t.TempDir()
	assetsDir := filepath.Join(root, "assets")
	writeTestFile(t, filepath.Join(assetsDir, "home/day/a.png"), testPNG(t, 3))
	manifest := map[string]any{"items": []map[string]any{{"id": "a", "rel_path": "home/day/a.png", "activity": "她在桌边。"}}}
	raw, _ := json.Marshal(manifest)
	writeTestFile(t, filepath.Join(assetsDir, "manifest.json"), raw)
	plan := BuildCharacterPlan(&config.ServiceConfig{
		Characters:     map[string]config.CharacterSettings{"dafeyu": {AssetsDir: assetsDir, Timezone: "Asia/Shanghai"}},
		CharacterOrder: []string{"dafeyu"},
	}, "dafeyu")
	if plan.DailyReady != 1 {
		t.Fatalf("ready=%d", plan.DailyReady)
	}
	st := newState("dafeyu", plan.ManifestSHA256)
	st.Items["a"] = StateItem{Status: "imported", SHA256: strings.Repeat("0", 64), VersionID: "v1"}
	ApplyStateOverlay(plan, st)
	if plan.DailyReady != 0 || plan.Conflict != 1 || plan.Items[0].Reason != "content_changed" {
		t.Fatalf("overlay did not flag content change: %+v", plan)
	}
}

func TestDefaultCharacterDisplayNameMapping(t *testing.T) {
	root := t.TempDir()
	assetsDir := filepath.Join(root, "assets")
	writeTestFile(t, filepath.Join(assetsDir, "home/day/a.png"), testPNG(t, 4))
	manifest := map[string]any{"items": []map[string]any{{"id": "a", "rel_path": "home/day/a.png", "activity": "她在窗边。"}}}
	raw, _ := json.Marshal(manifest)
	writeTestFile(t, filepath.Join(assetsDir, "manifest.json"), raw)

	cfg := &config.ServiceConfig{
		Characters: map[string]config.CharacterSettings{
			"dafeyu": {AssetsDir: assetsDir, Timezone: "Asia/Shanghai"},
			"luna":   {AssetsDir: assetsDir, Timezone: "Asia/Shanghai"},
		},
		CharacterOrder: []string{"dafeyu", "luna"},
	}
	defPlan := BuildCharacterPlan(cfg, "dafeyu")
	if defPlan.SourceCharacter != "dafeyu" {
		t.Fatalf("SourceCharacter = %q, want %q", defPlan.SourceCharacter, "dafeyu")
	}
	if defPlan.DisplayName != config.DefaultCharacterName {
		t.Fatalf("DisplayName = %q, want %q", defPlan.DisplayName, config.DefaultCharacterName)
	}

	otherPlan := BuildCharacterPlan(cfg, "luna")
	if otherPlan.SourceCharacter != "luna" || otherPlan.DisplayName != "luna" {
		t.Fatalf("non-default plan unexpected: source=%q display=%q", otherPlan.SourceCharacter, otherPlan.DisplayName)
	}
}
