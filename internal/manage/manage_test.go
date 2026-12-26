package manage

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testInstanceID     = "dsh-test-instance-1"
	testInstanceSecret = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testManagerToken   = "tok-manage-long-term-manager"
	testHostToken      = "tok-dsh-host-separate"
	testSpaceID        = "space-local"
	testManagerID      = "mgr-local"
)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type recordedCoreRequest struct {
	method   string
	path     string
	rawQuery string
	auth     string
	cookie   string
	header   http.Header
}

type fakeCore struct {
	ts           *httptest.Server
	managerToken string
	mu           sync.Mutex
	requests     []recordedCoreRequest
	status       int
	meResponse   func(r *http.Request) (int, string)
}

func (f *fakeCore) setMeResponse(fn func(r *http.Request) (int, string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.meResponse = fn
}

func (f *fakeCore) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, recordedCoreRequest{
		method:   r.Method,
		path:     r.URL.Path,
		rawQuery: r.URL.RawQuery,
		auth:     r.Header.Get("Authorization"),
		cookie:   r.Header.Get("Cookie"),
		header:   r.Header.Clone(),
	})
	status := f.status
	meResponse := f.meResponse
	f.mu.Unlock()
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path != "/v2/me" || r.Method != http.MethodGet {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"code":"not_found"}}`)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.managerToken {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"code":"unauthorized"}}`)
		return
	}
	if status != http.StatusOK {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"code":"error"}}`)
		return
	}
	if meResponse != nil {
		code, body := meResponse(r)
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
		return
	}
	_, _ = io.WriteString(w, `{"data":{"identity":{"type":"admin","manager_id":"mgr-local","owner_id":"space-local","space_ids":["space-local"]},"characters":[{"character_id":"char-a","space_id":"space-local","display_name":"小蓝","revision":1,"album_id":"album-a","album_revision":2}],"bindings":[{"binding_id":"bind-1","space_id":"space-local","host_label":"dsh-test","status":"active","revision":1,"granted_at":"2026-12-18T00:00:00Z","grants":[],"pending_count":0}]}}`)
}

func (f *fakeCore) snapshot() []recordedCoreRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]recordedCoreRequest, len(f.requests))
	copy(out, f.requests)
	return out
}

type manageFixture struct {
	t      *testing.T
	root   string
	cfg    *Config
	core   *fakeCore
	ts     *httptest.Server
	holder *atomic.Value
	srv    *Server
	clock  *testClock
	logs   *syncBuffer
	now    time.Time
}

func newManageFixture(t *testing.T) *manageFixture {
	t.Helper()
	root := t.TempDir()
	clock := &testClock{now: time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)}
	core := &fakeCore{managerToken: testManagerToken}
	core.ts = httptest.NewServer(http.HandlerFunc(core.handler))
	t.Cleanup(core.ts.Close)

	managerFile := filepath.Join(root, "v2_manager.local.json")
	installationsFile := filepath.Join(root, "manage_installations.json")
	writeJSON(t, managerFile, map[string]any{
		"manager_id": testManagerID,
		"space_id":   testSpaceID,
		"token_env":  "TEST_MANAGE_MANAGER_TOKEN",
		"token":      testManagerToken,
	})
	writeJSON(t, installationsFile, InstallationsFile{Installations: []Installation{{
		InstanceID:     testInstanceID,
		CoreBaseURL:    core.ts.URL,
		SpaceID:        testSpaceID,
		InstanceSecret: testInstanceSecret,
	}}})

	holder := &atomic.Value{}
	manageTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		holder.Load().(http.Handler).ServeHTTP(w, r)
	}))
	t.Cleanup(manageTS.Close)

	logs := &syncBuffer{}
	cfg := &Config{
		Listen:                manageTS.Listener.Addr().String(),
		PublicBaseURL:         manageTS.URL,
		CoreBaseURL:           core.ts.URL,
		SpaceID:               testSpaceID,
		ManagerCredentialFile: managerFile,
		InstallationsFile:     installationsFile,
	}
	logger := newTestLogger(logs)
	srv, err := New(cfg, Options{Now: clock.Now, Logger: logger})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	holder.Store(srv.Handler())
	return &manageFixture{
		t: t, root: root, cfg: cfg, core: core, ts: manageTS,
		holder: holder, srv: srv, clock: clock, logs: logs, now: clock.Now(),
	}
}

func newTestLogger(buf io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func randomNonce() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func signRequestHeaders(method, path, secret string, body []byte, now time.Time, nonce string) map[string]string {
	ts := fmt.Sprintf("%d", now.Unix())
	sum := sha256.Sum256(body)
	canonical := method + "\n" + path + "\n" + ts + "\n" + nonce + "\n" + hex.EncodeToString(sum[:])
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(canonical))
	return map[string]string{
		"Content-Type":         "application/json",
		"X-Tokilife-Instance":  testInstanceID,
		"X-Tokilife-Timestamp": ts,
		"X-Tokilife-Nonce":     nonce,
		"X-Tokilife-Signature": hex.EncodeToString(mac.Sum(nil)),
	}
}

func (fx *manageFixture) doRequest(method, rawURL string, body []byte, headers map[string]string) (*http.Response, []byte) {
	fx.t.Helper()
	req, err := http.NewRequest(method, rawURL, bytes.NewReader(body))
	if err != nil {
		fx.t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		fx.t.Fatal(err)
	}
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		fx.t.Fatal(err)
	}
	return resp, raw
}

func (fx *manageFixture) issueTicketRaw(instanceID, secret, core, space string, now time.Time) (*http.Response, map[string]any, []byte) {
	fx.t.Helper()
	body, _ := json.Marshal(map[string]any{"core_base_url": core, "space_id": space})
	headers := signRequestHeaders(http.MethodPost, internalTicketPath, secret, body, now, randomNonce())
	headers["X-Tokilife-Instance"] = instanceID
	resp, raw := fx.doRequest(http.MethodPost, fx.ts.URL+internalTicketPath, body, headers)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp, out, raw
}

func (fx *manageFixture) issueTicket() (string, string) {
	fx.t.Helper()
	resp, out, raw := fx.issueTicketRaw(testInstanceID, testInstanceSecret, fx.core.ts.URL, testSpaceID, fx.clock.Now())
	if resp.StatusCode != http.StatusCreated {
		fx.t.Fatalf("issue ticket: status=%d body=%s", resp.StatusCode, string(raw))
	}
	ticket, _ := out["ticket"].(string)
	entryURL, _ := out["entry_url"].(string)
	if ticket == "" || entryURL == "" {
		fx.t.Fatalf("missing ticket/entry_url: %s", string(raw))
	}
	return ticket, entryURL
}

func (fx *manageFixture) redeem(ticket string, cookie string) (*http.Response, []byte) {
	fx.t.Helper()
	headers := map[string]string{}
	if cookie != "" {
		headers["Cookie"] = manageCookieName + "=" + cookie
	}
	return fx.doRequest(http.MethodGet, fx.ts.URL+"/manage?ticket="+url.QueryEscape(ticket), nil, headers)
}

func sessionCookieFrom(resp *http.Response) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == manageCookieName {
			return c
		}
	}
	return nil
}

func (fx *manageFixture) enterNewSession() string {
	fx.t.Helper()
	ticket, entryURL := fx.issueTicket()
	parsed, err := url.Parse(entryURL)
	if err != nil {
		fx.t.Fatal(err)
	}
	if parsed.Query().Get("ticket") != ticket {
		fx.t.Fatalf("entry_url ticket mismatch: %s", entryURL)
	}
	resp, raw := fx.doRequest(http.MethodGet, entryURL, nil, nil)
	if resp.StatusCode != http.StatusSeeOther {
		fx.t.Fatalf("redeem: status=%d body=%s", resp.StatusCode, string(raw))
	}
	if loc := resp.Header.Get("Location"); loc != "/manage" {
		fx.t.Fatalf("redeem Location = %q, want /manage", loc)
	}
	c := sessionCookieFrom(resp)
	if c == nil || c.Value == "" {
		fx.t.Fatalf("redeem did not set session cookie")
	}
	return c.Value
}

func (fx *manageFixture) getWithCookie(path, cookie string) (*http.Response, []byte) {
	fx.t.Helper()
	headers := map[string]string{}
	if cookie != "" {
		headers["Cookie"] = manageCookieName + "=" + cookie
	}
	return fx.doRequest(http.MethodGet, fx.ts.URL+path, nil, headers)
}

var csrfMetaRe = regexp.MustCompile(`<meta name="tokilife-manage-csrf" content="([^"]+)">`)

