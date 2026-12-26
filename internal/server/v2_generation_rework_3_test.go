package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/frameless-lab/tokilife/internal/config"
)

// Rework 3 regression tests. All fixtures use the real Core assembly, an
// isolated temporary seven-table database, a controllable clock and loopback
// HTTP provider or mock channel. No paid call or real message is made.

type rework3HTTPStats struct {
	mu        sync.Mutex
	creates   int
	polls     int
	downloads int
	img       []byte
}

func (s *rework3HTTPStats) snapshot() (int, int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.creates, s.polls, s.downloads
}

func rework3WriteJSON(w http.ResponseWriter, status int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func rework3SetupHTTP(
	t *testing.T,
	provider string,
	submit func(server *httptest.Server, w http.ResponseWriter, key string, img []byte),
	poll func(server *httptest.Server, w http.ResponseWriter, jobID, key string, img []byte),
) (*genTestCtx, *rework3HTTPStats, *httptest.Server) {
	t.Helper()
	img := makePNGFor(t, 16, 16, 61, 62, 63)
	stats := &rework3HTTPStats{img: img}
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/media" {
			stats.mu.Lock()
			stats.downloads++
			stats.mu.Unlock()
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(stats.img)
			return
		}
		if r.Header.Get("Authorization") != "Bearer rework3-dummy-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet {
			stats.mu.Lock()
			stats.polls++
			stats.mu.Unlock()
			if poll != nil {
				poll(server, w, strings.TrimPrefix(r.URL.Path, "/"), r.Header.Get("Idempotency-Key"), stats.img)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		stats.mu.Lock()
		stats.creates++
		stats.mu.Unlock()
		if submit != nil {
			submit(server, w, r.Header.Get("Idempotency-Key"), stats.img)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)

	const envName = "TEST_V12_REWORK3_HTTP_KEY"
	t.Setenv(envName, "rework3-dummy-key")
	g := setupGenCtx(t, genTestStartMs)
	g.addDefaultRefs()
	g.setPollTiming(1000, 60_000)
	g.e.srv.v2.setGenerationChannels(map[string]config.V2GenerationChannelSettings{
		provider: {
			ProviderRef: provider, BaseURL: server.URL, Model: "http-image-v1",
			APIKeyEnv: envName, UnitPriceUnits: 1200, TimeoutSeconds: 2,
		},
	})
	g.updateAlbum("rw3-"+provider+"-album", genAlbumBody(true, true, 5, 5, 100000, provider, true))
	return g, stats, server
}

func rework3AssertOccupancy(t *testing.T, g *genTestCtx, count int, units int64) {
	t.Helper()
	gotCount, gotUnits := rework2DayOccupancy(t, g, "2026-12-17")
	if gotCount != count || gotUnits != units {
		t.Fatalf("day occupancy = %d/%d, want %d/%d", gotCount, gotUnits, count, units)
	}
}

func rework3AssertR04(t *testing.T, g *genTestCtx, count, units int) {
	t.Helper()
	usage := r04Usage(t, g)
	if usage["generation_count"] != float64(count) || usage["estimated_units"] != float64(units) {
		t.Fatalf("R04 usage = %v, want count=%d units=%d", usage, count, units)
	}
}

// 01 · An identity conflict echoed inside the trusted error object is never
// ignored just because the top-level object is silent or agrees.
func TestReviewRework3ErrorKey(t *testing.T) {
	type keyCase struct {
		name         string
		respond      func(key, mediaURL string, img []byte) (int, map[string]any)
		wantState    string
		wantReason   string
		wantReleased bool
		wantVersion  bool
		wantAssets   int
		wantCount    int
		wantUnits    int64
	}
	b64 := func(img []byte) string { return base64.StdEncoding.EncodeToString(img) }
	cases := []keyCase{
		{
			name: "error dispatch_key 400 is uncertain",
			respond: func(key, mediaURL string, img []byte) (int, map[string]any) {
				return 400, map[string]any{"charged": false, "error": map[string]any{"dispatch_key": "wrong"}}
			},
			wantState: "failed_uncertain", wantReason: "dispatch_key_mismatch",
			wantAssets: 0, wantCount: 1, wantUnits: 1200,
		},
		{
			name: "error idempotency_key 400 is uncertain",
			respond: func(key, mediaURL string, img []byte) (int, map[string]any) {
				return 400, map[string]any{"charged": false, "error": map[string]any{"idempotency_key": "wrong"}}
			},
			wantState: "failed_uncertain", wantReason: "dispatch_key_mismatch",
			wantAssets: 0, wantCount: 1, wantUnits: 1200,
		},
		{
			name: "top correct error conflict with media 200 is uncertain and never downloads",
			respond: func(key, mediaURL string, img []byte) (int, map[string]any) {
				return 200, map[string]any{
					"dispatch_key": key,
					"error":        map[string]any{"dispatch_key": "wrong"},
					"data":         []any{map[string]any{"url": mediaURL}},
				}
			},
			wantState: "failed_uncertain", wantReason: "dispatch_key_mismatch",
			wantAssets: 0, wantCount: 1, wantUnits: 1200,
		},
		{
			name: "top conflict error correct with media 200 is uncertain and never downloads",
			respond: func(key, mediaURL string, img []byte) (int, map[string]any) {
				return 200, map[string]any{
					"dispatch_key": "wrong", "idempotency_key": "wrong",
					"error": map[string]any{"dispatch_key": key, "idempotency_key": key},
					"data":  []any{map[string]any{"url": mediaURL}},
				}
			},
			wantState: "failed_uncertain", wantReason: "dispatch_key_mismatch",
			wantAssets: 0, wantCount: 1, wantUnits: 1200,
		},
		{
			name: "nested data error conflict 400 is uncertain",
			respond: func(key, mediaURL string, img []byte) (int, map[string]any) {
				return 400, map[string]any{
					"charged": false,
					"data":    map[string]any{"error": map[string]any{"dispatch_key": "wrong"}},
				}
			},
			wantState: "failed_uncertain", wantReason: "dispatch_key_mismatch",
			wantAssets: 0, wantCount: 1, wantUnits: 1200,
		},
		{
			name: "top correct error conflict with inline png 200 is uncertain and never publishes",
			respond: func(key, mediaURL string, img []byte) (int, map[string]any) {
				return 200, map[string]any{
					"dispatch_key": key,
					"error":        map[string]any{"dispatch_key": "wrong", "id": "provider_error"},
					"data":         []any{map[string]any{"b64_json": b64(img)}},
				}
			},
			wantState: "failed_uncertain", wantReason: "dispatch_key_mismatch",
			wantAssets: 0, wantCount: 1, wantUnits: 1200,
		},
		{
			name: "correct echo and error matching key still refunds explicit not_consumed once",
			respond: func(key, mediaURL string, img []byte) (int, map[string]any) {
				return 400, map[string]any{
					"charged":      false,
					"dispatch_key": key,
					"error":        map[string]any{"dispatch_key": key, "code": "bad_request"},
				}
			},
			wantState: "failed_refundable", wantReason: "provider_not_consumed",
			wantReleased: true, wantAssets: 0, wantCount: 0, wantUnits: 0,
		},
		{
			name: "no echo explicit not_consumed still refunds once",
			respond: func(key, mediaURL string, img []byte) (int, map[string]any) {
				return 400, map[string]any{
					"charged": false,
					"error":   map[string]any{"message": "bad request"},
				}
			},
			wantState: "failed_refundable", wantReason: "provider_not_consumed",
			wantReleased: true, wantAssets: 0, wantCount: 0, wantUnits: 0,
		},
		{
			name: "ordinary error id is not treated as a dispatch key",
			respond: func(key, mediaURL string, img []byte) (int, map[string]any) {
				return 400, map[string]any{
					"charged": false,
					"error":   map[string]any{"id": "invalid_prompt", "dispatch_key": key},
				}
			},
			wantState: "failed_refundable", wantReason: "provider_not_consumed",
			wantReleased: true, wantAssets: 0, wantCount: 0, wantUnits: 0,
		},
		{
			name: "correct echo with matching error key and PNG completes normally",
			respond: func(key, mediaURL string, img []byte) (int, map[string]any) {
				return 200, map[string]any{
					"dispatch_key": key,
					"error":        map[string]any{"dispatch_key": key, "id": "informational"},
					"data":         []any{map[string]any{"b64_json": b64(img)}},
				}
			},
			wantState: "completed", wantReason: "", wantVersion: true,
			wantAssets: 1, wantCount: 1, wantUnits: 1200,
		},
	}
	for i, tc := range cases {
		i, tc := i, tc
		t.Run(tc.name, func(t *testing.T) {
			g, stats, _ := rework3SetupHTTP(t, "http03", func(server *httptest.Server, w http.ResponseWriter, key string, img []byte) {
				status, body := tc.respond(key, server.URL+"/media", img)
				rework3WriteJSON(w, status, body)
			}, nil)
			resp, out := g.request(fmt.Sprintf("rw3-key-%d", i), tokHost, genReqBody("kitchen", "dress01", "", "错误对象关联"))
			taskID := gen202(t, resp, out)["task_id"].(string)
			g.tick()
			creates, polls, downloads := stats.snapshot()
			if creates != 1 || polls != 0 || downloads != 0 {
				t.Fatalf("counters create/poll/download = %d/%d/%d, want 1/0/0", creates, polls, downloads)
			}
			row := g.genRow(taskID)
			if row.State != tc.wantState || row.Reason.String != tc.wantReason {
				t.Fatalf("state=%s reason=%s, want %s/%s", row.State, row.Reason.String, tc.wantState, tc.wantReason)
			}
			if !row.DispatchKey.Valid || row.DispatchKey.String != "gdk_"+taskID {
				t.Fatalf("dispatch key changed: %v", row.DispatchKey)
			}
			if row.OutputVersionID.Valid != tc.wantVersion {
				t.Fatalf("version = %v, want present=%v", row.OutputVersionID, tc.wantVersion)
			}
			if row.QuotaReleasedMs.Valid != tc.wantReleased {
				t.Fatalf("quota released = %v, want %v", row.QuotaReleasedMs, tc.wantReleased)
			}
			if tc.wantState == "failed_uncertain" && !row.RemoteJobID.Valid {
				// no remote job was accepted; evidence remains only the original key
			} else if tc.wantState == "failed_uncertain" && row.RemoteJobID.Valid {
				t.Fatalf("conflict invented remote job id: %v", row.RemoteJobID)
			}
			if got := g.genAssetCountBySource(t, "generation:"+taskID); got != tc.wantAssets {
				t.Fatalf("generated assets = %d, want %d", got, tc.wantAssets)
			}
			rework3AssertOccupancy(t, g, tc.wantCount, tc.wantUnits)
			rework3AssertR04(t, g, tc.wantCount, int(tc.wantUnits))
			item := g.taskItem(taskID)
			if item["state"] != tc.wantState {
				t.Fatalf("R15 state = %v, want %s", item["state"], tc.wantState)
			}
			if tc.wantVersion {
				if item["version_id"] != row.OutputVersionID.String {
					t.Fatalf("R15 version = %v, want %s", item["version_id"], row.OutputVersionID.String)
				}
			} else if _, has := item["version_id"]; has {
				t.Fatalf("R15 exposed version on non-completed task: %v", item)
			}
			releasedBefore := row.QuotaReleasedMs
			stateBefore := row.State
			deadlineBefore := row.CheckDeadlineMs
			g.clock.Add(60_000)
			g.tick()
			creates2, polls2, downloads2 := stats.snapshot()
			if creates2 != 1 || polls2 != 0 || downloads2 != 0 {
				t.Fatalf("repeat counters create/poll/download = %d/%d/%d, want 1/0/0", creates2, polls2, downloads2)
			}
			after := g.genRow(taskID)
			if after.State != stateBefore {
				t.Fatalf("repeat tick changed state %s -> %s", stateBefore, after.State)
			}
			if after.QuotaReleasedMs.Valid != releasedBefore.Valid ||
				(releasedBefore.Valid && after.QuotaReleasedMs.Int64 != releasedBefore.Int64) {
				t.Fatalf("repeat tick changed release: %v -> %v", releasedBefore, after.QuotaReleasedMs)
			}
			if after.CheckDeadlineMs != deadlineBefore {
				t.Fatalf("repeat tick changed check deadline: %v -> %v", deadlineBefore, after.CheckDeadlineMs)
			}
			if got := g.genAssetCountBySource(t, "generation:"+taskID); got != tc.wantAssets {
				t.Fatalf("repeat assets = %d, want %d", got, tc.wantAssets)
			}
		})
	}
}

// 01 · A poll response whose trusted error object echoes another job id or
// task id is conflicting evidence: preserve the original job/key and bounded
// retry state, then stop at the persisted deadline without refunding.
func TestReviewRework3ErrorJob(t *testing.T) {
	runConflict := func(t *testing.T, name string, pollResponse func(jobID, key, mediaURL string) (int, map[string]any)) {
		t.Helper()
		g, stats, _ := rework3SetupHTTP(t, "http04",
			func(server *httptest.Server, w http.ResponseWriter, key string, img []byte) {
				rework3WriteJSON(w, http.StatusAccepted, map[string]any{"job_id": "j1", "status": "running"})
			},
			func(server *httptest.Server, w http.ResponseWriter, jobID, key string, img []byte) {
				if jobID != "j1" {
					t.Errorf("poll used job id %q, want j1", jobID)
				}
				if !strings.HasPrefix(key, "gdk_") {
					t.Errorf("poll used dispatch key %q", key)
				}
				status, body := pollResponse(jobID, key, server.URL+"/media")
				rework3WriteJSON(w, status, body)
			})
		resp, out := g.request("rw3-error-job-"+name, tokHost, genReqBody("kitchen", "dress01", "", "查单错误对象"))
		taskID := gen202(t, resp, out)["task_id"].(string)
		g.tick()
		row := g.genRow(taskID)
		if row.State != "remote_running" || row.RemoteJobID.String != "j1" {
			t.Fatalf("initial submit state=%s job=%v", row.State, row.RemoteJobID)
		}
		origKey := row.DispatchKey.String
		origDeadline := row.CheckDeadlineMs.Int64
		if origKey != "gdk_"+taskID || !row.CheckDeadlineMs.Valid {
			t.Fatalf("initial evidence key=%q deadline=%v", origKey, row.CheckDeadlineMs)
		}
		g.clock.Add(1000) // first bounded poll becomes due
		g.tick()
		creates, polls, downloads := stats.snapshot()
		if creates != 1 || polls != 1 || downloads != 0 {
			t.Fatalf("first conflict counters create/poll/download = %d/%d/%d, want 1/1/0", creates, polls, downloads)
		}
		row = g.genRow(taskID)
		if row.State != "remote_running" || row.RemoteJobID.String != "j1" || row.DispatchKey.String != origKey {
			t.Fatalf("conflict changed state/job/key: state=%s job=%v key=%v", row.State, row.RemoteJobID, row.DispatchKey)
		}
		if row.OutputVersionID.Valid || row.QuotaReleasedMs.Valid {
			t.Fatalf("conflict published or refunded: version=%v released=%v", row.OutputVersionID, row.QuotaReleasedMs)
		}
		if !row.NextCheckMs.Valid || row.NextCheckMs.Int64 <= g.clock.Load() || row.NextCheckMs.Int64 > origDeadline {
			t.Fatalf("conflict backoff next=%v now=%d deadline=%d", row.NextCheckMs, g.clock.Load(), origDeadline)
		}
		if row.CheckDeadlineMs.Int64 != origDeadline {
			t.Fatalf("conflict changed deadline %d -> %d", origDeadline, row.CheckDeadlineMs.Int64)
		}
		if got := g.genAssetCountBySource(t, "generation:"+taskID); got != 0 {
			t.Fatalf("conflict assets=%d", got)
		}
		rework3AssertOccupancy(t, g, 1, 1200)
		rework3AssertR04(t, g, 1, 1200)
		if item := g.taskItem(taskID); item["state"] != "remote_running" {
			t.Fatalf("R15 state after conflict = %v", item["state"])
		}
		// Same clock: backoff prevents an immediate extra poll.
		g.tick()
		if _, polls2, _ := stats.snapshot(); polls2 != 1 {
			t.Fatalf("backoff allowed immediate poll: %d", polls2)
		}
		// Advance past the persisted deadline: bounded polling stops and the task
		// becomes uncertain without another outbound poll or refund.
		g.clock.Store(origDeadline + 1)
		g.tick()
		if creates2, polls2, downloads2 := stats.snapshot(); creates2 != 1 || polls2 != 1 || downloads2 != 0 {
			t.Fatalf("deadline counters create/poll/download = %d/%d/%d, want 1/1/0", creates2, polls2, downloads2)
		}
		exhausted := g.genRow(taskID)
		if exhausted.State != "failed_uncertain" || exhausted.Reason.String != "check_deadline_exhausted" {
			t.Fatalf("deadline state=%s reason=%s", exhausted.State, exhausted.Reason.String)
		}
		if exhausted.RemoteJobID.String != "j1" || exhausted.DispatchKey.String != origKey ||
			exhausted.CheckDeadlineMs.Int64 != origDeadline || exhausted.QuotaReleasedMs.Valid ||
			exhausted.OutputVersionID.Valid {
			t.Fatalf("deadline changed evidence: job=%v key=%v deadline=%v released=%v version=%v",
				exhausted.RemoteJobID, exhausted.DispatchKey, exhausted.CheckDeadlineMs, exhausted.QuotaReleasedMs, exhausted.OutputVersionID)
		}
		rework3AssertOccupancy(t, g, 1, 1200)
		rework3AssertR04(t, g, 1, 1200)
		if item := g.taskItem(taskID); item["state"] != "failed_uncertain" || item["reason"] != "check_deadline_exhausted" {
			t.Fatalf("R15 after deadline = %v", item)
		}
		for i := 0; i < 2; i++ {
			g.clock.Add(60_000)
			g.tick()
		}
		g.restartFakeClock()
		g.clock.Add(60_000)
		g.tick()
		if creates3, polls3, downloads3 := stats.snapshot(); creates3 != 1 || polls3 != 1 || downloads3 != 0 {
			t.Fatalf("post-deadline counters create/poll/download = %d/%d/%d, want 1/1/0", creates3, polls3, downloads3)
		}
		if after := g.genRow(taskID); after.State != "failed_uncertain" || after.OutputVersionID.Valid || after.QuotaReleasedMs.Valid {
			t.Fatalf("post-deadline auto recovery changed task: %s version=%v released=%v", after.State, after.OutputVersionID, after.QuotaReleasedMs)
		}
		rework3AssertOccupancy(t, g, 1, 1200)
	}

	// Exact reproduction: 400 with charged=false and error.job_id=j2.
	runConflict(t, "error-job", func(jobID, key, mediaURL string) (int, map[string]any) {
		return 400, map[string]any{"charged": false, "error": map[string]any{"job_id": "j2"}}
	})

	for _, tc := range []struct {
		name     string
		response func(jobID, key, mediaURL string) (int, map[string]any)
	}{
		{
			"error task_id", func(jobID, key, mediaURL string) (int, map[string]any) {
				return 400, map[string]any{"charged": false, "error": map[string]any{"task_id": "j2"}}
			},
		},
		{
			"top correct error job conflict", func(jobID, key, mediaURL string) (int, map[string]any) {
				return 400, map[string]any{"job_id": jobID, "charged": false, "error": map[string]any{"job_id": "j2"}}
			},
		},
		{
			"top conflict error correct", func(jobID, key, mediaURL string) (int, map[string]any) {
				return 400, map[string]any{"job_id": "j2", "charged": false, "error": map[string]any{"job_id": jobID}}
			},
		},
		{
			"nested data error task conflict", func(jobID, key, mediaURL string) (int, map[string]any) {
				return 400, map[string]any{"charged": false, "data": map[string]any{"error": map[string]any{"task_id": "j2"}}}
			},
		},
		{
			"error dispatch_key conflict", func(jobID, key, mediaURL string) (int, map[string]any) {
				return 400, map[string]any{"charged": false, "error": map[string]any{"dispatch_key": "wrong"}}
			},
		},
		{
			"2xx valid media with error task conflict never downloads", func(jobID, key, mediaURL string) (int, map[string]any) {
				return 200, map[string]any{
					"job_id": jobID, "status": "succeeded",
					"data":  []any{map[string]any{"url": mediaURL}},
					"error": map[string]any{"task_id": "j2"},
				}
			},
		},
		{
			"2xx running with top conflict and error correct", func(jobID, key, mediaURL string) (int, map[string]any) {
				return 200, map[string]any{"job_id": "j2", "status": "running", "error": map[string]any{"job_id": jobID}}
			},
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			runConflict(t, strings.ReplaceAll(tc.name, " ", "-"), tc.response)
		})
	}

	// Positive controls: ordinary error ids are not job ids, correct/no echo
	// explicit not_consumed still refunds once, and a valid correct poll completes.
	runPositive := func(t *testing.T, name string, pollResponse func(jobID, key, mediaURL string, img []byte) (int, map[string]any)) (*genTestCtx, string, *rework3HTTPStats) {
		t.Helper()
		g, stats, _ := rework3SetupHTTP(t, "http05",
			func(server *httptest.Server, w http.ResponseWriter, key string, img []byte) {
				rework3WriteJSON(w, http.StatusAccepted, map[string]any{"job_id": "j1", "status": "running"})
			},
			func(server *httptest.Server, w http.ResponseWriter, jobID, key string, img []byte) {
				status, body := pollResponse(jobID, key, server.URL+"/media", img)
				rework3WriteJSON(w, status, body)
			})
		resp, out := g.request("rw3-job-pos-"+name, tokHost, genReqBody("kitchen", "dress01", "", "查单正常对照"))
		taskID := gen202(t, resp, out)["task_id"].(string)
		g.tick()
		row := g.genRow(taskID)
		if row.State != "remote_running" || row.RemoteJobID.String != "j1" {
			t.Fatalf("positive setup state=%s job=%v", row.State, row.RemoteJobID)
		}
		g.clock.Add(1000)
		g.tick()
		return g, taskID, stats
	}

	for _, tc := range []struct {
		name       string
		response   func(jobID, key, mediaURL string, img []byte) (int, map[string]any)
		wantState  string
		wantReason string
		wantRefund bool
	}{
		{
			name: "error id ordinary code is not a job id",
			response: func(jobID, key, mediaURL string, img []byte) (int, map[string]any) {
				return 400, map[string]any{"charged": false, "error": map[string]any{"id": "j2"}}
			},
			wantState: "failed_refundable", wantReason: "provider_not_consumed", wantRefund: true,
		},
		{
			name: "correct echo not_consumed refunds once",
			response: func(jobID, key, mediaURL string, img []byte) (int, map[string]any) {
				return 400, map[string]any{"job_id": jobID, "charged": false, "error": map[string]any{"job_id": jobID, "id": "rate_limit"}}
			},
			wantState: "failed_refundable", wantReason: "provider_not_consumed", wantRefund: true,
		},
		{
			name: "no echo not_consumed refunds once",
			response: func(jobID, key, mediaURL string, img []byte) (int, map[string]any) {
				return 400, map[string]any{"charged": false, "error": map[string]any{"message": "bad"}}
			},
			wantState: "failed_refundable", wantReason: "provider_not_consumed", wantRefund: true,
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			g, taskID, stats := runPositive(t, strings.ReplaceAll(tc.name, " ", "-"), tc.response)
			creates, polls, downloads := stats.snapshot()
			if creates != 1 || polls != 1 || downloads != 0 {
				t.Fatalf("refund counters = %d/%d/%d, want 1/1/0", creates, polls, downloads)
			}
			row := g.genRow(taskID)
			if row.State != tc.wantState || row.Reason.String != tc.wantReason || row.QuotaReleasedMs.Valid != tc.wantRefund {
				t.Fatalf("refund state=%s reason=%s released=%v", row.State, row.Reason.String, row.QuotaReleasedMs)
			}
			if row.OutputVersionID.Valid || row.RemoteJobID.String != "j1" {
				t.Fatalf("refund changed evidence version=%v job=%v", row.OutputVersionID, row.RemoteJobID)
			}
			if got := g.genAssetCountBySource(t, "generation:"+taskID); got != 0 {
				t.Fatalf("refund assets=%d", got)
			}
			rework3AssertOccupancy(t, g, 0, 0)
			released := row.QuotaReleasedMs.Int64
			g.tick()
			after := g.genRow(taskID)
			if after.State != tc.wantState || !after.QuotaReleasedMs.Valid || after.QuotaReleasedMs.Int64 != released {
				t.Fatalf("refund not once: %v", after)
			}
			if c, p, d := stats.snapshot(); c != 1 || p != 1 || d != 0 {
				t.Fatalf("refund repeat counters = %d/%d/%d", c, p, d)
			}
		})
	}

	t.Run("correct poll with PNG completes once", func(t *testing.T) {
		g, taskID, stats := runPositive(t, "complete", func(jobID, key, mediaURL string, img []byte) (int, map[string]any) {
			return 200, map[string]any{
				"job_id": jobID, "status": "succeeded",
				"error": map[string]any{"job_id": jobID, "id": "ok"},
				"data":  []any{map[string]any{"b64_json": base64.StdEncoding.EncodeToString(img)}},
			}
		})
		creates, polls, downloads := stats.snapshot()
		if creates != 1 || polls != 1 || downloads != 0 {
			t.Fatalf("complete counters = %d/%d/%d, want 1/1/0", creates, polls, downloads)
		}
		row := g.genRow(taskID)
		if row.State != "completed" || !row.OutputVersionID.Valid || row.QuotaReleasedMs.Valid {
			t.Fatalf("complete state=%s version=%v released=%v", row.State, row.OutputVersionID, row.QuotaReleasedMs)
		}
		if got := g.genAssetCountBySource(t, "generation:"+taskID); got != 1 {
			t.Fatalf("complete assets=%d", got)
		}
		rework3AssertOccupancy(t, g, 1, 1200)
		rework3AssertR04(t, g, 1, 1200)
		item := g.taskItem(taskID)
		if item["state"] != "completed" || item["version_id"] != row.OutputVersionID.String {
			t.Fatalf("R15 complete = %v", item)
		}
		g.tick()
		if after := g.genRow(taskID); after.State != "completed" || after.OutputVersionID.String != row.OutputVersionID.String {
			t.Fatalf("repeat tick changed completed task: %v", after)
		}
	})
}

