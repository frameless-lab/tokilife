package server

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

const binPath = "/v2/recycle-bin"

func (e *v2TestEnv) life(method, path, key string, rev int, body any, status int, code string) map[string]any {
	e.t.Helper()
	req := e.albumRequest(method, path, tokOwnerA, key, body)
	if rev > 0 {
		req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, rev))
	}
	resp, out := e.doReq(req)
	if resp.StatusCode != status || errCode(out) != code {
		e.t.Fatalf("%s %s %s: %d %v want %d %s", method, path, key, resp.StatusCode, out, status, code)
	}
	if status >= 400 {
		return out["error"].(map[string]any)
	}
	return e.data(resp, out)
}

func TestLifeAdminAndBlank(t *testing.T) {
	e := setupV2Env(t)
	cid, album := e.createAlbumCID(tokOwnerA, "empty", "empty")
	path := "/v2/characters/" + cid
	for _, route := range []string{"PATCH " + path, "DELETE " + path, "GET " + binPath, "POST " + binPath + "/characters/unknown/restore", "POST " + binPath + "/photos/unknown/restore", "POST " + binPath + "/purge", "GET /v2/albums/unknown/photos/unknown/media?include_removed=bad"} {
		method, url, _ := strings.Cut(route, " ")
		resp, out := e.do(method, url, tokHost, "", nil)
		if resp.StatusCode != 403 || errCode(out) != "forbidden" {
			t.Fatalf("%s: %d %v", route, resp.StatusCode, out)
		}
	}
	e.life("PATCH", path, "patch", 0, lifeResult{"display_name": "A"}, 428, "precondition_required")
	e.life("PATCH", path, "patch", 2, lifeResult{"display_name": "A"}, 412, "revision_conflict")
	for _, bad := range []any{lifeResult{}, lifeResult{"unknown": 1}, lifeResult{"display_name": " "}, lifeResult{"display_name": strings.Repeat("蓝", 65)}} {
		e.life("PATCH", path, "patch", 1, bad, 422, "invalid_argument")
	}
	e.life("POST", binPath+"/purge", "active", 0, lifeResult{"scope": "character", "character_id": cid}, 409, "not_in_recycle_bin")
	e.life("DELETE", path, "wrong", 1, lifeResult{"expected_mode": "moved_to_recycle_bin"}, 409, "delete_mode_changed")
	binding := e.bindDeliveryHost(tokHost, tokOwnerA, "bind", album)
	e.life("DELETE", path, "confirm", 1, nil, 409, "active_bindings_require_confirm")
	body := lifeResult{"confirm_disconnect_bindings": true}
	d := e.life("DELETE", path, "delete", 1, body, 200, "")
	if d["mode"] != "direct_deleted" || !reflect.DeepEqual(d, e.life("DELETE", path, "delete", 1, body, 200, "")) {
		t.Fatal(d)
	}
	c, err := e.srv.v2.store.GetCharacterDB(spaceA, cid)
	if err != nil || !c.PurgedMs.Valid || c.LifecycleEpoch != 2 || c.AlbumRevision != 2 || c.SharingEnabled {
		t.Fatalf("%+v %v", c, err)
	}
	b, err := e.srv.v2.store.GetBinding(binding)
	if err != nil || b.Revision != 2 || b.RevokedMs.Valid {
		t.Fatalf("%+v %v", b, err)
	}
	e.life("GET", path+"/album", "", 0, nil, 404, "not_found")
	if d := e.life("POST", "/v2/characters", "empty", 0, lifeResult{"display_name": "empty"}, 201, ""); d["character_id"] != cid || d["revision"] != float64(1) {
		t.Fatal(d)
	}
	if list := e.life("GET", "/v2/me", "", 0, nil, 200, ""); len(list["characters"].([]any)) != 0 {
		t.Fatal(list)
	}
}

