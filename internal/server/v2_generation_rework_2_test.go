package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/v2store"
)

// Rework 2 regression tests. All fixtures use the real Core assembly, an
// isolated temporary seven-table database, a controllable clock and loopback or
// mock providers. No paid call or real message is made.

type rework2BodyHook struct {
	data []byte
	once sync.Once
	hook func()
}

func (b *rework2BodyHook) Read(p []byte) (int, error) {
	b.once.Do(b.hook)
	if len(b.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	return n, nil
}
func (b *rework2BodyHook) Close() error { return nil }

type rework2HookCapture struct {
	once   sync.Once
	done   chan struct{}
	status int
	body   string
	err    error
}

func newRework2HookCapture() *rework2HookCapture {
	return &rework2HookCapture{done: make(chan struct{})}
}

func (c *rework2HookCapture) wait(t *testing.T) (int, string, error) {
	t.Helper()
	select {
	case <-c.done:
		return c.status, c.body, c.err
	case <-time.After(2 * time.Second):
		t.Fatal("body-read hook did not run")
		return 0, "", nil
	}
}

func rework2R06Hook(g *genTestCtx, key string, body map[string]any, revision int64) (func(), *rework2HookCapture) {
	raw, _ := json.Marshal(body)
	cap := newRework2HookCapture()
	url := g.e.ts.URL + "/v2/me/bindings/" + g.binding
	return func() {
		defer cap.once.Do(func() { close(cap.done) })
		req, err := http.NewRequest("PUT", url, bytes.NewReader(raw))
		if err != nil {
			cap.err = err
			return
		}
		req.Header.Set("Authorization", "Bearer "+tokOwnerA)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, revision))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			cap.err = err
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		cap.status = resp.StatusCode
		cap.body = string(b)
	}, cap
}

func rework2HookedR14(g *genTestCtx, key string, body map[string]any, hook func()) (*http.Response, map[string]any, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequest("POST", g.e.ts.URL+"/v2/albums/"+g.albumID+"/generations", &rework2BodyHook{data: raw, hook: hook})
	if err != nil {
		return nil, nil, err
	}
	req.ContentLength = int64(len(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tokHost)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	respRaw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, err
	}
	var out map[string]any
	if len(respRaw) > 0 {
		if err := json.Unmarshal(respRaw, &out); err != nil {
			return resp, nil, fmt.Errorf("decode: %w (%s)", err, string(respRaw))
		}
	}
	return resp, out, nil
}