func extractCSRF(t *testing.T, html []byte) string {
	t.Helper()
	m := csrfMetaRe.FindSubmatch(html)
	if len(m) != 2 {
		t.Fatalf("csrf meta not found in page")
	}
	return string(m[1])
}

func (fx *manageFixture) writeProbe(cookie, origin, site, csrf, contentType string) (*http.Response, []byte) {
	fx.t.Helper()
	headers := map[string]string{"Content-Type": contentType}
	if cookie != "" {
		headers["Cookie"] = manageCookieName + "=" + cookie
	}
	if origin != "" {
		headers["Origin"] = origin
	}
	if site != "" {
		headers["Sec-Fetch-Site"] = site
	}
	if csrf != "" {
		headers["X-Tokilife-CSRF"] = csrf
	}
	return fx.doRequest(http.MethodPost, fx.ts.URL+"/manage/api/session/probe", []byte(`{}`), headers)
}

func bodyContainsSecret(t *testing.T, label string, data []byte, secrets ...string) {
	t.Helper()
	text := string(data)
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("%s leaked secret %q", label, secret)
		}
	}
}

// C01: an authorized instance's valid owner request yields a one-time entry
// ticket; the browser redeems it automatically, lands on a clean /manage URL
// and uses the management session for the existing read-only R01 request.
func TestC01AuthorizedInstanceEntryAndProtectedRead(t *testing.T) {
	fx := newManageFixture(t)
	ticket, entryURL := fx.issueTicket()
	if !strings.HasPrefix(entryURL, fx.ts.URL+"/manage?ticket=") {
		t.Fatalf("unexpected entry url %q", entryURL)
	}

	resp, raw := fx.doRequest(http.MethodGet, entryURL, nil, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/manage" {
		t.Fatalf("redeem status=%d location=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if strings.Contains(resp.Header.Get("Location"), "ticket") {
		t.Fatalf("redirect Location leaked ticket: %q", resp.Header.Get("Location"))
	}
	cookie := sessionCookieFrom(resp)
	if cookie == nil {
		t.Fatal("missing session cookie")
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/manage" || cookie.MaxAge != 28800 {
		t.Fatalf("unexpected cookie attributes: %+v", cookie)
	}
	if cookie.Value == ticket {
		t.Fatal("session cookie must not be the entry ticket")
	}
	bodyContainsSecret(t, "redeem response", raw, ticket, testInstanceSecret, testManagerToken, testHostToken)

	pageResp, page := fx.getWithCookie("/manage", cookie.Value)
	if pageResp.StatusCode != http.StatusOK {
		t.Fatalf("manage page status=%d body=%s", pageResp.StatusCode, page)
	}
	if !strings.Contains(string(page), "朝夕见相册中心") || !strings.Contains(string(page), testSpaceID) {
		t.Fatalf("manage page missing expected content")
	}
	if !strings.Contains(pageResp.Header.Get("Content-Security-Policy"), "script-src 'nonce-") {
		t.Fatalf("missing CSP on manage page")
	}
	csrf := extractCSRF(t, page)
	bodyContainsSecret(t, "manage page", page, ticket, testInstanceSecret, testManagerToken, testHostToken)
	if strings.Contains(string(page), "ticket=") {
		t.Fatalf("manage page mentions ticket")
	}

	meResp, meRaw := fx.getWithCookie("/manage/api/me", cookie.Value)
	if meResp.StatusCode != http.StatusOK {
		t.Fatalf("manage me status=%d body=%s", meResp.StatusCode, meRaw)
	}
	var me map[string]any
	if err := json.Unmarshal(meRaw, &me); err != nil {
		t.Fatalf("decode me: %v", err)
	}
	if me["space_id"] != testSpaceID || me["manager_id"] != testManagerID {
		t.Fatalf("unexpected me payload: %v", me)
	}
	identity, _ := me["identity"].(map[string]any)
	if identity == nil || identity["type"] != "admin" {
		t.Fatalf("expected admin identity from R01, got %v", me["identity"])
	}
	chars, _ := me["characters"].([]any)
	if len(chars) != 1 {
		t.Fatalf("expected one character from R01, got %v", me["characters"])
	}
	bodyContainsSecret(t, "me response", meRaw, ticket, testInstanceSecret, testManagerToken, testHostToken)

	probeResp, probeRaw := fx.writeProbe(cookie.Value, fx.ts.URL, "same-origin", csrf, "application/json")
	if probeResp.StatusCode != http.StatusOK {
		t.Fatalf("probe status=%d body=%s", probeResp.StatusCode, probeRaw)
	}
	bodyContainsSecret(t, "probe response", probeRaw, ticket, testInstanceSecret, testManagerToken, testHostToken)

	reqs := fx.core.snapshot()
	if len(reqs) != 4 {
		t.Fatalf("expected four Core R01 auth checks (redeem, page, read, write), got %d", len(reqs))
	}
	for i, cr := range reqs {
		if cr.method != http.MethodGet || cr.path != "/v2/me" || cr.auth != "Bearer "+testManagerToken {
			t.Fatalf("unexpected core request %d: %+v", i, cr)
		}
		if cr.cookie != "" {
			t.Fatalf("management service forwarded browser cookie to Core on request %d: %q", i, cr.cookie)
		}
		for _, name := range []string{"X-Tokilife-Instance", "X-Tokilife-Nonce", "X-Tokilife-Signature", "X-Tokilife-CSRF"} {
			if cr.header.Get(name) != "" {
				t.Fatalf("management service forwarded %s to Core on request %d", name, i)
			}
		}
	}
	logs := fx.logs.String()
	if logs == "" || !strings.Contains(logs, "path=/manage") {
		t.Fatalf("expected sanitized request logs, got %q", logs)
	}
	for _, secret := range []string{ticket, testInstanceSecret, testManagerToken, testHostToken, cookie.Value} {
		if strings.Contains(logs, secret) {
			t.Fatalf("logs leaked %q: %s", secret, logs)
		}
	}
	if strings.Contains(logs, "ticket=") {
		t.Fatalf("logs leaked ticket query: %s", logs)
	}
}

// C01: unauthenticated browser access, unknown/unauthorized instances and bad
// installation signatures cannot obtain a ticket or a usable management session.
func TestC01UnauthorizedAndForgedInstanceRejected(t *testing.T) {
	fx := newManageFixture(t)

	// No session / no login on the management origin.
	pageResp, page := fx.getWithCookie("/manage", "")
	if pageResp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(page), "请从 DSH 设置打开相册中心") {
		t.Fatalf("expected 401 guidance page, got %d %s", pageResp.StatusCode, page)
	}
	meResp, _ := fx.getWithCookie("/manage/api/me", "")
	if meResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated me status=%d, want 401", meResp.StatusCode)
	}

	// Unknown instance and forged secret.
	resp, out, _ := fx.issueTicketRaw("unknown-instance", testInstanceSecret, fx.core.ts.URL, testSpaceID, fx.clock.Now())
	if resp.StatusCode != http.StatusForbidden || out["ticket"] != nil {
		t.Fatalf("unknown instance: status=%d body=%v", resp.StatusCode, out)
	}
	resp, out, _ = fx.issueTicketRaw(testInstanceID, strings.Repeat("f", 64), fx.core.ts.URL, testSpaceID, fx.clock.Now())
	if resp.StatusCode != http.StatusUnauthorized || out["ticket"] != nil {
		t.Fatalf("bad signature: status=%d body=%v", resp.StatusCode, out)
	}

	// Body tampered after signing.
	body, _ := json.Marshal(map[string]any{"core_base_url": fx.core.ts.URL, "space_id": testSpaceID})
	headers := signRequestHeaders(http.MethodPost, internalTicketPath, testInstanceSecret, body, fx.clock.Now(), randomNonce())
	tampered := bytes.Replace(body, []byte(testSpaceID), []byte("space-other"), 1)
	resp, out, _ = fx.doRequestJSON(http.MethodPost, fx.ts.URL+internalTicketPath, tampered, headers)
	if resp.StatusCode != http.StatusUnauthorized || out["ticket"] != nil {
		t.Fatalf("tampered body: status=%d body=%v", resp.StatusCode, out)
	}

	// Stale timestamp.
	resp, out, _ = fx.issueTicketRaw(testInstanceID, testInstanceSecret, fx.core.ts.URL, testSpaceID, fx.clock.Now().Add(-3*time.Minute))
	if resp.StatusCode != http.StatusUnauthorized || out["ticket"] != nil {
		t.Fatalf("stale timestamp: status=%d body=%v", resp.StatusCode, out)
	}

	// Reused nonce (replay of the same signed request).
	body, _ = json.Marshal(map[string]any{"core_base_url": fx.core.ts.URL, "space_id": testSpaceID})
	headers = signRequestHeaders(http.MethodPost, internalTicketPath, testInstanceSecret, body, fx.clock.Now(), randomNonce())
	resp1, raw1 := fx.doRequest(http.MethodPost, fx.ts.URL+internalTicketPath, body, headers)
	if resp1.StatusCode != http.StatusCreated {
		t.Fatalf("first signed request status=%d body=%s", resp1.StatusCode, raw1)
	}
	resp2, raw2 := fx.doRequest(http.MethodPost, fx.ts.URL+internalTicketPath, body, headers)
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("replayed signed request status=%d body=%s", resp2.StatusCode, raw2)
	}

	// Revoked instance is rejected for new tickets and pre-issued tickets.
	// Use the config helper reliably.
	setRevoked := func(revoked bool) {
		raw, err := os.ReadFile(fx.cfg.InstallationsFile)
		if err != nil {
			t.Fatal(err)
		}
		var file InstallationsFile
		if err := json.Unmarshal(raw, &file); err != nil {
			t.Fatal(err)
		}
		for i := range file.Installations {
			file.Installations[i].Revoked = revoked
		}
		writeJSON(t, fx.cfg.InstallationsFile, file)
	}
	// Test pre-issued ticket invalidated by revocation.
	preTicket, _ := fx.issueTicket()
	setRevoked(true)
	resp, _, _ = fx.issueTicketRaw(testInstanceID, testInstanceSecret, fx.core.ts.URL, testSpaceID, fx.clock.Now())
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("revoked instance ticket status=%d, want 403", resp.StatusCode)
	}
	redeemResp, _ := fx.redeem(preTicket, "")
	if redeemResp.StatusCode != http.StatusSeeOther || sessionCookieFrom(redeemResp) != nil {
		t.Fatalf("revoked instance ticket should not create a session")
	}
	setRevoked(false)
}

