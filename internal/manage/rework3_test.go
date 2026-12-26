package manage

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStage2Rework3UnknownPendingAckRejectedAndRecoveredAfterRestart(t *testing.T) {
	fx := newStage2Fixture(t)
	cookie1, csrf1 := fx.session()
	const key = "rework3-unknown-ack-key"
	body := `{"display_name":"结果未知不得确认"}`
	fx.core.mu.Lock()
	fx.core.dropAfter["POST /v2/characters"] = 1
	fx.core.mu.Unlock()
	resp, raw := fx.do(http.MethodPost, "/manage/api/characters", []byte(body), fx.writeHeaders(cookie1, csrf1, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": key,
	}))
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("lost response create: %d %s", resp.StatusCode, raw)
	}
	p1 := pendingFor(t, fx, cookie1)
	if p1 == nil || p1["idempotency_key"] != key || p1["result_known"] != false {
		t.Fatalf("unexpected unresolved pending: %v", p1)
	}
	pendingID, _ := p1["id"].(string)
	if pendingID == "" {
		t.Fatalf("pending id missing: %v", p1)
	}

	// Generic acknowledgement must be refused while the Core outcome is unknown.
	ackResp, ackRaw := fx.do(http.MethodPost, "/manage/api/pending/ack", []byte(mustJSON(map[string]any{
		"pending_id": pendingID, "idempotency_key": key,
	})), fx.writeHeaders(cookie1, csrf1, map[string]string{"Content-Type": "application/json"}))
	if ackResp.StatusCode != http.StatusOK || !strings.Contains(string(ackRaw), `"cleared":false`) {
		t.Fatalf("unknown pending ack was not refused: %d %s", ackResp.StatusCode, ackRaw)
	}
	p2 := pendingFor(t, fx, cookie1)
	if p2 == nil || p2["id"] != pendingID || p2["idempotency_key"] != key || p2["body"] != body || p2["result_known"] != false {
		t.Fatalf("unknown pending changed or disappeared after refused ack: %v", p2)
	}

	// Restart the manage service: the refused record remains recoverable by the
	// original key/request, and replay returns the original result only once.
	fx.restart()
	cookie2, csrf2 := fx.session()
	p3 := pendingFor(t, fx, cookie2)
	if p3 == nil || p3["id"] != pendingID || p3["idempotency_key"] != key || p3["body"] != body {
		t.Fatalf("refused unknown pending lost after restart: %v", p3)
	}
	retryResp, retryRaw := fx.do(http.MethodPost, "/manage/api/characters", []byte(body), fx.writeHeaders(cookie2, csrf2, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": key,
	}))
	if retryResp.StatusCode != http.StatusCreated || retryResp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("retry original after refused ack: %d %s", retryResp.StatusCode, retryRaw)
	}
	cid, _ := decodeJSONMap(t, retryRaw)["data"].(map[string]any)["character_id"].(string)
	if cid == "" {
		t.Fatalf("retry missing character_id: %s", retryRaw)
	}
	if chars, _, _, _ := fx.core.counts(); chars != 1 {
		t.Fatalf("retry after refused ack duplicated character: %d", chars)
	}
	p4 := pendingFor(t, fx, cookie2)
	if p4 == nil || p4["result_known"] != true || p4["idempotency_key"] != key {
		t.Fatalf("trusted result not recorded: %v", p4)
	}
	if res, _ := p4["result"].(map[string]any); res["character_id"] != cid {
		t.Fatalf("trusted result id mismatch: %v", p4)
	}

	// With a trusted recorded result, normal acknowledgement clears the record
	// and it remains gone after another restart; the next operation is separate.
	ackResp, ackRaw = fx.do(http.MethodPost, "/manage/api/pending/ack", []byte(mustJSON(map[string]any{
		"pending_id": pendingID, "idempotency_key": key,
	})), fx.writeHeaders(cookie2, csrf2, map[string]string{"Content-Type": "application/json"}))
	if ackResp.StatusCode != http.StatusOK || !strings.Contains(string(ackRaw), `"cleared":true`) {
		t.Fatalf("ack after trusted result: %d %s", ackResp.StatusCode, ackRaw)
	}
	if p5 := pendingFor(t, fx, cookie2); p5 != nil {
		t.Fatalf("pending remained after trusted ack: %v", p5)
	}
	fx.restart()
	cookie3, csrf3 := fx.session()
	if p6 := pendingFor(t, fx, cookie3); p6 != nil {
		t.Fatalf("trusted acknowledged pending reappeared after restart: %v", p6)
	}
	nextResp, nextRaw := fx.do(http.MethodPost, "/manage/api/characters", []byte(`{"display_name":"确认后的独立操作"}`), fx.writeHeaders(cookie3, csrf3, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "rework3-followup-key",
	}))
	if nextResp.StatusCode != http.StatusCreated {
		t.Fatalf("next operation after ack/restart: %d %s", nextResp.StatusCode, nextRaw)
	}
	if chars, _, _, _ := fx.core.counts(); chars != 2 {
		t.Fatalf("expected two characters after independent follow-up, got %d", chars)
	}
}