// rework3Candidate describes one fake uncertain local-output candidate inserted
// directly into the isolated temporary database.
type rework3Candidate struct {
	TaskID     string
	OutputRef  string
	OutputSha  string
	UpdatedMs  int64
	QuotaDay   string
	RemoteJob  string
	Dispatch   string
	CheckUntil int64
}

func rework3InsertCandidate(
	t *testing.T, g *genTestCtx, taskID string, updatedMs int64, quotaDay, outputRef, outputSha string, checkDeadline int64,
) rework3Candidate {
	t.Helper()
	c := rework3Candidate{
		TaskID: taskID, OutputRef: outputRef, OutputSha: outputSha, UpdatedMs: updatedMs,
		QuotaDay: quotaDay, RemoteJob: "rw3-job-" + taskID, Dispatch: "rw3-key-" + taskID, CheckUntil: checkDeadline,
	}
	if _, err := g.e.srv.v2.store.DB().Exec(`INSERT INTO generations
		(task_id, owner_id, character_id, album_id, gap_digest, trigger_kind, state,
		 consent_snapshot_json, provider_ref, model, dispatch_key, remote_job_id, output_version_id,
		 estimate_units, quota_day, quota_timezone, dispatched_ms, block_released_ms, quota_released_ms,
		 reason, created_ms, updated_ms, revision, request_json, reference_versions_json,
		 lease_id, lease_worker, lease_expires_ms, output_ref, output_sha256,
		 check_deadline_ms, next_check_ms, poll_attempts)
		VALUES (?, ?, ?, ?, ?, 'agent', 'failed_uncertain',
		 NULL, 'mock1', 'mock-image-v1', ?, ?, NULL,
		 1200, ?, 'Asia/Shanghai', ?, NULL, NULL,
		 'check_deadline_exhausted', ?, ?, 1, NULL, NULL,
		 NULL, NULL, NULL, ?, ?,
		 ?, NULL, 0)`,
		taskID, spaceA, g.cid, g.albumID, "rw3-gap-"+taskID,
		c.Dispatch, c.RemoteJob, quotaDay, updatedMs-1000,
		updatedMs-2000, updatedMs, outputRef, outputSha, checkDeadline); err != nil {
		t.Fatalf("insert fake uncertain candidate %s: %v", taskID, err)
	}
	return c
}

