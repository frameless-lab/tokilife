package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func rework7AddSofaGIF(t *testing.T, srv *CoreServer) {
	t.Helper()
	assetsDir := srv.cfg.Characters["dafeyu"].AssetsDir
	gifPath := filepath.Join(assetsDir, "home", "day", "coat", "sofa.gif")
	if err := os.MkdirAll(filepath.Dir(gifPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gifPath, makeGIFFor(t, 2), 0o644); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(assetsDir, "manifest.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	items, _ := doc["items"].([]any)
	items = append(items, map[string]any{
		"id": "sofa_gif", "character_id": "dafeyu", "rel_path": "home/day/coat/sofa.gif",
		"media_type": "gif", "room": "home", "time_slot": "day", "outfit": "coat",
		"outfit_name": "卡其风衣", "scene_tag": "sofa", "activity": "沙发比心",
	})
	doc["items"] = items
	updated, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, updated, 0o644); err != nil {
		t.Fatal(err)
	}
}

func rework7Confirm(t *testing.T, tsURL, deliveryID string) {
	t.Helper()
	resp, confirm := doJSON(t, "POST", tsURL+"/v1/deliveries/"+deliveryID+"/confirm", rework6Tok, nil)
	if resp.StatusCode != 200 || confirm["status"] != "CONFIRMED" {
		t.Fatalf("confirm delivery failed: %d %+v", resp.StatusCode, confirm)
	}
}

// BUG-04 seventh rework at the old HTTP layer: a GIF word in the reason question does not
// block the active resend or fresh daily photo request; standalone positive controls stay.
func TestFix01BRework7ServerRecallGifThenActiveRequest(t *testing.T) {
	t.Run("try-on resend photo after gif reason question", func(t *testing.T) {
		_, ts, _ := setupTestServer(t)
		prior, priorID := rework6SeedTryOn(t, ts.URL)
		resp, out := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", rework6Tok, map[string]any{
			"character_id": "dafeyu", "request_id": "r7-tryon-resend",
			"user_text": "你刚才为什么重发那张试穿动图？现在请重发刚才那张试穿照片",
			"mode":      "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
		})
		if resp.StatusCode != 200 || out["should_send_image"] != true || out["resend"] != true {
			t.Fatalf("active resend must hit: %d %+v", resp.StatusCode, out)
		}
		if out["item_id"] != prior["item_id"] || out["item_id"] != "try_coat" || out["outfit_id"] != "coat" || out["media_type"] != "image" {
			t.Fatalf("resend must return same static try-on original: prior=%+v resend=%+v", prior, out)
		}
		id, _ := out["delivery_id"].(string)
		if id == "" || id == priorID || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
			t.Fatalf("resend must reserve same original with a new delivery: %+v", out)
		}
		rework7Confirm(t, ts.URL, id)
	})

	t.Run("daily coat photo after gif reason question", func(t *testing.T) {
		_, ts, _ := setupTestServer(t)
		prior, priorID := rework6SeedTryOn(t, ts.URL)
		resp, out := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", rework6Tok, map[string]any{
			"character_id": "dafeyu", "request_id": "r7-daily-coat",
			"user_text": "你刚才为什么重发那张试穿动图？现在请发张风衣日常照",
			"mode":      "daily", "allow_media": true,
		})
		if resp.StatusCode != 200 || out["should_send_image"] != true || out["resend"] != false || out["mode"] != "daily" {
			t.Fatalf("fresh daily request must hit: %d %+v", resp.StatusCode, out)
		}
		if out["outfit_id"] != "coat" || out["media_type"] != "image" {
			t.Fatalf("daily request must reserve matching static coat photo: %+v", out)
		}
		item, _ := out["item_id"].(string)
		if item == "" || item == "try_coat" || item == prior["item_id"] || out["scene_tag"] == "mirror" {
			t.Fatalf("daily request must not reuse try-on original: prior=%+v res=%+v", prior, out)
		}
		id, _ := out["delivery_id"].(string)
		if id == "" || id == priorID || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
			t.Fatalf("daily request must reserve a new delivery without prompt: %+v", out)
		}
		rework7Confirm(t, ts.URL, id)
	})

	for i, text := range []string{"请重发刚才那张试穿照片", "能重发刚才那张试穿照片吗？", "现在请重发刚才那张试穿照片"} {
		t.Run("standalone resend/"+text, func(t *testing.T) {
			_, ts, _ := setupTestServer(t)
			prior, priorID := rework6SeedTryOn(t, ts.URL)
			resp, out := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", rework6Tok, map[string]any{
				"character_id": "dafeyu", "request_id": fmt.Sprintf("r7-standalone-resend-%d", i),
				"user_text": text, "mode": "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
			})
			if resp.StatusCode != 200 || out["should_send_image"] != true || out["resend"] != true {
				t.Fatalf("standalone resend must hit: %d %+v", resp.StatusCode, out)
			}
			if out["item_id"] != prior["item_id"] || out["outfit_id"] != prior["outfit_id"] || out["media_type"] != prior["media_type"] || out["media_type"] != "image" {
				t.Fatalf("standalone resend must return same original: prior=%+v resend=%+v", prior, out)
			}
			id, _ := out["delivery_id"].(string)
			if id == "" || id == priorID || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
				t.Fatalf("standalone resend must reserve new delivery: %+v", out)
			}
			rework7Confirm(t, ts.URL, id)
		})
	}

	t.Run("standalone daily coat photo", func(t *testing.T) {
		_, ts, _ := setupTestServer(t)
		rework6SeedTryOn(t, ts.URL)
		resp, out := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", rework6Tok, map[string]any{
			"character_id": "dafeyu", "request_id": "r7-standalone-daily",
			"user_text": "现在请发张风衣日常照", "mode": "daily", "allow_media": true,
		})
		if resp.StatusCode != 200 || out["should_send_image"] != true || out["resend"] != false || out["mode"] != "daily" || out["outfit_id"] != "coat" || out["media_type"] != "image" {
			t.Fatalf("standalone daily coat request must hit: %d %+v", resp.StatusCode, out)
		}
		item, _ := out["item_id"].(string)
		if item == "" || item == "try_coat" {
			t.Fatalf("standalone daily request must select daily material: %+v", out)
		}
	})
}

