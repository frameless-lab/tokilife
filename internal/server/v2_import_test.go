package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/frameless-lab/tokilife/internal/v2store"
)

func TestV2R07ImportValidationAndHostAuthorization(t *testing.T) {
	e := setupV2Env(t)
	_, albumID := e.createAlbumCID(tokOwnerA, "r07-create", "小蓝")

	imgA := makePNGFor(t, 16, 16, 10, 20, 30)
	fields := dailyUploadFields(imgA, "local:album/1.png", "卧室里对镜拍的半身照")
	fields["character_note"] = "她其实很怕冷"
	fields["view"] = "mirror"
	fields["room"] = "home"
	fields["time_slot"] = "day"
	fields["scene_tag"] = "bed"
	fields["outfit_id"] = "coat"
	fields["tags"] = []string{"bed", "mirror", "cozy"}

	resp, out := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "imp-good", fields, imgA)
	if resp.StatusCode != 201 {
		t.Fatalf("valid import status=%d out=%v", resp.StatusCode, out)
	}
	d := e.data(resp, out)
	versionID := d["version_id"].(string)
	photoID := d["photo_id"].(string)
	if versionID == "" || photoID == "" || d["reused"] != false {
		t.Fatalf("valid import response=%v", d)
	}
	row, err := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, versionID)
	if err != nil {
		t.Fatalf("read imported row: %v", err)
	}
	if row.PhotoID != photoID || row.Purpose != "daily" || row.Sha256 != sha256HexBytes(imgA) || row.Revision != 1 || row.Availability != "current" {
		t.Fatalf("imported row mismatch: %+v", row)
	}
	if row.SceneTag.String != "bed" || row.View.String != "mirror" || row.OutfitID.String != "coat" || !row.CharacterNote.Valid || row.CharacterNote.String != "她其实很怕冷" {
		t.Fatalf("metadata/note not stored separately: %+v", row)
	}
	if strings.Join(row.Tags, ",") != "bed,cozy,mirror" {
		t.Fatalf("tags not normalized: %v", row.Tags)
	}
	storedPath, err := e.srv.v2.resolveStoredAsset(row)
	if err != nil {
		t.Fatalf("resolve stored path: %v", err)
	}
	if !strings.HasPrefix(row.StorageRef.String, "storage/"+spaceA+"/") || !strings.Contains(row.StorageRef.String, "/assets/daily/") {
		t.Fatalf("storage ref not isolated under space/character/assets: %s", row.StorageRef.String)
	}
	onDisk, err := os.ReadFile(storedPath)
	if err != nil || !bytes.Equal(onDisk, imgA) {
		t.Fatalf("stored bytes mismatch: err=%v len=%d", err, len(onDisk))
	}
	// Import itself never reserves a delivery or generation.
	if n := countTable(t, e, "deliveries"); n != 0 {
		t.Fatalf("deliveries after import = %d, want 0", n)
	}
	if n := countTable(t, e, "generations"); n != 0 {
		t.Fatalf("generations after import = %d, want 0", n)
	}

	// R17 admin preview verifies bytes, type, digest and private caching.
	opBefore := countTable(t, e, "operations")
	status, ct, body, hdr := e.previewMedia(albumID, versionID, tokOwnerA)
	if status != 200 || ct != "image/png" || !bytes.Equal(body, imgA) {
		t.Fatalf("preview status=%d ct=%q len=%d", status, ct, len(body))
	}
	if hdr.Get("X-Content-SHA256") != sha256HexBytes(imgA) || !strings.HasPrefix(hdr.Get("Digest"), "sha-256=") {
		t.Fatalf("preview digest headers = %q / %q", hdr.Get("X-Content-SHA256"), hdr.Get("Digest"))
	}
	if cc := hdr.Get("Cache-Control"); !strings.Contains(cc, "private") || !strings.Contains(cc, "no-store") {
		t.Fatalf("preview cache-control = %q", cc)
	}
	if hdr.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("preview nosniff = %q", hdr.Get("X-Content-Type-Options"))
	}
	if countTable(t, e, "operations") != opBefore || countTable(t, e, "deliveries") != 0 || countTable(t, e, "generations") != 0 {
		t.Fatalf("preview wrote state")
	}

	// Bind a host with read-only then import scope and verify authorized import.
	roBinding := e.bindHostToken(tokHost2, tokOwnerA, "r07-ro-bind", []map[string]any{
		{"album_id": albumID, "scopes": `["read"]`, "is_default": true},
	})
	hostReadOnly, outRO := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokHost2, "imp-ro", dailyUploadFields(imgA, "host:ro", "只读端不能导入"), imgA)
	if hostReadOnly.StatusCode != 403 || errCode(outRO) != "forbidden" {
		t.Fatalf("read-only host import = %d %v, want 403 forbidden", hostReadOnly.StatusCode, outRO)
	}
	// Unbound host cannot import and cannot enumerate albums.
	unboundResp, unboundOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokHost, "imp-unbound", dailyUploadFields(imgA, "host:unbound", "未绑定"), imgA)
	if unboundResp.StatusCode != 403 || errCode(unboundOut) != "binding_required" {
		t.Fatalf("unbound host import = %d %v", unboundResp.StatusCode, unboundOut)
	}
	// Host without any grant sees the album as not found.
	_ = roBinding
	e.revokeGrant(tokOwnerA, roBinding, albumID, "r07-revoke-grants")
	revResp, revOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokHost2, "imp-after-revoke", dailyUploadFields(imgA, "host:rev", "撤权后"), imgA)
	if revResp.StatusCode != 404 || errCode(revOut) != "not_found" {
		t.Fatalf("revoked host import = %d %v, want 404 not_found", revResp.StatusCode, revOut)
	}

	// Grant import scope on the same binding: authorized import succeeds.
	e.replaceGrants(tokOwnerA, roBinding, "r07-imp-grant", []map[string]any{
		{"album_id": albumID, "scopes": `["read","import"]`, "is_default": true},
	})
	imgHost := makePNGFor(t, 16, 16, 99, 88, 77)
	hostResp, hostOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokHost2, "imp-host-ok", dailyUploadFields(imgHost, "host:ok", "授权导入端旧照"), imgHost)
	if hostResp.StatusCode != 201 {
		t.Fatalf("authorized host import = %d %v", hostResp.StatusCode, hostOut)
	}

	// Validation failures.
	invalidCases := []struct {
		name       string
		file       []byte
		fields     map[string]any
		fileField  string
		wantStatus int
		wantField  string
	}{
		{
			name: "missing file", file: nil, fields: dailyUploadFields(imgA, "bad:1", "缺文件"), fileField: "",
			wantStatus: 422, wantField: "file",
		},
		{
			name: "invalid media bytes", file: []byte("not an image"), fileField: "file",
			fields:     dailyUploadFields([]byte("not an image"), "bad:2", "非法文件"),
			wantStatus: 415, wantField: "file",
		},
		{
			name: "digest mismatch", file: imgA, fileField: "file",
			fields:     map[string]any{"source_ref": "bad:3", "purpose": "daily", "sha256": strings.Repeat("00", 32), "visual_summary": "摘要错"},
			wantStatus: 422, wantField: "sha256",
		},
		{
			name: "daily missing summary", file: imgA, fileField: "file",
			fields:     map[string]any{"source_ref": "bad:4", "purpose": "daily", "sha256": sha256HexBytes(imgA)},
			wantStatus: 422, wantField: "visual_summary",
		},
		{
			name: "try_on missing outfit", file: imgA, fileField: "file",
			fields:     map[string]any{"source_ref": "bad:5", "purpose": "try_on", "sha256": sha256HexBytes(imgA), "visual_summary": "试穿图"},
			wantStatus: 422, wantField: "outfit_id",
		},
		{
			name: "camera reference missing camera", file: imgA, fileField: "file",
			fields:     map[string]any{"source_ref": "bad:6", "purpose": "reference", "sha256": sha256HexBytes(imgA), "scene_id": "kitchen"},
			wantStatus: 422, wantField: "camera_id",
		},
		{
			name: "character note too long", file: imgA, fileField: "file",
			fields: func() map[string]any {
				f := dailyUploadFields(imgA, "bad:7", "正常摘要")
				f["character_note"] = strings.Repeat("备", 1001)
				return f
			}(),
			wantStatus: 422, wantField: "character_note",
		},
		{
			name: "visual summary too long", file: imgA, fileField: "file",
			fields:     map[string]any{"source_ref": "bad:8", "purpose": "daily", "sha256": sha256HexBytes(imgA), "visual_summary": strings.Repeat("画", 2001)},
			wantStatus: 422, wantField: "visual_summary",
		},
		{
			name: "unknown field", file: imgA, fileField: "file",
			fields: func() map[string]any {
				f := dailyUploadFields(imgA, "bad:9", "未知字段")
				f["owner_id"] = "space-b"
				return f
			}(),
			wantStatus: 422, wantField: "owner_id",
		},
		{
			name: "bad view", file: imgA, fileField: "file",
			fields: func() map[string]any {
				f := dailyUploadFields(imgA, "bad:10", "视角非法")
				f["view"] = "topdown"
				return f
			}(),
			wantStatus: 422, wantField: "view",
		},
	}
	for idx, tc := range invalidCases {
		resp, out := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA,
			fmt.Sprintf("bad-key-%d", idx), tc.fields, tc.file)
		if resp.StatusCode != tc.wantStatus || errField(out) != tc.wantField {
			t.Fatalf("%s: status=%d out=%v, want %d field %q", tc.name, resp.StatusCode, out, tc.wantStatus, tc.wantField)
		}
	}
	// Reference camera capture succeeds and stores scene_id/camera_id.
	refFields := map[string]any{
		"source_ref": "ref:kitchen:cam01", "purpose": "reference",
		"sha256": sha256HexBytes(imgA), "visual_summary": "厨房料理台正机位白模",
		"scene_id": "kitchen", "camera_id": "cam01", "reference_kind": "scene_camera",
	}
	refResp, refOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "ref-ok", refFields, imgA)
	if refResp.StatusCode != 201 {
		t.Fatalf("camera reference import = %d %v", refResp.StatusCode, refOut)
	}
	refRow, err := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, e.data(refResp, refOut)["version_id"].(string))
	if err != nil || refRow.Purpose != "reference" || refRow.ReferenceKind.String != "scene_camera" || refRow.RefTargetID.String != "kitchen" || refRow.CameraID.String != "cam01" {
		t.Fatalf("camera reference row = %+v err=%v", refRow, err)
	}
}

