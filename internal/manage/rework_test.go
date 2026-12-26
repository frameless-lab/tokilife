package manage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func decodeJSONMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode JSON: %v (%s)", err, raw)
	}
	return out
}

func meDataFor(t *testing.T, fx *stage2Fixture, cookie string) (map[string]any, []byte) {
	t.Helper()
	resp, raw := fx.do(http.MethodGet, "/manage/api/me", nil, map[string]string{
		"Cookie": manageCookieName + "=" + cookie,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /manage/api/me: %d %s", resp.StatusCode, raw)
	}
	root := decodeJSONMap(t, raw)
	if _, ok := root["characters"]; !ok {
		t.Fatalf("me response missing characters: %s", raw)
	}
	return root, raw
}

func pendingFor(t *testing.T, fx *stage2Fixture, cookie string) map[string]any {
	t.Helper()
	data, _ := meDataFor(t, fx, cookie)
	p, _ := data["pending"].(map[string]any)
	return p
}

func requestCountMatching(fx *stage2Fixture, method, path string) int {
	n := 0
	for _, req := range fx.core.snapshotRequests() {
		if req.method == method && req.path == path {
			n++
		}
	}
	return n
}

func assertPendingNoSecrets(t *testing.T, raw []byte) {
	t.Helper()
	text := string(raw)
	for _, secret := range []string{testManagerToken, testHostToken, testInstanceSecret, "Bearer ", "Cookie", "authorization", "instance_secret", "ticket"} {
		if strings.Contains(text, secret) {
			t.Fatalf("pending/me response leaked forbidden credential material %q: %s", secret, text)
		}
	}
}

func photoFieldsFor(file []byte, sourceRef, summary string) map[string]string {
	sum := sha256.Sum256(file)
	return map[string]string{
		"purpose":        "daily",
		"source_ref":     sourceRef,
		"sha256":         hex.EncodeToString(sum[:]),
		"visual_summary": summary,
	}
}

func TestStage2ReworkPendingCharacterReopenReloginAndAck(t *testing.T) {
	fx := newStage2Fixture(t)
	fx.core.addCharacter("c-existing-same-name", "重开恢复测试")

	cookie1, csrf1 := fx.session()
	body := `{"display_name":"重开恢复测试"}`
	key := "rework-char-key-1"
	fx.core.mu.Lock()
	fx.core.dropAfter["POST /v2/characters"] = 1
	fx.core.mu.Unlock()
	resp, raw := fx.do(http.MethodPost, "/manage/api/characters", []byte(body), fx.writeHeaders(cookie1, csrf1, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": key,
	}))
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("lost response create: %d %s", resp.StatusCode, raw)
	}
	chars, albums, photos, _ := fx.core.counts()
	if chars != 2 || albums != 0 || photos != 0 {
		t.Fatalf("after lost response: chars=%d albums=%d photos=%d", chars, albums, photos)
	}
	p := pendingFor(t, fx, cookie1)
	if p == nil || p["stage"] != "character" || p["idempotency_key"] != key || p["body"] != body {
		t.Fatalf("pending character not recorded: %v", p)
	}
	pendingID, _ := p["id"].(string)
	if pendingID == "" {
		t.Fatalf("pending id missing: %v", p)
	}
	_, meRaw := meDataFor(t, fx, cookie1)
	assertPendingNoSecrets(t, meRaw)
	me1, _ := meDataFor(t, fx, cookie1)
	charsList, _ := me1["characters"].([]any)
	if len(charsList) != 2 {
		t.Fatalf("same-name characters collapsed or hidden: %v", charsList)
	}

	// Session expiry: the pending operation is not readable without a valid
	// management session, then becomes visible again after DSH re-entry for
	// the same installation/space.
	fx.clock.Advance(31 * time.Minute)
	expired, _ := fx.do(http.MethodGet, "/manage/api/me", nil, map[string]string{"Cookie": manageCookieName + "=" + cookie1})
	if expired.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired session me: %d", expired.StatusCode)
	}
	cookie2, csrf2 := fx.session()
	p2 := pendingFor(t, fx, cookie2)
	if p2 == nil || p2["id"] != pendingID || p2["idempotency_key"] != key || p2["body"] != body {
		t.Fatalf("pending not restored after relogin: %v", p2)
	}

	// A different write key is blocked while the original outcome is unknown.
	beforeCore := requestCountMatching(fx, http.MethodPost, "/v2/characters")
	blocked, blockedRaw := fx.do(http.MethodPost, "/manage/api/characters", []byte(`{"display_name":"另一个角色"}`), fx.writeHeaders(cookie2, csrf2, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "rework-char-new-key",
	}))
	if blocked.StatusCode != http.StatusConflict || !strings.Contains(string(blockedRaw), "pending_operation_exists") {
		t.Fatalf("new write while pending unknown: %d %s", blocked.StatusCode, blockedRaw)
	}
	if got := requestCountMatching(fx, http.MethodPost, "/v2/characters"); got != beforeCore {
		t.Fatalf("blocked new write reached Core: %d -> %d", beforeCore, got)
	}

	// Retry the original key/content after relogin: Core replays the same ID.
	retryResp, retryRaw := fx.do(http.MethodPost, "/manage/api/characters", []byte(body), fx.writeHeaders(cookie2, csrf2, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": key,
	}))
	if retryResp.StatusCode != http.StatusCreated || retryResp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("retry character: %d %s", retryResp.StatusCode, retryRaw)
	}
	created := decodeJSONMap(t, retryRaw)["data"].(map[string]any)["character_id"].(string)
	if created == "" || created == "c-existing-same-name" {
		t.Fatalf("retry selected wrong character: %s", created)
	}
	chars, _, _, _ = fx.core.counts()
	if chars != 2 {
		t.Fatalf("retry duplicated character: %d", chars)
	}
	p3 := pendingFor(t, fx, cookie2)
	if p3 == nil || p3["result_known"] != true {
		t.Fatalf("pending result not recorded after Core success: %v", p3)
	}
	if res, _ := p3["result"].(map[string]any); res["character_id"] != created {
		t.Fatalf("pending result id mismatch: %v", p3)
	}

	ackResp, ackRaw := fx.do(http.MethodPost, "/manage/api/pending/ack", []byte(mustJSON(map[string]any{
		"pending_id": pendingID, "idempotency_key": key,
	})), fx.writeHeaders(cookie2, csrf2, map[string]string{"Content-Type": "application/json"}))
	if ackResp.StatusCode != http.StatusOK || !strings.Contains(string(ackRaw), `"cleared":true`) {
		t.Fatalf("ack pending: %d %s", ackResp.StatusCode, ackRaw)
	}
	if got := pendingFor(t, fx, cookie2); got != nil {
		t.Fatalf("pending not cleared after ack: %v", got)
	}

	// After the pending action is acknowledged, a new logical write is allowed.
	nextResp, nextRaw := fx.do(http.MethodPost, "/manage/api/characters", []byte(`{"display_name":"后续角色"}`), fx.writeHeaders(cookie2, csrf2, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "rework-char-followup",
	}))
	if nextResp.StatusCode != http.StatusCreated {
		t.Fatalf("follow-up create after ack: %d %s", nextResp.StatusCode, nextRaw)
	}
}