func rework2GenReceiptCount(t *testing.T, g *genTestCtx) int {
	t.Helper()
	var n int
	if err := g.e.srv.v2.store.DB().QueryRow(`SELECT COUNT(*) FROM operations WHERE action = ?`, genActionRequest).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func rework2OriginalReceiptDecision(t *testing.T, g *genTestCtx, key string) string {
	t.Helper()
	var decision string
	if err := g.e.srv.v2.store.DB().QueryRow(`SELECT decision FROM operations WHERE action = ? AND idempotency_key = ?`, genActionRequest, key).Scan(&decision); err != nil {
		t.Fatal(err)
	}
	return decision
}

func rework2DayOccupancy(t *testing.T, g *genTestCtx, day string) (int, int64) {
	t.Helper()
	count, units, err := g.e.srv.v2.store.DayOccupancy(spaceA, g.albumID, day, "")
	if err != nil {
		t.Fatal(err)
	}
	return count, units
}

// 01 · R14 admission rechecks the requesting binding, its target album and
// generation grant inside the transaction before dedup/receipt replay or
// creation, even when R06 commits while the request body is being read.
func TestReviewRework2R14AdmissionAuthorizationRace(t *testing.T) {
	start := genTestStartMs
	day := "2026-12-17"
	revokeCases := []struct {
		name string
		r06  func(g *genTestCtx, rev int64) map[string]any
	}{
		{"grants cleared during body read", func(g *genTestCtx, rev int64) map[string]any {
			return map[string]any{"grants": []any{}}
		}},
		{"downgraded to read-only during body read", func(g *genTestCtx, rev int64) map[string]any {
			return map[string]any{"grants": []map[string]any{{"album_id": g.albumID, "scopes": `["read"]`, "is_default": true}}}
		}},
		{"binding revoked during body read", func(g *genTestCtx, rev int64) map[string]any {
			return map[string]any{"status": "revoked"}
		}},
	}
	for _, tc := range revokeCases {
		t.Run(tc.name, func(t *testing.T) {
			g := setupGenCtx(t, start)
			g.addDefaultRefs()
			g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 201, 202, 203)))
			binding, err := g.e.srv.v2.store.GetBinding(g.binding)
			if err != nil {
				t.Fatal(err)
			}
			body := genReqBody("kitchen", "dress01", "", "读体撤权")
			hook, cap := rework2R06Hook(g, "rw2-r14-"+tc.name, tc.r06(g, binding.Revision), binding.Revision)
			resp, out, err := rework2HookedR14(g, "rw2-r14-race", body, hook)
			if err != nil {
				t.Fatal(err)
			}
			hstatus, hbody, herr := cap.wait(t)
			if herr != nil || hstatus != 200 {
				t.Fatalf("R06 in body hook = %d err=%v body=%s", hstatus, herr, hbody)
			}
			if resp.StatusCode != 403 && resp.StatusCode != 404 {
				t.Fatalf("R14 after concurrent revoke = %d %v, want 403/404", resp.StatusCode, out)
			}
			if _, hasData := out["data"]; hasData {
				t.Fatalf("rejected R14 leaked data: %v", out)
			}
			rawOut, _ := json.Marshal(out)
			if strings.Contains(string(rawOut), "task_id") || strings.Contains(string(rawOut), "accepted") || strings.Contains(string(rawOut), "applied") {
				t.Fatalf("rejected R14 leaked task/decision: %s", rawOut)
			}
			if g.genCount() != 0 || rework2GenReceiptCount(t, g) != 0 {
				t.Fatalf("rejected R14 created task/receipt: tasks=%d receipts=%d", g.genCount(), rework2GenReceiptCount(t, g))
			}
			if count, units := rework2DayOccupancy(t, g, day); count != 0 || units != 0 {
				t.Fatalf("rejected R14 occupied quota: count=%d units=%d", count, units)
			}
			g.tick()
			if g.mock.submits() != 0 {
				t.Fatalf("rejected R14 caused provider creates=%d", g.mock.submits())
			}
		})
	}

	t.Run("existing key replay after revoke is refused without changing original facts", func(t *testing.T) {
		g := setupGenCtx(t, start)
		g.addDefaultRefs()
		body := genReqBody("kitchen", "dress01", "", "原键重放")
		resp, out := g.request("rw2-replay-old", tokHost, body)
		taskID := gen202(t, resp, out)["task_id"].(string)
		binding, err := g.e.srv.v2.store.GetBinding(g.binding)
		if err != nil {
			t.Fatal(err)
		}
		hook, cap := rework2R06Hook(g, "rw2-replay-revoke", map[string]any{"grants": []any{}}, binding.Revision)
		resp2, out2, err := rework2HookedR14(g, "rw2-replay-old", body, hook)
		if err != nil {
			t.Fatal(err)
		}
		hstatus, hbody, herr := cap.wait(t)
		if herr != nil || hstatus != 200 {
			t.Fatalf("R06 in body hook = %d err=%v body=%s", hstatus, herr, hbody)
		}
		if resp2.StatusCode != 403 && resp2.StatusCode != 404 {
			t.Fatalf("old-key replay after revoke = %d %v, want 403/404", resp2.StatusCode, out2)
		}
		rawOut, _ := json.Marshal(out2)
		if strings.Contains(string(rawOut), taskID) || strings.Contains(string(rawOut), "accepted") || strings.Contains(string(rawOut), "queued") {
			t.Fatalf("old-key rejection leaked original task/decision: %s", rawOut)
		}
		row := g.genRow(taskID)
		if row.State != "queued" {
			t.Fatalf("original task changed by rejected replay: %s", row.State)
		}
		if g.genCount() != 1 || rework2GenReceiptCount(t, g) != 1 || rework2OriginalReceiptDecision(t, g, "rw2-replay-old") != "applied" {
			t.Fatalf("original task/receipt facts changed: tasks=%d receipts=%d decision=%s",
				g.genCount(), rework2GenReceiptCount(t, g), rework2OriginalReceiptDecision(t, g, "rw2-replay-old"))
		}
		if count, units := rework2DayOccupancy(t, g, day); count != 1 || units != 1200 {
			t.Fatalf("original occupation changed: count=%d units=%d", count, units)
		}
		g.tick()
		if g.mock.submits() != 0 {
			t.Fatalf("revoked queued task submitted: %d", g.mock.submits())
		}
	})

	t.Run("authorized accepted, joined, same-key replay and conflict", func(t *testing.T) {
		g := setupGenCtx(t, start)
		g.addDefaultRefs()
		body := genReqBody("kitchen", "dress01", "", "正常受理")
		resp, out := g.request("rw2-ok-1", tokHost, body)
		d1 := gen202(t, resp, out)
		taskID := d1["task_id"].(string)
		if d1["decision"] != "accepted" {
			t.Fatalf("first decision = %v", d1)
		}
		joinedBody := genReqBody("kitchen", "dress01", "", "同缺口另一个意图")
		resp2, out2 := g.request("rw2-ok-2", tokHost, joinedBody)
		d2 := gen202(t, resp2, out2)
		if d2["decision"] != "joined" || d2["task_id"] != taskID {
			t.Fatalf("same-gap new key = %v, want joined %s", d2, taskID)
		}
		resp3, out3 := g.request("rw2-ok-1", tokHost, body)
		if resp3.StatusCode != 202 || resp3.Header.Get("Idempotency-Replayed") != "true" {
			t.Fatalf("same-key replay = %d header=%q %v", resp3.StatusCode, resp3.Header.Get("Idempotency-Replayed"), out3)
		}
		if d3 := gen202(t, resp3, out3); d3["decision"] != "accepted" || d3["task_id"] != taskID {
			t.Fatalf("replay = %v", d3)
		}
		conflict := genReqBody("kitchen", "dress02", "", "冲突")
		resp4, out4 := g.request("rw2-ok-1", tokHost, conflict)
		if resp4.StatusCode != 409 || errCode(out4) != "key_conflict" {
			t.Fatalf("same-key different body = %d %v, want 409 key_conflict", resp4.StatusCode, out4)
		}
		if g.genCount() != 1 || rework2GenReceiptCount(t, g) != 2 {
			t.Fatalf("after accepted/joined/replay tasks=%d receipts=%d", g.genCount(), rework2GenReceiptCount(t, g))
		}
		if count, units := rework2DayOccupancy(t, g, day); count != 1 || units != 1200 {
			t.Fatalf("joined doubled occupation: count=%d units=%d", count, units)
		}
		if g.mock.submits() != 0 {
			t.Fatalf("R14 submitted before tick: %d", g.mock.submits())
		}
	})

	t.Run("concurrent same-key dedup hit keeps one task and one receipt", func(t *testing.T) {
		g := setupGenCtx(t, start)
		g.addDefaultRefs()
		body := genReqBody("kitchen", "dress01", "", "并发查重")
		ready := make(chan struct{}, 2)
		release := make(chan struct{})
		type outcome struct {
			status   int
			replayed string
			out      map[string]any
			err      error
		}
		results := make(chan outcome, 2)
		for i := 0; i < 2; i++ {
			go func() {
				hook := func() {
					ready <- struct{}{}
					<-release
				}
				resp, out, err := rework2HookedR14(g, "rw2-concurrent", body, hook)
				o := outcome{out: out, err: err}
				if resp != nil {
					o.status = resp.StatusCode
					o.replayed = resp.Header.Get("Idempotency-Replayed")
				}
				results <- o
			}()
		}
		<-ready
		<-ready
		close(release)
		r1, r2 := <-results, <-results
		for i, r := range []outcome{r1, r2} {
			if r.err != nil || r.status != 202 {
				t.Fatalf("concurrent %d status=%d err=%v out=%v", i, r.status, r.err, r.out)
			}
			if gen202(t, &http.Response{StatusCode: r.status}, r.out)["decision"] != "accepted" {
				t.Fatalf("concurrent %d decision=%v", i, r.out)
			}
		}
		d1 := r1.out["data"].(map[string]any)
		d2 := r2.out["data"].(map[string]any)
		if d1["task_id"] != d2["task_id"] {
			t.Fatalf("concurrent tasks differ: %v vs %v", d1, d2)
		}
		replayed := 0
		for _, r := range []outcome{r1, r2} {
			if r.replayed == "true" {
				replayed++
			}
		}
		if replayed != 1 {
			t.Fatalf("concurrent replays=%d, want 1 (r1=%q r2=%q)", replayed, r1.replayed, r2.replayed)
		}
		if g.genCount() != 1 || rework2GenReceiptCount(t, g) != 1 {
			t.Fatalf("concurrent tasks=%d receipts=%d", g.genCount(), rework2GenReceiptCount(t, g))
		}
		if count, units := rework2DayOccupancy(t, g, day); count != 1 || units != 1200 {
			t.Fatalf("concurrent occupation count=%d units=%d", count, units)
		}
	})

	t.Run("transaction precheck rejects a stored receipt before replay", func(t *testing.T) {
		g := setupGenCtx(t, start)
		g.addDefaultRefs()
		resp, out := g.request("rw2-tx-pre", tokHost, genReqBody("kitchen", "dress01", "", "事务查重前验权"))
		gen202(t, resp, out)
		var fp string
		if err := g.e.srv.v2.store.DB().QueryRow(`SELECT fingerprint FROM operations WHERE action = ? AND idempotency_key = ?`, genActionRequest, "rw2-tx-pre").Scan(&fp); err != nil {
			t.Fatal(err)
		}
		execCalled := false
		_, err := g.e.srv.v2.store.RunIdempotent(v2store.IdempotentOp{
			PrincipalKey: v2store.BoundHostPrincipal(g.binding), IdempotencyKey: "rw2-tx-pre",
			Action: genActionRequest, Fingerprint: fp, Source: "http",
			Precheck: func(tx *v2store.WriteTx) error { return v2store.ErrForbidden },
		}, func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
			execCalled = true
			return v2store.ExecOutcome{Decision: v2store.DecisionApplied}, nil
		})
		if !errors.Is(err, v2store.ErrForbidden) || execCalled {
			t.Fatalf("precheck before dedup = err=%v execCalled=%v", err, execCalled)
		}
		if g.genCount() != 1 || rework2GenReceiptCount(t, g) != 1 || rework2OriginalReceiptDecision(t, g, "rw2-tx-pre") != "applied" {
			t.Fatalf("precheck failure changed facts: tasks=%d receipts=%d", g.genCount(), rework2GenReceiptCount(t, g))
		}
	})
}