func TestLifeCoverRevokePreviewPurgeAndReimport(t *testing.T) {
	e := setupV2Env(t)
	cid, album := e.createAlbumCID(tokOwnerA, "create", "test")
	path := "/v2/characters/" + cid
	img := makePNGFor(t, 16, 16, 1, 2, 3)
	importPhoto := func(key string) map[string]any {
		resp, out := e.importDaily(album, tokOwnerA, key, "source", "summary", img)
		return e.data(resp, out)
	}
	first := importPhoto("import")
	vid := first["version_id"].(string)
	patch := lifeResult{"display_name": "  蓝  ", "cover": lifeResult{"photo_id": first["photo_id"], "version_id": vid}}
	data := e.life("PATCH", path, "patch", 1, patch, 200, "")
	if data["display_name"] != "蓝" || data["revision"] != float64(2) {
		t.Fatal(data)
	}
	next, _, _ := e.replaceDailyAsset(album, "replace", "new-source", "replacement", vid, 4, 5, 6)
	c, err := e.srv.v2.store.GetCharacterDB(spaceA, cid)
	if err != nil || c.CoverVersionID.String != next || c.ProfileRevision != 3 {
		t.Fatalf("%+v %v", c, err)
	}
	e.life("PATCH", path, "archived", 3, patch, 422, "invalid_cover")
	me := e.life("GET", "/v2/me?character_id="+cid, "", 0, nil, 200, "")
	profile := me["characters"].([]any)[0].(map[string]any)
	if profile["cover_version_id"] != next || profile["cover_photo_id"] != first["photo_id"] || profile["active_grant_count"] != float64(0) || profile["revision"] != float64(3) {
		t.Fatal(profile)
	}
	if replay := e.life("PATCH", path, "patch", 1, patch, 200, ""); !reflect.DeepEqual(replay, data) {
		t.Fatal(replay)
	}
	base := "/v2/albums/" + album + "/photos/"
	e.life("DELETE", base+next, "remove-cover", 1, nil, 200, "")
	c, err = e.srv.v2.store.GetCharacterDB(spaceA, cid)
	if err != nil || c.CoverVersionID.Valid || c.ProfileRevision != 4 {
		t.Fatalf("%+v %v", c, err)
	}
	revoke := e.life("DELETE", base+vid, "remove", 2, nil, 200, "")
	if revoke["removed"] != true || revoke["removed_at"] == nil || revoke["retention"].(map[string]any)["media"] != "retained" {
		t.Fatal(revoke)
	}
	preview := base + vid + "/media"
	for q, status := range map[string]int{"": 410, "?include_removed=0": 410, "?include_removed=1": 200, "?include_removed=true": 422, "?include_removed=1&include_removed=1": 422, "?extra=1": 422} {
		resp, raw := e.rawRequest("GET", preview+q, tokOwnerA, nil, "", nil)
		if resp.StatusCode != status || status == 200 && (!bytes.Equal(raw, img) || resp.Header.Get("Cache-Control") != "private, no-store" || resp.Header.Get("X-Content-Type-Options") != "nosniff") {
			t.Fatalf("preview %s: %d", q, resp.StatusCode)
		}
	}
	restore := binPath + "/photos/" + vid + "/restore"
	e.life("POST", restore, "restore", 0, lifeResult{"restore_character": false}, 200, "")
	if replay := e.life("DELETE", base+vid, "remove", 2, nil, 200, ""); !reflect.DeepEqual(revoke, replay) {
		t.Fatal(replay)
	}
	db := e.srv.v2.store.DB()
	if _, err := db.Exec(`UPDATE operations SET evidence_json='{"removed":true}' WHERE idempotency_key='remove'`); err != nil {
		t.Fatal(err)
	}
	if replay := e.life("DELETE", base+vid, "remove", 2, nil, 200, ""); replay["replayed"] != true || replay["removed_at"] != nil || replay["version_id"] != vid {
		t.Fatal(replay)
	}
	purge := lifeResult{"scope": "photo", "version_id": vid}
	e.life("POST", binPath+"/purge", "active", 0, purge, 409, "not_in_recycle_bin")
	e.life("DELETE", base+vid, "remove-again", 4, nil, 200, "")
	e.life("POST", binPath+"/purge", "purge", 0, purge, 200, "")
	for _, body := range []lifeResult{{"recall": lifeResult{"version_id": vid}}, {"projection": "character_pack", "purpose": "daily"}} {
		result := e.life("POST", base+"search", "", 0, body, 200, "")
		if strings.Contains(canonicalJSON(result), vid) {
			t.Fatalf("purged version in search: %v", result)
		}
	}
	e.life("GET", preview+"?include_removed=1", "", 0, nil, 410, "media_missing")
	if got := importPhoto("import"); got["version_id"] != vid {
		t.Fatal(got)
	}
	fresh := importPhoto("fresh")
	cover := lifeResult{"photo_id": fresh["photo_id"], "version_id": fresh["version_id"]}
	e.life("PATCH", path, "cover", 4, lifeResult{"cover": cover}, 200, "")
	renamed := e.life("PATCH", path, "rename", 5, lifeResult{"display_name": "renamed"}, 200, "")
	if renamed["cover_version_id"] != fresh["version_id"] {
		t.Fatal(renamed)
	}
	cleared := e.life("PATCH", path, "clear", 6, lifeResult{"cover": nil}, 200, "")
	if cleared["cover_version_id"] != nil || cleared["cover_photo_id"] != nil || cleared["display_name"] != "renamed" {
		t.Fatal(cleared)
	}
	if fresh["version_id"] == vid || fresh["reused"] != false {
		t.Fatal(fresh)
	}
	if again := importPhoto("again"); again["version_id"] != fresh["version_id"] || again["reused"] != true {
		t.Fatal(again)
	}
	if got := importPhoto("import"); got["version_id"] != vid {
		t.Fatal(got)
	}
}

