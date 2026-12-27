package studio

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/imagegen"
)

func TestStudioConfirmedPlan(t *testing.T) {
	t.Setenv("ARK_API_KEY", "mock-local-only")
	root := t.TempDir()
	calls := make(chan map[string]any, 10)
	output := base64.StdEncoding.EncodeToString(makeTestPNG(t, 64, 64))
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		calls <- body
		if body["prompt"] == "invalid response" {
			w.WriteHeader(503)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"b64_json": output}}})
	}))
	defer mock.Close()
	cfg := imagegen.DefaultProvidersConfig()
	pc := cfg.Providers[config.SeedreamProvider]
	pc.BaseURL = mock.URL
	cfg.Providers[config.SeedreamProvider] = pc
	s, err := New(Options{ProviderConfig: cfg, DefaultWorkDir: root, HTTPClient: mock.Client()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Shutdown()
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	url := ts.URL + "/api/studio/"
	estimate := func(q map[string]any) map[string]any {
		t.Helper()
		_, est := doJSON(t, "POST", url+"estimate", q, nil)
		if est["ok"] != true || est["plan_id"] == nil || est["breakdown"] == nil {
			t.Fatal(est)
		}
		return est
	}
	run := func(q map[string]any, est map[string]any, key, status string) {
		t.Helper()
		q["plan_id"] = est["plan_id"]
		h := map[string]string{"Idempotency-Key": key}
		_, j := doJSON(t, "POST", url+"jobs", q, h)
		if j["ok"] != true {
			t.Fatal(j)
		}
		_, again := doJSON(t, "POST", url+"jobs", q, h)
		if again["replayed"] != true || again["job_id"] != j["job_id"] {
			t.Fatal(again)
		}
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
			_, r := doJSON(t, "GET", url+"jobs/"+j["job_id"].(string), nil, nil)
			job := r["job"].(map[string]any)
			if job["status"] == "done" || job["status"] == "error" {
				if job["status"] != status || status == "done" && job["completed"] != est["count"] {
					t.Fatal(job)
				}
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out")
	}
	char, outfit := filepath.Join(root, "face.png"), filepath.Join(root, "dress.png")
	for i, p := range []string{char, outfit} {
		if err := os.WriteFile(p, makeTestPNG(t, 30+i, 30), 0600); err != nil {
			t.Fatal(err)
		}
	}
	q := map[string]any{"mode": "single", "model": modelFlagship, "size": "1280x1920", "transparent": true, "preset_id": "fullbody_transparent", "prompt": "完整立绘", "ref_images": []string{char, outfit}, "shot_id": "dress-shot", "use_builtin_style_anchor": true}
	est := estimate(q)
	row := est["breakdown"].([]any)[0].(map[string]any)
	if row["ref_count"] != float64(3) || row["output_rel_path"] != "dress-shot.png" || est["total_cny"] != 0.28 {
		t.Fatal(est)
	}
	q["prompt"] = "不同的提示词"
	q["plan_id"] = est["plan_id"]
	if r, _ := doJSON(t, "POST", url+"jobs", q, nil); r.StatusCode != 409 {
		t.Fatal("stale plan accepted")
	}
	q["prompt"] = "完整立绘"
	run(q, est, "first", "done")
	call := <-calls
	if call["background"] != "transparent" || len(call["image"].([]any)) != 3 || !strings.Contains(call["prompt"].(string), "图3") || !strings.Contains(call["prompt"].(string), "图2") {
		t.Fatal("wrong style or reference order")
	}
	original := filepath.Join(root, "dress-shot.png")
	before, _ := os.Stat(original)
	if err := os.Remove(outfit); err != nil {
		t.Fatal(err)
	}
	rr := map[string]any{"mode": "rerun", "shot_id": "dress-shot", "rerun_output": "dress-shot.png", "prompt": "retry", "as_new_version": true}
	run(rr, estimate(rr), "retry", "done")
	if len((<-calls)["image"].([]any)) != 3 || !isRegularFile(filepath.Join(root, "dress-shot_v2.png")) {
		t.Fatal("rerun lost refs or version")
	}
	rr["as_new_version"] = false
	rr["prompt"] = "invalid response"
	run(rr, estimate(rr), "failed", "error")
	<-calls
	after, _ := os.Stat(original)
	if !os.SameFile(before, after) || len(calls) != 0 {
		t.Fatal("original replaced or failed generation retried")
	}
	b := map[string]any{"mode": "batch", "batch_shots": []map[string]any{
		{"shot_id": "day", "model": legacyModelFlash, "prompt": "day", "refs": []string{"builtin_scene:study_desk_day"}},
		{"shot_id": "night", "model": modelFlagship, "transparent": true, "prompt": "night"},
	}}
	est = estimate(b)
	// Legacy Flash falls back to 5.5: day (1 ref, 1920x1080) = 0.18, night (0 ref, 1920x1080) = 0.13 => 0.31
	if est["count"] != float64(2) || est["total_cny"] != 0.31 || len(est["breakdown"].([]any)) != 2 {
		t.Fatal(est)
	}
	run(b, est, "pair", "done")
	if len(calls) != 2 || (<-calls)["model"] != modelFlagship || (<-calls)["model"] != modelFlagship {
		t.Fatal("wrong batch requests")
	}
	if e := estimate(b); e["skipped"] != float64(2) || e["total_cny"] != float64(0) {
		t.Fatal(e)
	}
	b["batch_shots"].([]map[string]any)[1]["prompt"] = "changed"
	if e := estimate(b); e["count"] != float64(1) || e["total_cny"] != 0.13 {
		t.Fatal(e)
	}
	q["shot_id"] = "builtin-outfit-shot"
	q["ref_images"] = []string{char, "builtin_outfit:beige_coat_gray_skirt"}
	run(q, estimate(q), "builtin-outfit", "done")
	images := (<-calls)["image"].([]any)
	if len(images) != 3 || !strings.HasPrefix(images[1].(string), "data:image/webp;base64,") {
		t.Fatal("builtin outfit was not sent as the second reference")
	}
}

func TestInvalidPlans(t *testing.T) {
	s, err := New(Options{DefaultWorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Shutdown()
	for _, q := range []jobRequest{
		{Mode: "batch"},
		{Mode: "batch", BatchShots: []map[string]any{{"prompt": "a", "filename": "../other.png"}}},
		{Mode: "batch", BatchShots: []map[string]any{{"id": "dup", "prompt": "a"}, {"id": "dup", "prompt": "b"}}},
		{Mode: "single", PresetID: "fullbody_transparent", Prompt: "missing refs"},
		{Mode: "rerun", ShotID: "missing", Prompt: "retry"},
	} {
		if _, _, err := s.plan(q); err == nil {
			t.Fatalf("accepted invalid plan: %+v", q)
		}
	}
}

func TestStudioBusyLockReleasedBeforeTerminalStatusVisible(t *testing.T) {
	t.Setenv("ARK_API_KEY", "mock-local-only")
	root := t.TempDir()
	output := base64.StdEncoding.EncodeToString(makeTestPNG(t, 32, 32))
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if strings.HasPrefix(body["prompt"].(string), "fail-") {
			w.WriteHeader(503)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"b64_json": output}}})
	}))
	defer mock.Close()
	cfg := imagegen.DefaultProvidersConfig()
	pc := cfg.Providers[config.SeedreamProvider]
	pc.BaseURL = mock.URL
	cfg.Providers[config.SeedreamProvider] = pc
	s, err := New(Options{ProviderConfig: cfg, DefaultWorkDir: root, HTTPClient: mock.Client()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Shutdown()
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	url := ts.URL + "/api/studio/"

	for i := 0; i < 20; i++ {
		wantStatus := "done"
		prompt := "ok-" + string(rune('a'+i%26))
		if i%2 == 1 {
			wantStatus = "error"
			prompt = "fail-" + string(rune('a'+i%26))
		}
		q := map[string]any{
			"mode":    "single",
			"model":   modelFlagship,
			"size":    "1200x1600",
			"prompt":  prompt,
			"shot_id": "rapid-" + string(rune('a'+i%26)),
		}
		_, est := doJSON(t, "POST", url+"estimate", q, nil)
		if est["ok"] != true || est["plan_id"] == nil {
			t.Fatalf("iter %d estimate failed: %v", i, est)
		}
		q["plan_id"] = est["plan_id"]
		resp, j := doJSON(t, "POST", url+"jobs", q, nil)
		if resp.StatusCode != http.StatusOK || j["ok"] != true {
			t.Fatalf("iter %d immediate submit after prior terminal status failed (%d): %v", i, resp.StatusCode, j)
		}
		jobID := j["job_id"].(string)
		deadline := time.Now().Add(10 * time.Second)
		for {
			_, r := doJSON(t, "GET", url+"jobs/"+jobID, nil, nil)
			job := r["job"].(map[string]any)
			st := job["status"].(string)
			if st == "done" || st == "error" {
				if st != wantStatus {
					t.Fatalf("iter %d status=%s want %s (%v)", i, st, wantStatus, job)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("iter %d timed out waiting for terminal status", i)
			}
			time.Sleep(1 * time.Millisecond)
		}
	}

	// Verify Job A's exit cleanup cannot clear Job B's directory lock when B starts immediately.
	holdB := make(chan struct{})
	bStarted := make(chan struct{}, 1)
	mockHold := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["prompt"] == "hold-b" {
			select {
			case bStarted <- struct{}{}:
			default:
			}
			<-holdB
		}
		json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"b64_json": output}}})
	}))
	defer mockHold.Close()
	cfgHold := imagegen.DefaultProvidersConfig()
	pcHold := cfgHold.Providers[config.SeedreamProvider]
	pcHold.BaseURL = mockHold.URL
	cfgHold.Providers[config.SeedreamProvider] = pcHold
	s2, err := New(Options{ProviderConfig: cfgHold, DefaultWorkDir: t.TempDir(), HTTPClient: mockHold.Client()})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Shutdown()
	ts2 := httptest.NewServer(s2.Handler())
	defer ts2.Close()
	url2 := ts2.URL + "/api/studio/"

	submit := func(shotID, prompt string) (*http.Response, map[string]any) {
		q := map[string]any{"mode": "single", "model": modelFlagship, "size": "1200x1600", "prompt": prompt, "shot_id": shotID}
		_, est := doJSON(t, "POST", url2+"estimate", q, nil)
		q["plan_id"] = est["plan_id"]
		return doJSON(t, "POST", url2+"jobs", q, nil)
	}
	respA, jA := submit("shot-a", "fast-a")
	if respA.StatusCode != http.StatusOK {
		t.Fatalf("job A submit failed: %d %v", respA.StatusCode, jA)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		_, r := doJSON(t, "GET", url2+"jobs/"+jA["job_id"].(string), nil, nil)
		if r["job"].(map[string]any)["status"] == "done" {
			break
		}
		time.Sleep(1 * time.Millisecond)
	}
	respB, jB := submit("shot-b", "hold-b")
	if respB.StatusCode != http.StatusOK {
		t.Fatalf("job B immediate submit failed: %d %v", respB.StatusCode, jB)
	}
	<-bStarted
	respC, jC := submit("shot-c", "concurrent-c")
	if respC.StatusCode != http.StatusConflict {
		close(holdB)
		t.Fatalf("expected 409 while job B holds lock, got %d: %v", respC.StatusCode, jC)
	}
	close(holdB)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		_, r := doJSON(t, "GET", url2+"jobs/"+jB["job_id"].(string), nil, nil)
		if r["job"].(map[string]any)["status"] == "done" {
			break
		}
		time.Sleep(1 * time.Millisecond)
	}
}
