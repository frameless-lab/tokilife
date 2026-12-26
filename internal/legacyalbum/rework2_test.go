package legacyalbum_test

// Formal regression tests for the U1 second rework:
// A retired legacy paths (excluded_paths) never re-enter the album,
// B null or non-object elements inside items/try_on_items invalidate the manifest.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife/internal/legacyalbum"
)

func validDailyEntry(id, rel, summary string) map[string]any {
	return map[string]any{
		"id": id, "rel_path": rel, "media_type": "image",
		"scene_tag": "desk", "room": "home", "time_slot": "day", "activity": summary,
	}
}

func validTryOnEntry(id, rel, outfit, summary string) map[string]any {
	return map[string]any{
		"id": id, "rel_path": rel, "media_type": "image", "mode": "try_on",
		"scene_tag": "mirror", "room": "home", "time_slot": "day",
		"outfit": outfit, "tags": []string{"mirror", "try_on"}, "activity": summary,
	}
}

func retiredEnv(t *testing.T, files map[string][]byte, manifest map[string]any) (*testEnv, string) {
	t.Helper()
	root := t.TempDir()
	assets := filepath.Join(root, "assets")
	for rel, data := range files {
		writeFile(t, filepath.Join(assets, filepath.FromSlash(rel)), data)
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(assets, "manifest.json"), raw)
	return startEnv(t, map[string]string{"dafeyu": assets}), assets
}

func countPostVersionWrites(rec *coreRecorder) int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	n := 0
	for _, w := range rec.writes {
		if strings.HasPrefix(w, "POST /v2/albums/") && strings.HasSuffix(w, "/photo-versions") {
			n++
		}
	}
	return n
}