func TestLifeRestoreBatchAndPurgeSnapshot(t *testing.T) {
	g := setupGenCtx(t, genTestStartMs)
	e := g.e
	store := e.srv.v2.store
	ref := g.uploadRef("face", 30, map[string]any{"reference_kind": "face"})
	a, _, _ := e.uploadDailyAsset(g.albumID, "a", "a", "a", 1, 2, 3)
	b, _, _ := e.uploadDailyAsset(g.albumID, "b", "b", "b", 2, 3, 4)
	path := "/v2/characters/" + g.cid
	view := e.life("GET", path+"/album", "", 0, nil, 200, "")
	cfg := view["configured"].(map[string]any)["generation"].(map[string]any)
	eff := view["effective"].(map[string]any)["generation"].(map[string]any)
	if cfg["available"] != nil || eff["available"] != true || view["active_grant_count"] != float64(1) || g.mock.submits() != 0 {
		t.Fatal(view)
	}
	reference, err := store.GetAssetByVersion(ref)
	if err != nil {
		t.Fatal(err)
	}
	e.life("PATCH", path, "ref", 1, lifeResult{"cover": lifeResult{"photo_id": reference.PhotoID, "version_id": ref}}, 422, "invalid_cover")
	confirm := e.life("DELETE", path, "confirm", 1, nil, 409, "active_bindings_require_confirm")
	if confirm["active_grant_count"] != float64(1) {
		t.Fatal(confirm)
	}
	del := lifeResult{"confirm_disconnect_bindings": true}
	d := e.life("DELETE", path, "del", 1, del, 200, "")
	if d["mode"] != "moved_to_recycle_bin" {
		t.Fatal(d)
	}
	bin := func() map[string]any { return e.life("GET", binPath, "", 0, nil, 200, "") }
	snap := bin()
	if len(snap["photos"].([]any)) != 2 || snap["characters"].([]any)[0].(map[string]any)["reference_count"] != float64(1) || bin()["recycle_bin_revision"] != snap["recycle_bin_revision"] {
		t.Fatal(snap)
	}
	if _, err := store.DB().Exec("UPDATE assets SET revision=revision+1 WHERE version_id=?", ref); err != nil {
		t.Fatal(err)
	}
	all := lifeResult{"scope": "all", "recycle_bin_revision": snap["recycle_bin_revision"]}
	e.life("POST", binPath+"/purge", "all", 0, all, 409, "recycle_bin_changed")
	r21 := binPath + "/characters/" + g.cid + "/restore"
	e.life("POST", r21, "restore", 0, lifeResult{"delete_batch_id": "wrong"}, 409, "batch_mismatch")
	r22 := binPath + "/photos/" + a + "/restore"
	e.life("POST", r22, "single", 0, lifeResult{"restore_character": false}, 409, "character_in_recycle_bin")
	file, err := e.srv.v2.resolveStoredAsset(reference)
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	linked := lifeResult{"restore_character": true}
	e.life("POST", r22, "single", 0, linked, 409, "original_unavailable")
	e.life("POST", r21, "restore", 0, lifeResult{"delete_batch_id": d["delete_batch_id"]}, 409, "original_unavailable")
	if err := os.WriteFile(file, original, 0600); err != nil {
		t.Fatal(err)
	}
	e.life("POST", r22, "single", 0, linked, 200, "")
	for _, vid := range []string{ref, a, b} {
		row, err := store.GetAssetByVersion(vid)
		if err != nil || row.DeleteBatchID.Valid || (row.Availability == "current") != (vid != b) {
			t.Fatalf("%+v %v", row, err)
		}
	}
	c, err := store.GetActiveCharacterDB(spaceA, g.cid)
	if err != nil || c.SharingEnabled || c.GenerationAgentEnabled || c.LifecycleEpoch != 2 {
		t.Fatalf("%+v %v", c, err)
	}
	d2 := e.life("DELETE", path, "del2", 3, nil, 200, "")
	batch := lifeResult{"delete_batch_id": d2["delete_batch_id"]}
	restored := e.life("POST", r21, "restore", 0, batch, 200, "")
	if !reflect.DeepEqual(restored, e.life("POST", r21, "restore", 0, batch, 200, "")) || len(bin()["photos"].([]any)) != 1 {
		t.Fatal(restored)
	}
	e.life("POST", r21, "restore", 0, lifeResult{"delete_batch_id": d["delete_batch_id"]}, 409, "key_conflict")
	e.life("DELETE", path, "del3", 5, nil, 200, "")
	all["recycle_bin_revision"] = bin()["recycle_bin_revision"]
	e.life("POST", binPath+"/purge", "all", 0, all, 200, "")
	e.life("POST", binPath+"/purge", "all", 0, all, 200, "")
	if bin()["counts"].(map[string]any)["total"] != float64(0) {
		t.Fatal(bin())
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("purged unreferenced reference original still on disk: %v", err)
	}
}

