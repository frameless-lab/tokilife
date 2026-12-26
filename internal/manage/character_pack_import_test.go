package manage

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordedR07Write struct {
	AlbumID    string
	IdemKey    string
	Purpose    string
	SourceRef  string
	SHA256     string
	Summary    string
	MediaType  string
	OutfitID   string
	SceneTag   string
	Room       string
	TimeSlot   string
	View       string
	Tags       []string
	HasCamera  bool
	HasSceneID bool
	FileBytes  []byte
}

type importTestEnv struct {
	coreServer *httptest.Server
	server     *Server
	handler    http.Handler
	origin     string
	stagingDir string
	session    *http.Cookie
	csrf       string

	mu              sync.Mutex
	spaceID         string
	targetCharID    string
	targetAlbumID   string
	exportCharID    string
	exportAlbumID   string
	sharingOn       bool
	genOn           bool
	r04Status       int
	r09Status       int
	r09Daily        []map[string]any
	r09TryOn        []map[string]any
	r09InvRev       string
	exportMedia     map[string][]byte
	r02Calls        int
	r03Calls        int
	r07Calls        int
	r02Names        []string
	r03Payloads     []map[string]any
	r07Writes       []recordedR07Write
	failR07OnCall   int
	hookBeforeR07   func(callNum int, env *importTestEnv)
	createdCharSeq  int
	createdAlbumSeq int
}

func newImportTestEnv(t *testing.T, ttl time.Duration, nowFn func() time.Time) *importTestEnv {
	t.Helper()
	spaceID := "space-041d"
	targetCharID := "ch_target"
	targetAlbumID := "alb_target"
	exportCharID := "ch_export"
	exportAlbumID := "alb_export"
	stagingDir := t.TempDir()

	env := &importTestEnv{
		stagingDir:    stagingDir,
		spaceID:       spaceID,
		targetCharID:  targetCharID,
		targetAlbumID: targetAlbumID,
		exportCharID:  exportCharID,
		exportAlbumID: exportAlbumID,
		r04Status:     http.StatusOK,
		r09Status:     http.StatusOK,
		r09InvRev:     "inv_rev_1",
		exportMedia:   make(map[string][]byte),
	}

	coreMux := http.NewServeMux()
	coreMux.HandleFunc("/v2/me", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"identity": map[string]any{
					"type":       "admin",
					"manager_id": testManagerID,
					"owner_id":   spaceID,
					"space_ids":  []string{spaceID},
				},
				"characters": []map[string]any{
					{
						"revision": 1, "character_id": targetCharID,
						"space_id":     spaceID,
						"display_name": "已有角色",
						"album_id":     targetAlbumID,
					},
					{
						"revision": 1, "character_id": exportCharID,
						"space_id":     spaceID,
						"display_name": "导出源角色",
						"album_id":     exportAlbumID,
					},
				},
				"bindings":    []any{},
				"next_cursor": "",
			},
		})
	})

	// R02 Create Character
	coreMux.HandleFunc("/v2/characters", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			DisplayName string `json:"display_name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		env.mu.Lock()
		env.r02Calls++
		env.createdCharSeq++
		cid := fmt.Sprintf("ch_new_%d", env.createdCharSeq)
		env.r02Names = append(env.r02Names, body.DisplayName)
		env.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"revision": 1, "character_id": cid},
		})
	})

	// R03 Create Album / R04 Read Policy
	coreMux.HandleFunc("/v2/characters/", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/album") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		cid := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v2/characters/"), "/album")
		if r.Method == http.MethodPut {
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			env.mu.Lock()
			env.r03Calls++
			env.createdAlbumSeq++
			aid := fmt.Sprintf("alb_new_%d", env.createdAlbumSeq)
			env.r03Payloads = append(env.r03Payloads, payload)
			env.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"album_id": aid,
					"revision": 1, "character_id": cid,
					"active_grant_count": 1, "effective": map[string]any{"generation": map[string]any{"available": true}}, "configured": map[string]any{
						"sharing":    map[string]any{"enabled": false},
						"generation": map[string]any{"agent_enabled": false},
					},
				},
			})
			return
		}
		if r.Method == http.MethodGet {
			env.mu.Lock()
			st := env.r04Status
			sh := env.sharingOn
			gn := env.genOn
			env.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if st != http.StatusOK {
				w.WriteHeader(st)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "core_error"}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"active_grant_count": 1, "effective": map[string]any{"generation": map[string]any{"available": true}}, "configured": map[string]any{
						"sharing":    map[string]any{"enabled": sh},
						"generation": map[string]any{"agent_enabled": gn},
					},
				},
			})
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	})

	// R07 / R09 / R17
	coreMux.HandleFunc("/v2/albums/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/v2/albums/")
		parts := strings.Split(rest, "/")
		if len(parts) < 2 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		albumID := parts[0]

		// R09 projection
		if len(parts) == 3 && parts[1] == "photos" && parts[2] == "search" && r.Method == http.MethodPost {
			var body struct {
				Projection string `json:"projection"`
				Purpose    string `json:"purpose"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			env.mu.Lock()
			st := env.r09Status
			inv := env.r09InvRev
			var items []map[string]any
			if body.Purpose == "daily" {
				items = env.r09Daily
			} else if body.Purpose == "try_on" {
				items = env.r09TryOn
			}
			env.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if st != http.StatusOK {
				w.WriteHeader(st)
				code := "core_error"
				if st == http.StatusConflict {
					code = "album_changed"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code}})
				return
			}
			if items == nil {
				items = []map[string]any{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"projection":         "character_pack",
					"items":              items,
					"next_cursor":        "",
					"inventory_revision": inv,
				},
			})
			return
		}

		// R17 media download for 041-B export
		if len(parts) == 4 && parts[1] == "photos" && parts[3] == "media" && r.Method == http.MethodGet {
			verID := parts[2]
			env.mu.Lock()
			data, ok := env.exportMedia[verID]
			env.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("X-Content-SHA256", sha256Hex(data))
			_, _ = w.Write(data)
			return
		}

		// R07 photo-versions import
		if len(parts) == 2 && parts[1] == "photo-versions" && r.Method == http.MethodPost {
			if err := r.ParseMultipartForm(32 << 20); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, hasCamera := r.MultipartForm.Value["camera_id"]
			_, hasSceneID := r.MultipartForm.Value["scene_id"]
			// Match real Core R07: strictly reject camera_id or scene_id on finished photos.
			purpose := r.FormValue("purpose")
			if purpose != "reference" && (hasCamera || hasSceneID) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "invalid_argument", "field": "reference_kind"}})
				return
			}
			f, _, err := r.FormFile("file")
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fileBytes, _ := io.ReadAll(f)
			_ = f.Close()

			rec := recordedR07Write{
				AlbumID:    albumID,
				IdemKey:    r.Header.Get("Idempotency-Key"),
				Purpose:    purpose,
				SourceRef:  r.FormValue("source_ref"),
				SHA256:     r.FormValue("sha256"),
				Summary:    r.FormValue("visual_summary"),
				MediaType:  r.FormValue("media_type"),
				OutfitID:   r.FormValue("outfit_id"),
				SceneTag:   r.FormValue("scene_tag"),
				Room:       r.FormValue("room"),
				TimeSlot:   r.FormValue("time_slot"),
				View:       r.FormValue("view"),
				Tags:       append([]string(nil), r.MultipartForm.Value["tags"]...),
				HasCamera:  hasCamera,
				HasSceneID: hasSceneID,
				FileBytes:  fileBytes,
			}

			env.mu.Lock()
			env.r07Calls++
			callNum := env.r07Calls
			hook := env.hookBeforeR07
			failOn := env.failR07OnCall
			env.mu.Unlock()

			if hook != nil {
				hook(callNum, env)
			}

			if failOn > 0 && callNum == failOn {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "core_write_failed"}})
				return
			}

			env.mu.Lock()
			env.r07Writes = append(env.r07Writes, rec)
			// Advance inventory revision for target album after own write.
			if albumID == env.targetAlbumID {
				env.r09InvRev = fmt.Sprintf("inv_rev_after_%d", callNum)
				item := map[string]any{
					"photo_id":       fmt.Sprintf("ph_w_%d", callNum),
					"version_id":     fmt.Sprintf("ver_w_%d", callNum),
					"revision":       1,
					"purpose":        purpose,
					"sha256":         rec.SHA256,
					"availability":   "current",
					"visual_summary": rec.Summary,
					"media_type":     rec.MediaType,
				}
				if purpose == "daily" {
					env.r09Daily = append(env.r09Daily, item)
				} else {
					env.r09TryOn = append(env.r09TryOn, item)
				}
			}
			env.mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"photo_id":   fmt.Sprintf("ph_w_%d", callNum),
					"version_id": fmt.Sprintf("ver_w_%d", callNum),
				},
			})
			return
		}

		w.WriteHeader(http.StatusNotFound)
	})

	env.coreServer = httptest.NewServer(coreMux)
	t.Cleanup(env.coreServer.Close)

	dir := t.TempDir()
	managerFile := filepath.Join(dir, "v2_manager.local.json")
	installationsFile := filepath.Join(dir, "manage_installations.json")
	writeJSON(t, managerFile, map[string]any{
		"manager_id": testManagerID, "space_id": spaceID,
		"token_env": "TEST_MANAGE_MANAGER_TOKEN", "token": testManagerToken,
	})
	writeJSON(t, installationsFile, InstallationsFile{Installations: []Installation{{
		InstanceID: testInstanceID, CoreBaseURL: env.coreServer.URL, SpaceID: spaceID, InstanceSecret: testInstanceSecret,
	}}})
	cfg := &Config{
		Listen:                "127.0.0.1:18999",
		PublicBaseURL:         "http://127.0.0.1:18999",
		CoreBaseURL:           env.coreServer.URL,
		SpaceID:               spaceID,
		ManagerCredentialFile: managerFile,
		InstallationsFile:     installationsFile,
	}
	srv, err := New(cfg, Options{
		Now:               nowFn,
		CoreHTTPClient:    env.coreServer.Client(),
		PreviewStagingDir: stagingDir,
		PreviewTTL:        ttl,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.packPreviews.stop)
	sid, snap, err := srv.sessions.create(testInstanceID, spaceID, env.coreServer.URL, srv.now())
	if err != nil {
		t.Fatal(err)
	}
	env.server = srv
	env.handler = srv.Handler()
	env.origin = cfg.PublicBaseURL
	env.session = &http.Cookie{Name: manageCookieName, Value: sid}
	env.csrf = snap.csrf
	return env
}

