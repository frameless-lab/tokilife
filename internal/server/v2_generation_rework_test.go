package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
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

// restartFakeClock builds a fresh V2Service over the same store and data
// directory, preserving the deterministic clock, isolated channels and config.
// Background workers are not started in tests, so ticks are explicit.
func (g *genTestCtx) restartFakeClock() *V2Service {
	old := g.e.srv.v2
	nv := newV2Service(old.store, old.auth, old.managerAuth, old.hostAuth, old.ready, old.dataDir)
	nv.logger = old.logger
	nv.setNowMsFn(func() int64 { return g.clock.Load() })
	nv.genManual.Store(true)
	for k, ch := range old.snapshotGenChannels() {
		nv.setGenChannel(k, ch)
	}
	cfg := old.getGenConfig()
	nv.updateGenConfig(func(c *generationConfig) { *c = cfg })
	nv.setGenHooks(old.getGenHooks())
	g.e.srv.v2 = nv
	return nv
}

func (g *genTestCtx) genAssetCountBySource(t *testing.T, sourceRef string) int {
	t.Helper()
	var n int
	if err := g.e.srv.v2.store.DB().QueryRow(`SELECT COUNT(*) FROM assets WHERE source_ref = ?`, sourceRef).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func genSubmitSyncPNG(png []byte) func(generationSubmitRequest) generationSubmitResult {
	return func(generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultSync, Media: png, MimeType: "image/png"}
	}
}

func r04Usage(t *testing.T, g *genTestCtx) map[string]any {
	t.Helper()
	cst := time.FixedZone("CST", 8*3600)
	day := time.UnixMilli(g.clock.Load()).In(cst).Format("2006-01-02")
	resp, out := g.e.do("GET", "/v2/characters/"+g.cid+"/album?day="+day, tokOwnerA, "", nil)
	d := g.e.data(resp, out)
	u, ok := d["usage"].(map[string]any)
	if !ok {
		t.Fatalf("R04 usage missing: %v", d)
	}
	return u
}

func revokeBinding(t *testing.T, g *genTestCtx, bindingID, key string) {
	t.Helper()
	b, err := g.e.srv.v2.store.GetBinding(bindingID)
	if err != nil {
		t.Fatal(err)
	}
	req := g.e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, tokOwnerA, key, map[string]any{"status": "revoked"})
	req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, b.Revision))
	resp, out := g.e.doReq(req)
	if resp.StatusCode != 200 || g.e.data(resp, out)["status"] != "revoked" {
		t.Fatalf("revoke binding: %d %v", resp.StatusCode, out)
	}
}

// 01 · P0: authorization revoked after acceptance never reaches submission.
func TestReviewRework1AuthorizationRecheck(t *testing.T) {
	cases := []struct {
		name   string
		revoke func(t *testing.T, g *genTestCtx)
	}{
		{"grants cleared", func(t *testing.T, g *genTestCtx) {
			g.e.replaceGrants(tokOwnerA, g.binding, "rw-clear-grants", []map[string]any{})
		}},
		{"downgraded to read only", func(t *testing.T, g *genTestCtx) {
			g.e.replaceGrants(tokOwnerA, g.binding, "rw-downgrade", []map[string]any{
				{"album_id": g.albumID, "scopes": `["read"]`, "is_default": true},
			})
		}},
		{"binding soft revoked", func(t *testing.T, g *genTestCtx) {
			revokeBinding(t, g, g.binding, "rw-soft-revoke")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := setupGenCtx(t, genTestStartMs)
			g.addDefaultRefs()
			g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 11, 22, 33)))
			body := genReqBody("kitchen", "dress01", "", "撤权前排队")
			resp, out := g.request("rw-auth-q", tokHost, body)
			taskID := gen202(t, resp, out)["task_id"].(string)
			tc.revoke(t, g)
			// Old key and a brand-new key both stay refused; no task or submit.
			for _, key := range []string{"rw-auth-q", "rw-auth-new"} {
				r, o := g.request(key, tokHost, body)
				if r.StatusCode == 202 || (r.StatusCode != 403 && r.StatusCode != 404) {
					t.Fatalf("request after revoke (%s) = %d %v, want 403/404", key, r.StatusCode, o)
				}
			}
			if g.genCount() != 1 || g.mock.submits() != 0 {
				t.Fatalf("before tick count=%d submits=%d", g.genCount(), g.mock.submits())
			}
			g.tick()
			row := g.genRow(taskID)
			if row.State != "cancelled" || row.Reason.String != "authorization_closed" {
				t.Fatalf("after revoke tick state=%s reason=%s, want cancelled/authorization_closed", row.State, row.Reason.String)
			}
			if g.mock.submits() != 0 || row.OutputVersionID.Valid {
				t.Fatalf("revoked task reached provider: submits=%d version=%v", g.mock.submits(), row.OutputVersionID)
			}
			// Clearing everyone else's state does not revive the old key.
			g.tick()
			if g.mock.submits() != 0 || g.genCount() != 1 {
				t.Fatalf("replay tick submits=%d count=%d", g.mock.submits(), g.genCount())
			}
		})
	}

	// joined duplicate never substitutes the original booking binding: revoking
	// the original requester cancels the task even though the joining host still
	// holds a generate grant.
	t.Run("joined cannot grant a new paid permit", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 12, 23, 34)))
		grants := []map[string]any{{"album_id": g.albumID, "scopes": `["read","request_image"]`, "is_default": true}}
		g.e.bindHostToken(tokHost2, tokOwnerA, "rw-bind-host2", grants)
		body := genReqBody("kitchen", "dress01", "", "合并请求")
		resp, out := g.request("rw-join-1", tokHost, body)
		taskID := gen202(t, resp, out)["task_id"].(string)
		resp2, out2 := g.request("rw-join-2", tokHost2, body)
		d2 := gen202(t, resp2, out2)
		if d2["decision"] != "joined" || d2["task_id"] != taskID {
			t.Fatalf("second key = %v, want joined %s", d2, taskID)
		}
		// Revoke the original requesting binding only.
		g.e.replaceGrants(tokOwnerA, g.binding, "rw-join-revoke-original", []map[string]any{})
		g.tick()
		row := g.genRow(taskID)
		if row.State != "cancelled" || g.mock.submits() != 0 {
			t.Fatalf("joined task state=%s submits=%d, want cancelled/0", row.State, g.mock.submits())
		}
		// The joining host can still read its own request key and sees the
		// original joined decision with the latest state.
		r, o := g.e.do("GET", "/v2/albums/"+g.albumID+"/generations?request_key=rw-join-2", tokHost2, "", nil)
		if r.StatusCode != 200 {
			t.Fatalf("joined R15 = %d %v", r.StatusCode, o)
		}
		items := g.e.data(r, o)["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("joined R15 items = %v", items)
		}
		it := items[0].(map[string]any)
		if it["task_id"] != taskID || it["decision"] != "joined" || it["state"] != "cancelled" {
			t.Fatalf("joined R15 item = %v", it)
		}
	})
}

