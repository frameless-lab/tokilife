package server

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/v2store"
)

// TestV2R04UsageSampledAtUsesInjectedClock verifies P2-06:
// R04 GET /v2/characters/{cid}/album must compute usage.sampled_at from the
// injected v.nowMs() clock rather than real wall-clock time.Now().
func TestV2R04UsageSampledAtUsesInjectedClock(t *testing.T) {
	e := setupV2Env(t)
	e.srv.v2.genManual.Store(true)
	fixedTime := time.Date(2026, 12, 16, 8, 9, 10, 0, time.UTC)
	useFakeClock(e, fixedTime.UnixMilli())

	cid, _ := e.createAlbumCID(tokOwnerA, "r04-clock-test", "时钟测试角色")
	r, o := e.do("GET", "/v2/characters/"+cid+"/album?day=2026-12-16", tokOwnerA, "", nil)
	if r.StatusCode != 200 {
		t.Fatalf("GET album = %d %v", r.StatusCode, o)
	}
	usage, _ := e.data(r, o)["usage"].(map[string]any)
	if usage == nil {
		t.Fatalf("missing usage in response: %v", o)
	}
	if got := usage["sampled_at"]; got != "2026-12-16T08:09:10Z" {
		t.Fatalf("usage.sampled_at = %v, want 2026-12-16T08:09:10Z", got)
	}
}

// TestV2GenerationSoftDeletedCharacterCancelsDeadTask verifies P1-07:
// if a queued task somehow remains after its character is soft-deleted, the
// generation engine must transition it to cancelled (character_inactive) on
// first claim instead of returning an error and infinitely reclaiming it.
func TestV2GenerationSoftDeletedCharacterCancelsDeadTask(t *testing.T) {
	g := setupGenCtx(t, genTestStartMs)
	e := g.e
	g.addDefaultRefs()

	resp, out := e.do("POST", "/v2/albums/"+g.albumID+"/generations", tokHost, "p107-dead-task", genReqBody("kitchen", "dress01", "", "在厨房"))
	taskID := gen202(t, resp, out)["task_id"].(string)

	// Simulate race/orphan where character is soft-deleted while task remains queued.
	now := g.clock.Load()
	if _, err := e.srv.v2.store.DB().Exec(
		`UPDATE characters SET deleted_ms = ?, updated_ms = ? WHERE owner_id = ? AND character_id = ?`,
		now, now, spaceA, g.cid,
	); err != nil {
		t.Fatal(err)
	}

	if err := e.srv.v2.runGenerationTick(context.Background()); err != nil {
		t.Fatalf("runGenerationTick returned unexpected error for soft-deleted character: %v", err)
	}
	row := g.genRow(taskID)
	if row.State != "cancelled" || !row.Reason.Valid || row.Reason.String != "character_inactive" {
		t.Fatalf("dead task state=%s reason=%v, want cancelled / character_inactive", row.State, row.Reason)
	}
}

// TestV2GenerationTickRecoverFromPanic verifies P1-07:
// a panic inside a generation tick must be recovered and logged with stack trace
// without crashing the process.
func TestV2GenerationTickRecoverFromPanic(t *testing.T) {
	g := setupGenCtx(t, genTestStartMs)
	e := g.e
	g.addDefaultRefs()

	var logBuf bytes.Buffer
	e.srv.v2.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		panic("simulated provider panic")
	})

	resp, out := e.do("POST", "/v2/albums/"+g.albumID+"/generations", tokHost, "p107-panic", genReqBody("kitchen", "dress01", "", "测试异常恢复"))
	_ = gen202(t, resp, out)

	// Must not panic out of runGenerationTickSafe.
	e.srv.v2.runGenerationTickSafe(context.Background())

	logs := logBuf.String()
	if !strings.Contains(logs, "v2 generation tick panic") || !strings.Contains(logs, "simulated provider panic") {
		t.Fatalf("expected panic recovery log, got: %q", logs)
	}
}

// TestV2GenerationShutdownDrainsInFlightSubmit verifies P1-01:
// CoreServer.Stop() must allow an already-in-flight paid Submit to finish and
// persist its output to SQLite before closing the store.
func TestV2GenerationShutdownDrainsInFlightSubmit(t *testing.T) {
	g := setupGenCtx(t, genTestStartMs)
	e := g.e
	g.addDefaultRefs()

	img := makePNGFor(t, 16, 16, 42, 84, 126)
	entered := make(chan struct{})
	release := make(chan struct{})
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		close(entered)
		<-release
		return generationSubmitResult{Kind: genResultSync, Media: img, MimeType: "image/png"}
	})

	resp, out := e.do("POST", "/v2/albums/"+g.albumID+"/generations", tokHost, "p101-drain", genReqBody("kitchen", "dress01", "", "停机排空测试"))
	taskID := gen202(t, resp, out)["task_id"].(string)

	// Enable background loop and wake it so Submit starts in generationLoop.
	e.srv.v2.genManual.Store(false)
	e.srv.v2.wakeGeneration()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for background generationLoop to enter Submit")
	}

	stopDone := make(chan struct{})
	go func() {
		e.srv.Stop()
		close(stopDone)
	}()

	// Stop() must wait while Submit is still in-flight (must not close store early).
	select {
	case <-stopDone:
		t.Fatal("Stop() returned before in-flight Submit finished")
	case <-time.After(120 * time.Millisecond):
	}

	// Let Submit complete; Stop() should persist output and then exit cleanly.
	close(release)
	select {
	case <-stopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop() did not finish after in-flight Submit returned")
	}

	// Reopen SQLite read-only to confirm the completed output was persisted before Close().
	store2, err := v2store.Open(v2store.DefaultDatabasePath(e.dataDir))
	if err != nil {
		t.Fatalf("reopen v2store: %v", err)
	}
	defer store2.Close()
	row, err := store2.GetGenerationByID(taskID)
	if err != nil {
		t.Fatalf("GetGenerationByID after restart: %v", err)
	}
	if row.State != "completed" || !row.OutputVersionID.Valid {
		t.Fatalf("persisted row after graceful drain = state=%s output=%v, want completed with output_version_id",
			row.State, row.OutputVersionID)
	}
}