func (e *importTestEnv) doPreview(t *testing.T, zipBytes []byte, albumID string) (*httptest.ResponseRecorder, packPreviewResponse) {
	t.Helper()
	req := makeMultipartPackRequest(t, e.origin+"/manage/api/character-packs/preview", zipBytes, albumID, true)
	req.Host = strings.TrimPrefix(e.origin, "http://")
	req.AddCookie(e.session)
	req.Header.Set("Origin", e.origin)
	req.Header.Set("X-Tokilife-CSRF", e.csrf)
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	var resp packPreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	return rec, resp
}

func (e *importTestEnv) doImport(t *testing.T, body map[string]any, headerIdemKey string) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, e.origin+"/manage/api/character-packs/import", bytes.NewReader(raw))
	req.Host = strings.TrimPrefix(e.origin, "http://")
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(e.session)
	req.Header.Set("Origin", e.origin)
	req.Header.Set("X-Tokilife-CSRF", e.csrf)
	if headerIdemKey != "" {
		req.Header.Set("Idempotency-Key", headerIdemKey)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func TestCharacterPackImportAuthValidationAndOwnership(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	env := newImportTestEnv(t, 10*time.Minute, func() time.Time { return now })

	// 1. Unauthenticated -> 401
	req := httptest.NewRequest(http.MethodPost, env.origin+"/manage/api/character-packs/import", strings.NewReader(`{}`))
	req.Host = strings.TrimPrefix(env.origin, "http://")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauth, got %d", rec.Code)
	}

	// 2. Missing CSRF -> 403
	req2 := httptest.NewRequest(http.MethodPost, env.origin+"/manage/api/character-packs/import", strings.NewReader(`{}`))
	req2.Host = strings.TrimPrefix(env.origin, "http://")
	req2.Header.Set("Content-Type", "application/json")
	req2.AddCookie(env.session)
	req2.Header.Set("Origin", env.origin)
	rec2 := httptest.NewRecorder()
	env.handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 csrf, got %d", rec2.Code)
	}

	pngA := makeValidPNG(t, 12, 12, color.RGBA{200, 100, 100, 255})
	pngB := makeValidPNG(t, 12, 12, color.RGBA{100, 200, 100, 255})
	zipBytes := makeStandardPackZIP(t, pngA, pngB, false, false)

	prevRec, prevResp := env.doPreview(t, zipBytes, "")
	if prevRec.Code != http.StatusOK {
		t.Fatalf("preview failed: %d %s", prevRec.Code, prevRec.Body.String())
	}

	// 3. Invalid mode -> 422
	rMode := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "overwrite",
		"idempotency_key": "k-bad-mode",
	}, "")
	if rMode.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 invalid mode, got %d %s", rMode.Code, rMode.Body.String())
	}

	// 4. Missing idempotency_key -> 422
	rNoKey := env.doImport(t, map[string]any{
		"preview_id": prevResp.PreviewID,
		"mode":       "new",
	}, "")
	if rNoKey.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 missing key, got %d %s", rNoKey.Code, rNoKey.Body.String())
	}

	// 5. Mismatched header and body idempotency_key -> 422
	rMismatch := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"idempotency_key": "k-body",
	}, "k-header")
	if rMismatch.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 mismatched keys, got %d %s", rMismatch.Code, rMismatch.Body.String())
	}

	// 6. Append without matching target_album_id -> 422
	rAppendMismatch := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "append",
		"album_id":        env.targetAlbumID,
		"idempotency_key": "k-append-mismatch",
	}, "")
	if rAppendMismatch.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 append target mismatch, got %d %s", rAppendMismatch.Code, rAppendMismatch.Body.String())
	}

	// 7. Cross-session/owner cannot use preview_id -> 410 preview_expired
	otherSID, otherSnap, err := env.server.sessions.create(testInstanceID, env.spaceID, env.coreServer.URL, env.server.now())
	if err != nil {
		t.Fatal(err)
	}
	otherCookie := &http.Cookie{Name: manageCookieName, Value: otherSID}
	otherCSRF := otherSnap.csrf
	raw, _ := json.Marshal(map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"idempotency_key": "k-other-owner",
	})
	reqOther := httptest.NewRequest(http.MethodPost, env.origin+"/manage/api/character-packs/import", bytes.NewReader(raw))
	reqOther.Host = strings.TrimPrefix(env.origin, "http://")
	reqOther.Header.Set("Content-Type", "application/json")
	reqOther.AddCookie(otherCookie)
	reqOther.Header.Set("Origin", env.origin)
	reqOther.Header.Set("X-Tokilife-CSRF", otherCSRF)
	recOther := httptest.NewRecorder()
	env.handler.ServeHTTP(recOther, reqOther)
	if recOther.Code != http.StatusGone {
		t.Fatalf("expected 410 for cross-owner preview, got %d %s", recOther.Code, recOther.Body.String())
	}

	// 8. Expired preview -> 410 preview_expired
	now = now.Add(11 * time.Minute)
	rExp := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"idempotency_key": "k-expired",
	}, "")
	if rExp.Code != http.StatusGone || !strings.Contains(rExp.Body.String(), "preview_expired") {
		t.Fatalf("expected 410 preview_expired, got %d %s", rExp.Code, rExp.Body.String())
	}
}