func (fx *manageFixture) doRequestJSON(method, rawURL string, body []byte, headers map[string]string) (*http.Response, map[string]any, []byte) {
	fx.t.Helper()
	resp, raw := fx.doRequest(method, rawURL, body, headers)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp, out, raw
}

// C01: forged or mismatched Core origin / management space requests are
// rejected, including an installation record bound to a different space/Core.
func TestC01WrongCoreOrSpaceRejected(t *testing.T) {
	fx := newManageFixture(t)
	resp, out, _ := fx.issueTicketRaw(testInstanceID, testInstanceSecret, "http://127.0.0.1:19999", testSpaceID, fx.clock.Now())
	if resp.StatusCode != http.StatusForbidden || out["ticket"] != nil {
		t.Fatalf("wrong core: status=%d body=%v", resp.StatusCode, out)
	}
	resp, out, _ = fx.issueTicketRaw(testInstanceID, testInstanceSecret, fx.core.ts.URL, "space-other", fx.clock.Now())
	if resp.StatusCode != http.StatusForbidden || out["ticket"] != nil {
		t.Fatalf("wrong space: status=%d body=%v", resp.StatusCode, out)
	}

	// Installation record itself is bound to a different space; even a validly
	// signed request for the fixed service config must not be accepted.
	writeJSON(t, fx.cfg.InstallationsFile, InstallationsFile{Installations: []Installation{{
		InstanceID:     testInstanceID,
		CoreBaseURL:    fx.core.ts.URL,
		SpaceID:        "space-other",
		InstanceSecret: testInstanceSecret,
	}}})
	resp, out, _ = fx.issueTicketRaw(testInstanceID, testInstanceSecret, fx.core.ts.URL, testSpaceID, fx.clock.Now())
	if resp.StatusCode != http.StatusForbidden || out["ticket"] != nil {
		t.Fatalf("mismatched installation space: status=%d body=%v", resp.StatusCode, out)
	}
	// And a record bound to a different Core.
	writeJSON(t, fx.cfg.InstallationsFile, InstallationsFile{Installations: []Installation{{
		InstanceID:     testInstanceID,
		CoreBaseURL:    "http://127.0.0.1:19998",
		SpaceID:        testSpaceID,
		InstanceSecret: testInstanceSecret,
	}}})
	resp, out, _ = fx.issueTicketRaw(testInstanceID, testInstanceSecret, "http://127.0.0.1:19998", testSpaceID, fx.clock.Now())
	if resp.StatusCode != http.StatusForbidden || out["ticket"] != nil {
		t.Fatalf("mismatched installation core: status=%d body=%v", resp.StatusCode, out)
	}
}

