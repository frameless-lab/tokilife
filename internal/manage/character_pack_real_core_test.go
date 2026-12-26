package manage_test

import (
	"archive/zip"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/manage"
	"github.com/frameless-lab/tokilife/internal/server"
)

type realCorePackEnv struct {
	dataDir    string
	t          *testing.T
	coreSrv    *server.CoreServer
	coreTS     *httptest.Server
	manageSrv  *manage.Server
	manageTS   *httptest.Server
	session    *http.Cookie
	csrf       string
	managerTok string
	submitted  chan []string
}

func setupRealCorePackEnv(t *testing.T, wrap ...func(http.Handler) http.Handler) *realCorePackEnv {
	t.Helper()
	root := t.TempDir()
	assetsDir := filepath.Join(root, "assets")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(filepath.Join(assetsDir, "home", "day", "coat"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}

	samplePNG := makeRealTestPNG(t, color.RGBA{R: 120, G: 160, B: 200, A: 255})
	if err := os.WriteFile(filepath.Join(assetsDir, "home", "day", "coat", "sofa.png"), samplePNG, 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{"version":"1.0","items":[{"id":"day_sofa","character_id":"dafeyu","rel_path":"home/day/coat/sofa.png","media_type":"image","room":"home","time_slot":"day","outfit":"coat","scene_tag":"sofa","activity":"沙发休息"}]}`
	if err := os.WriteFile(filepath.Join(assetsDir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	const (
		mgrTok  = "tok-real-pack-mgr-01"
		ownTok  = "tok-real-pack-own-01"
		hostTok = "tok-real-pack-host-01"
		instID  = "dsh-real-pack-inst"
		instSec = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		spaceID = "space-real-pack"
	)

	submitted := make(chan []string, 1)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var input struct {
				Images []string `json:"image"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
			}
			select {
			case submitted <- input.Images:
			default:
				t.Error("duplicate generation")
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"job_id":"pack-test","status":"running"}`)
	}))
	t.Cleanup(provider.Close)
	cfgPath := filepath.Join(root, "core_service.json")
	cfgJSON := `{
		"data_dir": "./data",
		"media_signing_key_env": "REAL_PACK_SIGN_KEY",
		"characters": {
			"dafeyu": {
				"assets_dir": "./assets",
				"timezone": "Asia/Shanghai",
				"cooldown_minutes": 0,
				"photo_limit": 3
			}
		},
		"owners": {
			"owner-1": {"token_env": "REAL_PACK_OWNER_TOKEN", "character_ids": ["dafeyu"]}
		},
		"v2_managers": {
			"mgr-real": {"token_env": "REAL_PACK_MGR_TOKEN", "space_id": "` + spaceID + `"}
		},
		"v2_hosts": {
			"dsh-real": {"token_env": "REAL_PACK_HOST_TOKEN", "subject_env": "REAL_PACK_HOST_SUBJECT"}
		},
		"v2_generation": {
			"ark_default": {
				"base_url": "` + provider.URL + `",
				"unit_price_units": 1200,
				"model": "doubao-seedream-test",
				"api_key_env": "REAL_PACK_ARK_KEY"
			}
		}
	}`
	if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("REAL_PACK_SIGN_KEY", strings.Repeat("4c", 32))
	t.Setenv("REAL_PACK_OWNER_TOKEN", ownTok)
	t.Setenv("REAL_PACK_MGR_TOKEN", mgrTok)
	t.Setenv("REAL_PACK_HOST_TOKEN", hostTok)
	t.Setenv("REAL_PACK_HOST_SUBJECT", "sub-real-pack")
	t.Setenv("REAL_PACK_ARK_KEY", "ark-test-key-real-pack")
	t.Setenv("ARK_API_KEY", "ark-test-key-real-pack")

	settingsPath := filepath.Join(dataDir, ".local_settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"ark_api_key":"ark-test-key-real-pack"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	coreCfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	coreSrv, err := server.New(coreCfg, server.Options{
		SettingsPath: settingsPath,
		Logger:       logger,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := coreSrv.Start(); err != nil {
		t.Fatalf("coreSrv.Start: %v", err)
	}
	t.Cleanup(func() { coreSrv.Stop() })

	handler := coreSrv.Handler()
	for _, fn := range wrap {
		handler = fn(handler)
	}
	coreTS := httptest.NewServer(handler)
	t.Cleanup(coreTS.Close)

	mgrCredFile := filepath.Join(root, "manage-cred.json")
	mgrCredBytes, _ := json.Marshal(map[string]any{
		"manager_id": "mgr-real",
		"space_id":   spaceID,
		"token_env":  "REAL_PACK_MGR_TOKEN",
		"token":      mgrTok,
	})
	if err := os.WriteFile(mgrCredFile, mgrCredBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	instFile := filepath.Join(root, "installations.json")
	instBytes, _ := json.Marshal(map[string]any{
		"installations": []map[string]any{
			{
				"instance_id":     instID,
				"core_base_url":   coreTS.URL,
				"space_id":        spaceID,
				"instance_secret": instSec,
			},
		},
	})
	if err := os.WriteFile(instFile, instBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	var manageHandler http.Handler
	manageTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		manageHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(manageTS.Close)

	mCfg := &manage.Config{
		Listen:                manageTS.Listener.Addr().String(),
		PublicBaseURL:         manageTS.URL,
		CoreBaseURL:           coreTS.URL,
		SpaceID:               spaceID,
		ManagerCredentialFile: mgrCredFile,
		InstallationsFile:     instFile,
	}
	manageSrv, err := manage.New(mCfg, manage.Options{
		Logger:            logger,
		CoreConfigFile:    cfgPath,
		SettingsFile:      settingsPath,
		PreviewStagingDir: filepath.Join(root, "staging"),
		PreviewTTL:        10 * time.Minute,
	})
	if err != nil {
		t.Fatalf("manage.New: %v", err)
	}
	manageHandler = manageSrv.Handler()

	env := &realCorePackEnv{
		submitted:  submitted,
		dataDir:    dataDir,
		t:          t,
		coreSrv:    coreSrv,
		coreTS:     coreTS,
		manageSrv:  manageSrv,
		manageTS:   manageTS,
		managerTok: mgrTok,
	}
	env.login(instID, instSec, spaceID)
	return env
}

func (e *realCorePackEnv) login(instID, instSec, spaceID string) {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{
		"core_base_url": e.coreTS.URL,
		"space_id":      spaceID,
	})
	ts := fmt.Sprintf("%d", time.Now().Unix())
	nonce := "nonce-real-pack-0001"
	sum := sha256.Sum256(body)
	canonical := "POST\n/internal/manage/entry-ticket\n" + ts + "\n" + nonce + "\n" + hex.EncodeToString(sum[:])
	mac := hmac.New(sha256.New, []byte(instSec))
	mac.Write([]byte(canonical))
	sig := hex.EncodeToString(mac.Sum(nil))

	req, _ := http.NewRequest(http.MethodPost, e.manageTS.URL+"/internal/manage/entry-ticket", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tokilife-Instance", instID)
	req.Header.Set("X-Tokilife-Timestamp", ts)
	req.Header.Set("X-Tokilife-Nonce", nonce)
	req.Header.Set("X-Tokilife-Signature", sig)

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		e.t.Fatalf("ticket request: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		e.t.Fatalf("ticket status=%d body=%s", resp.StatusCode, string(raw))
	}
	var ticketResp struct {
		EntryURL string `json:"entry_url"`
	}
	if err := json.Unmarshal(raw, &ticketResp); err != nil || ticketResp.EntryURL == "" {
		e.t.Fatalf("ticket parse failed: %s", string(raw))
	}
	entryURL := ticketResp.EntryURL
	if strings.HasPrefix(entryURL, "/") {
		entryURL = e.manageTS.URL + entryURL
	}
	redeemResp, err := client.Get(entryURL)
	if err != nil {
		e.t.Fatalf("redeem ticket: %v", err)
	}
	_, _ = io.ReadAll(redeemResp.Body)
	redeemResp.Body.Close()
	for _, c := range redeemResp.Cookies() {
		if c.Name == "tokilife_manage" {
			e.session = c
			break
		}
	}
	if e.session == nil {
		e.t.Fatalf("no session cookie set (status=%d)", redeemResp.StatusCode)
	}

	pageReq, _ := http.NewRequest(http.MethodGet, e.manageTS.URL+"/manage", nil)
	pageReq.AddCookie(e.session)
	pageResp, err := client.Do(pageReq)
	if err != nil {
		e.t.Fatalf("get /manage/: %v", err)
	}
	pageRaw, _ := io.ReadAll(pageResp.Body)
	pageResp.Body.Close()
	m := regexp.MustCompile(`name="tokilife-manage-csrf"\s+content="([^"]+)"`).FindSubmatch(pageRaw)
	if len(m) != 2 {
		e.t.Fatalf("csrf meta not found in /manage/")
	}
	e.csrf = string(m[1])
}

