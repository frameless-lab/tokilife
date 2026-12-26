package manage

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"sync"
	"testing"
	"time"
)

func issueTicketForTest(t *testing.T, f *manageFixture) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"core_base_url": f.core.ts.URL,
		"space_id":      testSpaceID,
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, f.ts.URL+internalTicketPath, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range signRequestHeaders(http.MethodPost, internalTicketPath, testInstanceSecret, body, f.clock.Now(), randomNonce()) {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("issue ticket status=%d body=%s", resp.StatusCode, string(raw))
	}
	var out struct {
		Ticket string `json:"ticket"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Ticket == "" {
		t.Fatal("expected non-empty ticket")
	}
	return out.Ticket
}

var batchCCSRFRe = regexp.MustCompile(`<meta\s+name="tokilife-manage-csrf"\s+content="([^"]+)"`)

func openManageWithTicket(t *testing.T, f *manageFixture, ticket string, existing *http.Cookie) (*http.Cookie, string) {
	t.Helper()
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequest(http.MethodGet, f.ts.URL+"/manage?ticket="+ticket, nil)
	if err != nil {
		t.Fatal(err)
	}
	if existing != nil {
		req.AddCookie(existing)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect on ticket entry, got %d", resp.StatusCode)
	}
	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == manageCookieName {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatalf("expected %s cookie from ticket entry", manageCookieName)
	}

	pageReq, err := http.NewRequest(http.MethodGet, f.ts.URL+"/manage", nil)
	if err != nil {
		t.Fatal(err)
	}
	pageReq.AddCookie(sessionCookie)
	pageResp, err := client.Do(pageReq)
	if err != nil {
		t.Fatal(err)
	}
	defer pageResp.Body.Close()
	raw, _ := io.ReadAll(pageResp.Body)
	if pageResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /manage, got %d body=%s", pageResp.StatusCode, string(raw))
	}
	m := batchCCSRFRe.FindSubmatch(raw)
	if len(m) != 2 {
		t.Fatalf("missing csrf meta tag in /manage HTML")
	}
	return sessionCookie, string(m[1])
}

func postSessionProbe(t *testing.T, f *manageFixture, cookie *http.Cookie, csrf string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.ts.URL+"/manage/api/session/probe", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", f.ts.URL)
	req.Header.Set("X-Tokilife-CSRF", csrf)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
	return resp.StatusCode
}

func TestManageEntryReusesSessionAcrossTabs(t *testing.T) {
	f := newManageFixture(t)

	// Tab A establishes the initial browser session.
	ticketA := issueTicketForTest(t, f)
	cookieA, csrfA := openManageWithTicket(t, f, ticketA, nil)

	// Tab B opens /manage?ticket=... in the same browser carrying cookieA.
	ticketB := issueTicketForTest(t, f)
	cookieB, csrfB := openManageWithTicket(t, f, ticketB, cookieA)

	if cookieB.Value != cookieA.Value {
		t.Fatalf("expected second tab to reuse existing session cookie, got %q != %q", cookieB.Value, cookieA.Value)
	}
	if csrfB != csrfA {
		t.Fatalf("expected second tab to preserve CSRF token, got %q != %q", csrfB, csrfA)
	}

	// Tab A continues writing with its original CSRF without getting kicked (no 403).
	if code := postSessionProbe(t, f, cookieA, csrfA); code != http.StatusOK {
		t.Fatalf("expected Tab A write to succeed after Tab B entry, got HTTP %d", code)
	}

	// CSRF protection remains strictly enforced for invalid tokens.
	if code := postSessionProbe(t, f, cookieA, "wrong-csrf"); code != http.StatusForbidden {
		t.Fatalf("expected wrong CSRF to be rejected with 403, got HTTP %d", code)
	}

	// Concurrent sibling tabs redeeming tickets and writing must not kick each other or race.
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan string, workers*2)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tk := issueTicketForTest(t, f)
			c, csrf := openManageWithTicket(t, f, tk, cookieA)
			if c.Value != cookieA.Value || csrf != csrfA {
				errs <- "session or csrf diverged under concurrent tab entry"
				return
			}
			if status := postSessionProbe(t, f, cookieA, csrfA); status != http.StatusOK {
				errs <- "concurrent write rejected"
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}

	// A separate browser without cookie still receives an independent session.
	ticketC := issueTicketForTest(t, f)
	cookieC, csrfC := openManageWithTicket(t, f, ticketC, nil)
	if cookieC.Value == cookieA.Value || csrfC == csrfA {
		t.Fatalf("expected cookieless browser to get a fresh session")
	}

	// Once cookieA expires past idle timeout, a new ticket mints a fresh session.
	f.clock.Advance(DefaultSessionIdle + time.Minute)
	ticketD := issueTicketForTest(t, f)
	cookieD, csrfD := openManageWithTicket(t, f, ticketD, cookieA)
	if cookieD.Value == cookieA.Value || csrfD == csrfA {
		t.Fatalf("expected expired session cookie to be replaced with a new session")
	}
	if code := postSessionProbe(t, f, cookieD, csrfD); code != http.StatusOK {
		t.Fatalf("expected refreshed session write to succeed, got HTTP %d", code)
	}
}