func rework3StageCandidateFile(t *testing.T, g *genTestCtx, c rework3Candidate, img []byte) {
	t.Helper()
	abs, err := g.e.srv.v2.stagingAbsPath(c.OutputRef)
	if err != nil {
		t.Fatalf("staging path for %s: %v", c.TaskID, err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", c.TaskID, err)
	}
	if err := os.WriteFile(abs, img, 0o644); err != nil {
		t.Fatalf("write staged original %s: %v", c.TaskID, err)
	}
}

// 02 · The exact queue-tail reproduction: 50 earlier unrecoverable candidates
// must not permanently occupy the only recovery batch.
func TestReviewRework3QueueTail(t *testing.T) {
	img := makePNGFor(t, 16, 16, 91, 92, 93)
	fakeImg := makePNGFor(t, 16, 16, 94, 95, 96)
	g, taskID := rework2StageLateUncertain(t, "队尾恢复", img, "rw3_fail_assets_tail")
	row := g.genRow(taskID)
	origDay := row.QuotaDay
	origUpdated := row.UpdatedMs
	origKey := row.DispatchKey.String
	origDeadline := row.CheckDeadlineMs.Int64
	origRelease := row.QuotaReleasedMs
	usageBefore := r04Usage(t, g)
	if usageBefore["generation_count"] != float64(1) || usageBefore["estimated_units"] != float64(1200) {
		t.Fatalf("usage before recovery = %v", usageBefore)
	}
	if _, err := g.e.srv.v2.store.DB().Exec(`DROP TRIGGER rw3_fail_assets_tail`); err != nil {
		t.Fatal(err)
	}
	bad := make([]rework3Candidate, 0, 50)
	badSha := sha256HexBytes(fakeImg)
	for i := 0; i < 50; i++ {
		badTask := fmt.Sprintf("rw3-bad-%03d", i)
		ref := "v2/generation-staging/" + badTask + "/" + badSha + ".png"
		bad = append(bad, rework3InsertCandidate(t, g, badTask, origUpdated-1, "2026-12-16", ref, badSha, origDeadline))
	}
	// Simulate a same-database service restart; recovery must progress across
	// ticks without manual closure of any bad row.
	g.restartFakeClock()
	for i := 0; i < 6; i++ {
		g.clock.Add(60_000)
		g.tick()
	}
	done := g.genRow(taskID)
	if done.State != "completed" || !done.OutputVersionID.Valid {
		t.Fatalf("queue tail recovery state=%s reason=%s version=%v (after 6 ticks)", done.State, done.Reason.String, done.OutputVersionID)
	}
	if done.CheckDeadlineMs.Int64 != origDeadline || done.DispatchKey.String != origKey || done.QuotaReleasedMs != origRelease {
		t.Fatalf("recovery changed evidence deadline=%d/%d key=%s/%s release=%v/%v",
			origDeadline, done.CheckDeadlineMs.Int64, origKey, done.DispatchKey.String, origRelease, done.QuotaReleasedMs)
	}
	if g.mock.submits() != 1 || g.mock.pollCallsForTest() != 1 {
		t.Fatalf("recovery counters create/poll = %d/%d, want 1/1", g.mock.submits(), g.mock.pollCallsForTest())
	}
	if got := g.genAssetCountBySource(t, "generation:"+taskID); got != 1 {
		t.Fatalf("recovered assets = %d, want 1", got)
	}
	versionID := done.OutputVersionID.String
	if got := g.genAssetCountBySource(t, "generation:"+taskID); got != 1 {
		t.Fatalf("recovered version count = %d, want 1", got)
	}
	if count, units := rework2DayOccupancy(t, g, origDay); count != 1 || units != 1200 {
		t.Fatalf("original day occupancy = %d/%d, want 1/1200", count, units)
	}
	rework3AssertR04(t, g, 1, 1200)
	usageAfter := r04Usage(t, g)
	if usageAfter["generation_count"] != usageBefore["generation_count"] || usageAfter["estimated_units"] != usageBefore["estimated_units"] {
		t.Fatalf("R04 changed during recovery: before=%v after=%v", usageBefore, usageAfter)
	}
	asset, err := g.e.srv.v2.store.GetAssetInAlbum(spaceA, g.albumID, versionID)
	if err != nil || asset.Sha256 != sha256HexBytes(img) || asset.SourceRef != "generation:"+taskID {
		t.Fatalf("recovered asset = %+v err=%v", asset, err)
	}
	sr, so := g.e.do("POST", "/v2/albums/"+g.albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"keywords": []string{"队尾恢复"}},
	})
	if sr.StatusCode != 200 {
		t.Fatalf("R09 search = %d %v", sr.StatusCode, so)
	}
	sraw, _ := json.Marshal(so)
	if !strings.Contains(string(sraw), versionID) {
		t.Fatalf("R09 did not return recovered version %s: %s", versionID, sraw)
	}
	st, ctype, media, _ := g.e.previewMedia(g.albumID, versionID, tokOwnerA)
	if st != 200 || !strings.HasPrefix(ctype, "image/png") || sha256HexBytes(media) != sha256HexBytes(img) {
		t.Fatalf("R17 preview status=%d type=%s len=%d", st, ctype, len(media))
	}
	if item := g.taskItem(taskID); item["state"] != "completed" || item["version_id"] != versionID {
		t.Fatalf("R15 recovered task = %v", item)
	}
	// Bad rows retain their exact evidence and never trigger automatic polls.
	for _, idx := range []int{0, 25, 49} {
		rowBad := g.genRow(bad[idx].TaskID)
		if rowBad.State != "failed_uncertain" || rowBad.Reason.String != "check_deadline_exhausted" ||
			rowBad.UpdatedMs != bad[idx].UpdatedMs || rowBad.OutputRef.String != bad[idx].OutputRef ||
			rowBad.OutputSha256.String != bad[idx].OutputSha || rowBad.OutputVersionID.Valid || rowBad.QuotaReleasedMs.Valid {
			t.Fatalf("bad row %s changed: state=%s reason=%s updated=%d ref=%v sha=%v version=%v released=%v",
				bad[idx].TaskID, rowBad.State, rowBad.Reason.String, rowBad.UpdatedMs, rowBad.OutputRef,
				rowBad.OutputSha256, rowBad.OutputVersionID, rowBad.QuotaReleasedMs)
		}
		if got := g.genAssetCountBySource(t, "generation:"+bad[idx].TaskID); got != 0 {
			t.Fatalf("bad row %s published assets=%d", bad[idx].TaskID, got)
		}
	}
	if g.mock.pollCallsForTest() != 1 || g.mock.submits() != 1 {
		t.Fatalf("recovery period counters create/poll = %d/%d, want 1/1", g.mock.submits(), g.mock.pollCallsForTest())
	}
	// Repeated ticks and another restart never duplicate the recovered version.
	g.tick()
	g.restartFakeClock()
	g.clock.Add(60_000)
	g.tick()
	again := g.genRow(taskID)
	if again.State != "completed" || again.OutputVersionID.String != versionID ||
		g.genAssetCountBySource(t, "generation:"+taskID) != 1 {
		t.Fatalf("repeat recovery changed version/state: state=%s version=%v assets=%d",
			again.State, again.OutputVersionID, g.genAssetCountBySource(t, "generation:"+taskID))
	}
	// A previously missing bad original becomes recoverable after it is supplied:
	// bounded wrap-around reaches it without manual closure or unbounded scans.
	fixed := bad[0]
	rework3StageCandidateFile(t, g, fixed, fakeImg)
	fixedRow := g.genRow(fixed.TaskID)
	for i := 0; i < 3; i++ {
		g.clock.Add(60_000)
		g.tick()
		fixedRow = g.genRow(fixed.TaskID)
		if fixedRow.State == "completed" {
			break
		}
	}
	if fixedRow.State != "completed" || !fixedRow.OutputVersionID.Valid {
		t.Fatalf("repaired bad candidate did not recover: state=%s reason=%s version=%v",
			fixedRow.State, fixedRow.Reason.String, fixedRow.OutputVersionID)
	}
	if got := g.genAssetCountBySource(t, "generation:"+fixed.TaskID); got != 1 {
		t.Fatalf("repaired candidate assets=%d, want 1", got)
	}
	if got := g.genAssetCountBySource(t, "generation:"+taskID); got != 1 {
		t.Fatalf("original recovered assets changed to %d", got)
	}
	if g.mock.pollCallsForTest() != 1 || g.mock.submits() != 1 {
		t.Fatalf("repaired recovery used remote channel: create/poll=%d/%d", g.mock.submits(), g.mock.pollCallsForTest())
	}
}