func TestStage2ReworkPendingScopedToOriginalInstallation(t *testing.T) {
	const otherInstanceID = "dsh-test-instance-2"
	const otherSecret = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	fx := newStage2FixtureWithInstallations(t, []Installation{
		{InstanceID: testInstanceID, SpaceID: testSpaceID, InstanceSecret: testInstanceSecret, CoreBaseURL: ""},
		{InstanceID: otherInstanceID, SpaceID: testSpaceID, InstanceSecret: otherSecret, CoreBaseURL: ""},
	})
	cookieA, csrfA := fx.session()
	cookieB, csrfB := fx.sessionFor(otherInstanceID, otherSecret)
	key := "rework-scope-key-1"
	body := `{"display_name":"仅原安装可见"}`
	fx.core.mu.Lock()
	fx.core.dropAfter["POST /v2/characters"] = 1
	fx.core.mu.Unlock()
	resp, raw := fx.do(http.MethodPost, "/manage/api/characters", []byte(body), fx.writeHeaders(cookieA, csrfA, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": key,
	}))
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("lost response create: %d %s", resp.StatusCode, raw)
	}
	pA := pendingFor(t, fx, cookieA)
	if pA == nil || pA["idempotency_key"] != key {
		t.Fatalf("installation A pending missing: %v", pA)
	}
	if pB := pendingFor(t, fx, cookieB); pB != nil {
		t.Fatalf("pending leaked to another installation sharing Core/space: %v", pB)
	}
	// Another installation cannot acknowledge or resolve installation A's pending record.
	ackB, ackBRaw := fx.do(http.MethodPost, "/manage/api/pending/ack", []byte(mustJSON(map[string]any{
		"pending_id": pA["id"], "idempotency_key": key,
	})), fx.writeHeaders(cookieB, csrfB, map[string]string{"Content-Type": "application/json"}))
	if ackB.StatusCode != http.StatusOK || !strings.Contains(string(ackBRaw), `"cleared":false`) {
		t.Fatalf("ack from other installation: %d %s", ackB.StatusCode, ackBRaw)
	}
	if pStill := pendingFor(t, fx, cookieA); pStill == nil || pStill["id"] != pA["id"] {
		t.Fatalf("other installation ack cleared original pending: %v", pStill)
	}
	retryResp, retryRaw := fx.do(http.MethodPost, "/manage/api/characters", []byte(body), fx.writeHeaders(cookieA, csrfA, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": key,
	}))
	if retryResp.StatusCode != http.StatusCreated || retryResp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("original installation retry: %d %s", retryResp.StatusCode, retryRaw)
	}
	chars, _, _, _ := fx.core.counts()
	if chars != 1 {
		t.Fatalf("retry duplicated cross-installation character: %d", chars)
	}
}

