package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/state"
)

func fix01bServerReadState(t *testing.T, srv *CoreServer) map[string]any {
	t.Helper()
	var out map[string]any
	err := srv.storage.WithTransaction("dafeyu", "owner-trusted", func(tx *state.Transaction) error {
		raw, err := json.Marshal(tx.State)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, &out)
	})
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if out == nil {
		out = map[string]any{}
	}
	return out
}

func fix01bServerMutateState(t *testing.T, srv *CoreServer, fn func(map[string]any)) {
	t.Helper()
	err := srv.storage.WithTransaction("dafeyu", "owner-trusted", func(tx *state.Transaction) error {
		if tx.State == nil {
			tx.State = map[string]any{}
		}
		fn(tx.State)
		return srv.storage.Commit("dafeyu", "owner-trusted", tx)
	})
	if err != nil {
		t.Fatalf("mutate state: %v", err)
	}
}

func fix01bMarshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Server-level BUG-01: wear/"这套"/omitted-mode retry never mutates life state; try-on still shows.
func TestFix01BServerBug01WearNoOp(t *testing.T) {
	srv, ts, _ := setupTestServer(t)
	tok := "tok-trusted-001"

	fix01bServerMutateState(t, srv, func(st map[string]any) {
		st["daily_outfit"] = "old_coat"
		st["current_room"] = "kitchen"
		st["last_mode"] = "daily"
		st["active_event"] = map[string]any{"tag": "guest"}
		st["sticky_state"] = map[string]any{"room": "kitchen", "daily_outfit": "old_coat", "locked_until": float64(time.Now().Add(2 * time.Hour).Unix())}
	})
	before := fix01bMarshal(t, fix01bServerReadState(t, srv))

	cases := []map[string]any{
		{"character_id": "dafeyu", "request_id": "fix01b-wear-1", "user_text": "今天就穿这套", "mode": "wear", "outfit_hint": "这套", "allow_media": true},
		{"character_id": "dafeyu", "request_id": "fix01b-wear-2", "user_text": "就穿这套", "allow_media": true},
		{"character_id": "dafeyu", "request_id": "fix01b-wear-3", "user_text": "正式换上这套", "outfit_hint": "这套", "allow_media": true},
	}
	for i, req := range cases {
		resp, body := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, req)
		if resp.StatusCode != 200 {
			t.Fatalf("case %d status=%d body=%+v", i, resp.StatusCode, body)
		}
		if body["should_send_image"] != false || body["reason"] != "life_simulation_removed" {
			t.Fatalf("case %d must be recognizable no-op: %+v", i, body)
		}
		if body["changes_daily_outfit"] != false || body["prompt_context"] != "" {
			t.Fatalf("case %d must not claim outfit change or inject prompt: %+v", i, body)
		}
		if body["delivery_id"] != nil && body["delivery_id"] != "" {
			t.Fatalf("case %d must not reserve delivery: %+v", i, body)
		}
		if body["daily_outfit"] != "" || body["active_event"] != nil || body["item_id"] != "" {
			t.Fatalf("case %d must not echo/select life state: %+v", i, body)
		}
	}
	if after := fix01bMarshal(t, fix01bServerReadState(t, srv)); after != before {
		t.Fatalf("wear mutated life state:\n before=%s\n after=%s", before, after)
	}

	// Try-on still displays and carries no emotion/persona prompt.
	resp, tryBody := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "fix01b-try-1", "user_text": "试穿一下风衣", "mode": "try_on", "outfit_hint": "风衣", "allow_media": true,
	})
	if resp.StatusCode != 200 || tryBody["should_send_image"] != true || tryBody["mode"] != "try_on" || tryBody["outfit_id"] != "coat" {
		t.Fatalf("try-on should still work: %d %+v", resp.StatusCode, tryBody)
	}
	if tryBody["prompt_context"] != "" {
		t.Fatalf("try-on must not inject persona prompt: %+v", tryBody)
	}
	if _, exists := tryBody["fatigue_level"]; exists {
		t.Fatalf("try-on must not derive emotion: %+v", tryBody)
	}
}

