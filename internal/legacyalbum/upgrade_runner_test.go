package legacyalbum_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/legacyalbum"
)

func buildValidLegacyDir(t *testing.T, baseDir string, dailyCount, tryOnCount int, seedOffset byte) string {
	t.Helper()
	var items []map[string]any
	for i := 1; i <= dailyCount; i++ {
		rel := fmt.Sprintf("daily/d_%02d.png", i)
		writeFile(t, filepath.Join(baseDir, rel), makePNG(seedOffset+byte(i)))
		items = append(items, map[string]any{
			"id":         fmt.Sprintf("d_%02d", i),
			"rel_path":   rel,
			"media_type": "image",
			"scene_tag":  "living_room",
			"room":       "living_room",
			"time_slot":  "day",
			"outfit":     "casual",
			"activity":   fmt.Sprintf("日常照片 %d", i),
			"tags":       []string{"daily"},
		})
	}
	var tryOns []map[string]any
	for i := 1; i <= tryOnCount; i++ {
		rel := fmt.Sprintf("try_on/t_%02d.png", i)
		writeFile(t, filepath.Join(baseDir, rel), makePNG(seedOffset+100+byte(i)))
		tryOns = append(tryOns, map[string]any{
			"id":         fmt.Sprintf("t_%02d", i),
			"rel_path":   rel,
			"media_type": "image",
			"outfit":     fmt.Sprintf("outfit_%02d", i),
			"scene_tag":  "mirror",
			"room":       "bedroom",
			"time_slot":  "day",
			"activity":   fmt.Sprintf("试穿照片 %d", i),
			"tags":       []string{"try_on"},
		})
	}
	writeFile(t, filepath.Join(baseDir, "manifest.json"), manifestBytes(t, items, tryOns))
	return baseDir
}

func newRunner(env *testEnv, httpClient *http.Client) *legacyalbum.UpgradeRunner {
	return legacyalbum.NewUpgradeRunner(legacyalbum.UpgradeRunnerConfig{
		ServiceConfig:         env.cfg,
		CoreBaseURL:           env.ts.URL,
		ManagerCredentialFile: env.credPath,
		SpaceID:               "local-space",
		HTTPClient:            httpClient,
		CoreReadyTimeout:      3 * time.Second,
		BackoffBase:           20 * time.Millisecond,
		BackoffMax:            100 * time.Millisecond,
	})
}

type upgradeCountingTransport struct {
	base   http.RoundTripper
	mu     sync.Mutex
	counts map[string]int
	hook   func(req *http.Request) (*http.Response, error)
}

func newUpgradeCountingTransport(base http.RoundTripper) *upgradeCountingTransport {
	if base == nil {
		base = http.DefaultTransport
	}
	return &upgradeCountingTransport{base: base, counts: map[string]int{}}
}

func (c *upgradeCountingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	key := req.Method + " " + req.URL.Path
	c.mu.Lock()
	c.counts[key]++
	hook := c.hook
	c.mu.Unlock()
	if hook != nil {
		if resp, err := hook(req); resp != nil || err != nil {
			return resp, err
		}
	}
	return c.base.RoundTrip(req)
}

func (c *upgradeCountingTransport) writes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	total := 0
	for k, v := range c.counts {
		if strings.HasSuffix(k, "/photos/search") || strings.HasSuffix(k, "/photos/recall") {
			continue
		}
		if strings.HasPrefix(k, "POST /v2/characters") ||
			(strings.HasPrefix(k, "POST /v2/albums/") && strings.Contains(k, "/photos")) ||
			(strings.HasPrefix(k, "POST /v2/albums") && !strings.Contains(k, "/search")) ||
			strings.HasPrefix(k, "PATCH /v2/albums/") {
			total += v
		}
	}
	return total
}