func TestStage2ReworkPendingAlbumReadbackAndResume(t *testing.T) {
	fx := newStage2Fixture(t)
	fx.core.addCharacter("char-a-rework", "建册恢复")
	cookie1, csrf1 := fx.session()
	body := `{"mode":"standalone","timezone":"Asia/Shanghai"}`
	key := "rework-album-key-1"
	fx.core.mu.Lock()
	fx.core.dropAfter["PUT /v2/characters/char-a-rework/album"] = 1
	fx.core.mu.Unlock()
	resp, raw := fx.do(http.MethodPut, "/manage/api/characters/char-a-rework/album", []byte(body), fx.writeHeaders(cookie1, csrf1, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": key,
	}))
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("lost response album: %d %s", resp.StatusCode, raw)
	}
	p := pendingFor(t, fx, cookie1)
	if p == nil || p["stage"] != "album" || p["character_id"] != "char-a-rework" || p["idempotency_key"] != key || p["body"] != body {
		t.Fatalf("pending album not recorded: %v", p)
	}
	chars, albums, _, _ := fx.core.counts()
	if chars != 1 || albums != 1 {
		t.Fatalf("after lost album response: chars=%d albums=%d", chars, albums)
	}

	// Relogin after expiry sees the same pending album target and original precondition.
	fx.clock.Advance(31 * time.Minute)
	cookie2, csrf2 := fx.session()
	p2 := pendingFor(t, fx, cookie2)
	if p2 == nil || p2["id"] != p["id"] || p2["character_id"] != "char-a-rework" || p2["body"] != body {
		t.Fatalf("pending album not restored after relogin: %v", p2)
	}
	// Explicit R01 readback by exact character_id proves the album exists and
	// resolves the pending record without updating the existing album.
	readResp, readRaw := fx.do(http.MethodGet, "/manage/api/characters/char-a-rework", nil, map[string]string{
		"Cookie": manageCookieName + "=" + cookie2,
	})
	if readResp.StatusCode != http.StatusOK {
		t.Fatalf("exact readback: %d %s", readResp.StatusCode, readRaw)
	}
	readChar := decodeJSONMap(t, readRaw)["character"].(map[string]any)
	if aid, _ := readChar["album_id"].(string); aid == "" {
		t.Fatalf("readback missing album id: %s", readRaw)
	}
	if got := pendingFor(t, fx, cookie2); got != nil {
		t.Fatalf("pending album not resolved by exact readback: %v", got)
	}

	// A new album request while the previous outcome is unknown is blocked;
	// after an explicit readback that shows no album, the pending record stays,
	// and the original key/body resumes on the same character_id.
	fx.core.addCharacter("char-a-resume", "建册续办")
	path := "/v2/characters/char-a-resume/album"
	fx.core.mu.Lock()
	fx.core.failBefore["PUT "+path] = 1
	fx.core.failStatus["PUT "+path] = http.StatusServiceUnavailable
	fx.core.mu.Unlock()
	secondKey := "rework-album-key-2"
	resp2, raw2 := fx.do(http.MethodPut, "/manage/api/characters/char-a-resume/album", []byte(body), fx.writeHeaders(cookie2, csrf2, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": secondKey,
	}))
	if resp2.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("pre-write album failure: %d %s", resp2.StatusCode, raw2)
	}
	p3 := pendingFor(t, fx, cookie2)
	if p3 == nil || p3["character_id"] != "char-a-resume" || p3["idempotency_key"] != secondKey {
		t.Fatalf("pending album not kept after failure: %v", p3)
	}
	beforeCore := requestCountMatching(fx, http.MethodPut, path)
	newKeyResp, newKeyRaw := fx.do(http.MethodPut, "/manage/api/characters/char-a-resume/album", []byte(body), fx.writeHeaders(cookie2, csrf2, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "rework-album-other-key",
	}))
	if newKeyResp.StatusCode != http.StatusConflict || !strings.Contains(string(newKeyRaw), "pending_operation_exists") {
		t.Fatalf("new album op while pending unknown: %d %s", newKeyResp.StatusCode, newKeyRaw)
	}
	if got := requestCountMatching(fx, http.MethodPut, path); got != beforeCore {
		t.Fatalf("blocked album op reached Core: %d -> %d", beforeCore, got)
	}
	readResp2, readRaw2 := fx.do(http.MethodGet, "/manage/api/characters/char-a-resume", nil, map[string]string{
		"Cookie": manageCookieName + "=" + cookie2,
	})
	if readResp2.StatusCode != http.StatusOK {
		t.Fatalf("readback before album exists: %d %s", readResp2.StatusCode, readRaw2)
	}
	if got := pendingFor(t, fx, cookie2); got == nil || got["idempotency_key"] != secondKey {
		t.Fatalf("readback without album cleared pending: %v", got)
	}
	retryResp, retryRaw := fx.do(http.MethodPut, "/manage/api/characters/char-a-resume/album", []byte(body), fx.writeHeaders(cookie2, csrf2, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": secondKey,
	}))
	if retryResp.StatusCode != http.StatusCreated {
		t.Fatalf("resume album retry: %d %s", retryResp.StatusCode, retryRaw)
	}
	createdAlbum := decodeJSONMap(t, retryRaw)["data"].(map[string]any)["album_id"].(string)
	if createdAlbum == "" {
		t.Fatalf("missing resumed album id: %s", retryRaw)
	}
	ackResp, ackRaw := fx.do(http.MethodPost, "/manage/api/pending/ack", []byte(mustJSON(map[string]any{
		"pending_id": p3["id"], "idempotency_key": secondKey,
	})), fx.writeHeaders(cookie2, csrf2, map[string]string{"Content-Type": "application/json"}))
	if ackResp.StatusCode != http.StatusOK {
		t.Fatalf("ack resumed album: %d %s", ackResp.StatusCode, ackRaw)
	}
	if got := pendingFor(t, fx, cookie2); got != nil {
		t.Fatalf("pending album not cleared after ack: %v", got)
	}
	_, albumsAfter, _, _ := fx.core.counts()
	if albumsAfter != 2 {
		t.Fatalf("resumed album created duplicates: %d", albumsAfter)
	}
}