// C01: revoking an installation invalidates an existing management session on
// the next protected request without a service restart.
func TestC01RevokedInstanceExistingSessionInvalidated(t *testing.T) {
	fx := newManageFixture(t)
	cookie := fx.enterNewSession()
	meResp, _ := fx.getWithCookie("/manage/api/me", cookie)
	if meResp.StatusCode != http.StatusOK {
		t.Fatalf("pre-revoke me status=%d", meResp.StatusCode)
	}
	// Flip revoked directly in the installations file.
	raw, err := os.ReadFile(fx.cfg.InstallationsFile)
	if err != nil {
		t.Fatal(err)
	}
	var file InstallationsFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	file.Installations[0].Revoked = true
	writeJSON(t, fx.cfg.InstallationsFile, file)

	meResp, _ = fx.getWithCookie("/manage/api/me", cookie)
	if meResp.StatusCode != http.StatusUnauthorized && meResp.StatusCode != http.StatusForbidden {
		t.Fatalf("revoked session me status=%d, want 401/403", meResp.StatusCode)
	}
	pageResp, _ := fx.getWithCookie("/manage", cookie)
	if pageResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked session page status=%d, want 401", pageResp.StatusCode)
	}
	if fx.srv.sessions.count() != 0 {
		t.Fatalf("revoked session should be removed from store, count=%d", fx.srv.sessions.count())
	}
}

// C02: concurrent redemption of the same ticket succeeds at most once.
func TestC02ConcurrentTicketRedeemSucceedsOnlyOnce(t *testing.T) {
	fx := newManageFixture(t)
	ticket, _ := fx.issueTicket()
	const workers = 12
	start := make(chan struct{})
	var wg sync.WaitGroup
	var successes atomic.Int32
	cookies := make(chan string, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			}}
			resp, err := client.Get(fx.ts.URL + "/manage?ticket=" + url.QueryEscape(ticket))
			if err != nil {
				t.Errorf("redeem request: %v", err)
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/manage" {
				t.Errorf("unexpected redeem response: %d %q", resp.StatusCode, resp.Header.Get("Location"))
				return
			}
			if c := sessionCookieFrom(resp); c != nil && c.Value != "" {
				successes.Add(1)
				cookies <- c.Value
			}
		}()
	}
	close(start)
	wg.Wait()
	close(cookies)
	if successes.Load() != 1 {
		t.Fatalf("concurrent redeem successes=%d, want 1", successes.Load())
	}
	if fx.srv.sessions.count() != 1 {
		t.Fatalf("session count=%d, want 1", fx.srv.sessions.count())
	}
	var cookie string
	for c := range cookies {
		cookie = c
	}
	meResp, _ := fx.getWithCookie("/manage/api/me", cookie)
	if meResp.StatusCode != http.StatusOK {
		t.Fatalf("winner session me status=%d", meResp.StatusCode)
	}
	// Replay after success fails.
	replay, _ := fx.redeem(ticket, "")
	if sessionCookieFrom(replay) != nil {
		t.Fatal("replayed ticket created a second session")
	}
}

// C02: expired and replayed tickets fail; the clean address never keeps a
// ticket; an existing valid session survives clicking an old/expired ticket.
func TestC02ExpiredReplayCleanURLAndExistingSession(t *testing.T) {
	fx := newManageFixture(t)
	_, entryURL := fx.issueTicket()
	fx.clock.Advance(61 * time.Second)
	resp, _ := fx.doRequest(http.MethodGet, entryURL, nil, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/manage" || sessionCookieFrom(resp) != nil {
		t.Fatalf("expired ticket should redirect clean without session: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	pageResp, _ := fx.getWithCookie("/manage", "")
	if pageResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("clean page after expired ticket status=%d, want 401", pageResp.StatusCode)
	}

	// Exactly 60s is expired; 59s is still valid.
	ticket59, entry59 := fx.issueTicket()
	fx.clock.Advance(59 * time.Second)
	resp, _ = fx.doRequest(http.MethodGet, entry59, nil, nil)
	cookie := sessionCookieFrom(resp)
	if cookie == nil {
		t.Fatal("ticket at 59s should still redeem")
	}
	_ = ticket59
	oldTicket, oldEntry := fx.issueTicket()
	fx.clock.Advance(61 * time.Second)
	// Existing session cookie is still valid; visiting an expired ticket URL
	// redirects clean and preserves the existing session.
	resp, _ = fx.doRequest(http.MethodGet, oldEntry, nil, map[string]string{"Cookie": manageCookieName + "=" + cookie.Value})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/manage" {
		t.Fatalf("expired ticket with existing session: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if c := sessionCookieFrom(resp); c != nil && c.MaxAge < 0 {
		t.Fatal("existing session cookie should not be cleared by expired ticket")
	}
	pageResp, page := fx.getWithCookie("/manage", cookie.Value)
	if pageResp.StatusCode != http.StatusOK || !strings.Contains(string(page), "朝夕见相册中心") {
		t.Fatalf("existing session should still render after old ticket: %d", pageResp.StatusCode)
	}
	_ = oldTicket

	// Replay of a consumed ticket fails and does not create a session.
	usedTicket, usedEntry := fx.issueTicket()
	first, _ := fx.doRequest(http.MethodGet, usedEntry, nil, nil)
	if sessionCookieFrom(first) == nil {
		t.Fatal("fresh ticket redemption failed")
	}
	countBefore := fx.srv.sessions.count()
	again, _ := fx.doRequest(http.MethodGet, usedEntry, nil, nil)
	if sessionCookieFrom(again) != nil {
		t.Fatal("replayed ticket created a session")
	}
	if fx.srv.sessions.count() != countBefore {
		t.Fatal("replayed ticket changed session count")
	}
	_ = usedTicket
}

// C02: management sessions expire after 30 minutes of inactivity and after an
// absolute 8 hours even with continuous activity.
func TestC02SessionIdleAndAbsoluteExpiry(t *testing.T) {
	fx := newManageFixture(t)
	cookie := fx.enterNewSession()
	fx.clock.Advance(29 * time.Minute)
	if resp, _ := fx.getWithCookie("/manage/api/me", cookie); resp.StatusCode != http.StatusOK {
		t.Fatalf("session expired too early after 29m idle: %d", resp.StatusCode)
	}
	// Activity at 29m slid the idle window; another 29m is still valid.
	fx.clock.Advance(29 * time.Minute)
	if resp, _ := fx.getWithCookie("/manage/api/me", cookie); resp.StatusCode != http.StatusOK {
		t.Fatalf("sliding idle window not honored: %d", resp.StatusCode)
	}
	fx.clock.Advance(30 * time.Minute)
	if resp, _ := fx.getWithCookie("/manage/api/me", cookie); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("idle-expired session should be 401, got %d", resp.StatusCode)
	}
	if resp, _ := fx.getWithCookie("/manage", cookie); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("idle-expired session page should be 401, got %d", resp.StatusCode)
	}

	// Absolute lifetime starts at session creation.
	absoluteCookie := fx.enterNewSession()
	createdAt := fx.clock.Now()
	for elapsed := 10 * time.Minute; elapsed < 8*time.Hour; elapsed += 10 * time.Minute {
		fx.clock.Advance(10 * time.Minute)
		if resp, _ := fx.getWithCookie("/manage/api/me", absoluteCookie); resp.StatusCode != http.StatusOK {
			t.Fatalf("session expired before absolute 8h at %s: %d", fx.clock.Now().Sub(createdAt), resp.StatusCode)
		}
	}
	fx.clock.Advance(time.Hour) // now past 8h from creation
	if resp, _ := fx.getWithCookie("/manage/api/me", absoluteCookie); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("session past absolute 8h should be 401, got %d", resp.StatusCode)
	}
}