func TestHandlePackPhotoSecurityHeadersAndSafeMIME(t *testing.T) {
	env := newPreviewTestEnv(t, 15*time.Minute, nil)
	pngDaily := makeValidPNG(t, 24, 24, color.RGBA{R: 120, G: 180, B: 220, A: 255})
	pngTryOn := makeValidPNG(t, 24, 24, color.RGBA{R: 220, G: 140, B: 160, A: 255})
	zipBytes := makeStandardPackZIP(t, pngDaily, pngTryOn, true, true)

	req := makeMultipartPackRequest(t, env.origin+"/manage/api/character-packs/preview", zipBytes, "", true)
	req.AddCookie(env.session)
	req.Header.Set("Origin", env.origin)
	req.Header.Set("X-Tokilife-CSRF", env.csrf)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview upload failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var previewResp struct {
		PreviewID string `json:"preview_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &previewResp); err != nil || previewResp.PreviewID == "" {
		t.Fatalf("invalid preview response: %s", rec.Body.String())
	}

	// 1. Valid image photo returns nosniff, inline disposition, private no-store, and matching image/png.
	photoReq := httptest.NewRequest(http.MethodGet, env.origin+"/manage/api/character-packs/previews/"+previewResp.PreviewID+"/photos/0", nil)
	photoReq.AddCookie(env.session)
	photoRec := httptest.NewRecorder()
	env.handler.ServeHTTP(photoRec, photoReq)
	if photoRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid pack photo, got %d body=%s", photoRec.Code, photoRec.Body.String())
	}
	if got := photoRec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options=nosniff, got %q", got)
	}
	if got := photoRec.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("expected Content-Type=image/png, got %q", got)
	}
	if got := photoRec.Header().Get("Content-Disposition"); got != "inline" {
		t.Fatalf("expected Content-Disposition=inline, got %q", got)
	}
	if got := photoRec.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Fatalf("expected Cache-Control=private, no-store, got %q", got)
	}
	if !bytes.Equal(photoRec.Body.Bytes(), pngDaily) {
		t.Fatalf("response body did not match original PNG bytes")
	}

	// 2. Error branch (out-of-range index) still carries nosniff.
	missReq := httptest.NewRequest(http.MethodGet, env.origin+"/manage/api/character-packs/previews/"+previewResp.PreviewID+"/photos/99", nil)
	missReq.AddCookie(env.session)
	missRec := httptest.NewRecorder()
	env.handler.ServeHTTP(missRec, missReq)
	if missRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing index, got %d", missRec.Code)
	}
	if got := missRec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("expected nosniff on 404 response, got %q", got)
	}

	// 3. Even if the staged ZIP entry is replaced with HTML/SVG matching manifest sha256,
	// handlePackPhoto refuses to serve unsafe inline document types.
	unsafePayloads := [][]byte{
		[]byte(`<!doctype html><script>alert(1)</script>`),
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
	}
	env.server.packPreviews.mu.Lock()
	staged := env.server.packPreviews.items[previewResp.PreviewID]
	env.server.packPreviews.mu.Unlock()
	if staged == nil {
		t.Fatal("expected staged preview record")
	}

	for _, payload := range unsafePayloads {
		tamperedZIP := buildCustomZIP(t, func(zw *zip.Writer) {
			w, _ := zw.Create("photos/daily_001.png")
			_, _ = w.Write(payload)
		})
		if err := os.WriteFile(staged.StagingZIPPath, tamperedZIP, 0o600); err != nil {
			t.Fatal(err)
		}
		env.server.packPreviews.mu.Lock()
		staged.Parsed.manifest.Photos[0].Sha256 = sha256Hex(payload)
		env.server.packPreviews.mu.Unlock()

		badReq := httptest.NewRequest(http.MethodGet, env.origin+"/manage/api/character-packs/previews/"+previewResp.PreviewID+"/photos/0", nil)
		badReq.AddCookie(env.session)
		badRec := httptest.NewRecorder()
		env.handler.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for unsafe inline payload, got %d ct=%q", badRec.Code, badRec.Header().Get("Content-Type"))
		}
		if got := badRec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("expected nosniff on rejected unsafe payload, got %q", got)
		}
		if got := badRec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
			t.Fatalf("expected JSON error Content-Type, got %q", got)
		}
	}
}