// Server-level BUG-02/BUG-04: context, ordinary chat, inquiry, decline never create/inject life facts or reserve.
func TestFix01BServerBug02ContextAndChatNoLifeState(t *testing.T) {
	srv, ts, _ := setupTestServer(t)
	tok := "tok-trusted-001"

	// Empty state + context.
	resp, body := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "fix01b-ctx-empty", "user_text": "在吗", "mode": "context", "allow_media": true,
	})
	if resp.StatusCode != 200 || body["should_send_image"] != false || body["reason"] != "life_simulation_removed" || body["prompt_context"] != "" {
		t.Fatalf("empty context response invalid: %d %+v", resp.StatusCode, body)
	}
	if body["delivery_id"] != nil && body["delivery_id"] != "" {
		t.Fatalf("context must not reserve delivery: %+v", body)
	}
	if st := fix01bServerReadState(t, srv); len(st) != 0 {
		t.Fatalf("context on empty state must not create life state: %+v", st)
	}

	// Expired lock + cross-day legacy fields must remain untouched and uninjected.
	fix01bServerMutateState(t, srv, func(st map[string]any) {
		st["date"] = "2020-01-01"
		st["daily_outfit"] = "old_pajama"
		st["current_room"] = "home"
		st["active_event"] = map[string]any{"tag": "old_event"}
		st["sticky_state"] = map[string]any{"room": "home", "daily_outfit": "old_pajama", "locked_until": float64(time.Now().Add(-2 * time.Hour).Unix())}
	})
	before := fix01bMarshal(t, fix01bServerReadState(t, srv))
	resp, body = doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "fix01b-ctx-old", "user_text": "继续聊", "mode": "context", "allow_media": true,
	})
	if resp.StatusCode != 200 || body["should_send_image"] != false || body["prompt_context"] != "" || body["reason"] != "life_simulation_removed" {
		t.Fatalf("old context response invalid: %d %+v", resp.StatusCode, body)
	}
	if body["room"] != "" || body["time_slot"] != "" || body["daily_outfit"] != "" || body["activity"] != "" || body["active_event"] != nil {
		t.Fatalf("context leaked life facts: %+v", body)
	}
	if after := fix01bMarshal(t, fix01bServerReadState(t, srv)); after != before {
		t.Fatalf("old context renewed/rewrote state:\n before=%s\n after=%s", before, after)
	}

	// Reset to empty for chat/inquiry/decline checks.
	fix01bServerMutateState(t, srv, func(st map[string]any) {
		for k := range st {
			delete(st, k)
		}
	})
	before = fix01bMarshal(t, fix01bServerReadState(t, srv))

	resp, chatBody := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "fix01b-chat-1", "user_text": "在干嘛呢", "allow_media": true,
	})
	if resp.StatusCode != 200 || chatBody["should_send_image"] != false || chatBody["prompt_context"] != "" {
		t.Fatalf("ordinary chat must not force visual: %d %+v", resp.StatusCode, chatBody)
	}
	if chatBody["reason"] != "no_visual_request" {
		t.Fatalf("ordinary chat reason=%v want no_visual_request", chatBody["reason"])
	}
	if chatBody["delivery_id"] != nil && chatBody["delivery_id"] != "" {
		t.Fatalf("ordinary chat reserved delivery: %+v", chatBody)
	}

	resp, inquiryBody := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "fix01b-inquiry-1", "user_text": "有没有照片", "allow_media": true,
	})
	if resp.StatusCode != 200 || inquiryBody["should_send_image"] != false || inquiryBody["reason"] != "photo_inquiry" || inquiryBody["prompt_context"] != "" {
		t.Fatalf("photo inquiry response invalid: %d %+v", resp.StatusCode, inquiryBody)
	}
	if count, _ := inquiryBody["available_photo_count"].(float64); count != 3 {
		t.Fatalf("photo inquiry count=%v want 3: %+v", inquiryBody["available_photo_count"], inquiryBody)
	}
	if inquiryBody["delivery_id"] != nil && inquiryBody["delivery_id"] != "" {
		t.Fatalf("photo inquiry reserved delivery: %+v", inquiryBody)
	}

	resp, declineBody := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "fix01b-decline-1", "user_text": "不要发", "allow_media": true,
	})
	if resp.StatusCode != 200 || declineBody["should_send_image"] != false || declineBody["reason"] != "media_declined" || declineBody["prompt_context"] != "" {
		t.Fatalf("decline response invalid: %d %+v", resp.StatusCode, declineBody)
	}
	if after := fix01bMarshal(t, fix01bServerReadState(t, srv)); after != before {
		t.Fatalf("chat/inquiry/decline mutated state:\n before=%s\n after=%s", before, after)
	}

	// Explicit "发给我看看" may select and reserve when called; still no prompt injection.
	resp, sendBody := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "fix01b-send-1", "user_text": "发给我看看", "allow_media": true,
	})
	if resp.StatusCode != 200 || sendBody["should_send_image"] != true || sendBody["delivery_id"] == "" || sendBody["prompt_context"] != "" {
		t.Fatalf("explicit send failed: %d %+v", resp.StatusCode, sendBody)
	}
}

