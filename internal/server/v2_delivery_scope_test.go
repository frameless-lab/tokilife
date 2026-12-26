package server

import "testing"

// TestV2R10ToR13RequireDeliveryScope covers the regression where an active
// binding with empty or import-only scopes could still create deliveries,
// list them, fetch media and report outcomes. Delivery routes require an
// explicit deliver/share grant; read-only ["read"] is not enough.
func TestV2R10ToR13RequireDeliveryScope(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	clock := useFakeClock(e, base)
	cid, albumID := e.createAlbumCID(tokOwnerA, "scope-create", "小蓝")
	rev := e.updateAlbumSharing(tokOwnerA, cid, "scope-limits", 1, true, 5, 35, 3, 120)
	v1, sha1, img1 := e.uploadDailyAsset(albumID, "scope-up1", "src:scope-1", "照片一", 21, 31, 41)
	v2, sha2, img2 := e.uploadDailyAsset(albumID, "scope-up2", "src:scope-2", "照片二", 22, 32, 42)

	readBinding, _ := e.bindHostVia(tokOwnerA, "scope-bind-read", []map[string]any{
		{"album_id": albumID, "scopes": `["read"]`, "is_default": true},
	})
	_ = readBinding
	importBinding := e.bindHostToken(tokHost2, tokOwnerA, "scope-bind-import", []map[string]any{
		{"album_id": albumID, "scopes": `["import"]`, "is_default": true},
	})

	assertForbiddenAll := func(name, token string) {
		t.Helper()
		deliveryID := "d-missing"
		if r, o := e.createDelivery(albumID, token, name+"-r10", deliveryCreateBody(v1, "daily", "sess-1", "", rev)); r.StatusCode != 403 || errCode(o) != "forbidden" {
			t.Fatalf("%s R10 = %d %v, want 403 forbidden", name, r.StatusCode, o)
		}
		if r, o := e.do("GET", "/v2/albums/"+albumID+"/deliveries?state=all", token, "", nil); r.StatusCode != 403 || errCode(o) != "forbidden" {
			t.Fatalf("%s R11 = %d %v, want 403 forbidden", name, r.StatusCode, o)
		}
		if status, _, _, _ := e.downloadDeliveryMedia(albumID, deliveryID, token); status != 403 {
			t.Fatalf("%s R12 = %d, want 403", name, status)
		}
		if r, o := e.reportOutcome(albumID, deliveryID, token, name+"-r13",
			outcomeBody("released", "sess-1", "", "", "", "session_disposed", rfcOfMs(base+1000))); r.StatusCode != 403 || errCode(o) != "forbidden" {
			t.Fatalf("%s R13 = %d %v, want 403 forbidden", name, r.StatusCode, o)
		}
	}

	// Read-only and import-only bindings are live but cannot touch delivery.
	assertForbiddenAll("read-only", tokHost)
	assertForbiddenAll("import-only", tokHost2)

	// Empty scope sets also stay forbidden on every delivery entry.
	e.replaceGrants(tokOwnerA, readBinding, "scope-empty", []map[string]any{
		{"album_id": albumID, "scopes": `[]`, "is_default": true},
	})
	assertForbiddenAll("empty-scopes", tokHost)

	// Explicit read+deliver allows R10-R13.
	e.replaceGrants(tokOwnerA, readBinding, "scope-deliver", []map[string]any{
		{"album_id": albumID, "scopes": `["read","deliver"]`, "is_default": true},
	})
	createBody := deliveryCreateBody(v1, "daily", "sess-1", "", rev)
	createResp, createOut := e.createDelivery(albumID, tokHost, "scope-deliver-k1", createBody)
	if createResp.StatusCode != 201 {
		t.Fatalf("deliver R10 = %d %v", createResp.StatusCode, createOut)
	}
	d1 := e.data(createResp, createOut)["delivery_id"].(string)
	if r, o := e.do("GET", "/v2/albums/"+albumID+"/deliveries?state=all", tokHost, "", nil); r.StatusCode != 200 {
		t.Fatalf("deliver R11 = %d %v", r.StatusCode, o)
	}
	if status, _, raw, _ := e.downloadDeliveryMedia(albumID, d1, tokHost); status != 200 || string(raw) != string(img1) {
		t.Fatalf("deliver R12 = %d len=%d", status, len(raw))
	}
	if r, o := e.reportOutcome(albumID, d1, tokHost, "scope-deliver-o1",
		outcomeBody("handed_off", "sess-1", sha1, v1, "msg-1", "", rfcOfMs(base+1000))); r.StatusCode != 200 || e.data(r, o)["status"] != "handed_off" {
		t.Fatalf("deliver R13 = %d %v", r.StatusCode, o)
	}
	replayResp, replayOut := e.createDelivery(albumID, tokHost, "scope-deliver-k1", createBody)
	if replayResp.StatusCode != 201 || replayResp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("deliver R10 replay = %d hdr=%q %v", replayResp.StatusCode, replayResp.Header.Get("Idempotency-Replayed"), replayOut)
	}

	// Permission downgrade must block replay and media/outcome access too.
	e.replaceGrants(tokOwnerA, readBinding, "scope-downgrade-read", []map[string]any{
		{"album_id": albumID, "scopes": `["read"]`, "is_default": true},
	})
	if r, o := e.createDelivery(albumID, tokHost, "scope-deliver-k1", createBody); r.StatusCode != 403 || errCode(o) != "forbidden" {
		t.Fatalf("downgraded R10 replay = %d %v, want 403 forbidden", r.StatusCode, o)
	}
	if r, o := e.do("GET", "/v2/albums/"+albumID+"/deliveries?state=all", tokHost, "", nil); r.StatusCode != 403 || errCode(o) != "forbidden" {
		t.Fatalf("downgraded R11 = %d %v", r.StatusCode, o)
	}
	if status, _, _, _ := e.downloadDeliveryMedia(albumID, d1, tokHost); status != 403 {
		t.Fatalf("downgraded R12 = %d, want 403", status)
	}
	if r, o := e.reportOutcome(albumID, d1, tokHost, "scope-deliver-o2",
		outcomeBody("confirmed", "sess-1", sha1, v1, "chan-1", "", rfcOfMs(base+2000))); r.StatusCode != 403 || errCode(o) != "forbidden" {
		t.Fatalf("downgraded R13 = %d %v", r.StatusCode, o)
	}

	// An explicit share scope also authorizes delivery.
	e.replaceGrants(tokOwnerA, importBinding, "scope-share", []map[string]any{
		{"album_id": albumID, "scopes": `["share"]`, "is_default": true},
	})
	clock.Store(base + 1000)
	shareResp, shareOut := e.createDelivery(albumID, tokHost2, "scope-share-k2", deliveryCreateBody(v2, "daily", "sess-2", "", rev))
	if shareResp.StatusCode != 201 {
		t.Fatalf("share R10 = %d %v", shareResp.StatusCode, shareOut)
	}
	d2 := e.data(shareResp, shareOut)["delivery_id"].(string)
	if status, _, raw, _ := e.downloadDeliveryMedia(albumID, d2, tokHost2); status != 200 || string(raw) != string(img2) {
		t.Fatalf("share R12 = %d len=%d", status, len(raw))
	}
	if r, o := e.reportOutcome(albumID, d2, tokHost2, "scope-share-o2",
		outcomeBody("released", "sess-2", "", "", "", "session_disposed", rfcOfMs(base+3000))); r.StatusCode != 200 || e.data(r, o)["status"] != "released" {
		t.Fatalf("share R13 = %d %v", r.StatusCode, o)
	}
	_ = sha2
}