func TestCharacterPackFullLoopBExportCPreviewDImportNew(t *testing.T) {
	env := newImportTestEnv(t, 10*time.Minute, time.Now)

	pngDaily := makeValidPNG(t, 16, 16, color.RGBA{220, 120, 80, 255})
	pngTryOn1 := makeValidPNG(t, 16, 16, color.RGBA{80, 160, 220, 255})
	pngTryOn2 := makeValidPNG(t, 16, 16, color.RGBA{120, 220, 140, 255})

	env.exportMedia["ver_d1"] = pngDaily
	env.exportMedia["ver_t1"] = pngTryOn1
	env.exportMedia["ver_t2"] = pngTryOn2

	camID := "raw_camera_1"
	outfit := "raw_outfit_coat"
	env.r09Daily = []map[string]any{
		{
			"photo_id":       "ph_d1",
			"version_id":     "ver_d1",
			"revision":       1,
			"purpose":        "daily",
			"sha256":         sha256Hex(pngDaily),
			"availability":   "current",
			"visual_summary": "窗边喝咖啡自拍",
			"media_type":     "image",
			"camera_id":      camID,
			"tags":           []string{"午后", "咖啡"},
		},
	}
	env.r09TryOn = []map[string]any{
		{
			"photo_id":       "ph_t1",
			"version_id":     "ver_t1",
			"revision":       1,
			"purpose":        "try_on",
			"sha256":         sha256Hex(pngTryOn1),
			"availability":   "current",
			"visual_summary": "米色风衣正面试穿",
			"media_type":     "image",
			"outfit_id":      outfit,
		},
		{
			"photo_id":       "ph_t2",
			"version_id":     "ver_t2",
			"revision":       1,
			"purpose":        "try_on",
			"sha256":         sha256Hex(pngTryOn2),
			"availability":   "current",
			"visual_summary": "米色风衣对镜侧身",
			"media_type":     "image",
			"outfit_id":      outfit,
		},
	}

	// Step B: Export standard character pack
	expReq := httptest.NewRequest(http.MethodGet, env.origin+"/manage/api/albums/"+env.exportAlbumID+"/character-pack", nil)
	expReq.Host = strings.TrimPrefix(env.origin, "http://")
	expReq.AddCookie(env.session)
	expRec := httptest.NewRecorder()
	env.handler.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK {
		t.Fatalf("041-B export failed: %d %s", expRec.Code, expRec.Body.String())
	}
	exportedZIP := expRec.Body.Bytes()
	if _, err := zip.NewReader(bytes.NewReader(exportedZIP), int64(len(exportedZIP))); err != nil {
		t.Fatalf("exported zip invalid: %v", err)
	}

	// Step C: Preview exported pack
	prevRec, prevResp := env.doPreview(t, exportedZIP, "")
	if prevRec.Code != http.StatusOK {
		t.Fatalf("041-C preview failed: %d %s", prevRec.Code, prevRec.Body.String())
	}
	if prevResp.DailyCount != 1 || prevResp.TryOnCount != 2 {
		t.Fatalf("unexpected counts: %+v", prevResp)
	}
	if len(prevResp.Warnings) == 0 || prevResp.Warnings[0].Code != "camera_id_not_writable" {
		t.Fatalf("expected camera_id_not_writable warning, got %+v", prevResp.Warnings)
	}

	// Step D: Confirm import as new character with custom display name
	impRec := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"display_name":    "新林晚",
		"idempotency_key": "idem-bcd-new-1",
	}, "idem-bcd-new-1")
	if impRec.Code != http.StatusOK {
		t.Fatalf("041-D import failed: %d %s", impRec.Code, impRec.Body.String())
	}
	var impResp packImportResponse
	if err := json.Unmarshal(impRec.Body.Bytes(), &impResp); err != nil {
		t.Fatal(err)
	}
	if impResp.Status != "completed" || impResp.Added != 3 || impResp.Skipped != 0 || impResp.Failed != 0 || impResp.Conflict != 0 {
		t.Fatalf("unexpected import response: %+v", impResp)
	}
	if impResp.CharacterID == "" || impResp.AlbumID == "" || impResp.ResumeToken != "" {
		t.Fatalf("unexpected ids/token: %+v", impResp)
	}

	env.mu.Lock()
	r02Calls, r03Calls, r07Calls := env.r02Calls, env.r03Calls, env.r07Calls
	r02Names := append([]string(nil), env.r02Names...)
	writes := append([]recordedR07Write(nil), env.r07Writes...)
	env.mu.Unlock()

	if r02Calls != 1 || r03Calls != 1 || r07Calls != 3 {
		t.Fatalf("expected R02=1 R03=1 R07=3, got %d/%d/%d", r02Calls, r03Calls, r07Calls)
	}
	if r02Names[0] != "新林晚" {
		t.Fatalf("expected custom display name 新林晚, got %s", r02Names[0])
	}

	// Verify camera_id/scene_id never forwarded to R07, and outfit_id 1:1 preserved across both try_on photos
	var tryOnOutfits []string
	for _, w := range writes {
		if w.HasCamera || w.HasSceneID {
			t.Fatalf("R07 must not receive camera_id or scene_id: %+v", w)
		}
		if w.Purpose == "try_on" {
			if w.OutfitID == "" {
				t.Fatalf("try_on missing outfit_id: %+v", w)
			}
			tryOnOutfits = append(tryOnOutfits, w.OutfitID)
		}
	}
	if len(tryOnOutfits) != 2 || tryOnOutfits[0] != tryOnOutfits[1] {
		t.Fatalf("try_on outfit_id must remain stably mapped 1:1, got %v", tryOnOutfits)
	}

	// Staging must be cleaned up on completed terminal state
	if countStagingEntries(t, env.stagingDir) != 0 {
		t.Fatalf("expected staging dir cleaned after completed import")
	}

	// Idempotent replay with same key & params returns cached result without re-calling Core
	replayRec := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"display_name":    "新林晚",
		"idempotency_key": "idem-bcd-new-1",
	}, "idem-bcd-new-1")
	if replayRec.Code != http.StatusOK || replayRec.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatalf("expected 200 idempotent replay, got %d header=%q body=%s", replayRec.Code, replayRec.Header().Get("Idempotency-Replayed"), replayRec.Body.String())
	}
	env.mu.Lock()
	if env.r02Calls != 1 || env.r03Calls != 1 || env.r07Calls != 3 {
		t.Fatalf("replay must not call Core again, got R02=%d R03=%d R07=%d", env.r02Calls, env.r03Calls, env.r07Calls)
	}
	env.mu.Unlock()

	// Same idempotency key with different display_name -> 409 idempotency_conflict
	conflictRec := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"display_name":    "别的名称",
		"idempotency_key": "idem-bcd-new-1",
	}, "idem-bcd-new-1")
	if conflictRec.Code != http.StatusConflict || !strings.Contains(conflictRec.Body.String(), "idempotency_conflict") {
		t.Fatalf("expected 409 idempotency_conflict, got %d %s", conflictRec.Code, conflictRec.Body.String())
	}
}

