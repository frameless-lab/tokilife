package server

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"time"
)

func useFakeClock(e *v2TestEnv, startMs int64) *atomic.Int64 {
	clock := &atomic.Int64{}
	clock.Store(startMs)
	e.srv.v2.setNowMsFn(clock.Load)
	return clock
}

func rfcOfMs(ms int64) string {
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func deliverySharingBody(enabled bool, dailyLimit, dailyWin, tryLimit, tryWin int) map[string]any {
	return map[string]any{
		"sharing": map[string]any{
			"enabled":               enabled,
			"daily_limit":           dailyLimit,
			"daily_window_minutes":  dailyWin,
			"try_on_limit":          tryLimit,
			"try_on_window_minutes": tryWin,
		},
		"generation": map[string]any{"agent_enabled": false},
	}
}

func (e *v2TestEnv) updateAlbumSharing(token, cid, key string, expectedRev int64,
	enabled bool, dailyLimit, dailyWin, tryLimit, tryWin int) int64 {
	e.t.Helper()
	body := deliverySharingBody(enabled, dailyLimit, dailyWin, tryLimit, tryWin)
	req := e.albumRequest("PUT", "/v2/characters/"+cid+"/album", token, key, body)
	req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, expectedRev))
	resp, out := e.doReq(req)
	if resp.StatusCode != 200 {
		e.t.Fatalf("update album sharing = %d %v", resp.StatusCode, out)
	}
	rev := e.data(resp, out)["revision"].(float64)
	return int64(rev)
}

func (e *v2TestEnv) uploadDailyAsset(albumID, key, source, summary string, r, g, b byte) (versionID, sha string, img []byte) {
	e.t.Helper()
	img = makePNGFor(e.t, 16, 16, r, g, b)
	sha = sha256HexBytes(img)
	resp, out := e.importDaily(albumID, tokOwnerA, key, source, summary, img)
	if resp.StatusCode != 201 {
		e.t.Fatalf("import daily %s = %d %v", source, resp.StatusCode, out)
	}
	versionID = e.data(resp, out)["version_id"].(string)
	return versionID, sha, img
}

func (e *v2TestEnv) uploadTryOnAsset(albumID, key, source, outfit string, r, g, b byte) (versionID, sha string, img []byte) {
	e.t.Helper()
	img = makePNGFor(e.t, 16, 16, r, g, b)
	sha = sha256HexBytes(img)
	fields := map[string]any{
		"source_ref": source, "purpose": "try_on", "outfit_id": outfit,
		"sha256": sha, "visual_summary": "试穿 " + outfit, "view": "mirror",
	}
	resp, out := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, key, fields, img)
	if resp.StatusCode != 201 {
		e.t.Fatalf("import try_on %s = %d %v", source, resp.StatusCode, out)
	}
	versionID = e.data(resp, out)["version_id"].(string)
	return versionID, sha, img
}

func (e *v2TestEnv) replaceDailyAsset(albumID, key, source, summary, oldVersion string, r, g, b byte) (versionID, sha string, img []byte) {
	e.t.Helper()
	img = makePNGFor(e.t, 16, 16, r, g, b)
	sha = sha256HexBytes(img)
	fields := dailyUploadFields(img, source, summary)
	fields["replace_version_id"] = oldVersion
	resp, out := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, key, fields, img)
	if resp.StatusCode != 201 {
		e.t.Fatalf("replace daily %s = %d %v", source, resp.StatusCode, out)
	}
	versionID = e.data(resp, out)["version_id"].(string)
	return versionID, sha, img
}

func (e *v2TestEnv) bindDeliveryHost(hostToken, adminToken, key, albumID string) string {
	e.t.Helper()
	grants := []map[string]any{{"album_id": albumID, "scopes": `["read","deliver"]`, "is_default": true}}
	if hostToken == tokHost {
		bindingID, _ := e.bindHostVia(adminToken, key, grants)
		return bindingID
	}
	return e.bindHostToken(hostToken, adminToken, key, grants)
}

func deliveryCreateBody(versionID, kind, sessionRef string, sourceDeliveryID string, expectedRev int64) map[string]any {
	body := map[string]any{"version_id": versionID, "kind": kind}
	if sessionRef != "" {
		body["session_ref"] = sessionRef
	}
	if sourceDeliveryID != "" {
		body["source_delivery_id"] = sourceDeliveryID
	}
	if expectedRev > 0 {
		body["expected_context_revision"] = expectedRev
	}
	return body
}