// BUG-04 seventh rework at the old HTTP layer: pure reason questions mentioning a GIF
// try-on photo stay non-requests across explicit/omitted modes with no side effects.
func TestFix01BRework7ServerReasonQuestionWithGifNoReserve(t *testing.T) {
	questions := []string{
		"你刚才为什么重发那张试穿动图？",
		"你刚才为什么重发那张试穿照片？",
		"刚才干嘛又发那张试穿动图？我只是问问。",
	}
	profiles := []struct {
		name string
		body map[string]any
	}{
		{"explicit try_on", map[string]any{"mode": "try_on", "outfit_hint": "风衣", "scene_hint": "mirror"}},
		{"omitted mode with hints", map[string]any{"outfit_hint": "风衣", "scene_hint": "mirror"}},
		{"omitted mode no hints", map[string]any{}},
		{"daily", map[string]any{"mode": "daily"}},
	}
	for qi, question := range questions {
		for pi, p := range profiles {
			t.Run(question+"/"+p.name, func(t *testing.T) {
				srv, ts, _ := setupTestServer(t)
				rework6SeedTryOn(t, ts.URL)
				before := rework6Snapshot(t, srv)
				beforeShares := rework6RecentShares(t, ts.URL)
				body := map[string]any{
					"character_id": "dafeyu", "request_id": fmt.Sprintf("r7-question-%d-%d", qi, pi),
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

// BUG-04/BUG-05 seventh rework at the old HTTP layer: an explicit GIF request stays strict
// even after a static recall clause, and a matching GIF still hits.
func TestFix01BRework7ServerExplicitGifStillStrict(t *testing.T) {
	t.Run("try-on static original gif resend after static recall misses", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		rework6SeedTryOn(t, ts.URL)
		before := rework6Snapshot(t, srv)
		resp, out := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", rework6Tok, map[string]any{
			"character_id": "dafeyu", "request_id": "r7-tryon-gif-resend",
			"user_text": "你刚才为什么重发那张试穿照片？现在请重发刚才那张试穿动图",
			"mode":      "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true,
		})
		if resp.StatusCode != 200 || out["should_send_image"] != false || out["reason"] != "scene_unavailable" {
			t.Fatalf("static original cannot satisfy explicit gif resend: %d %+v", resp.StatusCode, out)
		}
		if out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" || out["prompt_context"] != "" || out["resend"] != false {
			t.Fatalf("gif resend miss must not reserve, select or prompt: %+v", out)
		}
		if after := rework6Snapshot(t, srv); after != before {
			t.Fatalf("gif resend miss mutated state or deliveries:\nbefore=%s\nafter=%s", before, after)
		}
		rework6AssertNoReplenish(t, ts.URL)
	})

	t.Run("daily gif request after static recall misses without gif", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		before := rework6Snapshot(t, srv)
		resp, out := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", rework6Tok, map[string]any{
			"character_id": "dafeyu", "request_id": "r7-daily-gif-miss",
			"user_text": "你刚才为什么说那张静态照片真好看？现在请发张沙发动图",
			"mode":      "daily", "allow_media": true,
		})
		if resp.StatusCode != 200 || out["should_send_image"] != false || out["reason"] != "scene_unavailable" {
			t.Fatalf("static catalog cannot satisfy explicit daily gif request: %d %+v", resp.StatusCode, out)
		}
		if out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" || out["prompt_context"] != "" {
			t.Fatalf("daily gif miss must not reserve, select or prompt: %+v", out)
		}
		if after := rework6Snapshot(t, srv); after != before {
			t.Fatalf("daily gif miss mutated state or deliveries:\nbefore=%s\nafter=%s", before, after)
		}
		rework6AssertNoReplenish(t, ts.URL)
	})

	t.Run("daily static original gif resend after static recall misses", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		resp, seed := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", rework6Tok, map[string]any{
			"character_id": "dafeyu", "request_id": "r7-daily-static-seed",
			"user_text": "发张沙发照片", "mode": "daily", "allow_media": true,
		})
		if resp.StatusCode != 200 || seed["should_send_image"] != true || seed["media_type"] != "image" {
			t.Fatalf("need static daily original: %d %+v", resp.StatusCode, seed)
		}
		seedID, _ := seed["delivery_id"].(string)
		rework7Confirm(t, ts.URL, seedID)
		before := rework6Snapshot(t, srv)
		resp, out := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", rework6Tok, map[string]any{
			"character_id": "dafeyu", "request_id": "r7-daily-gif-resend-miss",
			"user_text": "你刚才为什么重发那张静态照片？现在请重发刚才那张动图",
			"mode":      "daily", "allow_media": true,
		})
		if resp.StatusCode != 200 || out["should_send_image"] != false || out["reason"] != "scene_unavailable" {
			t.Fatalf("static daily original cannot satisfy explicit gif resend: %d %+v", resp.StatusCode, out)
		}
		if out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" || out["prompt_context"] != "" || out["resend"] != false {
			t.Fatalf("daily gif resend miss must not reserve, select or prompt: %+v", out)
		}
		if after := rework6Snapshot(t, srv); after != before {
			t.Fatalf("daily gif resend miss mutated state or deliveries:\nbefore=%s\nafter=%s", before, after)
		}
		rework6AssertNoReplenish(t, ts.URL)
	})

	t.Run("daily gif request after static recall hits matching gif", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		rework7AddSofaGIF(t, srv)
		resp, out := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", rework6Tok, map[string]any{
			"character_id": "dafeyu", "request_id": "r7-daily-gif-hit",
			"user_text": "你刚才为什么说那张静态照片真好看？现在请发张沙发动图",
			"mode":      "daily", "allow_media": true,
		})
		if resp.StatusCode != 200 || out["should_send_image"] != true || out["resend"] != false || out["media_type"] != "gif" || out["item_id"] != "sofa_gif" {
			t.Fatalf("explicit daily gif request should hit gif: %d %+v", resp.StatusCode, out)
		}
		id, _ := out["delivery_id"].(string)
		if id == "" || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
			t.Fatalf("daily gif hit must reserve delivery: %+v", out)
		}
		rework7Confirm(t, ts.URL, id)
	})

	t.Run("daily gif original gif resend after static recall hits same gif", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		rework7AddSofaGIF(t, srv)
		resp, seed := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", rework6Tok, map[string]any{
			"character_id": "dafeyu", "request_id": "r7-daily-gif-seed",
			"user_text": "发张沙发动图", "mode": "daily", "allow_media": true,
		})
		if resp.StatusCode != 200 || seed["should_send_image"] != true || seed["media_type"] != "gif" || seed["item_id"] != "sofa_gif" {
			t.Fatalf("need gif daily original: %d %+v", resp.StatusCode, seed)
		}
		seedID, _ := seed["delivery_id"].(string)
		rework7Confirm(t, ts.URL, seedID)
		resp, out := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", rework6Tok, map[string]any{
			"character_id": "dafeyu", "request_id": "r7-daily-gif-resend-hit",
			"user_text": "你刚才为什么重发那张静态照片？现在请重发刚才那张动图",
			"mode":      "daily", "allow_media": true,
		})
		if resp.StatusCode != 200 || out["should_send_image"] != true || out["resend"] != true || out["media_type"] != "gif" || out["item_id"] != "sofa_gif" {
			t.Fatalf("gif original should be resent for explicit gif request: %d %+v", resp.StatusCode, out)
		}
		id, _ := out["delivery_id"].(string)
		if id == "" || id == seedID || out["media_url"] == nil || out["media_url"] == "" || out["prompt_context"] != "" {
			t.Fatalf("gif resend must reserve new delivery for same original: %+v", out)
		}
		rework7Confirm(t, ts.URL, id)
	})
}