func TestStage2Rework3AckRequiresTrustedStageResult(t *testing.T) {
	store := newPendingStore(filepath.Join(t.TempDir(), pendingStoreFile))
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	scope := pendingScopeKey("inst", "http://127.0.0.1:12345", "space-a")

	// Unknown character operation cannot be acknowledged.
	charSpec := pendingSpec{Stage: pendingStageCharacter, Key: "char-key", Body: `{"display_name":"A"}`}
	charOp, code, err := store.begin(scope, charSpec, now)
	if err != nil || code != "" {
		t.Fatalf("begin character: code=%q err=%v", code, err)
	}
	cleared, err := store.ack(scope, charOp.ID, charOp.Key)
	if err != nil || cleared {
		t.Fatalf("unknown character ack: cleared=%v err=%v", cleared, err)
	}
	if _, exists, err := store.current(scope); err != nil || !exists {
		t.Fatalf("unknown character record disappeared: exists=%v err=%v", exists, err)
	}

	// A 2xx without a stage identity is not a trusted result.
	if err := store.recordCoreResponse(scope, charOp, http.StatusCreated, []byte(`{"data":{}}`)); err != nil {
		t.Fatal(err)
	}
	if cleared, err := store.ack(scope, charOp.ID, charOp.Key); err != nil || cleared {
		t.Fatalf("ack accepted 2xx without character id: cleared=%v err=%v", cleared, err)
	}
	if err := store.recordCoreResponse(scope, charOp, http.StatusCreated, []byte(`{"data":{"character_id":"c-1"}}`)); err != nil {
		t.Fatal(err)
	}
	if cleared, err := store.ack(scope, "wrong-id", charOp.Key); err != nil || cleared {
		t.Fatalf("ack accepted wrong pending id: cleared=%v err=%v", cleared, err)
	}
	if cleared, err := store.ack(scope, charOp.ID, charOp.Key); err != nil || !cleared {
		t.Fatalf("trusted character ack: cleared=%v err=%v", cleared, err)
	}

	// Unknown album operation is preserved, while the explicit exact-character
	// R01 readback path can still resolve it as required by R03.
	albumSpec := pendingSpec{Stage: pendingStageAlbum, Key: "album-key", CharacterID: "c-1", Body: `{"mode":"standalone","timezone":"Asia/Shanghai"}`}
	albumOp, code, err := store.begin(scope, albumSpec, now)
	if err != nil || code != "" {
		t.Fatalf("begin album: code=%q err=%v", code, err)
	}
	if cleared, err := store.ack(scope, albumOp.ID, albumOp.Key); err != nil || cleared {
		t.Fatalf("unknown album ack: cleared=%v err=%v", cleared, err)
	}
	if resolved, err := store.resolveAlbumReadback(scope, "other-char", "a-unknown"); err != nil || resolved {
		t.Fatalf("wrong character readback resolved album: resolved=%v err=%v", resolved, err)
	}
	if resolved, err := store.resolveAlbumReadback(scope, "c-1", "a-readback"); err != nil || !resolved {
		t.Fatalf("exact character readback did not resolve album: resolved=%v err=%v", resolved, err)
	}
	if _, exists, err := store.current(scope); err != nil || exists {
		t.Fatalf("album pending remained after exact readback: exists=%v err=%v", exists, err)
	}

	// Photo requires both photo_id and version_id as a trusted result.
	photoSpec := pendingSpec{Stage: pendingStagePhoto, Key: "photo-key", AlbumID: "a-1", Purpose: "daily", SourceRef: "ref", SHA256: "abc", VisualSummary: "desc"}
	photoOp, code, err := store.begin(scope, photoSpec, now)
	if err != nil || code != "" {
		t.Fatalf("begin photo: code=%q err=%v", code, err)
	}
	if err := store.recordCoreResponse(scope, photoOp, http.StatusCreated, []byte(`{"data":{"photo_id":"p-1"}}`)); err != nil {
		t.Fatal(err)
	}
	if cleared, err := store.ack(scope, photoOp.ID, photoOp.Key); err != nil || cleared {
		t.Fatalf("ack accepted photo result without version id: cleared=%v err=%v", cleared, err)
	}
	if err := store.recordCoreResponse(scope, photoOp, http.StatusCreated, []byte(`{"data":{"photo_id":"p-1","version_id":"v-1"}}`)); err != nil {
		t.Fatal(err)
	}
	if cleared, err := store.ack(scope, photoOp.ID, photoOp.Key); err != nil || !cleared {
		t.Fatalf("trusted photo ack: cleared=%v err=%v", cleared, err)
	}
}