// 02 · P0: an expired, conflicted or unprovable lease never submits; the
// persisted permit is never cleared, re-claimed or reissued.
func TestReviewRework1LeaseBeforeSubmit(t *testing.T) {
	t.Run("lease expires after permit commit", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 21, 22, 23)))
		g.e.srv.v2.genHooks.afterAuthorizeBeforeSubmit = func(taskID string) error {
			g.clock.Add(g.e.srv.v2.genConfig.LeaseTTLMs + 1)
			return nil
		}
		resp, out := g.request("rw-lease-exp", tokHost, genReqBody("kitchen", "dress01", "", "许可后过期"))
		taskID := gen202(t, resp, out)["task_id"].(string)
		g.tick()
		row := g.genRow(taskID)
		if g.mock.submits() != 0 {
			t.Fatalf("expired lease submitted %d times", g.mock.submits())
		}
		if row.State != "failed_uncertain" || row.Reason.String != "lease_lost_before_submit" {
			t.Fatalf("row after expired lease = state=%s reason=%s", row.State, row.Reason.String)
		}
		if !row.DispatchKey.Valid || row.DispatchKey.String != "gdk_"+taskID || !row.DispatchedMs.Valid {
			t.Fatalf("persisted permit cleared or changed: key=%v dispatched=%v", row.DispatchKey, row.DispatchedMs)
		}
		if g.genAssetCountBySource(t, "generation:"+taskID) != 0 {
			t.Fatal("expired lease published an asset")
		}
		if _, dayUnits, _ := g.e.srv.v2.store.DayOccupancy(spaceA, g.albumID, row.QuotaDay, ""); dayUnits != 1200 {
			t.Fatalf("uncertain permit must keep occupying quota, units=%d", dayUnits)
		}
		for i := 0; i < 3; i++ {
			g.tick()
		}
		after := g.genRow(taskID)
		if g.mock.submits() != 0 || after.State != "failed_uncertain" || after.DispatchKey.String != row.DispatchKey.String {
			t.Fatalf("re-tick submits=%d state=%s key=%v", g.mock.submits(), after.State, after.DispatchKey)
		}
	})

	t.Run("lease ownership conflict before submit", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 24, 25, 26)))
		g.e.srv.v2.genHooks.afterAuthorizeBeforeSubmit = func(taskID string) error {
			_, err := g.e.srv.v2.store.DB().Exec(`UPDATE generations SET lease_worker = 'other-worker' WHERE task_id = ?`, taskID)
			return err
		}
		resp, out := g.request("rw-lease-old", tokHost, genReqBody("kitchen", "dress01", "", "旧执行者"))
		taskID := gen202(t, resp, out)["task_id"].(string)
		g.tick()
		row := g.genRow(taskID)
		if g.mock.submits() != 0 || row.State != "failed_uncertain" || !row.DispatchKey.Valid {
			t.Fatalf("old worker submits=%d state=%s key=%v", g.mock.submits(), row.State, row.DispatchKey)
		}
		g.tick()
		if g.mock.submits() != 0 {
			t.Fatalf("old worker resubmitted later: %d", g.mock.submits())
		}
	})

	t.Run("restart after crash does not resubmit", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 27, 28, 29)))
		g.e.srv.v2.genHooks.afterAuthorizeBeforeSubmit = func(taskID string) error {
			return fmt.Errorf("simulated crash after permit")
		}
		resp, out := g.request("rw-lease-restart", tokHost, genReqBody("kitchen", "dress01", "", "崩溃重启"))
		taskID := gen202(t, resp, out)["task_id"].(string)
		g.tick()
		before := g.genRow(taskID)
		if before.State != "dispatched" || !before.DispatchKey.Valid || g.mock.submits() != 0 {
			t.Fatalf("after crash row=%s key=%v submits=%d", before.State, before.DispatchKey, g.mock.submits())
		}
		g.clock.Add(g.e.srv.v2.genConfig.LeaseTTLMs + 1)
		g.restartFakeClock()
		g.tick()
		after := g.genRow(taskID)
		if g.mock.submits() != 0 {
			t.Fatalf("restart resubmitted: %d", g.mock.submits())
		}
		if after.State != "failed_uncertain" || after.Reason.String != "interrupted_after_dispatch" {
			t.Fatalf("restart recovery state=%s reason=%s", after.State, after.Reason.String)
		}
		if after.DispatchKey.String != before.DispatchKey.String || after.DispatchedMs.Int64 != before.DispatchedMs.Int64 {
			t.Fatalf("restart changed persisted permit: %+v vs %+v", after.DispatchKey, before.DispatchKey)
		}
		if _, dayUnits, _ := g.e.srv.v2.store.DayOccupancy(spaceA, g.albumID, after.QuotaDay, ""); dayUnits != 1200 {
			t.Fatalf("restart uncertain units=%d, want 1200", dayUnits)
		}
	})
}

// 03 · P0: estimate, model and limits are re-checked inside G03 against the
// current consented channel, excluding this task's own placeholder.
func TestReviewRework1QuoteRecheck(t *testing.T) {
	t.Run("quote above daily units cancels before create", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.mock.setQuote(1200, true)
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 31, 32, 33)))
		resp, out := g.request("rw-quote-high", tokHost, genReqBody("kitchen", "dress01", "", "报价上调"))
		taskID := gen202(t, resp, out)["task_id"].(string)
		if row := g.genRow(taskID); row.EstimateUnits != 1200 {
			t.Fatalf("accepted estimate=%d, want 1200", row.EstimateUnits)
		}
		g.mock.setQuote(120000, true)
		g.tick()
		row := g.genRow(taskID)
		if g.mock.submits() != 0 || row.State != "cancelled" || row.Reason.String != "quota_recheck_failed" {
			t.Fatalf("over-limit quote submits=%d state=%s reason=%s", g.mock.submits(), row.State, row.Reason.String)
		}
		if _, dayUnits, _ := g.e.srv.v2.store.DayOccupancy(spaceA, g.albumID, row.QuotaDay, ""); dayUnits != 0 {
			t.Fatalf("cancelled task still occupies quota: %d", dayUnits)
		}
	})

	t.Run("unknown quote refuses create", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 34, 35, 36)))
		resp, out := g.request("rw-quote-unknown", tokHost, genReqBody("kitchen", "dress01", "", "报价未知"))
		taskID := gen202(t, resp, out)["task_id"].(string)
		g.mock.setQuote(0, false)
		g.tick()
		row := g.genRow(taskID)
		if g.mock.submits() != 0 || row.State != "cancelled" || row.Reason.String != "estimate_unknown" {
			t.Fatalf("unknown quote submits=%d state=%s reason=%s", g.mock.submits(), row.State, row.Reason.String)
		}
	})

	t.Run("model changed under same profile refuses create", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 37, 38, 39)))
		resp, out := g.request("rw-model-change", tokHost, genReqBody("kitchen", "dress01", "", "模型变化"))
		taskID := gen202(t, resp, out)["task_id"].(string)
		g.mock.setModel("mock-image-v2")
		g.tick()
		row := g.genRow(taskID)
		if g.mock.submits() != 0 || row.State != "cancelled" || row.Reason.String != "channel_model_changed" {
			t.Fatalf("model change submits=%d state=%s reason=%s", g.mock.submits(), row.State, row.Reason.String)
		}
	})

	t.Run("changed quote within limit updates snapshot, placeholder and R04", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		img := makePNGFor(t, 16, 16, 41, 42, 43)
		g.mock.setSubmit(genSubmitSyncPNG(img))
		resp, out := g.request("rw-quote-change", tokHost, genReqBody("kitchen", "dress01", "", "限内报价变化"))
		taskID := gen202(t, resp, out)["task_id"].(string)
		g.mock.setQuote(5000, true)
		g.tick()
		row := g.genRow(taskID)
		if row.State != "completed" || g.mock.submits() != 1 {
			t.Fatalf("in-limit quote change state=%s submits=%d", row.State, g.mock.submits())
		}
		if row.EstimateUnits != 5000 {
			t.Fatalf("permit estimate_units=%d, want 5000", row.EstimateUnits)
		}
		snap := decodeSnapshot(row.ConsentSnapshotJSON)
		if snap.EstimateUnits != 5000 || snap.Model != "mock-image-v1" {
			t.Fatalf("snapshot after re-estimate = %+v", snap)
		}
		usage := r04Usage(t, g)
		if usage["generation_count"] != float64(1) || usage["estimated_units"] != float64(5000) {
			t.Fatalf("R04 usage = %v", usage)
		}
		recent := usage["recent_tasks"].([]any)
		if len(recent) != 1 || recent[0].(map[string]any)["estimate_units"] != float64(5000) {
			t.Fatalf("R04 recent tasks = %v", recent)
		}
	})
}

