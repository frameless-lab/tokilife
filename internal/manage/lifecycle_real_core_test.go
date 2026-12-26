package manage_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type lifeJSON = map[string]any

func (e *realCorePackEnv) grant(album string, extraScopes ...string) {
	scopes, _ := json.Marshal(append([]string{"read"}, extraScopes...))
	call := func(method, path, token, key string, body lifeJSON) lifeJSON {
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, e.coreTS.URL+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		if method == "PUT" {
			req.Header.Set("If-None-Match", "*")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			e.t.Fatal(err)
		}
		defer resp.Body.Close()
		var out lifeJSON
		if json.NewDecoder(resp.Body).Decode(&out) != nil || resp.StatusCode != 201 {
			e.t.Fatal(resp.StatusCode, out)
		}
		return out["data"].(lifeJSON)
	}
	proof := call("POST", "/v2/me/binding-proofs", "tok-real-pack-host-01", "proof", lifeJSON{"intent": "link", "target_space_id": "space-real-pack"})
	call("PUT", "/v2/me/bindings/"+proof["binding_id"].(string), e.managerTok, "grant", lifeJSON{"mode": "link", "proof": proof["proof"], "grants": []lifeJSON{{"album_id": album, "scopes": string(scopes), "is_default": true}}})
}

func (e *realCorePackEnv) api(method, path, key string, rev int, body lifeJSON, status int) lifeJSON {
	e.t.Helper()
	h := map[string]string{"Idempotency-Key": key}
	if rev > 0 {
		h["If-Match"] = fmt.Sprintf(`"%d"`, rev)
	}
	var payload any
	if body != nil {
		payload = body
	}
	resp, raw := e.doManageJSON(method, "/manage/api/"+path, payload, h)
	var out lifeJSON
	if resp.StatusCode != status || json.Unmarshal(raw, &out) != nil {
		e.t.Fatalf("%s %s %d %.500s", method, path, resp.StatusCode, raw)
	}
	if path == "recycle-bin" && resp.Header.Get("Cache-Control") != "private, no-store" {
		e.t.Fatal(resp.Header)
	}
	if d, ok := out["data"].(lifeJSON); ok {
		return d
	}
	return out
}
func (e *realCorePackEnv) profile(cid string) lifeJSON {
	e.t.Helper()
	for _, c := range e.api("GET", "me", "", 0, nil, 200)["characters"].([]any) {
		if c.(lifeJSON)["character_id"] == cid {
			return c.(lifeJSON)
		}
	}
	e.t.Fatal("missing profile", cid)
	return nil
}
func (e *realCorePackEnv) packBody(album, key string, imgs ...[]byte) lifeJSON {
	status, p := e.previewPack(makeRealTestPackZIP(e.t, "test", imgs[0], imgs[1:]...), album)
	if status != 200 {
		e.t.Fatal(status, p)
	}
	body := lifeJSON{"preview_id": p["preview_id"], "idempotency_key": key, "mode": "new"}
	if album != "" {
		body["mode"] = "append"
		body["album_id"] = album
	}
	return body
}
func (e *realCorePackEnv) runPack(body lifeJSON) lifeJSON {
	return e.api("POST", "character-packs/import", body["idempotency_key"].(string), 0, body, 200)
}
func lifePNG(t *testing.T, r byte) []byte {
	return makeRealTestPNG(t, color.RGBA{R: r, G: 30, B: 80, A: 255})
}

