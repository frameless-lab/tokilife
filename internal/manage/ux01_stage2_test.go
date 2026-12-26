package manage

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func makeStage2TestPNG(t *testing.T, seed byte) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{R: seed + byte(x), G: seed + byte(y), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func testSHA256File(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func fxJSONReq(t *testing.T, fx *stage3Fixture, method, path, cookie, csrf string, body any, extra map[string]string) (*http.Response, []byte) {
	t.Helper()
	var b []byte
	if body != nil {
		var err error
		b, err = json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
	}
	headers := map[string]string{}
	if cookie != "" {
		headers["Cookie"] = manageCookieName + "=" + cookie
	}
	if method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete {
		headers["Origin"] = fx.ts.URL
		headers["Sec-Fetch-Site"] = "same-origin"
		headers["X-Tokilife-CSRF"] = csrf
		if body != nil {
			headers["Content-Type"] = "application/json"
		}
	}
	for k, v := range extra {
		headers[k] = v
	}
	return fx.do(method, path, b, headers)
}

func fxAddCharacter(fx *stage3Fixture, charID, name, albumID string) {
	fx.core.mu.Lock()
	defer fx.core.mu.Unlock()
	fx.core.chars[charID] = map[string]any{
		"character_id":   charID,
		"space_id":       testSpaceID,
		"display_name":   name,
		"revision":       1,
		"album_id":       albumID,
		"album_revision": 1,
		"mode":           "standalone",
		"timezone":       "Asia/Shanghai",
	}
	fx.core.albumByChar[charID] = albumID
	fx.core.albums[albumID] = &stage2Album{
		albumID: albumID, characterID: charID, mode: "standalone", timezone: "Asia/Shanghai", name: name,
	}
}

// U2-06: Multi-tier whitelist authorization progression and revocation.
func TestUX01Stage2MultiTierAuthorizationAndRevoke(t *testing.T) {
	fx := newStage3Fixture(t)
	fxAddCharacter(fx, "char_a", "阿渔", "alb_a")
	fxAddCharacter(fx, "char_b", "小夏", "alb_b")

	// Start with an existing binding that already grants alb_b ["read"].
	fx.ext.addBinding("bind_u206", testSpaceID, "dsh-test", "active", 1, []stage3GrantState{
		{AlbumID: "alb_b", Scopes: []string{"read"}, IsDefault: true, Revision: 1},
	})

	cookie, csrf := fx.session()
	fx.startHost()

	// Invalid scope combinations must be rejected with 422 and zero R06 writes.
	invalidBodies := []map[string]any{
		{"album_id": "alb_a", "confirm": true, "scopes": []string{"deliver"}},
		{"album_id": "alb_a", "confirm": true, "scopes": []string{"read", "read"}},
		{"album_id": "alb_a", "confirm": true, "scopes": []string{"read", "admin"}},
		{"album_id": "alb_a", "confirm": true, "tier": "read", "scopes": []string{"read", "deliver"}},
	}
	for i, body := range invalidBodies {
		resp, raw := fxJSONReq(t, fx, http.MethodPost, "/manage/api/authorization/confirm", cookie, csrf, body, nil)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("case %d: expected 422, got %d %s", i, resp.StatusCode, raw)
		}
	}
	fx.ext.mu.Lock()
	r06Before := fx.ext.r06Calls
	fx.ext.mu.Unlock()
	if r06Before != 0 {
		t.Fatalf("expected 0 R06 calls on invalid scopes, got %d", r06Before)
	}

	// Whitelist progression: ["read"] -> ["read","deliver"] -> ["read","deliver","request_image"] -> [].
	steps := []struct {
		name   string
		scopes []string
		tier   string
	}{
		{"read", []string{"read"}, "read"},
		{"read_deliver", []string{"read", "deliver"}, "read_deliver"},
		{"read_deliver_request_image", []string{"read", "deliver", "request_image"}, "read_deliver_request_image"},
		{"none_revoke", []string{}, "none"},
	}

	for _, step := range steps {
		resp, raw := fxJSONReq(t, fx, http.MethodPost, "/manage/api/authorization/confirm", cookie, csrf, map[string]any{
			"album_id": "alb_a",
			"confirm":  true,
			"scopes":   step.scopes,
			"tier":     step.tier,
		}, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("step %s: confirm failed %d %s", step.name, resp.StatusCode, raw)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("step %s: decode: %v", step.name, err)
		}
		op, _ := out["operation"].(map[string]any)
		if op == nil || op["phase"] != authzPhaseDone {
			t.Fatalf("step %s: expected phase=done, got %v", step.name, op)
		}

		// Verify exact Core binding grant state and that alb_b is preserved.
		fx.ext.mu.Lock()
		b := fx.ext.bindings["bind_u206"]
		var foundA *stage3GrantState
		var foundB *stage3GrantState
		for i := range b.Grants {
			if b.Grants[i].Revoked {
				continue
			}
			switch b.Grants[i].AlbumID {
			case "alb_a":
				g := b.Grants[i]
				foundA = &g
			case "alb_b":
				g := b.Grants[i]
				foundB = &g
			}
		}
		fx.ext.mu.Unlock()

		if foundB == nil || !equalScopeLists(foundB.Scopes, []string{"read"}) {
			t.Fatalf("step %s: alb_b grant must remain [read], got %+v", step.name, foundB)
		}
		if len(step.scopes) == 0 {
			if foundA != nil {
				t.Fatalf("step %s: expected alb_a revoked, still present: %+v", step.name, foundA)
			}
		} else {
			if foundA == nil || !equalScopeLists(foundA.Scopes, step.scopes) {
				t.Fatalf("step %s: expected alb_a scopes=%v, got %+v", step.name, step.scopes, foundA)
			}
		}
	}

	// Verify status endpoint accepts tier=none and reports already_revoked.
	resp, raw := fxJSONReq(t, fx, http.MethodGet, "/manage/api/authorization/status?album_id=alb_a&tier=none", cookie, csrf, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status tier=none failed %d %s", resp.StatusCode, raw)
	}
	var stOut map[string]any
	_ = json.Unmarshal(raw, &stOut)
	if stOut["action"] != "already_revoked" || stOut["can_confirm"] != false {
		t.Fatalf("expected already_revoked after revoke, got %s", raw)
	}
}

// U2-07: Album policy R04/R03, If-Match, confirmation flag, ARK API key safety & R08 photo delete.
func TestAlbumSharingWithoutKeyOrBillingConfirmation(t *testing.T) {
	fx := newStage3Fixture(t)
	fxAddCharacter(fx, "char_share", "分享", "alb_share")
	orig := fx.core.ts.Config.Handler
	var mu sync.Mutex
	enabled, rev := false, 1
	fx.core.ts.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/characters/char_share/album" {
			orig.ServeHTTP(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPut {
			var body struct {
				Sharing struct {
					Enabled *bool
					Limit   int `json:"daily_limit"`
				}
				Generation struct{ Preset string }
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Sharing.Enabled == nil ||
				body.Sharing.Limit != 7 || body.Generation.Preset != "standard" ||
				r.Header.Get("If-Match") != `"`+itoa(rev)+`"` {
				t.Errorf("bad policy or revision: %+v", body)
				w.WriteHeader(400)
				return
			}
			enabled = *body.Sharing.Enabled
			rev++
		}
		w.Header().Set("ETag", `"`+itoa(rev)+`"`)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"configured": map[string]any{
			"sharing":    map[string]any{"enabled": enabled, "daily_limit": 7},
			"generation": map[string]any{"agent_enabled": false, "preset": "standard"},
		}}})
	})
	cookie, csrf := fx.session()
	const endpoint = "/manage/api/characters/char_share/album"
	for i, want := range []bool{false, true, false} {
		if i > 0 {
			resp, raw := fxJSONReq(t, fx, http.MethodPut, endpoint, cookie, csrf, map[string]any{"sharing": map[string]bool{"enabled": want}},
				map[string]string{"Idempotency-Key": "share-" + itoa(i), "If-Match": `"` + itoa(i) + `"`})
			if resp.StatusCode != 200 {
				t.Fatalf("toggle: %d %s", resp.StatusCode, raw)
			}
		}
		resp, raw := fxJSONReq(t, fx, http.MethodGet, endpoint, cookie, csrf, nil, nil)
		var got struct {
			Data struct {
				Configured struct{ Sharing struct{ Enabled *bool } }
			}
		}
		if resp.StatusCode != 200 || json.Unmarshal(raw, &got) != nil || got.Data.Configured.Sharing.Enabled == nil ||
			*got.Data.Configured.Sharing.Enabled != want || resp.Header.Get("ETag") != `"`+itoa(i+1)+`"` {
			t.Fatalf("sharing read: %d %s", resp.StatusCode, raw)
		}
	}
}