// 02 · G03 rate recheck covers the longer of min interval and the rolling
// window using actual permit timestamps and only dispatched rows.
func TestReviewRework2LongIntervalRateLimit(t *testing.T) {
	setup60 := func(t *testing.T) (*genTestCtx, func(string, string, string) string) {
		t.Helper()
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.updateAlbum("rw2-long-album", genAlbumBody(true, true, 5, 60, 100000, "mock1", true))
		var mu sync.Mutex
		n := 0
		job := func(req generationSubmitRequest) generationSubmitResult {
			mu.Lock()
			defer mu.Unlock()
			n++
			return generationSubmitResult{Kind: genResultAccepted, RemoteJobID: fmt.Sprintf("long-job-%d", n)}
		}
		g.mock.setSubmit(job)
		g.mock.setPoll(func(jobID, dispatchKey string) generationPollResult {
			return generationPollResult{Kind: genPollRunning}
		})
		request := func(outfit, key, intent string) string {
			resp, out := g.request(key, tokHost, genReqBody("kitchen", outfit, "", intent))
			return gen202(t, resp, out)["task_id"].(string)
		}
		return g, request
	}

	t.Run("60 minute interval survives 31 minute backlog", func(t *testing.T) {
		g, request := setup60(t)
		task1 := request("dress01", "rw2-long-1", "长间隔一")
		g.clock.Add(int64(61 * time.Minute / time.Millisecond))
		g.tick()
		row1 := g.genRow(task1)
		if row1.State != "remote_running" || !row1.DispatchedMs.Valid || row1.DispatchedMs.Int64 != g.clock.Load() {
			t.Fatalf("first long-interval task state=%s dispatched=%v now=%d", row1.State, row1.DispatchedMs, g.clock.Load())
		}
		task2 := request("dress02", "rw2-long-2", "长间隔二")
		if row := g.genRow(task2); row.State != "queued" {
			t.Fatalf("second task = %s, want queued", row.State)
		}
		g.clock.Add(int64(31 * time.Minute / time.Millisecond))
		g.tick()
		row2 := g.genRow(task2)
		if row2.State != "cancelled" || row2.Reason.String != "quota_recheck_failed" || row2.DispatchedMs.Valid {
			t.Fatalf("second task after 31m = state=%s reason=%s dispatched=%v", row2.State, row2.Reason.String, row2.DispatchedMs)
		}
		if g.mock.submits() != 1 {
			t.Fatalf("provider creates=%d, want 1", g.mock.submits())
		}
		if count, units := rework2DayOccupancy(t, g, "2026-12-17"); count != 1 || units != 1200 {
			t.Fatalf("day occupation count=%d units=%d, want 1/1200", count, units)
		}
		g.tick()
		if row2after := g.genRow(task2); row2after.State != "cancelled" || g.mock.submits() != 1 {
			t.Fatalf("cancelled task resurrected: state=%s creates=%d", row2after.State, g.mock.submits())
		}
	})

	for _, tc := range []struct {
		name    string
		deltaMs int64
		want    string
	}{
		{"one millisecond short of 60 minutes", int64(60*time.Minute/time.Millisecond) - 1, "cancelled"},
		{"exactly 60 minutes", int64(60 * time.Minute / time.Millisecond), "remote_running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, request := setup60(t)
			task1 := request("dress01", "rw2-bound-1", "边界一")
			g.clock.Add(int64(61 * time.Minute / time.Millisecond))
			g.tick()
			if row := g.genRow(task1); row.State != "remote_running" {
				t.Fatalf("first boundary task=%s", row.State)
			}
			task2 := request("dress02", "rw2-bound-2", "边界二")
			before := g.clock.Load()
			g.clock.Store(before + tc.deltaMs)
			g.tick()
			row2 := g.genRow(task2)
			if row2.State != tc.want {
				t.Fatalf("boundary %s state=%s reason=%s, want %s", tc.name, row2.State, row2.Reason.String, tc.want)
			}
			wantCreates := 1
			if tc.want == "remote_running" {
				wantCreates = 2
				if !row2.DispatchedMs.Valid || row2.DispatchedMs.Int64 != g.clock.Load() {
					t.Fatalf("exact boundary dispatched=%v now=%d", row2.DispatchedMs, g.clock.Load())
				}
			} else if row2.Reason.String != "quota_recheck_failed" || row2.DispatchedMs.Valid {
				t.Fatalf("short boundary reason=%s dispatched=%v", row2.Reason.String, row2.DispatchedMs)
			}
			if g.mock.submits() != wantCreates {
				t.Fatalf("boundary creates=%d, want %d", g.mock.submits(), wantCreates)
			}
		})
	}

	t.Run("long interval across midnight does not reset", func(t *testing.T) {
		g := setupGenCtx(t, mustMsForTest("2026-12-17T23:20:00+08:00"))
		g.addDefaultRefs()
		g.updateAlbum("rw2-mid-album", genAlbumBody(true, true, 5, 60, 100000, "mock1", true))
		g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
			return generationSubmitResult{Kind: genResultAccepted, RemoteJobID: "mid-job"}
		})
		g.mock.setPoll(func(jobID, dispatchKey string) generationPollResult {
			return generationPollResult{Kind: genPollRunning}
		})
		resp, out := g.request("rw2-mid-1", tokHost, genReqBody("kitchen", "dress01", "", "跨夜一"))
		task1 := gen202(t, resp, out)["task_id"].(string)
		g.clock.Add(int64(61 * time.Minute / time.Millisecond))
		g.tick()
		if row := g.genRow(task1); row.State != "remote_running" || row.QuotaDay != "2026-12-18" {
			t.Fatalf("first cross-midnight state=%s day=%s", row.State, row.QuotaDay)
		}
		resp2, out2 := g.request("rw2-mid-2", tokHost, genReqBody("kitchen", "dress02", "", "跨夜二"))
		task2 := gen202(t, resp2, out2)["task_id"].(string)
		g.clock.Add(int64(31 * time.Minute / time.Millisecond))
		g.tick()
		row2 := g.genRow(task2)
		if row2.State != "cancelled" || row2.Reason.String != "quota_recheck_failed" {
			t.Fatalf("second after midnight+31m state=%s reason=%s", row2.State, row2.Reason.String)
		}
		if g.mock.submits() != 1 {
			t.Fatalf("cross-midnight creates=%d, want 1", g.mock.submits())
		}
	})

	t.Run("rolling 30 minute cap is two dispatched submissions", func(t *testing.T) {
		base := int64(1_000_000)
		mk := func(id string, dispatchedAt int64, valid bool) v2store.GenerationRow {
			return v2store.GenerationRow{TaskID: id, DispatchedMs: sql.NullInt64{Int64: dispatchedAt, Valid: valid}}
		}
		recent := []v2store.GenerationRow{
			mk("self", base, true), // caller must exclude self from the query; defensive check still allows own record skipped below
			mk("a", base, true),
			mk("b", base+10*60*1000, true),
			mk("queued", 0, false),
		}
		recent = recent[1:] // query already excludes the current task
		if checkDispatchRate(recent, base+20*60*1000, 60_000) {
			t.Fatal("third submission inside 30m was allowed")
		}
		if !checkDispatchRate([]v2store.GenerationRow{recent[0], recent[2]}, base+30*60*1000, 60_000) {
			t.Fatal("submission at exact 30m boundary should leave one rolling permit")
		}
		if checkDispatchRate([]v2store.GenerationRow{mk("last", base, true)}, base+60*60*1000-1, 60*60*1000) {
			t.Fatal("min interval one millisecond short was allowed")
		}
		if !checkDispatchRate([]v2store.GenerationRow{mk("last", base, true)}, base+60*60*1000, 60*60*1000) {
			t.Fatal("exact min interval was rejected")
		}
		if !checkDispatchRate([]v2store.GenerationRow{{TaskID: "queued-only", DispatchedMs: sql.NullInt64{}}}, base, 60*60*1000) {
			t.Fatal("unsubmitted queued row blocked dispatch")
		}
	})

	t.Run("5 minute backlog same tick still submits once", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
			return generationSubmitResult{Kind: genResultAccepted, RemoteJobID: "backlog-5"}
		})
		g.mock.setPoll(func(jobID, dispatchKey string) generationPollResult {
			return generationPollResult{Kind: genPollRunning}
		})
		resp, out := g.request("rw2-b5-1", tokHost, genReqBody("kitchen", "dress01", "", "五分钟一"))
		task1 := gen202(t, resp, out)["task_id"].(string)
		g.clock.Add(int64(6 * time.Minute / time.Millisecond))
		resp2, out2 := g.request("rw2-b5-2", tokHost, genReqBody("kitchen", "dress02", "", "五分钟二"))
		task2 := gen202(t, resp2, out2)["task_id"].(string)
		g.clock.Add(int64(60 * time.Minute / time.Millisecond))
		g.tick()
		if row1 := g.genRow(task1); row1.State != "remote_running" {
			t.Fatalf("first 5m backlog task=%s", row1.State)
		}
		row2 := g.genRow(task2)
		if row2.State != "cancelled" || row2.Reason.String != "quota_recheck_failed" {
			t.Fatalf("second 5m backlog task=%s reason=%s", row2.State, row2.Reason.String)
		}
		if g.mock.submits() != 1 {
			t.Fatalf("5m backlog creates=%d, want 1", g.mock.submits())
		}
	})
}