// 04 · P1: backlog processed in one tick does not bypass the minimum interval,
// and rate limits are evaluated against issued submissions across midnight.
func TestReviewRework1RateLimitBacklogAndMidnight(t *testing.T) {
	t.Run("backlog tasks do not share one submission instant", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 51, 52, 53)))
		resp, out := g.request("rw-rate-1", tokHost, genReqBody("kitchen", "dress01", "", "积压一"))
		task1 := gen202(t, resp, out)["task_id"].(string)
		g.clock.Add(int64(6 * time.Minute / time.Millisecond))
		resp2, out2 := g.request("rw-rate-2", tokHost, genReqBody("bedroom", "dress02", "", "积压二"))
		task2 := gen202(t, resp2, out2)["task_id"].(string)
		// Both queued, then processed after a one-hour backlog. The first one
		// must not be blocked by the later one; the second must not bypass the
		// 5-minute interval because both would otherwise dispatch at the same ms.
		g.clock.Add(int64(60 * time.Minute / time.Millisecond))
		g.tick()
		first, second := g.genRow(task1), g.genRow(task2)
		if first.State != "completed" || !first.DispatchedMs.Valid {
			t.Fatalf("first backlog task state=%s dispatched=%v", first.State, first.DispatchedMs)
		}
		if first.DispatchedMs.Int64 != g.clock.Load() {
			t.Fatalf("first dispatched_ms=%d, want permit clock %d", first.DispatchedMs.Int64, g.clock.Load())
		}
		if second.State != "cancelled" || second.Reason.String != "quota_recheck_failed" || second.DispatchedMs.Valid {
			t.Fatalf("second backlog task state=%s reason=%s dispatched=%v", second.State, second.Reason.String, second.DispatchedMs)
		}
		if g.mock.submits() != 1 {
			t.Fatalf("backlog submits=%d, want 1", g.mock.submits())
		}
	})

	t.Run("cross midnight transfer and rolling window", func(t *testing.T) {
		start := mustMsForTest("2026-12-17T23:58:00+08:00")
		g := setupGenCtx(t, start)
		g.addDefaultRefs()
		g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 54, 55, 56)))
		resp, out := g.request("rw-mid-1", tokHost, genReqBody("kitchen", "dress01", "", "跨午夜一"))
		task1 := gen202(t, resp, out)["task_id"].(string)
		if row := g.genRow(task1); row.QuotaDay != "2026-12-17" {
			t.Fatalf("before midnight quota_day=%s", row.QuotaDay)
		}
		midnight := mustMsForTest("2026-12-18T00:00:00+08:00")
		g.clock.Store(midnight + int64(2*time.Minute/time.Millisecond))
		g.tick()
		row1 := g.genRow(task1)
		if row1.State != "completed" || row1.QuotaDay != "2026-12-18" || row1.DispatchedMs.Int64 != g.clock.Load() {
			t.Fatalf("cross-midnight dispatch state=%s quota_day=%s dispatched=%d", row1.State, row1.QuotaDay, row1.DispatchedMs.Int64)
		}
		if one, units, _ := g.e.srv.v2.store.DayOccupancy(spaceA, g.albumID, "2026-12-18", ""); one != 1 || units != 1200 {
			t.Fatalf("new day occupancy count=%d units=%d", one, units)
		}
		if one, units, _ := g.e.srv.v2.store.DayOccupancy(spaceA, g.albumID, "2026-12-17", ""); one != 0 || units != 0 {
			t.Fatalf("old day occupancy count=%d units=%d, want 0", one, units)
		}
		// Six minutes later a second request is accepted (crossing midnight does
		// not reset the interval), while the rolling 30-minute window still
		// contains the first submission.
		g.clock.Add(int64(6 * time.Minute / time.Millisecond))
		resp2, out2 := g.request("rw-mid-2", tokHost, genReqBody("bedroom", "dress02", "", "跨午夜二"))
		task2 := gen202(t, resp2, out2)["task_id"].(string)
		g.tick()
		if row := g.genRow(task2); row.State != "completed" || row.QuotaDay != "2026-12-18" {
			t.Fatalf("second cross-midnight task state=%s day=%s", row.State, row.QuotaDay)
		}
		// A third request within the rolling 30-minute window (two submissions
		// already dispatched) is refused at acceptance, even on the new day.
		g.clock.Add(int64(6 * time.Minute / time.Millisecond))
		r3, o3 := g.request("rw-mid-3", tokHost, genReqBody("kitchen", "dress02", "", "跨午夜三"))
		if r3.StatusCode != 409 || errCode(o3) != "budget_exhausted" {
			t.Fatalf("rolling 30-minute third request = %d %v, want 409 budget_exhausted", r3.StatusCode, o3)
		}
		if g.mock.submits() != 2 {
			t.Fatalf("cross-midnight submits=%d, want 2", g.mock.submits())
		}
	})
}