// BUG-04 seventh rework at the old HTTP layer: structured prefer_gif stays a soft
// preference and an active explicit GIF word still requests GIF material.
func TestFix01BRework7ServerStructuredPreferGif(t *testing.T) {
	t.Run("prefer_gif prefers gif when present", func(t *testing.T) {
		srv, ts, _ := setupTestServer(t)
		rework7AddSofaGIF(t, srv)
		resp, out := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", rework6Tok, map[string]any{
			"character_id": "dafeyu", "request_id": "r7-prefer-gif-mixed",
			"user_text": "发张沙发照片", "mode": "daily", "allow_media": true, "prefer_gif": true,
		})
		if resp.StatusCode != 200 || out["should_send_image"] != true || out["media_type"] != "gif" || out["item_id"] != "sofa_gif" {
			t.Fatalf("structured prefer_gif should softly choose gif: %d %+v", resp.StatusCode, out)
		}
	})

	t.Run("prefer_gif falls back to static", func(t *testing.T) {
		_, ts, _ := setupTestServer(t)
		resp, out := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", rework6Tok, map[string]any{
			"character_id": "dafeyu", "request_id": "r7-prefer-gif-static",
			"user_text": "发张沙发照片", "mode": "daily", "allow_media": true, "prefer_gif": true,
		})
		if resp.StatusCode != 200 || out["should_send_image"] != true || out["media_type"] != "image" {
			t.Fatalf("structured prefer_gif should fall back to static: %d %+v", resp.StatusCode, out)
		}
	})

	t.Run("prefer_gif soft does not hard block static original resend", func(t *testing.T) {
		_, ts, _ := setupTestServer(t)
		prior, priorID := rework6SeedTryOn(t, ts.URL)
		resp, out := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", rework6Tok, map[string]any{
			"character_id": "dafeyu", "request_id": "r7-prefer-gif-resend",
			"user_text": "你刚才为什么重发那张试穿动图？现在请重发刚才那张试穿照片",
			"mode":      "try_on", "outfit_hint": "风衣", "scene_hint": "mirror", "allow_media": true, "prefer_gif": true,
		})
		if resp.StatusCode != 200 || out["should_send_image"] != true || out["resend"] != true || out["item_id"] != prior["item_id"] || out["media_type"] != "image" {
			t.Fatalf("soft prefer_gif should not block same static original resend: %d %+v", resp.StatusCode, out)
		}
		id, _ := out["delivery_id"].(string)
		if id == "" || id == priorID || out["media_url"] == nil || out["media_url"] == "" {
			t.Fatalf("soft prefer_gif resend must reserve new delivery: %+v", out)
		}
	})

	t.Run("structured prefer_gif false keeps active gif request strict", func(t *testing.T) {
		_, ts, _ := setupTestServer(t)
		resp, out := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", rework6Tok, map[string]any{
			"character_id": "dafeyu", "request_id": "r7-prefer-gif-false-gif",
			"user_text": "发张沙发动图", "mode": "daily", "allow_media": true, "prefer_gif": false,
		})
		if resp.StatusCode != 200 || out["should_send_image"] != false || out["reason"] != "scene_unavailable" {
			t.Fatalf("active gif request on static catalog must miss: %d %+v", resp.StatusCode, out)
		}
		if out["delivery_id"] != nil || out["media_url"] != nil || out["item_id"] != "" {
			t.Fatalf("active gif miss must not reserve or select: %+v", out)
		}
	})
}