// 03 · Overflow-safe daily quota checks at R14 and G03.
func TestReviewRework2EstimateOverflowAndBoundaries(t *testing.T) {
	t.Run("checkDailyQuota rejects overflow and illegal values", func(t *testing.T) {
		if checkDailyQuota(0, 0, math.MaxInt64, 5, 100000) {
			t.Fatal("MaxInt64 estimate accepted")
		}
		if checkDailyQuota(1, 1200, math.MaxInt64, 5, 100000) {
			t.Fatal("day units + MaxInt64 overflow accepted")
		}
		for _, tc := range []struct {
			name                                      string
			count                                     int
			dayUnits, newEstimate, maxCount, maxUnits int64
		}{
			{"unknown/nonpositive", 0, 0, 0, 5, 100000},
			{"negative estimate", 0, 0, -1, 5, 100000},
			{"negative day units", 0, -1, 1200, 5, 100000},
			{"negative max units", 0, 0, 1200, 5, -1},
			{"negative max count", 0, 0, 1200, -1, 100000},
			{"negative count", -1, 0, 1200, 5, 100000},
		} {
			if checkDailyQuota(tc.count, tc.dayUnits, tc.newEstimate, tc.maxCount, tc.maxUnits) {
				t.Fatalf("illegal quota %s accepted", tc.name)
			}
		}
		if !checkDailyQuota(1, 1200, 98800, 5, 100000) {
			t.Fatal("exact remaining budget rejected")
		}
		if checkDailyQuota(1, 1200, 98801, 5, 100000) {
			t.Fatal("one unit over remaining budget accepted")
		}
	})

	t.Run("R14 rejects MaxInt64 with existing occupation", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 211, 212, 213)))
		resp, out := g.request("rw2-ovf-r14-1", tokHost, genReqBody("kitchen", "dress01", "", "溢出前置"))
		if gen202(t, resp, out)["task_id"] == "" {
			t.Fatal("missing first task")
		}
		g.tick()
		g.clock.Add(int64(6 * time.Minute / time.Millisecond))
		g.mock.setQuote(math.MaxInt64, true)
		beforeCount := g.genCount()
		resp2, out2 := g.request("rw2-ovf-r14-2", tokHost, genReqBody("kitchen", "dress02", "", "溢出受理"))
		if resp2.StatusCode != 409 || errCode(out2) != "budget_exhausted" {
			t.Fatalf("R14 MaxInt64 quote = %d %v, want 409 budget_exhausted", resp2.StatusCode, out2)
		}
		if g.genCount() != beforeCount || g.mock.submits() != 1 {
			t.Fatalf("R14 overflow created task: tasks %d→%d creates=%d", beforeCount, g.genCount(), g.mock.submits())
		}
		if count, units := rework2DayOccupancy(t, g, "2026-12-17"); count != 1 || units != 1200 {
			t.Fatalf("R14 overflow occupancy count=%d units=%d", count, units)
		}
	})

	t.Run("exact remaining 98800 uses self-excluded occupancy and stays consistent", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 214, 215, 216)))
		resp, out := g.request("rw2-exact-1", tokHost, genReqBody("kitchen", "dress01", "", "恰好用尽一"))
		gen202(t, resp, out)
		g.tick()
		g.clock.Add(int64(6 * time.Minute / time.Millisecond))
		g.mock.setQuote(98800, true)
		resp2, out2 := g.request("rw2-exact-2", tokHost, genReqBody("kitchen", "dress02", "", "恰好用尽二"))
		task2 := gen202(t, resp2, out2)["task_id"].(string)
		row2 := g.genRow(task2)
		if row2.EstimateUnits != 98800 || row2.State != "queued" {
			t.Fatalf("second reservation estimate=%d state=%s", row2.EstimateUnits, row2.State)
		}
		if count, units := rework2DayOccupancy(t, g, "2026-12-17"); count != 2 || units != 100000 {
			t.Fatalf("reserved occupancy count=%d units=%d, want 2/100000", count, units)
		}
		// Keep the same quote: G03 must exclude its own 98800 reservation so
		// 1200 + 98800 fits exactly. A naive sum would double-count self.
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 217, 218, 219)))
		g.tick()
		row2 = g.genRow(task2)
		if row2.State != "completed" || row2.EstimateUnits != 98800 {
			t.Fatalf("exact budget task state=%s estimate=%d reason=%s", row2.State, row2.EstimateUnits, row2.Reason.String)
		}
		var snap genConsentSnapshot
		if err := json.Unmarshal([]byte(row2.ConsentSnapshotJSON.String), &snap); err != nil {
			t.Fatal(err)
		}
		if snap.EstimateUnits != 98800 {
			t.Fatalf("permit snapshot estimate=%d, want 98800", snap.EstimateUnits)
		}
		if count, units := rework2DayOccupancy(t, g, "2026-12-17"); count != 2 || units != 100000 {
			t.Fatalf("R04 occupancy after exact use count=%d units=%d", count, units)
		}
	})

	t.Run("one unit over remaining budget rejected at R14", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 220, 221, 222)))
		resp, out := g.request("rw2-over-1", tokHost, genReqBody("kitchen", "dress01", "", "超出前置"))
		gen202(t, resp, out)
		g.tick()
		g.clock.Add(int64(6 * time.Minute / time.Millisecond))
		g.mock.setQuote(98801, true)
		before := g.genCount()
		resp2, out2 := g.request("rw2-over-2", tokHost, genReqBody("kitchen", "dress02", "", "超出1"))
		if resp2.StatusCode != 409 || errCode(out2) != "budget_exhausted" {
			t.Fatalf("R14 98801 = %d %v, want 409 budget_exhausted", resp2.StatusCode, out2)
		}
		if g.genCount() != before || g.mock.submits() != 1 {
			t.Fatalf("over-budget created task=%d→%d creates=%d", before, g.genCount(), g.mock.submits())
		}
		if count, units := rework2DayOccupancy(t, g, "2026-12-17"); count != 1 || units != 1200 {
			t.Fatalf("over-budget occupancy count=%d units=%d", count, units)
		}
	})

	t.Run("G03 rejects quote overflow before permit", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 223, 224, 225)))
		resp, out := g.request("rw2-g03-ovf-1", tokHost, genReqBody("kitchen", "dress01", "", "G03溢出前置"))
		gen202(t, resp, out)
		g.tick()
		g.clock.Add(int64(6 * time.Minute / time.Millisecond))
		g.mock.setQuote(1200, true)
		resp2, out2 := g.request("rw2-g03-ovf-2", tokHost, genReqBody("kitchen", "dress02", "", "G03溢出"))
		task2 := gen202(t, resp2, out2)["task_id"].(string)
		g.mock.setQuote(math.MaxInt64, true)
		g.tick()
		row2 := g.genRow(task2)
		if row2.State != "cancelled" || row2.Reason.String != "quota_recheck_failed" {
			t.Fatalf("G03 MaxInt64 quote state=%s reason=%s", row2.State, row2.Reason.String)
		}
		if g.mock.submits() != 1 {
			t.Fatalf("G03 overflow creates=%d, want 1", g.mock.submits())
		}
		if count, units := rework2DayOccupancy(t, g, "2026-12-17"); count != 1 || units != 1200 {
			t.Fatalf("G03 overflow occupancy count=%d units=%d", count, units)
		}
	})

	t.Run("in-limit reprice updates task, permit snapshot and R04", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 226, 227, 228)))
		resp, out := g.request("rw2-reprice-1", tokHost, genReqBody("kitchen", "dress01", "", "变价前置"))
		gen202(t, resp, out)
		g.tick()
		g.clock.Add(int64(6 * time.Minute / time.Millisecond))
		g.mock.setQuote(1200, true)
		resp2, out2 := g.request("rw2-reprice-2", tokHost, genReqBody("kitchen", "dress02", "", "限内变价"))
		task2 := gen202(t, resp2, out2)["task_id"].(string)
		if row := g.genRow(task2); row.EstimateUnits != 1200 {
			t.Fatalf("initial estimate=%d", row.EstimateUnits)
		}
		g.mock.setQuote(5000, true)
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 229, 230, 231)))
		g.tick()
		row2 := g.genRow(task2)
		if row2.State != "completed" || row2.EstimateUnits != 5000 {
			t.Fatalf("repriced task state=%s estimate=%d reason=%s", row2.State, row2.EstimateUnits, row2.Reason.String)
		}
		var snap genConsentSnapshot
		if err := json.Unmarshal([]byte(row2.ConsentSnapshotJSON.String), &snap); err != nil {
			t.Fatal(err)
		}
		if snap.EstimateUnits != 5000 {
			t.Fatalf("permit snapshot estimate=%d, want 5000", snap.EstimateUnits)
		}
		usage := r04Usage(t, g)
		if usage["generation_count"] != float64(2) || usage["estimated_units"] != float64(6200) {
			t.Fatalf("R04 after reprice = %v, want count=2 units=6200", usage)
		}
	})
}