func TestCharacterPackImportAppendRecheckAndReconciliation(t *testing.T) {
	pngNew := makeValidPNG(t, 12, 12, color.RGBA{10, 200, 100, 255})
	pngDup := makeValidPNG(t, 12, 12, color.RGBA{200, 200, 10, 255})
	pngRemoved := makeValidPNG(t, 12, 12, color.RGBA{200, 10, 10, 255})
	pngArchived := makeValidPNG(t, 12, 12, color.RGBA{100, 100, 200, 255})
	pngCross := makeValidPNG(t, 12, 12, color.RGBA{180, 100, 220, 255})

	manifest := packManifest{
		SchemaVersion: 1,
		Profile:       "standard",
		Character:     packCharacter{DisplayName: "林晚"},
		Cover:         "photos/new.png",
		Photos: []packPhoto{
			{File: "photos/new.png", Sha256: sha256Hex(pngNew), Purpose: "daily", VisualSummary: "全新照片", MediaType: "image"},
			{File: "photos/dup.png", Sha256: sha256Hex(pngDup), Purpose: "daily", VisualSummary: "重复当前照片", MediaType: "image"},
			{File: "photos/removed.png", Sha256: sha256Hex(pngRemoved), Purpose: "daily", VisualSummary: "已撤销照片", MediaType: "image"},
			{File: "photos/archived.png", Sha256: sha256Hex(pngArchived), Purpose: "daily", VisualSummary: "历史归档照片", MediaType: "image"},
			{File: "photos/cross.png", Sha256: sha256Hex(pngCross), Purpose: "try_on", VisualSummary: "跨用途照片", MediaType: "image", OutfitID: "o1"},
		},
		References: []any{},
	}
	zipBytes := buildCustomZIP(t, func(zw *zip.Writer) {
		mw, _ := zw.Create("manifest.json")
		mb, _ := json.Marshal(manifest)
		_, _ = mw.Write(mb)
		for name, b := range map[string][]byte{
			"photos/new.png":      pngNew,
			"photos/dup.png":      pngDup,
			"photos/removed.png":  pngRemoved,
			"photos/archived.png": pngArchived,
			"photos/cross.png":    pngCross,
		} {
			fw, _ := zw.Create(name)
			_, _ = fw.Write(b)
		}
	})

	setupTargetInventory := func(env *importTestEnv) {
		env.r09Daily = []map[string]any{
			{"photo_id": "p_dup", "version_id": "v_dup", "revision": 1, "purpose": "daily", "sha256": sha256Hex(pngDup), "availability": "current", "visual_summary": "x", "media_type": "image"},
			{"photo_id": "p_rem", "version_id": "v_rem", "revision": 1, "purpose": "daily", "sha256": sha256Hex(pngRemoved), "availability": "removed"},
			{"photo_id": "p_arc", "version_id": "v_arc", "revision": 1, "purpose": "daily", "sha256": sha256Hex(pngArchived), "availability": "archived"},
			{"photo_id": "p_crs", "version_id": "v_crs", "revision": 1, "purpose": "daily", "sha256": sha256Hex(pngCross), "availability": "current", "visual_summary": "y", "media_type": "image"},
		}
	}

	// 1. Policy flipped on between preview and confirm -> 409 append_blocked with exact reason
	for _, tc := range []struct {
		name   string
		sh     bool
		gn     bool
		reason string
	}{
		{"sharing", true, false, "sharing_enabled"},
		{"generation", false, true, "generation_enabled"},
		{"both", true, true, "both_enabled"},
	} {
		t.Run("blocked_"+tc.name, func(t *testing.T) {
			env := newImportTestEnv(t, 10*time.Minute, time.Now)
			setupTargetInventory(env)
			prevRec, prevResp := env.doPreview(t, zipBytes, env.targetAlbumID)
			if prevRec.Code != http.StatusOK || prevResp.AppendAllowed == nil || !*prevResp.AppendAllowed {
				t.Fatalf("expected append allowed on preview, got %d %+v", prevRec.Code, prevResp)
			}
			env.mu.Lock()
			env.sharingOn = tc.sh
			env.genOn = tc.gn
			env.mu.Unlock()

			rec := env.doImport(t, map[string]any{
				"preview_id":      prevResp.PreviewID,
				"mode":            "append",
				"album_id":        env.targetAlbumID,
				"idempotency_key": "k-block-" + tc.name,
			}, "")
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "append_blocked") || !strings.Contains(rec.Body.String(), tc.reason) {
				t.Fatalf("expected 409 append_blocked %s, got %d %s", tc.reason, rec.Code, rec.Body.String())
			}
			env.mu.Lock()
			if env.r07Calls != 0 {
				t.Fatalf("must perform zero R07 writes when blocked")
			}
			env.mu.Unlock()
		})
	}

	// 2. Album changed between preview and confirm -> 409 album_changed
	t.Run("album_changed", func(t *testing.T) {
		env := newImportTestEnv(t, 10*time.Minute, time.Now)
		setupTargetInventory(env)
		_, prevResp := env.doPreview(t, zipBytes, env.targetAlbumID)
		env.mu.Lock()
		env.r09InvRev = "inv_rev_external_change"
		env.mu.Unlock()

		rec := env.doImport(t, map[string]any{
			"preview_id":      prevResp.PreviewID,
			"mode":            "append",
			"album_id":        env.targetAlbumID,
			"idempotency_key": "k-changed",
		}, "")
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "album_changed") {
			t.Fatalf("expected 409 album_changed, got %d %s", rec.Code, rec.Body.String())
		}
		env.mu.Lock()
		if env.r07Calls != 0 {
			t.Fatalf("must perform zero R07 writes when album changed")
		}
		env.mu.Unlock()
	})

	// 3. Full reconciliation: 1 added, 1 skipped (duplicate_current), 3 conflicts (removed/archived/cross-purpose)
	t.Run("reconcile_outcomes", func(t *testing.T) {
		env := newImportTestEnv(t, 10*time.Minute, time.Now)
		setupTargetInventory(env)
		_, prevResp := env.doPreview(t, zipBytes, env.targetAlbumID)
		rec := env.doImport(t, map[string]any{
			"preview_id":      prevResp.PreviewID,
			"mode":            "append",
			"album_id":        env.targetAlbumID,
			"idempotency_key": "k-reconcile",
		}, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d %s", rec.Code, rec.Body.String())
		}
		var resp packImportResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if resp.Status != "completed" || resp.Added != 1 || resp.Skipped != 1 || resp.Conflict != 3 || resp.Failed != 0 {
			t.Fatalf("unexpected reconciliation counts: %+v", resp)
		}
		reasons := map[string]string{}
		for _, it := range resp.Items {
			reasons[it.File] = it.ReasonCode
		}
		if reasons["photos/dup.png"] != "duplicate_current" ||
			reasons["photos/removed.png"] != "conflict_removed" ||
			reasons["photos/archived.png"] != "conflict_non_current" ||
			reasons["photos/cross.png"] != "conflict_cross_purpose" {
			t.Fatalf("unexpected item reasons: %+v", reasons)
		}
	})
}