func openV2DB(t *testing.T, env *testEnv) *sql.DB {
	t.Helper()
	dbPath := filepath.Join(env.dataDir, "v2", "tokilife_v2.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestUpgradeRunnerNoSource(t *testing.T) {
	emptyDir := t.TempDir()
	env := startEnv(t, map[string]string{"dafeyu": emptyDir})
	ct := newUpgradeCountingTransport(env.ts.Client().Transport)
	runner := newRunner(env, &http.Client{Transport: ct})

	rep, err := runner.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Status != legacyalbum.UpgradeStateNone || !rep.Completed {
		t.Fatalf("expected none+completed, got status=%s completed=%v", rep.Status, rep.Completed)
	}
	if ct.writes() != 0 {
		t.Fatalf("expected zero Core writes, got %d", ct.writes())
	}
}

func TestUpgradeRunnerFirstUpgrade(t *testing.T) {
	dir := buildValidLegacyDir(t, filepath.Join(t.TempDir(), "dafeyu"), 2, 1, 1)
	env := startEnv(t, map[string]string{"dafeyu": dir})
	runner := newRunner(env, env.ts.Client())

	rep, err := runner.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Status != legacyalbum.UpgradeStateCompleted || !rep.Completed {
		t.Fatalf("expected completed, got %+v", rep)
	}
	if len(rep.Roles) != 1 || rep.Roles[0].Added != 3 || rep.Roles[0].Pending != 0 {
		t.Fatalf("unexpected role report: %+v", rep.Roles)
	}
	done, _, err := legacyalbum.IsSpaceUpgradeCompleted(env.cfg, "local-space")
	if err != nil || !done {
		t.Fatalf("expected completion marker, done=%v err=%v", done, err)
	}

	// Mutate/delete legacy directory after completion; second RunOnce must skip without scanning or calling Core.
	_ = os.RemoveAll(dir)
	ct := newUpgradeCountingTransport(env.ts.Client().Transport)
	runner2 := newRunner(env, &http.Client{Transport: ct})
	rep2, err := runner2.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("second RunOnce error: %v", err)
	}
	if rep2.Status != legacyalbum.UpgradeStateCompleted || !rep2.Completed {
		t.Fatalf("expected cached completed, got %+v", rep2)
	}
	if len(ct.counts) != 0 {
		t.Fatalf("expected zero Core calls after completion marker, got %v", ct.counts)
	}
}

func TestUpgradeRunnerRestartAfterLostReply(t *testing.T) {
	dir := buildValidLegacyDir(t, filepath.Join(t.TempDir(), "dafeyu"), 2, 1, 10)
	env := startEnv(t, map[string]string{"dafeyu": dir})

	var dropped atomic.Bool
	ct := newUpgradeCountingTransport(env.ts.Client().Transport)
	ct.hook = func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost && strings.Contains(req.URL.Path, "/photos") && !dropped.Swap(true) {
			// Execute real request so Core persists the receipt, then simulate lost reply.
			resp, err := env.ts.Client().Transport.RoundTrip(req)
			if resp != nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
			if err != nil {
				return nil, err
			}
			return nil, errors.New("simulated connection drop after Core commit")
		}
		return nil, nil
	}

	runner1 := newRunner(env, &http.Client{Transport: ct})
	rep1, err := runner1.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("first run returned process error: %v", err)
	}
	if rep1.Completed {
		t.Fatalf("expected incomplete after lost reply, got %+v", rep1)
	}

	// Second run resumes using original mapping and idempotency keys; replays the committed photo and finishes cleanly.
	runner2 := newRunner(env, env.ts.Client())
	rep2, err := runner2.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("second run error: %v", err)
	}
	if rep2.Status != legacyalbum.UpgradeStateCompleted || !rep2.Completed {
		t.Fatalf("expected completed on restart, got %+v", rep2)
	}
	if len(rep2.Roles) != 1 || rep2.Roles[0].PreviouslyVerified < 1 {
		t.Fatalf("expected at least one replayed/previously_verified item, got %+v", rep2.Roles)
	}
}