// 05 · P1: missing channel credentials cannot enable an album, cannot create
// a task, and never leave a false uncertain or occupation after a permit.
func TestReviewRework1ChannelCredentials(t *testing.T) {
	const envName = "TEST_V12_REWORK_GEN_KEY"
	provider := "httpgen-rework"
	png := makePNGFor(t, 16, 16, 61, 62, 63)
	var callsMu sync.Mutex
	submitCalls, pollCalls := 0, 0
	providerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer rework-test-dummy-key" {
			w.WriteHeader(401)
			return
		}
		callsMu.Lock()
		defer callsMu.Unlock()
		if r.Method == http.MethodPost {
			submitCalls++
		} else {
			pollCalls++
		}
		body, _ := io.ReadAll(r.Body)
		_ = body
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"job_id": "job5", "status": "running"})
	}))
	defer providerSrv.Close()
	t.Setenv(envName, "")
	register := func(g *genTestCtx) {
		g.e.srv.v2.setGenerationChannels(map[string]config.V2GenerationChannelSettings{
			provider: {ProviderRef: provider, BaseURL: providerSrv.URL, Model: "http-image-v1", APIKeyEnv: envName, UnitPriceUnits: 1200, TimeoutSeconds: 2},
		})
	}

	t.Run("R03 cannot enable without env key", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		register(g)
		resp, out := g.e.do("POST", "/v2/characters", tokOwnerA, "rw-cred-char", map[string]any{"display_name": "凭据"})
		cid := g.e.data(resp, out)["character_id"].(string)
		body := genAlbumBody(true, true, 5, 5, 100000, provider, true)
		req := g.e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, "rw-cred-r03", body)
		req.Header.Set("If-None-Match", "*")
		r, o := g.e.doReq(req)
		if r.StatusCode != 422 || errCode(o) != "invalid_argument" || errField(o) != "generation.provider_profile_id" {
			t.Fatalf("R03 enable without key = %d field=%s %v", r.StatusCode, errField(o), o)
		}
		if strings.Contains(fmt.Sprint(o), "rework-test-dummy-key") {
			t.Fatal("R03 error leaked a credential")
		}
		// With a configured key the same request succeeds.
		t.Setenv(envName, "rework-test-dummy-key")
		req2 := g.e.albumRequest("PUT", "/v2/characters/"+cid+"/album", tokOwnerA, "rw-cred-r03-ok", body)
		req2.Header.Set("If-None-Match", "*")
		r2, o2 := g.e.doReq(req2)
		if r2.StatusCode != 201 {
			t.Fatalf("R03 enable with key = %d %v", r2.StatusCode, o2)
		}
	})

	t.Run("R14 refuses new request without env key", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		register(g)
		t.Setenv(envName, "rework-test-dummy-key")
		g.updateAlbum("rw-cred-album", genAlbumBody(true, true, 5, 5, 100000, provider, true))
		t.Setenv(envName, "")
		before := g.genCount()
		resp, out := g.request("rw-cred-r14", tokHost, genReqBody("kitchen", "dress01", "", "无密钥申请"))
		if resp.StatusCode != 409 || errCode(out) != "channel_unavailable" {
			t.Fatalf("R14 without key = %d %v, want 409 channel_unavailable", resp.StatusCode, out)
		}
		if g.genCount() != before {
			t.Fatalf("task created without credentials: %d -> %d", before, g.genCount())
		}
		if usage := r04Usage(t, g); usage["generation_count"] != float64(0) || usage["estimated_units"] != float64(0) {
			t.Fatalf("no-key request occupied quota: %v", usage)
		}
	})

	t.Run("queued task cancelled after key removal before permit", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		register(g)
		t.Setenv(envName, "rework-test-dummy-key")
		g.updateAlbum("rw-cred-album2", genAlbumBody(true, true, 5, 5, 100000, provider, true))
		resp, out := g.request("rw-cred-q", tokHost, genReqBody("kitchen", "dress01", "", "排队后移除密钥"))
		taskID := gen202(t, resp, out)["task_id"].(string)
		t.Setenv(envName, "")
		g.tick()
		row := g.genRow(taskID)
		if row.State != "cancelled" || row.Reason.String != "channel_credentials_missing" {
			t.Fatalf("queued no-key row state=%s reason=%s", row.State, row.Reason.String)
		}
		if _, units, _ := g.e.srv.v2.store.DayOccupancy(spaceA, g.albumID, row.QuotaDay, ""); units != 0 {
			t.Fatalf("cancelled no-key task occupies units=%d", units)
		}
		callsMu.Lock()
		sc, pc := submitCalls, pollCalls
		callsMu.Unlock()
		if sc != 0 || pc != 0 {
			t.Fatalf("provider called without key: submit=%d poll=%d", sc, pc)
		}
	})

	t.Run("permit written then key removed is refundable not uncertain", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		register(g)
		t.Setenv(envName, "rework-test-dummy-key")
		g.updateAlbum("rw-cred-album3", genAlbumBody(true, true, 5, 5, 100000, provider, true))
		cleared := false
		g.e.srv.v2.genHooks.afterAuthorizeBeforeSubmit = func(taskID string) error {
			if !cleared {
				cleared = true
				_ = os.Setenv(envName, "")
			}
			return nil
		}
		defer os.Setenv(envName, "")
		resp, out := g.request("rw-cred-permit", tokHost, genReqBody("kitchen", "dress01", "", "许可后移除密钥"))
		taskID := gen202(t, resp, out)["task_id"].(string)
		g.tick()
		row := g.genRow(taskID)
		if row.State != "failed_refundable" || row.Reason.String != "channel_credentials_missing" {
			t.Fatalf("post-permit missing key state=%s reason=%s, want failed_refundable", row.State, row.Reason.String)
		}
		if !row.QuotaReleasedMs.Valid || !row.DispatchKey.Valid {
			t.Fatalf("refundable row missing release/permit evidence: released=%v key=%v", row.QuotaReleasedMs, row.DispatchKey)
		}
		if _, units, _ := g.e.srv.v2.store.DayOccupancy(spaceA, g.albumID, row.QuotaDay, ""); units != 0 {
			t.Fatalf("refundable no-key task occupies units=%d", units)
		}
		if g.genAssetCountBySource(t, "generation:"+taskID) != 0 {
			t.Fatal("no-key task produced an asset")
		}
		callsMu.Lock()
		sc, pc := submitCalls, pollCalls
		callsMu.Unlock()
		if sc != 0 || pc != 0 {
			t.Fatalf("provider called after key removal: submit=%d poll=%d", sc, pc)
		}
		_ = png
	})
}