func TestV2R07ReplayDedupeMultiSourceAndNotes(t *testing.T) {
	e := setupV2Env(t)
	_, albumID := e.createAlbumCID(tokOwnerA, "r07-dedupe-create", "小蓝")
	imgA := makePNGFor(t, 16, 16, 5, 6, 7)
	summary := "客厅沙发上喝茶"
	note := "她喜欢把杯子捧在手心"
	fields := dailyUploadFields(imgA, "local:1.png", summary)
	fields["character_note"] = note
	fields["scene_tag"] = "sofa"
	fields["tags"] = []string{"tea", "sofa"}

	resp, out := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "dedupe-k1", fields, imgA)
	if resp.StatusCode != 201 {
		t.Fatalf("first import = %d %v", resp.StatusCode, out)
	}
	first := e.data(resp, out)
	versionID := first["version_id"].(string)
	photoID := first["photo_id"].(string)

	// Same key + same input replays original result without new rows or files.
	replayResp, replayOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "dedupe-k1", fields, imgA)
	if replayResp.StatusCode != 201 || replayResp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("replay = %d header=%q out=%v", replayResp.StatusCode, replayResp.Header.Get("Idempotency-Replayed"), replayOut)
	}
	replayData := e.data(replayResp, replayOut)
	if replayData["version_id"] != versionID || replayData["photo_id"] != photoID {
		t.Fatalf("replay ids = %v, want %s/%s", replayData, photoID, versionID)
	}
	if n := countTable(t, e, "assets"); n != 1 {
		t.Fatalf("assets after replay = %d", n)
	}

	// Same key with changed visual_summary, character_note or content conflicts.
	imgOther := makePNGFor(t, 16, 16, 77, 66, 55)
	for name, tc := range map[string]struct {
		mutate func(map[string]any)
		data   []byte
	}{
		"summary": {func(m map[string]any) { m["visual_summary"] = "换了客观描述" }, imgA},
		"note":    {func(m map[string]any) { m["character_note"] = "换了性格备注" }, imgA},
		"content": {func(m map[string]any) {
			m["sha256"] = sha256HexBytes(imgOther)
			m["source_ref"] = "local:1-other.png"
		}, imgOther},
	} {
		changed := map[string]any{}
		for k, v := range fields {
			changed[k] = v
		}
		tc.mutate(changed)
		t.Run("key-conflict-"+name, func(t *testing.T) {
			r, o := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "dedupe-k1", changed, tc.data)
			if r.StatusCode != 409 || errCode(o) != "key_conflict" {
				t.Fatalf("changed %s = %d %v, want 409 key_conflict", name, r.StatusCode, o)
			}
		})
	}

	// Same bytes + same purpose from another source reuses the version and
	// keeps each source key replayable.
	fields2 := dailyUploadFields(imgA, "local:2.png", summary)
	fields2["character_note"] = note
	fields2["scene_tag"] = "sofa"
	fields2["tags"] = []string{"tea", "sofa"}
	reuseResp, reuseOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "dedupe-k2", fields2, imgA)
	if reuseResp.StatusCode != 200 || errField(reuseOut) != "" {
		t.Fatalf("multi-source reuse = %d %v", reuseResp.StatusCode, reuseOut)
	}
	reuseData := e.data(reuseResp, reuseOut)
	if reuseData["version_id"] != versionID || reuseData["photo_id"] != photoID || reuseData["reused"] != true {
		t.Fatalf("multi-source reuse data = %v", reuseData)
	}
	if n := countTable(t, e, "assets"); n != 1 {
		t.Fatalf("reuse created extra asset: %d", n)
	}
	// Replaying both source keys still resolves the same version.
	for _, key := range []string{"dedupe-k1", "dedupe-k2"} {
		f := fields
		if key == "dedupe-k2" {
			f = fields2
		}
		r, o := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, key, f, imgA)
		if r.StatusCode != 201 && r.StatusCode != 200 {
			t.Fatalf("replay source key %s = %d %v", key, r.StatusCode, o)
		}
		if e.data(r, o)["version_id"] != versionID || r.Header.Get("Idempotency-Replayed") != "true" {
			t.Fatalf("source key %s replay did not return original version", key)
		}
	}

	// Same source reference with changed metadata conflicts unless replacement
	// is explicitly requested.
	changedSource := dailyUploadFields(imgA, "local:1.png", "同来源换了摘要")
	changedSource["character_note"] = note
	changedSource["scene_tag"] = "sofa"
	changedSource["tags"] = []string{"tea", "sofa"}
	conflictResp, conflictOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "dedupe-source-conflict", changedSource, imgA)
	if conflictResp.StatusCode != 409 || errCode(conflictOut) != "content_conflict" {
		t.Fatalf("same source changed metadata = %d %v", conflictResp.StatusCode, conflictOut)
	}

	// Same bytes for a different purpose is never merged into the daily version.
	refFields := map[string]any{
		"source_ref": "ref:same-bytes", "purpose": "reference",
		"sha256": sha256HexBytes(imgA), "visual_summary": "客厅机位参考",
		"scene_id": "living", "camera_id": "camA", "reference_kind": "scene_camera",
	}
	refResp, refOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "dedupe-ref", refFields, imgA)
	if refResp.StatusCode != 201 {
		t.Fatalf("different purpose import = %d %v", refResp.StatusCode, refOut)
	}
	if e.data(refResp, refOut)["version_id"] == versionID {
		t.Fatalf("different purpose reused daily version")
	}
	if n := countTable(t, e, "assets"); n != 2 {
		t.Fatalf("assets after different purpose = %d, want 2", n)
	}
	oldRow, _ := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, versionID)
	if oldRow.Purpose != "daily" || oldRow.Availability != "current" || oldRow.VisualSummary != summary {
		t.Fatalf("daily row was expanded: %+v", oldRow)
	}

	// Same bytes in another character/album stays separate.
	_, album2 := e.createAlbumCID(tokOwnerA, "r07-other-char", "小白")
	otherResp, otherOut := e.importDaily(album2, tokOwnerA, "other-char-k", "local:other", summary, imgA)
	if otherResp.StatusCode != 201 {
		t.Fatalf("other character import = %d %v", otherResp.StatusCode, otherOut)
	}
	if e.data(otherResp, otherOut)["version_id"] == versionID || e.data(otherResp, otherOut)["photo_id"] == photoID {
		t.Fatalf("other character reused first character version")
	}
	if n := countTable(t, e, "assets"); n != 3 {
		t.Fatalf("assets after second character = %d, want 3", n)
	}
}