// Server-level BUG-05: strict scene/outfit retrieval, no state mutation, resend original.
func TestFix01BServerBug05SceneStrictNoStateMutationAndResend(t *testing.T) {
	srv, ts, _ := setupTestServer(t)
	tok := "tok-trusted-001"

	fix01bServerMutateState(t, srv, func(st map[string]any) {
		st["daily_outfit"] = "old_coat"
		st["current_room"] = "bedroom"
		st["active_event"] = map[string]any{"tag": "old_event"}
		st["recent_event"] = map[string]any{"tag": "old_recent"}
		st["sticky_state"] = map[string]any{"room": "bedroom", "daily_outfit": "old_coat", "locked_until": float64(time.Now().Add(time.Hour).Unix())}
	})
	before := fix01bMarshal(t, fix01bServerReadState(t, srv))

	resp, missScene := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "fix01b-scene-miss", "user_text": "发张厨房照片", "mode": "scene", "scene_hint": "kitchen", "allow_media": true,
	})
	if resp.StatusCode != 200 || missScene["should_send_image"] != false || missScene["reason"] != "scene_unavailable" {
		t.Fatalf("missing kitchen must miss: %d %+v", resp.StatusCode, missScene)
	}
	if missScene["item_id"] != "" || missScene["prompt_context"] != "" || missScene["delivery_id"] != nil {
		t.Fatalf("missing scene must return no item/prompt/delivery: %+v", missScene)
	}

	resp, missOutfit := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "fix01b-outfit-miss", "user_text": "发张穿旗袍的照片", "mode": "scene", "outfit_hint": "旗袍", "allow_media": true,
	})
	if resp.StatusCode != 200 || missOutfit["should_send_image"] != false || missOutfit["reason"] != "outfit_unavailable" {
		t.Fatalf("missing outfit must miss: %d %+v", resp.StatusCode, missOutfit)
	}
	if missOutfit["item_id"] != "" || missOutfit["prompt_context"] != "" || missOutfit["delivery_id"] != nil {
		t.Fatalf("missing outfit must return no item/prompt/delivery: %+v", missOutfit)
	}
	if after := fix01bMarshal(t, fix01bServerReadState(t, srv)); after != before {
		t.Fatalf("scene misses mutated state:\n before=%s\n after=%s", before, after)
	}

	// Hit sofa: select the visual photo, but leave all legacy life state untouched.
	resp, hit := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "fix01b-scene-hit", "user_text": "发张沙发照片", "mode": "scene", "scene_hint": "sofa", "allow_media": true,
	})
	if resp.StatusCode != 200 || hit["should_send_image"] != true || hit["item_id"] != "day_sofa" || hit["scene_tag"] != "sofa" {
		t.Fatalf("sofa hit failed: %d %+v", resp.StatusCode, hit)
	}
	if hit["daily_outfit"] != "" || hit["active_event"] != nil || hit["prompt_context"] != "" {
		t.Fatalf("scene hit leaked or implied life state: %+v", hit)
	}
	if after := fix01bMarshal(t, fix01bServerReadState(t, srv)); after != before {
		t.Fatalf("scene hit mutated state:\n before=%s\n after=%s", before, after)
	}

	deliveryID, _ := hit["delivery_id"].(string)
	resp, confirm := doJSON(t, "POST", ts.URL+"/v1/deliveries/"+deliveryID+"/confirm", tok, nil)
	if resp.StatusCode != 200 || confirm["status"] != "CONFIRMED" {
		t.Fatalf("confirm scene hit failed: %d %+v", resp.StatusCode, confirm)
	}
	afterConfirm := fix01bServerReadState(t, srv)
	if afterConfirm["daily_outfit"] != "old_coat" || afterConfirm["current_room"] != "bedroom" {
		t.Fatalf("confirm changed legacy life state: %+v", afterConfirm)
	}
	if ev, _ := afterConfirm["active_event"].(map[string]any); ev == nil || ev["tag"] != "old_event" {
		t.Fatalf("confirm changed legacy active_event: %+v", afterConfirm["active_event"])
	}
	if sticky, _ := afterConfirm["sticky_state"].(map[string]any); sticky == nil || sticky["room"] != "bedroom" || sticky["daily_outfit"] != "old_coat" {
		t.Fatalf("confirm changed legacy sticky_state: %+v", afterConfirm["sticky_state"])
	}
	if _, ok := afterConfirm["photo_group"].(map[string]any); !ok {
		t.Fatalf("confirm should record visual photo_group for continuity: %+v", afterConfirm)
	}

	// Resend original: same item, no new quota.
	resp, resend := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "fix01b-resend-1", "user_text": "重发刚才那张", "allow_media": true,
	})
	if resp.StatusCode != 200 || resend["should_send_image"] != true || resend["resend"] != true || resend["item_id"] != "day_sofa" {
		t.Fatalf("resend original failed: %d %+v", resp.StatusCode, resend)
	}
	if resend["prompt_context"] != "" {
		t.Fatalf("resend must not inject prompt: %+v", resend)
	}
}