func TestCharacterPackImportPartialAndResume(t *testing.T) {
	env := newImportTestEnv(t, 10*time.Minute, time.Now)
	png1 := makeValidPNG(t, 10, 10, color.RGBA{255, 0, 0, 255})
	png2 := makeValidPNG(t, 10, 10, color.RGBA{0, 255, 0, 255})
	png3 := makeValidPNG(t, 10, 10, color.RGBA{0, 0, 255, 255})

	manifest := packManifest{
		SchemaVersion: 1,
		Profile:       "standard",
		Character:     packCharacter{DisplayName: "林晚"},
		Cover:         "photos/p1.png",
		Photos: []packPhoto{
			{File: "photos/p1.png", Sha256: sha256Hex(png1), Purpose: "daily", VisualSummary: "一", MediaType: "image"},
			{File: "photos/p2.png", Sha256: sha256Hex(png2), Purpose: "daily", VisualSummary: "二", MediaType: "image"},
			{File: "photos/p3.png", Sha256: sha256Hex(png3), Purpose: "daily", VisualSummary: "三", MediaType: "image"},
		},
		References: []any{},
	}
	zipBytes := buildCustomZIP(t, func(zw *zip.Writer) {
		mw, _ := zw.Create("manifest.json")
		mb, _ := json.Marshal(manifest)
		_, _ = mw.Write(mb)
		for name, b := range map[string][]byte{
			"photos/p1.png": png1,
			"photos/p2.png": png2,
			"photos/p3.png": png3,
		} {
			fw, _ := zw.Create(name)
			_, _ = fw.Write(b)
		}
	})

	_, prevResp := env.doPreview(t, zipBytes, "")
	env.mu.Lock()
	env.failR07OnCall = 2
	env.mu.Unlock()

	rec1 := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"idempotency_key": "idem-resume-1",
	}, "idem-resume-1")
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200 partial, got %d %s", rec1.Code, rec1.Body.String())
	}
	var resp1 packImportResponse
	_ = json.Unmarshal(rec1.Body.Bytes(), &resp1)
	if resp1.Status != "partial" || resp1.Added != 1 || resp1.Failed != 1 || resp1.ResumeToken == "" {
		t.Fatalf("unexpected partial response: %+v", resp1)
	}
	// Staging MUST be retained on partial state.
	if countStagingEntries(t, env.stagingDir) == 0 {
		t.Fatalf("staging dir must be retained on partial import for resume")
	}

	// Clear injected failure and resume with resume_token.
	env.mu.Lock()
	env.failR07OnCall = 0
	env.mu.Unlock()

	rec2 := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"idempotency_key": "idem-resume-1",
		"resume_token":    resp1.ResumeToken,
	}, "idem-resume-1")
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 completed on resume, got %d %s", rec2.Code, rec2.Body.String())
	}
	var resp2 packImportResponse
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
	if resp2.Status != "completed" || resp2.Added != 3 || resp2.Failed != 0 || resp2.ResumeToken != "" {
		t.Fatalf("unexpected resumed response: %+v", resp2)
	}
	if resp2.CharacterID != resp1.CharacterID || resp2.AlbumID != resp1.AlbumID {
		t.Fatalf("resume must reuse character_id and album_id: %+v vs %+v", resp1, resp2)
	}
	env.mu.Lock()
	if env.r02Calls != 1 || env.r03Calls != 1 || len(env.r07Writes) != 3 {
		t.Fatalf("resume must not duplicate character/album/photos: R02=%d R03=%d writes=%d", env.r02Calls, env.r03Calls, len(env.r07Writes))
	}
	env.mu.Unlock()
	if countStagingEntries(t, env.stagingDir) != 0 {
		t.Fatalf("staging dir must be consumed and cleaned after resumed completion")
	}
}

func TestCharacterPackAppendAbortsWhenPolicyEnabledMidFlight(t *testing.T) {
	env := newImportTestEnv(t, 10*time.Minute, time.Now)
	png1 := makeValidPNG(t, 10, 10, color.RGBA{12, 34, 56, 255})
	png2 := makeValidPNG(t, 10, 10, color.RGBA{78, 90, 12, 255})

	manifest := packManifest{
		SchemaVersion: 1,
		Profile:       "standard",
		Character:     packCharacter{DisplayName: "林晚"},
		Cover:         "photos/a.png",
		Photos: []packPhoto{
			{File: "photos/a.png", Sha256: sha256Hex(png1), Purpose: "daily", VisualSummary: "一", MediaType: "image"},
			{File: "photos/b.png", Sha256: sha256Hex(png2), Purpose: "daily", VisualSummary: "二", MediaType: "image"},
		},
		References: []any{},
	}
	zipBytes := buildCustomZIP(t, func(zw *zip.Writer) {
		mw, _ := zw.Create("manifest.json")
		mb, _ := json.Marshal(manifest)
		_, _ = mw.Write(mb)
		for name, b := range map[string][]byte{"photos/a.png": png1, "photos/b.png": png2} {
			fw, _ := zw.Create(name)
			_, _ = fw.Write(b)
		}
	})

	_, prevResp := env.doPreview(t, zipBytes, env.targetAlbumID)
	env.mu.Lock()
	env.hookBeforeR07 = func(callNum int, e *importTestEnv) {
		if callNum == 1 {
			e.mu.Lock()
			e.sharingOn = true
			e.mu.Unlock()
		}
	}
	env.mu.Unlock()

	rec := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "append",
		"album_id":        env.targetAlbumID,
		"idempotency_key": "idem-midflight-policy",
	}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 partial, got %d %s", rec.Code, rec.Body.String())
	}
	var resp packImportResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Status != "partial" || resp.Added != 1 || resp.Failed != 1 || resp.AppendBlockedReason != "sharing_enabled" || resp.ResumeToken == "" {
		t.Fatalf("unexpected mid-flight abort response: %+v", resp)
	}
	if countStagingEntries(t, env.stagingDir) == 0 {
		t.Fatalf("staging must be retained when append aborted mid-flight")
	}
}