// 06 · P1: R15 request_key never reveals task ids or decisions across albums.
func TestReviewRework1R15CrossAlbumIsolation(t *testing.T) {
	g := setupGenCtx(t, genTestStartMs)
	g.addDefaultRefs()
	g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 71, 72, 73)))
	bodyA := genReqBody("kitchen", "dress01", "", "相册A任务")
	respA, outA := g.request("rw-cross-a", tokHost, bodyA)
	taskA := gen202(t, respA, outA)["task_id"].(string)
	// Second key on album A joins the same task.
	respJoin, outJoin := g.request("rw-cross-join", tokHost, bodyA)
	joined := gen202(t, respJoin, outJoin)
	if joined["decision"] != "joined" || joined["task_id"] != taskA {
		t.Fatalf("second key = %v", joined)
	}
	// A second album B in the same space.
	albumB := genAlbumBody(true, true, 5, 5, 100000, "mock1", true)
	_, albumBID := g.createGenAlbum(tokOwnerA, "rw-cross-b-album", albumB)
	// Same binding now only has access to album B.
	g.e.replaceGrants(tokOwnerA, g.binding, "rw-cross-regrant-b", []map[string]any{
		{"album_id": albumBID, "scopes": `["read","request_image"]`, "is_default": true},
	})
	for _, key := range []string{"rw-cross-a", "rw-cross-join"} {
		r, o := g.e.do("GET", "/v2/albums/"+albumBID+"/generations?request_key="+key, tokHost, "", nil)
		if r.StatusCode != 200 {
			t.Fatalf("cross-album R15 (%s) = %d %v", key, r.StatusCode, o)
		}
		items := g.e.data(r, o)["items"].([]any)
		if len(items) != 0 {
			t.Fatalf("cross-album R15 (%s) leaked items: %v", key, items)
		}
		raw, _ := json.Marshal(o)
		if strings.Contains(string(raw), taskA) || strings.Contains(string(raw), "accepted") || strings.Contains(string(raw), "joined") {
			t.Fatalf("cross-album response leaked task/decision: %s", raw)
		}
	}
	// Restore album A access: first key keeps accepted (even as state moves),
	// second key keeps joined and points at the same task.
	g.e.replaceGrants(tokOwnerA, g.binding, "rw-cross-regrant-a", []map[string]any{
		{"album_id": g.albumID, "scopes": `["read","request_image"]`, "is_default": true},
		{"album_id": albumBID, "scopes": `["read"]`, "is_default": false},
	})
	g.tick()
	r1, o1 := g.e.do("GET", "/v2/albums/"+g.albumID+"/generations?request_key=rw-cross-a", tokHost, "", nil)
	if r1.StatusCode != 200 {
		t.Fatalf("same-album first key R15 = %d %v", r1.StatusCode, o1)
	}
	items1 := g.e.data(r1, o1)["items"].([]any)
	if len(items1) != 1 {
		t.Fatalf("first key items=%v", items1)
	}
	it1 := items1[0].(map[string]any)
	if it1["task_id"] != taskA || it1["decision"] != "accepted" || it1["state"] != "completed" {
		t.Fatalf("first key item=%v", it1)
	}
	r2, o2 := g.e.do("GET", "/v2/albums/"+g.albumID+"/generations?request_key=rw-cross-join", tokHost, "", nil)
	items2 := g.e.data(r2, o2)["items"].([]any)
	if len(items2) != 1 {
		t.Fatalf("second key items=%v", items2)
	}
	it2 := items2[0].(map[string]any)
	if it2["task_id"] != taskA || it2["decision"] != "joined" || it2["state"] != "completed" {
		t.Fatalf("second key item=%v", it2)
	}
	// Same-album receipt pointing at a task that no longer exists still reports
	// unavailable only when the album marker proves it belongs to this album.
	orphanEv, _ := json.Marshal(genReceiptEvidence{AlbumID: albumBID})
	if _, err := g.e.srv.v2.store.RunIdempotent(v2store.IdempotentOp{
		PrincipalKey: v2store.BoundHostPrincipal(g.binding), IdempotencyKey: "rw-cross-orphan", Action: genActionRequest,
		Fingerprint: v2store.Fingerprint("GENERATION_REQUEST", albumBID, "orphan", ""), Source: "http",
	}, func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
		return v2store.ExecOutcome{Decision: v2store.DecisionApplied, TargetType: "generation", TargetID: "g_missing_rework", ResultCode: "queued", Evidence: string(orphanEv)}, nil
	}); err != nil {
		t.Fatal(err)
	}
	// Query on album A must not reveal album B's orphan marker.
	rA, oA := g.e.do("GET", "/v2/albums/"+g.albumID+"/generations?request_key=rw-cross-orphan", tokHost, "", nil)
	if items := g.e.data(rA, oA)["items"].([]any); len(items) != 0 {
		t.Fatalf("other-album orphan marker leaked on A: %v", items)
	}
	// On its own album the missing target is explicitly unavailable.
	rB, oB := g.e.do("GET", "/v2/albums/"+albumBID+"/generations?request_key=rw-cross-orphan", tokHost, "", nil)
	if rB.StatusCode != 200 {
		t.Fatalf("same album orphan R15 = %d %v", rB.StatusCode, oB)
	}
	itemsB := g.e.data(rB, oB)["items"].([]any)
	if len(itemsB) != 1 || itemsB[0].(map[string]any)["state"] != "unavailable" || itemsB[0].(map[string]any)["decision"] != "accepted" {
		t.Fatalf("same-album orphan item=%v", itemsB)
	}
}

// 07 · P1: external R14/R15 decisions are accepted/joined while the internal
// operations ledger still records the generic applied value.
func TestReviewRework1AcceptedDecisionContract(t *testing.T) {
	g := setupGenCtx(t, genTestStartMs)
	g.addDefaultRefs()
	g.mock.setSubmit(genSubmitSyncPNG(makePNGFor(t, 16, 16, 81, 82, 83)))
	body := genReqBody("kitchen", "dress01", "", "决策契约")
	resp, out := g.request("rw-decision-1", tokHost, body)
	d := gen202(t, resp, out)
	if d["decision"] != "accepted" || d["state"] != "queued" {
		t.Fatalf("first R14 = %v, want accepted/queued", d)
	}
	taskID := d["task_id"].(string)
	// Internal ledger keeps its generic applied decision.
	receipt, ok, err := g.e.srv.v2.store.FindOperationTarget(v2store.BoundHostPrincipal(g.binding), "rw-decision-1")
	if err != nil || !ok || receipt.Decision != v2store.DecisionApplied {
		t.Fatalf("internal receipt = %+v ok=%v err=%v", receipt, ok, err)
	}
	// Original-key replay stays accepted while state advances.
	respR, outR := g.request("rw-decision-1", tokHost, body)
	dR := gen202(t, respR, outR)
	if respR.Header.Get("Idempotency-Replayed") != "true" || dR["decision"] != "accepted" || dR["task_id"] != taskID {
		t.Fatalf("replay = %v header=%s", dR, respR.Header.Get("Idempotency-Replayed"))
	}
	// Second key merges as joined and carries its own original decision.
	respJ, outJ := g.request("rw-decision-2", tokHost, body)
	dJ := gen202(t, respJ, outJ)
	if dJ["decision"] != "joined" || dJ["task_id"] != taskID {
		t.Fatalf("second key = %v, want joined", dJ)
	}
	// Run to completion, restart and recover both via R15 request_key.
	g.tick()
	g.restartFakeClock()
	r15 := func(key string) map[string]any {
		t.Helper()
		r, o := g.e.do("GET", "/v2/albums/"+g.albumID+"/generations?request_key="+key, tokHost, "", nil)
		if r.StatusCode != 200 {
			t.Fatalf("R15 %s = %d %v", key, r.StatusCode, o)
		}
		items := g.e.data(r, o)["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("R15 %s items=%v", key, items)
		}
		return items[0].(map[string]any)
	}
	it1 := r15("rw-decision-1")
	if it1["task_id"] != taskID || it1["decision"] != "accepted" || it1["state"] != "completed" {
		t.Fatalf("R15 original after restart = %v", it1)
	}
	it2 := r15("rw-decision-2")
	if it2["task_id"] != taskID || it2["decision"] != "joined" || it2["state"] != "completed" {
		t.Fatalf("R15 joined after restart = %v", it2)
	}
	// Replay after completion still reports accepted.
	respC, outC := g.request("rw-decision-1", tokHost, body)
	dC := gen202(t, respC, outC)
	if dC["decision"] != "accepted" || dC["state"] != "completed" {
		t.Fatalf("replay after completion = %v", dC)
	}
}