func TestPlanRetiredPathsNeverImport(t *testing.T) {
	t.Run("both_containers_hit_mixed_with_normal_daily", func(t *testing.T) {
		e, _ := retiredEnv(t,
			map[string][]byte{
				"home/day/a.png":      makePNG(31),
				"home/day/b.png":      makePNG(32),
				"try_on/floral/c.png": makePNG(33),
				"home/day/unused.png": makePNG(34),
			},
			map[string]any{
				"version":        "1.0",
				"excluded_paths": []string{"home/day/a.png", "try_on/floral/c.png"},
				"items": []map[string]any{
					validDailyEntry("a", "home/day/a.png", "退役日常图。"),
					validDailyEntry("b", "home/day/b.png", "正常日常图。"),
				},
				"try_on_items": []map[string]any{
					validTryOnEntry("c", "try_on/floral/c.png", "floral", "退役试穿图。"),
				},
			})
		cs, rec := recordingCore(t, e.srv.Handler())
		code, out, errOut := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json")
		if code != 0 {
			t.Fatalf("preview code=%d stderr=%s", code, errOut)
		}
		prev := parsePreview(t, out)
		if !prev.CanApply || prev.Plan == nil {
			t.Fatalf("mixed preview should apply: %+v", prev.Target)
		}
		if prev.Plan.DailyReady != 1 || prev.Plan.TryOnReady != 0 || prev.Plan.Excluded != 2 {
			t.Fatalf("plan counts unexpected: %+v", prev.Plan)
		}
		reasons := map[string]legacyalbum.ItemPlan{}
		for _, it := range prev.Plan.Items {
			reasons[it.ItemID] = it
		}
		if it := reasons["a"]; it.Status != legacyalbum.StatusExcluded || it.Reason != "retired_path" {
			t.Fatalf("retired daily item not excluded: %+v", it)
		}
		if it := reasons["c"]; it.Status != legacyalbum.StatusExcluded || it.Reason != "retired_path" || it.Purpose != legacyalbum.PurposeTryOn {
			t.Fatalf("retired try_on item not excluded: %+v", it)
		}
		if it := reasons["b"]; it.Status != legacyalbum.StatusReady {
			t.Fatalf("normal item not ready: %+v", it)
		}
		if !containsStr(prev.Plan.Risks, "retired_path:a") || !containsStr(prev.Plan.Risks, "retired_path:c") {
			t.Fatalf("risks missing retired_path: %v", prev.Plan.Risks)
		}

		code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
		if code != 0 {
			t.Fatalf("mixed apply failed: code=%d stderr=%s out=%s", code, errOut, out)
		}
		var res legacyalbum.ApplyResult
		_ = json.Unmarshal([]byte(out), &res)
		if !res.Complete || res.Created != 1 || res.Excluded != 2 {
			t.Fatalf("mixed apply result: %+v", res)
		}
		if got := countPostVersionWrites(rec); got != 1 {
			t.Fatalf("R07 writes=%d want 1 (%v)", got, rec.writes)
		}
		if got := e.dbCounts(); got["assets"] != 1 || got["characters"] != 1 {
			t.Fatalf("db counts=%v", got)
		}
		client := e.client()
		all := searchAll(t, client, res.Target.AlbumID)
		if len(all) != 1 || all[0].VisualSummary != "正常日常图。" {
			t.Fatalf("library entries unexpected: %+v", all)
		}
		tryResp, err := client.Search(context.Background(), res.Target.AlbumID, legacyalbum.SearchRequest{Purpose: "try_on", History: "any", Limit: 10})
		if err != nil || len(tryResp.Items) != 0 {
			t.Fatalf("retired try_on imported: err=%v items=%+v", err, tryResp.Items)
		}
		st := e.loadState("dafeyu")
		if len(st.Items) != 1 {
			t.Fatalf("state imported=%d want 1: %+v", len(st.Items), st.Items)
		}
		if _, ok := st.Items["c"]; ok {
			t.Fatal("retired try_on recorded in mapping state")
		}

		// Replay adds nothing.
		assetsBefore := e.dbCounts()["assets"]
		opsBefore := e.dbCounts()["operations"]
		cs2, _ := recordingCore(t, e.srv.Handler())
		code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs2.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
		if code != 0 {
			t.Fatalf("replay failed: code=%d stderr=%s out=%s", code, errOut, out)
		}
		var replay legacyalbum.ApplyResult
		_ = json.Unmarshal([]byte(out), &replay)
		if !replay.Complete || replay.Created != 0 || replay.Replayed != 1 {
			t.Fatalf("replay result: %+v", replay)
		}
		if got := e.dbCounts(); got["assets"] != assetsBefore || got["operations"] != opsBefore {
			t.Fatalf("replay changed library: assets %v->%v ops %v->%v", assetsBefore, got["assets"], opsBefore, got["operations"])
		}
	})

	t.Run("retired_daily_with_normal_try_on", func(t *testing.T) {
		e, _ := retiredEnv(t,
			map[string][]byte{
				"home/day/a.png":      makePNG(35),
				"try_on/floral/c.png": makePNG(36),
			},
			map[string]any{
				"excluded_paths": []string{"home/day/a.png"},
				"items":          []map[string]any{validDailyEntry("a", "home/day/a.png", "退役日常图。")},
				"try_on_items":   []map[string]any{validTryOnEntry("c", "try_on/floral/c.png", "floral", "正常试穿图。")},
			})
		cs, rec := recordingCore(t, e.srv.Handler())
		code, out, errOut := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json")
		prev := parsePreview(t, out)
		if code != 0 || !prev.CanApply || prev.Plan == nil || prev.Plan.DailyReady != 0 || prev.Plan.TryOnReady != 1 || prev.Plan.Excluded != 1 {
			t.Fatalf("preview unexpected: code=%d plan=%+v", code, prev.Plan)
		}
		code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
		if code != 0 {
			t.Fatalf("apply failed: code=%d stderr=%s out=%s", code, errOut, out)
		}
		var res legacyalbum.ApplyResult
		_ = json.Unmarshal([]byte(out), &res)
		if !res.Complete || res.Created != 1 || res.Excluded != 1 {
			t.Fatalf("apply result: %+v", res)
		}
		if got := countPostVersionWrites(rec); got != 1 {
			t.Fatalf("R07 writes=%d want 1", got)
		}
		if got := e.dbCounts(); got["assets"] != 1 {
			t.Fatalf("assets=%v", got)
		}
		client := e.client()
		daily, err := client.Search(context.Background(), res.Target.AlbumID, legacyalbum.SearchRequest{Purpose: "daily", History: "any", Limit: 10})
		if err != nil || len(daily.Items) != 0 {
			t.Fatalf("retired daily imported: err=%v items=%+v", err, daily.Items)
		}
		tryResp, err := client.Search(context.Background(), res.Target.AlbumID, legacyalbum.SearchRequest{Purpose: "try_on", History: "any", Limit: 10})
		if err != nil || len(tryResp.Items) != 1 || tryResp.Items[0].VisualSummary != "正常试穿图。" {
			t.Fatalf("try_on purpose wrong: err=%v items=%+v", err, tryResp.Items)
		}
	})

	t.Run("all_retired_both_containers_no_writes", func(t *testing.T) {
		e, assets := retiredEnv(t,
			map[string][]byte{
				"home/day/a.png":      makePNG(37),
				"try_on/floral/c.png": makePNG(38),
			},
			map[string]any{
				"excluded_paths": []string{"home/day/a.png", "try_on/floral/c.png"},
				"items":          []map[string]any{validDailyEntry("a", "home/day/a.png", "退役日常图。")},
				"try_on_items":   []map[string]any{validTryOnEntry("c", "try_on/floral/c.png", "floral", "退役试穿图。")},
			})
		cs, rec := recordingCore(t, e.srv.Handler())
		code, out, _ := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json")
		if code != 0 {
			t.Fatalf("preview code=%d", code)
		}
		prev := parsePreview(t, out)
		if prev.CanApply || prev.Plan == nil || prev.Plan.DailyReady != 0 || prev.Plan.TryOnReady != 0 || prev.Plan.Excluded != 2 || prev.Plan.Pending != 0 {
			t.Fatalf("all retired preview unexpected: can_apply=%v plan=%+v", prev.CanApply, prev.Plan)
		}
		if prev.Target == nil || !hasBlockerPrefix(prev.Target.Blockers, "no_importable_items") {
			t.Fatalf("missing no_importable_items blocker: %+v", prev.Target)
		}
		if !strings.Contains(out, "无需迁移") {
			t.Fatalf("preview should say 无需迁移: %s", out)
		}
		code, _, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
		if code != 1 || !strings.Contains(errOut, "无需迁移") {
			t.Fatalf("all retired apply should refuse: code=%d stderr=%s", code, errOut)
		}
		if rec.writeCount() != 0 {
			t.Fatalf("R02/R03/R07 written: %v", rec.writes)
		}
		assertZero(t, e.dbCounts())
		if _, exists := stateBytesOrNil(t, e, "dafeyu"); exists {
			t.Fatal("all retired manifest must not write mapping state")
		}
		if _, err := os.Stat(e.statePath("dafeyu")); !os.IsNotExist(err) {
			t.Fatalf("state path should not exist: %v", err)
		}
		// Original files and manifest remain untouched.
		rawBefore, _ := os.ReadFile(filepath.Join(assets, "manifest.json"))
		if len(rawBefore) == 0 {
			t.Fatal("manifest unexpectedly missing")
		}
	})

	t.Run("same_filename_in_different_directory_not_retired", func(t *testing.T) {
		e, _ := retiredEnv(t,
			map[string][]byte{
				"home/day/a.png":   makePNG(39),
				"garden/day/a.png": makePNG(40),
			},
			map[string]any{
				"excluded_paths": []string{"home/day/a.png"},
				"items": []map[string]any{
					validDailyEntry("home_a", "home/day/a.png", "家里退役同名图。"),
					validDailyEntry("garden_a", "garden/day/a.png", "花园正常同名图。"),
				},
			})
		cs, rec := recordingCore(t, e.srv.Handler())
		code, out, errOut := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json")
		prev := parsePreview(t, out)
		if code != 0 || !prev.CanApply || prev.Plan == nil || prev.Plan.DailyReady != 1 || prev.Plan.Excluded != 1 {
			t.Fatalf("preview unexpected: code=%d plan=%+v", code, prev.Plan)
		}
		code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
		if code != 0 {
			t.Fatalf("apply failed: code=%d stderr=%s out=%s", code, errOut, out)
		}
		var res legacyalbum.ApplyResult
		_ = json.Unmarshal([]byte(out), &res)
		if got := countPostVersionWrites(rec); got != 1 {
			t.Fatalf("R07 writes=%d want 1", got)
		}
		all := searchAll(t, e.client(), res.Target.AlbumID)
		if len(all) != 1 || all[0].VisualSummary != "花园正常同名图。" {
			t.Fatalf("wrong same-name file imported: %+v", all)
		}
	})

	t.Run("already_imported_photo_not_deleted_when_retired_later", func(t *testing.T) {
		e, assets := simpleEnv(t, 1)
		code, _, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
		if code != 0 {
			t.Fatalf("initial apply failed: %d %s", code, errOut)
		}
		beforeState, _ := stateBytesOrNil(t, e, "dafeyu")
		before := e.dbCounts()
		// Mark the already-imported path as retired in the legacy manifest.
		writeFile(t, filepath.Join(assets, "manifest.json"), mustJSON(t, map[string]any{
			"version":        "1.0",
			"excluded_paths": []string{"home/day/a.png"},
			"items":          []map[string]any{validDailyEntry("a", "home/day/a.png", "她在书桌旁第a张。")},
		}))
		cs, rec := recordingCore(t, e.srv.Handler())
		code, out, _ := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json")
		prev := parsePreview(t, out)
		if code != 0 || prev.CanApply || prev.Plan == nil || prev.Plan.Excluded != 1 || prev.Plan.Items[0].Reason != "retired_path" {
			t.Fatalf("preview after retirement: code=%d can_apply=%v plan=%+v", code, prev.CanApply, prev.Plan)
		}
		code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
		if code != 1 || !strings.Contains(errOut, "无需迁移") {
			t.Fatalf("apply should refuse retired-only manifest: code=%d stderr=%s", code, errOut)
		}
		if rec.writeCount() != 0 {
			t.Fatalf("writes on retired-only rerun: %v", rec.writes)
		}
		if got := e.dbCounts(); got["assets"] != before["assets"] || got["operations"] != before["operations"] || got["characters"] != before["characters"] {
			t.Fatalf("library mutated: before=%v after=%v", before, got)
		}
		afterState, _ := stateBytesOrNil(t, e, "dafeyu")
		if !bytes.Equal(beforeState, afterState) {
			t.Fatal("mapping state changed on retired-only rerun")
		}
		st := e.loadState("dafeyu")
		all := searchAll(t, e.client(), st.Target.AlbumID)
		if len(all) != 1 {
			t.Fatalf("already imported photo was removed: %+v", all)
		}
	})
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPlanManifestRejectsInvalidArrayElements(t *testing.T) {
	validA := validDailyEntry("a", "home/day/a.png", "正常日常图。")
	validTry := func() map[string]any {
		m := validTryOnEntry("t", "try_on/floral/c.png", "floral", "正常试穿图。")
		return m
	}
	cases := []struct {
		name  string
		build func() string
		want  string
		kind  string
	}{
		{name: "items_single_null", build: func() string { return `{"items":[null]}` }, want: "items[0]", kind: "null"},
		{name: "tryon_single_null", build: func() string { return `{"try_on_items":[null]}` }, want: "try_on_items[0]", kind: "null"},
		{name: "items_null_after_valid", build: func() string {
			return fmt.Sprintf(`{"items":[%s,null]}`, mustJSON(t, validA))
		}, want: "items[1]", kind: "null"},
		{name: "tryon_null_after_valid", build: func() string {
			return fmt.Sprintf(`{"items":[%s],"try_on_items":[%s,null]}`, mustJSON(t, validA), mustJSON(t, validTry()))
		}, want: "try_on_items[1]", kind: "null"},
		{name: "items_valid_tryon_invalid", build: func() string {
			return fmt.Sprintf(`{"items":[%s],"try_on_items":[null]}`, mustJSON(t, validA))
		}, want: "try_on_items[0]", kind: "null"},
		{name: "tryon_valid_items_invalid", build: func() string {
			return fmt.Sprintf(`{"items":[null],"try_on_items":[%s]}`, mustJSON(t, validTry()))
		}, want: "items[0]", kind: "null"},
		{name: "items_string_element", build: func() string { return `{"items":["x"]}` }, want: "items[0]", kind: "string"},
		{name: "tryon_number_element", build: func() string { return `{"try_on_items":[123]}` }, want: "try_on_items[0]", kind: "number"},
		{name: "items_array_element", build: func() string { return `{"items":[[]]}` }, want: "items[0]", kind: "array"},
		{name: "items_bool_element", build: func() string { return `{"items":[true]}` }, want: "items[0]", kind: "boolean"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			assets := filepath.Join(root, "assets")
			writeFile(t, filepath.Join(assets, "home/day/a.png"), makePNG(61))
			writeFile(t, filepath.Join(assets, "try_on/floral/c.png"), makePNG(62))
			writeFile(t, filepath.Join(assets, "manifest.json"), []byte(c.build()))
			e := startEnv(t, map[string]string{"dafeyu": assets})

			wantRisk := "manifest_invalid: " + c.want + " must be a JSON object, got " + c.kind
			// probe reports invalid with container and element position.
			code, out, errOut := runCLI(t, "probe", "--config", e.cfgPath, "--base-url", e.ts.URL, "--json")
			if code != 0 {
				t.Fatalf("probe code=%d stderr=%s", code, errOut)
			}
			var probeOut legacyalbum.ProbeOutput
			if err := json.Unmarshal([]byte(out), &probeOut); err != nil || len(probeOut.Plans) != 1 {
				t.Fatalf("probe decode: err=%v out=%s", err, out)
			}
			pp := probeOut.Plans[0]
			if !pp.ManifestReadable || pp.ManifestValid || pp.ManifestEmpty {
				t.Fatalf("probe manifest flags: readable=%v valid=%v empty=%v", pp.ManifestReadable, pp.ManifestValid, pp.ManifestEmpty)
			}
			if !containsStr(pp.Risks, wantRisk) {
				t.Fatalf("probe risks missing %q: %v", wantRisk, pp.Risks)
			}

			cs, rec := recordingCore(t, e.srv.Handler())
			code, out, errOut = runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json")
			if code == 0 {
				t.Fatalf("preview should exit non-zero on invalid manifest: out=%s", out)
			}
			prev := parsePreview(t, out)
			if prev.CanApply {
				t.Fatalf("preview must not be applicable: %+v", prev)
			}
			if prev.Plan == nil || prev.Plan.ManifestValid || !containsStr(prev.Plan.Risks, wantRisk) {
				t.Fatalf("preview plan should carry invalid detail %q: %+v", wantRisk, prev.Plan)
			}

			code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
			if code != 1 || !strings.Contains(errOut, "损坏或结构非法") || !strings.Contains(errOut, c.want) || !strings.Contains(errOut, c.kind) {
				t.Fatalf("apply should reject with detail: code=%d stderr=%s", code, errOut)
			}
			if rec.writeCount() != 0 {
				t.Fatalf("R02/R03/R07 written: %v", rec.writes)
			}
			assertZero(t, e.dbCounts())
			if _, exists := stateBytesOrNil(t, e, "dafeyu"); exists {
				t.Fatal("invalid manifest must not write mapping state")
			}
			if _, err := os.Stat(e.statePath("dafeyu")); !os.IsNotExist(err) {
				t.Fatalf("state path should not exist: %v", err)
			}
			code, out, _ = runCLI(t, "verify", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--json")
			if code == 0 || strings.Contains(out, `"ok": true`) {
				t.Fatalf("verify must not report success: code=%d out=%s", code, out)
			}
		})
	}
}

func TestPlanManifestWholeListNullCompatibility(t *testing.T) {
	t.Run("try_on_items_null_keeps_daily", func(t *testing.T) {
		root := t.TempDir()
		assets := filepath.Join(root, "assets")
		writeFile(t, filepath.Join(assets, "home/day/a.png"), makePNG(63))
		raw := fmt.Sprintf(`{"version":"1.0","items":[%s],"try_on_items":null}`, mustJSON(t, validDailyEntry("a", "home/day/a.png", "正常日常图。")))
		writeFile(t, filepath.Join(assets, "manifest.json"), []byte(raw))
		e := startEnv(t, map[string]string{"dafeyu": assets})
		code, out, errOut := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", e.ts.URL, "--json")
		prev := parsePreview(t, out)
		if code != 0 || !prev.CanApply || prev.Plan == nil || prev.Plan.DailyReady != 1 || prev.Plan.TryOnReady != 0 || !prev.Plan.ManifestValid {
			t.Fatalf("preview unexpected: code=%d plan=%+v", code, prev.Plan)
		}
		code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
		if code != 0 {
			t.Fatalf("apply failed: code=%d stderr=%s out=%s", code, errOut, out)
		}
		if got := e.dbCounts(); got["assets"] != 1 {
			t.Fatalf("assets=%v", got)
		}
	})

	t.Run("items_null_keeps_try_on", func(t *testing.T) {
		root := t.TempDir()
		assets := filepath.Join(root, "assets")
		writeFile(t, filepath.Join(assets, "try_on/floral/c.png"), makePNG(64))
		raw := fmt.Sprintf(`{"version":"1.0","items":null,"try_on_items":[%s]}`, mustJSON(t, validTryOnEntry("t", "try_on/floral/c.png", "floral", "正常试穿图。")))
		writeFile(t, filepath.Join(assets, "manifest.json"), []byte(raw))
		e := startEnv(t, map[string]string{"dafeyu": assets})
		code, out, errOut := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", e.ts.URL, "--json")
		prev := parsePreview(t, out)
		if code != 0 || !prev.CanApply || prev.Plan == nil || prev.Plan.TryOnReady != 1 || prev.Plan.DailyReady != 0 || !prev.Plan.ManifestValid {
			t.Fatalf("preview unexpected: code=%d plan=%+v", code, prev.Plan)
		}
		code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
		if code != 0 {
			t.Fatalf("apply failed: code=%d stderr=%s out=%s", code, errOut, out)
		}
		var res legacyalbum.ApplyResult
		_ = json.Unmarshal([]byte(out), &res)
		tryResp, err := e.client().Search(context.Background(), res.Target.AlbumID, legacyalbum.SearchRequest{Purpose: "try_on", History: "any", Limit: 10})
		if err != nil || len(tryResp.Items) != 1 {
			t.Fatalf("try_on import wrong: err=%v items=%+v", err, tryResp.Items)
		}
	})
}

func TestPlanManifestMissingFieldsPendingThenResume(t *testing.T) {
	root := t.TempDir()
	assets := filepath.Join(root, "assets")
	writeFile(t, filepath.Join(assets, "home/day/a.png"), makePNG(65))
	writeFile(t, filepath.Join(assets, "home/day/b.png"), makePNG(66))
	manifestPath := filepath.Join(assets, "manifest.json")
	writeFile(t, manifestPath, mustJSON(t, map[string]any{
		"items": []any{validDailyEntry("a", "home/day/a.png", "正常日常图。"), map[string]any{}},
	}))
	e := startEnv(t, map[string]string{"dafeyu": assets})
	code, out, _ := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", e.ts.URL, "--json")
	prev := parsePreview(t, out)
	if code != 0 || !prev.CanApply || prev.Plan == nil || prev.Plan.DailyReady != 1 || prev.Plan.Pending != 1 {
		t.Fatalf("preview unexpected: code=%d plan=%+v", code, prev.Plan)
	}
	var missing *legacyalbum.ItemPlan
	for i := range prev.Plan.Items {
		if prev.Plan.Items[i].Reason == "missing_item_id" {
			missing = &prev.Plan.Items[i]
		}
	}
	if missing == nil || missing.Status != legacyalbum.StatusPending {
		t.Fatalf("empty object should stay pending missing_item_id: %+v", prev.Plan.Items)
	}
	code, out, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 2 {
		t.Fatalf("partial apply should exit 2: code=%d stderr=%s out=%s", code, errOut, out)
	}
	var res legacyalbum.ApplyResult
	_ = json.Unmarshal([]byte(out), &res)
	if res.Complete || res.Created != 1 || res.Pending != 1 {
		t.Fatalf("partial result: %+v", res)
	}
	// Fix the placeholder object and rerun.
	writeFile(t, manifestPath, mustJSON(t, map[string]any{
		"items": []any{validDailyEntry("a", "home/day/a.png", "正常日常图。"), validDailyEntry("b", "home/day/b.png", "补跑日常图。")},
	}))
	code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("resume apply failed: code=%d stderr=%s out=%s", code, errOut, out)
	}
	res = legacyalbum.ApplyResult{}
	_ = json.Unmarshal([]byte(out), &res)
	if !res.Complete || res.Created != 1 || res.Replayed != 1 {
		t.Fatalf("resume result: %+v", res)
	}
	if got := e.dbCounts(); got["assets"] != 2 {
		t.Fatalf("assets after resume=%v", got)
	}
	code, out, errOut = runCLI(t, "verify", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--json")
	if code != 0 || !strings.Contains(out, `"ok": true`) {
		t.Fatalf("verify after resume failed: code=%d out=%s stderr=%s", code, out, errOut)
	}
}

func TestPlanManifestInvalidatedAfterPreviewAndExistingMapping(t *testing.T) {
	e, assets := simpleEnv(t, 1)
	manifestPath := filepath.Join(assets, "manifest.json")
	validRaw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	// Clean preview, then manifest gains a null element after the valid object.
	code, out, _ := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", e.ts.URL, "--json")
	if code != 0 || !parsePreview(t, out).CanApply {
		t.Fatalf("initial preview should be applicable: %s", out)
	}
	rawA, _ := json.Marshal(validDailyEntry("a", "home/day/a.png", "她在书桌旁第a张。"))
	writeFile(t, manifestPath, []byte(fmt.Sprintf(`{"items":[%s,null]}`, rawA)))
	cs, rec := recordingCore(t, e.srv.Handler())
	code, out, _ = runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json")
	if code == 0 || parsePreview(t, out).CanApply {
		t.Fatalf("preview after invalidation should fail: code=%d out=%s", code, out)
	}
	code, _, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 1 || !strings.Contains(errOut, "items[1]") || !strings.Contains(errOut, "null") {
		t.Fatalf("apply after invalidation: code=%d stderr=%s", code, errOut)
	}
	if rec.writeCount() != 0 {
		t.Fatalf("R02/R03/R07 written after invalidation: %v", rec.writes)
	}
	assertZero(t, e.dbCounts())
	if _, exists := stateBytesOrNil(t, e, "dafeyu"); exists {
		t.Fatal("invalidated manifest wrote mapping state")
	}

	// Complete a real import, then invalidate with a normal first object so a
	// flawed implementation would import before failing.
	writeFile(t, manifestPath, validRaw)
	code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("valid apply failed: code=%d stderr=%s", code, errOut)
	}
	beforeState, _ := stateBytesOrNil(t, e, "dafeyu")
	beforeCounts := e.dbCounts()
	writeFile(t, manifestPath, []byte(fmt.Sprintf(`{"items":[%s,null]}`, rawA)))
	cs2, rec2 := recordingCore(t, e.srv.Handler())
	code, out, _ = runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs2.URL, "--json")
	if code == 0 || parsePreview(t, out).CanApply {
		t.Fatalf("preview on invalidated existing mapping: code=%d out=%s", code, out)
	}
	code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs2.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 1 || !strings.Contains(errOut, "items[1]") {
		t.Fatalf("apply on invalidated existing mapping: code=%d stderr=%s", code, errOut)
	}
	if rec2.writeCount() != 0 {
		t.Fatalf("writes on invalidated existing mapping: %v", rec2.writes)
	}
	afterCounts := e.dbCounts()
	for _, k := range []string{"characters", "assets", "operations", "bindings", "grants", "deliveries", "generations"} {
		if afterCounts[k] != beforeCounts[k] {
			t.Fatalf("%s changed: before=%v after=%v", k, beforeCounts, afterCounts)
		}
	}
	afterState, _ := stateBytesOrNil(t, e, "dafeyu")
	if !bytes.Equal(beforeState, afterState) {
		t.Fatal("existing mapping state changed on invalid manifest")
	}
	code, out, _ = runCLI(t, "verify", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--json")
	var ver legacyalbum.VerifyResult
	_ = json.Unmarshal([]byte(out), &ver)
	if code != 1 || ver.OK || !containsStr(ver.Issues, "manifest_invalid") {
		t.Fatalf("verify on invalid manifest: code=%d ver=%+v", code, ver)
	}
	// probe also reports invalid detail.
	code, out, _ = runCLI(t, "probe", "--config", e.cfgPath, "--base-url", e.ts.URL, "--json")
	var probeOut legacyalbum.ProbeOutput
	_ = json.Unmarshal([]byte(out), &probeOut)
	if code != 0 || len(probeOut.Plans) != 1 || probeOut.Plans[0].ManifestValid || !containsStr(probeOut.Plans[0].Risks, "manifest_invalid: items[1] must be a JSON object, got null") {
		t.Fatalf("probe on invalid manifest: code=%d plans=%+v", code, probeOut.Plans)
	}
	// Restore manifest and confirm verify still passes with old data intact.
	writeFile(t, manifestPath, validRaw)
	code, out, errOut = runCLI(t, "verify", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--json")
	if code != 0 || !strings.Contains(out, `"ok": true`) {
		t.Fatalf("verify after restore failed: code=%d out=%s stderr=%s", code, out, errOut)
	}
}