func TestLifeNoAlbumReferenceAndCharacterPurge(t *testing.T) {
	e := setupV2Env(t)
	v := e.srv.v2
	c := e.life("POST", "/v2/characters", "noalbum", 0, lifeResult{"display_name": "Ref"}, 201, "")
	cid := c["character_id"].(string)
	path := "/v2/characters/" + cid
	img := makePNGFor(t, 16, 16, 10, 12, 14)
	sha := sha256HexBytes(img)
	if _, err := v.ensureAssetDir(spaceA, cid, "reference"); err != nil {
		t.Fatal(err)
	}
	file, err := v.assetAbsPath(spaceA, cid, "reference", sha+".png")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, img, 0600); err != nil {
		t.Fatal(err)
	}
	_, err = v.store.DB().Exec(`INSERT INTO assets(version_id,owner_id,character_id,photo_id,sha256,storage_ref,media_type,purpose,source_ref,visual_summary,created_ms,updated_ms)
		VALUES('ref',?,?,'p',?,?,'image','reference','test','ref',1,1)`, spaceA, cid, sha, assetStorageRef(spaceA, cid, "reference", sha, ".png"))
	if err != nil {
		t.Fatal(err)
	}
	d := e.life("DELETE", path, "del", 1, nil, 200, "")
	if d["mode"] != "moved_to_recycle_bin" {
		t.Fatal(d)
	}
	deleted, err := v.store.GetCharacterDB(spaceA, cid)
	if err != nil || deleted.AlbumID.Valid || deleted.AlbumRevision != 0 || !deleted.DeletedMs.Valid || deleted.PurgedMs.Valid || !deleted.DeleteBatchID.Valid || deleted.DeleteBatchID.String != d["delete_batch_id"] {
		t.Fatalf("no-album soft deletion %+v %v", deleted, err)
	}
	x := lifeCase{v2TestEnv: e, cid: cid}
	if ref := x.asset("ref", "removed"); ref.DeleteBatchID != deleted.DeleteBatchID {
		t.Fatal(ref)
	}
	bin := e.life("GET", binPath, "", 0, nil, 200, "")
	if len(bin["photos"].([]any)) != 0 || len(bin["characters"].([]any)) != 1 {
		t.Fatal(bin)
	}
	r21 := binPath + "/characters/" + cid + "/restore"
	e.life("POST", r21, "restore", 0, lifeResult{"delete_batch_id": d["delete_batch_id"]}, 200, "")
	row, err := v.store.GetActiveCharacterDB(spaceA, cid)
	if err != nil || row.AlbumRevision != 0 || row.AlbumID.Valid {
		t.Fatalf("no album %+v %v", row, err)
	}
	if ref := x.asset("ref", "current"); ref.DeleteBatchID.Valid || ref.Revision != 3 {
		t.Fatal(ref)
	}
	d = e.life("DELETE", path, "del2", 3, nil, 200, "")
	e.life("POST", binPath+"/purge", "purge", 0, lifeResult{"scope": "character", "character_id": cid}, 200, "")
	e.life("POST", r21, "retry", 0, lifeResult{"delete_batch_id": d["delete_batch_id"]}, 410, "purged")
	a, err := v.store.GetAssetByVersion("ref")
	if err != nil || !a.PurgedMs.Valid {
		t.Fatalf("reference %+v %v", a, err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("purged unreferenced reference original still on disk: %v", err)
	}
}