// 08 · P1: a failed completion transaction keeps the original recoverable and
// publication resumes once without regenerating.
func TestReviewRework1PublishRecovery(t *testing.T) {
	t.Run("assets insert failure keeps original and recovers once", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		img := makePNGFor(t, 16, 16, 91, 92, 93)
		g.mock.setSubmit(genSubmitSyncPNG(img))
		if _, err := g.e.srv.v2.store.DB().Exec(`CREATE TRIGGER rw_fail_assets_once BEFORE INSERT ON assets BEGIN SELECT RAISE(ABORT, 'injected_assets_failure'); END`); err != nil {
			t.Fatal(err)
		}
		resp, out := g.request("rw-pub-1", tokHost, genReqBody("kitchen", "dress01", "", "入册失败恢复"))
		taskID := gen202(t, resp, out)["task_id"].(string)
		if err := g.e.srv.v2.runGenerationTick(context.Background()); err == nil {
			t.Fatal("expected injected assets failure to surface")
		}
		row := g.genRow(taskID)
		if row.State != "downloaded" || g.mock.submits() != 1 {
			t.Fatalf("after failed publish state=%s submits=%d", row.State, g.mock.submits())
		}
		if !row.OutputRef.Valid || !row.OutputSha256.Valid {
			t.Fatalf("failed publish cleared output reference: %+v", row)
		}
		abs, err := g.e.srv.v2.stagingAbsPath(row.OutputRef.String)
		if err != nil {
			t.Fatal(err)
		}
		staged, err := os.ReadFile(abs)
		if err != nil || sha256HexBytes(staged) != row.OutputSha256.String {
			t.Fatalf("staged original lost or changed after failed publish: err=%v", err)
		}
		if g.genAssetCountBySource(t, "generation:"+taskID) != 0 {
			t.Fatal("failed publish inserted an asset row")
		}
		// Clear the fault, advance past the lease and restart the service.
		if _, err := g.e.srv.v2.store.DB().Exec(`DROP TRIGGER rw_fail_assets_once`); err != nil {
			t.Fatal(err)
		}
		g.clock.Add(g.e.srv.v2.genConfig.LeaseTTLMs + 1)
		g.restartFakeClock()
		g.tick()
		done := g.genRow(taskID)
		if done.State != "completed" || !done.OutputVersionID.Valid {
			t.Fatalf("recovered publish state=%s version=%v reason=%s", done.State, done.OutputVersionID, done.Reason.String)
		}
		if g.mock.submits() != 1 {
			t.Fatalf("recovery regenerated: submits=%d", g.mock.submits())
		}
		if n := g.genAssetCountBySource(t, "generation:"+taskID); n != 1 {
			t.Fatalf("published assets for task=%d, want 1", n)
		}
		if _, err := os.Stat(abs); !os.IsNotExist(err) {
			t.Fatalf("staging original still present after commit: %v", err)
		}
		versionID := done.OutputVersionID.String
		asset, err := g.e.srv.v2.store.GetAssetInAlbum(spaceA, g.albumID, versionID)
		if err != nil || asset.SourceRef != "generation:"+taskID || asset.Sha256 != sha256HexBytes(img) {
			t.Fatalf("published asset = %+v err=%v", asset, err)
		}
		// R09 search and R17 media both reach the same registered version.
		sr, so := g.e.do("POST", "/v2/albums/"+g.albumID+"/photos/search", tokOwnerA, "", map[string]any{
			"must": map[string]any{"keywords": []string{"入册失败恢复"}},
		})
		if sr.StatusCode != 200 {
			t.Fatalf("R09 search = %d %v", sr.StatusCode, so)
		}
		sraw, _ := json.Marshal(so)
		if !strings.Contains(string(sraw), versionID) {
			t.Fatalf("R09 search did not return published version %s: %s", versionID, sraw)
		}
		st, ctype, media, _ := g.e.previewMedia(g.albumID, versionID, tokOwnerA)
		if st != 200 || !strings.HasPrefix(ctype, "image/png") || sha256HexBytes(media) != sha256HexBytes(img) {
			t.Fatalf("R17 media status=%d type=%s len=%d", st, ctype, len(media))
		}
		usage := r04Usage(t, g)
		if usage["generation_count"] != float64(1) || usage["estimated_units"] != float64(1200) {
			t.Fatalf("R04 after recovery = %v", usage)
		}
		// Repeated recovery ticks neither duplicate assets nor resubmit.
		g.tick()
		g.clock.Add(int64(time.Minute / time.Millisecond))
		g.tick()
		if g.mock.submits() != 1 || g.genAssetCountBySource(t, "generation:"+taskID) != 1 {
			t.Fatalf("duplicate recovery submits=%d assets=%d", g.mock.submits(), g.genAssetCountBySource(t, "generation:"+taskID))
		}
		// R14 replay still returns the same accepted task and completed state.
		resp2, out2 := g.request("rw-pub-1", tokHost, genReqBody("kitchen", "dress01", "", "入册失败恢复"))
		d2 := gen202(t, resp2, out2)
		if d2["task_id"] != taskID || d2["state"] != "completed" || d2["decision"] != "accepted" {
			t.Fatalf("replay after recovery = %v", d2)
		}
	})

	t.Run("truncated staged file is never published", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		img := makePNGFor(t, 16, 16, 94, 95, 96)
		g.mock.setSubmit(genSubmitSyncPNG(img))
		g.e.srv.v2.genHooks.afterStageBeforeRecord = func(taskID string) error {
			return fmt.Errorf("simulated crash after staging")
		}
		resp, out := g.request("rw-pub-half", tokHost, genReqBody("kitchen", "dress01", "", "半截文件"))
		taskID := gen202(t, resp, out)["task_id"].(string)
		g.tick()
		row := g.genRow(taskID)
		if row.State != "dispatched" || !row.OutputRef.Valid {
			t.Fatalf("after crash after staging row=%s ref=%v", row.State, row.OutputRef)
		}
		abs, err := g.e.srv.v2.stagingAbsPath(row.OutputRef.String)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, img[:len(img)/2], 0o644); err != nil {
			t.Fatal(err)
		}
		g.clock.Add(g.e.srv.v2.genConfig.LeaseTTLMs + 1)
		g.restartFakeClock()
		g.tick()
		after := g.genRow(taskID)
		if after.State != "failed_uncertain" || after.Reason.String != "output_unrecoverable" {
			t.Fatalf("half file state=%s reason=%s, want failed_uncertain/output_unrecoverable", after.State, after.Reason.String)
		}
		if after.OutputVersionID.Valid || g.genAssetCountBySource(t, "generation:"+taskID) != 0 {
			t.Fatal("truncated staged file was published")
		}
		if g.mock.submits() != 1 {
			t.Fatalf("half file recovery resubmitted: %d", g.mock.submits())
		}
	})

	t.Run("same digest reuses the registered version", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		img := makePNGFor(t, 16, 16, 97, 98, 99)
		g.mock.setSubmit(genSubmitSyncPNG(img))
		resp, out := g.request("rw-pub-same-1", tokHost, genReqBody("kitchen", "dress01", "", "同摘要一"))
		task1 := gen202(t, resp, out)["task_id"].(string)
		g.tick()
		row1 := g.genRow(task1)
		if row1.State != "completed" {
			t.Fatalf("first same-digest task state=%s", row1.State)
		}
		g.clock.Add(int64(6 * time.Minute / time.Millisecond))
		resp2, out2 := g.request("rw-pub-same-2", tokHost, genReqBody("bedroom", "dress02", "", "同摘要二"))
		task2 := gen202(t, resp2, out2)["task_id"].(string)
		g.tick()
		row2 := g.genRow(task2)
		if row2.State != "completed" || row2.OutputVersionID.String != row1.OutputVersionID.String {
			t.Fatalf("second same-digest task state=%s version=%v, want reused %s", row2.State, row2.OutputVersionID, row1.OutputVersionID.String)
		}
		if g.genAssetCountBySource(t, "generation:"+task1) != 1 || g.genAssetCountBySource(t, "generation:"+task2) != 0 {
			t.Fatalf("same-digest asset rows src1=%d src2=%d", g.genAssetCountBySource(t, "generation:"+task1), g.genAssetCountBySource(t, "generation:"+task2))
		}
		if g.mock.submits() != 2 {
			t.Fatalf("same-digest submits=%d, want 2", g.mock.submits())
		}
	})
}