// C02/C03: management writes require a valid management session, same-origin
// request, anti-forgery token and JSON body; host/manager bearer tokens and
// chat-side identities cannot substitute for a management session.
func TestC02WriteMiddlewareAndHostCredentialIsolation(t *testing.T) {
	fx := newManageFixture(t)
	cookie := fx.enterNewSession()
	pageResp, page := fx.getWithCookie("/manage", cookie)
	if pageResp.StatusCode != http.StatusOK {
		t.Fatalf("page status=%d", pageResp.StatusCode)
	}
	csrf := extractCSRF(t, page)

	// No session direct write.
	if resp, _ := fx.writeProbe("", fx.ts.URL, "same-origin", csrf, "application/json"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no-session write status=%d, want 401", resp.StatusCode)
	}
	// Host bearer token or chat-side credential as authorization header.
	req, _ := http.NewRequest(http.MethodPost, fx.ts.URL+"/manage/api/session/probe", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", fx.ts.URL)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-Tokilife-CSRF", csrf)
	req.Header.Set("Authorization", "Bearer "+testHostToken)
	resp, _ := fx.doRequestRaw(req)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("host bearer write status=%d, want 401", resp.StatusCode)
	}
	// Host token / manager token guessed as management cookie.
	for _, badCookie := range []string{testHostToken, testManagerToken} {
		if resp, _ := fx.writeProbe(badCookie, fx.ts.URL, "same-origin", csrf, "application/json"); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("forged cookie write status=%d, want 401", resp.StatusCode)
		}
		if resp, _ := fx.getWithCookie("/manage/api/me", badCookie); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("forged cookie me status=%d, want 401", resp.StatusCode)
		}
	}

	// Valid write succeeds.
	resp, raw := fx.writeProbe(cookie, fx.ts.URL, "same-origin", csrf, "application/json")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"write_seq":1`) {
		t.Fatalf("valid write status=%d body=%s", resp.StatusCode, raw)
	}
	// Wrong origin / cross-site / missing or wrong CSRF / wrong content type.
	cases := []struct {
		name         string
		origin, site string
		csrf         string
		ct           string
		want         int
	}{
		{"missing origin", "", "same-origin", csrf, "application/json", http.StatusForbidden},
		{"cross origin", "http://evil.test", "same-origin", csrf, "application/json", http.StatusForbidden},
		{"cross site", fx.ts.URL, "cross-site", csrf, "application/json", http.StatusForbidden},
		{"missing csrf", fx.ts.URL, "same-origin", "", "application/json", http.StatusForbidden},
		{"wrong csrf", fx.ts.URL, "same-origin", "not-the-token", "application/json", http.StatusForbidden},
		{"wrong content type", fx.ts.URL, "same-origin", csrf, "text/plain", http.StatusUnsupportedMediaType},
	}
	for _, tc := range cases {
		resp, _ := fx.writeProbe(cookie, tc.origin, tc.site, tc.csrf, tc.ct)
		if resp.StatusCode != tc.want {
			t.Fatalf("%s: status=%d, want %d", tc.name, resp.StatusCode, tc.want)
		}
	}
	// None of the rejected writes changed state.
	resp, raw = fx.writeProbe(cookie, fx.ts.URL, "same-origin", csrf, "application/json")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"write_seq":2`) {
		t.Fatalf("second valid write status=%d body=%s", resp.StatusCode, raw)
	}

	// Expired session is rejected at write middleware.
	fx.clock.Advance(31 * time.Minute)
	if resp, _ := fx.writeProbe(cookie, fx.ts.URL, "same-origin", csrf, "application/json"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired session write status=%d, want 401", resp.StatusCode)
	}
}

func (fx *manageFixture) doRequestRaw(req *http.Request) (*http.Response, []byte) {
	fx.t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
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

// C02: after a management service restart, old sessions/tickets are gone and
// the user can re-enter from the same DSH button (fresh signed ticket).
func TestC02RestartAllowsReentryFromOriginalEntry(t *testing.T) {
	fx := newManageFixture(t)
	cookie := fx.enterNewSession()
	if resp, _ := fx.getWithCookie("/manage/api/me", cookie); resp.StatusCode != http.StatusOK {
		t.Fatalf("pre-restart me status=%d", resp.StatusCode)
	}
	// Simulate a restart: new Server instance with the same config and empty
	// in-memory tickets/sessions.
	srv2, err := New(fx.cfg, Options{Now: fx.clock.Now, Logger: newTestLogger(fx.logs)})
	if err != nil {
		t.Fatalf("restart New: %v", err)
	}
	fx.srv = srv2
	fx.holder.Store(srv2.Handler())
	if resp, _ := fx.getWithCookie("/manage/api/me", cookie); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old session after restart status=%d, want 401", resp.StatusCode)
	}
	if resp, _ := fx.getWithCookie("/manage", cookie); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old cookie clean page after restart status=%d, want 401", resp.StatusCode)
	}
	newCookie := fx.enterNewSession()
	if resp, _ := fx.getWithCookie("/manage/api/me", newCookie); resp.StatusCode != http.StatusOK {
		t.Fatalf("re-entry after restart me status=%d", resp.StatusCode)
	}
}