func TestV2R07ReplacementKeepsOldVersionPrecise(t *testing.T) {
	e := setupV2Env(t)
	_, albumID := e.createAlbumCID(tokOwnerA, "r07-replace", "小蓝")
	imgOld := makePNGFor(t, 16, 16, 200, 10, 10)
	imgNew := makePNGFor(t, 16, 16, 10, 200, 10)
	imgThird := makePNGFor(t, 16, 16, 10, 10, 200)

	resp, out := e.importDaily(albumID, tokOwnerA, "rep-k1", "src:1", "旧沙发照", imgOld)
	if resp.StatusCode != 201 {
		t.Fatalf("old import = %d %v", resp.StatusCode, out)
	}
	oldData := e.data(resp, out)
	oldVersion := oldData["version_id"].(string)
	photoID := oldData["photo_id"].(string)

	// Explicit replacement by photo_id creates a new version and archives the old.
	fields := dailyUploadFields(imgNew, "src:2", "新沙发照")
	fields["photo_id"] = photoID
	repResp, repOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "rep-k2", fields, imgNew)
	if repResp.StatusCode != 201 {
		t.Fatalf("replacement = %d %v", repResp.StatusCode, repOut)
	}
	newData := e.data(repResp, repOut)
	newVersion := newData["version_id"].(string)
	if newData["photo_id"] != photoID || newVersion == oldVersion || newData["reused"] != false {
		t.Fatalf("replacement data = %v", newData)
	}
	oldRow, err := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, oldVersion)
	if err != nil || oldRow.Availability != "archived" || oldRow.Revision != 2 || oldRow.Sha256 != sha256HexBytes(imgOld) {
		t.Fatalf("old version after replace = %+v err=%v", oldRow, err)
	}
	newRow, err := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, newVersion)
	if err != nil || newRow.Availability != "current" || newRow.Revision != 1 || newRow.PhotoID != photoID {
		t.Fatalf("new version after replace = %+v err=%v", newRow, err)
	}
	// Only one current version exists for the logical photo.
	var currentCount int
	if err := e.srv.v2.store.DB().QueryRow(`SELECT COUNT(*) FROM assets WHERE photo_id = ? AND availability = 'current'`, photoID).Scan(&currentCount); err != nil {
		t.Fatal(err)
	}
	if currentCount != 1 {
		t.Fatalf("current versions for photo = %d, want 1", currentCount)
	}
	// Old exact version is still readable with its original bytes; new has new bytes.
	st1, ct1, body1, _ := e.previewMedia(albumID, oldVersion, tokOwnerA)
	if st1 != 200 || ct1 != "image/png" || !bytes.Equal(body1, imgOld) {
		t.Fatalf("old version preview after replace = %d %q len=%d", st1, ct1, len(body1))
	}
	st2, _, body2, _ := e.previewMedia(albumID, newVersion, tokOwnerA)
	if st2 != 200 || !bytes.Equal(body2, imgNew) {
		t.Fatalf("new version preview = %d len=%d", st2, len(body2))
	}

	// Same source with new content requires explicit replacement; old requires replace=true.
	sameSrc := dailyUploadFields(imgThird, "src:2", "第三次替换")
	sameSrc["replace"] = "true"
	thirdResp, thirdOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "rep-k3", sameSrc, imgThird)
	if thirdResp.StatusCode != 201 {
		t.Fatalf("same source explicit replace = %d %v", thirdResp.StatusCode, thirdOut)
	}
	thirdData := e.data(thirdResp, thirdOut)
	if thirdData["photo_id"] != photoID || thirdData["version_id"] == newVersion {
		t.Fatalf("third replace data = %v", thirdData)
	}
	// Without replace flag, changed content for the same source conflicts.
	imgFourth := makePNGFor(t, 16, 16, 99, 99, 10)
	conflictFields := dailyUploadFields(imgFourth, "src:2", "未声明替换")
	conflictResp, conflictOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "rep-k4", conflictFields, imgFourth)
	if conflictResp.StatusCode != 409 || errCode(conflictOut) != "content_conflict" {
		t.Fatalf("changed source without replace = %d %v", conflictResp.StatusCode, conflictOut)
	}
	// Versions remain immutable and exact references do not drift.
	againOld, _ := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, oldVersion)
	if againOld.Availability != "archived" || againOld.Sha256 != sha256HexBytes(imgOld) {
		t.Fatalf("old version drifted: %+v", againOld)
	}
	// Explicit replacement by replace_version_id targets the same logical photo.
	imgFifth := makePNGFor(t, 16, 16, 45, 55, 65)
	fifthFields := dailyUploadFields(imgFifth, "src:2", "按旧版本号替换")
	fifthFields["replace_version_id"] = thirdData["version_id"].(string)
	fifthResp, fifthOut := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "rep-k5", fifthFields, imgFifth)
	if fifthResp.StatusCode != 201 {
		t.Fatalf("replace_version_id replacement = %d %v", fifthResp.StatusCode, fifthOut)
	}
	fifthData := e.data(fifthResp, fifthOut)
	if fifthData["photo_id"] != photoID || fifthData["version_id"] == thirdData["version_id"] {
		t.Fatalf("replace_version_id result = %v", fifthData)
	}
	if countTable(t, e, "assets") != 4 {
		t.Fatalf("expected 4 immutable versions, got %d", countTable(t, e, "assets"))
	}
	oldest, _ := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, oldVersion)
	if oldest.Availability != "archived" || oldest.Sha256 != sha256HexBytes(imgOld) {
		t.Fatalf("oldest version drifted after later replacements: %+v", oldest)
	}
}