func TestManageLifecycleRealCore(t *testing.T) {
	e := setupRealCorePackEnv(t)
	img := lifePNG(t, 10)
	d := e.runPack(e.packBody("", "new", img))
	cid, album := d["character_id"].(string), d["album_id"].(string)
	path := "characters/" + cid
	c := e.profile(cid)
	vid := c["cover_version_id"].(string)
	cover := lifeJSON{"photo_id": c["cover_photo_id"], "version_id": vid}
	if c["revision"] != float64(2) || c["active_grant_count"] != float64(0) || cover["photo_id"] == nil {
		t.Fatal(c)
	}
	bin := "recycle-bin"
	media := bin + "/albums/" + album + "/photos/" + vid + "/media"
	single := bin + "/photos/" + vid + "/restore"
	batch := bin + "/characters/" + cid + "/restore"
	purge := bin + "/purge"
	for _, r := range []string{"PATCH " + path, "DELETE " + path, "GET " + bin, "GET " + media, "POST " + single, "POST " + batch, "POST " + purge} {
		method, url, _ := strings.Cut(r, " ")
		req, _ := http.NewRequest(method, e.manageTS.URL+"/manage/api/"+url, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Fatal(r, resp.StatusCode)
		}
		if method != "GET" {
			resp, _ = e.doManageJSON(method, "/manage/api/"+url, lifeJSON{}, map[string]string{"X-Tokilife-CSRF": "bad"})
			if resp.StatusCode != 403 {
				t.Fatal(r, resp.StatusCode)
			}
		}
	}
	e.api("PATCH", path, "rename", 2, lifeJSON{"display_name": "named"}, 200)
	e.api("PATCH", path, "clear", 3, lifeJSON{"cover": nil}, 200)
	if p := e.profile(cid); p["display_name"] != "named" || p["cover_version_id"] != nil {
		t.Fatal(p)
	}
	e.api("PATCH", path, "set", 4, lifeJSON{"cover": cover}, 200)
	if e.profile(cid)["cover_version_id"] != vid {
		t.Fatal("cover")
	}
	stale := e.api("GET", bin, "", 0, nil, 200)["recycle_bin_revision"]
	del := e.api("DELETE", path, "del", 5, lifeJSON{}, 200)
	if del["mode"] != "moved_to_recycle_bin" {
		t.Fatal(del)
	}
	snap := e.api("GET", bin, "", 0, nil, 200)
	if len(snap["photos"].([]any)) != 1 || len(snap["characters"].([]any)) != 1 {
		t.Fatal(snap)
	}
	resp, raw := e.doManageJSON("GET", "/manage/api/"+media, nil, nil)
	if resp.StatusCode != 200 || !bytes.Equal(raw, img) || resp.Header.Get("Content-Type") != "image/png" || resp.Header.Get("Cache-Control") != "private, no-store" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal(resp.Header, resp.StatusCode)
	}
	files, err := filepath.Glob(filepath.Join(e.dataDir, "storage", "space-real-pack", cid, "assets", "daily", "*.png"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	if err := os.Rename(files[0], files[0]+".missing"); err != nil {
		t.Fatal(err)
	}
	e.api("GET", media, "", 0, nil, 410)
	if err := os.Rename(files[0]+".missing", files[0]); err != nil {
		t.Fatal(err)
	}
	e.api("GET", media+"?include_removed=0", "", 0, nil, 422)
	e.api("GET", strings.Replace(media, album, "other", 1), "", 0, nil, 404)
	if out := e.api("POST", purge, "stale", 0, lifeJSON{"scope": "all", "recycle_bin_revision": stale}, 409); out["error"].(lifeJSON)["code"] != "recycle_bin_changed" {
		t.Fatal(out)
	}
	e.api("POST", batch, "restore", 0, lifeJSON{"delete_batch_id": del["delete_batch_id"]}, 200)
	e.api("DELETE", path, "again", 7, lifeJSON{}, 200)
	e.api("POST", single, "no", 0, lifeJSON{"restore_character": false}, 409)
	e.api("POST", single, "yes", 0, lifeJSON{"restore_character": true}, 200)
	e.api("DELETE", path, "last", 9, lifeJSON{}, 200)
	e.api("POST", purge, "photo", 0, lifeJSON{"scope": "photo", "version_id": vid}, 200)
	e.api("GET", media, "", 0, nil, 410)
	e.api("POST", purge, "char", 0, lifeJSON{"scope": "character", "character_id": cid}, 200)
	blank := e.api("POST", "characters", "blank", 0, lifeJSON{"display_name": "blank"}, 201)
	if out := e.api("DELETE", "characters/"+blank["character_id"].(string), "direct", 1, lifeJSON{}, 200); out["mode"] != "direct_deleted" {
		t.Fatal(out)
	}
}

func TestPackResumeCoverRealCore(t *testing.T) {
	for _, manual := range []bool{false, true} {
		t.Run(fmt.Sprint(manual), func(t *testing.T) {
			var uploads, patches atomic.Int32
			written := make(chan lifeJSON, 2)
			e := setupRealCorePackEnv(t, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/photo-versions") && uploads.Add(1) == 2 {
						http.Error(w, "interrupted", 503)
						return
					}
					if strings.HasSuffix(r.URL.Path, "/photo-versions") {
						rr := httptest.NewRecorder()
						next.ServeHTTP(rr, r)
						var out lifeJSON
						if json.Unmarshal(rr.Body.Bytes(), &out) == nil && out["data"] != nil {
							written <- out["data"].(lifeJSON)
						} else {
							written <- nil
						}
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(rr.Code)
						w.Write(rr.Body.Bytes())
						return
					}
					if r.Method == "PATCH" {
						patches.Add(1)
						if r.Header.Get("If-Match") != `"1"` {
							t.Error("wrong revision")
						}
					}
					next.ServeHTTP(w, r)
				})
			})
			body := e.packBody("", "resume", lifePNG(t, 1), lifePNG(t, 2))
			partial := e.runPack(body)
			if partial["status"] != "partial" || partial["added"] != float64(1) || patches.Load() != 0 {
				t.Fatal(partial)
			}
			first := <-written
			cid := partial["character_id"].(string)
			if manual {
				e.api("PATCH", "characters/"+cid, "manual", 1, lifeJSON{"display_name": "mine", "cover": lifeJSON{"photo_id": first["photo_id"], "version_id": first["version_id"]}}, 200)
			}
			body["resume_token"] = partial["resume_token"]
			result := e.runPack(body)
			if result["status"] != "completed" || result["added"] != float64(2) {
				t.Fatal(result)
			}
			p := e.profile(cid)
			if manual {
				if p["display_name"] != "mine" || p["cover_version_id"] != first["version_id"] || result["warnings"].([]any)[0] != "cover_revision_conflict" {
					t.Fatal(result, p)
				}
			} else if p["cover_version_id"] != first["version_id"] || result["warnings"] != nil {
				t.Fatal(result, p)
			}
			e.runPack(body)
			if patches.Load() != map[bool]int32{false: 1, true: 2}[manual] {
				t.Fatal(patches.Load())
			}
		})
	}
}