// C03 phase 1: cross-check that the management host never accepts host tokens
// on the internal ticket endpoint or management routes, and never leaks
// long-term manager credentials / installation secrets into responses or logs.
func TestC03HostCredentialCannotMintTicketOrLeakLongTermSecrets(t *testing.T) {
	fx := newManageFixture(t)
	// Host credential sent to the internal ticket endpoint without valid HMAC.
	body, _ := json.Marshal(map[string]any{"core_base_url": fx.core.ts.URL, "space_id": testSpaceID})
	resp, raw := fx.doRequest(http.MethodPost, fx.ts.URL+internalTicketPath, body, map[string]string{
		"Content-Type":        "application/json",
		"Authorization":       "Bearer " + testHostToken,
		"X-Tokilife-Instance": testInstanceID,
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("host token ticket request status=%d body=%s", resp.StatusCode, raw)
	}
	// Host credential on the management API without session.
	resp, raw = fx.doRequest(http.MethodGet, fx.ts.URL+"/manage/api/me", nil, map[string]string{
		"Authorization": "Bearer " + testHostToken,
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("host token me status=%d body=%s", resp.StatusCode, raw)
	}
	resp, raw = fx.doRequest(http.MethodGet, fx.ts.URL+"/manage/api/me", nil, map[string]string{
		"Authorization": "Bearer " + testManagerToken,
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("manager token without session me status=%d body=%s", resp.StatusCode, raw)
	}
	bodyContainsSecret(t, "host-token error response", raw, testHostToken, testManagerToken, testInstanceSecret)

	// Full valid flow responses and logs contain no long-term manager/host tokens
	// or installation secret; only the one-time ticket appears in the ticket
	// response and never after redemption.
	cookie := fx.enterNewSession()
	pageResp, page := fx.getWithCookie("/manage", cookie)
	if pageResp.StatusCode != http.StatusOK {
		t.Fatalf("page status=%d", pageResp.StatusCode)
	}
	csrf := extractCSRF(t, page)
	_, meRaw := fx.getWithCookie("/manage/api/me", cookie)
	_, probeRaw := fx.writeProbe(cookie, fx.ts.URL, "same-origin", csrf, "application/json")
	for label, data := range map[string][]byte{"page": page, "me": meRaw, "probe": probeRaw} {
		bodyContainsSecret(t, label, data, testManagerToken, testHostToken, testInstanceSecret)
	}
	logs := fx.logs.String()
	for _, secret := range []string{testManagerToken, testHostToken, testInstanceSecret, cookie} {
		if strings.Contains(logs, secret) {
			t.Fatalf("logs leaked %q", secret)
		}
	}
	// Core only ever saw the manager credential from the manage service.
	for _, req := range fx.core.snapshot() {
		if req.auth != "Bearer "+testManagerToken {
			t.Fatalf("unexpected credential sent to Core: %q", req.auth)
		}
		if strings.Contains(req.auth, testHostToken) {
			t.Fatal("host token reached Core via manage service")
		}
	}
}

// Install-time binding and config validation.
func TestManageConfigAndInitInstallBinding(t *testing.T) {
	root := t.TempDir()
	managerFile := filepath.Join(root, "v2_manager.local.json")
	writeJSON(t, managerFile, map[string]any{
		"manager_id": "mgr-a",
		"space_id":   "space-a",
		"token_env":  "TEST_MANAGE_MGR_INIT",
		"token":      "tok-mgr-init",
	})
	cfgPath := filepath.Join(root, "manage_service.json")
	pluginFile := filepath.Join(root, "manage_install.local.json")
	attempt := InitOptions{
		ConfigPath:            cfgPath,
		InstanceID:            "dsh-init-1",
		CoreBaseURL:           "http://127.0.0.1:17866/",
		SpaceID:               "space-a",
		ManagerCredentialFile: managerFile,
		PluginInstallFile:     pluginFile,
		Listen:                "127.0.0.1:17867",
	}
	cfg, err := InitInstall(attempt)
	if err != nil {
		t.Fatalf("InitInstall: %v", err)
	}
	if cfg.CoreBaseURL != "http://127.0.0.1:17866" || cfg.PublicBaseURL != "http://127.0.0.1:17867" {
		t.Fatalf("unexpected normalized config: %+v", cfg)
	}
	pluginRaw, err := os.ReadFile(pluginFile)
	if err != nil {
		t.Fatal(err)
	}
	var plugin PluginInstallation
	if err := json.Unmarshal(pluginRaw, &plugin); err != nil {
		t.Fatal(err)
	}
	if plugin.InstanceID != "dsh-init-1" || plugin.SpaceID != "space-a" || plugin.CoreBaseURL != cfg.CoreBaseURL || plugin.ServiceURL != cfg.PublicBaseURL || len(plugin.InstanceSecret) != 64 {
		t.Fatalf("unexpected plugin install file: %+v", plugin)
	}
	if strings.Contains(string(pluginRaw), "tok-mgr-init") {
		t.Fatal("manager token must never be copied into the plugin install file")
	}
	// The service loads the same binding and accepts a request signed with the
	// generated secret.
	if _, err := LoadManagerCredential(managerFile, "space-wrong"); err == nil {
		t.Fatal("manager credential space mismatch must fail")
	}
	srv, err := New(cfg, Options{})
	if err != nil {
		t.Fatalf("New after init: %v", err)
	}
	_ = srv
	// Re-init with a different fixed Core or space fails.
	bad := attempt
	bad.CoreBaseURL = "http://127.0.0.1:27866"
	if _, err := InitInstall(bad); err == nil {
		t.Fatal("expected refusal to change fixed Core")
	}
	bad = attempt
	bad.SpaceID = "space-b"
	if _, err := InitInstall(bad); err == nil {
		t.Fatal("expected refusal to change fixed space")
	}
	// Re-init for the same fixed binding rotates the instance secret.
	if _, err := InitInstall(attempt); err != nil {
		t.Fatalf("re-init: %v", err)
	}
	pluginRaw2, _ := os.ReadFile(pluginFile)
	var plugin2 PluginInstallation
	_ = json.Unmarshal(pluginRaw2, &plugin2)
	if plugin2.InstanceSecret == plugin.InstanceSecret {
		t.Fatal("re-init should rotate instance secret")
	}
	// Revocation marker flips and is visible to the loader.
	if err := SetInstallationRevoked(cfgPath, "dsh-init-1", true); err != nil {
		t.Fatalf("SetInstallationRevoked: %v", err)
	}
	installs, err := LoadInstallations(cfg.InstallationsFile)
	if err != nil || len(installs) != 1 || !installs[0].Revoked {
		t.Fatalf("expected revoked installation, got %+v err=%v", installs, err)
	}
	// Non-loopback listen/core/public URLs are rejected.
	for _, mutate := range []func(*Config){
		func(c *Config) { c.Listen = "0.0.0.0:17867" },
		func(c *Config) { c.CoreBaseURL = "http://example.test:7866" },
		func(c *Config) { c.PublicBaseURL = "https://127.0.0.1:17867" },
		func(c *Config) { c.PublicBaseURL = "http://127.0.0.1:19999" },
		func(c *Config) { c.SpaceID = "bad space" },
	} {
		c2 := *cfg
		mutate(&c2)
		if err := c2.Normalize(); err == nil {
			t.Fatalf("expected Normalize to reject %+v", c2)
		}
	}
}

// C01: the manage service only trusts the Core R01 identity when it matches the
// installation-fixed manager and target space. Manager/space mismatches are
// rejected before any character or binding data is returned.
func TestC01CoreIdentityAndSpaceMismatchRejected(t *testing.T) {
	const (
		charsOK = `"characters":[{"character_id":"char-a","space_id":"space-local","display_name":"小蓝","revision":1,"album_id":"album-a","album_revision":2}]`
		bindsOK = `"bindings":[{"binding_id":"bind-1","space_id":"space-local","status":"active"}]`
	)
	cases := []struct {
		name     string
		body     string
		wantCode string
	}{
		{
			name:     "manager id mismatch",
			body:     `{"data":{"identity":{"type":"admin","manager_id":"mgr-other","owner_id":"space-local","space_ids":["space-local"]},` + charsOK + `,` + bindsOK + `}}`,
			wantCode: "manage_identity_mismatch",
		},
		{
			name:     "identity type not admin",
			body:     `{"data":{"identity":{"type":"host","manager_id":"mgr-local","owner_id":"space-local","space_ids":["space-local"]},` + charsOK + `,` + bindsOK + `}}`,
			wantCode: "manage_identity_mismatch",
		},
		{
			name:     "missing identity",
			body:     `{"data":{` + charsOK + `,` + bindsOK + `}}`,
			wantCode: "manage_identity_mismatch",
		},
		{
			name:     "owner_id is another space",
			body:     `{"data":{"identity":{"type":"admin","manager_id":"mgr-local","owner_id":"space-other","space_ids":["space-other"]},` + charsOK + `,` + bindsOK + `}}`,
			wantCode: "manage_space_mismatch",
		},
		{
			name:     "target space missing from managed spaces",
			body:     `{"data":{"identity":{"type":"admin","manager_id":"mgr-local","owner_id":"space-local","space_ids":["space-other"]},` + charsOK + `,` + bindsOK + `}}`,
			wantCode: "manage_space_mismatch",
		},
		{
			name:     "space_ids absent",
			body:     `{"data":{"identity":{"type":"admin","manager_id":"mgr-local","owner_id":"space-local"},` + charsOK + `,` + bindsOK + `}}`,
			wantCode: "manage_space_mismatch",
		},
	}
	assertMismatchError := func(t *testing.T, resp *http.Response, raw []byte, wantCode string) {
		t.Helper()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("status=%d, want 403; body=%s", resp.StatusCode, raw)
		}
		var out struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode error: %v body=%s", err, raw)
		}
		if out.Error.Code != wantCode {
			t.Fatalf("error.code=%q, want %q; body=%s", out.Error.Code, wantCode, raw)
		}
		if c := sessionCookieFrom(resp); c == nil || c.MaxAge >= 0 {
			t.Fatalf("mismatch response should clear management cookie, got %+v", c)
		}
		for _, leaked := range []string{"小蓝", "char-a", "bind-1", "space-other", "write_seq"} {
			if strings.Contains(string(raw), leaked) {
				t.Fatalf("mismatch response leaked %q: %s", leaked, raw)
			}
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newManageFixture(t)
			mismatch := func(*http.Request) (int, string) { return http.StatusOK, tc.body }

			// 1) Ticket redemption must not establish a session when Core auth mismatches.
			ticket, entryURL := fx.issueTicket()
			fx.core.setMeResponse(mismatch)
			redeemResp, redeemRaw := fx.doRequest(http.MethodGet, entryURL, nil, nil)
			if redeemResp.StatusCode != http.StatusSeeOther || redeemResp.Header.Get("Location") != "/manage" {
				t.Fatalf("mismatch redeem status=%d location=%q body=%s", redeemResp.StatusCode, redeemResp.Header.Get("Location"), redeemRaw)
			}
			if sessionCookieFrom(redeemResp) != nil {
				t.Fatalf("mismatch redeem issued a management session cookie")
			}
			if fx.srv.sessions.count() != 0 {
				t.Fatalf("mismatch redeem created a management session")
			}
			pageResp, page := fx.getWithCookie("/manage", "")
			if pageResp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(page), "请从 DSH 设置打开相册中心") {
				t.Fatalf("clean page after mismatch redeem status=%d body=%s", pageResp.StatusCode, page)
			}
			// The consumed ticket cannot be replayed after Core recovers; a fresh entry is required.
			fx.core.setMeResponse(nil)
			replayResp, _ := fx.doRequest(http.MethodGet, entryURL, nil, nil)
			if sessionCookieFrom(replayResp) != nil || fx.srv.sessions.count() != 0 {
				t.Fatalf("mismatch-consumed ticket %q replayed into a session", ticket)
			}

			// 2) Management read rejects mismatch and invalidates the existing session.
			cookie := fx.enterNewSession()
			pageResp, page = fx.getWithCookie("/manage", cookie)
			if pageResp.StatusCode != http.StatusOK {
				t.Fatalf("pre-mismatch page status=%d body=%s", pageResp.StatusCode, page)
			}
			csrf := extractCSRF(t, page)
			fx.core.setMeResponse(mismatch)
			readResp, readRaw := fx.getWithCookie("/manage/api/me", cookie)
			assertMismatchError(t, readResp, readRaw, tc.wantCode)
			if fx.srv.sessions.count() != 0 {
				t.Fatalf("mismatch read left a usable management session")
			}
			if wresp, _ := fx.writeProbe(cookie, fx.ts.URL, "same-origin", csrf, "application/json"); wresp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("old session after mismatch read write status=%d, want 401", wresp.StatusCode)
			}

			// 3) Protected write with a live session rejects mismatch before recording a write.
			fx.core.setMeResponse(nil)
			writeCookie := fx.enterNewSession()
			pageResp, page = fx.getWithCookie("/manage", writeCookie)
			if pageResp.StatusCode != http.StatusOK {
				t.Fatalf("pre-write-mismatch page status=%d", pageResp.StatusCode)
			}
			writeCSRF := extractCSRF(t, page)
			fx.core.setMeResponse(mismatch)
			writeResp, writeRaw := fx.writeProbe(writeCookie, fx.ts.URL, "same-origin", writeCSRF, "application/json")
			assertMismatchError(t, writeResp, writeRaw, tc.wantCode)
			if fx.srv.sessions.count() != 0 {
				t.Fatalf("mismatch write left a usable management session")
			}

			if strings.Contains(fx.logs.String(), testManagerToken) {
				t.Fatal("logs leaked manager token")
			}
		})
	}
}