func concurrentUpload(e *v2TestEnv, albumID, token, key string, fields map[string]any, data []byte) (int, map[string]any, string) {
	body, contentType := encodeMultipartUpload(e.t, fields, "file", "photo.png", data)
	req, err := http.NewRequest("POST", e.ts.URL+"/v2/albums/"+albumID+"/photo-versions", bytes.NewReader(body))
	if err != nil {
		return 0, nil, err.Error()
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Idempotency-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err.Error()
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, resp.Header.Get("Idempotency-Replayed")
}

func TestV2R07FailureRecoveryAndConcurrentRetry(t *testing.T) {
	e := setupV2Env(t)
	_, albumID := e.createAlbumCID(tokOwnerA, "r07-recovery", "小蓝")
	imgA := makePNGFor(t, 16, 16, 1, 2, 3)
	imgB := makePNGFor(t, 16, 16, 4, 5, 6)
	imgC := makePNGFor(t, 16, 16, 7, 8, 9)

	// 1. Disk interruption before atomic rename leaves no version or temp residue.
	e.srv.v2.importHooks.beforeRename = func(tmp, final string) error {
		return fmt.Errorf("injected rename interruption")
	}
	resp, out := e.importDaily(albumID, tokOwnerA, "fail-rename", "src:fail-rename", "未完成摘要", imgA)
	if resp.StatusCode != 500 {
		t.Fatalf("rename interruption = %d %v", resp.StatusCode, out)
	}
	if countTable(t, e, "assets") != 0 {
		t.Fatalf("failed rename left asset rows")
	}
	searchResp, searchOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{"must": map[string]any{"keywords": []string{"未完成摘要"}}})
	if sd := e.data(searchResp, searchOut); len(sd["items"].([]any)) != 0 {
		t.Fatalf("failed rename visible in search: %v", sd)
	}
	if entries, _ := os.ReadDir(filepath.Join(e.dataDir, "storage", spaceA)); len(entries) == 0 {
		t.Fatalf("expected staging directory to exist")
	}
	// Retry same key after clearing hook succeeds cleanly.
	e.srv.v2.importHooks.beforeRename = nil
	retryResp, retryOut := e.importDaily(albumID, tokOwnerA, "fail-rename", "src:fail-rename", "未完成摘要", imgA)
	if retryResp.StatusCode != 201 {
		t.Fatalf("retry after rename interruption = %d %v", retryResp.StatusCode, retryOut)
	}

	// 2. Database write failure after the file was placed: no queryable version,
	// then restart and retry reclaims the placed original without a second file.
	e.srv.v2.importHooks.afterPlaceBeforeCommit = func(tx *v2store.WriteTx) error {
		return fmt.Errorf("injected db write failure")
	}
	failResp, failOut := e.importDaily(albumID, tokOwnerA, "fail-db", "src:fail-db", "写库失败摘要", imgB)
	if failResp.StatusCode != 500 {
		t.Fatalf("db write failure = %d %v", failResp.StatusCode, failOut)
	}
	if countTable(t, e, "assets") != 1 {
		t.Fatalf("db failure left asset row: %d", countTable(t, e, "assets"))
	}
	s2Resp, s2Out := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{"must": map[string]any{"keywords": []string{"写库失败摘要"}}})
	if sd := e.data(s2Resp, s2Out); len(sd["items"].([]any)) != 0 {
		t.Fatalf("failed db write visible in search: %v", sd)
	}
	e.restartServer()
	retry2Resp, retry2Out := e.importDaily(albumID, tokOwnerA, "fail-db", "src:fail-db", "写库失败摘要", imgB)
	if retry2Resp.StatusCode != 201 {
		t.Fatalf("retry after restart = %d %v", retry2Resp.StatusCode, retry2Out)
	}
	rowB, err := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, e.data(retry2Resp, retry2Out)["version_id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	pathB, err := e.srv.v2.resolveStoredAsset(rowB)
	if err != nil {
		t.Fatal(err)
	}
	onDiskB, err := os.ReadFile(pathB)
	if err != nil || !bytes.Equal(onDiskB, imgB) {
		t.Fatalf("reclaimed file content mismatch: %v", err)
	}
	searchOK, searchOKOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{"must": map[string]any{"keywords": []string{"写库失败摘要"}}})
	if items := e.data(searchOK, searchOKOut)["items"].([]any); len(items) != 1 {
		t.Fatalf("retry not searchable once: %v", items)
	}

	// 3. Concurrent identical-key retries create exactly one version and receipt.
	var wg sync.WaitGroup
	type res struct {
		status int
		out    map[string]any
		replay string
	}
	results := make([]res, 6)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			st, o, rp := concurrentUpload(e, albumID, tokOwnerA, "same-concurrent-key", dailyUploadFields(imgC, "src:conc", "并发同源摘要"), imgC)
			results[idx] = res{st, o, rp}
		}(i)
	}
	wg.Wait()
	firstVersion := ""
	for i, r := range results {
		if r.status != 201 {
			t.Fatalf("concurrent same-key %d status=%d out=%v", i, r.status, r.out)
		}
		data, _ := r.out["data"].(map[string]any)
		vid, _ := data["version_id"].(string)
		if vid == "" {
			t.Fatalf("concurrent same-key %d missing version: %v", i, r.out)
		}
		if firstVersion == "" {
			firstVersion = vid
		} else if vid != firstVersion {
			t.Fatalf("concurrent same-key produced different versions %s vs %s", firstVersion, vid)
		}
	}
	var rows, receipts int
	if err := e.srv.v2.store.DB().QueryRow(`SELECT COUNT(*) FROM assets WHERE sha256 = ?`, sha256HexBytes(imgC)).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("concurrent same-key asset rows = %d, want 1", rows)
	}
	if err := e.srv.v2.store.DB().QueryRow(`SELECT COUNT(*) FROM operations WHERE idempotency_key = 'same-concurrent-key'`).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if receipts != 1 {
		t.Fatalf("concurrent same-key receipts = %d, want 1", receipts)
	}

	// 4. Concurrent different keys with the same content/purpose reuse one version.
	imgD := makePNGFor(t, 16, 16, 12, 13, 14)
	resultsD := make([]res, 5)
	for i := range resultsD {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			st, o, rp := concurrentUpload(e, albumID, tokOwnerA, fmt.Sprintf("multi-key-%d", idx),
				dailyUploadFields(imgD, fmt.Sprintf("src:multi:%d", idx), "并发多来源摘要"), imgD)
			resultsD[idx] = res{st, o, rp}
		}(i)
	}
	wg.Wait()
	versionD := ""
	for i, r := range resultsD {
		if r.status != 201 && r.status != 200 {
			t.Fatalf("concurrent multi-key %d status=%d out=%v", i, r.status, r.out)
		}
		data, _ := r.out["data"].(map[string]any)
		vid, _ := data["version_id"].(string)
		if versionD == "" {
			versionD = vid
		} else if vid != versionD {
			t.Fatalf("concurrent multi-key split versions %s vs %s", versionD, vid)
		}
	}
	if err := e.srv.v2.store.DB().QueryRow(`SELECT COUNT(*) FROM assets WHERE sha256 = ?`, sha256HexBytes(imgD)).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("concurrent multi-key asset rows = %d, want 1", rows)
	}
}