func TestLifeClaimedQueueAndInactiveRoutes(t *testing.T) {
	g := setupGenCtx(t, genTestStartMs)
	g.addDefaultRefs()
	e := g.e
	resp, out := g.request("queued", tokHost, genReqBody("kitchen", "dress01", "", "test"))
	task := gen202(t, resp, out)["task_id"].(string)
	if _, err := e.srv.v2.store.DB().Exec("UPDATE generations SET lease_id='claimed',lease_worker='test',lease_expires_ms=? WHERE task_id=?", genTestStartMs+50000, task); err != nil {
		t.Fatal(err)
	}
	path := "/v2/characters/" + g.cid
	album := "/v2/albums/" + g.albumID
	vid, _, img := e.uploadDailyAsset(g.albumID, "pic", "src", "image", 4, 5, 6)
	archived := vid
	vid, _, _ = e.replaceDailyAsset(g.albumID, "replace", "src2", "new", archived, 6, 7, 8)
	e.life("DELETE", path, "del", 1, lifeResult{"confirm_disconnect_bindings": true}, 200, "")
	row := g.genRow(task)
	if row.State != "cancelled" || row.LeaseID.Valid || row.DispatchedMs.Valid || g.mock.submits() != 0 {
		t.Fatalf("%+v", row)
	}
	e.life("GET", path+"/album", "", 0, nil, 404, "not_found")
	e.life("POST", album+"/photos/search", "", 0, lifeResult{}, 404, "not_found")
	e.life("GET", album+"/generations", "", 0, nil, 404, "not_found")
	e.life("DELETE", album+"/photos/"+vid, "new", 2, nil, 404, "not_found")
	if resp, out := e.importDaily(g.albumID, tokOwnerA, "pic", "src", "image", img); resp.StatusCode != 201 || e.data(resp, out)["version_id"] != archived {
		t.Fatalf("import replay %d %v", resp.StatusCode, out)
	}
	if resp, _ := e.importDaily(g.albumID, tokOwnerA, "new-import", "src", "image", img); resp.StatusCode != 404 {
		t.Fatal(resp.StatusCode)
	}
	for _, tc := range []struct {
		token, version, query string
		status                int
	}{
		{tokOwnerA, archived, "", 404}, {tokOwnerA, vid, "", 404}, {tokOwnerA, vid, "?include_removed=1", 200}, {tokOwnerB, vid, "?include_removed=1", 404},
	} {
		resp, _ := e.rawRequest("GET", album+"/photos/"+tc.version+"/media"+tc.query, tc.token, nil, "", nil)
		if resp.StatusCode != tc.status {
			t.Fatalf("%+v: %d", tc, resp.StatusCode)
		}
	}
	if resp, out := e.do("GET", binPath, tokOwnerB, "", nil); e.data(resp, out)["counts"].(map[string]any)["total"] != float64(0) {
		t.Fatal(out)
	}
	if resp, _ := e.do("POST", binPath+"/photos/"+vid+"/restore", tokOwnerB, "cross", lifeResult{"restore_character": true}); resp.StatusCode != 404 {
		t.Fatal(resp.StatusCode)
	}
}

