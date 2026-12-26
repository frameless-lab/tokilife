package server

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/frameless-lab/tokilife/internal/state"
)

const rework6Tok = "tok-trusted-001"

func rework6Eval(t *testing.T, tsURL string, body map[string]any) (map[string]any, int) {
	t.Helper()
	resp, out := doJSON(t, "POST", tsURL+"/v1/life/evaluate", rework6Tok, body)
	return out, resp.StatusCode
}

// rework6Snapshot captures character state, deliveries/share history and pending delivery,
// excluding request receipts which are the expected idempotency record of each request.
func rework6Snapshot(t *testing.T, srv *CoreServer) string {
	t.Helper()
	out := ""
	err := srv.storage.WithTransaction("dafeyu", "owner-trusted", func(tx *state.Transaction) error {
		raw, err := json.Marshal(map[string]any{
			"state":      tx.State,
			"deliveries": tx.Deliveries,
			"pending":    tx.PendingDeliveryID,
		})
		if err != nil {
			return err
		}
		out = string(raw)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot transaction: %v", err)
	}
	return out
}

func rework6SeedTryOn(t *testing.T, tsURL string) (map[string]any, string) {
	t.Helper()
	prior, status := rework6Eval(t, tsURL, map[string]any{
		"character_id": "dafeyu", "request_id": "r6-seed-tryon",
		"user_text": "试穿一下风衣", "mode": "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
	})
	if status != 200 || prior["should_send_image"] != true || prior["item_id"] != "try_coat" || prior["media_type"] != "image" {
		t.Fatalf("need static try-on preview: %d %+v", status, prior)
	}
	id, _ := prior["delivery_id"].(string)
	if id == "" {
		t.Fatalf("missing prior delivery: %+v", prior)
	}
	resp, confirm := doJSON(t, "POST", tsURL+"/v1/deliveries/"+id+"/confirm", rework6Tok, nil)
	if resp.StatusCode != 200 || confirm["status"] != "CONFIRMED" {
		t.Fatalf("confirm prior preview failed: %d %+v", resp.StatusCode, confirm)
	}
	return prior, id
}

func rework6RecentShares(t *testing.T, tsURL string) string {
	t.Helper()
	resp, body := doJSON(t, "GET", tsURL+"/v1/replenish/status", rework6Tok, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status=%d body=%+v", resp.StatusCode, body)
	}
	raw, err := json.Marshal(body["recent_shares"])
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func rework6AssertNoReplenish(t *testing.T, tsURL string) {
	t.Helper()
	resp, body := doJSON(t, "GET", tsURL+"/v1/replenish/status", rework6Tok, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("replenish status=%d body=%+v", resp.StatusCode, body)
	}
	if tasks, ok := body["recent_tasks"].([]any); ok && len(tasks) != 0 {
		t.Fatalf("must not plan replenishment: %+v", tasks)
	}
}

// BUG-04 sixth rework at the old HTTP layer: pure reason questions about a prior resend
// never reserve, select, count, replenish, prompt or mutate state/share history.
func TestFix01BRework6ServerReasonQuestionNoReserve(t *testing.T) {
	questions := []string{
		"你刚才为什么重发那张试穿照片？",
		"刚才重新发那张试穿照是因为什么？",
		"你刚才为啥重发那张试穿照片？",
	}
	profiles := []struct {
		name string
		body map[string]any
	}{
		{"explicit try_on", map[string]any{"mode": "try_on", "outfit_hint": "风衣", "scene_hint": "mirror"}},
		{"omitted mode", map[string]any{}},
		{"omitted mode with hints", map[string]any{"outfit_hint": "风衣", "scene_hint": "mirror"}},
	}
	for qi, question := range questions {
		for pi, p := range profiles {
			t.Run(question+"/"+p.name, func(t *testing.T) {
				srv, ts, _ := setupTestServer(t)
				rework6SeedTryOn(t, ts.URL)
				before := rework6Snapshot(t, srv)
				beforeShares := rework6RecentShares(t, ts.URL)
				body := map[string]any{
					"character_id": "dafeyu", "request_id": fmt.Sprintf("r6-question-%d-%d", qi, pi),
					"user_text": question, "allow_media": true,
				}
				for k, v := range p.body {
					body[k] = v
				}
				out, status := rework6Eval(t, ts.URL, body)
				if status != 200 || out["should_send_image"] != false || out["reason"] != "no_visual_request" {
					t.Fatalf("reason question must be a non-request: %d %+v", status, out)
				}
				if out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" || out["prompt_context"] != "" || out["resend"] != false {
					t.Fatalf("reason question must not reserve, select, link or prompt: %+v", out)
				}
				if after := rework6Snapshot(t, srv); after != before {
					t.Fatalf("reason question mutated state or deliveries:\nbefore=%s\nafter=%s", before, after)
				}
				if afterShares := rework6RecentShares(t, ts.URL); afterShares != beforeShares {
					t.Fatalf("reason question changed share history:\nbefore=%s\nafter=%s", beforeShares, afterShares)
				}
				rework6AssertNoReplenish(t, ts.URL)
			})
		}
	}
}

// BUG-04 sixth rework: independent resend clauses keep returning the same confirmed
// original, including a resend request following a reason question.
func TestFix01BRework6ServerResendDirective(t *testing.T) {
	cases := []string{
		"请重发刚才那张试穿照片",
		"能重发刚才那张试穿照片吗？",
		"你刚才为什么重发那张试穿照片？现在请重发刚才那张试穿照片",
	}
	for i, text := range cases {
		t.Run(text, func(t *testing.T) {
			_, ts, _ := setupTestServer(t)
			prior, priorID := rework6SeedTryOn(t, ts.URL)
			out, status := rework6Eval(t, ts.URL, map[string]any{
				"character_id": "dafeyu", "request_id": fmt.Sprintf("r6-resend-%d", i),
				"user_text": text, "mode": "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
			})
			if status != 200 || out["should_send_image"] != true || out["resend"] != true {
				t.Fatalf("explicit resend must hit: %d %+v", status, out)
			}
			if out["item_id"] != prior["item_id"] || out["outfit_id"] != prior["outfit_id"] || out["media_type"] != prior["media_type"] {
				t.Fatalf("resend must return same original: prior=%+v resend=%+v", prior, out)
			}
			id, _ := out["delivery_id"].(string)
			if id == "" || id == priorID || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
				t.Fatalf("resend must reserve same media with a new delivery: %+v", out)
			}
			resp, confirm := doJSON(t, "POST", ts.URL+"/v1/deliveries/"+id+"/confirm", rework6Tok, nil)
			if resp.StatusCode != 200 || confirm["status"] != "CONFIRMED" {
				t.Fatalf("confirm resent delivery failed: %d %+v", resp.StatusCode, confirm)
			}
		})
	}
}