func makeMultiPhotoZIP(t *testing.T, displayName string, entries []struct {
	file    string
	png     []byte
	purpose string
	summary string
}) []byte {
	t.Helper()
	photos := make([]packPhoto, 0, len(entries))
	for _, e := range entries {
		photos = append(photos, packPhoto{
			File:          e.file,
			Sha256:        sha256Hex(e.png),
			Purpose:       e.purpose,
			VisualSummary: e.summary,
			MediaType:     "image",
		})
	}
	manifest := packManifest{
		SchemaVersion: 1,
		Profile:       "standard",
		Character:     packCharacter{DisplayName: displayName},
		Cover:         entries[0].file,
		Photos:        photos,
		References:    []any{},
	}
	return buildCustomZIP(t, func(zw *zip.Writer) {
		mw, _ := zw.Create("manifest.json")
		mb, _ := json.Marshal(manifest)
		_, _ = mw.Write(mb)
		for _, e := range entries {
			fw, _ := zw.Create(e.file)
			_, _ = fw.Write(e.png)
		}
	})
}

// D-B01: External concurrent photo addition during R07 write #1 must abort after
// 1 R07 call, return partial + resume_token, and retain staging.
func TestCharacterPackAppendDetectsExternalAdditionMidFlight(t *testing.T) {
	env := newImportTestEnv(t, 10*time.Minute, time.Now)
	png1 := makeValidPNG(t, 10, 10, color.RGBA{11, 22, 33, 255})
	png2 := makeValidPNG(t, 10, 10, color.RGBA{44, 55, 66, 255})
	pngExt := makeValidPNG(t, 10, 10, color.RGBA{99, 88, 77, 255})
	zipBytes := makeMultiPhotoZIP(t, "林晚", []struct {
		file    string
		png     []byte
		purpose string
		summary string
	}{
		{"photos/a.png", png1, "daily", "一"},
		{"photos/b.png", png2, "daily", "二"},
	})

	_, prevResp := env.doPreview(t, zipBytes, env.targetAlbumID)
	env.mu.Lock()
	env.hookBeforeR07 = func(callNum int, e *importTestEnv) {
		if callNum == 1 {
			e.mu.Lock()
			e.r09Daily = append(e.r09Daily, map[string]any{
				"photo_id":       "ph_external",
				"version_id":     "ver_external",
				"revision":       1,
				"purpose":        "daily",
				"sha256":         sha256Hex(pngExt),
				"availability":   "current",
				"visual_summary": "外部并发新增",
				"media_type":     "image",
			})
			e.mu.Unlock()
		}
	}
	env.mu.Unlock()

	rec := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "append",
		"album_id":        env.targetAlbumID,
		"idempotency_key": "idem-db01-ext",
	}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 partial, got %d %s", rec.Code, rec.Body.String())
	}
	var resp packImportResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Status != "partial" || resp.Added != 1 || resp.ResumeToken == "" {
		t.Fatalf("expected partial with added=1 and resume_token, got %+v", resp)
	}
	env.mu.Lock()
	calls := env.r07Calls
	env.mu.Unlock()
	if calls != 1 {
		t.Fatalf("expected exactly 1 R07 call before aborting on external addition, got %d", calls)
	}
	if countStagingEntries(t, env.stagingDir) == 0 {
		t.Fatalf("staging must be retained on partial abort")
	}

	// Resume before external change is resolved must return 409 album_changed.
	resumeRec := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "append",
		"album_id":        env.targetAlbumID,
		"idempotency_key": "idem-db01-ext",
		"resume_token":    resp.ResumeToken,
	}, "")
	if resumeRec.Code != http.StatusConflict || !strings.Contains(resumeRec.Body.String(), "album_changed") {
		t.Fatalf("expected 409 album_changed on resume with external change, got %d %s", resumeRec.Code, resumeRec.Body.String())
	}
}

// D-B02: Resume must validate full RequestDigest (display_name change -> 409)
// and completed resume_token must remain replayable with zero Core calls.
func TestCharacterPackResumeValidatesDigestAndReplaysAfterCompletion(t *testing.T) {
	env := newImportTestEnv(t, 10*time.Minute, time.Now)
	png1 := makeValidPNG(t, 10, 10, color.RGBA{101, 102, 103, 255})
	png2 := makeValidPNG(t, 10, 10, color.RGBA{201, 202, 203, 255})
	zipBytes := makeMultiPhotoZIP(t, "林晚", []struct {
		file    string
		png     []byte
		purpose string
		summary string
	}{
		{"photos/p1.png", png1, "daily", "一"},
		{"photos/p2.png", png2, "daily", "二"},
	})

	_, prevResp := env.doPreview(t, zipBytes, "")
	env.mu.Lock()
	env.failR07OnCall = 2
	env.mu.Unlock()

	rec1 := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"display_name":    "First",
		"idempotency_key": "idem-db02",
	}, "idem-db02")
	var resp1 packImportResponse
	_ = json.Unmarshal(rec1.Body.Bytes(), &resp1)
	if resp1.Status != "partial" || resp1.ResumeToken == "" {
		t.Fatalf("expected partial with resume_token, got %d %+v", rec1.Code, resp1)
	}

	// Mutating display_name on resume must return 409 idempotency_conflict.
	badResume := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"display_name":    "Second",
		"idempotency_key": "idem-db02",
		"resume_token":    resp1.ResumeToken,
	}, "idem-db02")
	if badResume.Code != http.StatusConflict || !strings.Contains(badResume.Body.String(), "idempotency_conflict") {
		t.Fatalf("expected 409 idempotency_conflict when display_name changed on resume, got %d %s", badResume.Code, badResume.Body.String())
	}

	// Valid resume completes import.
	env.mu.Lock()
	env.failR07OnCall = 0
	env.mu.Unlock()

	rec2 := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"display_name":    "First",
		"idempotency_key": "idem-db02",
		"resume_token":    resp1.ResumeToken,
	}, "idem-db02")
	var resp2 packImportResponse
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
	if rec2.Code != http.StatusOK || resp2.Status != "completed" || resp2.Added != 2 {
		t.Fatalf("expected 200 completed on resume, got %d %+v", rec2.Code, resp2)
	}

	env.mu.Lock()
	r02Before, r03Before, r07Before := env.r02Calls, env.r03Calls, env.r07Calls
	env.mu.Unlock()

	// Re-sending the exact same resume request after completion must replay 200 with zero Core calls.
	replayRec := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"display_name":    "First",
		"idempotency_key": "idem-db02",
		"resume_token":    resp1.ResumeToken,
	}, "idem-db02")
	if replayRec.Code != http.StatusOK || replayRec.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatalf("expected 200 replay for completed resume_token, got %d hdr=%q body=%s", replayRec.Code, replayRec.Header().Get("Idempotency-Replayed"), replayRec.Body.String())
	}
	env.mu.Lock()
	if env.r02Calls != r02Before || env.r03Calls != r03Before || env.r07Calls != r07Before {
		t.Fatalf("replay must make zero Core calls")
	}
	env.mu.Unlock()

	// After completion, same resume_token with different display_name still returns 409 idempotency_conflict.
	postConflict := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"display_name":    "Second",
		"idempotency_key": "idem-db02",
		"resume_token":    resp1.ResumeToken,
	}, "idem-db02")
	if postConflict.Code != http.StatusConflict || !strings.Contains(postConflict.Body.String(), "idempotency_conflict") {
		t.Fatalf("expected 409 idempotency_conflict after completion, got %d %s", postConflict.Code, postConflict.Body.String())
	}
}