func TestLifeRestoreConflictAndMissingOriginal(t *testing.T) {
	e := setupV2Env(t)
	_, album := e.createAlbumCID(tokOwnerA, "create", "test")
	old, _, _ := e.uploadDailyAsset(album, "old", "old", "old", 1, 2, 3)
	current, _, _ := e.replaceDailyAsset(album, "current", "current", "new", old, 2, 3, 4)
	base := "/v2/albums/" + album + "/photos/"
	e.life("DELETE", base+old, "remove-old", 2, nil, 200, "")
	restore := binPath + "/photos/" + old + "/restore"
	e.life("POST", restore, "restore", 0, lifeResult{}, 409, "photo_version_conflict")
	e.life("DELETE", base+current, "remove-new", 1, nil, 200, "")
	a, err := e.srv.v2.store.GetAssetByVersion(old)
	if err != nil {
		t.Fatal(err)
	}
	file, err := e.srv.v2.resolveStoredAsset(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file, file+".missing"); err != nil {
		t.Fatal(err)
	}
	e.life("POST", restore, "restore", 0, lifeResult{}, 409, "original_unavailable")
	e.life("GET", base+old+"/media?include_removed=1", "", 0, nil, 410, "media_missing")
}

func TestLifePaidResultAfterRestore(t *testing.T) {
	g := setupGenCtx(t, genTestStartMs)
	g.addDefaultRefs()
	resp, out := g.request("paid", tokHost, genReqBody("kitchen", "dress01", "", "test"))
	task := gen202(t, resp, out)["task_id"].(string)
	img := makePNGFor(t, 32, 32, 4, 5, 6)
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		d := g.e.life("DELETE", "/v2/characters/"+g.cid, "del", 1, lifeResult{"confirm_disconnect_bindings": true}, 200, "")
		g.e.life("POST", binPath+"/characters/"+g.cid+"/restore", "restore", 0, lifeResult{"delete_batch_id": d["delete_batch_id"]}, 200, "")
		return genSubmitSyncPNG(img)(req)
	})
	g.tick()
	row := g.genRow(task)
	if row.State != "failed_consumed" || row.Reason.String != "character_lifecycle_changed" || !row.DispatchedMs.Valid || row.QuotaReleasedMs.Valid || row.OutputVersionID.Valid || g.genAssetCountBySource(t, "generation:"+task) != 0 {
		t.Fatalf("%+v", row)
	}
}