func TestUX01Stage2PolicySettingsAndKeySecurity(t *testing.T) {
	t.Setenv("ARK_API_KEY", "")
	var mu sync.Mutex
	policyRev := 1
	genEnabled := false
	genCount := 2
	genInterval := 120
	genUnits := 10000
	deletedVersions := []string{}
	lastIfMatch := ""
	lastDeleteIfMatch := ""
	lastR04RawQuery := ""

	arkSecret := "ark-test-secret-9f2a"
	arkServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+arkSecret {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"InvalidParameter","message":"response_format __probe__ not supported"}}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"AuthenticationError","message":"unauthorized"}}`))
	}))
	defer arkServer.Close()

	fx := newStage3Fixture(t)
	fx.srv.settingsFile = filepath.Join(t.TempDir(), ".local_settings.json")
	fx.srv.arkTestHTTP = arkServer.Client()
	fx.srv.arkTestBaseURL = arkServer.URL
	fxAddCharacter(fx, "char_p", "阿鱼", "alb_p")

	origHandler := fx.core.ts.Config.Handler
	fx.core.ts.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/characters/char_p/album" && r.Method == http.MethodGet {
			mu.Lock()
			lastR04RawQuery = r.URL.RawQuery
			rev := policyRev
			resp := map[string]any{
				"data": map[string]any{
					"character_id": "char_p",
					"album_id":     "alb_p",
					"revision":     rev,
					"configured": map[string]any{
						"generation": map[string]any{
							"agent_enabled":        genEnabled,
							"preset":               "conservative",
							"max_daily_count":      genCount,
							"min_interval_minutes": genInterval,
							"max_daily_units":      genUnits,
						},
					},
					"usage": map[string]any{
						"day":   "2026-12-19",
						"count": 1,
						"units": 2000,
					},
				},
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"`+itoa(rev)+`"`)
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		if r.URL.Path == "/v2/characters/char_p/album" && r.Method == http.MethodPut && r.Header.Get("If-Match") != "" {
			ifMatch := r.Header.Get("If-Match")
			mu.Lock()
			lastIfMatch = ifMatch
			if ifMatch != `"`+itoa(policyRev)+`"` {
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusPreconditionFailed)
				_, _ = w.Write([]byte(`{"error":{"code":"revision_conflict"}}`))
				return
			}
			var body struct {
				Generation struct {
					AgentEnabled       *bool `json:"agent_enabled"`
					MaxDailyCount      *int  `json:"max_daily_count"`
					MinIntervalMinutes *int  `json:"min_interval_minutes"`
					MaxDailyUnits      *int  `json:"max_daily_units"`
				} `json:"generation"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Generation.AgentEnabled != nil {
				genEnabled = *body.Generation.AgentEnabled
			}
			if body.Generation.MaxDailyCount != nil {
				genCount = *body.Generation.MaxDailyCount
			}
			if body.Generation.MinIntervalMinutes != nil {
				genInterval = *body.Generation.MinIntervalMinutes
			}
			if body.Generation.MaxDailyUnits != nil {
				genUnits = *body.Generation.MaxDailyUnits
			}
			policyRev++
			newRev := policyRev
			resp := map[string]any{
				"data": map[string]any{
					"character_id": "char_p",
					"album_id":     "alb_p",
					"revision":     newRev,
					"configured": map[string]any{
						"generation": map[string]any{
							"agent_enabled":        genEnabled,
							"max_daily_count":      genCount,
							"min_interval_minutes": genInterval,
							"max_daily_units":      genUnits,
						},
					},
				},
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"`+itoa(newRev)+`"`)
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		if r.URL.Path == "/v2/albums/alb_p/photos/ver_1" && r.Method == http.MethodDelete {
			mu.Lock()
			lastDeleteIfMatch = r.Header.Get("If-Match")
			deletedVersions = append(deletedVersions, "ver_1")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":{"version_id":"ver_1","revoked":true}}`))
			return
		}
		origHandler.ServeHTTP(w, r)
	})

	cookie, csrf := fx.session()

	// (1) Read R04 policy + usage with ?day=YYYY-MM-DD forwarded to Core.
	resp, raw := fxJSONReq(t, fx, http.MethodGet, "/manage/api/characters/char_p/album?day=2026-12-19", cookie, csrf, nil, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("ETag") != `"1"` || !strings.Contains(string(raw), `"count":1`) {
		t.Fatalf("GET R04 failed: %d etag=%q %s", resp.StatusCode, resp.Header.Get("ETag"), raw)
	}
	mu.Lock()
	gotR04Query := lastR04RawQuery
	mu.Unlock()
	if gotR04Query != "day=2026-12-19" {
		t.Fatalf("expected R04 RawQuery=day=2026-12-19, got %q", gotR04Query)
	}
	// Invalid day format must be rejected with 422.
	resp, raw = fxJSONReq(t, fx, http.MethodGet, "/manage/api/characters/char_p/album?day=bad-day", cookie, csrf, nil, nil)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for invalid day, got %d %s", resp.StatusCode, raw)
	}

	// (2) Without ARK API key: enabling auto-replenishment must be rejected.
	resp, raw = fxJSONReq(t, fx, http.MethodPut, "/manage/api/characters/char_p/album", cookie, csrf, map[string]any{
		"confirm_billing": true,
		"generation":      map[string]any{"agent_enabled": true},
	}, map[string]string{"Idempotency-Key": "pol-no-key", "If-Match": `"1"`})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(raw), `"api_key_required"`) {
		t.Fatalf("expected 422 api_key_required without key, got %d %s", resp.StatusCode, raw)
	}

	// (3) Save ARK API key; response & logs must NEVER expose plaintext key.
	resp, raw = fxJSONReq(t, fx, http.MethodPut, "/manage/api/settings/api-key", cookie, csrf, map[string]any{
		"api_key": arkSecret,
	}, nil)
	if resp.StatusCode != http.StatusOK || strings.Contains(string(raw), arkSecret) || !strings.Contains(string(raw), `"masked":"ark-****9f2a"`) {
		t.Fatalf("save api key failed or leaked: %d %s", resp.StatusCode, raw)
	}

	resp, raw = fxJSONReq(t, fx, http.MethodGet, "/manage/api/settings", cookie, csrf, nil, nil)
	if resp.StatusCode != http.StatusOK || strings.Contains(string(raw), arkSecret) || !strings.Contains(string(raw), `"masked":"ark-****9f2a"`) {
		t.Fatalf("GET settings leaked or mis-masked key: %d %s", resp.StatusCode, raw)
	}

	resp, raw = fxJSONReq(t, fx, http.MethodPost, "/manage/api/settings/api-key/test", cookie, csrf, map[string]any{}, nil)
	if resp.StatusCode != http.StatusOK || strings.Contains(string(raw), arkSecret) || !strings.Contains(string(raw), `"ok":true`) {
		t.Fatalf("test api key failed or leaked: %d %s", resp.StatusCode, raw)
	}

	// (4) Enabling without confirmation flag -> 422 confirmation_required.
	resp, raw = fxJSONReq(t, fx, http.MethodPut, "/manage/api/characters/char_p/album", cookie, csrf, map[string]any{
		"generation": map[string]any{"agent_enabled": true},
	}, map[string]string{"Idempotency-Key": "pol-no-confirm", "If-Match": `"1"`})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(raw), `"confirmation_required"`) {
		t.Fatalf("expected 422 confirmation_required, got %d %s", resp.StatusCode, raw)
	}

	// (5) Missing If-Match -> 428 precondition_required.
	resp, raw = fxJSONReq(t, fx, http.MethodPut, "/manage/api/characters/char_p/album", cookie, csrf, map[string]any{
		"confirm_billing": true,
		"generation":      map[string]any{"agent_enabled": true},
	}, map[string]string{"Idempotency-Key": "pol-no-ifmatch"})
	if resp.StatusCode != http.StatusPreconditionRequired {
		t.Fatalf("expected 428 without If-Match, got %d %s", resp.StatusCode, raw)
	}

	// (6) Enabling with confirm_billing=true & valid If-Match succeeds.
	resp, raw = fxJSONReq(t, fx, http.MethodPut, "/manage/api/characters/char_p/album", cookie, csrf, map[string]any{
		"confirm_billing": true,
		"generation": map[string]any{
			"agent_enabled":   true,
			"max_daily_count": 5,
			"max_daily_units": 20000,
		},
	}, map[string]string{"Idempotency-Key": "pol-enable-ok", "If-Match": `"1"`})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("ETag") != `"2"` || lastIfMatch != `"1"` {
		t.Fatalf("expected 200 ETag=\"2\", got %d etag=%q %s", resp.StatusCode, resp.Header.Get("ETag"), raw)
	}

	// (7) Raising limits without confirm flag -> 422 confirmation_required.
	resp, raw = fxJSONReq(t, fx, http.MethodPut, "/manage/api/characters/char_p/album", cookie, csrf, map[string]any{
		"generation": map[string]any{"max_daily_count": 10},
	}, map[string]string{"Idempotency-Key": "pol-raise-no-confirm", "If-Match": `"2"`})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(raw), `"confirmation_required"`) {
		t.Fatalf("expected 422 confirmation_required on raise, got %d %s", resp.StatusCode, raw)
	}

	// (8) Stale If-Match -> 412 revision_conflict.
	resp, raw = fxJSONReq(t, fx, http.MethodPut, "/manage/api/characters/char_p/album", cookie, csrf, map[string]any{
		"confirm_billing": true,
		"generation":      map[string]any{"max_daily_count": 6},
	}, map[string]string{"Idempotency-Key": "pol-stale-etag", "If-Match": `"1"`})
	if resp.StatusCode != http.StatusPreconditionFailed || !strings.Contains(string(raw), `"revision_conflict"`) {
		t.Fatalf("expected 412 revision_conflict, got %d %s", resp.StatusCode, raw)
	}

	// (9) R08 optional photo delete.
	resp, raw = fxJSONReq(t, fx, http.MethodDelete, "/manage/api/albums/alb_p/photos/ver_1", cookie, csrf, nil, map[string]string{
		"Idempotency-Key": "del-ver-1",
		"If-Match":        `"3"`,
	})
	if resp.StatusCode != http.StatusOK || lastDeleteIfMatch != `"3"` || len(deletedVersions) != 1 {
		t.Fatalf("DELETE R08 failed: %d ifmatch=%q deleted=%v %s", resp.StatusCode, lastDeleteIfMatch, deletedVersions, raw)
	}

	// (10) Redirect blocking on ARK connectivity probe: 307 must never be followed.
	redirectTargetHits := 0
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		redirectTargetHits++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer redirectTarget.Close()
	redirectSource := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirectTarget.URL, http.StatusTemporaryRedirect)
	}))
	defer redirectSource.Close()
	fx.srv.arkTestHTTP = redirectSource.Client()
	fx.srv.arkTestBaseURL = redirectSource.URL
	resp, raw = fxJSONReq(t, fx, http.MethodPost, "/manage/api/settings/api-key/test", cookie, csrf, map[string]any{}, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"ok":false`) || !strings.Contains(string(raw), `"provider_redirect_blocked"`) {
		t.Fatalf("expected redirect blocked failure, got %d %s", resp.StatusCode, raw)
	}
	mu.Lock()
	hits := redirectTargetHits
	mu.Unlock()
	if hits != 0 {
		t.Fatalf("ARK probe must not follow redirects, target hits=%d", hits)
	}

	// (11) Clear API key and verify logs never contain plaintext key.
	resp, raw = fxJSONReq(t, fx, http.MethodDelete, "/manage/api/settings/api-key", cookie, csrf, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"configured":false`) {
		t.Fatalf("clear api key failed: %d %s", resp.StatusCode, raw)
	}
	if strings.Contains(fx.logs.String(), arkSecret) {
		t.Fatalf("plaintext API key leaked into server logs!")
	}
}