// D-B03: Staging lease prevents background TTL cleanup from deleting an active
// import whose duration exceeds TTL, and extends TTL before returning partial.
func TestCharacterPackImportLeaseSurvivesTTLAndExtendsForResume(t *testing.T) {
	env := newImportTestEnv(t, 300*time.Millisecond, time.Now)
	png1 := makeValidPNG(t, 10, 10, color.RGBA{1, 100, 200, 255})
	png2 := makeValidPNG(t, 10, 10, color.RGBA{200, 100, 1, 255})
	zipBytes := makeMultiPhotoZIP(t, "林晚", []struct {
		file    string
		png     []byte
		purpose string
		summary string
	}{
		{"photos/p1.png", png1, "daily", "一"},
		{"photos/p2.png", png2, "daily", "二"},
	})

	_, prevResp := env.doPreview(t, zipBytes, "")
	env.mu.Lock()
	env.failR07OnCall = 2
	env.hookBeforeR07 = func(callNum int, e *importTestEnv) {
		if callNum == 1 {
			time.Sleep(600 * time.Millisecond)
		}
	}
	env.mu.Unlock()

	rec1 := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"idempotency_key": "idem-db03-ttl",
	}, "idem-db03-ttl")
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200 partial despite >TTL write, got %d %s", rec1.Code, rec1.Body.String())
	}
	var resp1 packImportResponse
	_ = json.Unmarshal(rec1.Body.Bytes(), &resp1)
	if resp1.Status != "partial" || resp1.Added != 1 || resp1.ResumeToken == "" {
		t.Fatalf("expected partial with resume_token, got %+v", resp1)
	}
	if countStagingEntries(t, env.stagingDir) == 0 {
		t.Fatalf("staging must remain intact and extended after partial import")
	}

	env.mu.Lock()
	env.failR07OnCall = 0
	env.hookBeforeR07 = nil
	env.mu.Unlock()

	rec2 := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"idempotency_key": "idem-db03-ttl",
		"resume_token":    resp1.ResumeToken,
	}, "idem-db03-ttl")
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected resume 200 (not 410), got %d %s", rec2.Code, rec2.Body.String())
	}
	var resp2 packImportResponse
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
	if resp2.Status != "completed" || resp2.Added != 2 {
		t.Fatalf("expected completed with added=2, got %+v", resp2)
	}
}

// D-B04: If post-write R09 temporarily fails after R07 #1 succeeds, return partial
// with added=1 while preserving own write record; once R09 recovers, resume safely
// without misreporting 409 album_changed.
func TestCharacterPackAppendRecoversAfterTransientPostWriteR09Failure(t *testing.T) {
	env := newImportTestEnv(t, 10*time.Minute, time.Now)
	png1 := makeValidPNG(t, 10, 10, color.RGBA{33, 66, 99, 255})
	png2 := makeValidPNG(t, 10, 10, color.RGBA{99, 66, 33, 255})
	zipBytes := makeMultiPhotoZIP(t, "林晚", []struct {
		file    string
		png     []byte
		purpose string
		summary string
	}{
		{"photos/a.png", png1, "daily", "一"},
		{"photos/b.png", png2, "daily", "二"},
	})

	_, prevResp := env.doPreview(t, zipBytes, env.targetAlbumID)
	env.mu.Lock()
	env.hookBeforeR07 = func(callNum int, e *importTestEnv) {
		if callNum == 1 {
			e.mu.Lock()
			e.r09Status = http.StatusInternalServerError
			e.mu.Unlock()
		}
	}
	env.mu.Unlock()

	rec1 := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "append",
		"album_id":        env.targetAlbumID,
		"idempotency_key": "idem-db04-r09",
	}, "")
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200 partial, got %d %s", rec1.Code, rec1.Body.String())
	}
	var resp1 packImportResponse
	_ = json.Unmarshal(rec1.Body.Bytes(), &resp1)
	if resp1.Status != "partial" || resp1.Added != 1 || resp1.ResumeToken == "" {
		t.Fatalf("expected partial added=1 with resume_token, got %+v", resp1)
	}

	// Recover R09 and resume.
	env.mu.Lock()
	env.r09Status = http.StatusOK
	env.hookBeforeR07 = nil
	env.mu.Unlock()

	rec2 := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "append",
		"album_id":        env.targetAlbumID,
		"idempotency_key": "idem-db04-r09",
		"resume_token":    resp1.ResumeToken,
	}, "")
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 completed after R09 recovery, got %d %s", rec2.Code, rec2.Body.String())
	}
	var resp2 packImportResponse
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
	if resp2.Status != "completed" || resp2.Added != 2 || resp2.Failed != 0 {
		t.Fatalf("expected completed added=2, got %+v", resp2)
	}
	env.mu.Lock()
	if len(env.r07Writes) != 2 {
		t.Fatalf("expected exactly 2 R07 writes total, got %d", len(env.r07Writes))
	}
	env.mu.Unlock()
}