func (e *v2TestEnv) createDelivery(albumID, token, key string, body map[string]any) (*http.Response, map[string]any) {
	e.t.Helper()
	return e.do("POST", "/v2/albums/"+albumID+"/deliveries", token, key, body)
}

func (e *v2TestEnv) mustCreateDelivery(albumID, token, key string, body map[string]any) string {
	e.t.Helper()
	resp, out := e.createDelivery(albumID, token, key, body)
	if resp.StatusCode != 201 {
		e.t.Fatalf("create delivery %s = %d %v", key, resp.StatusCode, out)
	}
	id, _ := e.data(resp, out)["delivery_id"].(string)
	if id == "" {
		e.t.Fatalf("create delivery missing id: %v", out)
	}
	return id
}

func outcomeBody(outcome, sessionRef, attachmentSHA, versionID, messageRef, reason, observedAt string) map[string]any {
	ev := map[string]any{}
	if sessionRef != "" {
		ev["session_ref"] = sessionRef
	}
	if attachmentSHA != "" {
		ev["attachment_sha256"] = attachmentSHA
	}
	if versionID != "" {
		ev["version_id"] = versionID
	}
	if messageRef != "" {
		ev["message_ref"] = messageRef
	}
	if reason != "" {
		ev["reason"] = reason
	}
	return map[string]any{"outcome": outcome, "evidence": ev, "observed_at": observedAt}
}

func (e *v2TestEnv) reportOutcome(albumID, deliveryID, token, key string, body map[string]any) (*http.Response, map[string]any) {
	e.t.Helper()
	return e.do("POST", "/v2/albums/"+albumID+"/deliveries/"+deliveryID+"/outcomes", token, key, body)
}

func (e *v2TestEnv) mustOutcome(albumID, deliveryID, token, key string, body map[string]any) map[string]any {
	e.t.Helper()
	resp, out := e.reportOutcome(albumID, deliveryID, token, key, body)
	if resp.StatusCode != 200 {
		e.t.Fatalf("outcome %s = %d %v", key, resp.StatusCode, out)
	}
	return e.data(resp, out)
}

func (e *v2TestEnv) deliveryItem(albumID, token, deliveryID string) map[string]any {
	e.t.Helper()
	resp, out := e.do("GET", "/v2/albums/"+albumID+"/deliveries?delivery_id="+deliveryID+"&state=all", token, "", nil)
	if resp.StatusCode != 200 {
		e.t.Fatalf("get delivery %s = %d %v", deliveryID, resp.StatusCode, out)
	}
	items := e.data(resp, out)["items"].([]any)
	if len(items) == 0 {
		e.t.Fatalf("delivery %s not returned", deliveryID)
	}
	return items[0].(map[string]any)
}

func (e *v2TestEnv) albumUsageData(cid string) map[string]any {
	e.t.Helper()
	resp, out := e.do("GET", "/v2/characters/"+cid+"/album?day=2026-12-16", tokOwnerA, "", nil)
	if resp.StatusCode != 200 {
		e.t.Fatalf("usage = %d %v", resp.StatusCode, out)
	}
	return e.data(resp, out)["usage"].(map[string]any)
}

func (e *v2TestEnv) downloadDeliveryMedia(albumID, deliveryID, token string) (int, string, []byte, http.Header) {
	e.t.Helper()
	resp, raw := e.rawRequest("GET", "/v2/albums/"+albumID+"/deliveries/"+deliveryID+"/media", token, nil, "", nil)
	return resp.StatusCode, resp.Header.Get("Content-Type"), raw, resp.Header
}

func (e *v2TestEnv) recallDelivery(albumID, token, deliveryID string) map[string]any {
	e.t.Helper()
	resp, out := e.do("POST", "/v2/albums/"+albumID+"/photos/search", token, "", map[string]any{
		"recall": map[string]any{"delivery_id": deliveryID},
	})
	if resp.StatusCode != 200 {
		e.t.Fatalf("recall delivery %s = %d %v", deliveryID, resp.StatusCode, out)
	}
	data := e.data(resp, out)
	items := data["items"].([]any)
	if len(items) == 0 {
		e.t.Fatalf("recall delivery %s returned empty: %v", deliveryID, out)
	}
	return items[0].(map[string]any)
}
