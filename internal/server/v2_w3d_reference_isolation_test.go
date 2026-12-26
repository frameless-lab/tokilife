package server

import (
	"strings"
	"testing"
)

func TestV2W3DReferenceAssetsIsolatedFromChatSearchAndVisibleToAdminProjection(t *testing.T) {
	e := setupV2Env(t)
	_, albumID := e.createAlbumCID(tokOwnerA, "w3d-create", "小满")
	e.bindHostToken(tokHost2, tokOwnerA, "w3d-host-bind", []map[string]any{
		{"album_id": albumID, "scopes": `["read","deliver"]`, "is_default": true},
	})

	faceBytes := makePNGFor(t, 16, 16, 11, 22, 33)
	bodyBytes := makePNGFor(t, 16, 16, 44, 55, 66)
	legacyRefDailyBytes := makePNGFor(t, 16, 16, 77, 88, 99)
	dailyBytes := makePNGFor(t, 16, 16, 101, 112, 123)

	// 1. Import 01 face anchor & 02 fullbody transparent as purpose=reference.
	rFace, oFace := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "w3d-face", map[string]any{
		"source_ref":     "studio:shot_01_face",
		"purpose":        "reference",
		"reference_kind": "face",
		"scene_tag":      "portrait_anchor",
		"sha256":         sha256HexBytes(faceBytes),
		"visual_summary": "正脸锚图",
	}, faceBytes)
	if rFace.StatusCode != 201 {
		t.Fatalf("import face ref = %d %v", rFace.StatusCode, oFace)
	}
	vFace := e.data(rFace, oFace)["version_id"].(string)

	rBody, oBody := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "w3d-body", map[string]any{
		"source_ref":     "studio:shot_02_body",
		"purpose":        "reference",
		"reference_kind": "character_art",
		"scene_tag":      "fullbody_transparent",
		"sha256":         sha256HexBytes(bodyBytes),
		"visual_summary": "全身透明立绘",
	}, bodyBytes)
	if rBody.StatusCode != 201 {
		t.Fatalf("import fullbody ref = %d %v", rBody.StatusCode, oBody)
	}
	vBody := e.data(rBody, oBody)["version_id"].(string)

	// Legacy misclassified daily row carrying portrait_anchor scene_tag.
	rLegacy, oLegacy := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "w3d-legacy", map[string]any{
		"source_ref":     "studio:legacy_face",
		"purpose":        "daily",
		"scene_tag":      "portrait_anchor",
		"sha256":         sha256HexBytes(legacyRefDailyBytes),
		"visual_summary": "正脸锚图",
	}, legacyRefDailyBytes)
	if rLegacy.StatusCode != 201 {
		t.Fatalf("import legacy ref = %d %v", rLegacy.StatusCode, oLegacy)
	}
	vLegacyRef := e.data(rLegacy, oLegacy)["version_id"].(string)

	// Normal daily life photo.
	rDaily, oDaily := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "w3d-daily", map[string]any{
		"source_ref":     "studio:shot_03_selfie",
		"purpose":        "daily",
		"scene_tag":      "desk",
		"time_slot":      "day",
		"sha256":         sha256HexBytes(dailyBytes),
		"visual_summary": "日间 · 书桌 · 第一人称自拍",
	}, dailyBytes)
	if rDaily.StatusCode != 201 {
		t.Fatalf("import daily photo = %d %v", rDaily.StatusCode, oDaily)
	}
	vDaily := e.data(rDaily, oDaily)["version_id"].(string)

	// 2. Host (chat) daily search returns ONLY normal daily photo and excludes all reference assets.
	resp, out := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost2, "", map[string]any{
		"purpose":            "daily",
		"allow_alternatives": true,
		"limit":              10,
	})
	data := e.data(resp, out)
	items := data["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["version_id"] != vDaily {
		t.Fatalf("host daily search must only return normal daily photo %s, got %v", vDaily, items)
	}
	if data["visible_count"].(float64) != 1 {
		t.Fatalf("visible_count = %v, want 1 (excluding reference & legacy anchor)", data["visible_count"])
	}
	serialized := canonicalJSON(out)
	for _, forbidden := range []string{vFace, vBody, vLegacyRef} {
		if strings.Contains(serialized, forbidden) {
			t.Fatalf("chat search leaked reference asset %s: %v", forbidden, out)
		}
	}

	// 3. Host cannot search purpose=reference or use admin-only album_references projection.
	if r, _ := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost2, "", map[string]any{"purpose": "reference"}); r.StatusCode != 422 {
		t.Fatalf("host purpose=reference status = %d, want 422", r.StatusCode)
	}
	if r, _ := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost2, "", map[string]any{"projection": "album_references"}); r.StatusCode != 422 {
		t.Fatalf("host album_references projection status = %d, want 422", r.StatusCode)
	}

	// 4. Host cannot deliver reference asset even by explicit version_id.
	if r, _ := e.do("POST", "/v2/albums/"+albumID+"/deliveries", tokHost2, "k-ref-deliver", map[string]any{
		"version_id":  vFace,
		"kind":        "daily",
		"session_ref": "sess-1",
	}); r.StatusCode != 422 {
		t.Fatalf("host reserve reference asset status = %d, want 422", r.StatusCode)
	}

	// 5. Admin album console can list reference assets (including legacy misclassified anchors) via album_references projection.
	refResp, refOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"projection": "album_references",
		"limit":      10,
	})
	refData := e.data(refResp, refOut)
	refItems := refData["items"].([]any)
	if len(refItems) != 3 {
		t.Fatalf("admin album_references count = %d, want 3 (2 explicit + 1 legacy): %v", len(refItems), refItems)
	}
	seenIDs := map[string]bool{}
	seenKind := map[string]bool{}
	for _, raw := range refItems {
		it := raw.(map[string]any)
		if vid, _ := it["version_id"].(string); vid != "" {
			seenIDs[vid] = true
		}
		if rk, _ := it["reference_kind"].(string); rk != "" {
			seenKind[rk] = true
		}
	}
	for _, wantID := range []string{vFace, vBody, vLegacyRef} {
		if !seenIDs[wantID] {
			t.Fatalf("album_references missing expected asset %s: %v", wantID, refItems)
		}
	}
	if !seenKind["face"] || !seenKind["character_art"] {
		t.Fatalf("expected face and character_art reference kinds, got %v", seenKind)
	}
}