func TestUpgradeRunnerConcurrentStartup(t *testing.T) {
	dir := buildValidLegacyDir(t, filepath.Join(t.TempDir(), "dafeyu"), 2, 1, 20)
	env := startEnv(t, map[string]string{"dafeyu": dir})
	runnerA := newRunner(env, env.ts.Client())
	runnerB := newRunner(env, env.ts.Client())

	var wg sync.WaitGroup
	errs := make([]error, 2)
	reps := make([]legacyalbum.UpgradeReport, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		reps[0], errs[0] = runnerA.RunOnce(context.Background())
	}()
	go func() {
		defer wg.Done()
		reps[1], errs[1] = runnerB.RunOnce(context.Background())
	}()
	wg.Wait()

	completed := 0
	busy := 0
	for i := 0; i < 2; i++ {
		if errs[i] == nil && reps[i].Completed {
			completed++
		} else if errors.Is(errs[i], legacyalbum.ErrUpgradeRunning) {
			busy++
		} else {
			t.Fatalf("unexpected result[%d]: rep=%+v err=%v", i, reps[i], errs[i])
		}
	}
	if completed < 1 {
		t.Fatalf("expected at least one completed runner, got completed=%d busy=%d", completed, busy)
	}
}

func TestUpgradeRunnerCoreLateReady(t *testing.T) {
	dir := buildValidLegacyDir(t, filepath.Join(t.TempDir(), "dafeyu"), 1, 0, 30)
	env := startEnv(t, map[string]string{"dafeyu": dir})

	var calls atomic.Int32
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		target := env.ts.URL + r.URL.RequestURI()
		req, _ := http.NewRequestWithContext(r.Context(), r.Method, target, r.Body)
		req.Header = r.Header.Clone()
		resp, err := env.ts.Client().Do(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vs := range resp.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer gate.Close()

	runner := legacyalbum.NewUpgradeRunner(legacyalbum.UpgradeRunnerConfig{
		ServiceConfig:         env.cfg,
		CoreBaseURL:           gate.URL,
		ManagerCredentialFile: env.credPath,
		SpaceID:               "local-space",
		CoreReadyTimeout:      3 * time.Second,
		BackoffBase:           15 * time.Millisecond,
		BackoffMax:            50 * time.Millisecond,
	})
	rep, err := runner.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("expected late-ready success, got err=%v rep=%+v", err, rep)
	}
	if rep.Status != legacyalbum.UpgradeStateCompleted || !rep.Completed {
		t.Fatalf("expected completed, got %+v", rep)
	}
	if calls.Load() < 3 {
		t.Fatalf("expected retries before Core ready, got %d calls", calls.Load())
	}
}