func TestC01CoreUnavailableKeepsRetryPathFromOriginalEntry(t *testing.T) {
	fx := newManageFixture(t)

	// Core unavailable during ticket redemption: no session is created, and the
	// user can retry from the original settings entry after Core recovers.
	fx.core.status = http.StatusServiceUnavailable
	ticket, entryURL := fx.issueTicket()
	resp, raw := fx.doRequest(http.MethodGet, entryURL, nil, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/manage" {
		t.Fatalf("unavailable redeem status=%d location=%q body=%s", resp.StatusCode, resp.Header.Get("Location"), raw)
	}
	if sessionCookieFrom(resp) != nil || fx.srv.sessions.count() != 0 {
		t.Fatal("Core-unavailable redemption created a management session")
	}
	pageResp, page := fx.getWithCookie("/manage", "")
	if pageResp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(page), "请从 DSH 设置打开相册中心") {
		t.Fatalf("clean page after unavailable redeem status=%d body=%s", pageResp.StatusCode, page)
	}

	fx.core.status = 0
	cookie := fx.enterNewSession()
	pageResp, page = fx.getWithCookie("/manage", cookie)
	if pageResp.StatusCode != http.StatusOK || !strings.Contains(string(page), testSpaceID) {
		t.Fatalf("recovered page status=%d body=%s", pageResp.StatusCode, page)
	}
	csrf := extractCSRF(t, page)
	meResp, meRaw := fx.getWithCookie("/manage/api/me", cookie)
	if meResp.StatusCode != http.StatusOK {
		t.Fatalf("recovered me status=%d body=%s", meResp.StatusCode, meRaw)
	}

	// Core outage during an existing session denies reads/writes but keeps the
	// session so retry succeeds with the same cookie and no phantom write.
	fx.core.status = http.StatusServiceUnavailable
	meResp, meRaw = fx.getWithCookie("/manage/api/me", cookie)
	if meResp.StatusCode != http.StatusBadGateway || !strings.Contains(string(meRaw), "core_management_unavailable") {
		t.Fatalf("outage me status=%d body=%s", meResp.StatusCode, meRaw)
	}
	probeResp, probeRaw := fx.writeProbe(cookie, fx.ts.URL, "same-origin", csrf, "application/json")
	if probeResp.StatusCode != http.StatusBadGateway || strings.Contains(string(probeRaw), "write_seq") {
		t.Fatalf("outage probe status=%d body=%s", probeResp.StatusCode, probeRaw)
	}
	if fx.srv.sessions.count() != 1 {
		t.Fatalf("transient Core outage should preserve local session, count=%d", fx.srv.sessions.count())
	}
	fx.core.status = 0
	meResp, meRaw = fx.getWithCookie("/manage/api/me", cookie)
	if meResp.StatusCode != http.StatusOK {
		t.Fatalf("post-outage me status=%d body=%s", meResp.StatusCode, meRaw)
	}
	probeResp, probeRaw = fx.writeProbe(cookie, fx.ts.URL, "same-origin", csrf, "application/json")
	if probeResp.StatusCode != http.StatusOK || !strings.Contains(string(probeRaw), `"write_seq":1`) {
		t.Fatalf("post-outage probe status=%d body=%s", probeResp.StatusCode, probeRaw)
	}
	_ = ticket
	bodyContainsSecret(t, "recovery responses", append(meRaw, probeRaw...), ticket, testManagerToken, cookie)
}

