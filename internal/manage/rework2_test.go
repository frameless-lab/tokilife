package manage

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (fx *stage2Fixture) restart() {
	fx.t.Helper()
	fresh, err := New(&fx.srv.cfg, Options{Now: fx.clock.Now, Logger: newTestLogger(fx.logs)})
	if err != nil {
		fx.t.Fatalf("restart New: %v", err)
	}
	fx.srv = fresh
	fx.holder.Store(fresh.Handler())
}

func ackPendingFor(t *testing.T, fx *stage2Fixture, cookie, csrf string, pending map[string]any) {
	t.Helper()
	body := mustJSON(map[string]any{"pending_id": pending["id"], "idempotency_key": pending["idempotency_key"]})
	resp, raw := fx.do(http.MethodPost, "/manage/api/pending/ack", []byte(body), fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": "application/json",
	}))
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"cleared":true`) {
		t.Fatalf("ack pending: %d %s", resp.StatusCode, raw)
	}
}

func createCharacterForRestartTest(t *testing.T, fx *stage2Fixture, cookie, csrf, name, key string) string {
	t.Helper()
	body := mustJSON(map[string]any{"display_name": name})
	resp, raw := fx.do(http.MethodPost, "/manage/api/characters", []byte(body), fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": key,
	}))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create character: %d %s", resp.StatusCode, raw)
	}
	cid, _ := decodeJSONMap(t, raw)["data"].(map[string]any)["character_id"].(string)
	if cid == "" {
		t.Fatalf("create character missing id: %s", raw)
	}
	p := pendingFor(t, fx, cookie)
	if p == nil {
		t.Fatalf("expected result-known pending before ack")
	}
	ackPendingFor(t, fx, cookie, csrf, p)
	return cid
}

func TestStage2Rework2PendingCharacterSurvivesRestartAndAckPersists(t *testing.T) {
	fx := newStage2Fixture(t)
	cookie1, csrf1 := fx.session()
	const key = "rework2-restart-character"
	body := `{"display_name":"重启后恢复角色"}`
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
	if p1 == nil || p1["idempotency_key"] != key || p1["body"] != body {
		t.Fatalf("pending not persisted before restart: %v", p1)
	}
	rawDisk, err := os.ReadFile(filepath.Join(fx.root, pendingStoreFile))
	if err != nil {
		t.Fatalf("read pending disk file: %v", err)
	}
	assertPendingNoSecrets(t, rawDisk)

	fx.restart()
	cookie2, csrf2 := fx.session()
	p2 := pendingFor(t, fx, cookie2)
	if p2 == nil || p2["id"] != p1["id"] || p2["idempotency_key"] != key || p2["body"] != body {
		t.Fatalf("pending lost after manage restart/relogin: %v (was %v)", p2, p1)
	}
	retryResp, retryRaw := fx.do(http.MethodPost, "/manage/api/characters", []byte(body), fx.writeHeaders(cookie2, csrf2, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": key,
	}))
	if retryResp.StatusCode != http.StatusCreated || retryResp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("retry after restart: %d %s", retryResp.StatusCode, retryRaw)
	}
	cid, _ := decodeJSONMap(t, retryRaw)["data"].(map[string]any)["character_id"].(string)
	chars, _, _, _ := fx.core.counts()
	if chars != 1 || cid == "" {
		t.Fatalf("restart retry duplicated or lost character: chars=%d cid=%q", chars, cid)
	}
	p3 := pendingFor(t, fx, cookie2)
	if p3 == nil || p3["result_known"] != true {
		t.Fatalf("result-known pending not persisted after Core replay: %v", p3)
	}
	ackPendingFor(t, fx, cookie2, csrf2, p3)
	if p4 := pendingFor(t, fx, cookie2); p4 != nil {
		t.Fatalf("pending not cleared by ack: %v", p4)
	}

	// The acknowledged result stays cleared across a second restart and the next
	// independent operation can be submitted.
	fx.restart()
	cookie3, csrf3 := fx.session()
	if p5 := pendingFor(t, fx, cookie3); p5 != nil {
		t.Fatalf("acknowledged pending reappeared after restart: %v", p5)
	}
	nextResp, nextRaw := fx.do(http.MethodPost, "/manage/api/characters", []byte(`{"display_name":"下一项独立操作"}`), fx.writeHeaders(cookie3, csrf3, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "rework2-restart-followup",
	}))
	if nextResp.StatusCode != http.StatusCreated {
		t.Fatalf("next independent operation after acknowledged restart: %d %s", nextResp.StatusCode, nextRaw)
	}
	chars, _, _, _ = fx.core.counts()
	if chars != 2 {
		t.Fatalf("expected two characters after independent follow-up, got %d", chars)
	}
}

func TestStage2Rework2AlbumAndPhotoPendingSurviveRestart(t *testing.T) {
	fx := newStage2Fixture(t)
	cookie1, csrf1 := fx.session()
	cid := createCharacterForRestartTest(t, fx, cookie1, csrf1, "重启建册角色", "rework2-restart-char-base")

	const albumKey = "rework2-restart-album"
	albumBody := `{"mode":"upstream","timezone":"Asia/Shanghai"}`
	albumPath := "/v2/characters/" + cid + "/album"
	fx.core.mu.Lock()
	fx.core.dropAfter["PUT "+albumPath] = 1
	fx.core.mu.Unlock()
	resp, raw := fx.do(http.MethodPut, "/manage/api/characters/"+cid+"/album", []byte(albumBody), fx.writeHeaders(cookie1, csrf1, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": albumKey,
	}))
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("lost response album: %d %s", resp.StatusCode, raw)
	}
	pa := pendingFor(t, fx, cookie1)
	if pa == nil || pa["stage"] != "album" || pa["idempotency_key"] != albumKey || pa["character_id"] != cid || pa["body"] != albumBody {
		t.Fatalf("album pending not persisted: %v", pa)
	}
	fx.restart()
	cookie2, csrf2 := fx.session()
	pa2 := pendingFor(t, fx, cookie2)
	if pa2 == nil || pa2["id"] != pa["id"] || pa2["idempotency_key"] != albumKey || pa2["body"] != albumBody {
		t.Fatalf("album pending lost after restart: %v", pa2)
	}
	retryAlbum, retryAlbumRaw := fx.do(http.MethodPut, "/manage/api/characters/"+cid+"/album", []byte(albumBody), fx.writeHeaders(cookie2, csrf2, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": albumKey,
	}))
	if retryAlbum.StatusCode != http.StatusCreated || retryAlbum.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("album retry after restart: %d %s", retryAlbum.StatusCode, retryAlbumRaw)
	}
	aid, _ := decodeJSONMap(t, retryAlbumRaw)["data"].(map[string]any)["album_id"].(string)
	if aid == "" {
		t.Fatalf("album retry missing album_id: %s", retryAlbumRaw)
	}
	foundAlbumCore := false
	for _, req := range fx.core.snapshotRequests() {
		if req.method == http.MethodPut && req.path == albumPath && req.idempotencyKey == albumKey {
			if req.ifNoneMatch != "*" || req.body != albumBody {
				t.Fatalf("album retry lost original precondition/body: %+v", req)
			}
			foundAlbumCore = true
		}
	}
	if !foundAlbumCore {
		t.Fatalf("no Core album request with original key after restart")
	}
	_, albums, _, _ := fx.core.counts()
	if albums != 1 {
		t.Fatalf("album restart duplicated album: %d", albums)
	}
	pa3 := pendingFor(t, fx, cookie2)
	if pa3 == nil || pa3["result_known"] != true {
		t.Fatalf("album result-known pending not persisted: %v", pa3)
	}
	ackPendingFor(t, fx, cookie2, csrf2, pa3)

	// R07 response loss followed by manage restart, then re-selecting the original
	// file using the original key/source_ref/summary restores the same IDs.
	fileBytes := validTestPNG()
	fields := photoFieldsFor(fileBytes, "restart-photo-source", "重启后重选原文件")
	photoKey := "rework2-restart-photo"
	photoPath := "/v2/albums/" + aid + "/photo-versions"
	fx.core.mu.Lock()
	fx.core.dropAfter["POST "+photoPath] = 1
	fx.core.mu.Unlock()
	multipartBody, contentType := buildPhotoMultipart(t, fileBytes, fields)
	resp, raw = fx.do(http.MethodPost, "/manage/api/albums/"+aid+"/photo-versions", multipartBody, fx.writeHeaders(cookie2, csrf2, map[string]string{
		"Content-Type": contentType, "Idempotency-Key": photoKey,
	}))
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("lost response photo: %d %s", resp.StatusCode, raw)
	}
	pp := pendingFor(t, fx, cookie2)
	if pp == nil || pp["stage"] != "photo" || pp["idempotency_key"] != photoKey || pp["album_id"] != aid || pp["source_ref"] != fields["source_ref"] || pp["sha256"] != fields["sha256"] {
		t.Fatalf("photo pending not persisted: %v", pp)
	}
	ppRaw, _ := json.Marshal(pp)
	assertPendingNoSecrets(t, ppRaw)
	if strings.Contains(string(ppRaw), "stage2-test-png-bytes") {
		t.Fatalf("photo pending leaked file bytes: %s", ppRaw)
	}
	fx.restart()
	cookie3, csrf3 := fx.session()
	pp2 := pendingFor(t, fx, cookie3)
	if pp2 == nil || pp2["id"] != pp["id"] || pp2["idempotency_key"] != photoKey || pp2["sha256"] != fields["sha256"] {
		t.Fatalf("photo pending lost after restart: %v", pp2)
	}
	retryMultipart, retryContentType := buildPhotoMultipart(t, fileBytes, fields)
	retryPhoto, retryPhotoRaw := fx.do(http.MethodPost, "/manage/api/albums/"+aid+"/photo-versions", retryMultipart, fx.writeHeaders(cookie3, csrf3, map[string]string{
		"Content-Type": retryContentType, "Idempotency-Key": photoKey,
	}))
	if retryPhoto.StatusCode != http.StatusCreated || retryPhoto.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("photo retry after restart: %d %s", retryPhoto.StatusCode, retryPhotoRaw)
	}
	photoData, _ := decodeJSONMap(t, retryPhotoRaw)["data"].(map[string]any)
	pid, _ := photoData["photo_id"].(string)
	vid, _ := photoData["version_id"].(string)
	if pid == "" || vid == "" {
		t.Fatalf("photo retry missing ids: %s", retryPhotoRaw)
	}
	_, _, photos, _ := fx.core.counts()
	if photos != 1 {
		t.Fatalf("photo restart duplicated asset/version: %d", photos)
	}
	pp3 := pendingFor(t, fx, cookie3)
	if pp3 == nil || pp3["result_known"] != true {
		t.Fatalf("photo result-known pending not persisted: %v", pp3)
	}
	ackPendingFor(t, fx, cookie3, csrf3, pp3)

	fx.restart()
	cookie4, _ := fx.session()
	if p := pendingFor(t, fx, cookie4); p != nil {
		t.Fatalf("photo pending remained after ack and restart: %v", p)
	}
}

func TestStage2Rework2PendingSaveAndReadFailuresFailClosed(t *testing.T) {
	fx := newStage2Fixture(t)
	cookie, csrf := fx.session()
	pendingPath := filepath.Join(fx.root, pendingStoreFile)

	// Read failure: malformed pending state must surface as retryable failure,
	// not as an empty pending list, and must prevent any new Core write.
	if err := os.WriteFile(pendingPath, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	meResp, meRaw := fx.do(http.MethodGet, "/manage/api/me", nil, map[string]string{"Cookie": manageCookieName + "=" + cookie})
	if meResp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(meRaw), "pending_store_unavailable") {
		t.Fatalf("read-corrupt /me: %d %s", meResp.StatusCode, meRaw)
	}
	body := []byte(`{"display_name":"保存失败不得写Core"}`)
	beforeCore := requestCountMatching(fx, http.MethodPost, "/v2/characters")
	writeResp, writeRaw := fx.do(http.MethodPost, "/manage/api/characters", body, fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "rework2-corrupt-key",
	}))
	if writeResp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(writeRaw), "pending_store_unavailable") {
		t.Fatalf("write with corrupt store: %d %s", writeResp.StatusCode, writeRaw)
	}
	if got := requestCountMatching(fx, http.MethodPost, "/v2/characters"); got != beforeCore {
		t.Fatalf("corrupt pending store still reached Core: %d -> %d", beforeCore, got)
	}
	if raw, _ := os.ReadFile(pendingPath); string(raw) != "{not-json" {
		t.Fatalf("read failure overwrote pending file: %q", raw)
	}
	if err := os.Remove(pendingPath); err != nil {
		t.Fatal(err)
	}

	// Write failure: if the pending record cannot be durably saved, no Core
	// write may be sent; after recovery the same request can proceed once.
	if err := os.Mkdir(pendingPath, 0o700); err != nil {
		t.Fatal(err)
	}
	writeResp, writeRaw = fx.do(http.MethodPost, "/manage/api/characters", body, fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "rework2-save-fail-key",
	}))
	if writeResp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(writeRaw), "pending_store_unavailable") {
		t.Fatalf("write with unwritable store: %d %s", writeResp.StatusCode, writeRaw)
	}
	if got := requestCountMatching(fx, http.MethodPost, "/v2/characters"); got != beforeCore {
		t.Fatalf("save failure still reached Core: %d -> %d", beforeCore, got)
	}
	if chars, _, _, _ := fx.core.counts(); chars != 0 {
		t.Fatalf("save failure created Core character: %d", chars)
	}
	if err := os.Remove(pendingPath); err != nil {
		t.Fatal(err)
	}
	okResp, okRaw := fx.do(http.MethodPost, "/manage/api/characters", body, fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "rework2-save-fail-key",
	}))
	if okResp.StatusCode != http.StatusCreated {
		t.Fatalf("retry after store recovery: %d %s", okResp.StatusCode, okRaw)
	}
	if chars, _, _, _ := fx.core.counts(); chars != 1 {
		t.Fatalf("store recovery retry expected one character, got %d", chars)
	}
}

func TestStage2Rework2PersistedPendingScopedToInstallAndSpace(t *testing.T) {
	const (
		otherInstanceID = "rework2-other-instance"
		otherSecret     = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
		otherSpace      = "space-b"
	)
	fx := newStage2FixtureWithInstallations(t, []Installation{
		{InstanceID: testInstanceID, SpaceID: testSpaceID, InstanceSecret: testInstanceSecret, CoreBaseURL: ""},
		{InstanceID: otherInstanceID, SpaceID: otherSpace, InstanceSecret: otherSecret, CoreBaseURL: ""},
	})
	fx.core.mu.Lock()
	fx.core.spaces = []string{testSpaceID, otherSpace}
	fx.core.mu.Unlock()
	cookieA, csrfA := fx.session()
	const key = "rework2-space-scope-key"
	body := `{"display_name":"仅原安装空间待核"}`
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

	// Restart into the same installation/space recovers; a server configured
	// for another fixed space using the same pending file cannot see or clear it.
	fx.restart()
	cookieA2, csrfA2 := fx.session()
	pA2 := pendingFor(t, fx, cookieA2)
	if pA2 == nil || pA2["id"] != pA["id"] {
		t.Fatalf("A pending lost after restart: %v", pA2)
	}
	const tokenB = "tok-rework2-space-b-manager"
	fx.core.mu.Lock()
	fx.core.extraManagerTokens[tokenB] = otherSpace
	fx.core.mu.Unlock()
	managerFileB := filepath.Join(fx.root, "v2_manager_b.local.json")
	writeJSON(t, managerFileB, map[string]any{
		"manager_id": testManagerID, "space_id": otherSpace,
		"token_env": "TEST_MANAGE_MANAGER_TOKEN", "token": tokenB,
	})
	cfgB := fx.srv.cfg
	cfgB.SpaceID = otherSpace
	cfgB.ManagerCredentialFile = managerFileB
	srvB, err := New(&cfgB, Options{Now: fx.clock.Now, Logger: newTestLogger(fx.logs)})
	if err != nil {
		t.Fatalf("New space-b server: %v", err)
	}
	fx.holder.Store(srvB.Handler())
	cookieB, csrfB := fx.sessionForSpace(otherInstanceID, otherSecret, otherSpace)
	if pB := pendingFor(t, fx, cookieB); pB != nil {
		t.Fatalf("pending leaked to other space/installation: %v", pB)
	}
	ackB, ackBRaw := fx.do(http.MethodPost, "/manage/api/pending/ack", []byte(mustJSON(map[string]any{
		"pending_id": pA["id"], "idempotency_key": key,
	})), fx.writeHeaders(cookieB, csrfB, map[string]string{"Content-Type": "application/json"}))
	if ackB.StatusCode != http.StatusOK || !strings.Contains(string(ackBRaw), `"cleared":false`) {
		t.Fatalf("other space ack: %d %s", ackB.StatusCode, ackBRaw)
	}
	fx.holder.Store(fx.srv.Handler())
	if pStill := pendingFor(t, fx, cookieA2); pStill == nil || pStill["id"] != pA["id"] {
		t.Fatalf("other space ack cleared original pending: %v", pStill)
	}
	retryResp, retryRaw := fx.do(http.MethodPost, "/manage/api/characters", []byte(body), fx.writeHeaders(cookieA2, csrfA2, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": key,
	}))
	if retryResp.StatusCode != http.StatusCreated || retryResp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("original installation/space retry: %d %s", retryResp.StatusCode, retryRaw)
	}
}
