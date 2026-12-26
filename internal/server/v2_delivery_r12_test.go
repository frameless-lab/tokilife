package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"os"
	"testing"
	"time"
)

func TestV2R12MediaAuthorizationLeasePauseRevokeImmutable(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	clock := useFakeClock(e, base)
	cid, albumID := e.createAlbumCID(tokOwnerA, "d-r12", "小蓝")
	e.updateAlbumSharing(tokOwnerA, cid, "d-r12-limits", 1, true, 20, 35, 3, 120)

	v1, sha1, img1 := e.uploadDailyAsset(albumID, "d-r12-up1", "src:r12-1", "照片1", 21, 31, 41)
	v2, _, _ := e.uploadDailyAsset(albumID, "d-r12-up2", "src:r12-2", "照片2", 22, 32, 42)
	v3, _, _ := e.uploadDailyAsset(albumID, "d-r12-up3", "src:r12-3", "照片3", 23, 33, 43)

	// Unbound host refused before touching delivery.
	if st, _, _, _ := e.downloadDeliveryMedia(albumID, "d-any", tokHost); st != 403 {
		t.Fatalf("unbound R12 = %d, want 403", st)
	}
	binding1 := e.bindDeliveryHost(tokHost, tokOwnerA, "d-r12-bind1", albumID)
	_ = e.bindDeliveryHost(tokHost2, tokOwnerA, "d-r12-bind2", albumID)

	d1 := e.mustCreateDelivery(albumID, tokHost, "r12-k1", deliveryCreateBody(v1, "daily", "sess-1", "", 2))
	dOther := e.mustCreateDelivery(albumID, tokHost2, "r12-kH", deliveryCreateBody(v2, "daily", "sess-h", "", 2))

	// Valid reservation: original host gets exact immutable bytes and digest headers.
	st, ct, body, hdr := e.downloadDeliveryMedia(albumID, d1, tokHost)
	sum := sha256.Sum256(img1)
	if st != 200 || ct != "image/png" || !bytes.Equal(body, img1) {
		t.Fatalf("R12 media = %d %q len=%d", st, ct, len(body))
	}
	if hdr.Get("X-Content-SHA256") != sha1 || hdr.Get("Digest") != "sha-256="+base64.StdEncoding.EncodeToString(sum[:]) {
		t.Fatalf("R12 digest headers = %v", hdr)
	}
	if hdr.Get("Cache-Control") != "private, no-store" || hdr.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("R12 cache/type headers = %v", hdr)
	}
	// Repeated reads do not confirm delivery or mutate any row.
	rowBefore, _ := e.srv.v2.store.GetDeliveryInAlbum(spaceA, albumID, d1)
	opsBefore := countTable(t, e, "operations")
	delBefore := countTable(t, e, "deliveries")
	st2, _, body2, _ := e.downloadDeliveryMedia(albumID, d1, tokHost)
	rowAfter, _ := e.srv.v2.store.GetDeliveryInAlbum(spaceA, albumID, d1)
	if st2 != 200 || !bytes.Equal(body2, img1) || rowAfter.Status != "reserved" ||
		rowAfter.UpdatedMs != rowBefore.UpdatedMs || rowAfter.HandedOffMs.Valid || rowAfter.ConfirmedMs.Valid {
		t.Fatalf("R12 repeated read mutated delivery: before=%+v after=%+v", rowBefore, rowAfter)
	}
	if countTable(t, e, "operations") != opsBefore || countTable(t, e, "deliveries") != delBefore {
		t.Fatalf("R12 reads had side effects")
	}
	usage := e.albumUsageData(cid)
	dailyWin := usage["share_windows"].(map[string]any)["daily"].(map[string]any)
	if dailyWin["used"] != float64(2) || dailyWin["effective_deliveries"] != float64(0) {
		t.Fatalf("R12 read changed usage: %v", dailyWin)
	}
	searchResp, searchOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"must": map[string]any{"keywords": []string{"照片1"}}, "limit": 10,
	})
	if searchResp.StatusCode != 200 {
		t.Fatalf("search after R12 = %d %v", searchResp.StatusCode, searchOut)
	}
	for _, raw := range e.data(searchResp, searchOut)["items"].([]any) {
		it := raw.(map[string]any)
		if it["version_id"] == v1 && it["history"] != "unknown" {
			t.Fatalf("R12 read changed R09 history: %v", it)
		}
	}

	// Authorization: admin, legacy, other binding, wrong album.
	if st, _, _, _ := e.downloadDeliveryMedia(albumID, d1, tokOwnerA); st != 403 {
		t.Fatalf("admin R12 = %d, want 403", st)
	}
	if st, _, _, _ := e.downloadDeliveryMedia(albumID, d1, tokLegacyOwnerA); st != 403 {
		t.Fatalf("legacy R12 = %d, want 403", st)
	}
	if st, _, _, _ := e.downloadDeliveryMedia(albumID, d1, ""); st != 401 {
		t.Fatalf("anonymous R12 = %d, want 401", st)
	}
	if st, _, _, _ := e.downloadDeliveryMedia(albumID, d1, tokHost2); st != 404 {
		t.Fatalf("other host R12 = %d, want 404", st)
	}
	if st, _, _, _ := e.downloadDeliveryMedia(albumID, dOther, tokHost); st != 404 {
		t.Fatalf("other binding delivery R12 = %d, want 404", st)
	}
	if st, _, _, _ := e.downloadDeliveryMedia("album-missing", d1, tokHost); st != 404 {
		t.Fatalf("wrong album R12 = %d, want 404", st)
	}

	// Pause stops new pending media fetch.
	dPause := e.mustCreateDelivery(albumID, tokHost, "r12-kpause", deliveryCreateBody(v3, "daily", "sess-1", "", 2))
	rev := e.updateAlbumSharing(tokOwnerA, cid, "r12-pause", 2, false, 20, 35, 3, 120)
	if st, _, _, _ := e.downloadDeliveryMedia(albumID, dPause, tokHost); st != 409 {
		t.Fatalf("paused R12 = %d, want 409", st)
	}
	e.updateAlbumSharing(tokOwnerA, cid, "r12-resume", rev, true, 20, 35, 3, 120)

	// Unknown outcome ends the reserved permit even while the lease is active.
	e.mustOutcome(albumID, dPause, tokHost, "r12-opause", outcomeBody("unknown", "sess-1", "", "", "", "timeout", rfcOfMs(base+1000)))
	if st, _, _, _ := e.downloadDeliveryMedia(albumID, dPause, tokHost); st != 410 {
		t.Fatalf("unknown delivery R12 = %d, want 410", st)
	}

	// Revoked photo version cannot be served through an already-issued permit.
	vRev, _, _ := e.uploadDailyAsset(albumID, "d-r12-uprev", "src:r12-rev", "待撤销照片", 25, 35, 45)
	dRev := e.mustCreateDelivery(albumID, tokHost, "r12-krev", deliveryCreateBody(vRev, "daily", "sess-1", "", 4))
	revReq := e.albumRequest("DELETE", "/v2/albums/"+albumID+"/photos/"+vRev, tokOwnerA, "r12-revoke-photo", nil)
	revReq.Header.Set("If-Match", `"1"`)
	revResp, revOut := e.doReq(revReq)
	if revResp.StatusCode != 200 {
		t.Fatalf("R08 revoke = %d %v", revResp.StatusCode, revOut)
	}
	if st, _, _, _ := e.downloadDeliveryMedia(albumID, dRev, tokHost); st != 410 {
		t.Fatalf("revoked asset R12 = %d, want 410", st)
	}

	// Replacing the photo archives the old version: the permit stays bound to
	// the immutable original version bytes, never the replacement.
	vOld, shaOld, imgOld := e.uploadDailyAsset(albumID, "d-r12-upold", "src:r12-old", "旧原图", 26, 36, 46)
	dRep := e.mustCreateDelivery(albumID, tokHost, "r12-krep", deliveryCreateBody(vOld, "daily", "sess-1", "", 4))
	_, _, _ = e.replaceDailyAsset(albumID, "d-r12-upnew", "src:r12-old", "新版本", vOld, 99, 88, 77)
	st, _, body, hdr = e.downloadDeliveryMedia(albumID, dRep, tokHost)
	if st != 200 || !bytes.Equal(body, imgOld) || hdr.Get("X-Content-SHA256") != shaOld {
		t.Fatalf("replaced version R12 = %d sha=%s len=%d", st, hdr.Get("X-Content-SHA256"), len(body))
	}

	// Corrupted and missing stored files return 410 media_missing.
	vCorrupt, _, imgCorrupt := e.uploadDailyAsset(albumID, "d-r12-upcorrupt", "src:r12-corrupt", "损坏照片", 27, 37, 47)
	dCorrupt := e.mustCreateDelivery(albumID, tokHost, "r12-kcorrupt", deliveryCreateBody(vCorrupt, "daily", "sess-1", "", 4))
	rowCorrupt, _ := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, vCorrupt)
	pathCorrupt, _ := e.srv.v2.resolveStoredAsset(rowCorrupt)
	if err := os.WriteFile(pathCorrupt, makePNGFor(t, 16, 16, 1, 2, 3), 0o644); err != nil {
		t.Fatal(err)
	}
	if st, _, _, _ := e.downloadDeliveryMedia(albumID, dCorrupt, tokHost); st != 410 {
		t.Fatalf("corrupt file R12 = %d, want 410", st)
	}
	vMissing, _, _ := e.uploadDailyAsset(albumID, "d-r12-upmissing", "src:r12-missing", "缺失照片", 28, 38, 48)
	dMissing := e.mustCreateDelivery(albumID, tokHost, "r12-kmissing", deliveryCreateBody(vMissing, "daily", "sess-1", "", 4))
	rowMissing, _ := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, vMissing)
	pathMissing, _ := e.srv.v2.resolveStoredAsset(rowMissing)
	if err := os.Remove(pathMissing); err != nil {
		t.Fatal(err)
	}
	if st, _, _, _ := e.downloadDeliveryMedia(albumID, dMissing, tokHost); st != 410 {
		t.Fatalf("missing file R12 = %d, want 410", st)
	}

	// Expired reserved lease cannot fetch media; old record remains unknown.
	vExp, _, _ := e.uploadDailyAsset(albumID, "d-r12-upexp", "src:r12-exp", "到期照片", 29, 39, 49)
	dExp := e.mustCreateDelivery(albumID, tokHost, "r12-kexp", deliveryCreateBody(vExp, "daily", "sess-1", "", 4))
	clock.Store(base + int64(5*time.Minute/time.Millisecond) + 1000)
	if st, _, _, _ := e.downloadDeliveryMedia(albumID, dExp, tokHost); st != 410 {
		t.Fatalf("expired R12 = %d, want 410", st)
	}
	expItem := e.deliveryItem(albumID, tokHost, dExp)
	if expItem["status"] != "unknown" {
		t.Fatalf("expired delivery visible status = %v", expItem["status"])
	}
	// Old d1 expired as well, but its record is preserved as unknown.
	if d1After := e.deliveryItem(albumID, tokHost, d1); d1After["status"] != "unknown" {
		t.Fatalf("d1 after expiry = %v", d1After)
	}

	// Grant revocation is checked before historical delivery references.
	e.revokeGrant(tokOwnerA, binding1, albumID, "r12-revoke-grant")
	if st, _, _, _ := e.downloadDeliveryMedia(albumID, d1, tokHost); st != 404 {
		t.Fatalf("revoked grant R12 = %d, want 404", st)
	}
	_ = imgCorrupt
}