// 09 · P1: automatic polling is bounded before the deadline and stops at the
// persisted deadline; a result already returned after the deadline is honored.
func TestReviewRework1CheckDeadline(t *testing.T) {
	t.Run("automatic checks stop at deadline across ticks and restart", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.setPollTiming(1000, 60_000)
		g.mock.setSubmit(func(generationSubmitRequest) generationSubmitResult {
			return generationSubmitResult{Kind: genResultAccepted, RemoteJobID: "job9"}
		})
		resp, out := g.request("rw-deadline", tokHost, genReqBody("kitchen", "dress01", "", "截止测试"))
		taskID := gen202(t, resp, out)["task_id"].(string)
		g.tick()
		row := g.genRow(taskID)
		if row.State != "remote_running" || !row.CheckDeadlineMs.Valid || row.CheckDeadlineMs.Int64 != genTestStartMs+60000 {
			t.Fatalf("after accepted state=%s deadline=%v", row.State, row.CheckDeadlineMs)
		}
		deadline := row.CheckDeadlineMs.Int64
		// Bounded backoff before the deadline: polling is not repeated each tick.
		if g.mock.pollCallsForTest() != 0 {
			t.Fatalf("polled immediately after submit: %d", g.mock.pollCallsForTest())
		}
		g.tick()
		if g.mock.pollCallsForTest() != 0 {
			t.Fatalf("polled before next_check: %d", g.mock.pollCallsForTest())
		}
		g.clock.Store(genTestStartMs + 1000)
		g.mock.setPoll(func(jobID, dispatchKey string) generationPollResult {
			return generationPollResult{Kind: genPollRunning}
		})
		g.tick()
		basePolls := g.mock.pollCallsForTest()
		if basePolls != 1 {
			t.Fatalf("expected one bounded poll at next_check, got %d", basePolls)
		}
		// Advance one ms past the persisted deadline: the task becomes uncertain
		// without any poll.
		g.clock.Store(deadline + 1)
		g.tick()
		uncertain := g.genRow(taskID)
		if uncertain.State != "failed_uncertain" || uncertain.Reason.String != "check_deadline_exhausted" {
			t.Fatalf("deadline state=%s reason=%s", uncertain.State, uncertain.Reason.String)
		}
		afterDeadline := g.mock.pollCallsForTest()
		if afterDeadline != basePolls {
			t.Fatalf("polled while reaching deadline: %d -> %d", basePolls, afterDeadline)
		}
		for i := 0; i < 3; i++ {
			g.tick()
		}
		if got := g.mock.pollCallsForTest(); got != afterDeadline {
			t.Fatalf("automatic reconcile polled after deadline: %d -> %d", afterDeadline, got)
		}
		g.restartFakeClock()
		for i := 0; i < 3; i++ {
			g.tick()
		}
		restarted := g.genRow(taskID)
		if got := g.mock.pollCallsForTest(); got != afterDeadline {
			t.Fatalf("restart resumed polls after deadline: %d -> %d", afterDeadline, got)
		}
		if !restarted.CheckDeadlineMs.Valid || restarted.CheckDeadlineMs.Int64 != deadline || restarted.State != "failed_uncertain" {
			t.Fatalf("restart changed deadline/state: deadline=%v state=%s", restarted.CheckDeadlineMs, restarted.State)
		}
	})

	t.Run("trusted result returned during poll after deadline is still handled", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		g.addDefaultRefs()
		g.setPollTiming(1000, 60_000)
		img := makePNGFor(t, 16, 16, 101, 102, 103)
		g.mock.setSubmit(func(generationSubmitRequest) generationSubmitResult {
			return generationSubmitResult{Kind: genResultAccepted, RemoteJobID: "job9late"}
		})
		resp, out := g.request("rw-deadline-late", tokHost, genReqBody("kitchen", "dress01", "", "返回时过截止"))
		taskID := gen202(t, resp, out)["task_id"].(string)
		g.tick()
		deadline := g.genRow(taskID).CheckDeadlineMs.Int64
		g.clock.Store(genTestStartMs + 1000)
		g.mock.setPoll(func(jobID, dispatchKey string) generationPollResult {
			// The provider response arrives after the local deadline passed.
			g.clock.Store(deadline + 5000)
			return generationPollResult{Kind: genPollSucceeded, Media: img, MimeType: "image/png"}
		})
		g.tick()
		row := g.genRow(taskID)
		if row.State != "completed" || !row.OutputVersionID.Valid {
			t.Fatalf("late returned result state=%s reason=%s", row.State, row.Reason.String)
		}
		if g.mock.pollCallsForTest() != 1 || g.mock.submits() != 1 {
			t.Fatalf("late returned result polls=%d submits=%d", g.mock.pollCallsForTest(), g.mock.submits())
		}
		if g.genAssetCountBySource(t, "generation:"+taskID) != 1 {
			t.Fatal("late returned result not published")
		}
	})
}

func (m *mockGenChannel) pollCallsForTest() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pollCalls
}

