package manage

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type stage2Album struct {
	albumID     string
	characterID string
	mode        string
	timezone    string
	name        string
}

type stage2Photo struct {
	photoID   string
	versionID string
	albumID   string
	sourceRef string
	sha256    string
	summary   string
	fileData  []byte
}

type stage2Receipt struct {
	fingerprint string
	targetID    string
	status      int
	response    []byte
}

type stage2CoreRequest struct {
	method         string
	path           string
	query          string
	auth           string
	cookie         string
	origin         string
	csrf           string
	idempotencyKey string
	ifNoneMatch    string
	contentType    string
	body           string
}

type stage2Core struct {
	ts                 *httptest.Server
	managerToken       string
	hostToken          string
	managerID          string
	spaceID            string
	spaces             []string
	extraManagerTokens map[string]string
	mu                 sync.Mutex
	requests           []stage2CoreRequest
	chars              map[string]map[string]any
	albumByChar        map[string]string
	albums             map[string]*stage2Album
	photos             map[string]*stage2Photo
	photoBySrc         map[string]string
	receipts           map[string]stage2Receipt
	dropAfter          map[string]int
	failBefore         map[string]int
	failStatus         map[string]int
	nextChar           int
	nextAlbum          int
	nextPhoto          int
	nextVersion        int
	sideEffects        int
	stage3             *stage3CoreExt
}

func newStage2Core(t *testing.T) *stage2Core {
	t.Helper()
	c := &stage2Core{
		managerToken:       testManagerToken,
		hostToken:          testHostToken,
		managerID:          testManagerID,
		extraManagerTokens: map[string]string{},
		spaceID:            testSpaceID,
		chars:              map[string]map[string]any{},
		albumByChar:        map[string]string{},
		albums:             map[string]*stage2Album{},
		photos:             map[string]*stage2Photo{},
		photoBySrc:         map[string]string{},
		receipts:           map[string]stage2Receipt{},
		dropAfter:          map[string]int{},
		failBefore:         map[string]int{},
		failStatus:         map[string]int{},
	}
	c.ts = httptest.NewServer(http.HandlerFunc(c.handler))
	t.Cleanup(c.ts.Close)
	return c
}

func (c *stage2Core) addCharacter(id, name string) {
	c.addCharacterInSpace(c.spaceID, id, name)
}

func (c *stage2Core) addCharacterInSpace(spaceID, id, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.chars[id] = map[string]any{
		"character_id": id, "space_id": spaceID, "display_name": name,
		"revision": 1, "album_id": nil, "album_revision": 0,
	}
}

func (c *stage2Core) addAlbum(charID, albumID, mode, timezone, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.albums[albumID] = &stage2Album{albumID: albumID, characterID: charID, mode: mode, timezone: timezone, name: name}
	c.albumByChar[charID] = albumID
	if ch := c.chars[charID]; ch != nil {
		ch["album_id"] = albumID
		ch["album_revision"] = 1
		ch["mode"] = mode
		ch["timezone"] = timezone
	}
}

func (c *stage2Core) snapshotRequests() []stage2CoreRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]stage2CoreRequest, len(c.requests))
	copy(out, c.requests)
	return out
}

func (c *stage2Core) counts() (chars, albums, photos, versions int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.chars), len(c.albums), len(c.photos), len(c.photos)
}

func (c *stage2Core) record(r *http.Request, body string) {
	c.requests = append(c.requests, stage2CoreRequest{
		method: r.Method, path: r.URL.Path, query: r.URL.RawQuery,
		auth: r.Header.Get("Authorization"), cookie: r.Header.Get("Cookie"),
		origin: r.Header.Get("Origin"), csrf: r.Header.Get("X-Tokilife-CSRF"),
		idempotencyKey: r.Header.Get("Idempotency-Key"),
		ifNoneMatch:    r.Header.Get("If-None-Match"),
		contentType:    r.Header.Get("Content-Type"), body: body,
	})
}

func (c *stage2Core) takeDrop(w http.ResponseWriter, path string) bool {
	c.mu.Lock()
	n := c.dropAfter[path]
	if n > 0 {
		c.dropAfter[path] = n - 1
		c.mu.Unlock()
		// Simulate the upstream response being lost after the write committed:
		// the proxy surfaces a gateway error so the caller must retry the same key.
		writeTestJSON(w, http.StatusBadGateway, `{"error":{"code":"upstream_response_lost"}}`)
		return true
	}
	c.mu.Unlock()
	return false
}

func (c *stage2Core) takeFailBefore(w http.ResponseWriter, path string) bool {
	c.mu.Lock()
	n := c.failBefore[path]
	if n > 0 {
		c.failBefore[path] = n - 1
		status := c.failStatus[path]
		c.mu.Unlock()
		if status == 0 {
			status = http.StatusServiceUnavailable
		}
		writeTestJSON(w, status, `{"error":{"code":"service_unavailable"}}`)
		return true
	}
	c.mu.Unlock()
	return false
}

func writeTestJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (c *stage2Core) handler(w http.ResponseWriter, r *http.Request) {
	bodyText := ""
	if !strings.Contains(r.Header.Get("Content-Type"), "multipart/form-data") {
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		bodyText = string(raw)
	}
	c.mu.Lock()
	c.record(r, bodyText)
	c.mu.Unlock()
	if c.stage3 != nil && c.stage3.handle(w, r, bodyText) {
		return
	}

	authHeader := r.Header.Get("Authorization")
	token := strings.TrimPrefix(authHeader, "Bearer ")
	ownerSpace := c.spaceID
	authorized := token == c.managerToken
	c.mu.Lock()
	if owner, ok := c.extraManagerTokens[token]; ok {
		authorized = true
		ownerSpace = owner
	}
	c.mu.Unlock()
	if !authorized {
		if authHeader == "Bearer "+c.hostToken {
			writeTestJSON(w, http.StatusForbidden, `{"error":{"code":"forbidden"}}`)
		} else {
			writeTestJSON(w, http.StatusUnauthorized, `{"error":{"code":"authentication_required"}}`)
		}
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v2/me":
		c.handleMe(w, ownerSpace)
	case r.Method == http.MethodPost && r.URL.Path == "/v2/characters":
		c.handleCreateCharacter(w, r, bodyText)
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v2/characters/") && strings.HasSuffix(r.URL.Path, "/album"):
		c.handlePutAlbum(w, r, bodyText)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v2/albums/") && strings.HasSuffix(r.URL.Path, "/photo-versions"):
		c.handleImportPhoto(w, r)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v2/albums/") && strings.HasSuffix(r.URL.Path, "/photos/search"):
		c.handleSearch(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v2/albums/") && strings.HasSuffix(r.URL.Path, "/media"):
		c.handlePreview(w, r)
	default:
		writeTestJSON(w, http.StatusNotFound, `{"error":{"code":"not_found"}}`)
	}
}

func (c *stage2Core) handleMe(w http.ResponseWriter, ownerSpace string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ids := make([]string, 0, len(c.chars))
	for id := range c.chars {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	chars := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		chars = append(chars, c.chars[id])
	}
	spaces := c.spaces
	if len(spaces) == 0 {
		spaces = []string{c.spaceID}
	}
	payload := map[string]any{"data": map[string]any{
		"identity": map[string]any{
			"type": "admin", "manager_id": c.managerID, "owner_id": ownerSpace,
			"space_ids": spaces,
		},
		"characters": chars, "bindings": []any{}, "next_cursor": "",
	}}
	writeTestJSON(w, http.StatusOK, mustJSON(payload))
}

func (c *stage2Core) handleCreateCharacter(w http.ResponseWriter, r *http.Request, bodyText string) {
	path := "/v2/characters"
	if c.takeFailBefore(w, r.Method+" "+path) {
		return
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	var body struct {
		DisplayName string `json:"display_name"`
	}
	if err := json.Unmarshal([]byte(bodyText), &body); err != nil {
		writeTestJSON(w, http.StatusBadRequest, `{"error":{"code":"invalid_argument"}}`)
		return
	}
	name := strings.TrimSpace(body.DisplayName)
	if name == "" || len(name) > 200 {
		writeTestJSON(w, http.StatusUnprocessableEntity, `{"error":{"code":"invalid_argument","field":"display_name","reason":"invalid"}}`)
		return
	}
	fp := "POST /v2/characters\x00" + name
	c.mu.Lock()
	if rec, ok := c.receipts["char:"+key]; ok {
		c.mu.Unlock()
		if rec.fingerprint != fp {
			writeTestJSON(w, http.StatusConflict, `{"error":{"code":"key_conflict"}}`)
			return
		}
		w.Header().Set("Idempotency-Replayed", "true")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(rec.response)
		return
	}
	c.nextChar++
	cid := "c-test-" + strconv.Itoa(c.nextChar)
	c.chars[cid] = map[string]any{
		"character_id": cid, "space_id": c.spaceID, "display_name": name,
		"revision": 1, "album_id": nil, "album_revision": 0,
	}
	resp := []byte(mustJSON(map[string]any{"data": map[string]any{
		"character_id": cid, "display_name": name, "revision": 1,
	}}))
	c.receipts["char:"+key] = stage2Receipt{fingerprint: fp, targetID: cid, status: http.StatusCreated, response: resp}
	c.mu.Unlock()
	if c.takeDrop(w, r.Method+" "+path) {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write(resp)
}

func (c *stage2Core) handlePutAlbum(w http.ResponseWriter, r *http.Request, bodyText string) {
	path := r.URL.Path
	if c.takeFailBefore(w, r.Method+" "+path) {
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v2/characters/"), "/")
	charID := parts[0]
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	var body struct {
		Mode     string `json:"mode"`
		Timezone string `json:"timezone"`
		Name     string `json:"name"`
	}
	if err := json.Unmarshal([]byte(bodyText), &body); err != nil {
		writeTestJSON(w, http.StatusBadRequest, `{"error":{"code":"invalid_argument"}}`)
		return
	}
	if r.Header.Get("If-None-Match") != "*" {
		writeTestJSON(w, http.StatusPreconditionRequired, `{"error":{"code":"precondition_required"}}`)
		return
	}
	fp := "PUT " + path + "\x00" + bodyText + "\x00*"
	c.mu.Lock()
	if _, ok := c.chars[charID]; !ok {
		c.mu.Unlock()
		writeTestJSON(w, http.StatusNotFound, `{"error":{"code":"not_found"}}`)
		return
	}
	if rec, ok := c.receipts["album:"+key]; ok {
		c.mu.Unlock()
		if rec.fingerprint != fp {
			writeTestJSON(w, http.StatusConflict, `{"error":{"code":"key_conflict"}}`)
			return
		}
		w.Header().Set("Idempotency-Replayed", "true")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(rec.response)
		return
	}
	if _, exists := c.albumByChar[charID]; exists {
		c.mu.Unlock()
		writeTestJSON(w, http.StatusPreconditionFailed, `{"error":{"code":"album_exists"}}`)
		return
	}
	if body.Mode != "standalone" && body.Mode != "upstream" {
		c.mu.Unlock()
		writeTestJSON(w, http.StatusUnprocessableEntity, `{"error":{"code":"invalid_argument","field":"mode"}}`)
		return
	}
	c.nextAlbum++
	aid := "a-test-" + strconv.Itoa(c.nextAlbum)
	c.albums[aid] = &stage2Album{albumID: aid, characterID: charID, mode: body.Mode, timezone: body.Timezone, name: body.Name}
	c.albumByChar[charID] = aid
	ch := c.chars[charID]
	ch["album_id"] = aid
	ch["album_revision"] = 1
	ch["mode"] = body.Mode
	ch["timezone"] = body.Timezone
	resp := []byte(mustJSON(map[string]any{"data": map[string]any{
		"character_id": charID, "album_id": aid, "mode": body.Mode, "timezone": body.Timezone, "revision": 1,
	}}))
	c.receipts["album:"+key] = stage2Receipt{fingerprint: fp, targetID: aid, status: http.StatusCreated, response: resp}
	c.mu.Unlock()
	if c.takeDrop(w, r.Method+" "+path) {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write(resp)
}

type stage2ImportRequest struct {
	Purpose       string
	SourceRef     string
	SHA256        string
	VisualSummary string
	FileName      string
	FileData      []byte
	Fingerprint   string
}

func parseStage2Import(r *http.Request) (stage2ImportRequest, int, string) {
	var out stage2ImportRequest
	_, params, err := mimeParse(r.Header.Get("Content-Type"))
	if err != nil {
		return out, http.StatusUnsupportedMediaType, `{"error":{"code":"unsupported_media_type"}}`
	}
	mr := multipart.NewReader(r.Body, params["boundary"])
	fields := map[string]string{}
	fileCount := 0
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return out, http.StatusUnprocessableEntity, `{"error":{"code":"invalid_argument"}}`
		}
		name := part.FormName()
		if name == "file" {
			fileCount++
			data, _ := io.ReadAll(io.LimitReader(part, maxPhotoImportBytes+1))
			_ = part.Close()
			if len(data) > maxPhotoImportBytes {
				return out, http.StatusRequestEntityTooLarge, `{"error":{"code":"payload_too_large","field":"file"}}`
			}
			out.FileName = part.FileName()
			out.FileData = data
			continue
		}
		data, _ := io.ReadAll(part)
		_ = part.Close()
		fields[name] = strings.TrimSpace(string(data))
	}
	if fileCount != 1 || len(out.FileData) == 0 {
		return out, http.StatusUnprocessableEntity, `{"error":{"code":"invalid_argument","field":"file"}}`
	}
	out.Purpose = fields["purpose"]
	out.SourceRef = fields["source_ref"]
	out.SHA256 = strings.ToLower(fields["sha256"])
	out.VisualSummary = fields["visual_summary"]
	if out.Purpose != "daily" {
		return out, http.StatusUnprocessableEntity, `{"error":{"code":"invalid_argument","field":"purpose"}}`
	}
	if out.SourceRef == "" || out.SHA256 == "" || out.VisualSummary == "" {
		return out, http.StatusUnprocessableEntity, `{"error":{"code":"invalid_argument"}}`
	}
	sum := sha256.Sum256(out.FileData)
	if hex.EncodeToString(sum[:]) != out.SHA256 {
		return out, http.StatusUnprocessableEntity, `{"error":{"code":"invalid_argument","field":"sha256"}}`
	}
	if !bytes.HasPrefix(out.FileData, []byte("\x89PNG\r\n\x1a\n")) {
		return out, http.StatusUnsupportedMediaType, `{"error":{"code":"unsupported_media_type","field":"file"}}`
	}
	out.Fingerprint = out.SourceRef + "\x00" + out.Purpose + "\x00" + out.SHA256 + "\x00" + out.VisualSummary
	return out, 0, ""
}

func mimeParse(contentType string) (string, map[string]string, error) {
	parts := strings.SplitN(contentType, ";", 2)
	params := map[string]string{}
	if len(parts) == 2 {
		for _, kv := range strings.Split(parts[1], ";") {
			kv = strings.TrimSpace(kv)
			if strings.HasPrefix(kv, "boundary=") {
				params["boundary"] = strings.Trim(kv[len("boundary="):], `"`)
			}
		}
	}
	return strings.TrimSpace(parts[0]), params, nil
}

func (c *stage2Core) handleImportPhoto(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if c.takeFailBefore(w, r.Method+" "+path) {
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v2/albums/"), "/")
	albumID := parts[0]
	req, status, errBody := parseStage2Import(r)
	c.mu.Lock()
	c.requests[len(c.requests)-1].body = req.SourceRef + "\x00" + req.VisualSummary + "\x00" + req.SHA256
	if status != 0 {
		c.mu.Unlock()
		writeTestJSON(w, status, errBody)
		return
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if _, ok := c.albums[albumID]; !ok {
		c.mu.Unlock()
		writeTestJSON(w, http.StatusNotFound, `{"error":{"code":"not_found"}}`)
		return
	}
	if rec, ok := c.receipts["photo:"+key]; ok {
		c.mu.Unlock()
		if rec.fingerprint != req.Fingerprint {
			writeTestJSON(w, http.StatusConflict, `{"error":{"code":"key_conflict"}}`)
			return
		}
		w.Header().Set("Idempotency-Replayed", "true")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(rec.status)
		_, _ = w.Write(rec.response)
		return
	}
	srcKey := albumID + "\x00" + req.SourceRef
	if existingVersion, ok := c.photoBySrc[srcKey]; ok {
		existing := c.photos[existingVersion]
		if existing.sha256 != req.SHA256 || existing.summary != req.VisualSummary {
			c.mu.Unlock()
			writeTestJSON(w, http.StatusConflict, `{"error":{"code":"content_conflict","field":"source_ref"}}`)
			return
		}
		resp := []byte(mustJSON(map[string]any{"data": map[string]any{
			"photo_id": existing.photoID, "version_id": existing.versionID, "reused": true,
		}}))
		c.receipts["photo:"+key] = stage2Receipt{fingerprint: req.Fingerprint, targetID: existing.versionID, status: http.StatusOK, response: resp}
		c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(resp)
		return
	}
	// Same purpose+content from another source reuses the existing version.
	for _, existing := range c.photos {
		if existing.albumID == albumID && existing.sha256 == req.SHA256 {
			c.photoBySrc[srcKey] = existing.versionID
			resp := []byte(mustJSON(map[string]any{"data": map[string]any{
				"photo_id": existing.photoID, "version_id": existing.versionID, "reused": true,
			}}))
			c.receipts["photo:"+key] = stage2Receipt{fingerprint: req.Fingerprint, targetID: existing.versionID, status: http.StatusOK, response: resp}
			c.mu.Unlock()
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(resp)
			return
		}
	}
	c.nextPhoto++
	c.nextVersion++
	p := &stage2Photo{
		photoID: "p-test-" + strconv.Itoa(c.nextPhoto), versionID: "v-test-" + strconv.Itoa(c.nextVersion),
		albumID: albumID, sourceRef: req.SourceRef, sha256: req.SHA256, summary: req.VisualSummary,
		fileData: append([]byte(nil), req.FileData...),
	}
	c.photos[p.versionID] = p
	c.photoBySrc[srcKey] = p.versionID
	resp := []byte(mustJSON(map[string]any{"data": map[string]any{
		"photo_id": p.photoID, "version_id": p.versionID, "reused": false,
	}}))
	c.receipts["photo:"+key] = stage2Receipt{fingerprint: req.Fingerprint, targetID: p.versionID, status: http.StatusCreated, response: resp}
	c.mu.Unlock()
	if c.takeDrop(w, r.Method+" "+path) {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write(resp)
}

func (c *stage2Core) handleSearch(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v2/albums/"), "/")
	albumID := parts[0]
	c.mu.Lock()
	defer c.mu.Unlock()
	ids := make([]string, 0)
	for id, p := range c.photos {
		if p.albumID == albumID {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	items := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		p := c.photos[id]
		items = append(items, map[string]any{
			"photo_id": p.photoID, "version_id": p.versionID,
			"visual_summary": p.summary, "availability": "current", "revision": 1,
		})
	}
	writeTestJSON(w, http.StatusOK, mustJSON(map[string]any{"data": map[string]any{
		"match": "exact", "items": items, "visible_count": len(items), "alternatives": []any{}, "missing": []any{},
		"shareability": map[string]any{"state": "blocked", "reasons": []string{"sharing_paused"}}, "next_cursor": "",
	}}))
}

func (c *stage2Core) handlePreview(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/v2/albums/")
	parts := strings.Split(rest, "/")
	if len(parts) != 4 || parts[1] != "photos" || parts[3] != "media" {
		writeTestJSON(w, http.StatusNotFound, `{"error":{"code":"not_found"}}`)
		return
	}
	versionID := parts[2]
	c.mu.Lock()
	p := c.photos[versionID]
	var data []byte
	if p != nil && p.albumID == parts[0] {
		data = append([]byte(nil), p.fileData...)
	}
	c.mu.Unlock()
	if p == nil || len(data) == 0 {
		writeTestJSON(w, http.StatusNotFound, `{"error":{"code":"not_found"}}`)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("X-Content-SHA256", p.sha256)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

type stage2Fixture struct {
	t      *testing.T
	root   string
	core   *stage2Core
	ts     *httptest.Server
	holder *atomic.Value
	srv    *Server
	clock  *testClock
	logs   *syncBuffer
}

func newStage2Fixture(t *testing.T) *stage2Fixture {
	t.Helper()
	return newStage2FixtureWithInstallations(t, []Installation{{
		InstanceID: testInstanceID, CoreBaseURL: "", SpaceID: testSpaceID, InstanceSecret: testInstanceSecret,
	}})
}

func newStage2FixtureWithInstallations(t *testing.T, installations []Installation) *stage2Fixture {
	t.Helper()
	root := t.TempDir()
	clock := &testClock{now: time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)}
	core := newStage2Core(t)
	managerFile := filepath.Join(root, "v2_manager.local.json")
	installationsFile := filepath.Join(root, "manage_installations.json")
	writeJSON(t, managerFile, map[string]any{
		"manager_id": testManagerID, "space_id": testSpaceID,
		"token_env": "TEST_MANAGE_MANAGER_TOKEN", "token": testManagerToken,
	})
	for i := range installations {
		if installations[i].CoreBaseURL == "" {
			installations[i].CoreBaseURL = core.ts.URL
		}
	}
	writeJSON(t, installationsFile, InstallationsFile{Installations: installations})
	holder := &atomic.Value{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		holder.Load().(http.Handler).ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	logs := &syncBuffer{}
	cfg := &Config{
		Listen: ts.Listener.Addr().String(), PublicBaseURL: ts.URL, CoreBaseURL: core.ts.URL,
		SpaceID: testSpaceID, ManagerCredentialFile: managerFile, InstallationsFile: installationsFile,
	}
	srv, err := New(cfg, Options{Now: clock.Now, Logger: newTestLogger(logs)})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	holder.Store(srv.Handler())
	return &stage2Fixture{t: t, root: root, core: core, ts: ts, holder: holder, srv: srv, clock: clock, logs: logs}
}

func (fx *stage2Fixture) do(method, path string, body []byte, headers map[string]string) (*http.Response, []byte) {
	fx.t.Helper()
	req, err := http.NewRequest(method, fx.ts.URL+path, bytes.NewReader(body))
	if err != nil {
		fx.t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		fx.t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, raw
}

func (fx *stage2Fixture) session() (cookie, csrf string) {
	fx.t.Helper()
	return fx.sessionFor(testInstanceID, testInstanceSecret)
}

func (fx *stage2Fixture) sessionFor(instanceID, instanceSecret string) (cookie, csrf string) {
	fx.t.Helper()
	return fx.sessionForSpace(instanceID, instanceSecret, testSpaceID)
}

func (fx *stage2Fixture) sessionForSpace(instanceID, instanceSecret, spaceID string) (cookie, csrf string) {
	fx.t.Helper()
	body, _ := json.Marshal(map[string]any{"core_base_url": fx.core.ts.URL, "space_id": spaceID})
	headers := signRequestHeaders(http.MethodPost, internalTicketPath, instanceSecret, body, fx.clock.Now(), randomNonce())
	headers["X-Tokilife-Instance"] = instanceID
	resp, raw := fx.do(http.MethodPost, internalTicketPath, body, headers)
	if resp.StatusCode != http.StatusCreated {
		fx.t.Fatalf("ticket: %d %s", resp.StatusCode, raw)
	}
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	entryURL, _ := out["entry_url"].(string)
	fxResp, fxRaw := fx.do(http.MethodGet, strings.TrimPrefix(entryURL, fx.ts.URL), nil, nil)
	if fxResp.StatusCode != http.StatusSeeOther {
		fx.t.Fatalf("redeem: %d %s", fxResp.StatusCode, fxRaw)
	}
	c := sessionCookieFrom(fxResp)
	if c == nil {
		fx.t.Fatal("no session cookie")
	}
	pageResp, pageRaw := fx.do(http.MethodGet, "/manage", nil, map[string]string{"Cookie": manageCookieName + "=" + c.Value})
	if pageResp.StatusCode != http.StatusOK {
		fx.t.Fatalf("page: %d %s", pageResp.StatusCode, pageRaw)
	}
	return c.Value, extractCSRF(fx.t, pageRaw)
}

func (fx *stage2Fixture) writeHeaders(cookie, csrf string, extra map[string]string) map[string]string {
	h := map[string]string{
		"Cookie":          manageCookieName + "=" + cookie,
		"Origin":          fx.ts.URL,
		"Sec-Fetch-Site":  "same-origin",
		"X-Tokilife-CSRF": csrf,
	}
	for k, v := range extra {
		h[k] = v
	}
	return h
}

func buildPhotoMultipart(t *testing.T, fileBytes []byte, fields map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	fw, err := mw.CreateFormFile("file", "living-room.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(fileBytes)
	_ = mw.Close()
	return buf.Bytes(), mw.FormDataContentType()
}

func validTestPNG() []byte {
	return append([]byte("\x89PNG\r\n\x1a\n"), []byte("stage2-test-png-bytes")...)
}

func TestStage2AuthorizedWorkflowAgentWritesAndHostIsolation(t *testing.T) {
	fx := newStage2Fixture(t)
	cookie, csrf := fx.session()

	// Host credential alone or ordinary chat context (no management cookie) cannot write.
	charBody := []byte(`{"display_name":"仅宿主尝试"}`)
	resp, _ := fx.do(http.MethodPost, "/manage/api/characters", charBody, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "host-only-char", "Authorization": "Bearer " + testHostToken,
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("host credential without manage session status = %d, want 401", resp.StatusCode)
	}
	resp, _ = fx.do(http.MethodPost, "/manage/api/characters", charBody, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "chat-only-char",
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ordinary chat context status = %d, want 401", resp.StatusCode)
	}
	// Same management session without CSRF/origin is rejected by the shared middleware.
	resp, _ = fx.do(http.MethodPost, "/manage/api/characters", charBody, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "no-csrf-char",
		"Cookie": manageCookieName + "=" + cookie,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("missing CSRF/origin status = %d, want 403", resp.StatusCode)
	}
	// Direct Core R02 with a host credential is forbidden and writes nothing.
	req, _ := http.NewRequest(http.MethodPost, fx.core.ts.URL+"/v2/characters", bytes.NewReader(charBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "direct-host-char")
	req.Header.Set("Authorization", "Bearer "+testHostToken)
	direct, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, direct.Body)
	direct.Body.Close()
	if direct.StatusCode != http.StatusForbidden {
		t.Fatalf("direct host R02 status = %d, want 403", direct.StatusCode)
	}
	if chars, albums, photos, _ := fx.core.counts(); chars != 0 || albums != 0 || photos != 0 {
		t.Fatalf("rejected attempts must not write: chars=%d albums=%d photos=%d", chars, albums, photos)
	}

	// Agent-like HTTP caller with the valid management session performs the full
	// fixed business flow through the same middleware as the page.
	resp, raw := fx.do(http.MethodPost, "/manage/api/characters", charBody, fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "agent-char-1",
	}))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create character: %d %s", resp.StatusCode, raw)
	}
	var charOut struct {
		Data struct {
			CharacterID string `json:"character_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &charOut)
	cid := charOut.Data.CharacterID
	if cid == "" {
		t.Fatalf("missing character_id: %s", raw)
	}
	albumBody := []byte(`{"mode":"standalone","timezone":"Asia/Shanghai"}`)
	resp, raw = fx.do(http.MethodPut, "/manage/api/characters/"+cid+"/album", albumBody, fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "agent-album-1",
	}))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create album: %d %s", resp.StatusCode, raw)
	}
	var albumOut struct {
		Data struct {
			AlbumID string `json:"album_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &albumOut)
	aid := albumOut.Data.AlbumID
	if aid == "" {
		t.Fatalf("missing album_id: %s", raw)
	}
	img := validTestPNG()
	sum := sha256.Sum256(img)
	sha := hex.EncodeToString(sum[:])
	fields := map[string]string{
		"purpose": "daily", "source_ref": "agent-source-1", "sha256": sha,
		"visual_summary": "午后客厅窗边的绿植与木桌，桌面有暖色台灯。",
	}
	mpBody, mpCT := buildPhotoMultipart(t, img, fields)
	resp, raw = fx.do(http.MethodPost, "/manage/api/albums/"+aid+"/photo-versions", mpBody, fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": mpCT, "Idempotency-Key": "agent-photo-1",
	}))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("import photo: %d %s", resp.StatusCode, raw)
	}
	var photoOut struct {
		Data struct {
			PhotoID   string `json:"photo_id"`
			VersionID string `json:"version_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &photoOut)
	if photoOut.Data.PhotoID == "" || photoOut.Data.VersionID == "" {
		t.Fatalf("missing photo/version ids: %s", raw)
	}

	// R09 admin readback and R17 preview through the manage origin.
	searchReq := []byte(`{"limit":10}`)
	resp, raw = fx.do(http.MethodPost, "/manage/api/albums/"+aid+"/photos/search", searchReq, fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": "application/json",
	}))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("search: %d %s", resp.StatusCode, raw)
	}
	if !strings.Contains(string(raw), photoOut.Data.VersionID) {
		t.Fatalf("search readback missing imported version: %s", raw)
	}
	resp, raw = fx.do(http.MethodGet, "/manage/api/albums/"+aid+"/photos/"+photoOut.Data.VersionID+"/media", nil, map[string]string{
		"Cookie": manageCookieName + "=" + cookie,
	})
	if resp.StatusCode != http.StatusOK || !bytes.Equal(raw, img) {
		t.Fatalf("preview: status=%d bytes=%d", resp.StatusCode, len(raw))
	}
	if resp.Header.Get("X-Content-SHA256") != sha || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("preview headers: sha=%q cache=%q", resp.Header.Get("X-Content-SHA256"), resp.Header.Get("Cache-Control"))
	}

	// All Core calls carry only the manager bearer and fixed headers, never the
	// browser cookie, Origin, CSRF, host credential or raw page tokens.
	requests := fx.core.snapshotRequests()
	for _, r := range requests {
		if r.idempotencyKey == "direct-host-char" {
			if r.auth != "Bearer "+testHostToken || r.cookie != "" {
				t.Fatalf("direct host probe recorded unexpectedly: %+v", r)
			}
			continue
		}
		if r.auth != "Bearer "+testManagerToken {
			t.Fatalf("Core call %s %s used auth %q", r.method, r.path, r.auth)
		}
		if r.cookie != "" || r.origin != "" || r.csrf != "" {
			t.Fatalf("Core call %s %s leaked browser headers: cookie=%q origin=%q csrf=%q", r.method, r.path, r.cookie, r.origin, r.csrf)
		}
		if strings.Contains(r.auth, testHostToken) {
			t.Fatalf("Core call used host credential")
		}
	}
	if strings.Contains(fx.logs.String(), testManagerToken) || strings.Contains(fx.logs.String(), testHostToken) {
		t.Fatal("manage logs leaked a credential")
	}
	if strings.Contains(string(raw), testManagerToken) {
		t.Fatal("preview response leaked manager credential")
	}
	pageResp, pageRaw := fx.do(http.MethodGet, "/manage", nil, map[string]string{"Cookie": manageCookieName + "=" + cookie})
	if pageResp.StatusCode != http.StatusOK {
		t.Fatalf("page status = %d", pageResp.StatusCode)
	}
	// UX-01 Stage 3：新嵌入式控制台不再使用旧单页 DOM；这里只同步断言新页面
	// 真实存在的关键元素，安全/凭据隔离断言保持不变。
	for _, id := range []string{
		"appTop", "primaryNav",
		"view-albums", "view-access", "view-studio", "view-settings", "view-system",
		"sidebarToggleBtn", "crumbCurrent",
		"guideProgressPill", "onboardingGrid", "pendingBannerHost",
		"createAlbumModal", "importPhotoModal", "lightboxModal",
	} {
		if !strings.Contains(string(pageRaw), `id="`+id+`"`) {
			t.Fatalf("page missing element %s", id)
		}
	}
	if !strings.Contains(pageResp.Header.Get("Content-Security-Policy"), "img-src 'self'") {
		t.Fatalf("page CSP must allow self preview: %s", pageResp.Header.Get("Content-Security-Policy"))
	}
	charsN, albumsN, photosN, versionsN := fx.core.counts()
	if charsN != 1 || albumsN != 1 || photosN != 1 || versionsN != 1 {
		t.Fatalf("counts: chars=%d albums=%d photos=%d versions=%d", charsN, albumsN, photosN, versionsN)
	}
	if fx.core.sideEffects != 0 {
		t.Fatalf("unexpected side effects: %d", fx.core.sideEffects)
	}
	for _, r := range requests {
		if strings.Contains(r.path, "/deliveries") || strings.Contains(r.path, "/generations") || strings.Contains(r.path, "/binding") {
			t.Fatalf("unexpected Core route: %s %s", r.method, r.path)
		}
	}
}

func TestStage2C04RecoveryResumeAndConflictReadback(t *testing.T) {
	fx := newStage2Fixture(t)
	cookie, csrf := fx.session()
	// Existing same-name characters: exact character_id readback must select the
	// requested ID, never a name-matched record.
	fx.core.addCharacter("char-same-a", "同名角色")
	fx.core.addCharacter("char-same-b", "同名角色")
	getHeaders := map[string]string{"Cookie": manageCookieName + "=" + cookie}
	resp, raw := fx.do(http.MethodGet, "/manage/api/characters/char-same-b", nil, getHeaders)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"character_id":"char-same-b"`) {
		t.Fatalf("exact character readback: %d %s", resp.StatusCode, raw)
	}
	resp, _ = fx.do(http.MethodGet, "/manage/api/characters/missing-id", nil, getHeaders)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing character readback status = %d", resp.StatusCode)
	}

	// R02 applied but response lost: same key+body recovers the same character_id
	// and does not create a second character.
	fx.core.mu.Lock()
	fx.core.dropAfter["POST /v2/characters"] = 1
	fx.core.mu.Unlock()
	body := []byte(`{"display_name":"同名角色"}`)
	hdrs := fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "recover-char-key",
	})
	resp, raw = fx.do(http.MethodPost, "/manage/api/characters", body, hdrs)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("lost R02 response: %d %s", resp.StatusCode, raw)
	}
	charsAfterLoss, _, _, _ := fx.core.counts()
	if charsAfterLoss != 3 {
		t.Fatalf("after R02 response loss chars=%d, want 3", charsAfterLoss)
	}
	resp, raw = fx.do(http.MethodPost, "/manage/api/characters", body, hdrs)
	if resp.StatusCode != http.StatusCreated || resp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("R02 replay: %d replayed=%q body=%s", resp.StatusCode, resp.Header.Get("Idempotency-Replayed"), raw)
	}
	var charOut struct {
		Data struct {
			CharacterID string `json:"character_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &charOut)
	cid := charOut.Data.CharacterID
	if cid == "" || cid == "char-same-a" || cid == "char-same-b" {
		t.Fatalf("new same-name character must have its own id, got %q", cid)
	}
	charsAfterReplay, _, _, _ := fx.core.counts()
	if charsAfterReplay != 3 {
		t.Fatalf("R02 replay created a duplicate character: %d", charsAfterReplay)
	}

	// R03 applied but response lost: retry same key/body recovers the same album.
	albumPath := "PUT /v2/characters/" + cid + "/album"
	fx.core.mu.Lock()
	fx.core.dropAfter[albumPath] = 1
	fx.core.mu.Unlock()
	albumBody := []byte(`{"mode":"standalone","timezone":"Asia/Shanghai"}`)
	albumHdrs := fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "recover-album-key",
	})
	resp, raw = fx.do(http.MethodPut, "/manage/api/characters/"+cid+"/album", albumBody, albumHdrs)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("lost R03 response: %d %s", resp.StatusCode, raw)
	}
	resp, raw = fx.do(http.MethodPut, "/manage/api/characters/"+cid+"/album", albumBody, albumHdrs)
	if resp.StatusCode != http.StatusCreated || resp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("R03 replay: %d replayed=%q body=%s", resp.StatusCode, resp.Header.Get("Idempotency-Replayed"), raw)
	}
	var albumOut struct {
		Data struct {
			AlbumID string `json:"album_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &albumOut)
	if albumOut.Data.AlbumID == "" {
		t.Fatalf("missing replay album_id: %s", raw)
	}
	_, albumsN, _, _ := fx.core.counts()
	if albumsN != 1 {
		t.Fatalf("R03 replay created duplicate albums: %d", albumsN)
	}

	// Character created successfully, then first album creation fails before
	// writing; retain the same character_id and continue creating its album.
	resp, raw = fx.do(http.MethodPost, "/manage/api/characters", []byte(`{"display_name":"续办角色"}`), fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "resume-char-key",
	}))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resume char: %d %s", resp.StatusCode, raw)
	}
	_ = json.Unmarshal(raw, &charOut)
	resumeID := charOut.Data.CharacterID
	resumeAlbumPath := "PUT /v2/characters/" + resumeID + "/album"
	fx.core.mu.Lock()
	fx.core.failBefore[resumeAlbumPath] = 1
	fx.core.failStatus[resumeAlbumPath] = http.StatusServiceUnavailable
	fx.core.mu.Unlock()
	resumeBody := []byte(`{"mode":"upstream","timezone":"UTC"}`)
	resumeHdrs := fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "resume-album-key",
	})
	resp, raw = fx.do(http.MethodPut, "/manage/api/characters/"+resumeID+"/album", resumeBody, resumeHdrs)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("resumed album failure: %d %s", resp.StatusCode, raw)
	}
	// Exact readback shows the character has no album yet.
	resp, raw = fx.do(http.MethodGet, "/manage/api/characters/"+resumeID, nil, getHeaders)
	if resp.StatusCode != http.StatusOK || strings.Contains(string(raw), `"album_id":"`) {
		t.Fatalf("readback after failed R03: %d %s", resp.StatusCode, raw)
	}
	resp, raw = fx.do(http.MethodPut, "/manage/api/characters/"+resumeID+"/album", resumeBody, resumeHdrs)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resumed album retry: %d %s", resp.StatusCode, raw)
	}
	_ = json.Unmarshal(raw, &albumOut)
	if albumOut.Data.AlbumID == "" {
		t.Fatal("resumed album missing id")
	}
	_, albumsN, _, _ = fx.core.counts()
	if albumsN != 2 {
		t.Fatalf("albums after resume=%d, want 2", albumsN)
	}

	// First-create conflict on an existing album: R03 returns album_exists; R01
	// readback returns the existing album and leaves it unchanged (no update).
	fx.core.addCharacter("char-existing", "已有册角色")
	fx.core.addAlbum("char-existing", "a-existing", "standalone", "UTC", "原相册")
	resp, raw = fx.do(http.MethodPut, "/manage/api/characters/char-existing/album",
		[]byte(`{"mode":"upstream","timezone":"Asia/Shanghai","name":"不应更新"}`),
		fx.writeHeaders(cookie, csrf, map[string]string{"Content-Type": "application/json", "Idempotency-Key": "conflict-album-key"}))
	if resp.StatusCode != http.StatusPreconditionFailed || !strings.Contains(string(raw), "album_exists") {
		t.Fatalf("first-create conflict: %d %s", resp.StatusCode, raw)
	}
	resp, raw = fx.do(http.MethodGet, "/manage/api/characters/char-existing", nil, getHeaders)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"album_id":"a-existing"`) ||
		!strings.Contains(string(raw), `"mode":"standalone"`) || !strings.Contains(string(raw), `"timezone":"UTC"`) {
		t.Fatalf("conflict readback: %d %s", resp.StatusCode, raw)
	}
	fx.core.mu.Lock()
	existingAlbum := *fx.core.albums["a-existing"]
	fx.core.mu.Unlock()
	if existingAlbum.mode != "standalone" || existingAlbum.timezone != "UTC" || existingAlbum.name != "原相册" {
		t.Fatalf("existing album was modified: %+v", existingAlbum)
	}

	// Missing mode/timezone is validated locally and never calls Core R03.
	countR03 := func() int {
		n := 0
		for _, r := range fx.core.snapshotRequests() {
			if r.method == http.MethodPut && r.path == "/v2/characters/char-existing/album" {
				n++
			}
		}
		return n
	}
	before := countR03()
	resp, raw = fx.do(http.MethodPut, "/manage/api/characters/char-existing/album", []byte(`{"mode":"standalone","timezone":""}`),
		fx.writeHeaders(cookie, csrf, map[string]string{"Content-Type": "application/json", "Idempotency-Key": "invalid-album-key"}))
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(raw), "timezone") {
		t.Fatalf("invalid R03: %d %s", resp.StatusCode, raw)
	}
	if countR03() != before {
		t.Fatal("invalid R03 must not reach Core")
	}
}

func TestStage2C05PhotoValidationAndRecovery(t *testing.T) {
	fx := newStage2Fixture(t)
	fx.core.addCharacter("char-photo", "照片角色")
	fx.core.addAlbum("char-photo", "a-photo", "standalone", "Asia/Shanghai", "")
	cookie, csrf := fx.session()
	hdrs := fx.writeHeaders(cookie, csrf, nil)

	img := validTestPNG()
	sum := sha256.Sum256(img)
	sha := hex.EncodeToString(sum[:])
	fields := map[string]string{
		"purpose": "daily", "source_ref": "stable-source-1", "sha256": sha,
		"visual_summary": "白天书桌前的安静学习角落，桌面摆着笔记本与暖色台灯。",
	}
	mpBody, mpCT := buildPhotoMultipart(t, img, fields)
	uploadHdrs := fx.writeHeaders(cookie, csrf, map[string]string{
		"Content-Type": mpCT, "Idempotency-Key": "photo-loss-key",
	})
	fx.core.mu.Lock()
	fx.core.dropAfter["POST /v2/albums/a-photo/photo-versions"] = 1
	fx.core.mu.Unlock()
	resp, raw := fx.do(http.MethodPost, "/manage/api/albums/a-photo/photo-versions", mpBody, uploadHdrs)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("lost R07 response: %d %s", resp.StatusCode, raw)
	}
	_, _, photosN, versionsN := fx.core.counts()
	if photosN != 1 || versionsN != 1 {
		t.Fatalf("after R07 response loss photos=%d versions=%d", photosN, versionsN)
	}
	// Retry with the exact same key, source_ref, digest, summary and file bytes.
	resp, raw = fx.do(http.MethodPost, "/manage/api/albums/a-photo/photo-versions", mpBody, uploadHdrs)
	if resp.StatusCode != http.StatusCreated || resp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("R07 replay: %d replayed=%q body=%s", resp.StatusCode, resp.Header.Get("Idempotency-Replayed"), raw)
	}
	var photoOut struct {
		Data struct {
			PhotoID   string `json:"photo_id"`
			VersionID string `json:"version_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &photoOut)
	if photoOut.Data.PhotoID == "" || photoOut.Data.VersionID == "" {
		t.Fatalf("missing replay ids: %s", raw)
	}
	_, _, photosN, versionsN = fx.core.counts()
	if photosN != 1 || versionsN != 1 {
		t.Fatalf("R07 replay created a duplicate: photos=%d versions=%d", photosN, versionsN)
	}
	// Both uploads reached Core with identical logical fields and manager-only headers.
	requests := fx.core.snapshotRequests()
	uploadCount := 0
	var uploadBodies []string
	for _, r := range requests {
		if r.method == http.MethodPost && r.path == "/v2/albums/a-photo/photo-versions" {
			uploadCount++
			uploadBodies = append(uploadBodies, r.idempotencyKey+"|"+r.body)
			if r.cookie != "" || r.origin != "" || r.csrf != "" {
				t.Fatalf("R07 forwarded browser headers: %+v", r)
			}
		}
	}
	if uploadCount != 2 {
		t.Fatalf("Core upload calls=%d, want 2", uploadCount)
	}
	if uploadBodies[0] != uploadBodies[1] || !strings.HasPrefix(uploadBodies[0], "photo-loss-key|stable-source-1\x00") {
		t.Fatalf("retry did not preserve key/source/summary/digest: %v", uploadBodies)
	}

	// Validation failures produce no new version and stay out of Core where the
	// proxy itself can reject them.
	failCases := []struct {
		name       string
		file       []byte
		fields     map[string]string
		extraField map[string]string
		wantStatus int
		wantCode   string
	}{
		{
			name: "invalid media", file: []byte("not an image"),
			fields:     map[string]string{"purpose": "daily", "source_ref": "bad-media", "sha256": sha256Hex([]byte("not an image")), "visual_summary": "无效媒体"},
			wantStatus: http.StatusUnsupportedMediaType, wantCode: "unsupported_media_type",
		},
		{
			name: "missing summary", file: img,
			fields:     map[string]string{"purpose": "daily", "source_ref": "missing-summary", "sha256": sha, "visual_summary": ""},
			wantStatus: http.StatusUnprocessableEntity, wantCode: "invalid_argument",
		},
		{
			name: "missing idempotency key", file: img,
			fields:     map[string]string{"purpose": "daily", "source_ref": "missing-key", "sha256": sha, "visual_summary": "缺键"},
			wantStatus: http.StatusBadRequest, wantCode: "invalid_argument",
		},
		{
			name: "digest mismatch", file: img,
			fields:     map[string]string{"purpose": "daily", "source_ref": "bad-digest", "sha256": strings.Repeat("0", 64), "visual_summary": "摘要不符"},
			wantStatus: http.StatusUnprocessableEntity, wantCode: "invalid_argument",
		},
		{
			name: "unknown replace field", file: img,
			fields:     map[string]string{"purpose": "daily", "source_ref": "unknown-field", "sha256": sha, "visual_summary": "额外字段"},
			extraField: map[string]string{"replace": "true"},
			wantStatus: http.StatusUnprocessableEntity, wantCode: "invalid_argument",
		},
	}
	for _, tc := range failCases {
		t.Run(tc.name, func(t *testing.T) {
			body, ct := buildPhotoMultipart(t, tc.file, tc.fields)
			if len(tc.extraField) > 0 {
				var buf bytes.Buffer
				mw := multipart.NewWriter(&buf)
				for k, v := range tc.fields {
					_ = mw.WriteField(k, v)
				}
				for k, v := range tc.extraField {
					_ = mw.WriteField(k, v)
				}
				fw, _ := mw.CreateFormFile("file", "living-room.png")
				_, _ = fw.Write(tc.file)
				_ = mw.Close()
				body, ct = buf.Bytes(), mw.FormDataContentType()
			}
			h := fx.writeHeaders(cookie, csrf, map[string]string{"Content-Type": ct})
			if tc.name != "missing idempotency key" {
				h["Idempotency-Key"] = "fail-" + tc.name
			}
			resp, raw := fx.do(http.MethodPost, "/manage/api/albums/a-photo/photo-versions", body, h)
			if resp.StatusCode != tc.wantStatus || !strings.Contains(string(raw), tc.wantCode) {
				t.Fatalf("status=%d want=%d body=%s", resp.StatusCode, tc.wantStatus, raw)
			}
			if _, _, p, v := fx.core.counts(); p != 1 || v != 1 {
				t.Fatalf("failed validation created a version: photos=%d versions=%d", p, v)
			}
		})
	}

	// Oversize file (>20 MiB) is rejected with 413 and no new version.
	t.Run("oversize file", func(t *testing.T) {
		big := make([]byte, maxPhotoImportBytes+1)
		copy(big, validTestPNG())
		bigSum := sha256.Sum256(big)
		bigFields := map[string]string{
			"purpose": "daily", "source_ref": "oversize", "sha256": hex.EncodeToString(bigSum[:]), "visual_summary": "超限",
		}
		body, ct := buildPhotoMultipart(t, big, bigFields)
		resp, raw := fx.do(http.MethodPost, "/manage/api/albums/a-photo/photo-versions", body,
			fx.writeHeaders(cookie, csrf, map[string]string{"Content-Type": ct, "Idempotency-Key": "oversize-key"}))
		if resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(raw), "payload_too_large") {
			t.Fatalf("oversize status=%d body=%s", resp.StatusCode, raw)
		}
		if _, _, p, v := fx.core.counts(); p != 1 || v != 1 {
			t.Fatalf("oversize created a version: photos=%d versions=%d", p, v)
		}
	})

	// R09 readback and R17 preview are read-only and return the single version.
	resp, raw = fx.do(http.MethodPost, "/manage/api/albums/a-photo/photos/search", []byte(`{"limit":10}`),
		fx.writeHeaders(cookie, csrf, map[string]string{"Content-Type": "application/json"}))
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), photoOut.Data.VersionID) {
		t.Fatalf("R09 readback: %d %s", resp.StatusCode, raw)
	}
	resp, raw = fx.do(http.MethodGet, "/manage/api/albums/a-photo/photos/"+photoOut.Data.VersionID+"/media", nil, hdrs)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(raw, img) {
		t.Fatalf("R17 preview: status=%d len=%d", resp.StatusCode, len(raw))
	}

	// Corrected content after a validation rejection is submitted as a new
	// logical operation (new key) and succeeds once.
	correctedFields := map[string]string{
		"purpose": "daily", "source_ref": "corrected-source", "sha256": sha,
		"visual_summary": "修正后的客观描述：书桌、笔记本与暖色台灯。",
	}
	correctedBody, correctedCT := buildPhotoMultipart(t, img, correctedFields)
	resp, raw = fx.do(http.MethodPost, "/manage/api/albums/a-photo/photo-versions", correctedBody,
		fx.writeHeaders(cookie, csrf, map[string]string{"Content-Type": correctedCT, "Idempotency-Key": "corrected-key"}))
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		t.Fatalf("corrected upload: %d %s", resp.StatusCode, raw)
	}
	_, _, p, v := fx.core.counts()
	if p != 1 || v != 1 {
		t.Fatalf("same content reuse should keep one version: photos=%d versions=%d", p, v)
	}
	// Only fixed workflow paths were called; no delivery/generation/grant routes.
	for _, r := range fx.core.snapshotRequests() {
		allowed := strings.HasPrefix(r.path, "/v2/me") ||
			r.path == "/v2/characters" ||
			(strings.HasPrefix(r.path, "/v2/characters/") && strings.HasSuffix(r.path, "/album")) ||
			(strings.HasPrefix(r.path, "/v2/albums/") && strings.Contains(r.path, "/photo-versions")) ||
			(strings.HasPrefix(r.path, "/v2/albums/") && strings.HasSuffix(r.path, "/photos/search")) ||
			(strings.HasPrefix(r.path, "/v2/albums/") && strings.HasSuffix(r.path, "/media"))
		if !allowed {
			t.Fatalf("unexpected Core route: %s %s", r.method, r.path)
		}
	}
	if fx.core.sideEffects != 0 {
		t.Fatalf("unexpected side effects: %d", fx.core.sideEffects)
	}
}