func TestUpgradeRunnerCorruptState(t *testing.T) {
	dir := buildValidLegacyDir(t, filepath.Join(t.TempDir(), "dafeyu"), 1, 0, 40)
	env := startEnv(t, map[string]string{"dafeyu": dir})
	statePath := filepath.Join(env.dataDir, "legacy-album-upgrade", "upgrade_state.json")
	writeFile(t, statePath, []byte("{corrupt json"))

	ct := newUpgradeCountingTransport(env.ts.Client().Transport)
	runner := newRunner(env, &http.Client{Transport: ct})
	rep, err := runner.RunOnce(context.Background())
	if err == nil {
		t.Fatal("expected error for corrupt upgrade state")
	}
	if rep.Status != legacyalbum.UpgradeStateBlocked || rep.ReasonCode != "state_corrupt" || rep.Completed {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if ct.writes() != 0 {
		t.Fatalf("expected zero Core writes, got %d", ct.writes())
	}
}

func TestUpgradeRunnerRevokedNeverRestored(t *testing.T) {
	dir := buildValidLegacyDir(t, filepath.Join(t.TempDir(), "dafeyu"), 2, 0, 50)
	env := startEnv(t, map[string]string{"dafeyu": dir})

	// First import via Apply (does not write space completion marker).
	res, err := legacyalbum.Apply(context.Background(), env.cfg, env.ts.URL, env.credPath, "dafeyu", "")
	if err != nil || !res.Complete {
		t.Fatalf("seed Apply failed: res=%+v err=%v", res, err)
	}

	// Revoke one photo version in SQLite.
	db := openV2DB(t, env)
	var vid string
	if err := db.QueryRow(`SELECT version_id FROM assets WHERE availability='current' LIMIT 1`).Scan(&vid); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE assets SET availability='removed' WHERE version_id=?`, vid); err != nil {
		t.Fatal(err)
	}

	ct := newUpgradeCountingTransport(env.ts.Client().Transport)
	runner := newRunner(env, &http.Client{Transport: ct})
	rep, err := runner.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Completed || rep.Status != legacyalbum.UpgradeStateBlocked {
		t.Fatalf("expected blocked, got %+v", rep)
	}
	if len(rep.Roles) != 1 || rep.Roles[0].ReasonCode != "version_revoked_or_missing" {
		t.Fatalf("expected version_revoked_or_missing, got %+v", rep.Roles)
	}
	if ct.writes() != 0 {
		t.Fatalf("revoked version must never trigger writes, got %d", ct.writes())
	}
	var avail string
	if err := db.QueryRow(`SELECT availability FROM assets WHERE version_id=?`, vid).Scan(&avail); err != nil {
		t.Fatal(err)
	}
	if avail != "removed" {
		t.Fatalf("expected revoked version to stay removed, got %s", avail)
	}
}

func TestUpgradeRunnerMixedRoles(t *testing.T) {
	goodDir := buildValidLegacyDir(t, filepath.Join(t.TempDir(), "dafeyu"), 2, 0, 60)
	badDir := filepath.Join(t.TempDir(), "other")
	writeFile(t, filepath.Join(badDir, "manifest.json"), []byte("{not valid json"))
	env := startEnv(t, map[string]string{"dafeyu": goodDir, "other": badDir})

	runner := newRunner(env, env.ts.Client())
	rep, err := runner.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("unexpected process error for mixed roles: %v", err)
	}
	if rep.Completed || rep.Status != legacyalbum.UpgradeStatePartial {
		t.Fatalf("expected partial and not completed, got %+v", rep)
	}
	if len(rep.Roles) != 2 {
		t.Fatalf("expected 2 role reports, got %d", len(rep.Roles))
	}
	var gotGood, gotBad bool
	for _, r := range rep.Roles {
		if r.Added == 2 && r.ReasonCode == "" {
			gotGood = true
		}
		if r.ReasonCode == "manifest_invalid" && !r.Retryable {
			gotBad = true
		}
	}
	if !gotGood || !gotBad {
		t.Fatalf("expected one succeeded and one blocked role, got %+v", rep.Roles)
	}
}

func TestUpgradeRunnerStatusReadOnly(t *testing.T) {
	dir := buildValidLegacyDir(t, filepath.Join(t.TempDir(), "dafeyu"), 1, 0, 70)
	env := startEnv(t, map[string]string{"dafeyu": dir})
	ct := newUpgradeCountingTransport(env.ts.Client().Transport)
	runner := newRunner(env, &http.Client{Transport: ct})

	st := runner.Status()
	if st.Status != legacyalbum.UpgradeStateIdle || st.Completed {
		t.Fatalf("expected idle before RunOnce, got %+v", st)
	}
	if len(ct.counts) != 0 {
		t.Fatalf("Status() must not call Core, got %v", ct.counts)
	}
	raw := fmt.Sprintf("%+v", st)
	if strings.Contains(raw, env.root) || strings.Contains(raw, u1ManagerToken) {
		t.Fatalf("Status() must not leak paths or credentials: %s", raw)
	}
}

func TestUpgradeRunner37PhotosAlreadyVerifiedWithChatZeroWrites(t *testing.T) {
	dir := buildValidLegacyDir(t, filepath.Join(t.TempDir(), "dafeyu"), 31, 6, 80)
	env := startEnv(t, map[string]string{"dafeyu": dir})

	res, err := legacyalbum.Apply(context.Background(), env.cfg, env.ts.URL, env.credPath, "dafeyu", "")
	if err != nil || !res.Complete || res.Verification.VerifiedItems != 37 {
		t.Fatalf("seed 37-photo Apply failed: err=%v res=%+v", err, res)
	}

	// Enable sharing via R05 PATCH (simulating user already using chat).
	setAlbumPolicy(t, env, res.Target.CharacterID, "enable-sharing-test-37", true, false)

	ct := newUpgradeCountingTransport(env.ts.Client().Transport)
	runner := newRunner(env, &http.Client{Transport: ct})
	rep, err := runner.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Status != legacyalbum.UpgradeStateCompleted || !rep.Completed {
		t.Fatalf("expected completed with zero writes, got %+v", rep)
	}
	if len(rep.Roles) != 1 || rep.Roles[0].PreviouslyVerified != 37 || rep.Roles[0].Added != 0 {
		t.Fatalf("expected previously_verified=37 added=0, got %+v", rep.Roles)
	}
	if ct.writes() != 0 {
		t.Fatalf("expected zero Core writes, got %d", ct.writes())
	}
}

func TestUpgradeRunner37PhotosOneChangedNoOverwrite(t *testing.T) {
	dir := buildValidLegacyDir(t, filepath.Join(t.TempDir(), "dafeyu"), 31, 6, 90)
	env := startEnv(t, map[string]string{"dafeyu": dir})

	res, err := legacyalbum.Apply(context.Background(), env.cfg, env.ts.URL, env.credPath, "dafeyu", "")
	if err != nil || !res.Complete || res.Verification.VerifiedItems != 37 {
		t.Fatalf("seed 37-photo Apply failed: err=%v res=%+v", err, res)
	}

	// Replace one photo on disk with different bytes.
	targetFile := filepath.Join(dir, "daily", "d_01.png")
	origData, err := os.ReadFile(targetFile)
	if err != nil {
		t.Fatal(err)
	}
	origSHA := shaHex(origData)
	writeFile(t, targetFile, makePNG(250))

	ct := newUpgradeCountingTransport(env.ts.Client().Transport)
	runner := newRunner(env, &http.Client{Transport: ct})
	rep, err := runner.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Completed || (rep.Status != legacyalbum.UpgradeStateBlocked && rep.Status != legacyalbum.UpgradeStatePartial) {
		t.Fatalf("expected blocked/partial on changed file, got %+v", rep)
	}
	if len(rep.Roles) != 1 || rep.Roles[0].ReasonCode != "content_conflict" {
		t.Fatalf("expected content_conflict, got %+v", rep.Roles)
	}
	if ct.writes() != 0 {
		t.Fatalf("changed file must never overwrite Core, got %d writes", ct.writes())
	}
	// Verify Core still holds original SHA.
	db := openV2DB(t, env)
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM assets WHERE sha256=? AND availability='current'`, origSHA).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("expected original SHA to remain intact in Core, got count=%d", count)
	}
}