func TestV2W3ELegacyChineseAndEnglishAnchorsIsolatedAndProjected(t *testing.T) {
	e := setupV2Env(t)
	_, albumID := e.createAlbumCID(tokOwnerA, "w3e-create", "白栞")
	e.bindHostToken(tokHost2, tokOwnerA, "w3e-host-bind", []map[string]any{
		{"album_id": albumID, "scopes": `["read","deliver"]`, "is_default": true},
	})

	uploadDaily := func(key, sourceRef, summary string, r, g, b byte) string {
		raw := makePNGFor(t, 16, 16, r, g, b)
		resp, out := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, key, map[string]any{
			"source_ref":     sourceRef,
			"purpose":        "daily",
			"sha256":         sha256HexBytes(raw),
			"visual_summary": summary,
		}, raw)
		if resp.StatusCode != 201 {
			t.Fatalf("upload %s = %d %v", key, resp.StatusCode, out)
		}
		return e.data(resp, out)["version_id"].(string)
	}

	// Historical purpose=daily rows with reference_kind=null and no scene_tag (e.g. 白栞 shot_11/shot_12).
	vZhFace := uploadDaily("w3e-zh-face", "studio:shot_11", "正脸锚图", 11, 21, 31)
	vZhBody := uploadDaily("w3e-zh-body", "studio:shot_12", "全身透明立绘", 41, 51, 61)
	vEnFace := uploadDaily("w3e-en-face", "studio:shot_13", "portrait_anchor front bust", 71, 81, 91)
	vEnBody := uploadDaily("w3e-en-body", "studio:shot_14", "fullbody_transparent rgba", 101, 111, 121)
	vDaily := uploadDaily("w3e-daily", "studio:shot_03", "午后 · 窗边 · 第一人称自拍", 131, 141, 151)

	legacyIDs := []string{vZhFace, vZhBody, vEnFace, vEnBody}

	// 1. Host chat daily search excludes 100% of legacy Chinese & English anchors.
	resp, out := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost2, "", map[string]any{
		"purpose":            "daily",
		"allow_alternatives": true,
		"limit":              10,
	})
	data := e.data(resp, out)
	items := data["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["version_id"] != vDaily {
		t.Fatalf("host daily search must only return %s, got %v", vDaily, items)
	}
	if data["visible_count"].(float64) != 1 {
		t.Fatalf("visible_count = %v, want 1", data["visible_count"])
	}
	serialized := canonicalJSON(out)
	for _, forbidden := range legacyIDs {
		if strings.Contains(serialized, forbidden) {
			t.Fatalf("host daily search leaked legacy anchor %s: %v", forbidden, out)
		}
	}

	// 2. Host cannot deliver or recall any legacy anchor by explicit version_id.
	for i, vid := range legacyIDs {
		if r, _ := e.do("POST", "/v2/albums/"+albumID+"/deliveries", tokHost2, "k-w3e-del-"+string(rune('a'+i)), map[string]any{
			"version_id":  vid,
			"kind":        "daily",
			"session_ref": "sess-w3e",
		}); r.StatusCode != 422 {
			t.Fatalf("host deliver legacy anchor %s status = %d, want 422", vid, r.StatusCode)
		}
		rRec, oRec := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost2, "", map[string]any{
			"version_id": vid,
		})
		recData := e.data(rRec, oRec)
		if recData["match"] != "none" {
			t.Fatalf("host recall legacy anchor %s match = %v, want none", vid, recData["match"])
		}
	}

	// 3. Admin album_references projection includes all 4 legacy anchors.
	refResp, refOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"projection": "album_references",
		"limit":      10,
	})
	refItems := e.data(refResp, refOut)["items"].([]any)
	if len(refItems) != len(legacyIDs) {
		t.Fatalf("album_references count = %d, want %d: %v", len(refItems), len(legacyIDs), refItems)
	}
	seenRef := map[string]bool{}
	for _, raw := range refItems {
		seenRef[raw.(map[string]any)["version_id"].(string)] = true
	}
	for _, want := range legacyIDs {
		if !seenRef[want] {
			t.Fatalf("album_references missing legacy anchor %s", want)
		}
	}

	// 4. Admin character_pack (daily) and Admin daily search exclude all 4 legacy anchors.
	packResp, packOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"projection": "character_pack",
		"purpose":    "daily",
		"limit":      10,
	})
	packItems := e.data(packResp, packOut)["items"].([]any)
	if len(packItems) != 1 || packItems[0].(map[string]any)["version_id"] != vDaily {
		t.Fatalf("character_pack daily must only contain %s, got %v", vDaily, packItems)
	}

	adminDailyResp, adminDailyOut := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokOwnerA, "", map[string]any{
		"purpose": "daily",
		"limit":   10,
	})
	adminDailyItems := e.data(adminDailyResp, adminDailyOut)["items"].([]any)
	if len(adminDailyItems) != 1 || adminDailyItems[0].(map[string]any)["version_id"] != vDaily {
		t.Fatalf("admin daily search must exclude legacy anchors and return only %s, got %v", vDaily, adminDailyItems)
	}
}