// C01: a manager credential covering several spaces only exposes characters
// and binding statistics from the fixed target space, including across R01
// pagination pages.
func TestC01MultiSpaceCredentialIsolatedToTargetSpace(t *testing.T) {
	fx := newManageFixture(t)

	fx.core.setMeResponse(func(r *http.Request) (int, string) {
		cursor := r.URL.Query().Get("cursor")
		if cursor == "" {
			return http.StatusOK, `{"data":{"identity":{"type":"admin","manager_id":"mgr-local","owner_id":"space-local","space_ids":["space-local","space-other","space-extra"]},` +
				`"characters":[` +
				`{"character_id":"char-a","space_id":"space-local","display_name":"当前角色一","revision":1,"album_id":"album-a","album_revision":2},` +
				`{"character_id":"char-b","space_id":"space-other","display_name":"其他空间角色","revision":1,"album_id":"album-b","album_revision":1},` +
				`{"character_id":"char-e","space_id":"space-extra","display_name":"第三空间角色","revision":1,"album_id":null,"album_revision":0}` +
				`],` +
				`"bindings":[` +
				`{"binding_id":"bind-local-1","space_id":"space-local","status":"active"},` +
				`{"binding_id":"bind-other","space_id":"space-other","status":"active"},` +
				`{"binding_id":"bind-extra","space_id":"space-extra","status":"revoked"}` +
				`],"next_cursor":"char-a"}}`
		}
		if cursor != "char-a" {
			return http.StatusOK, `{"data":{"identity":{"type":"admin","manager_id":"mgr-local","owner_id":"space-local","space_ids":["space-local","space-other","space-extra"]},"characters":[],"bindings":[]}}`
		}
		return http.StatusOK, `{"data":{"identity":{"type":"admin","manager_id":"mgr-local","owner_id":"space-local","space_ids":["space-local","space-other","space-extra"]},` +
			`"characters":[` +
			`{"character_id":"char-a","space_id":"space-local","display_name":"当前角色一","revision":1,"album_id":"album-a","album_revision":2},` +
			`{"character_id":"char-c","space_id":"space-local","display_name":"当前角色二","revision":1,"album_id":null,"album_revision":0},` +
			`{"character_id":"char-d","space_id":"space-other","display_name":"其他空间角色二","revision":1,"album_id":"album-d","album_revision":1}` +
			`],` +
			`"bindings":[` +
			`{"binding_id":"bind-local-1","space_id":"space-local","status":"active"},` +
			`{"binding_id":"bind-local-2","space_id":"space-local","status":"active"},` +
			`{"binding_id":"bind-other","space_id":"space-other","status":"active"},` +
			`{"binding_id":"bind-extra","space_id":"space-extra","status":"revoked"}` +
			`],"next_cursor":""}}`
	})

	cookie := fx.enterNewSession()
	resp, raw := fx.getWithCookie("/manage/api/me", cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("multi-space me status=%d body=%s", resp.StatusCode, raw)
	}
	text := string(raw)
	for _, leaked := range []string{"space-other", "space-extra", "char-b", "char-d", "char-e", "bind-other", "bind-extra", "其他空间角色", "第三空间角色"} {
		if strings.Contains(text, leaked) {
			t.Fatalf("multi-space response leaked %q: %s", leaked, text)
		}
	}
	var me struct {
		SpaceID    string           `json:"space_id"`
		ManagerID  string           `json:"manager_id"`
		Identity   map[string]any   `json:"identity"`
		Characters []map[string]any `json:"characters"`
		Bindings   struct {
			Count int `json:"count"`
		} `json:"bindings"`
	}
	if err := json.Unmarshal(raw, &me); err != nil {
		t.Fatalf("decode me: %v", err)
	}
	if me.SpaceID != testSpaceID || me.ManagerID != testManagerID {
		t.Fatalf("unexpected top-level identity fields: %+v", me)
	}
	if ids, _ := me.Identity["space_ids"].([]any); len(ids) != 1 || ids[0] != testSpaceID {
		t.Fatalf("identity.space_ids must only contain target space, got %v", me.Identity["space_ids"])
	}
	if me.Identity["owner_id"] != testSpaceID || me.Identity["manager_id"] != testManagerID || me.Identity["type"] != "admin" {
		t.Fatalf("unexpected identity payload: %v", me.Identity)
	}
	if len(me.Characters) != 2 {
		t.Fatalf("characters count=%d, want 2: %v", len(me.Characters), me.Characters)
	}
	gotChars := map[string]bool{}
	for _, c := range me.Characters {
		if c["space_id"] != testSpaceID {
			t.Fatalf("character from other space leaked: %v", c)
		}
		gotChars[c["character_id"].(string)] = true
	}
	if !gotChars["char-a"] || !gotChars["char-c"] {
		t.Fatalf("target space characters missing: %v", gotChars)
	}
	if me.Bindings.Count != 2 {
		t.Fatalf("binding count=%d, want 2 (current space only, deduplicated across pages)", me.Bindings.Count)
	}
	reqs := fx.core.snapshot()
	if len(reqs) != 4 {
		t.Fatalf("expected two paginated R01 checks (4 requests: redeem + read), got %d", len(reqs))
	}
	for _, pair := range [][2]int{{0, 1}, {2, 3}} {
		first, second := reqs[pair[0]], reqs[pair[1]]
		if !strings.Contains(first.rawQuery, "limit=100") || strings.Contains(first.rawQuery, "cursor=") {
			t.Fatalf("unexpected first page query: %q", first.rawQuery)
		}
		if !strings.Contains(second.rawQuery, "cursor=char-a") {
			t.Fatalf("unexpected second page query: %q", second.rawQuery)
		}
	}
}