// U2-08: V1.1 legacy album probe / preview / apply lossless idempotent import.
func TestUX01Stage2LegacyAlbumProbePreviewApply(t *testing.T) {
	baseDir := t.TempDir()
	assetsDir := filepath.Join(baseDir, "assets")
	dataDir := filepath.Join(baseDir, "state")
	if err := os.MkdirAll(filepath.Join(assetsDir, "daily"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}

	pngData := makeStage2TestPNG(t, 42)
	pngPath := filepath.Join(assetsDir, "daily", "sofa.png")
	if err := os.WriteFile(pngPath, pngData, 0o644); err != nil {
		t.Fatal(err)
	}
	pngSHA := testSHA256File(t, pngPath)

	manifestPath := filepath.Join(assetsDir, "manifest.json")
	manifestBytes, _ := json.MarshalIndent(map[string]any{
		"items": []map[string]any{
			{
				"id":        "sofa_01",
				"file":      "daily/sofa.png",
				"character": "dafeyu",
				"activity":  "坐在米白色沙发上喝温水",
				"scene_tag": "living_room",
				"enabled":   true,
			},
		},
	}, "", "  ")
	if err := os.WriteFile(manifestPath, manifestBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	manifestSHA := testSHA256File(t, manifestPath)

	fx := newStage3Fixture(t)
	coreCfgPath := filepath.Join(baseDir, "core_service.local.json")
	fx.srv.coreConfigFile = coreCfgPath

	t.Setenv("TEST_LEGACY_SIGN_KEY", strings.Repeat("ab", 32))
	t.Setenv("TEST_LEGACY_OWNER_TOKEN", "legacy-owner-token-123456")
	t.Setenv("TEST_MANAGE_MANAGER_TOKEN", testManagerToken)

	coreCfgBytes, _ := json.MarshalIndent(map[string]any{
		"data_dir":              dataDir,
		"media_signing_key_env": "TEST_LEGACY_SIGN_KEY",
		"characters": map[string]any{
			"dafeyu": map[string]any{
				"assets_dir":       assetsDir,
				"timezone":         "Asia/Shanghai",
				"cooldown_minutes": 0,
				"photo_limit":      50,
			},
		},
		"owners": map[string]any{
			testSpaceID: map[string]any{
				"character_ids": []string{"dafeyu"},
				"token_env":     "TEST_LEGACY_OWNER_TOKEN",
			},
		},
		"v2_managers": map[string]any{
			testManagerID: map[string]any{
				"space_id":  testSpaceID,
				"token_env": "TEST_MANAGE_MANAGER_TOKEN",
			},
		},
	}, "", "  ")
	if err := os.WriteFile(coreCfgPath, coreCfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	r07Calls := 0
	chars := []map[string]any{}
	imported := map[string]map[string]any{}
	var sharingEnabled, genEnabled bool

	origHandler := fx.core.ts.Config.Handler
	fx.core.ts.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/me" && r.Method == http.MethodGet:
			mu.Lock()
			respChars := make([]map[string]any, len(chars))
			copy(respChars, chars)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"identity": map[string]any{
						"type":       "admin",
						"manager_id": testManagerID,
						"owner_id":   testSpaceID,
						"space_ids":  []string{testSpaceID},
					},
					"characters": respChars,
					"bindings":   []any{},
				},
			})
			return
		case r.URL.Path == "/v2/characters" && r.Method == http.MethodPost:
			var reqBody struct {
				DisplayName string `json:"display_name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			if reqBody.DisplayName == "" {
				reqBody.DisplayName = "大肥鱼"
			}
			mu.Lock()
			c := map[string]any{
				"character_id":   "char_dafeyu",
				"space_id":       testSpaceID,
				"display_name":   reqBody.DisplayName,
				"revision":       1,
				"album_id":       nil,
				"album_revision": 0,
			}
			chars = append(chars, c)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": c})
			return
		case r.URL.Path == "/v2/characters/char_dafeyu/album" && r.Method == http.MethodPut:
			mu.Lock()
			chars[0]["album_id"] = "alb_dafeyu"
			chars[0]["album_revision"] = 1
			chars[0]["mode"] = "standalone"
			chars[0]["timezone"] = "Asia/Shanghai"
			sharingEnabled = false
			genEnabled = false
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"character_id": "char_dafeyu",
					"album_id":     "alb_dafeyu",
					"revision":     1,
					"configured": map[string]any{
						"sharing":    map[string]any{"enabled": false},
						"generation": map[string]any{"agent_enabled": false},
					},
				},
			})
			return
		case r.URL.Path == "/v2/characters/char_dafeyu/album" && r.Method == http.MethodGet:
			mu.Lock()
			se, ge := sharingEnabled, genEnabled
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"character_id": "char_dafeyu",
					"album_id":     "alb_dafeyu",
					"mode":         "standalone",
					"timezone":     "Asia/Shanghai",
					"revision":     1,
					"configured": map[string]any{
						"sharing":    map[string]any{"enabled": se},
						"generation": map[string]any{"agent_enabled": ge},
					},
					"usage": map[string]any{
						"day":   "2026-12-19",
						"count": 0,
						"units": 0,
					},
				},
			})
			return
		case r.URL.Path == "/v2/albums/alb_dafeyu/photo-versions" && r.Method == http.MethodPost:
			mu.Lock()
			r07Calls++
			idemKey := r.Header.Get("Idempotency-Key")
			if existing, replayed := imported[idemKey]; replayed {
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Idempotency-Replayed", "true")
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": existing})
				return
			}
			item := map[string]any{
				"photo_id":       "ph_sofa_01",
				"version_id":     "ver_sofa_01",
				"purpose":        "daily",
				"sha256":         pngSHA,
				"visual_summary": "坐在米白色沙发上喝温水",
				"source_ref":     "legacy:dafeyu:sofa_01",
				"outcome":        "created",
			}
			imported[idemKey] = item
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": item})
			return
		case r.URL.Path == "/v2/albums/alb_dafeyu/photos/search" && r.Method == http.MethodPost:
			mu.Lock()
			items := make([]map[string]any, 0, len(imported))
			for _, v := range imported {
				items = append(items, v)
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"items": items}})
			return
		}
		origHandler.ServeHTTP(w, r)
	})

	cookie, csrf := fx.session()

	// (a) Probe and preview are strictly read-only.
	resp, raw := fxJSONReq(t, fx, http.MethodGet, "/manage/api/legacy-album/probe", cookie, csrf, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"has_importable":true`) {
		t.Fatalf("probe failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = fxJSONReq(t, fx, http.MethodGet, "/manage/api/legacy-album/preview?character=dafeyu", cookie, csrf, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"can_apply":true`) {
		t.Fatalf("preview failed: %d %s", resp.StatusCode, raw)
	}
	if r07Calls != 0 {
		t.Fatalf("probe/preview must not write to Core, got r07Calls=%d", r07Calls)
	}

	// (b) Apply without explicit confirmation is rejected with 422.
	resp, raw = fxJSONReq(t, fx, http.MethodPost, "/manage/api/legacy-album/apply", cookie, csrf, map[string]any{
		"character": "dafeyu",
		"confirm":   "wrong",
		"confirmed": false,
	}, nil)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(raw), `"confirmation_required"`) {
		t.Fatalf("apply without confirm must return 422, got %d %s", resp.StatusCode, raw)
	}
	if r07Calls != 0 {
		t.Fatalf("rejected apply must not write to Core")
	}

	// (c) Confirmed apply imports via R01-R07, defaults sharing & generation off, preserves original SHA-256.
	resp, raw = fxJSONReq(t, fx, http.MethodPost, "/manage/api/legacy-album/apply", cookie, csrf, map[string]any{
		"character": "dafeyu",
		"confirm":   "dafeyu",
		"confirmed": true,
	}, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"created":1`) {
		t.Fatalf("confirmed apply failed: %d %s", resp.StatusCode, raw)
	}
	if sharingEnabled || genEnabled {
		t.Fatalf("expected sharing and generation disabled by default after import")
	}

	// Rerun apply: idempotent, zero duplicate versions!
	mu.Lock()
	versionsBefore := len(imported)
	mu.Unlock()
	resp, raw = fxJSONReq(t, fx, http.MethodPost, "/manage/api/legacy-album/apply", cookie, csrf, map[string]any{
		"character": "dafeyu",
		"confirm":   "dafeyu",
		"confirmed": true,
	}, nil)
	mu.Lock()
	versionsAfter := len(imported)
	mu.Unlock()
	if resp.StatusCode != http.StatusOK || versionsAfter != versionsBefore || !strings.Contains(string(raw), `"replayed":1`) {
		t.Fatalf("rerun apply must replay without duplicate versions: status=%d before=%d after=%d %s", resp.StatusCode, versionsBefore, versionsAfter, raw)
	}

	// Originals untouched byte-for-byte.
	if got := testSHA256File(t, pngPath); got != pngSHA {
		t.Fatalf("original png SHA-256 changed: want %s got %s", pngSHA, got)
	}
	if got := testSHA256File(t, manifestPath); got != manifestSHA {
		t.Fatalf("original manifest.json SHA-256 changed: want %s got %s", manifestSHA, got)
	}
}

// Sessions snapshot and binding HTTP orchestration regression.
func TestUX01Stage2SessionsSnapshotAndBindingHTTP(t *testing.T) {
	fx := newStage3Fixture(t)
	fxAddCharacter(fx, "char_s", "阿鱼", "alb_s")
	cookie, csrf := fx.session()

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	defer func() {
		close(done)
		wg.Wait()
	}()
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			body, _ := json.Marshal(map[string]any{
				"wait_ms":       50,
				"core_base_url": fx.core.ts.URL,
				"space_id":      testSpaceID,
			})
			headers := signRequestHeaders(http.MethodPost, internalHandoffPollPath, testInstanceSecret, body, fx.clock.Now(), randomNonce())
			headers["X-Tokilife-Instance"] = testInstanceID
			req, err := http.NewRequest(http.MethodPost, fx.ts.URL+internalHandoffPollPath, bytes.NewReader(body))
			if err != nil {
				return
			}
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
			if err != nil {
				return
			}
			var pollOut struct {
				Task *handoffTaskView `json:"task"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&pollOut)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || pollOut.Task == nil {
				time.Sleep(10 * time.Millisecond)
				continue
			}
			task := pollOut.Task
			var result map[string]any
			switch task.Kind {
			case handoffKindSessionsSnapshot:
				result = map[string]any{
					"task_id":               task.TaskID,
					"kind":                  handoffKindSessionsSnapshot,
					"ok":                    true,
					"limit":                 task.Limit,
					"total":                 25,
					"has_more":              true,
					"current_session_known": true,
					"sessions": []map[string]any{
						{"id": "sess_1", "title": "当前会话", "is_current": true},
					},
					"bindings": []map[string]any{
						{"binding_id": "sb_old", "session_id": "sess_old", "album_id": "alb_s", "revision": 1},
					},
				}
			case handoffKindSessionBindingMutate:
				if task.Action == "bind" && task.BindingRevision >= 90 {
					code := "revision_conflict"
					switch task.BindingRevision {
					case 91:
						code = "binding_changed"
					case 92:
						code = "already_bound"
					case 93:
						code = "album_not_authorized"
					case 94:
						code = "session_not_found"
					case 95:
						code = "same_album"
					case 96:
						code = "binding_basis_required"
					}
					result = map[string]any{
						"task_id": task.TaskID,
						"kind":    handoffKindSessionBindingMutate,
						"ok":      false,
						"code":    code,
					}
				} else {
					result = map[string]any{
						"task_id": task.TaskID,
						"kind":    handoffKindSessionBindingMutate,
						"ok":      true,
						"session_binding": map[string]any{
							"binding_id": "sb_1",
							"session_id": task.SessionID,
							"album_id":   task.AlbumID,
							"revision":   2,
						},
						"bindings": []map[string]any{
							{"binding_id": "sb_1", "session_id": task.SessionID, "album_id": task.AlbumID, "revision": 2},
						},
					}
				}
			default:
				continue
			}
			rb, _ := json.Marshal(result)
			rh := signRequestHeaders(http.MethodPost, internalHandoffResultPath, testInstanceSecret, rb, fx.clock.Now(), randomNonce())
			rh["X-Tokilife-Instance"] = testInstanceID
			fx.do(http.MethodPost, internalHandoffResultPath, rb, rh)
		}
	}()

	// Default snapshot limit is 5.
	resp, raw := fxJSONReq(t, fx, http.MethodGet, "/manage/api/sessions/snapshot", cookie, csrf, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"limit":5`) {
		t.Fatalf("default snapshot failed: %d %s", resp.StatusCode, raw)
	}

	// Explicit limit=20.
	resp, raw = fxJSONReq(t, fx, http.MethodGet, "/manage/api/sessions/snapshot?limit=20", cookie, csrf, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"limit":20`) {
		t.Fatalf("limit=20 snapshot failed: %d %s", resp.StatusCode, raw)
	}

	// Over-limit capped at 20.
	resp, raw = fxJSONReq(t, fx, http.MethodGet, "/manage/api/sessions/snapshot?limit=999", cookie, csrf, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"limit":20`) {
		t.Fatalf("capped snapshot failed: %d %s", resp.StatusCode, raw)
	}

	// Invalid limit -> 422.
	resp, raw = fxJSONReq(t, fx, http.MethodGet, "/manage/api/sessions/snapshot?limit=abc", cookie, csrf, nil, nil)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for invalid limit, got %d %s", resp.StatusCode, raw)
	}

	// Bind succeeds with CSRF & valid album.
	resp, raw = fxJSONReq(t, fx, http.MethodPost, "/manage/api/sessions/bindings", cookie, csrf, map[string]any{
		"action":     "bind",
		"session_id": "sess_1",
		"album_id":   "alb_s",
	}, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"binding_id":"sb_1"`) {
		t.Fatalf("bind failed: %d %s", resp.StatusCode, raw)
	}

	// Host binding error code mappings (exact HTTP status + retryable=false).
	errCases := []struct {
		rev        int64
		wantStatus int
		wantCode   string
	}{
		{99, http.StatusConflict, "revision_conflict"},
		{91, http.StatusConflict, "binding_changed"},
		{92, http.StatusConflict, "already_bound"},
		{93, http.StatusUnprocessableEntity, "album_not_authorized"},
		{94, http.StatusUnprocessableEntity, "session_not_found"},
		{95, http.StatusBadRequest, "same_album"},
		{96, http.StatusBadRequest, "binding_basis_required"},
	}
	for _, tc := range errCases {
		resp, raw = fxJSONReq(t, fx, http.MethodPost, "/manage/api/sessions/bindings", cookie, csrf, map[string]any{
			"action":           "bind",
			"session_id":       "sess_1",
			"album_id":         "alb_s",
			"binding_revision": tc.rev,
		}, nil)
		if resp.StatusCode != tc.wantStatus || !strings.Contains(string(raw), `"`+tc.wantCode+`"`) {
			t.Fatalf("code %s: expected %d, got %d %s", tc.wantCode, tc.wantStatus, resp.StatusCode, raw)
		}
		if strings.Contains(string(raw), `"retryable":true`) {
			t.Fatalf("code %s: 4xx error must not be retryable: %s", tc.wantCode, raw)
		}
	}

	// Missing CSRF -> 403.
	resp, raw = fx.do(http.MethodPost, "/manage/api/sessions/bindings",
		[]byte(`{"action":"bind","session_id":"sess_1","album_id":"alb_s"}`),
		map[string]string{
			"Cookie":       manageCookieName + "=" + cookie,
			"Origin":       fx.ts.URL,
			"Content-Type": "application/json",
		})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF, got %d %s", resp.StatusCode, raw)
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