func TestPackExportAndAppendRealCore(t *testing.T) {
	var change atomic.Pointer[http.Request]
	e := setupRealCorePackEnv(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/media") {
				if req := change.Swap(nil); req != nil {
					rr := httptest.NewRecorder()
					next.ServeHTTP(rr, req)
					if rr.Code != 200 {
						t.Errorf("concurrent patch %d %s", rr.Code, rr.Body)
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	result := e.runPack(e.packBody("", "create", lifePNG(t, 1), lifePNG(t, 2)))
	cid, album := result["character_id"].(string), result["album_id"].(string)
	before := e.profile(cid)
	if out := e.runPack(e.packBody(album, "append", lifePNG(t, 3))); out["status"] != "completed" {
		t.Fatal(out)
	}
	if p := e.profile(cid); p["revision"] != before["revision"] || p["cover_version_id"] != before["cover_version_id"] || p["cover_version_id"] == nil {
		t.Fatal(before, p)
	}
	path := "/manage/api/albums/" + album + "/character-pack"
	check := func(portrait bool) {
		resp, raw := e.doManageJSON("GET", path, nil, nil)
		if resp.StatusCode != 200 {
			t.Fatal(resp.StatusCode, string(raw))
		}
		z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			t.Fatal(err)
		}
		f, err := z.Open("manifest.json")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		var m lifeJSON
		if err := json.NewDecoder(f).Decode(&m); err != nil {
			t.Fatal(err)
		}
		for _, v := range m["photos"].([]any) {
			p := v.(lifeJSON)
			if p["file"] == m["cover"] {
				if (p["visual_summary"] == "portrait") != portrait {
					t.Fatal(m)
				}
				return
			}
		}
		t.Fatal("no cover")
	}
	check(false)
	e.api("PATCH", "characters/"+cid, "clear", 2, lifeJSON{"cover": nil}, 200)
	check(true)
	for i, body := range []lifeJSON{{"display_name": "other"}, {"cover": lifeJSON{"photo_id": before["cover_photo_id"], "version_id": before["cover_version_id"]}}} {
		data, _ := json.Marshal(body)
		req := httptest.NewRequest("PATCH", "/v2/characters/"+cid, bytes.NewReader(data))
		req.Header.Set("Authorization", "Bearer "+e.managerTok)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", fmt.Sprint("change", i))
		req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, 3+i))
		change.Store(req)
		resp, raw := e.doManageJSON("GET", path, nil, nil)
		if resp.StatusCode != 409 || !bytes.Contains(raw, []byte("album_changed")) {
			t.Fatal(resp.StatusCode)
		}
	}
}

func TestPackPolicyFailClosedRealCore(t *testing.T) {
	var fault atomic.Int32
	e := setupRealCorePackEnv(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/album") && fault.Load() != 0 {
				rr := httptest.NewRecorder()
				next.ServeHTTP(rr, r)
				var out lifeJSON
				if json.Unmarshal(rr.Body.Bytes(), &out) != nil || rr.Code != 200 {
					t.Error("invalid R04")
					return
				}
				d := out["data"].(lifeJSON)
				switch fault.Load() {
				case 1:
					delete(d, "active_grant_count")
				case 2:
					delete(d["effective"].(lifeJSON)["generation"].(lifeJSON), "available")
				case 3:
					d["active_grant_count"] = "0"
				case 4:
					http.Error(w, "offline", 503)
					return
				case 5:
					w.Write([]byte("{"))
					return
				}
				json.NewEncoder(w).Encode(out)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	album := e.runPack(e.packBody("", "create", lifePNG(t, 1)))["album_id"].(string)
	body := e.packBody(album, "append", lifePNG(t, 2))
	for i := int32(1); i <= 5; i++ {
		fault.Store(i)
		status, p := e.previewPack(makeRealTestPackZIP(t, "test", lifePNG(t, 2)), album)
		if status != 502 || p["append_allowed"] == true {
			t.Fatal(i, status, p)
		}
		e.api("POST", "character-packs/import", "append", 0, body, 502)
	}
}

func TestPackCoverFailureRealCore(t *testing.T) {
	e := setupRealCorePackEnv(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "PATCH" {
				http.Error(w, "unavailable", 503)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	result := e.runPack(e.packBody("", "new", lifePNG(t, 10)))
	if result["status"] != "completed" || result["warnings"].([]any)[0] != "cover_not_applied" {
		t.Fatal(result)
	}
}