func TestStage2ReworkPendingPhotoReselectMismatchAndMatching(t *testing.T) {
	fx := newStage2Fixture(t)
	fx.core.addCharacter("char-photo-rework", "照片恢复")
	fx.core.addAlbum("char-photo-rework", "a-photo-rework", "standalone", "Asia/Shanghai", "生活")
	cookie1, csrf1 := fx.session()
	img1 := validTestPNG()
	img2 := append(append([]byte{}, validTestPNG()...), []byte("-different")...)
	sourceRef := "rework-stable-source"
	summary := "午后客厅，窗边有绿植，沙发与木桌清晰可见。"
	fields := photoFieldsFor(img1, sourceRef, summary)
	mpBody, mpCT := buildPhotoMultipart(t, img1, fields)
	key := "rework-photo-key-1"
	path := "/v2/albums/a-photo-rework/photo-versions"
	fx.core.mu.Lock()
	fx.core.dropAfter["POST "+path] = 1
	fx.core.mu.Unlock()
	resp, raw := fx.do(http.MethodPost, "/manage/api/albums/a-photo-rework/photo-versions", mpBody, fx.writeHeaders(cookie1, csrf1, map[string]string{
		"Content-Type": mpCT, "Idempotency-Key": key,
	}))
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("lost photo response: %d %s", resp.StatusCode, raw)
	}
	_, _, photos, _ := fx.core.counts()
	if photos != 1 {
		t.Fatalf("after lost photo response: photos=%d", photos)
	}
	p := pendingFor(t, fx, cookie1)
	if p == nil || p["stage"] != "photo" || p["album_id"] != "a-photo-rework" ||
		p["source_ref"] != sourceRef || p["purpose"] != "daily" ||
		p["sha256"] != fields["sha256"] || p["visual_summary"] != summary ||
		p["idempotency_key"] != key {
		t.Fatalf("pending photo not recorded: %v", p)
	}
	_, meRaw := meDataFor(t, fx, cookie1)
	assertPendingNoSecrets(t, meRaw)
	if strings.Contains(string(meRaw), "\x89PNG") || strings.Contains(string(meRaw), "stage2-test-png-bytes") {
		t.Fatalf("pending response leaked photo bytes: %s", meRaw)
	}
	pendingID, _ := p["id"].(string)

	// Relogin after expiry still sees the pending photo metadata and original target.
	fx.clock.Advance(31 * time.Minute)
	cookie2, csrf2 := fx.session()
	p2 := pendingFor(t, fx, cookie2)
	if p2 == nil || p2["id"] != pendingID || p2["sha256"] != fields["sha256"] || p2["source_ref"] != sourceRef {
		t.Fatalf("pending photo not restored after relogin: %v", p2)
	}

	// R09 search returning a similar single item does not resolve the pending photo.
	searchResp, searchRaw := fx.do(http.MethodPost, "/manage/api/albums/a-photo-rework/photos/search", []byte(`{"limit":10}`), fx.writeHeaders(cookie2, csrf2, map[string]string{
		"Content-Type": "application/json",
	}))
	if searchResp.StatusCode != http.StatusOK || !strings.Contains(string(searchRaw), `"photo_id"`) {
		t.Fatalf("R09 search: %d %s", searchResp.StatusCode, searchRaw)
	}
	if got := pendingFor(t, fx, cookie2); got == nil || got["id"] != pendingID {
		t.Fatalf("R09 search wrongly resolved pending photo: %v", got)
	}

	beforeCore := requestCountMatching(fx, http.MethodPost, path)
	// Different file digest with the same key cannot continue/replace the original operation.
	mismatchFields := photoFieldsFor(img2, sourceRef, summary)
	mismatchBody, mismatchCT := buildPhotoMultipart(t, img2, mismatchFields)
	mResp, mRaw := fx.do(http.MethodPost, "/manage/api/albums/a-photo-rework/photo-versions", mismatchBody, fx.writeHeaders(cookie2, csrf2, map[string]string{
		"Content-Type": mismatchCT, "Idempotency-Key": key,
	}))
	if mResp.StatusCode != http.StatusConflict || !strings.Contains(string(mRaw), "key_conflict") {
		t.Fatalf("different digest same key: %d %s", mResp.StatusCode, mRaw)
	}
	if got := requestCountMatching(fx, http.MethodPost, path); got != beforeCore {
		t.Fatalf("mismatched photo reached Core: %d -> %d", beforeCore, got)
	}
	if got := pendingFor(t, fx, cookie2); got == nil || got["id"] != pendingID || got["sha256"] != fields["sha256"] {
		t.Fatalf("different digest cleared/changed pending: %v", got)
	}
	// Same file with a changed visual summary also cannot continue the original request.
	changedSummaryFields := map[string]string{
		"purpose": "daily", "source_ref": sourceRef, "sha256": fields["sha256"], "visual_summary": "另一个描述",
	}
	changedSummaryBody, changedSummaryCT := buildPhotoMultipart(t, img1, changedSummaryFields)
	cResp, cRaw := fx.do(http.MethodPost, "/manage/api/albums/a-photo-rework/photo-versions", changedSummaryBody, fx.writeHeaders(cookie2, csrf2, map[string]string{
		"Content-Type": changedSummaryCT, "Idempotency-Key": key,
	}))
	if cResp.StatusCode != http.StatusConflict || !strings.Contains(string(cRaw), "key_conflict") {
		t.Fatalf("changed summary same key: %d %s", cResp.StatusCode, cRaw)
	}
	if got := requestCountMatching(fx, http.MethodPost, path); got != beforeCore {
		t.Fatalf("changed-summary photo reached Core: %d -> %d", beforeCore, got)
	}
	// A new key while unknown is also rejected and leaves the pending record intact.
	newKeyBody, newKeyCT := buildPhotoMultipart(t, img1, fields)
	nResp, nRaw := fx.do(http.MethodPost, "/manage/api/albums/a-photo-rework/photo-versions", newKeyBody, fx.writeHeaders(cookie2, csrf2, map[string]string{
		"Content-Type": newKeyCT, "Idempotency-Key": "rework-photo-new-key",
	}))
	if nResp.StatusCode != http.StatusConflict || !strings.Contains(string(nRaw), "pending_operation_exists") {
		t.Fatalf("new photo key while pending: %d %s", nResp.StatusCode, nRaw)
	}
	if got := pendingFor(t, fx, cookie2); got == nil || got["id"] != pendingID {
		t.Fatalf("pending photo lost after rejected keys: %v", got)
	}

	// Re-select the original file (fresh multipart boundary) and retry the original key/fields.
	matchingBody, matchingCT := buildPhotoMultipart(t, img1, fields)
	retryResp, retryRaw := fx.do(http.MethodPost, "/manage/api/albums/a-photo-rework/photo-versions", matchingBody, fx.writeHeaders(cookie2, csrf2, map[string]string{
		"Content-Type": matchingCT, "Idempotency-Key": key,
	}))
	if retryResp.StatusCode != http.StatusCreated && retryResp.StatusCode != http.StatusOK {
		t.Fatalf("matching photo retry: %d %s", retryResp.StatusCode, retryRaw)
	}
	retryData := decodeJSONMap(t, retryRaw)["data"].(map[string]any)
	if retryData["photo_id"] == "" || retryData["version_id"] == "" {
		t.Fatalf("photo retry missing ids: %s", retryRaw)
	}
	_, _, photosAfter, versionsAfter := fx.core.counts()
	if photosAfter != 1 || versionsAfter != 1 {
		t.Fatalf("photo retry duplicated asset: photos=%d versions=%d", photosAfter, versionsAfter)
	}
	p3 := pendingFor(t, fx, cookie2)
	if p3 == nil || p3["result_known"] != true {
		t.Fatalf("pending photo result not recorded: %v", p3)
	}
	ackResp, ackRaw := fx.do(http.MethodPost, "/manage/api/pending/ack", []byte(mustJSON(map[string]any{
		"pending_id": pendingID, "idempotency_key": key,
	})), fx.writeHeaders(cookie2, csrf2, map[string]string{"Content-Type": "application/json"}))
	if ackResp.StatusCode != http.StatusOK {
		t.Fatalf("ack photo: %d %s", ackResp.StatusCode, ackRaw)
	}
	if got := pendingFor(t, fx, cookie2); got != nil {
		t.Fatalf("pending photo not cleared after ack: %v", got)
	}
}