// Server-level BUG-06: waiting (pending) and missing photo return only verifiable facts + constraints.
func TestFix01BServerBug06PendingAndMissingNoPrompt(t *testing.T) {
	srv, ts, _ := setupTestServer(t)
	tok := "tok-trusted-001"

	resp, first := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "fix01b-pending-1", "user_text": "发张自拍看看", "allow_media": true,
	})
	if resp.StatusCode != 200 || first["should_send_image"] != true || first["delivery_id"] == "" {
		t.Fatalf("first photo failed: %d %+v", resp.StatusCode, first)
	}
	deliveryID := first["delivery_id"].(string)
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/deliveries/"+deliveryID+"/unknown", tok, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("mark unknown failed: %d", resp.StatusCode)
	}
	before := fix01bMarshal(t, fix01bServerReadState(t, srv))
	resp, blocked := doJSON(t, "POST", ts.URL+"/v1/life/evaluate", tok, map[string]any{
		"character_id": "dafeyu", "request_id": "fix01b-pending-2", "user_text": "发张自拍看看", "allow_media": true,
	})
	if resp.StatusCode != 200 || blocked["should_send_image"] != false || blocked["blocking_delivery_id"] != deliveryID {
		t.Fatalf("pending must block with verifiable constraint: %d %+v", resp.StatusCode, blocked)
	}
	if blocked["prompt_context"] != "" {
		t.Fatalf("pending must not inject prompt: %+v", blocked)
	}
	if blocked["delivery_id"] != nil && blocked["delivery_id"] != "" {
		t.Fatalf("pending must not create new delivery: %+v", blocked)
	}
	if after := fix01bMarshal(t, fix01bServerReadState(t, srv)); after != before {
		t.Fatalf("pending evaluation mutated state:\n before=%s\n after=%s", before, after)
	}
	if msg, _ := blocked["message"].(string); strings.Contains(msg, "已拍") || strings.Contains(msg, "已发") || strings.Contains(msg, "马上") {
		t.Fatalf("pending message must not claim shot/sent: %q", msg)
	}
}
