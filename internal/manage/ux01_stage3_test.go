package manage

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife/internal/manage/webui"
)

func requireNodeBinary(t *testing.T) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("node binary is required for U2-10 frontend checks: %v", err)
	}
	return node
}

// U2-09: /manage serves one embedded single-page console with exactly four
// primary tabs, no iframe or duplicated top bar, shared light/dark theme
// tokens, and the headless studio API mounted same-origin behind the manage
// session and same-origin write checks. Studio output saved through R07 shows
// up in the character album and is searchable via R09.
func TestUX01Stage3EmbeddedConsoleShellAndTheme(t *testing.T) {
	fx := newStage3Fixture(t)
	fxAddCharacter(fx, "char_a", "阿渔", "alb_a")
	cookie, csrf := fx.session()

	// Served /manage page: console V2 shell — 4 primary sidebar entries (角色管理 /
	// 生图工坊 / 聊天接入 / 设置与用量) plus the footer 系统设置 entry, one header
	// with 服务端真实在线状态/主题/引导, no iframe, no leftover placeholders.
	resp, page := fx.do(http.MethodGet, "/manage", nil, map[string]string{"Cookie": manageCookieName + "=" + cookie})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /manage: %d %s", resp.StatusCode, page)
	}
	html := string(page)
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'nonce-") || !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "img-src 'self' data: blob:") {
		t.Fatalf("unexpected CSP: %q", csp)
	}
	if resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("X-Frame-Options = %q, want DENY", resp.Header.Get("X-Frame-Options"))
	}
	if strings.Contains(strings.ToLower(html), "<iframe") {
		t.Fatalf("console shell must not contain an iframe")
	}
	if n := strings.Count(html, "<header"); n != 1 {
		t.Fatalf("console shell must have exactly one <header>, got %d", n)
	}
	if n := strings.Count(html, `id="appTop"`); n != 1 {
		t.Fatalf("console shell must have exactly one appTop, got %d", n)
	}
	for _, nav := range []string{"albums", "studio", "access", "settings", "system"} {
		if n := strings.Count(html, `data-nav="`+nav+`"`); n != 1 {
			t.Fatalf("expected exactly one nav entry data-nav=%q, got %d", nav, n)
		}
	}
	for _, label := range []string{"角色管理", "生图工坊", "聊天接入", "相册策略", "系统设置"} {
		if !strings.Contains(html, label) {
			t.Fatalf("console shell missing nav label %q", label)
		}
	}
	// Navigation order in the master: 角色管理 → 生图工坊 → 聊天接入 → 相册策略, 系统设置 in the footer.
	navOrder := []string{`data-nav="albums"`, `data-nav="studio"`, `data-nav="access"`, `data-nav="settings"`, `data-nav="system"`}
	lastIdx := -1
	for _, token := range navOrder {
		idx := strings.Index(html, token)
		if idx <= lastIdx {
			t.Fatalf("console shell nav order must follow the console V2 master (%s)", token)
		}
		lastIdx = idx
	}
	for _, shellID := range []string{`id="sidebar"`, `id="primaryNav"`, `id="appTop"`, `id="mainWrap"`, `id="view-system"`, `id="sidebarToggleBtn"`, `id="crumbCurrent"`, `id="crumbTrail"`} {
		if !strings.Contains(html, shellID) {
			t.Fatalf("console shell missing %s", shellID)
		}
	}
	// The online pill must not hardcode an online/verified state before real API responses.
	statusIdx := strings.Index(html, `id="authStatusBtn"`)
	if statusIdx < 0 || strings.Contains(html[statusIdx:statusIdx+220], "is-verified") {
		t.Fatalf("online status pill must start neutral (real connection state only)")
	}
	for _, placeholder := range []string{"{{NONCE}}", "{{CSRF}}", "{{SPACE_ID}}", "{{ASSET_VERSION}}"} {
		if strings.Contains(html, placeholder) {
			t.Fatalf("console shell still contains placeholder %s", placeholder)
		}
	}
	if !strings.Contains(html, `name="tokilife-manage-csrf"`) {
		t.Fatalf("console shell missing CSRF meta")
	}
	themeIdx := strings.Index(html, "/manage/static/theme.js")
	appIdx := strings.Index(html, "/manage/static/app.js")
	headEnd := strings.Index(html, "</head>")
	if themeIdx < 0 || appIdx < 0 || headEnd < 0 || themeIdx > appIdx || themeIdx > headEnd {
		t.Fatalf("theme.js must load in <head> before app.js (theme=%d app=%d headEnd=%d)", themeIdx, appIdx, headEnd)
	}
	for _, asset := range []string{"/manage/static/styles.css", "/manage/static/guide.js", "/manage/static/theme.js", "/manage/static/app.js", "/manage/static/assets/tokilife.svg"} {
		if !strings.Contains(html, asset) {
			t.Fatalf("console shell missing asset reference %s", asset)
		}
	}

	// Embedded static assets require a live manage session.
	noCookieResp, noCookieBody := fx.do(http.MethodGet, "/manage/static/app.js", nil, nil)
	if noCookieResp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(noCookieBody), "manage_session_required") {
		t.Fatalf("static asset without session: %d %s", noCookieResp.StatusCode, noCookieBody)
	}
	assets := map[string]string{
		"app.js":              "application/javascript",
		"theme.js":            "application/javascript",
		"guide.js":            "application/javascript",
		"styles.css":          "text/css",
		"assets/tokilife.svg": "image/svg+xml",
	}
	for name, wantCT := range assets {
		r, body := fx.do(http.MethodGet, "/manage/static/"+name, nil, map[string]string{"Cookie": manageCookieName + "=" + cookie})
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET /manage/static/%s: %d %s", name, r.StatusCode, body)
		}
		if ct := r.Header.Get("Content-Type"); !strings.Contains(ct, wantCT) {
			t.Fatalf("GET /manage/static/%s content-type = %q, want %q", name, ct, wantCT)
		}
	}
	if r, _ := fx.do(http.MethodGet, "/manage/static/", nil, map[string]string{"Cookie": manageCookieName + "=" + cookie}); r.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /manage/static/ = %d, want 404", r.StatusCode)
	}

	// Shared theme tokens: light (:root) + dark (:root[data-theme="dark"]) with
	// the same feiyu-studio-theme key used by Studio, and studio canvas styles
	// that consume those tokens.
	css := string(webui.ReadStatic("static/styles.css"))
	lightStart := strings.Index(css, ":root {")
	darkStart := strings.Index(css, `:root[data-theme="dark"] {`)
	if lightStart < 0 || darkStart < 0 || darkStart < lightStart {
		t.Fatalf("styles.css must declare :root light and :root[data-theme=\"dark\"] variable blocks")
	}
	lightBlock := css[lightStart:]
	if end := strings.Index(lightBlock, "}"); end > 0 {
		lightBlock = lightBlock[:end]
	}
	darkBlock := css[darkStart:]
	if end := strings.Index(darkBlock, "}"); end > 0 {
		darkBlock = darkBlock[:end]
	}
	// Console V2 tokens follow the prototype: light (#F5F5F7/#EFEFF2/#FFFFFF/#EAEAEF,
	// primary #27272A) and dark (#1E1E22/#18181B/#26262B/#2E2E34, primary #E4E4E7),
	// while keeping the legacy semantic aliases (--base/--bar/--action) used by the
	// embedded studio canvas. Layout sizes: sidebar 200px, top bar 48px, left pad 32px.
	for _, token := range []string{"--bg: #F5F5F7", "--side: #EFEFF2", "--panel: #FFFFFF", "--soft: #EAEAEF", "--primary: #27272A", "--base:", "--bar:", "--action:"} {
		if !strings.Contains(lightBlock, token) {
			t.Fatalf("light theme block missing console V2 token %q", token)
		}
	}
	for _, token := range []string{"--bg: #1E1E22", "--side: #18181B", "--panel: #26262B", "--soft: #2E2E34", "--primary: #E4E4E7", "--base:", "--bar:", "--action:"} {
		if !strings.Contains(darkBlock, token) {
			t.Fatalf("dark theme block missing console V2 token %q", token)
		}
	}
	for _, token := range []string{"--side-width: 200px", "--top-height: 48px", "--page-pad-x: 32px", "max-width: 1280px", "max-width: 1120px", "max-width: 920px"} {
		if !strings.Contains(css, token) {
			t.Fatalf("styles.css missing console V2 layout token %q", token)
		}
	}
	if !strings.Contains(string(webui.ReadStatic("static/theme.js")), `?? "dark"`) {
		t.Fatalf("theme.js must default to dark when no saved preference exists")
	}
	for _, sel := range []string{".studio-preview-stage", ".studio-ref-slot"} {
		if !strings.Contains(css, sel) {
			t.Fatalf("styles.css missing embedded studio canvas selector %s", sel)
		}
	}
	themeJS := string(webui.ReadStatic("static/theme.js"))
	for _, token := range []string{"feiyu-studio-theme", "dataset.theme", "studio-theme-change", "data-theme-choice"} {
		if !strings.Contains(themeJS, token) {
			t.Fatalf("theme.js missing %q", token)
		}
	}
	if !strings.Contains(html, `data-theme-choice="dark"`) || !strings.Contains(html, `data-theme-choice="light"`) {
		t.Fatalf("console shell missing light/dark theme toggle buttons")
	}

	// The embedded studio mount is protected by the manage session.
	for _, path := range []string{"/manage/studio-api/canvas/app.js", "/manage/studio-api/canvas/index.html", "/manage/studio-api/api/studio/bootstrap", "/manage/studio-api/api/presets", "/manage/studio-api/api/studio/gallery"} {
		r, body := fx.do(http.MethodGet, path, nil, nil)
		if r.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), "manage_session_required") {
			t.Fatalf("GET %s without session: %d %s", path, r.StatusCode, body)
		}
	}
	canvas, fragment := fx.do(http.MethodGet, "/manage/studio-api/canvas/index.html", nil, map[string]string{"Cookie": manageCookieName + "=" + cookie})
	if canvas.StatusCode != http.StatusOK || !strings.Contains(string(fragment), "refShowcaseGrid") || strings.Contains(string(fragment), "<script") {
		t.Fatalf("embedded canvas: %d", canvas.StatusCode)
	}
	bootResp, bootRaw := fx.do(http.MethodGet, "/manage/studio-api/api/studio/bootstrap", nil, map[string]string{"Cookie": manageCookieName + "=" + cookie})
	if bootResp.StatusCode != http.StatusOK || !strings.Contains(string(bootRaw), `"ok":true`) || !strings.Contains(string(bootRaw), "builtin_scenes") || strings.Contains(string(bootRaw), "<html") {
		t.Fatalf("embedded bootstrap: %d %s", bootResp.StatusCode, bootRaw)
	}
	presetsResp, presetsRaw := fx.do(http.MethodGet, "/manage/studio-api/api/presets", nil, map[string]string{"Cookie": manageCookieName + "=" + cookie})
	if presetsResp.StatusCode != http.StatusOK {
		t.Fatalf("embedded presets: %d %s", presetsResp.StatusCode, presetsRaw)
	}
	for _, presetID := range []string{"face_anchor", "fullbody_transparent", "life_photo", "life_photo_pro"} {
		if !strings.Contains(string(presetsRaw), presetID) {
			t.Fatalf("embedded presets missing recipe %s", presetID)
		}
	}

	// Seed a studio output file in the embedded studio work dir (as a finished
	// job would) so the gallery, preview file and R07 album save can be checked.
	dataDir, _, _ := fx.srv.resolveSettingsPaths()
	workDir := filepath.Join(dataDir, "studio-out")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir studio work dir: %v", err)
	}
	shotPNG := makeStage2TestPNG(t, 33)
	shotPath := filepath.Join(workDir, "shot_ux01.png")
	if err := os.WriteFile(shotPath, shotPNG, 0o644); err != nil {
		t.Fatalf("write studio shot: %v", err)
	}

	// Studio write endpoints reject missing session, missing Origin/CSRF, wrong
	// Origin; only the full manage write headers reach Studio.
	estBody := []byte(`{"mode":"single","preset_id":"face_anchor","prompt":"UX-01 工坊估价","ref_images":["shot_ux01.png"]}`)
	estNoSession, _ := fx.do(http.MethodPost, "/manage/studio-api/api/studio/estimate", estBody, map[string]string{"Content-Type": "application/json"})
	if estNoSession.StatusCode != http.StatusUnauthorized {
		t.Fatalf("estimate without session: %d, want 401", estNoSession.StatusCode)
	}
	noCSRF := map[string]string{
		"Cookie": manageCookieName + "=" + cookie, "Origin": fx.ts.URL, "Sec-Fetch-Site": "same-origin", "Content-Type": "application/json",
	}
	estNoCSRF, rawNoCSRF := fx.do(http.MethodPost, "/manage/studio-api/api/studio/estimate", estBody, noCSRF)
	if estNoCSRF.StatusCode != http.StatusForbidden || !strings.Contains(string(rawNoCSRF), "manage_csrf_rejected") {
		t.Fatalf("estimate without CSRF: %d %s", estNoCSRF.StatusCode, rawNoCSRF)
	}
	badOrigin := map[string]string{
		"Cookie": manageCookieName + "=" + cookie, "Origin": "http://evil.example", "Sec-Fetch-Site": "cross-site",
		"X-Tokilife-CSRF": csrf, "Content-Type": "application/json",
	}
	estBadOrigin, rawBadOrigin := fx.do(http.MethodPost, "/manage/studio-api/api/studio/estimate", estBody, badOrigin)
	if estBadOrigin.StatusCode != http.StatusForbidden || !strings.Contains(string(rawBadOrigin), "manage_origin_rejected") {
		t.Fatalf("estimate with bad origin: %d %s", estBadOrigin.StatusCode, rawBadOrigin)
	}
	writeHdr := fx.writeHeaders(cookie, csrf)
	writeHdr["Content-Type"] = "application/json"
	estResp, estRaw := fx.do(http.MethodPost, "/manage/studio-api/api/studio/estimate", estBody, writeHdr)
	if estResp.StatusCode != http.StatusOK {
		t.Fatalf("estimate with manage write headers: %d %s", estResp.StatusCode, estRaw)
	}
	var estOut struct {
		OK     bool   `json:"ok"`
		PlanID string `json:"plan_id"`
		Count  int    `json:"count"`
	}
	if err := json.Unmarshal(estRaw, &estOut); err != nil || !estOut.OK || estOut.Count != 1 || estOut.PlanID == "" {
		t.Fatalf("estimate payload unexpected: %s", estRaw)
	}

	// Gallery lists the studio output, and the preview file is only served with
	// the manage session.
	galResp, galRaw := fx.do(http.MethodGet, "/manage/studio-api/api/studio/gallery", nil, map[string]string{"Cookie": manageCookieName + "=" + cookie})
	if galResp.StatusCode != http.StatusOK {
		t.Fatalf("embedded gallery: %d %s", galResp.StatusCode, galRaw)
	}
	var galOut struct {
		OK    bool `json:"ok"`
		Items []struct {
			ShotID string `json:"shot_id"`
			URL    string `json:"url"`
			Valid  bool   `json:"valid"`
		} `json:"items"`
	}
	if err := json.Unmarshal(galRaw, &galOut); err != nil || !galOut.OK {
		t.Fatalf("gallery payload: %v %s", err, galRaw)
	}
	shotURL, shotID := "", ""
	for _, item := range galOut.Items {
		if item.ShotID == "shot_ux01" {
			shotURL, shotID = item.URL, item.ShotID
			if !item.Valid {
				t.Fatalf("studio shot reported invalid")
			}
		}
	}
	if shotID == "" || !strings.HasPrefix(shotURL, "/api/studio/file?path=") {
		t.Fatalf("gallery missing shot_ux01 preview url: %s", galRaw)
	}
	fileNoSession, _ := fx.do(http.MethodGet, "/manage/studio-api"+shotURL, nil, nil)
	if fileNoSession.StatusCode != http.StatusUnauthorized {
		t.Fatalf("studio file without session: %d, want 401", fileNoSession.StatusCode)
	}
	fileResp, fileBytes := fx.do(http.MethodGet, "/manage/studio-api"+shotURL, nil, map[string]string{"Cookie": manageCookieName + "=" + cookie})
	if fileResp.StatusCode != http.StatusOK || !bytes.Equal(fileBytes, shotPNG) {
		t.Fatalf("studio file preview: status=%d bytes=%d", fileResp.StatusCode, len(fileBytes))
	}

	// One-click save into the selected character album through manage R07.
	sum := sha256.Sum256(shotPNG)
	shaHex := hex.EncodeToString(sum[:])
	mpBody, mpCT := buildPhotoMultipart(t, fileBytes, map[string]string{
		"purpose":        "daily",
		"source_ref":     "studio:" + shotID,
		"sha256":         shaHex,
		"visual_summary": "生图工坊成片：shot_ux01，晴空浅色主题",
	})
	saveHdr := fx.writeHeaders(cookie, csrf)
	saveHdr["Content-Type"] = mpCT
	saveHdr["Idempotency-Key"] = "ux01-stage3-studio-save-1"
	saveResp, saveRaw := fx.do(http.MethodPost, "/manage/api/albums/alb_a/photo-versions", mpBody, saveHdr)
	if saveResp.StatusCode != http.StatusCreated {
		t.Fatalf("save studio output via R07: %d %s", saveResp.StatusCode, saveRaw)
	}
	var saveOut struct {
		Data struct {
			PhotoID   string `json:"photo_id"`
			VersionID string `json:"version_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(saveRaw, &saveOut); err != nil || saveOut.Data.VersionID == "" {
		t.Fatalf("save payload unexpected: %s", saveRaw)
	}
	versionID := saveOut.Data.VersionID

	var saved *stage2Photo
	fx.core.mu.Lock()
	for _, p := range fx.core.photos {
		if p.versionID == versionID {
			saved = p
		}
	}
	fx.core.mu.Unlock()
	if saved == nil || saved.albumID != "alb_a" || saved.sourceRef != "studio:shot_ux01" {
		t.Fatalf("core did not record studio output in alb_a with studio source_ref: %+v", saved)
	}

	// The saved studio output is visible through R09 and previewable via R17.
	searchResp, searchRaw := fxJSONReq(t, fx, http.MethodPost, "/manage/api/albums/alb_a/photos/search", cookie, csrf, map[string]any{"purpose": "daily", "limit": 10}, nil)
	if searchResp.StatusCode != http.StatusOK || !strings.Contains(string(searchRaw), versionID) || !strings.Contains(string(searchRaw), "生图工坊成片") {
		t.Fatalf("R09 search after studio save: %d %s", searchResp.StatusCode, searchRaw)
	}
	previewResp, previewRaw := fx.do(http.MethodGet, "/manage/api/albums/alb_a/photos/"+versionID+"/media", nil, map[string]string{"Cookie": manageCookieName + "=" + cookie})
	if previewResp.StatusCode != http.StatusOK || !bytes.Equal(previewRaw, shotPNG) {
		t.Fatalf("R17 preview after studio save: %d bytes=%d", previewResp.StatusCode, len(previewRaw))
	}
	if previewResp.Header.Get("X-Content-SHA256") != shaHex {
		t.Fatalf("preview sha header = %q, want %q", previewResp.Header.Get("X-Content-SHA256"), shaHex)
	}
}

// U2-10: guide.js computes the 4-step onboarding progress for the empty,
// album-only, album+photo-without-grant, and fully-ready states; the embedded
// JS passes `node --check`; and the static DOM contract (key IDs, tabs, tour
// selectors, real API references) is complete and internally consistent.
func TestUX01Stage3GuideProgressAndFrontendContract(t *testing.T) {
	node := requireNodeBinary(t)
	tmp := t.TempDir()

	// 1. node --check on every embedded console script.
	for _, name := range []string{"app.js", "guide.js", "theme.js"} {
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, webui.ReadStatic("static/"+name), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		cmd := exec.Command(node, "--check", p)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("node --check %s failed: %v\n%s", name, err, out)
		}
	}

	// 2. Evaluate the embedded guide.js in Node for all real states.
	guidePath := filepath.Join(tmp, "guide.js")
	driverPath := filepath.Join(tmp, "guide_driver.js")
	driver := `
const { computeGuideProgress } = require(process.argv[2]);
const cases = {
  empty: { albums: [], totalShareable: 0, authorizedAlbumCount: 0, boundSessionCount: 0, apiKeyConfigured: false },
  albumOnly: { albums: [{ albumId: "alb_a" }], totalShareable: 0, authorizedAlbumCount: 0, boundSessionCount: 0, apiKeyConfigured: false },
  albumPhotoNoAuth: { albums: [{ albumId: "alb_a" }], totalShareable: 1, authorizedAlbumCount: 0, boundSessionCount: 0, apiKeyConfigured: false },
  authOnly: { albums: [{ albumId: "alb_a" }], totalShareable: 1, authorizedAlbumCount: 1, boundSessionCount: 0, apiKeyConfigured: false },
  bindingOnly: { albums: [{ albumId: "alb_a" }], totalShareable: 1, authorizedAlbumCount: 0, boundSessionCount: 1, apiKeyConfigured: false },
  allExceptKey: { albums: [{ albumId: "alb_a" }], totalShareable: 2, authorizedAlbumCount: 1, boundSessionCount: 1, apiKeyConfigured: false },
  allDone: { albums: [{ albumId: "alb_a" }], totalShareable: 2, authorizedAlbumCount: 1, boundSessionCount: 1, apiKeyConfigured: true, apiKeyMasked: "sk-****1234" },
};
const out = {};
for (const [name, input] of Object.entries(cases)) {
  const r = computeGuideProgress(input);
  out[name] = {
    doneCount: r.doneCount, totalCount: r.totalCount, allDone: r.allDone, percent: r.percent, progressText: r.progressText,
    steps: r.steps.map((s) => ({
      key: s.key, step: s.step, done: s.done, optional: s.optional, title: s.title, desc: s.desc,
      status: s.status, action: s.action, secondaryLabel: s.secondaryLabel || "",
    })),
  };
}
console.log(JSON.stringify(out));
`
	if err := os.WriteFile(driverPath, []byte(driver), 0o644); err != nil {
		t.Fatalf("write driver: %v", err)
	}
	out, err := exec.Command(node, driverPath, guidePath).CombinedOutput()
	if err != nil {
		t.Fatalf("guide driver failed: %v\n%s", err, out)
	}
	type guideStepOut struct {
		Key            string `json:"key"`
		Step           int    `json:"step"`
		Done           bool   `json:"done"`
		Optional       bool   `json:"optional"`
		Title          string `json:"title"`
		Desc           string `json:"desc"`
		Status         string `json:"status"`
		Action         string `json:"action"`
		SecondaryLabel string `json:"secondaryLabel"`
	}
	type guideOut struct {
		DoneCount    int            `json:"doneCount"`
		TotalCount   int            `json:"totalCount"`
		AllDone      bool           `json:"allDone"`
		Percent      int            `json:"percent"`
		ProgressText string         `json:"progressText"`
		Steps        []guideStepOut `json:"steps"`
	}
	var states map[string]guideOut
	if err := json.Unmarshal(out, &states); err != nil {
		t.Fatalf("decode guide output: %v\n%s", err, out)
	}
	wantKeys := []string{"album", "shareable", "access", "apiKey"}
	for name, state := range states {
		if state.TotalCount != 4 || len(state.Steps) != 4 {
			t.Fatalf("state %s: total=%d steps=%d, want 4", name, state.TotalCount, len(state.Steps))
		}
		for i, step := range state.Steps {
			if step.Key != wantKeys[i] || step.Step != i+1 || step.Action != []string{"step1", "step2", "step3", "step4"}[i] {
				t.Fatalf("state %s: step[%d] = %+v", name, i, step)
			}
		}
	}
	expect := func(name string, done int, text string, allDone bool) guideOut {
		st, ok := states[name]
		if !ok {
			t.Fatalf("missing state %s", name)
		}
		if st.DoneCount != done || st.ProgressText != text || st.AllDone != allDone {
			t.Fatalf("state %s = done:%d text:%q allDone:%v, want %d %q %v", name, st.DoneCount, st.ProgressText, st.AllDone, done, text, allDone)
		}
		return st
	}
	// Empty state: 0/4, nothing lit.
	st := expect("empty", 0, "0/4", false)
	for _, step := range st.Steps {
		if step.Done {
			t.Fatalf("empty state step %s unexpectedly done", step.Key)
		}
	}
	if st.Percent != 0 {
		t.Fatalf("empty percent = %d", st.Percent)
	}
	if !strings.Contains(st.Steps[1].Desc, "无需 API Key") || st.Steps[1].SecondaryLabel != "去工坊创作" {
		t.Fatalf("step 2 must note manual import needs no API Key and offer studio link: %+v", st.Steps[1])
	}
	if !st.Steps[3].Optional || !strings.Contains(st.Steps[3].Desc, "跳过") {
		t.Fatalf("step 4 must be marked optional: %+v", st.Steps[3])
	}
	// Album created, no photo yet: 1/4.
	st = expect("albumOnly", 1, "1/4", false)
	if !st.Steps[0].Done || st.Steps[1].Done || !strings.Contains(st.Steps[0].Status, "1") {
		t.Fatalf("albumOnly unexpected: %+v", st.Steps)
	}
	// Album + shareable photo, no host authorization/binding: 2/4.
	st = expect("albumPhotoNoAuth", 2, "2/4", false)
	if !st.Steps[1].Done || st.Steps[2].Done || !strings.Contains(st.Steps[2].Status, "尚未开启聊天权限") || st.Steps[1].SecondaryLabel != "" {
		t.Fatalf("albumPhotoNoAuth unexpected: %+v", st.Steps)
	}
	// Step 3 requires BOTH a granted album and a bound session.
	st = expect("authOnly", 2, "2/4", false)
	if st.Steps[2].Done || !strings.Contains(st.Steps[2].Status, "请继续绑定") {
		t.Fatalf("authOnly must not complete step 3: %+v", st.Steps[2])
	}
	st = expect("bindingOnly", 2, "2/4", false)
	if st.Steps[2].Done || !strings.Contains(st.Steps[2].Status, "确认目标相册") {
		t.Fatalf("bindingOnly must not complete step 3: %+v", st.Steps[2])
	}
	// All three required steps done but API key still missing: 3/4, optional step not lit.
	st = expect("allExceptKey", 3, "3/4", false)
	if st.Steps[3].Done || !strings.Contains(st.Steps[3].Status, "可选") {
		t.Fatalf("allExceptKey unexpected step 4: %+v", st.Steps[3])
	}
	// Fully ready: 4/4 highlighted text.
	st = expect("allDone", 4, "已就绪 4/4", true)
	if st.Percent != 100 || !st.Steps[3].Done || !st.Steps[3].Optional || !strings.Contains(st.Steps[3].Status, "sk-****1234") || !strings.Contains(st.Steps[2].Status, "已绑定 1 个会话") {
		t.Fatalf("allDone unexpected: %+v", st)
	}

	// 3. Static DOM contract + real API wiring in the embedded shell.
	html := string(webui.ReadStatic("static/index.html"))
	appJS := string(webui.ReadStatic("static/app.js"))
	css := string(webui.ReadStatic("static/styles.css"))
	htmlIDs := map[string]bool{}
	idCounts := map[string]int{}
	idRe := regexp.MustCompile(`\bid="([^"]+)"`)
	for _, m := range idRe.FindAllStringSubmatch(html, -1) {
		htmlIDs[m[1]] = true
		idCounts[m[1]]++
		if idCounts[m[1]] > 1 {
			t.Fatalf("duplicate DOM id in index.html: %s", m[1])
		}
	}
	requiredIDs := []string{
		"appTop", "primaryNav", "sidebar", "sidebarToggleBtn", "crumbCurrent", "crumbTrail",
		"view-albums", "view-access", "view-studio", "view-settings", "view-system",
		"guideToggleBtn", "guideProgressPill", "onboardingShell", "globalOnboarding", "onboardingStateBadge",
		"onboardingProgressFill", "onboardingProgressLabel", "onboardingCollapseBtn", "onboardingGrid",
		"pendingBannerHost", "tourRestartBtn", "tourClickMask", "tourSpotlight", "tourPopover", "tourStepTag",
		"tourTitle", "tourDesc", "tourTip", "tourPrevBtn", "tourNextBtn", "tourSkipBtn", "tourCloseBtn",
		"createAlbumModal", "importPhotoModal", "confirmSettingsModal", "accessConfirmModal", "accessConfirmBody", "accessConfirmCancelBtn", "accessConfirmOkBtn", "legacyImportModal", "lightboxModal", "toast",
	}
	for _, id := range requiredIDs {
		if !htmlIDs[id] {
			t.Fatalf("index.html missing required DOM id %q", id)
		}
	}
	// Every literal $("id") lookup in app.js must resolve to a static shell id
	// or an id rendered by app.js templates.
	dynIDs := map[string]bool{}
	for _, m := range regexp.MustCompile(`id="([^"$]+)"`).FindAllStringSubmatch(appJS, -1) {
		dynIDs[m[1]] = true
	}
	var refs []string
	seenRef := map[string]bool{}
	for _, m := range regexp.MustCompile(`\$\("([^"]+)"\)`).FindAllStringSubmatch(appJS, -1) {
		if !seenRef[m[1]] {
			seenRef[m[1]] = true
			refs = append(refs, m[1])
		}
	}
	sort.Strings(refs)
	if len(refs) < 60 {
		t.Fatalf("app.js only references %d DOM ids; expected the full console wiring", len(refs))
	}
	for _, ref := range refs {
		if !htmlIDs[ref] && !dynIDs[ref] {
			t.Fatalf("app.js references DOM id %q that is neither in index.html nor rendered by app.js", ref)
		}
	}
	for _, nav := range []string{"albums", "studio", "access", "settings", "system"} {
		if !strings.Contains(html, `data-nav="`+nav+`"`) || !strings.Contains(html, `data-tour="nav-`+nav+`"`) {
			t.Fatalf("index.html missing nav entry or tour anchor for %s", nav)
		}
	}
	if !strings.Contains(html, "data-view=") || strings.Contains(strings.ToLower(html), "<iframe") {
		t.Fatalf("index.html must use tab views without iframes")
	}
	// 5-step spotlight tour: five selectors, Escape + mask exit, prev/next.
	tourStart := strings.Index(appJS, "const TOUR_STEPS")
	if tourStart < 0 {
		t.Fatalf("app.js missing TOUR_STEPS")
	}
	tourEnd := strings.Index(appJS[tourStart:], "];")
	if tourEnd < 0 {
		t.Fatalf("app.js TOUR_STEPS not terminated")
	}
	tourBlock := appJS[tourStart : tourStart+tourEnd]
	if n := strings.Count(tourBlock, "selector:"); n != 5 {
		t.Fatalf("TOUR_STEPS has %d steps, want 5", n)
	}
	for _, sel := range []string{`[data-tour="nav-albums"]`, `#guideToggleBtn`, `[data-tour="nav-access"]`, `[data-tour="nav-studio"]`, `[data-tour="nav-settings"]`} {
		if !strings.Contains(tourBlock, sel) {
			t.Fatalf("TOUR_STEPS missing selector %s", sel)
		}
	}
	for _, token := range []string{`"Escape"`, "tourClickMask", "startTour", "exitTour", "tourNext", "tourPrev", "tourRestartBtn"} {
		if !strings.Contains(appJS, token) {
			t.Fatalf("app.js missing spotlight tour token %q", token)
		}
	}
	// Real Stage 1/2 API wiring + guide state binding in the rewritten app.js.
	for _, token := range []string{
		`"/me"`, "pending/ack", "legacy-album/status", "legacy-album/preview", "legacy-album/apply",
		"authorization/status", "authorization/confirm", "authorization/check",
		"sessions/snapshot", "sessions/bindings", "/settings/api-key",
		"photo-versions", "photos/search", "/media", "/manage/studio-api",
		"X-Tokilife-CSRF", "Idempotency-Key", "If-Match",
		"TokiLifeGuide", "computeGuideProgress", "guideProgressPill", "onboardingGrid", "onboardingStateBadge", "已就绪",
	} {
		if !strings.Contains(appJS, token) {
			t.Fatalf("app.js missing real API / guide wiring token %q", token)
		}
	}
	// Theme switch drives the whole page (all four tabs including the embedded
	// studio canvas) through the shared html[data-theme] + CSS variables.
	if strings.Contains(css, "[data-theme] .studio") {
		t.Fatalf("studio canvas must not keep a separate theme scope")
	}
	if !strings.Contains(html, `data-theme="light"`) {
		t.Fatalf("index.html missing default html[data-theme] attribute")
	}
}