func (e *realCorePackEnv) doManageJSON(method, reqPath string, payload any, extraHeaders map[string]string) (*http.Response, []byte) {
	e.t.Helper()
	var bodyReader io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			e.t.Fatal(err)
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, e.manageTS.URL+reqPath, bodyReader)
	if err != nil {
		e.t.Fatal(err)
	}
	req.AddCookie(e.session)
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Origin", e.manageTS.URL)
		req.Header.Set("X-Tokilife-CSRF", e.csrf)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("manage %s %s: %v", method, reqPath, err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, raw
}

func (e *realCorePackEnv) uploadStudioPhoto(album, shot, summary, purpose, kind string, rgb byte, status int, tags ...string) {
	t := e.t
	path := "albums/" + album
	t.Helper()
	img := lifePNG(t, rgb)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for name, value := range map[string]string{
		"purpose": purpose, "reference_kind": kind, "source_ref": "studio:" + shot,
		"visual_summary": summary, "sha256": fmt.Sprintf("%x", sha256.Sum256(img)),
	} {
		if value != "" {
			if err := mw.WriteField(name, value); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(tags) > 0 {
		raw, _ := json.Marshal(tags)
		if err := mw.WriteField("tags", string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	file, err := mw.CreateFormFile("file", shot+".png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(img); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("POST", e.manageTS.URL+"/manage/api/"+path+"/photo-versions", &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(e.session)
	req.Header.Set("Origin", e.manageTS.URL)
	req.Header.Set("X-Tokilife-CSRF", e.csrf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Idempotency-Key", shot)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != status {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s: %d %s", shot, resp.StatusCode, raw)
	}
	if status == 201 {
		pending := e.api("GET", "me", "", 0, nil, 200)["pending"].(lifeJSON)
		if len(tags) > 0 && fmt.Sprint(pending["tags"]) != fmt.Sprint(tags) {
			t.Fatalf("pending tags lost: %v", pending)
		}
		if kind != "" && pending["reference_kind"] != kind {
			t.Fatalf("pending reference lost its kind: %v", pending)
		}
		e.api("POST", "pending/ack", "", 0, lifeJSON{"idempotency_key": shot}, 200)
	}
}

func TestW3HStudioReferenceImportRealCore(t *testing.T) {
	e := setupRealCorePackEnv(t)
	album := e.runPack(e.packBody("", "new", lifePNG(t, 10)))["album_id"].(string)
	path := "albums/" + album
	upload := func(shot, summary, purpose, kind string, rgb byte, status int) {
		e.uploadStudioPhoto(album, shot, summary, purpose, kind, rgb, status)
	}
	upload("no-kind", "正脸锚图", "reference", "", 21, 422)
	upload("wrong-kind", "正脸锚图", "reference", "outfit", 22, 422)
	upload("daily-kind", "生活照", "daily", "face", 23, 422)
	upload("shot_01", "正脸锚图", "reference", "face", 24, 201)
	upload("shot_02", "全身透明立绘", "reference", "character_art", 25, 201)
	found := e.api("POST", path+"/photos/search", "", 0, lifeJSON{"projection": "album_references"}, 200)
	want := map[string]string{"正脸锚图": "face", "全身透明立绘": "character_art"}
	for _, item := range found["items"].([]any) {
		photo := item.(lifeJSON)
		summary := photo["visual_summary"].(string)
		if photo["reference_kind"] != want[summary] || photo["purpose"] != "reference" {
			t.Fatalf("unexpected reference: %v", photo)
		}
		delete(want, summary)
	}
	if len(want) != 0 {
		t.Fatal("missing references", want)
	}
}

func TestW3IPackRoundTripRealCore(t *testing.T) {
	e := setupRealCorePackEnv(t)
	char := e.api("POST", "characters", "source-char", 0, lifeJSON{"display_name": "小蓝"}, 201)
	source := e.api("PUT", "characters/"+char["character_id"].(string)+"/album", "source-album", 0, lifeJSON{"mode": "standalone", "timezone": "Asia/Shanghai", "sharing": lifeJSON{"enabled": false}}, 201)["album_id"].(string)
	e.api("POST", "pending/ack", "", 0, lifeJSON{"idempotency_key": "source-album"}, 200)
	type shot struct {
		summary, purpose, kind string
		tags                   []string
	}
	shots := []shot{
		{"正脸锚图", "reference", "face", nil},
		{"全身透明立绘", "reference", "character_art", nil},
		{"午后自拍", "daily", "", []string{"紫藤花", "阳光,树影"}},
		{"傍晚随手拍", "daily", "", []string{"咖啡杯", "蓝色袖口"}},
	}
	for i, s := range shots {
		e.uploadStudioPhoto(source, fmt.Sprintf("shot_%02d", i+1), s.summary, s.purpose, s.kind, byte(i+1), 201, s.tags...)
	}
	resp, pack := e.doManageJSON("GET", "/manage/api/albums/"+source+"/character-pack", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("export: %d %.500s", resp.StatusCode, pack)
	}
	if status, existing := e.previewPack(pack, source); status != 200 || existing["duplicate_count"] != float64(4) {
		t.Fatal("append preview must recognize both references and both daily photos", status, existing)
	}
	status, preview := e.previewPack(pack, "")
	if status != 200 || preview["reference_count"] != float64(2) || preview["daily_count"] != float64(2) || preview["total_count"] != float64(4) {
		t.Fatal(status, preview)
	}
	result := e.runPack(lifeJSON{"preview_id": preview["preview_id"], "mode": "new", "idempotency_key": "roundtrip"})
	if result["status"] != "completed" || result["added"] != float64(4) || result["album_id"] == source {
		t.Fatal(result)
	}
	album, cid := result["album_id"].(string), result["character_id"].(string)
	post := func(token, action string, body lifeJSON, status int) lifeJSON {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, err := http.NewRequest("POST", e.coreTS.URL+"/v2/albums/"+album+"/"+action, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		if action == "generations" {
			req.Header.Set("Idempotency-Key", "roundtrip-gen")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out lifeJSON
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != status {
			t.Fatal(resp.StatusCode, out, err)
		}
		return out["data"].(lifeJSON)
	}
	bySummary := map[string]lifeJSON{}
	for _, purpose := range []string{"reference", "daily"} {
		data := post(e.managerTok, "photos/search", lifeJSON{"projection": "character_pack", "purpose": purpose}, 200)
		for _, raw := range data["items"].([]any) {
			item := raw.(lifeJSON)
			bySummary[item["visual_summary"].(string)] = item
		}
	}
	for i, s := range shots {
		item := bySummary[s.summary]
		kind, _ := item["reference_kind"].(string)
		if item["purpose"] != s.purpose || kind != s.kind || item["sha256"] != fmt.Sprintf("%x", sha256.Sum256(lifePNG(t, byte(i+1)))) || item["media_type"] != "image" || fmt.Sprint(item["tags"]) != fmt.Sprint(s.tags) {
			t.Fatalf("lost metadata: %+v -> %v", s, item)
		}
	}
	e.grant(album, "request_image")
	const host = "tok-real-pack-host-01"
	search := func(q lifeJSON) []any {
		q["session_ref"] = "session-B"
		return post(host, "photos/search", q, 200)["items"].([]any)
	}
	if got := search(lifeJSON{"limit": 10}); len(got) != 2 {
		t.Fatal(got)
	}
	for _, s := range shots {
		if s.kind != "" {
			if got := search(lifeJSON{"version_id": bySummary[s.summary]["version_id"]}); len(got) != 0 {
				t.Fatal("anchor exposed", got)
			}
			continue
		}
		got := search(lifeJSON{"must": lifeJSON{"keywords": []string{s.tags[0]}}})
		if len(got) != 1 || got[0].(lifeJSON)["visual_summary"] != s.summary {
			t.Fatal(s, got)
		}
	}
	sharing, gen, etag := e.readRealCoreR04(cid)
	if sharing || gen {
		t.Fatal("import restored permissions")
	}
	resp, raw := e.doManageJSON("PUT", "/manage/api/characters/"+cid+"/album", lifeJSON{"confirm_billing": true, "sharing": lifeJSON{"enabled": true}, "generation": lifeJSON{"agent_enabled": true, "preset": "conservative", "provider_profile_id": "ark_default"}}, map[string]string{"Idempotency-Key": "enable", "If-Match": etag})
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode, string(raw))
	}
	post(host, "generations", lifeJSON{"purpose": "daily", "must": lifeJSON{"scene_tag": "kitchen"}, "visual_intent": "厨房里做饭"}, 202)
	select {
	case images := <-e.submitted:
		if len(images) != 2 {
			t.Fatal("expected both identity references", len(images))
		}
		for i, img := range images {
			if img != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(lifePNG(t, byte(i+1))) {
				t.Fatal("wrong reference", i)
			}
		}
	case <-time.After(10 * time.Second):
		t.Fatal("missing submission to local provider")
	}
}

func (e *realCorePackEnv) previewPack(zipBytes []byte, albumID string) (int, map[string]any) {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "pack.zip")
	if err != nil {
		e.t.Fatal(err)
	}
	_, _ = fw.Write(zipBytes)
	if albumID != "" {
		_ = mw.WriteField("album_id", albumID)
	}
	_ = mw.Close()

	req, err := http.NewRequest(http.MethodPost, e.manageTS.URL+"/manage/api/character-packs/preview", &buf)
	if err != nil {
		e.t.Fatal(err)
	}
	req.AddCookie(e.session)
	req.Header.Set("Origin", e.manageTS.URL)
	req.Header.Set("X-Tokilife-CSRF", e.csrf)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("previewPack: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func (e *realCorePackEnv) readRealCoreR04(charID string) (sharingEnabled bool, genEnabled bool, etag string) {
	e.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, e.coreTS.URL+"/v2/characters/"+url.PathEscape(charID)+"/album", nil)
	req.Header.Set("Authorization", "Bearer "+e.managerTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("readRealCoreR04: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("readRealCoreR04 status=%d body=%s", resp.StatusCode, string(raw))
	}
	var parsed struct {
		Data struct {
			Configured struct {
				Sharing struct {
					Enabled bool `json:"enabled"`
				} `json:"sharing"`
				Generation struct {
					AgentEnabled bool `json:"agent_enabled"`
				} `json:"generation"`
			} `json:"configured"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		e.t.Fatalf("parse R04: %v (%s)", err, string(raw))
	}
	return parsed.Data.Configured.Sharing.Enabled, parsed.Data.Configured.Generation.AgentEnabled, resp.Header.Get("ETag")
}

func makeRealTestPNG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 12, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 12; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeRealTestPackZIP(t *testing.T, displayName string, imgBytes []byte, extra ...[]byte) []byte {
	t.Helper()
	sum := sha256.Sum256(imgBytes)
	shaHex := hex.EncodeToString(sum[:])
	manifest := map[string]any{
		"schema_version": 1,
		"profile":        "standard",
		"character":      map[string]any{"display_name": displayName},
		"cover":          "photos/p1.png",
		"references":     []any{},
		"photos": []map[string]any{
			{
				"file":           "photos/p1.png",
				"sha256":         shaHex,
				"purpose":        "daily",
				"visual_summary": "garden",
				"media_type":     "image",
				"scene_tag":      "sofa",
			},
		},
	}
	if len(extra) > 0 {
		manifest["photos"] = append(manifest["photos"].([]map[string]any), map[string]any{"file": "photos/p2.png", "sha256": fmt.Sprintf("%x", sha256.Sum256(extra[0])), "purpose": "daily", "visual_summary": "portrait", "media_type": "image"})
	}
	mBytes, _ := json.Marshal(manifest)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	mw, _ := zw.Create("manifest.json")
	_, _ = mw.Write(mBytes)
	pw, _ := zw.Create("photos/p1.png")
	_, _ = pw.Write(imgBytes)
	if len(extra) > 0 {
		w, _ := zw.Create("photos/p2.png")
		w.Write(extra[0])
	}
	_ = zw.Close()
	return buf.Bytes()
}

// Real Core integration test (no mock R04 / R03 / R09):
// Verifies newly created empty characters, 041-D mode=new characters, and
// sharing/generation policy toggles end-to-end against the real SQLite-backed Core.
func TestCharacterPackRealCorePolicyTransitionsAndEmptyCharacterDefault(t *testing.T) {
	env := setupRealCorePackEnv(t)

	// 1. Empty character created through Manage UI path (sharing.enabled=false) starts appendable.
	resp, raw := env.doManageJSON(http.MethodPost, "/manage/api/characters", map[string]any{
		"display_name": "空角色一号",
	}, map[string]string{"Idempotency-Key": "real-char-1"})
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("create char failed: %d %s", resp.StatusCode, string(raw))
	}
	var charResp struct {
		Data struct {
			CharacterID string `json:"character_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &charResp)
	emptyCharID := charResp.Data.CharacterID
	if emptyCharID == "" {
		t.Fatalf("missing character_id: %s", string(raw))
	}

	// Reject generation.agent_enabled=true during initial album creation.
	badCreateResp, _ := env.doManageJSON(http.MethodPut, "/manage/api/characters/"+emptyCharID+"/album", map[string]any{
		"mode":       "standalone",
		"timezone":   "Asia/Shanghai",
		"generation": map[string]any{"agent_enabled": true},
	}, map[string]string{"Idempotency-Key": "real-alb-bad"})
	if badCreateResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 when enabling generation on album create, got %d", badCreateResp.StatusCode)
	}

	resp, raw = env.doManageJSON(http.MethodPut, "/manage/api/characters/"+emptyCharID+"/album", map[string]any{
		"mode":     "standalone",
		"timezone": "Asia/Shanghai",
		"sharing":  map[string]any{"enabled": false},
	}, map[string]string{"Idempotency-Key": "real-alb-1"})
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("create album failed: %d %s", resp.StatusCode, string(raw))
	}
	var albResp struct {
		Data struct {
			AlbumID string `json:"album_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &albResp)
	emptyAlbumID := albResp.Data.AlbumID
	if emptyAlbumID == "" {
		t.Fatalf("missing album_id: %s", string(raw))
	}

	sh, gen, etag := env.readRealCoreR04(emptyCharID)
	if sh || gen {
		t.Fatalf("expected empty character default sharing=false gen=false on real Core, got sharing=%v gen=%v", sh, gen)
	}

	zipA := makeRealTestPackZIP(t, "导入包A", makeRealTestPNG(t, color.RGBA{R: 220, G: 40, B: 40, A: 255}))
	zipB := makeRealTestPackZIP(t, "导入包B", makeRealTestPNG(t, color.RGBA{R: 40, G: 220, B: 40, A: 255}))

	// Preview against empty character must allow append immediately.
	status, prev := env.previewPack(zipA, emptyAlbumID)
	if status != http.StatusOK || prev["append_allowed"] != true || prev["append_blocked_reason"] != nil {
		t.Fatalf("expected empty character preview append_allowed=true, got status=%d body=%+v", status, prev)
	}

	// Confirm append to empty character succeeds against real Core R07 + R09.
	impResp, impRaw := env.doManageJSON(http.MethodPost, "/manage/api/character-packs/import", map[string]any{
		"preview_id":      prev["preview_id"],
		"mode":            "append",
		"album_id":        emptyAlbumID,
		"idempotency_key": "real-append-empty-1",
	}, map[string]string{"Idempotency-Key": "real-append-empty-1"})
	if impResp.StatusCode != http.StatusOK {
		t.Fatalf("append to empty character failed: %d %s", impResp.StatusCode, string(impRaw))
	}
	var impBody map[string]any
	_ = json.Unmarshal(impRaw, &impBody)
	if impBody["status"] != "completed" || int(impBody["added"].(float64)) != 1 {
		t.Fatalf("unexpected append result: %+v", impBody)
	}

	// Sharing only blocks after a live grant.
	resp, raw = env.doManageJSON(http.MethodPut, "/manage/api/characters/"+emptyCharID+"/album", map[string]any{
		"sharing": map[string]any{"enabled": true},
	}, map[string]string{"Idempotency-Key": "real-pol-sh-on", "If-Match": etag})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("enable sharing failed: %d %s", resp.StatusCode, string(raw))
	}
	sh, gen, etag = env.readRealCoreR04(emptyCharID)
	if !sh || gen {
		t.Fatalf("expected sharing=true gen=false, got sharing=%v gen=%v", sh, gen)
	}
	status, prev = env.previewPack(zipB, emptyAlbumID)
	if status != 200 || prev["append_allowed"] != true {
		t.Fatal(status, prev)
	}
	env.grant(emptyAlbumID)
	if p := env.profile(emptyCharID); p["active_grant_count"] != float64(1) {
		t.Fatal(p)
	}
	status, prev = env.previewPack(zipB, emptyAlbumID)
	if status != http.StatusOK || prev["append_allowed"] != false || prev["append_blocked_reason"] != "sharing_enabled" {
		t.Fatalf("expected sharing_enabled block, got status=%d body=%+v", status, prev)
	}

	// 3. Disable sharing via Manage policy API -> real Core allows append again.
	resp, raw = env.doManageJSON(http.MethodPut, "/manage/api/characters/"+emptyCharID+"/album", map[string]any{
		"sharing": map[string]any{"enabled": false},
	}, map[string]string{"Idempotency-Key": "real-pol-sh-off", "If-Match": etag})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable sharing failed: %d %s", resp.StatusCode, string(raw))
	}
	sh, gen, etag = env.readRealCoreR04(emptyCharID)
	if sh || gen {
		t.Fatalf("expected sharing=false gen=false after pause, got sharing=%v gen=%v", sh, gen)
	}
	status, prev = env.previewPack(zipB, emptyAlbumID)
	if status != http.StatusOK || prev["append_allowed"] != true || prev["append_blocked_reason"] != nil {
		t.Fatalf("expected append allowed after pausing sharing, got status=%d body=%+v", status, prev)
	}

	// 4. Enable auto-generation (sharing still false) -> generation_enabled block.
	resp, raw = env.doManageJSON(http.MethodPut, "/manage/api/characters/"+emptyCharID+"/album", map[string]any{
		"confirm_billing": true,
		"sharing":         map[string]any{"enabled": false},
		"generation": map[string]any{
			"agent_enabled":       true,
			"preset":              "conservative",
			"provider_profile_id": "ark_default",
			"consent": map[string]any{
				"accepted":        true,
				"notice_version":  "v1.2-billing-1",
				"reference_scope": "character_self",
			},
		},
	}, map[string]string{"Idempotency-Key": "real-pol-gen-on", "If-Match": etag})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("enable generation failed: %d %s", resp.StatusCode, string(raw))
	}
	sh, gen, etag = env.readRealCoreR04(emptyCharID)
	if sh || !gen {
		t.Fatalf("expected sharing=false gen=true, got sharing=%v gen=%v", sh, gen)
	}
	status, prev = env.previewPack(zipB, emptyAlbumID)
	if status != http.StatusOK || prev["append_allowed"] != false || prev["append_blocked_reason"] != "generation_enabled" {
		t.Fatalf("expected generation_enabled block, got status=%d body=%+v", status, prev)
	}

	t.Setenv("REAL_PACK_ARK_KEY", "")
	status, prev = env.previewPack(zipB, emptyAlbumID)
	if status != 200 || prev["append_allowed"] != true {
		t.Fatal(status, prev)
	}
	t.Setenv("REAL_PACK_ARK_KEY", "ark-test-key-real-pack")
	// 5. Enable sharing too -> both_enabled block.
	resp, raw = env.doManageJSON(http.MethodPut, "/manage/api/characters/"+emptyCharID+"/album", map[string]any{
		"sharing": map[string]any{"enabled": true},
	}, map[string]string{"Idempotency-Key": "real-pol-both-on", "If-Match": etag})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("enable sharing alongside gen failed: %d %s", resp.StatusCode, string(raw))
	}
	sh, gen, etag = env.readRealCoreR04(emptyCharID)
	if !sh || !gen {
		t.Fatalf("expected sharing=true gen=true, got sharing=%v gen=%v", sh, gen)
	}
	status, prev = env.previewPack(zipB, emptyAlbumID)
	if status != http.StatusOK || prev["append_allowed"] != false || prev["append_blocked_reason"] != "both_enabled" {
		t.Fatalf("expected both_enabled block, got status=%d body=%+v", status, prev)
	}

	// 6. Disable both sharing and generation -> append allowed again.
	resp, raw = env.doManageJSON(http.MethodPut, "/manage/api/characters/"+emptyCharID+"/album", map[string]any{
		"sharing": map[string]any{"enabled": false},
		"generation": map[string]any{
			"agent_enabled":       false,
			"preset":              "conservative",
			"provider_profile_id": "ark_default",
		},
	}, map[string]string{"Idempotency-Key": "real-pol-both-off", "If-Match": etag})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable both failed: %d %s", resp.StatusCode, string(raw))
	}
	sh, gen, _ = env.readRealCoreR04(emptyCharID)
	if sh || gen {
		t.Fatalf("expected sharing=false gen=false, got sharing=%v gen=%v", sh, gen)
	}
	status, prev = env.previewPack(zipB, emptyAlbumID)
	if status != http.StatusOK || prev["append_allowed"] != true || prev["append_blocked_reason"] != nil {
		t.Fatalf("expected append allowed after disabling both, got status=%d body=%+v", status, prev)
	}

	// 7. V12-041-D mode=new import creates character+album with sharing=false & generation=false on real Core.
	status, prevNew := env.previewPack(zipA, "")
	if status != http.StatusOK || prevNew["preview_id"] == "" {
		t.Fatalf("untargeted preview failed: %d %+v", status, prevNew)
	}
	newResp, newRaw := env.doManageJSON(http.MethodPost, "/manage/api/character-packs/import", map[string]any{
		"preview_id":      prevNew["preview_id"],
		"mode":            "new",
		"display_name":    "新导入角色",
		"idempotency_key": "real-import-new-1",
	}, map[string]string{"Idempotency-Key": "real-import-new-1"})
	if newResp.StatusCode != http.StatusOK {
		t.Fatalf("mode=new import failed: %d %s", newResp.StatusCode, string(newRaw))
	}
	var newBody struct {
		CharacterID string `json:"character_id"`
		AlbumID     string `json:"album_id"`
		Status      string `json:"status"`
		Added       int    `json:"added"`
	}
	_ = json.Unmarshal(newRaw, &newBody)
	if newBody.Status != "completed" || newBody.Added != 1 || newBody.CharacterID == "" || newBody.AlbumID == "" {
		t.Fatalf("unexpected mode=new response: %+v", newBody)
	}
	if p := env.profile(newBody.CharacterID); p["cover_version_id"] == nil || p["revision"] != float64(2) {
		t.Fatal(p)
	}
	sh, gen, _ = env.readRealCoreR04(newBody.CharacterID)
	if sh || gen {
		t.Fatalf("mode=new imported character must have sharing=false & gen=false on real Core, got sharing=%v gen=%v", sh, gen)
	}
	status, prevFollow := env.previewPack(zipB, newBody.AlbumID)
	if status != http.StatusOK || prevFollow["append_allowed"] != true || prevFollow["append_blocked_reason"] != nil {
		t.Fatalf("expected follow-up append preview on newly imported character to be allowed, got %d %+v", status, prevFollow)
	}
}

func TestCharacterPackPreviewFastSwitchRealCore(t *testing.T) {
	env := setupRealCorePackEnv(t)

	// Create two real albums: albumA (sharing=false, gen=false) and albumB (sharing=true, gen=false).
	createCharAndAlbum := func(name string, sharingOn bool) (charID, albumID string) {
		resp, raw := env.doManageJSON(http.MethodPost, "/manage/api/characters", map[string]any{
			"display_name": name,
		}, map[string]string{"Idempotency-Key": "fast-ch-" + name})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create char %s failed: %d %s", name, resp.StatusCode, string(raw))
		}
		var ch struct {
			Data struct {
				CharacterID string `json:"character_id"`
			} `json:"data"`
		}
		_ = json.Unmarshal(raw, &ch)
		charID = ch.Data.CharacterID

		resp, raw = env.doManageJSON(http.MethodPut, "/manage/api/characters/"+charID+"/album", map[string]any{
			"mode":     "standalone",
			"timezone": "Asia/Shanghai",
			"sharing":  map[string]any{"enabled": sharingOn},
		}, map[string]string{"Idempotency-Key": "fast-alb-" + name, "If-None-Match": "*"})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create album %s failed: %d %s", name, resp.StatusCode, string(raw))
		}
		var alb struct {
			Data struct {
				AlbumID string `json:"album_id"`
			} `json:"data"`
		}
		_ = json.Unmarshal(raw, &alb)
		return charID, alb.Data.AlbumID
	}

	charAID, albumAID := createCharAndAlbum("快切允许角色", false)
	charBID, albumBID := createCharAndAlbum("快切阻断角色", true)
	_ = charAID

	pngBytes := makeRealTestPNG(t, color.RGBA{R: 40, G: 180, B: 90, A: 255})
	zipBytes := makeRealTestPackZIP(t, "快切测试包", pngBytes)

	// 1. Initial upload with no target album.
	status, prev0 := env.previewPack(zipBytes, "")
	if status != http.StatusOK {
		t.Fatalf("initial preview failed: %d %+v", status, prev0)
	}
	id0, _ := prev0["preview_id"].(string)
	if id0 == "" {
		t.Fatalf("expected non-empty preview_id")
	}

	// 2. Fast-switch to albumA (allowed) via JSON source_preview_id (no file upload).
	resp, raw := env.doManageJSON(http.MethodPost, "/manage/api/character-packs/preview", map[string]any{
		"source_preview_id": id0,
		"album_id":          albumAID,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fast switch to albumA failed: %d %s", resp.StatusCode, string(raw))
	}
	var prev1 map[string]any
	_ = json.Unmarshal(raw, &prev1)
	id1, _ := prev1["preview_id"].(string)
	if id1 == "" || id1 == id0 {
		t.Fatalf("expected new rotated preview_id, old=%s new=%s", id0, id1)
	}
	if prev1["target_album_id"] != albumAID || prev1["append_allowed"] != true || prev1["append_blocked_reason"] != nil {
		t.Fatalf("unexpected albumA preview: %+v", prev1)
	}

	if prev1["photos"].([]any)[0].(map[string]any)["status"] != "new" {
		t.Fatal(prev1)
	}
	for id, want := range map[string]int{id0: 404, id1: 200} {
		response, imageBytes := env.doManageJSON("GET", "/manage/api/character-packs/previews/"+id+"/photos/0", nil, nil)
		if response.StatusCode != want || (want == 200 && !bytes.Equal(imageBytes, pngBytes)) {
			t.Fatalf("photo after rotation: got %d want %d", response.StatusCode, want)
		}
	}
	// 3. Old preview_id id0 must be invalidated immediately (410 preview_expired).
	resp, raw = env.doManageJSON(http.MethodPost, "/manage/api/character-packs/preview", map[string]any{
		"source_preview_id": id0,
		"album_id":          albumAID,
	}, nil)
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("expected 410 for invalidated source_preview_id, got %d %s", resp.StatusCode, string(raw))
	}

	env.grant(albumBID)
	// 4. Fast-switch to albumB (sharing=true -> blocked with sharing_enabled).
	resp, raw = env.doManageJSON(http.MethodPost, "/manage/api/character-packs/preview", map[string]any{
		"source_preview_id": id1,
		"album_id":          albumBID,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fast switch to albumB failed: %d %s", resp.StatusCode, string(raw))
	}
	var prev2 map[string]any
	_ = json.Unmarshal(raw, &prev2)
	id2, _ := prev2["preview_id"].(string)
	if prev2["append_allowed"] != false || prev2["append_blocked_reason"] != "sharing_enabled" {
		t.Fatalf("expected sharing_enabled block on albumB, got %+v", prev2)
	}

	// 5. Close sharing on albumB in real Core -> fast-switch to albumB now succeeds with append_allowed=true.
	_, _, etagB := env.readRealCoreR04(charBID)
	resp, raw = env.doManageJSON(http.MethodPut, "/manage/api/characters/"+charBID+"/album", map[string]any{
		"sharing": map[string]any{"enabled": false},
	}, map[string]string{"Idempotency-Key": "fast-pol-b-off", "If-Match": etagB})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable sharing on albumB failed: %d %s", resp.StatusCode, string(raw))
	}
	resp, raw = env.doManageJSON(http.MethodPost, "/manage/api/character-packs/preview", map[string]any{
		"source_preview_id": id2,
		"album_id":          albumBID,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fast switch to albumB after closing sharing failed: %d %s", resp.StatusCode, string(raw))
	}
	var prev3 map[string]any
	_ = json.Unmarshal(raw, &prev3)
	id3, _ := prev3["preview_id"].(string)
	if prev3["append_allowed"] != true || prev3["append_blocked_reason"] != nil {
		t.Fatalf("expected append allowed after disabling sharing, got %+v", prev3)
	}

	// 6. Fast-switch back to empty target returns strict nulls.
	resp, raw = env.doManageJSON(http.MethodPost, "/manage/api/character-packs/preview", map[string]any{
		"source_preview_id": id3,
		"album_id":          "",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fast switch to empty failed: %d %s", resp.StatusCode, string(raw))
	}
	var prev4 map[string]any
	_ = json.Unmarshal(raw, &prev4)
	if prev4["target_album_id"] != nil || prev4["append_allowed"] != nil || prev4["duplicate_count"] != nil || prev4["conflict_count"] != nil {
		t.Fatalf("expected null target fields for empty album_id, got %+v", prev4)
	}

	// 7. Unknown/invalid source_preview_id returns 410 preview_expired.
	resp, raw = env.doManageJSON(http.MethodPost, "/manage/api/character-packs/preview", map[string]any{
		"source_preview_id": strings.Repeat("f", 32),
		"album_id":          albumAID,
	}, nil)
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("expected 410 for unknown source_preview_id, got %d %s", resp.StatusCode, string(raw))
	}
}
