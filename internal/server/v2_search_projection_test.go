package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestV2R09CharacterPackProjectionAuthAndIsolation(t *testing.T) {
	e := setupV2Env(t)
	_, albumID := e.createAlbumCID(tokOwnerA, "r09p-create", "林晚")
	img := makePNGFor(t, 16, 16, 10, 20, 30)
	resp, out := e.importDaily(albumID, tokOwnerA, "r09p-a", "src:a", "客厅沙发上的照片", img)
	if resp.StatusCode != 201 {
		t.Fatalf("import daily = %d %v", resp.StatusCode, out)
	}
	e.bindHostToken(tokHost2, tokOwnerA, "r09p-host-bind", []map[string]any{
		{"album_id": albumID, "scopes": `["read"]`, "is_default": true},
	})
	path := "/v2/albums/" + albumID + "/photos/search"

	// Non-admin host sending projection must hit unknown field rejection (422) and leak no projection data.
	st, body := rawJSON(e, http.MethodPost, path, tokHost2, "", map[string]any{
		"projection": "character_pack",
		"purpose":    "daily",
		"limit":      10,
	}, nil)
	if st != http.StatusUnprocessableEntity {
		t.Fatalf("host projection status = %d %v, want 422", st, body)
	}
	if errObj, _ := body["error"].(map[string]any); errObj["code"] != "invalid_argument" {
		t.Fatalf("host projection error = %v, want invalid_argument", body)
	}
	if _, hasData := body["data"]; hasData {
		t.Fatalf("host projection leaked data: %v", body)
	}

	// Cross-space admin must be rejected with 404.
	st, body = rawJSON(e, http.MethodPost, path, tokOwnerB, "", map[string]any{
		"projection": "character_pack",
		"purpose":    "daily",
	}, nil)
	if st != http.StatusNotFound {
		t.Fatalf("cross-space projection status = %d %v, want 404", st, body)
	}

	// Normal R09 host search remains 100% unchanged (no projection, no sha256).
	st, body = rawJSON(e, http.MethodPost, path, tokHost2, "", map[string]any{
		"purpose": "daily",
		"limit":   5,
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("normal host search status = %d %v", st, body)
	}
	data := body["data"].(map[string]any)
	if _, hasProj := data["projection"]; hasProj {
		t.Fatalf("normal host search unexpectedly contains projection: %v", data)
	}
	if _, hasInv := data["inventory_revision"]; hasInv {
		t.Fatalf("normal host search unexpectedly contains inventory_revision: %v", data)
	}
	items := data["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("normal host search items = %d, want 1", len(items))
	}
	first := items[0].(map[string]any)
	if _, hasSHA := first["sha256"]; hasSHA {
		t.Fatalf("normal host search leaked sha256: %v", first)
	}
	if _, hasAvail := first["availability"]; hasAvail {
		t.Fatalf("normal host search leaked availability: %v", first)
	}

	// Normal R09 admin search without projection also stays unchanged.
	st, body = rawJSON(e, http.MethodPost, path, tokOwnerA, "", map[string]any{
		"purpose": "daily",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("normal admin search = %d %v", st, body)
	}
	adminData := body["data"].(map[string]any)
	if _, hasProj := adminData["projection"]; hasProj {
		t.Fatalf("normal admin search unexpectedly contains projection: %v", adminData)
	}
	if _, hasMatch := adminData["match"]; !hasMatch {
		t.Fatalf("normal admin search missing match field: %v", adminData)
	}

	// B-06: normal R09 admin request with trailing data preserves exact readV2Body reason.
	reqTrail, err := http.NewRequest(http.MethodPost, e.ts.URL+path, bytes.NewReader([]byte("{}{}")))
	if err != nil {
		t.Fatal(err)
	}
	reqTrail.Header.Set("Authorization", "Bearer "+tokOwnerA)
	reqTrail.Header.Set("Content-Type", "application/json")
	trailResp, trailOut := e.doReq(reqTrail)
	if trailResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("trailing data status = %d %v, want 422", trailResp.StatusCode, trailOut)
	}
	if errObj, _ := trailOut["error"].(map[string]any); errObj["code"] != "invalid_argument" || errObj["reason"] != "trailing data" {
		t.Fatalf("trailing data error = %v, want invalid_argument with reason 'trailing data'", trailOut)
	}
}

func TestV2R09CharacterPackProjectionValidation(t *testing.T) {
	e := setupV2Env(t)
	_, albumID := e.createAlbumCID(tokOwnerA, "r09pv-create", "小夏")
	path := "/v2/albums/" + albumID + "/photos/search"

	cases := []struct {
		name string
		body map[string]any
	}{
		{"invalid projection", map[string]any{"projection": "other", "purpose": "daily"}},
		{"null projection", map[string]any{"projection": nil, "purpose": "daily"}},
		{"missing purpose", map[string]any{"projection": "character_pack"}},
		{"invalid purpose", map[string]any{"projection": "character_pack", "purpose": "draft"}},
		{"whitespace purpose", map[string]any{"projection": "character_pack", "purpose": " daily "}},
		{"null purpose", map[string]any{"projection": "character_pack", "purpose": nil}},
		{"limit zero", map[string]any{"projection": "character_pack", "purpose": "daily", "limit": 0}},
		{"limit null", map[string]any{"projection": "character_pack", "purpose": "daily", "limit": nil}},
		{"limit too large", map[string]any{"projection": "character_pack", "purpose": "daily", "limit": 11}},
		{"cursor null", map[string]any{"projection": "character_pack", "purpose": "daily", "cursor": nil}},
		{"cursor empty", map[string]any{"projection": "character_pack", "purpose": "daily", "cursor": ""}},
		{"mix must", map[string]any{"projection": "character_pack", "purpose": "daily", "must": map[string]any{"room": "living"}}},
		{"mix prefer", map[string]any{"projection": "character_pack", "purpose": "daily", "prefer": map[string]any{"room": "living"}}},
		{"mix history", map[string]any{"projection": "character_pack", "purpose": "daily", "history": "unshared"}},
		{"mix allow_alternatives", map[string]any{"projection": "character_pack", "purpose": "daily", "allow_alternatives": true}},
		{"mix recall", map[string]any{"projection": "character_pack", "purpose": "daily", "recall": map[string]any{"latest": true}}},
		{"mix version_id", map[string]any{"projection": "character_pack", "purpose": "daily", "version_id": "v1"}},
		{"mix null must", map[string]any{"projection": "character_pack", "purpose": "daily", "must": nil}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, out := rawJSON(e, http.MethodPost, path, tokOwnerA, "", tc.body, nil)
			if st != http.StatusUnprocessableEntity {
				t.Fatalf("%s: status = %d %v, want 422", tc.name, st, out)
			}
			if errObj, _ := out["error"].(map[string]any); errObj["code"] != "invalid_argument" {
				t.Fatalf("%s: code = %v, want invalid_argument", tc.name, out)
			}
		})
	}
}