func TestStage2ReworkTargetSpaceValidationMultiSpace(t *testing.T) {
	fx := newStage2Fixture(t)
	fx.core.spaces = []string{testSpaceID, "space-b"}
	fx.core.addCharacter("char-local", "本地角色")
	fx.core.addAlbum("char-local", "a-local", "standalone", "Asia/Shanghai", "本地册")
	fx.core.addCharacterInSpace("space-b", "char-other", "其他空间角色")
	fx.core.addCharacterInSpace("space-b", "char-other-album", "其他空间有册角色")
	fx.core.addAlbum("char-other-album", "a-other", "standalone", "Asia/Shanghai", "其他册")

	cookie, csrf := fx.session()
	me, meRaw := meDataFor(t, fx, cookie)
	charsList, _ := me["characters"].([]any)
	if len(charsList) != 1 {
		t.Fatalf("manage /me must only list fixed-space characters: %s", meRaw)
	}
	if strings.Contains(string(meRaw), "char-other") || strings.Contains(string(meRaw), "a-other") {
		t.Fatalf("manage /me leaked foreign space resources: %s", meRaw)
	}

	body := `{"mode":"standalone","timezone":"Asia/Shanghai"}`
	for _, tc := range []struct{ path, key string }{
		{"/manage/api/characters/char-other/album", "foreign-album-key-1"},
		{"/manage/api/characters/missing-character/album", "missing-album-key-1"},
	} {
		resp, raw := fx.do(http.MethodPut, tc.path, []byte(body), fx.writeHeaders(cookie, csrf, map[string]string{
			"Content-Type": "application/json", "Idempotency-Key": tc.key,
		}))
		if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(raw), "not_found") {
			t.Fatalf("R03 target %s: %d %s", tc.path, resp.StatusCode, raw)
		}
	}
	if n := requestCountMatching(fx, http.MethodPut, "/v2/characters/char-other/album"); n != 0 {
		t.Fatalf("foreign R03 reached Core: %d", n)
	}
	if n := requestCountMatching(fx, http.MethodPut, "/v2/characters/missing-character/album"); n != 0 {
		t.Fatalf("missing R03 reached Core: %d", n)
	}

	img := validTestPNG()
	srcFields := photoFieldsFor(img, "foreign-source-check", "外地照片")
	mpBody, mpCT := buildPhotoMultipart(t, img, srcFields)
	for _, tc := range []struct{ album, key string }{
		{"a-other", "foreign-photo-key-1"},
		{"a-missing", "missing-photo-key-1"},
	} {
		resp, raw := fx.do(http.MethodPost, "/manage/api/albums/"+tc.album+"/photo-versions", mpBody, fx.writeHeaders(cookie, csrf, map[string]string{
			"Content-Type": mpCT, "Idempotency-Key": tc.key,
		}))
		if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(raw), "not_found") {
			t.Fatalf("R07 foreign album %s: %d %s", tc.album, resp.StatusCode, raw)
		}
		if n := requestCountMatching(fx, http.MethodPost, "/v2/albums/"+tc.album+"/photo-versions"); n != 0 {
			t.Fatalf("foreign R07 reached Core for %s: %d", tc.album, n)
		}
	}
	for _, album := range []string{"a-other", "a-missing"} {
		searchResp, searchRaw := fx.do(http.MethodPost, "/manage/api/albums/"+album+"/photos/search", []byte(`{"limit":10}`), fx.writeHeaders(cookie, csrf, map[string]string{
			"Content-Type": "application/json",
		}))
		if searchResp.StatusCode != http.StatusNotFound || strings.Contains(string(searchRaw), `"items"`) {
			t.Fatalf("R09 foreign album %s: %d %s", album, searchResp.StatusCode, searchRaw)
		}
		if n := requestCountMatching(fx, http.MethodPost, "/v2/albums/"+album+"/photos/search"); n != 0 {
			t.Fatalf("foreign R09 reached Core for %s: %d", album, n)
		}
	}
	for _, album := range []string{"a-other", "a-missing"} {
		mediaPath := "/manage/api/albums/" + album + "/photos/v-missing/media"
		mediaResp, mediaRaw := fx.do(http.MethodGet, mediaPath, nil, map[string]string{
			"Cookie": manageCookieName + "=" + cookie,
		})
		if mediaResp.StatusCode != http.StatusNotFound || !strings.HasPrefix(mediaResp.Header.Get("Content-Type"), "application/json") ||
			strings.Contains(string(mediaRaw), "\x89PNG") {
			t.Fatalf("R17 foreign album %s: %d ct=%s body=%s", album, mediaResp.StatusCode, mediaResp.Header.Get("Content-Type"), mediaRaw)
		}
		if n := requestCountMatching(fx, http.MethodGet, "/v2/albums/"+album+"/photos/v-missing/media"); n != 0 {
			t.Fatalf("foreign R17 reached Core for %s: %d", album, n)
		}
	}
	chars, albums, photos, _ := fx.core.counts()
	if chars != 3 || albums != 2 || photos != 0 {
		t.Fatalf("foreign/missing rejects produced writes: chars=%d albums=%d photos=%d", chars, albums, photos)
	}
	if got := pendingFor(t, fx, cookie); got != nil {
		t.Fatalf("rejected foreign requests created pending records: %v", got)
	}

	// Valid operations within the fixed space still work with the multi-space credential.
	fx.core.addCharacter("char-local-new", "本地新角色")
	createResp, createRaw := fx.do(http.MethodPut, "/manage/api/characters/char-local-new/album", []byte(body), fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "local-album-key-1",
	}))
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("local R03 with multi-space credential: %d %s", createResp.StatusCode, createRaw)
	}
	localFields := photoFieldsFor(img, "local-source-check", "本地客厅照片")
	localBody, localCT := buildPhotoMultipart(t, img, localFields)
	importResp, importRaw := fx.do(http.MethodPost, "/manage/api/albums/a-local/photo-versions", localBody, fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": localCT, "Idempotency-Key": "local-photo-key-1",
	}))
	if importResp.StatusCode != http.StatusCreated {
		t.Fatalf("local R07 with multi-space credential: %d %s", importResp.StatusCode, importRaw)
	}
	importData := decodeJSONMap(t, importRaw)["data"].(map[string]any)
	versionID, _ := importData["version_id"].(string)
	if versionID == "" {
		t.Fatalf("local R07 missing version: %s", importRaw)
	}
	searchResp, searchRaw := fx.do(http.MethodPost, "/manage/api/albums/a-local/photos/search", []byte(`{"limit":10}`), fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": "application/json",
	}))
	if searchResp.StatusCode != http.StatusOK || !strings.Contains(string(searchRaw), `"version_id"`) {
		t.Fatalf("local R09 with multi-space credential: %d %s", searchResp.StatusCode, searchRaw)
	}
	mediaResp, mediaRaw := fx.do(http.MethodGet, "/manage/api/albums/a-local/photos/"+versionID+"/media", nil, map[string]string{
		"Cookie": manageCookieName + "=" + cookie,
	})
	if mediaResp.StatusCode != http.StatusOK || string(mediaRaw) != string(img) {
		t.Fatalf("local R17 with multi-space credential: %d bytes=%d", mediaResp.StatusCode, len(mediaRaw))
	}

	// R17 keeps Core's album/version relation check: same fixed-space album,
	// but a version belonging to a different album is still rejected by Core.
	fx.core.addCharacter("char-local-second", "本地第二角色")
	fx.core.addAlbum("char-local-second", "a-local-second", "standalone", "Asia/Shanghai", "第二册")
	crossResp, crossRaw := fx.do(http.MethodGet, "/manage/api/albums/a-local-second/photos/"+versionID+"/media", nil, map[string]string{
		"Cookie": manageCookieName + "=" + cookie,
	})
	if crossResp.StatusCode != http.StatusNotFound || !strings.Contains(string(crossRaw), "not_found") || strings.Contains(string(crossRaw), "\x89PNG") {
		t.Fatalf("R17 album/version relation mismatch: %d %s", crossResp.StatusCode, crossRaw)
	}
	if n := requestCountMatching(fx, http.MethodGet, "/v2/albums/a-local-second/photos/"+versionID+"/media"); n != 1 {
		t.Fatalf("R17 relation check did not reach Core: %d", n)
	}
}