func TestUpgradeRunner37PhotosIncompleteWithSharingNoBypass(t *testing.T) {
	dir := buildValidLegacyDir(t, filepath.Join(t.TempDir(), "dafeyu"), 31, 6, 110)
	env := startEnv(t, map[string]string{"dafeyu": dir})

	res, err := legacyalbum.Apply(context.Background(), env.cfg, env.ts.URL, env.credPath, "dafeyu", "")
	if err != nil || !res.Complete {
		t.Fatalf("seed Apply failed: err=%v res=%+v", err, res)
	}

	// Remove one receipt from local state to simulate an incomplete upgrade needing writes.
	st, ok, err := legacyalbum.LoadState(env.cfg, "dafeyu")
	if err != nil || !ok {
		t.Fatalf("LoadState failed: ok=%v err=%v", ok, err)
	}
	delete(st.Items, "d_31")
	if err := legacyalbum.SaveState(env.cfg, st); err != nil {
		t.Fatal(err)
	}

	// Enable sharing via R05 PATCH (simulating active user policy).
	setAlbumPolicy(t, env, res.Target.CharacterID, "enable-sharing-incomplete-37", true, false)

	ct := newUpgradeCountingTransport(env.ts.Client().Transport)
	runner := newRunner(env, &http.Client{Transport: ct})
	rep, err := runner.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Completed || (rep.Status != legacyalbum.UpgradeStateBlocked && rep.Status != legacyalbum.UpgradeStatePartial) {
		t.Fatalf("expected blocked/partial when incomplete and sharing enabled, got %+v", rep)
	}
	if len(rep.Roles) != 1 || rep.Roles[0].ReasonCode != "sharing_enabled" {
		t.Fatalf("expected sharing_enabled blocker, got %+v", rep.Roles)
	}
	if ct.writes() != 0 {
		t.Fatalf("incomplete upgrade with sharing enabled must not bypass authorization, got %d writes", ct.writes())
	}
}