func TestV2R09CharacterPackProjectionPaginationRevokedAndConflict(t *testing.T) {
	e := setupV2Env(t)
	_, albumID := e.createAlbumCID(tokOwnerA, "r09pp-create", "小晴")
	_, albumID2 := e.createAlbumCID(tokOwnerA, "r09pp-create-2", "小雨")
	path := "/v2/albums/" + albumID + "/photos/search"

	// Empty album returns items: [], next_cursor: "".
	st, emptyOut := rawJSON(e, http.MethodPost, path, tokOwnerA, "", map[string]any{
		"projection": "character_pack",
		"purpose":    "daily",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("empty projection = %d %v", st, emptyOut)
	}
	emptyData := emptyOut["data"].(map[string]any)
	if emptyData["projection"] != "character_pack" || emptyData["next_cursor"] != "" {
		t.Fatalf("unexpected empty projection metadata: %v", emptyData)
	}
	if len(emptyData["items"].([]any)) != 0 {
		t.Fatalf("expected empty items, got %v", emptyData["items"])
	}

	// Import 3 daily photos (revoke the 2nd) and 2 try_on photos with same outfit_id.
	var dailyVIDs []string
	for i := 0; i < 3; i++ {
		img := makePNGFor(t, 16, 16, uint8(10+i*20), 40, 50)
		fields := dailyUploadFields(img, fmt.Sprintf("src:d%d", i), fmt.Sprintf("日常照片 %d", i))
		fields["character_note"] = "PRIVATE_NOTE_DO_NOT_LEAK"
		resp, out := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, fmt.Sprintf("r09pp-d%d", i), fields, img)
		if resp.StatusCode != 201 {
			t.Fatalf("import daily %d = %d %v", i, resp.StatusCode, out)
		}
		dailyVIDs = append(dailyVIDs, e.data(resp, out)["version_id"].(string))
	}
	for i := 0; i < 2; i++ {
		img := makePNGFor(t, 16, 16, uint8(100+i*20), 60, 70)
		fields := map[string]any{
			"purpose":        "try_on",
			"source_ref":     fmt.Sprintf("src:t%d", i),
			"visual_summary": fmt.Sprintf("穿搭试穿照 %d", i),
			"outfit_id":      "outfit-local-secret-01",
			"sha256":         sha256HexBytes(img),
		}
		resp, out := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, fmt.Sprintf("r09pp-t%d", i), fields, img)
		if resp.StatusCode != 201 {
			t.Fatalf("import try_on %d = %d %v", i, resp.StatusCode, out)
		}
	}

	// Revoke daily[1].
	revReq := e.albumRequest(http.MethodDelete, "/v2/albums/"+albumID+"/photos/"+dailyVIDs[1], tokOwnerA, "r09pp-rev", nil)
	revReq.Header.Set("If-Match", `"1"`)
	if r, o := e.doReq(revReq); r.StatusCode != 200 {
		t.Fatalf("revoke daily[1] = %d %v", r.StatusCode, o)
	}

	// Paginate daily with limit=2 (must yield all 3 including removed).
	var seenDaily []map[string]any
	cursor := ""
	firstInvRev := ""
	for {
		req := map[string]any{
			"projection": "character_pack",
			"purpose":    "daily",
			"limit":      2,
		}
		if cursor != "" {
			req["cursor"] = cursor
		}
		st, out := rawJSON(e, http.MethodPost, path, tokOwnerA, "", req, nil)
		if st != http.StatusOK {
			t.Fatalf("daily page = %d %v", st, out)
		}
		d := out["data"].(map[string]any)
		inv := d["inventory_revision"].(string)
		if firstInvRev == "" {
			firstInvRev = inv
		} else if inv != firstInvRev {
			t.Fatalf("inventory_revision mismatch across daily pages: %s vs %s", firstInvRev, inv)
		}
		for _, rawIt := range d["items"].([]any) {
			seenDaily = append(seenDaily, rawIt.(map[string]any))
		}
		cursor = d["next_cursor"].(string)
		if cursor == "" {
			break
		}
	}
	if len(seenDaily) != 3 {
		t.Fatalf("daily pagination count = %d, want 3 (including removed)", len(seenDaily))
	}

	sawRemoved := false
	for i, it := range seenDaily {
		if i > 0 && it["version_id"].(string) <= seenDaily[i-1]["version_id"].(string) {
			t.Fatalf("items not strictly sorted by version_id ASC: %v vs %v", seenDaily[i-1]["version_id"], it["version_id"])
		}
		if _, hasNote := it["character_note"]; hasNote {
			t.Fatalf("projection leaked character_note: %v", it)
		}
		if _, hasStorage := it["storage_ref"]; hasStorage {
			t.Fatalf("projection leaked storage_ref: %v", it)
		}
		if it["availability"] == "removed" {
			sawRemoved = true
			if _, hasSummary := it["visual_summary"]; hasSummary {
				t.Fatalf("removed item must not include visual_summary: %v", it)
			}
			if _, hasTags := it["tags"]; hasTags {
				t.Fatalf("removed item must not include tags: %v", it)
			}
			if len(it) != 6 {
				t.Fatalf("removed item must have exactly 6 common fields, got %v", it)
			}
		} else if it["availability"] == "current" {
			if _, hasSummary := it["visual_summary"]; !hasSummary {
				t.Fatalf("current item missing visual_summary: %v", it)
			}
			if _, hasTags := it["tags"]; !hasTags {
				t.Fatalf("current item missing tags: %v", it)
			}
			if _, hasSceneID := it["scene_id"]; !hasSceneID {
				t.Fatalf("current item missing scene_id key (should be null): %v", it)
			}
		}
	}
	if !sawRemoved {
		t.Fatalf("expected to see removed item across daily pages, got %v", seenDaily)
	}

	// Try_on page must carry identical inventory_revision.
	st, tOut := rawJSON(e, http.MethodPost, path, tokOwnerA, "", map[string]any{
		"projection": "character_pack",
		"purpose":    "try_on",
		"limit":      10,
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("try_on page = %d %v", st, tOut)
	}
	tData := tOut["data"].(map[string]any)
	if tData["inventory_revision"].(string) != firstInvRev {
		t.Fatalf("cross-purpose inventory_revision mismatch: %s vs %s", tData["inventory_revision"], firstInvRev)
	}

	// Get a cursor for daily limit=1, verify cross-scope/tampered cursor returns 422.
	st, cOut := rawJSON(e, http.MethodPost, path, tokOwnerA, "", map[string]any{
		"projection": "character_pack",
		"purpose":    "daily",
		"limit":      1,
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("cursor fetch = %d %v", st, cOut)
	}
	dailyCursor := cOut["data"].(map[string]any)["next_cursor"].(string)
	if dailyCursor == "" {
		t.Fatal("expected non-empty daily cursor")
	}

	// Cross-purpose cursor -> 422.
	if st, out := rawJSON(e, http.MethodPost, path, tokOwnerA, "", map[string]any{
		"projection": "character_pack",
		"purpose":    "try_on",
		"cursor":     dailyCursor,
	}, nil); st != http.StatusUnprocessableEntity {
		t.Fatalf("cross-purpose cursor status = %d %v, want 422", st, out)
	}
	// Cross-album cursor -> 422.
	if st, out := rawJSON(e, http.MethodPost, "/v2/albums/"+albumID2+"/photos/search", tokOwnerA, "", map[string]any{
		"projection": "character_pack",
		"purpose":    "daily",
		"cursor":     dailyCursor,
	}, nil); st != http.StatusUnprocessableEntity {
		t.Fatalf("cross-album cursor status = %d %v, want 422", st, out)
	}
	// Tampered cursor -> 422.
	if st, out := rawJSON(e, http.MethodPost, path, tokOwnerA, "", map[string]any{
		"projection": "character_pack",
		"purpose":    "daily",
		"cursor":     "not-a-valid-cursor",
	}, nil); st != http.StatusUnprocessableEntity {
		t.Fatalf("tampered cursor status = %d %v, want 422", st, out)
	}
	// Tampered pagination position (valid base64+JSON, invalid HMAC) -> 422 invalid_argument.
	pB64, sB64, okSplit := strings.Cut(dailyCursor, ".")
	if !okSplit {
		t.Fatalf("expected signed cursor with '.', got %q", dailyCursor)
	}
	rawPayload, err := base64.RawURLEncoding.DecodeString(pB64)
	if err != nil {
		t.Fatalf("decode cursor payload: %v", err)
	}
	var cMap map[string]any
	if err := json.Unmarshal(rawPayload, &cMap); err != nil {
		t.Fatalf("unmarshal cursor payload: %v", err)
	}
	cMap["after"] = "tampered_version_id"
	tamperedPayload, _ := json.Marshal(cMap)
	tamperedCursor := base64.RawURLEncoding.EncodeToString(tamperedPayload) + "." + sB64
	if st, out := rawJSON(e, http.MethodPost, path, tokOwnerA, "", map[string]any{
		"projection": "character_pack",
		"purpose":    "daily",
		"cursor":     tamperedCursor,
	}, nil); st != http.StatusUnprocessableEntity {
		t.Fatalf("tampered cursor position status = %d %v, want 422", st, out)
	} else if errObj, _ := out["error"].(map[string]any); errObj["code"] != "invalid_argument" {
		t.Fatalf("tampered cursor code = %v, want invalid_argument", out)
	}
	// Normal search cursor passed to projection -> 422.
	normCursor := encodeCursor(albumID, "scope", 1)
	if st, out := rawJSON(e, http.MethodPost, path, tokOwnerA, "", map[string]any{
		"projection": "character_pack",
		"purpose":    "daily",
		"cursor":     normCursor,
	}, nil); st != http.StatusUnprocessableEntity {
		t.Fatalf("normal cursor in projection status = %d %v, want 422", st, out)
	}

	// Modify album mid-pagination -> 409 album_changed.
	imgNew := makePNGFor(t, 16, 16, 200, 210, 220)
	if r, o := e.importDaily(albumID, tokOwnerA, "r09pp-new", "src:new", "新增照片", imgNew); r.StatusCode != 201 {
		t.Fatalf("import new = %d %v", r.StatusCode, o)
	}
	st, chOut := rawJSON(e, http.MethodPost, path, tokOwnerA, "", map[string]any{
		"projection": "character_pack",
		"purpose":    "daily",
		"limit":      1,
		"cursor":     dailyCursor,
	}, nil)
	if st != http.StatusConflict {
		t.Fatalf("stale cursor after album change status = %d %v, want 409", st, chOut)
	}
	if errObj, _ := chOut["error"].(map[string]any); errObj["code"] != "album_changed" {
		t.Fatalf("expected album_changed error, got %v", chOut)
	}

	// Sanity check raw JSON string contains no private note.
	rawStr, _ := json.Marshal(seenDaily)
	if string(rawStr) == "" || containsSubstr(string(rawStr), "PRIVATE_NOTE_DO_NOT_LEAK") {
		t.Fatalf("projection leaked private note in JSON")
	}
}

func containsSubstr(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestV2R09CharacterPackProjectionTryOnArchivedMissingAndEmptyPurpose(t *testing.T) {
	e := setupV2Env(t)
	_, albumID := e.createAlbumCID(tokOwnerA, "r09px-create", "小悠")
	path := "/v2/albums/" + albumID + "/photos/search"

	// Import 3 try_on photos (daily stays empty).
	var tryOnVIDs []string
	var firstPhotoID string
	for i := 0; i < 3; i++ {
		img := makePNGFor(t, 16, 16, uint8(30+i*30), 90, 120)
		fields := map[string]any{
			"purpose":        "try_on",
			"source_ref":     fmt.Sprintf("src:xt%d", i),
			"visual_summary": fmt.Sprintf("试穿照 %d", i),
			"outfit_id":      "outfit-xt-01",
			"sha256":         sha256HexBytes(img),
		}
		resp, out := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, fmt.Sprintf("r09px-t%d", i), fields, img)
		if resp.StatusCode != 201 {
			t.Fatalf("import try_on %d = %d %v", i, resp.StatusCode, out)
		}
		d := e.data(resp, out)
		tryOnVIDs = append(tryOnVIDs, d["version_id"].(string))
		if i == 0 {
			firstPhotoID = d["photo_id"].(string)
		}
	}

	// Replace try_on[0] so old version becomes archived.
	imgRep := makePNGFor(t, 16, 16, 220, 180, 140)
	repFields := map[string]any{
		"purpose":        "try_on",
		"source_ref":     "src:xt0-rep",
		"visual_summary": "试穿照 0 替换版",
		"outfit_id":      "outfit-xt-01",
		"photo_id":       firstPhotoID,
		"sha256":         sha256HexBytes(imgRep),
	}
	if r, o := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "r09px-rep", repFields, imgRep); r.StatusCode != 201 {
		t.Fatalf("replace try_on[0] = %d %v", r.StatusCode, o)
	}

	// Mark try_on[2] as missing in store to test projection common-fields-only behavior.
	if _, err := e.srv.v2.store.DB().Exec(`UPDATE assets SET availability = 'missing' WHERE version_id = ?`, tryOnVIDs[2]); err != nil {
		t.Fatalf("mark missing: %v", err)
	}

	// Empty daily purpose and non-empty try_on purpose must return identical inventory_revision.
	st, dOut := rawJSON(e, http.MethodPost, path, tokOwnerA, "", map[string]any{
		"projection": "character_pack",
		"purpose":    "daily",
		"limit":      10,
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("empty daily projection = %d %v", st, dOut)
	}
	dData := dOut["data"].(map[string]any)
	if len(dData["items"].([]any)) != 0 {
		t.Fatalf("expected 0 daily items, got %v", dData["items"])
	}
	dailyInv := dData["inventory_revision"].(string)

	// Paginate try_on with limit=1 across all 4 versions (2 current + 1 archived + 1 missing).
	var seen []map[string]any
	cursor := ""
	pages := 0
	for {
		req := map[string]any{
			"projection": "character_pack",
			"purpose":    "try_on",
			"limit":      1,
		}
		if cursor != "" {
			req["cursor"] = cursor
		}
		st, out := rawJSON(e, http.MethodPost, path, tokOwnerA, "", req, nil)
		if st != http.StatusOK {
			t.Fatalf("try_on page %d = %d %v", pages, st, out)
		}
		data := out["data"].(map[string]any)
		if data["inventory_revision"].(string) != dailyInv {
			t.Fatalf("inventory_revision mismatch between empty daily and try_on page %d", pages)
		}
		for _, it := range data["items"].([]any) {
			seen = append(seen, it.(map[string]any))
		}
		pages++
		cursor = data["next_cursor"].(string)
		if cursor == "" {
			break
		}
	}
	if len(seen) != 4 || pages != 4 {
		t.Fatalf("try_on pagination got %d items across %d pages, want 4/4", len(seen), pages)
	}
	sawArchived, sawMissing := false, false
	for _, it := range seen {
		av := it["availability"].(string)
		if av == "archived" {
			sawArchived = true
			if len(it) != 6 {
				t.Fatalf("archived row must have exactly 6 common fields, got %v", it)
			}
		} else if av == "missing" {
			sawMissing = true
			if len(it) != 6 {
				t.Fatalf("missing row must have exactly 6 common fields, got %v", it)
			}
		}
	}
	if !sawArchived || !sawMissing {
		t.Fatalf("expected both archived and missing rows, got archived=%v missing=%v", sawArchived, sawMissing)
	}
}