// 04 · HTTP submit responses with a conflicting echoed submission key never
// download, publish, close, refund or replace evidence, regardless of status.
func TestReviewRework2CreateResponseKeyConflict(t *testing.T) {
	img := makePNGFor(t, 16, 16, 141, 142, 143)
	b64 := base64.StdEncoding.EncodeToString(img)
	const envName = "TEST_V12_REWORK2_HTTP_KEY"

	runCase := func(t *testing.T, mode string) (*genTestCtx, string, int, int, int) {
		t.Helper()
		var mu sync.Mutex
		submits, polls, downloads := 0, 0, 0
		var server *httptest.Server
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer rework2-dummy-key" {
				w.WriteHeader(401)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if r.URL.Path == "/media" {
				downloads++
				w.Header().Set("Content-Type", "image/png")
				_, _ = w.Write(img)
				return
			}
			if r.Method == http.MethodGet {
				polls++
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"job_id": strings.TrimPrefix(r.URL.Path, "/"), "status": "running"})
				return
			}
			submits++
			key := r.Header.Get("Idempotency-Key")
			w.Header().Set("Content-Type", "application/json")
			switch mode {
			case "conflict_dispatch_202":
				w.WriteHeader(http.StatusAccepted)
				_ = json.NewEncoder(w).Encode(map[string]any{"job_id": "job-bad", "status": "running", "dispatch_key": "wrong-key"})
			case "conflict_idem_200_png":
				_ = json.NewEncoder(w).Encode(map[string]any{"job_id": "job-bad", "idempotency_key": "other-key", "status": "succeeded", "data": []any{map[string]any{"b64_json": b64}}})
			case "conflict_nested_400_notconsumed":
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"not_consumed": true, "data": map[string]any{"dispatch_key": "wrong-key"}})
			case "conflict_307_redirect":
				w.Header().Set("Location", server.URL+"/media")
				w.WriteHeader(http.StatusTemporaryRedirect)
				_ = json.NewEncoder(w).Encode(map[string]any{"dispatch_key": "wrong-key"})
			case "conflict_url_image":
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "succeeded", "data": []any{map[string]any{"url": server.URL + "/media", "dispatch_key": "wrong-key"}}})
			case "echo_ok_png":
				_ = json.NewEncoder(w).Encode(map[string]any{"dispatch_key": key, "status": "succeeded", "data": []any{map[string]any{"b64_json": b64}}})
			case "no_echo_202":
				w.WriteHeader(http.StatusAccepted)
				_ = json.NewEncoder(w).Encode(map[string]any{"job_id": "job-ok", "status": "running"})
			default:
				t.Errorf("unknown mode %s", mode)
			}
		}))
		t.Setenv(envName, "rework2-dummy-key")
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.e.srv.v2.setGenerationChannels(map[string]config.V2GenerationChannelSettings{
			"http04": {ProviderRef: "http04", BaseURL: server.URL, Model: "http-image-v1", APIKeyEnv: envName, UnitPriceUnits: 1200, TimeoutSeconds: 2},
		})
		g.updateAlbum("rw2-http04-album", genAlbumBody(true, true, 5, 5, 100000, "http04", true))
		t.Cleanup(server.Close)
		resp, out := g.request("rw2-http04-"+mode, tokHost, genReqBody("kitchen", "dress01", "", "创建响应 "+mode))
		taskID := gen202(t, resp, out)["task_id"].(string)
		g.tick()
		mu.Lock()
		s, p, d := submits, polls, downloads
		mu.Unlock()
		return g, taskID, s, p, d
	}

	for _, mode := range []string{"conflict_dispatch_202", "conflict_idem_200_png", "conflict_nested_400_notconsumed", "conflict_307_redirect", "conflict_url_image"} {
		t.Run(mode, func(t *testing.T) {
			g, taskID, submits, polls, downloads := runCase(t, mode)
			row := g.genRow(taskID)
			if row.State != "failed_uncertain" || !row.DispatchKey.Valid || row.Reason.String != "dispatch_key_mismatch" {
				t.Fatalf("conflicted create row state=%s reason=%s key=%v", row.State, row.Reason.String, row.DispatchKey)
			}
			if row.RemoteJobID.Valid || row.OutputVersionID.Valid || row.QuotaReleasedMs.Valid {
				t.Fatalf("conflict accepted remote/version/refund: job=%v version=%v released=%v", row.RemoteJobID, row.OutputVersionID, row.QuotaReleasedMs)
			}
			if g.genAssetCountBySource(t, "generation:"+taskID) != 0 {
				t.Fatal("conflicting create response published an asset")
			}
			if submits != 1 || polls != 0 || downloads != 0 {
				t.Fatalf("counters submits=%d polls=%d downloads=%d, want 1/0/0", submits, polls, downloads)
			}
			if count, units := rework2DayOccupancy(t, g, "2026-12-17"); count != 1 || units != 1200 {
				t.Fatalf("conflict occupancy count=%d units=%d, want 1/1200", count, units)
			}
			g.tick()
			if again := g.genRow(taskID); again.State != "failed_uncertain" || g.mock.submits() != 0 {
				t.Fatalf("conflicted task re-submitted: state=%s", again.State)
			}
		})
	}

	t.Run("correct echo completes once", func(t *testing.T) {
		g, taskID, submits, polls, downloads := runCase(t, "echo_ok_png")
		row := g.genRow(taskID)
		if row.State != "completed" || !row.OutputVersionID.Valid {
			t.Fatalf("correct echo state=%s reason=%s", row.State, row.Reason.String)
		}
		if submits != 1 || polls != 0 || downloads != 0 {
			t.Fatalf("correct echo counters=%d/%d/%d", submits, polls, downloads)
		}
		if g.genAssetCountBySource(t, "generation:"+taskID) != 1 {
			t.Fatal("correct echo did not publish once")
		}
	})

	t.Run("no echo 202 keeps accepted contract", func(t *testing.T) {
		g, taskID, submits, polls, downloads := runCase(t, "no_echo_202")
		row := g.genRow(taskID)
		if row.State != "remote_running" || row.RemoteJobID.String != "job-ok" {
			t.Fatalf("no-echo accepted state=%s job=%v", row.State, row.RemoteJobID)
		}
		if submits != 1 || polls != 0 || downloads != 0 {
			t.Fatalf("no-echo accepted counters=%d/%d/%d", submits, polls, downloads)
		}
	})
}