// 02 · Bounded recovery paging across more than two batches, equal timestamps,
// digest mismatch, wrap-around, later file repair, normal queue progress and
// manual closure protection.
func TestReviewRework3RecoveryPaging(t *testing.T) {
	img := makePNGFor(t, 16, 16, 101, 102, 103)
	otherImg := makePNGFor(t, 16, 16, 104, 105, 106)
	normalImg := makePNGFor(t, 16, 16, 107, 108, 109)
	g := setupGenCtx(t, genTestStartMs)
	g.addDefaultRefs()
	g.mock.setSubmit(genSubmitSyncPNG(normalImg))

	quotaDay := "2026-12-16"
	updated := int64(genTestStartMs - 2*60*60*1000)
	deadline := updated - 1000
	imgSha := sha256HexBytes(img)
	otherSha := sha256HexBytes(otherImg)
	candidates := make(map[string]rework3Candidate)
	for i := 0; i < 130; i++ {
		taskID := fmt.Sprintf("rw3-page-%03d", i)
		ref := "v2/generation-staging/" + taskID + "/" + imgSha + ".png"
		candidates[taskID] = rework3InsertCandidate(t, g, taskID, updated, quotaDay, ref, imgSha, deadline)
	}
	// A manually closed early candidate must never be overwritten even though a
	// valid original is already staged for it.
	closed := candidates["rw3-page-005"]
	rework3StageCandidateFile(t, g, closed, img)
	rework2Decision(t, g, closed.TaskID, "rw3-page-close-005", map[string]any{"resolution": "close_consumed"})
	// A late candidate has a complete original; the next one has a digest mismatch.
	target := candidates["rw3-page-120"]
	rework3StageCandidateFile(t, g, target, img)
	mismatch := candidates["rw3-page-121"]
	rework3StageCandidateFile(t, g, mismatch, img)
	if _, err := g.e.srv.v2.store.DB().Exec(`UPDATE generations SET output_sha256 = ? WHERE task_id = ?`, otherSha, mismatch.TaskID); err != nil {
		t.Fatal(err)
	}
	mismatch.OutputSha = otherSha
	// Missing candidate repaired only after a full wrap-around; use distinct
	// bytes so its publication registers its own version/asset.
	missingImg := makePNGFor(t, 16, 16, 110, 111, 112)
	missingSha := sha256HexBytes(missingImg)
	missing := candidates["rw3-page-010"]
	missingRef := "v2/generation-staging/" + missing.TaskID + "/" + missingSha + ".png"
	if _, err := g.e.srv.v2.store.DB().Exec(`UPDATE generations SET output_sha256 = ?, output_ref = ? WHERE task_id = ?`,
		missingSha, missingRef, missing.TaskID); err != nil {
		t.Fatal(err)
	}
	missing.OutputSha, missing.OutputRef = missingSha, missingRef

	// First pass observes page one, then a service restart starts over from the
	// beginning (in-memory cursor) and must still reach the tail in bounded ticks.
	for i := 0; i < 4; i++ {
		g.clock.Add(60_000)
		g.tick()
		if i == 0 {
			g.restartFakeClock()
		}
	}
	done := g.genRow(target.TaskID)
	if done.State != "completed" || !done.OutputVersionID.Valid {
		t.Fatalf("late page candidate state=%s reason=%s version=%v after paged ticks", done.State, done.Reason.String, done.OutputVersionID)
	}
	if got := g.genAssetCountBySource(t, "generation:"+target.TaskID); got != 1 {
		t.Fatalf("late page candidate assets=%d, want 1", got)
	}
	if got := g.genAssetCountBySource(t, "generation:"+closed.TaskID); got != 0 {
		t.Fatalf("manually closed candidate published assets=%d", got)
	}
	closedRow := g.genRow(closed.TaskID)
	if closedRow.State != "failed_consumed" || closedRow.OutputVersionID.Valid || closedRow.QuotaReleasedMs.Valid {
		t.Fatalf("manual close overwritten: state=%s version=%v released=%v",
			closedRow.State, closedRow.OutputVersionID, closedRow.QuotaReleasedMs)
	}
	mismatchRow := g.genRow(mismatch.TaskID)
	if mismatchRow.State != "failed_uncertain" || mismatchRow.OutputVersionID.Valid ||
		g.genAssetCountBySource(t, "generation:"+mismatch.TaskID) != 0 {
		t.Fatalf("digest mismatch candidate completed: state=%s version=%v", mismatchRow.State, mismatchRow.OutputVersionID)
	}
	if mismatchRow.QuotaReleasedMs.Valid {
		t.Fatal("digest mismatch candidate refunded")
	}
	if missingRow := g.genRow(missing.TaskID); missingRow.State != "failed_uncertain" || missingRow.OutputVersionID.Valid {
		t.Fatalf("missing candidate completed before file supplied: %s", missingRow.State)
	}
	badSample := g.genRow("rw3-page-001")
	if badSample.State != "failed_uncertain" || badSample.OutputRef.String != candidates["rw3-page-001"].OutputRef ||
		badSample.OutputSha256.String != candidates["rw3-page-001"].OutputSha || badSample.UpdatedMs != updated {
		t.Fatalf("untouched bad candidate changed: %+v", badSample)
	}
	if g.mock.submits() != 0 || g.mock.pollCallsForTest() != 0 {
		t.Fatalf("recovery used remote channel: create/poll=%d/%d", g.mock.submits(), g.mock.pollCallsForTest())
	}

	// Supply the previously missing original and queue a normal task; the next
	// ticks recover the repaired row and process the normal queued task.
	rework3StageCandidateFile(t, g, missing, missingImg)
	resp, out := g.request("rw3-page-normal", tokHost, genReqBody("kitchen", "dress01", "", "分页恢复正常排队"))
	normalTask := gen202(t, resp, out)["task_id"].(string)
	for i := 0; i < 3; i++ {
		g.clock.Add(60_000)
		g.tick()
	}
	missingRow := g.genRow(missing.TaskID)
	if missingRow.State != "completed" || !missingRow.OutputVersionID.Valid ||
		g.genAssetCountBySource(t, "generation:"+missing.TaskID) != 1 {
		t.Fatalf("repaired missing candidate state=%s reason=%s version=%v assets=%d",
			missingRow.State, missingRow.Reason.String, missingRow.OutputVersionID, g.genAssetCountBySource(t, "generation:"+missing.TaskID))
	}
	normalRow := g.genRow(normalTask)
	if normalRow.State != "completed" || !normalRow.OutputVersionID.Valid ||
		g.genAssetCountBySource(t, "generation:"+normalTask) != 1 {
		t.Fatalf("normal queued task state=%s reason=%s version=%v assets=%d",
			normalRow.State, normalRow.Reason.String, normalRow.OutputVersionID, g.genAssetCountBySource(t, "generation:"+normalTask))
	}
	if g.mock.submits() != 1 {
		t.Fatalf("normal queued submit creates=%d, want 1", g.mock.submits())
	}
	if g.mock.pollCallsForTest() != 0 {
		t.Fatalf("normal queued sync task polled=%d, want 0", g.mock.pollCallsForTest())
	}
	if got := g.genAssetCountBySource(t, "generation:"+target.TaskID); got != 1 {
		t.Fatalf("target version duplicated after wrap: assets=%d", got)
	}
	if after := g.genRow(mismatch.TaskID); after.State != "failed_uncertain" || after.OutputVersionID.Valid {
		t.Fatalf("digest mismatch candidate recovered: %s", after.State)
	}
	if after := g.genRow(closed.TaskID); after.State != "failed_consumed" || after.OutputVersionID.Valid || after.QuotaReleasedMs.Valid {
		t.Fatalf("manual close changed after wrap: %s version=%v released=%v", after.State, after.OutputVersionID, after.QuotaReleasedMs)
	}
}
