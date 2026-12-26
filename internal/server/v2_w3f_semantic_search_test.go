package server

import (
	"strings"
	"testing"
)

func TestV2W3FSemanticKeywordSearchAndReferenceExclusion(t *testing.T) {
	e := setupV2Env(t)
	_, albumID := e.createAlbumCID(tokOwnerA, "w3f-create", "小满")
	e.bindHostToken(tokHost2, tokOwnerA, "w3f-host-bind", []map[string]any{
		{"album_id": albumID, "scopes": `["read","deliver"]`, "is_default": true},
	})

	// 1. Upload 01/02 reference assets + legacy Chinese & English anchors with matching tags to verify 100% exclusion.
	refFace := makePNGFor(t, 16, 16, 10, 20, 30)
	r1, o1 := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "w3f-ref-face", map[string]any{
		"source_ref":     "studio:shot_01_face",
		"purpose":        "reference",
		"reference_kind": "face",
		"scene_tag":      "portrait_anchor",
		"sha256":         sha256HexBytes(refFace),
		"visual_summary": "正脸锚图",
		"tags":           `["热饮","随手拍"]`,
	}, refFace)
	if r1.StatusCode != 201 {
		t.Fatalf("upload ref face = %d %v", r1.StatusCode, o1)
	}
	vRefFace := e.data(r1, o1)["version_id"].(string)

	legacyAnchorCN := makePNGFor(t, 16, 16, 20, 30, 40)
	r2, o2 := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "w3f-legacy-cn", map[string]any{
		"source_ref":     "studio:legacy_cn",
		"purpose":        "daily",
		"sha256":         sha256HexBytes(legacyAnchorCN),
		"visual_summary": "全身透明立绘 · 喝热饮 随手拍",
		"tags":           `["热饮","杯子","随手拍"]`,
	}, legacyAnchorCN)
	if r2.StatusCode != 201 {
		t.Fatalf("upload legacy cn anchor = %d %v", r2.StatusCode, o2)
	}
	vLegacyCN := e.data(r2, o2)["version_id"].(string)

	legacyAnchorEN := makePNGFor(t, 16, 16, 30, 40, 50)
	r3, o3 := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "w3f-legacy-en", map[string]any{
		"source_ref":     "studio:legacy_en",
		"purpose":        "daily",
		"scene_tag":      "portrait_anchor",
		"sha256":         sha256HexBytes(legacyAnchorEN),
		"visual_summary": "portrait_anchor 喝热饮",
		"tags":           `["热饮","随手拍"]`,
	}, legacyAnchorEN)
	if r3.StatusCode != 201 {
		t.Fatalf("upload legacy en anchor = %d %v", r3.StatusCode, o3)
	}
	vLegacyEN := e.data(r3, o3)["version_id"].(string)

	// 2. Upload two daily photos:
	//    - photoBest: concise UI summary + rich semantic tags matching both "热饮" and "随手拍"
	//    - photoCupOnly: concise UI summary + only "杯子" tag (lower match score)
	//    - photoUnrelated: desk book photo (should not match "喝热饮")
	bestBytes := makePNGFor(t, 16, 16, 100, 120, 140)
	rBest, oBest := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "w3f-best", map[string]any{
		"source_ref":     "studio:shot_04_hot_drink",
		"purpose":        "daily",
		"scene_tag":      "sofa",
		"time_slot":      "evening",
		"sha256":         sha256HexBytes(bestBytes),
		"visual_summary": "傍晚 · 客厅沙发 · 第一人称随手拍",
		"tags":           `["傍晚","客厅","沙发","随手拍","热饮","杯子","茶几","毛毯"]`,
	}, bestBytes)
	if rBest.StatusCode != 201 {
		t.Fatalf("upload best daily = %d %v", rBest.StatusCode, oBest)
	}
	vBest := e.data(rBest, oBest)["version_id"].(string)

	cupBytes := makePNGFor(t, 16, 16, 150, 160, 170)
	rCup, oCup := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "w3f-cup", map[string]any{
		"source_ref":     "studio:shot_03_cup_only",
		"purpose":        "daily",
		"scene_tag":      "desk",
		"time_slot":      "day",
		"sha256":         sha256HexBytes(cupBytes),
		"visual_summary": "日间 · 书桌 · 第一人称自拍",
		"tags":           `["日间","书桌","自拍","杯子"]`,
	}, cupBytes)
	if rCup.StatusCode != 201 {
		t.Fatalf("upload cup daily = %d %v", rCup.StatusCode, oCup)
	}
	vCup := e.data(rCup, oCup)["version_id"].(string)

	unrelatedBytes := makePNGFor(t, 16, 16, 200, 210, 220)
	rUnrel, oUnrel := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "w3f-unrelated", map[string]any{
		"source_ref":     "studio:shot_03_bed",
		"purpose":        "daily",
		"scene_tag":      "bed",
		"time_slot":      "late_night",
		"sha256":         sha256HexBytes(unrelatedBytes),
		"visual_summary": "深夜 · 卧室床边 · 第一人称自拍",
		"tags":           `["深夜","卧室","床边","自拍","抱枕"]`,
	}, unrelatedBytes)
	if rUnrel.StatusCode != 201 {
		t.Fatalf("upload unrelated daily = %d %v", rUnrel.StatusCode, oUnrel)
	}
	vUnrelated := e.data(rUnrel, oUnrel)["version_id"].(string)

	// 3. Query "喝热饮": must hit vBest first (verb-stripped "热饮" > beverage clue "杯子") and exclude vUnrelated & all anchors.
	resp1, out1 := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost2, "", map[string]any{
		"purpose": "daily",
		"must":    map[string]any{"keywords": []string{"喝热饮"}},
		"limit":   5,
	})
	d1 := e.data(resp1, out1)
	items1 := d1["items"].([]any)
	if len(items1) != 2 {
		t.Fatalf("query 喝热饮 items = %d, want 2: %v", len(items1), items1)
	}
	if items1[0].(map[string]any)["version_id"] != vBest {
		t.Fatalf("query 喝热饮 top hit = %v, want %s", items1[0].(map[string]any)["version_id"], vBest)
	}
	if items1[1].(map[string]any)["version_id"] != vCup {
		t.Fatalf("query 喝热饮 second hit = %v, want %s", items1[1].(map[string]any)["version_id"], vCup)
	}
	raw1 := canonicalJSON(out1)
	for _, forbidden := range []string{vRefFace, vLegacyCN, vLegacyEN, vUnrelated} {
		if strings.Contains(raw1, forbidden) {
			t.Fatalf("query 喝热饮 leaked %s: %v", forbidden, out1)
		}
	}

	// 4. Compound multi-word query "喝热饮 随手拍": vBest matches both tokens and ranks #1.
	resp2, out2 := e.do("POST", "/v2/albums/"+albumID+"/photos/search", tokHost2, "", map[string]any{
		"purpose": "daily",
		"must":    map[string]any{"keywords": []string{"喝热饮 随手拍"}},
		"limit":   5,
	})
	d2 := e.data(resp2, out2)
	items2 := d2["items"].([]any)
	if len(items2) < 1 || items2[0].(map[string]any)["version_id"] != vBest {
		t.Fatalf("query 喝热饮 随手拍 top hit = %v, want %s", items2, vBest)
	}
	raw2 := canonicalJSON(out2)
	for _, forbidden := range []string{vRefFace, vLegacyCN, vLegacyEN, vUnrelated} {
		if strings.Contains(raw2, forbidden) {
			t.Fatalf("query 喝热饮 随手拍 leaked %s: %v", forbidden, out2)
		}
	}
}