// 05 · After an uncertain task stages its late original but fails asset
// publication, a restarted tick completes it directly from verified local
// bytes without polling or resubmitting.
func rework2StageLateUncertain(t *testing.T, intent string, img []byte, trigger string) (*genTestCtx, string) {
	t.Helper()
	g := setupGenCtx(t, genTestStartMs)
	g.addDefaultRefs()
	g.setPollTiming(1000, 60_000)
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultAccepted, RemoteJobID: "job-old"}
	})
	g.mock.setPoll(func(jobID, dispatchKey string) generationPollResult {
		return generationPollResult{Kind: genPollRunning}
	})
	resp, out := g.request("rw2-late-old", tokHost, genReqBody("kitchen", "dress01", "", intent))
	taskID := gen202(t, resp, out)["task_id"].(string)
	g.tick()
	row := g.genRow(taskID)
	if row.State != "remote_running" || row.RemoteJobID.String != "job-old" || !row.CheckDeadlineMs.Valid {
		t.Fatalf("late setup submit state=%s job=%v deadline=%v", row.State, row.RemoteJobID, row.CheckDeadlineMs)
	}
	g.clock.Store(row.CheckDeadlineMs.Int64 + 1)
	g.tick()
	row = g.genRow(taskID)
	if row.State != "failed_uncertain" || row.Reason.String != "check_deadline_exhausted" {
		t.Fatalf("late setup uncertain state=%s reason=%s", row.State, row.Reason.String)
	}
	if g.mock.pollCallsForTest() != 0 {
		t.Fatalf("late setup polled before deadline stop: %d", g.mock.pollCallsForTest())
	}
	g.mock.setPoll(func(jobID, dispatchKey string) generationPollResult {
		if jobID == "job-old" && dispatchKey == "gdk_"+taskID {
			return generationPollResult{Kind: genPollSucceeded, Media: img, MimeType: "image/png"}
		}
		return generationPollResult{Kind: genPollRunning}
	})
	if _, err := g.e.srv.v2.store.DB().Exec(`CREATE TRIGGER ` + trigger + ` BEFORE INSERT ON assets BEGIN SELECT RAISE(ABORT, 'injected_assets_failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := g.e.srv.v2.genReconcileUncertain(context.Background()); err == nil {
		t.Fatal("expected assets insert trigger to fail explicit reconcile")
	}
	row = g.genRow(taskID)
	if row.State != "failed_uncertain" || !row.OutputRef.Valid || !row.OutputSha256.Valid || row.QuotaReleasedMs.Valid {
		t.Fatalf("after failed late publish state=%s ref=%v sha=%v released=%v", row.State, row.OutputRef, row.OutputSha256, row.QuotaReleasedMs)
	}
	abs, err := g.e.srv.v2.stagingAbsPath(row.OutputRef.String)
	if err != nil {
		t.Fatal(err)
	}
	staged, err := os.ReadFile(abs)
	if err != nil || sha256HexBytes(staged) != row.OutputSha256.String {
		t.Fatalf("late staged original missing/changed: err=%v sha=%s", err, row.OutputSha256.String)
	}
	if g.genAssetCountBySource(t, "generation:"+taskID) != 0 {
		t.Fatal("failed late publish inserted asset")
	}
	return g, taskID
}

func rework2Decision(t *testing.T, g *genTestCtx, taskID, key string, body map[string]any) map[string]any {
	t.Helper()
	row := g.genRow(taskID)
	req := g.e.albumRequest("POST", "/v2/albums/"+g.albumID+"/generations/"+taskID+"/decisions", tokOwnerA, key, body)
	req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, row.Revision))
	resp, out := g.e.doReq(req)
	if resp.StatusCode != 200 {
		t.Fatalf("R16 %s task=%s = %d %v", body["resolution"], taskID, resp.StatusCode, out)
	}
	return g.e.data(resp, out)
}

func TestReviewRework2LateOriginalRecovery(t *testing.T) {
	t.Run("restart tick completes once from verified staged original", func(t *testing.T) {
		img := makePNGFor(t, 16, 16, 241, 242, 243)
		g, taskID := rework2StageLateUncertain(t, "迟到原件", img, "rw2_fail_assets_main")
		row := g.genRow(taskID)
		origDay := row.QuotaDay
		origDeadline := row.CheckDeadlineMs.Int64
		origKey := row.DispatchKey.String
		usageBefore := r04Usage(t, g)
		if usageBefore["generation_count"] != float64(1) || usageBefore["estimated_units"] != float64(1200) {
			t.Fatalf("usage before recovery = %v", usageBefore)
		}
		if _, err := g.e.srv.v2.store.DB().Exec(`DROP TRIGGER rw2_fail_assets_main`); err != nil {
			t.Fatal(err)
		}
		g.clock.Add(g.e.srv.v2.genConfig.LeaseTTLMs + 1)
		g.restartFakeClock()
		for i := 0; i < 3; i++ {
			g.tick()
		}
		done := g.genRow(taskID)
		if done.State != "completed" || !done.OutputVersionID.Valid {
			t.Fatalf("local late recovery state=%s reason=%s version=%v", done.State, done.Reason.String, done.OutputVersionID)
		}
		if done.CheckDeadlineMs.Int64 != origDeadline || done.DispatchKey.String != origKey || done.QuotaReleasedMs.Valid {
			t.Fatalf("recovery changed evidence: deadline %d→%d key %s→%s released=%v",
				origDeadline, done.CheckDeadlineMs.Int64, origKey, done.DispatchKey.String, done.QuotaReleasedMs)
		}
		if g.mock.submits() != 1 || g.mock.pollCallsForTest() != 1 {
			t.Fatalf("recovery counters creates=%d polls=%d, want 1/1", g.mock.submits(), g.mock.pollCallsForTest())
		}
		if g.genAssetCountBySource(t, "generation:"+taskID) != 1 {
			t.Fatalf("recovered assets=%d, want 1", g.genAssetCountBySource(t, "generation:"+taskID))
		}
		if count, units := rework2DayOccupancy(t, g, origDay); count != 1 || units != 1200 {
			t.Fatalf("occupancy after recovery=%d/%d, want 1/1200", count, units)
		}
		usageAfter := r04Usage(t, g)
		if usageAfter["generation_count"] != usageBefore["generation_count"] || usageAfter["estimated_units"] != usageBefore["estimated_units"] {
			t.Fatalf("R04 usage changed: before=%v after=%v", usageBefore, usageAfter)
		}
		versionID := done.OutputVersionID.String
		asset, err := g.e.srv.v2.store.GetAssetInAlbum(spaceA, g.albumID, versionID)
		if err != nil || asset.Sha256 != sha256HexBytes(img) || asset.SourceRef != "generation:"+taskID {
			t.Fatalf("recovered asset=%+v err=%v", asset, err)
		}
		sr, so := g.e.do("POST", "/v2/albums/"+g.albumID+"/photos/search", tokOwnerA, "", map[string]any{
			"must": map[string]any{"keywords": []string{"迟到原件"}},
		})
		if sr.StatusCode != 200 {
			t.Fatalf("R09 search=%d %v", sr.StatusCode, so)
		}
		sraw, _ := json.Marshal(so)
		if !strings.Contains(string(sraw), versionID) {
			t.Fatalf("R09 did not return recovered version %s: %s", versionID, sraw)
		}
		st, ctype, media, _ := g.e.previewMedia(g.albumID, versionID, tokOwnerA)
		if st != 200 || !strings.HasPrefix(ctype, "image/png") || sha256HexBytes(media) != sha256HexBytes(img) {
			t.Fatalf("R17 preview status=%d type=%s len=%d", st, ctype, len(media))
		}
		g.tick()
		if again := g.genRow(taskID); again.State != "completed" || again.OutputVersionID.String != versionID || g.genAssetCountBySource(t, "generation:"+taskID) != 1 {
			t.Fatalf("repeat recovery duplicated state/version/assets: state=%s version=%v assets=%d",
				again.State, again.OutputVersionID.String, g.genAssetCountBySource(t, "generation:"+taskID))
		}
	})

	for _, tc := range []struct {
		name   string
		mutate func([]byte, []byte) []byte
	}{
		{"truncated staged file", func(img, other []byte) []byte { return img[:len(img)/2] }},
		{"digest mismatch staged file", func(img, other []byte) []byte { return other }},
	} {
		t.Run(tc.name+" does not complete and does not block normal tasks", func(t *testing.T) {
			img := makePNGFor(t, 16, 16, 244, 245, 246)
			other := makePNGFor(t, 16, 16, 247, 248, 249)
			trigger := "rw2_fail_assets_" + strings.ReplaceAll(tc.name, " ", "_")
			g, taskID := rework2StageLateUncertain(t, "损坏原件", img, trigger)
			row := g.genRow(taskID)
			abs, err := g.e.srv.v2.stagingAbsPath(row.OutputRef.String)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.e.srv.v2.store.DB().Exec(`DROP TRIGGER ` + trigger); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(abs, tc.mutate(img, other), 0o644); err != nil {
				t.Fatal(err)
			}
			g.clock.Add(g.e.srv.v2.genConfig.LeaseTTLMs + 1)
			g.restartFakeClock()
			// Advance beyond the 5m interval so a normal task can be accepted.
			if g.clock.Load() < genTestStartMs+int64(6*time.Minute/time.Millisecond) {
				g.clock.Store(genTestStartMs + int64(6*time.Minute/time.Millisecond))
			}
			normalImg := makePNGFor(t, 16, 16, 250, 251, 252)
			g.mock.setSubmit(genSubmitSyncPNG(normalImg))
			resp, out := g.request("rw2-normal-after-"+taskID, tokHost, genReqBody("kitchen", "dress02", "", "正常任务"))
			normalTask := gen202(t, resp, out)["task_id"].(string)
			for i := 0; i < 3; i++ {
				g.tick()
			}
			stale := g.genRow(taskID)
			if stale.State != "failed_uncertain" || stale.OutputVersionID.Valid || g.genAssetCountBySource(t, "generation:"+taskID) != 0 {
				t.Fatalf("corrupted local original completed: state=%s version=%v assets=%d",
					stale.State, stale.OutputVersionID, g.genAssetCountBySource(t, "generation:"+taskID))
			}
			if stale.QuotaReleasedMs.Valid {
				t.Fatal("corrupted local original refunded quota")
			}
			if g.mock.pollCallsForTest() != 1 {
				t.Fatalf("corrupted local original polled again: %d", g.mock.pollCallsForTest())
			}
			normal := g.genRow(normalTask)
			if normal.State != "completed" || !normal.OutputVersionID.Valid {
				t.Fatalf("normal task blocked by corrupted local original: state=%s reason=%s", normal.State, normal.Reason.String)
			}
			if g.genAssetCountBySource(t, "generation:"+normalTask) != 1 {
				t.Fatal("normal task did not publish")
			}
		})
	}

	t.Run("manual close or verified unused is never overwritten", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			body       map[string]any
			wantState  string
			wantRefund bool
		}{
			{"close_consumed", map[string]any{"resolution": "close_consumed"}, "failed_consumed", false},
			{"verified_unused", map[string]any{"resolution": "verified_unused", "evidence": "provider-statement:no-charge:rw2"}, "failed_refundable", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				img := makePNGFor(t, 16, 16, 253, 254, 255)
				trigger := "rw2_fail_assets_" + tc.name
				g, taskID := rework2StageLateUncertain(t, "人工结案 "+tc.name, img, trigger)
				if _, err := g.e.srv.v2.store.DB().Exec(`DROP TRIGGER ` + trigger); err != nil {
					t.Fatal(err)
				}
				d := rework2Decision(t, g, taskID, "rw2-dec-"+tc.name, tc.body)
				if d["state"] != tc.wantState {
					t.Fatalf("decision state=%v want %s", d["state"], tc.wantState)
				}
				closed := g.genRow(taskID)
				released := closed.QuotaReleasedMs
				g.clock.Add(g.e.srv.v2.genConfig.LeaseTTLMs + 1)
				g.restartFakeClock()
				for i := 0; i < 3; i++ {
					g.tick()
				}
				after := g.genRow(taskID)
				if after.State != tc.wantState || after.OutputVersionID.Valid || g.genAssetCountBySource(t, "generation:"+taskID) != 0 {
					t.Fatalf("local recovery overwrote %s: state=%s version=%v assets=%d",
						tc.name, after.State, after.OutputVersionID, g.genAssetCountBySource(t, "generation:"+taskID))
				}
				if after.QuotaReleasedMs.Valid != released.Valid || (released.Valid && after.QuotaReleasedMs.Int64 != released.Int64) {
					t.Fatalf("quota release changed for %s: %v→%v", tc.name, released, after.QuotaReleasedMs)
				}
				if tc.wantRefund {
					if count, units := rework2DayOccupancy(t, g, "2026-12-17"); count != 0 || units != 0 {
						t.Fatalf("verified_unused occupancy=%d/%d, want 0", count, units)
					}
				}
				if g.mock.pollCallsForTest() != 1 || g.mock.submits() != 1 {
					t.Fatalf("%s recovery counters creates=%d polls=%d", tc.name, g.mock.submits(), g.mock.pollCallsForTest())
				}
			})
		}
	})

	t.Run("queued same-gap request rechecks gap after local recovery", func(t *testing.T) {
		img := makePNGFor(t, 16, 16, 181, 182, 183)
		g, oldTask := rework2StageLateUncertain(t, "同缺口新单", img, "rw2_fail_assets_gap")
		if _, err := g.e.srv.v2.store.DB().Exec(`DROP TRIGGER rw2_fail_assets_gap`); err != nil {
			t.Fatal(err)
		}
		rework2Decision(t, g, oldTask, "rw2-release-gap", map[string]any{"resolution": "release_gap"})
		if g.clock.Load() < genTestStartMs+int64(6*time.Minute/time.Millisecond) {
			g.clock.Store(genTestStartMs + int64(6*time.Minute/time.Millisecond))
		}
		// Different key, same gap.
		resp, out := g.request("rw2-gap-new", tokHost, genReqBody("kitchen", "dress01", "", "同缺口新单"))
		newTask := gen202(t, resp, out)["task_id"].(string)
		if newTask == oldTask || g.genRow(newTask).State != "queued" {
			t.Fatalf("new same-gap task state=%s", g.genRow(newTask).State)
		}
		g.restartFakeClock()
		for i := 0; i < 3; i++ {
			g.tick()
		}
		oldRow := g.genRow(oldTask)
		if oldRow.State != "completed" || !oldRow.OutputVersionID.Valid {
			t.Fatalf("old local recovery state=%s reason=%s", oldRow.State, oldRow.Reason.String)
		}
		newRow := g.genRow(newTask)
		if newRow.State != "cancelled" || newRow.Reason.String != "gap_filled" || newRow.DispatchedMs.Valid {
			t.Fatalf("new same-gap task state=%s reason=%s dispatched=%v", newRow.State, newRow.Reason.String, newRow.DispatchedMs)
		}
		if g.mock.submits() != 1 || g.mock.pollCallsForTest() != 1 {
			t.Fatalf("gap recheck counters creates=%d polls=%d, want 1/1", g.mock.submits(), g.mock.pollCallsForTest())
		}
		if g.genAssetCountBySource(t, "generation:"+oldTask) != 1 || g.genAssetCountBySource(t, "generation:"+newTask) != 0 {
			t.Fatalf("gap assets old=%d new=%d", g.genAssetCountBySource(t, "generation:"+oldTask), g.genAssetCountBySource(t, "generation:"+newTask))
		}
	})

	t.Run("already submitted second task keeps its own evidence", func(t *testing.T) {
		oldImg := makePNGFor(t, 16, 16, 184, 185, 186)
		newImg := makePNGFor(t, 16, 16, 187, 188, 189)
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.setPollTiming(1000, 60_000)
		g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
			return generationSubmitResult{Kind: genResultAccepted, RemoteJobID: "job-old"}
		})
		g.mock.setPoll(func(jobID, dispatchKey string) generationPollResult {
			return generationPollResult{Kind: genPollRunning}
		})
		resp, out := g.request("rw2-two-old", tokHost, genReqBody("kitchen", "dress01", "", "两单旧"))
		oldTask := gen202(t, resp, out)["task_id"].(string)
		g.tick()
		oldRow := g.genRow(oldTask)
		if oldRow.State != "remote_running" || oldRow.RemoteJobID.String != "job-old" {
			t.Fatalf("old task submit=%s job=%v", oldRow.State, oldRow.RemoteJobID)
		}
		g.clock.Store(oldRow.CheckDeadlineMs.Int64 + 1)
		g.tick()
		oldRow = g.genRow(oldTask)
		if oldRow.State != "failed_uncertain" || oldRow.Reason.String != "check_deadline_exhausted" {
			t.Fatalf("old task deadline=%s reason=%s", oldRow.State, oldRow.Reason.String)
		}
		rework2Decision(t, g, oldTask, "rw2-two-release", map[string]any{"resolution": "release_gap"})
		if g.clock.Load() < genTestStartMs+int64(6*time.Minute/time.Millisecond) {
			g.clock.Store(genTestStartMs + int64(6*time.Minute/time.Millisecond))
		}
		g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
			return generationSubmitResult{Kind: genResultAccepted, RemoteJobID: "job-new"}
		})
		resp2, out2 := g.request("rw2-two-new", tokHost, genReqBody("kitchen", "dress01", "", "两单新"))
		newTask := gen202(t, resp2, out2)["task_id"].(string)
		g.tick()
		newRow := g.genRow(newTask)
		if newRow.State != "remote_running" || newRow.RemoteJobID.String != "job-new" {
			t.Fatalf("new task submit=%s job=%v", newRow.State, newRow.RemoteJobID)
		}
		newKey := newRow.DispatchKey.String
		// Late original for the old job arrives and stages, but publication fails.
		g.mock.setPoll(func(jobID, dispatchKey string) generationPollResult {
			if jobID == "job-old" && dispatchKey == "gdk_"+oldTask {
				return generationPollResult{Kind: genPollSucceeded, Media: oldImg, MimeType: "image/png"}
			}
			return generationPollResult{Kind: genPollRunning}
		})
		if _, err := g.e.srv.v2.store.DB().Exec(`CREATE TRIGGER rw2_fail_assets_two BEFORE INSERT ON assets BEGIN SELECT RAISE(ABORT, 'injected_assets_failure'); END`); err != nil {
			t.Fatal(err)
		}
		if _, err := g.e.srv.v2.genReconcileUncertain(context.Background()); err == nil {
			t.Fatal("expected assets trigger error")
		}
		if _, err := g.e.srv.v2.store.DB().Exec(`DROP TRIGGER rw2_fail_assets_two`); err != nil {
			t.Fatal(err)
		}
		g.clock.Add(g.e.srv.v2.genConfig.LeaseTTLMs + 1)
		g.restartFakeClock()
		g.tick()
		oldDone := g.genRow(oldTask)
		if oldDone.State != "completed" || oldDone.RemoteJobID.String != "job-old" || oldDone.OutputSha256.String != sha256HexBytes(oldImg) {
			t.Fatalf("old local recovery state=%s job=%v sha=%s", oldDone.State, oldDone.RemoteJobID, oldDone.OutputSha256.String)
		}
		newStill := g.genRow(newTask)
		if newStill.State != "remote_running" || newStill.RemoteJobID.String != "job-new" || newStill.DispatchKey.String != newKey || newStill.OutputVersionID.Valid {
			t.Fatalf("new task disturbed by old recovery: state=%s job=%v key=%v version=%v",
				newStill.State, newStill.RemoteJobID, newStill.DispatchKey, newStill.OutputVersionID)
		}
		// Trusted result for the new job completes it with its own evidence.
		g.mock.setPoll(func(jobID, dispatchKey string) generationPollResult {
			if jobID == "job-new" && dispatchKey == newKey {
				return generationPollResult{Kind: genPollSucceeded, Media: newImg, MimeType: "image/png"}
			}
			return generationPollResult{Kind: genPollRunning}
		})
		g.clock.Add(g.e.srv.v2.genConfig.PollIntervalMs * 4)
		g.tick()
		newDone := g.genRow(newTask)
		if newDone.State != "completed" || !newDone.OutputVersionID.Valid || newDone.RemoteJobID.String != "job-new" || newDone.DispatchKey.String != newKey || newDone.OutputSha256.String != sha256HexBytes(newImg) {
			t.Fatalf("new task completion state=%s job=%v key=%v sha=%s", newDone.State, newDone.RemoteJobID, newDone.DispatchKey, newDone.OutputSha256.String)
		}
		if oldDone.OutputVersionID.String == newDone.OutputVersionID.String {
			t.Fatal("distinct outputs reused the same version")
		}
		if g.genAssetCountBySource(t, "generation:"+oldTask) != 1 || g.genAssetCountBySource(t, "generation:"+newTask) != 1 {
			t.Fatalf("distinct evidence assets old=%d new=%d", g.genAssetCountBySource(t, "generation:"+oldTask), g.genAssetCountBySource(t, "generation:"+newTask))
		}
		if g.mock.submits() != 2 {
			t.Fatalf("two-task creates=%d, want 2", g.mock.submits())
		}
		usage := r04Usage(t, g)
		if usage["generation_count"] != float64(2) || usage["estimated_units"] != float64(2400) {
			t.Fatalf("two-task R04 usage=%v, want count=2 units=2400", usage)
		}
	})
}