// 10 · P1: an HTTP provider response echoing another job id or key is a
// conflict: never publish, close, refund or overwrite the original evidence.
func TestReviewRework1HTTPResultIdentity(t *testing.T) {
	img := makePNGFor(t, 16, 16, 111, 112, 113)
	b64 := base64.StdEncoding.EncodeToString(img)
	var mu sync.Mutex
	submits, polls := 0, 0
	// Responses per job id; overwritten between phases.
	responses := map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer rework-http-dummy-key" {
			w.WriteHeader(401)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			submits++
			body, _ := io.ReadAll(r.Body)
			var req map[string]any
			_ = json.Unmarshal(body, &req)
			jobID, _ := req["idempotency_key"].(string)
			// Each submission gets a deterministic distinct job id from a counter.
			jobID = fmt.Sprintf("j%d", submits)
			_ = json.NewEncoder(w).Encode(map[string]any{"job_id": jobID, "status": "running"})
			return
		}
		jobID := strings.TrimPrefix(r.URL.Path, "/")
		polls++
		resp, ok := responses[jobID]
		if !ok {
			_ = json.NewEncoder(w).Encode(map[string]any{"job_id": jobID, "status": "running"})
			return
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	const envName = "TEST_V12_REWORK_HTTP_KEY"
	t.Setenv(envName, "rework-http-dummy-key")

	g := setupGenCtx(t, genTestStartMs)
	g.addDefaultRefs()
	g.setPollTiming(1000, 10*60*1000)
	g.e.srv.v2.setGenerationChannels(map[string]config.V2GenerationChannelSettings{
		"http10": {ProviderRef: "http10", BaseURL: server.URL, Model: "http-image-v1", APIKeyEnv: envName, UnitPriceUnits: 1200, TimeoutSeconds: 2},
	})
	g.updateAlbum("rw-http10-album", genAlbumBody(true, true, 5, 5, 100000, "http10", true))

	requestTask := func(key, scene, outfit string) string {
		t.Helper()
		resp, out := g.request(key, tokHost, genReqBody(scene, outfit, "", "结果隔离"+key))
		return gen202(t, resp, out)["task_id"].(string)
	}

	// 1) Create j1 via HTTP, then poll j1 returning j2 + valid PNG → conflict.
	task1 := requestTask("rw-http-j1", "kitchen", "dress01")
	g.tick()
	row1 := g.genRow(task1)
	if row1.State != "remote_running" || row1.RemoteJobID.String != "j1" || !row1.DispatchKey.Valid {
		t.Fatalf("after HTTP submit state=%s job=%v key=%v", row1.State, row1.RemoteJobID, row1.DispatchKey)
	}
	origKey := row1.DispatchKey.String
	origDeadline := row1.CheckDeadlineMs.Int64
	mu.Lock()
	responses["j1"] = map[string]any{"job_id": "j2", "status": "succeeded", "data": []any{map[string]any{"b64_json": b64}}}
	mu.Unlock()
	g.clock.Add(1000)
	g.tick()
	afterConflict := g.genRow(task1)
	if afterConflict.State != "remote_running" || afterConflict.OutputVersionID.Valid || afterConflict.QuotaReleasedMs.Valid {
		t.Fatalf("job-id conflict changed task: state=%s version=%v released=%v", afterConflict.State, afterConflict.OutputVersionID, afterConflict.QuotaReleasedMs)
	}
	if afterConflict.RemoteJobID.String != "j1" || afterConflict.DispatchKey.String != origKey || afterConflict.CheckDeadlineMs.Int64 != origDeadline {
		t.Fatalf("conflict overwrote original evidence: job=%v key=%v deadline=%v", afterConflict.RemoteJobID, afterConflict.DispatchKey, afterConflict.CheckDeadlineMs)
	}
	if g.genAssetCountBySource(t, "generation:"+task1) != 0 {
		t.Fatal("conflicting image was published")
	}

	// 2) Conflict failure evidence (j2 + not_consumed) must not close or refund.
	mu.Lock()
	responses["j1"] = map[string]any{"job_id": "j2", "status": "failed", "not_consumed": true}
	mu.Unlock()
	g.clock.Add(5000)
	g.tick()
	afterConflictFail := g.genRow(task1)
	if afterConflictFail.State != "remote_running" || afterConflictFail.QuotaReleasedMs.Valid || afterConflictFail.Reason.Valid {
		t.Fatalf("conflict failure evidence closed task: state=%s released=%v reason=%v", afterConflictFail.State, afterConflictFail.QuotaReleasedMs, afterConflictFail.Reason)
	}

	// 3) Conflicting idempotency key with a valid PNG is also rejected.
	mu.Lock()
	responses["j1"] = map[string]any{"job_id": "j1", "idempotency_key": "other-key", "status": "succeeded", "data": []any{map[string]any{"b64_json": b64}}}
	mu.Unlock()
	g.clock.Add(5000)
	g.tick()
	afterKeyConflict := g.genRow(task1)
	if afterKeyConflict.State != "remote_running" || g.genAssetCountBySource(t, "generation:"+task1) != 0 {
		t.Fatalf("key conflict accepted: state=%s", afterKeyConflict.State)
	}

	// 4) Normal j1 result now completes and publishes.
	mu.Lock()
	responses["j1"] = map[string]any{"job_id": "j1", "status": "succeeded", "data": []any{map[string]any{"b64_json": b64}}}
	mu.Unlock()
	g.clock.Add(5000)
	g.tick()
	done1 := g.genRow(task1)
	if done1.State != "completed" || !done1.OutputVersionID.Valid {
		t.Fatalf("normal j1 state=%s reason=%s", done1.State, done1.Reason.String)
	}
	if g.genAssetCountBySource(t, "generation:"+task1) != 1 {
		t.Fatal("normal j1 did not publish exactly once")
	}
	mu.Lock()
	s1, p1 := submits, polls
	mu.Unlock()
	if s1 != 1 {
		t.Fatalf("HTTP submits=%d, want 1", s1)
	}

	// 5) Late result: task j2 reaches deadline → uncertain; conflicting late
	// evidence leaves it unchanged; trusted late j2 publishes directly.
	g.clock.Add(int64(6 * time.Minute / time.Millisecond))
	task2 := requestTask("rw-http-j2", "bedroom", "dress02")
	g.tick()
	row2 := g.genRow(task2)
	if row2.State != "remote_running" || row2.RemoteJobID.String != "j2" {
		t.Fatalf("task2 submit state=%s job=%v", row2.State, row2.RemoteJobID)
	}
	deadline2 := row2.CheckDeadlineMs.Int64
	// Jump past deadline so the task closes uncertain without polling.
	g.clock.Store(deadline2 + 1)
	g.tick()
	unc := g.genRow(task2)
	if unc.State != "failed_uncertain" || unc.Reason.String != "check_deadline_exhausted" {
		t.Fatalf("task2 deadline state=%s reason=%s", unc.State, unc.Reason.String)
	}
	mu.Lock()
	pollsBeforeLate := polls
	responses["j2"] = map[string]any{"job_id": "j3", "status": "succeeded", "data": []any{map[string]any{"b64_json": b64}}}
	mu.Unlock()
	if _, err := g.e.srv.v2.genReconcileUncertain(context.Background()); err != nil {
		t.Fatal(err)
	}
	still := g.genRow(task2)
	if still.State != "failed_uncertain" || still.OutputVersionID.Valid || still.QuotaReleasedMs.Valid || still.RemoteJobID.String != "j2" {
		t.Fatalf("conflicting late result changed uncertain task: state=%s version=%v released=%v job=%v", still.State, still.OutputVersionID, still.QuotaReleasedMs, still.RemoteJobID)
	}
	if g.genAssetCountBySource(t, "generation:"+task2) != 0 {
		t.Fatal("conflicting late result published")
	}
	mu.Lock()
	responses["j2"] = map[string]any{"job_id": "j2", "status": "succeeded", "data": []any{map[string]any{"b64_json": b64}}}
	mu.Unlock()
	if changed, err := g.e.srv.v2.genReconcileUncertain(context.Background()); err != nil {
		t.Fatal(err)
	} else {
		_ = changed
	}
	lateDone := g.genRow(task2)
	if lateDone.State != "completed" || !lateDone.OutputVersionID.Valid {
		t.Fatalf("trusted late result state=%s reason=%s ref=%v sha=%v", lateDone.State, lateDone.Reason.String, lateDone.OutputRef, lateDone.OutputSha256)
	}
	if lateDone.OutputVersionID.String != done1.OutputVersionID.String {
		t.Fatalf("same-digest late result version=%s, want reused %s", lateDone.OutputVersionID.String, done1.OutputVersionID.String)
	}
	mu.Lock()
	s2, p2 := submits, polls
	mu.Unlock()
	if s2 != 2 || p2 <= p1 || p2-pollsBeforeLate < 2 {
		t.Fatalf("HTTP counters submits=%d polls=%d latePolls=%d", s2, p2, p2-pollsBeforeLate)
	}
	_ = p1
}