func TestV2R17PreviewSecurityMissingAndGone(t *testing.T) {
	e := setupV2Env(t)
	_, albumID := e.createAlbumCID(tokOwnerA, "r17-create", "小蓝")
	img := makePNGFor(t, 12, 12, 33, 44, 55)
	resp, out := e.importDaily(albumID, tokOwnerA, "r17-imp", "src:r17", "预览用照片", img)
	if resp.StatusCode != 201 {
		t.Fatalf("import = %d %v", resp.StatusCode, out)
	}
	versionID := e.data(resp, out)["version_id"].(string)

	// Missing credentials -> 401.
	st, _, _, _ := e.previewMedia(albumID, versionID, "")
	if st != 401 {
		t.Fatalf("preview without auth = %d, want 401", st)
	}
	// Legacy owner, bound host, unbound host -> 403 for existing and missing target.
	e.bindHostToken(tokHost2, tokOwnerA, "r17-host-bind", []map[string]any{
		{"album_id": albumID, "scopes": `["read"]`, "is_default": true},
	})
	for _, tc := range []struct {
		name, token, version string
	}{
		{"legacy existing", tokLegacyOwnerA, versionID},
		{"legacy missing", tokLegacyOwnerA, "v-does-not-exist"},
		{"bound host existing", tokHost2, versionID},
		{"bound host missing", tokHost2, "v-does-not-exist"},
		{"unbound host existing", tokHost, versionID},
		{"unbound host missing", tokHost, "v-does-not-exist"},
	} {
		st, _, body, _ := e.previewMedia(albumID, tc.version, tc.token)
		if st != 403 {
			t.Fatalf("%s preview = %d %s, want 403", tc.name, st, string(body))
		}
		if strings.Contains(string(body), "storage/") || strings.Contains(string(body), versionID) {
			t.Fatalf("%s 403 body leaked target: %s", tc.name, string(body))
		}
	}
	// Cross-space manager and unknown manager targets both return 404.
	for _, tc := range []struct {
		name, album, version, token string
	}{
		{"other manager existing", albumID, versionID, tokOwnerB},
		{"other manager missing", albumID, "v-missing", tokOwnerB},
		{"own manager missing", albumID, "v-missing", tokOwnerA},
		{"own manager unknown album", "a-missing", versionID, tokOwnerA},
	} {
		st, _, _, _ := e.previewMedia(tc.album, tc.version, tc.token)
		if st != 404 {
			t.Fatalf("%s preview = %d, want 404", tc.name, st)
		}
	}
	// Admin preview is read-only and returns original bytes.
	ops := countTable(t, e, "operations")
	st, ct, body, hdr := e.previewMedia(albumID, versionID, tokOwnerA)
	if st != 200 || ct != "image/png" || !bytes.Equal(body, img) || hdr.Get("X-Content-SHA256") != sha256HexBytes(img) {
		t.Fatalf("admin preview = %d %q len=%d", st, ct, len(body))
	}
	if countTable(t, e, "operations") != ops || countTable(t, e, "deliveries") != 0 {
		t.Fatalf("preview had side effects")
	}
	// A corrupted/mismatched stored file returns 410 rather than serving bytes.
	row, err := e.srv.v2.store.GetAssetInAlbum(spaceA, albumID, versionID)
	if err != nil {
		t.Fatal(err)
	}
	path, _ := e.srv.v2.resolveStoredAsset(row)
	if err := os.WriteFile(path, makePNGFor(t, 12, 12, 1, 1, 1), 0o644); err != nil {
		t.Fatal(err)
	}
	if st, _, _, _ := e.previewMedia(albumID, versionID, tokOwnerA); st != 410 {
		t.Fatalf("corrupted preview = %d, want 410", st)
	}
	// Missing original file returns 410.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if st, _, _, _ := e.previewMedia(albumID, versionID, tokOwnerA); st != 410 {
		t.Fatalf("missing file preview = %d, want 410", st)
	}
}