// BUG-04 sixth rework: a fresh daily coat request after a reason question only reserves
// matching daily material and never reuses the try-on original path.
func TestFix01BRework6ServerReasonThenDailyRequest(t *testing.T) {
	_, ts, _ := setupTestServer(t)
	rework6SeedTryOn(t, ts.URL)
	out, status := rework6Eval(t, ts.URL, map[string]any{
		"character_id": "dafeyu", "request_id": "r6-reason-then-daily",
		"user_text": "你刚才为什么重发那张试穿照片？现在请发张风衣日常照", "mode": "daily", "allow_media": true,
	})
	if status != 200 || out["should_send_image"] != true || out["resend"] != false || out["mode"] != "daily" {
		t.Fatalf("fresh daily request must select daily photo: %d %+v", status, out)
	}
	if out["outfit_id"] != "coat" || out["media_type"] != "image" {
		t.Fatalf("daily request must reserve matching coat photo: %+v", out)
	}
	item, _ := out["item_id"].(string)
	if item == "" || item == "try_coat" || out["scene_tag"] == "mirror" {
		t.Fatalf("daily request must not reuse try-on original: %+v", out)
	}
	id, _ := out["delivery_id"].(string)
	if id == "" || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
		t.Fatalf("daily request must reserve delivery without prompt: %+v", out)
	}
	resp, confirm := doJSON(t, "POST", ts.URL+"/v1/deliveries/"+id+"/confirm", rework6Tok, nil)
	if resp.StatusCode != 200 || confirm["status"] != "CONFIRMED" {
		t.Fatalf("confirm daily delivery failed: %d %+v", resp.StatusCode, confirm)
	}
}

// BUG-05 sixth rework: when only a static try-on original exists, requesting a try-on GIF
// resend misses without selecting, reserving, linking or mutating anything.
func TestFix01BRework6ServerTryOnGifResendMiss(t *testing.T) {
	profiles := []struct {
		name string
		body map[string]any
	}{
		{"explicit try_on", map[string]any{"mode": "try_on", "outfit_hint": "风衣", "scene_hint": "mirror"}},
		{"omitted mode", map[string]any{"outfit_hint": "风衣", "scene_hint": "mirror"}},
	}
	for pi, p := range profiles {
		t.Run(p.name, func(t *testing.T) {
			srv, ts, _ := setupTestServer(t)
			rework6SeedTryOn(t, ts.URL)
			before := rework6Snapshot(t, srv)
			body := map[string]any{
				"character_id": "dafeyu", "request_id": fmt.Sprintf("r6-gif-resend-%d", pi),
				"user_text": "重发刚才那张试穿动图", "allow_media": true,
			}
			for k, v := range p.body {
				body[k] = v
			}
			out, status := rework6Eval(t, ts.URL, body)
			if status != 200 || out["should_send_image"] != false || out["reason"] != "scene_unavailable" {
				t.Fatalf("try-on gif resend must miss: %d %+v", status, out)
			}
			if out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" || out["prompt_context"] != "" {
				t.Fatalf("try-on gif resend miss must not select, reserve, link or prompt: %+v", out)
			}
			if after := rework6Snapshot(t, srv); after != before {
				t.Fatalf("try-on gif resend miss mutated state or deliveries:\nbefore=%s\nafter=%s", before, after)
			}
			rework6AssertNoReplenish(t, ts.URL)
		})
	}
}