func TestUpgradeRunnerCorruptCompletionMarkerVariants(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"missing_space_id", `{"version":1,"status":"completed","completed":true,"roles":[]}`},
		{"empty_space_id", `{"version":1,"space_id":"","status":"completed","completed":true,"roles":[]}`},
		{"mismatched_space_id", `{"version":1,"space_id":"other-space","status":"completed","completed":true,"roles":[]}`},
		{"completed_true_partial", `{"version":1,"space_id":"local-space","status":"partial","completed":true,"roles":[]}`},
		{"completed_true_failed", `{"version":1,"space_id":"local-space","status":"failed","completed":true,"roles":[]}`},
		{"completed_false_completed", `{"version":1,"space_id":"local-space","status":"completed","completed":false,"roles":[]}`},
		{"completed_false_none", `{"version":1,"space_id":"local-space","status":"none","completed":false,"roles":[]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := buildValidLegacyDir(t, filepath.Join(t.TempDir(), "dafeyu"), 1, 0, 120)
			env := startEnv(t, map[string]string{"dafeyu": dir})
			statePath := filepath.Join(env.dataDir, "legacy-album-upgrade", "upgrade_state.json")
			writeFile(t, statePath, []byte(tc.body))

			ct := newUpgradeCountingTransport(env.ts.Client().Transport)
			runner := newRunner(env, &http.Client{Transport: ct})
			rep, err := runner.RunOnce(context.Background())
			if err == nil {
				t.Fatalf("expected error for %s, got rep=%+v", tc.name, rep)
			}
			if rep.Status != legacyalbum.UpgradeStateBlocked || rep.ReasonCode != "state_corrupt" || rep.Completed {
				t.Fatalf("%s: expected blocked+state_corrupt, got %+v", tc.name, rep)
			}
			if ct.writes() != 0 {
				t.Fatalf("%s: expected zero writes, got %d", tc.name, ct.writes())
			}
		})
	}
}

func TestUpgradeRunnerPureConflictAndPureRejectedNeverComplete(t *testing.T) {
	t.Run("pure_conflict_duplicate_id", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "dafeyu")
		writeFile(t, filepath.Join(dir, "daily/a.png"), makePNG(131))
		writeFile(t, filepath.Join(dir, "daily/b.png"), makePNG(132))
		writeFile(t, filepath.Join(dir, "manifest.json"), manifestBytes(t, []map[string]any{
			{"id": "dup_1", "rel_path": "daily/a.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "outfit": "casual", "activity": "冲突照片 A"},
			{"id": "dup_1", "rel_path": "daily/b.png", "media_type": "image", "scene_tag": "sofa", "room": "home", "time_slot": "day", "outfit": "casual", "activity": "冲突照片 B"},
		}, nil))
		env := startEnv(t, map[string]string{"dafeyu": dir})
		runner := newRunner(env, env.ts.Client())

		rep, err := runner.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("unexpected process error: %v", err)
		}
		if rep.Completed || rep.Status != legacyalbum.UpgradeStateBlocked || rep.ReasonCode != "content_conflict" {
			t.Fatalf("pure conflict manifest must block and never complete, got %+v", rep)
		}
		done, _, cerr := legacyalbum.IsSpaceUpgradeCompleted(env.cfg, "local-space")
		if cerr != nil || done {
			t.Fatalf("completion marker must not be set for pure conflict, done=%v err=%v", done, cerr)
		}
	})

	t.Run("pure_rejected_bad_path", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "dafeyu")
		writeFile(t, filepath.Join(dir, "manifest.json"), manifestBytes(t, []map[string]any{
			{"id": "bad_1", "rel_path": "../escape.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "outfit": "casual", "activity": "越界路径"},
		}, nil))
		env := startEnv(t, map[string]string{"dafeyu": dir})
		runner := newRunner(env, env.ts.Client())

		rep, err := runner.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("unexpected process error: %v", err)
		}
		if rep.Completed || rep.Status != legacyalbum.UpgradeStateBlocked {
			t.Fatalf("pure rejected manifest must block and never complete, got %+v", rep)
		}
		done, _, cerr := legacyalbum.IsSpaceUpgradeCompleted(env.cfg, "local-space")
		if cerr != nil || done {
			t.Fatalf("completion marker must not be set for pure rejected, done=%v err=%v", done, cerr)
		}
	})
}

func TestUpgradeRunnerCLILockAndCompletionAfterAssetsDeleted(t *testing.T) {
	dir := buildValidLegacyDir(t, filepath.Join(t.TempDir(), "dafeyu"), 1, 0, 140)
	env := startEnv(t, map[string]string{"dafeyu": dir})

	// Hold the exclusive lock -> CLI probe/preview/apply must refuse to run concurrently.
	lock, err := legacyalbum.AcquireLockForDataDir(env.dataDir)
	if err != nil {
		t.Fatalf("acquire lock: %v", err)
	}
	for _, args := range [][]string{
		{"probe", "--config", env.cfgPath, "--base-url", env.ts.URL},
		{"preview", "--config", env.cfgPath, "--base-url", env.ts.URL, "--character", "dafeyu"},
		{"apply", "--config", env.cfgPath, "--base-url", env.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu"},
		{"verify", "--config", env.cfgPath, "--base-url", env.ts.URL, "--character", "dafeyu"},
	} {
		code, _, errOut := runCLI(t, args...)
		if code == 0 || !strings.Contains(errOut, "running") {
			t.Fatalf("CLI %v while locked expected busy failure, got code=%d stderr=%s", args[0], code, errOut)
		}
	}
	lock.Release()

	// Run upgrade to completion, then DELETE the legacy assets_dir entirely.
	runner := newRunner(env, env.ts.Client())
	rep, err := runner.RunOnce(context.Background())
	if err != nil || !rep.Completed {
		t.Fatalf("expected completed, got rep=%+v err=%v", rep, err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}

	// CLI probe/preview/apply/verify must hit the completion marker BEFORE touching assets_dir.
	for _, args := range [][]string{
		{"probe", "--config", env.cfgPath, "--base-url", env.ts.URL},
		{"preview", "--config", env.cfgPath, "--base-url", env.ts.URL, "--character", "dafeyu"},
		{"apply", "--config", env.cfgPath, "--base-url", env.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu"},
		{"verify", "--config", env.cfgPath, "--base-url", env.ts.URL, "--character", "dafeyu"},
	} {
		code, _, errOut := runCLI(t, args...)
		if code == 0 || !strings.Contains(errOut, "already completed") {
			t.Fatalf("CLI %v after completion+deleted assets expected ErrUpgradeCompleted, got code=%d stderr=%s", args[0], code, errOut)
		}
	}
}