func TestCharacterPackAppendPendingVerification(t *testing.T) {
	pack := makeMultiPhotoZIP(t, "Review", []struct {
		file    string
		png     []byte
		purpose string
		summary string
	}{
		{"photos/a.png", makeValidPNG(t, 10, 10, color.RGBA{R: 100, A: 255}), "daily", "first"},
		{"photos/b.png", makeValidPNG(t, 10, 10, color.RGBA{B: 100, A: 255}), "daily", "last"},
	})
	for _, tc := range []struct {
		name       string
		stopAt     int
		external   bool
		wantResume int
	}{
		{"missing_own_write_on_resume", 1, false, http.StatusConflict},
		{"last_write_r09_outage", 2, false, http.StatusOK},
		{"last_write_external_addition", 2, true, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newImportTestEnv(t, 10*time.Minute, time.Now)
			_, preview := env.doPreview(t, pack, env.targetAlbumID)
			env.mu.Lock()
			env.hookBeforeR07 = func(n int, e *importTestEnv) {
				if n != tc.stopAt {
					return
				}
				e.mu.Lock()
				defer e.mu.Unlock()
				if tc.external {
					e.r09Daily = append(e.r09Daily, map[string]any{
						"photo_id": "outside", "version_id": "v_outside", "revision": 1,
						"purpose": "daily", "availability": "current", "sha256": strings.Repeat("a", 64),
					})
				} else {
					e.r09Status = http.StatusInternalServerError
				}
			}
			env.mu.Unlock()
			body := map[string]any{
				"preview_id": preview.PreviewID, "mode": "append",
				"album_id": env.targetAlbumID, "idempotency_key": "idem-pending-check",
			}
			first := env.doImport(t, body, "")
			var partial packImportResponse
			if first.Code != http.StatusOK || json.Unmarshal(first.Body.Bytes(), &partial) != nil ||
				partial.Status != "partial" || partial.Added != tc.stopAt || partial.ResumeToken == "" {
				t.Fatalf("expected resumable partial, got %d %s", first.Code, first.Body.String())
			}
			wantReason := "inventory_check_failed"
			if tc.external {
				wantReason = "album_changed"
			}
			if len(partial.Items) != 2 || partial.Items[tc.stopAt-1].ReasonCode != wantReason {
				t.Fatalf("expected verification reason %q, got %+v", wantReason, partial.Items)
			}
			if countStagingEntries(t, env.stagingDir) != 1 {
				t.Fatal("unverified import lost staging")
			}
			env.mu.Lock()
			env.r09Status = http.StatusOK
			env.hookBeforeR07 = nil
			if tc.stopAt == 1 {
				env.r09Daily = nil
				env.r09InvRev = "inv_after_disappearance"
			}
			env.mu.Unlock()
			body["resume_token"] = partial.ResumeToken
			resume := env.doImport(t, body, "")
			if resume.Code != tc.wantResume {
				t.Fatalf("resume: want %d, got %d %s", tc.wantResume, resume.Code, resume.Body.String())
			}
			if tc.wantResume == http.StatusConflict {
				if !strings.Contains(resume.Body.String(), "album_changed") || countStagingEntries(t, env.stagingDir) != 1 {
					t.Fatalf("expected album_changed with staging retained: %s", resume.Body.String())
				}
			} else {
				var done packImportResponse
				if json.Unmarshal(resume.Body.Bytes(), &done) != nil || done.Status != "completed" ||
					done.Added != 2 || done.ResumeToken != "" || countStagingEntries(t, env.stagingDir) != 0 {
					t.Fatalf("expected verified completion and cleanup: %s", resume.Body.String())
				}
			}
			env.mu.Lock()
			defer env.mu.Unlock()
			if env.r07Calls != tc.stopAt {
				t.Fatalf("verification must not write again: got %d calls, want %d", env.r07Calls, tc.stopAt)
			}
		})
	}
}

// Concurrent requests with same idempotency key must be rejected with 409,
// and missing/corrupted staging files must refuse writes cleanly.
func TestCharacterPackImportConcurrentMutexAndCorruptStaging(t *testing.T) {
	env := newImportTestEnv(t, 10*time.Minute, time.Now)
	png1 := makeValidPNG(t, 10, 10, color.RGBA{50, 150, 250, 255})
	zipBytes := makeMultiPhotoZIP(t, "林晚", []struct {
		file    string
		png     []byte
		purpose string
		summary string
	}{
		{"photos/only.png", png1, "daily", "一"},
	})

	_, prevResp := env.doPreview(t, zipBytes, "")
	entered := make(chan struct{})
	release := make(chan struct{})
	env.mu.Lock()
	env.hookBeforeR07 = func(callNum int, e *importTestEnv) {
		close(entered)
		<-release
	}
	env.mu.Unlock()

	var wg sync.WaitGroup
	var firstCode int
	wg.Add(1)
	go func() {
		defer wg.Done()
		r := env.doImport(t, map[string]any{
			"preview_id":      prevResp.PreviewID,
			"mode":            "new",
			"idempotency_key": "idem-concurrent",
		}, "idem-concurrent")
		firstCode = r.Code
	}()

	<-entered
	second := env.doImport(t, map[string]any{
		"preview_id":      prevResp.PreviewID,
		"mode":            "new",
		"idempotency_key": "idem-concurrent",
	}, "idem-concurrent")
	close(release)
	wg.Wait()

	if firstCode != http.StatusOK {
		t.Fatalf("expected first concurrent import 200, got %d", firstCode)
	}
	if second.Code != http.StatusConflict {
		t.Fatalf("expected second concurrent import 409, got %d %s", second.Code, second.Body.String())
	}

	// Corrupted staging file digest mismatch -> refused with zero writes
	_, prevCorrupt := env.doPreview(t, zipBytes, "")
	staged, ok := env.server.packPreviews.getForOwner(prevCorrupt.PreviewID, env.server.previewOwnerKey(sessionAuth{
		snap: sessionSnapshot{instanceID: testInstanceID, spaceID: env.spaceID, csrf: env.csrf},
	}), env.spaceID)
	if !ok {
		t.Fatalf("expected staged preview present")
	}
	env.mu.Lock()
	r02Before := env.r02Calls
	env.hookBeforeR07 = nil
	env.mu.Unlock()
	if err := os.WriteFile(staged.StagingZIPPath, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	corruptRec := env.doImport(t, map[string]any{
		"preview_id":      prevCorrupt.PreviewID,
		"mode":            "new",
		"idempotency_key": "idem-corrupt",
	}, "idem-corrupt")
	if corruptRec.Code != http.StatusConflict || !strings.Contains(corruptRec.Body.String(), "preview_corrupted") {
		t.Fatalf("expected 409 preview_corrupted, got %d %s", corruptRec.Code, corruptRec.Body.String())
	}
	// Missing staging file -> 410 preview_expired
	if err := os.Remove(staged.StagingZIPPath); err != nil {
		t.Fatal(err)
	}
	missingRec := env.doImport(t, map[string]any{
		"preview_id":      prevCorrupt.PreviewID,
		"mode":            "new",
		"idempotency_key": "idem-missing",
	}, "idem-missing")
	if missingRec.Code != http.StatusGone || !strings.Contains(missingRec.Body.String(), "preview_expired") {
		t.Fatalf("expected 410 preview_expired for missing staging file, got %d %s", missingRec.Code, missingRec.Body.String())
	}
	env.mu.Lock()
	if env.r02Calls != r02Before {
		t.Fatalf("corrupted/missing staging must perform zero R02 writes")
	}
	env.mu.Unlock()
}
