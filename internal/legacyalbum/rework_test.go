package legacyalbum_test

// Formal regression tests for the U1 first rework:
// A local-only endpoint + no redirects, B target mapping/authorization checks,
// C purpose/enabled markers, D manifest validity and no false success.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/legacyalbum"
)

func hasBlockerPrefix(list []string, prefix string) bool {
	for _, s := range list {
		if s == prefix || strings.HasPrefix(s, prefix+":") {
			return true
		}
	}
	return false
}

func isWriteRoute(r *http.Request) bool {
	p := r.URL.Path
	switch {
	case r.Method == http.MethodPost && p == "/v2/characters": // R02
		return true
	case r.Method == http.MethodPut && strings.HasPrefix(p, "/v2/characters/") && strings.HasSuffix(p, "/album"): // R03
		return true
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/v2/albums/") && strings.HasSuffix(p, "/photo-versions"): // R07
		return true
	}
	return false
}

type coreRecorder struct {
	mu     sync.Mutex
	writes []string
	all    []string
}

func (rec *coreRecorder) writeCount() int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return len(rec.writes)
}

func (rec *coreRecorder) reset() {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.writes = nil
	rec.all = nil
}

// recordingCore wraps the real Core handler and records write-route calls.
func recordingCore(t *testing.T, h http.Handler) (*httptest.Server, *coreRecorder) {
	t.Helper()
	rec := &coreRecorder{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.all = append(rec.all, r.Method+" "+r.URL.Path)
		if isWriteRoute(r) {
			rec.writes = append(rec.writes, r.Method+" "+r.URL.Path)
		}
		rec.mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts, rec
}

func coreRequest(t *testing.T, method, target, token, key string, headers map[string]string, body any) (*http.Response, map[string]any, string) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, target, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var env struct {
		Data  map[string]any `json:"data"`
		Error map[string]any `json:"error"`
	}
	_ = json.Unmarshal(raw, &env)
	return resp, env.Data, string(raw)
}

func createHostBinding(t *testing.T, e *testEnv, key string, grants []map[string]any) (bindingID, etag string) {
	t.Helper()
	resp, data, raw := coreRequest(t, "POST", e.ts.URL+"/v2/me/binding-proofs", u1HostToken, key+"-proof", nil,
		map[string]any{"intent": "link", "target_space_id": "local-space"})
	if resp.StatusCode != 201 {
		t.Fatalf("R05 status=%d body=%s", resp.StatusCode, raw)
	}
	proof, _ := data["proof"].(string)
	bid, _ := data["binding_id"].(string)
	if proof == "" || bid == "" {
		t.Fatalf("R05 incomplete: %s", raw)
	}
	resp2, _, raw2 := coreRequest(t, "PUT", e.ts.URL+"/v2/me/bindings/"+bid, u1ManagerToken, key, map[string]string{"If-None-Match": "*"},
		map[string]any{"proof": proof, "mode": "link", "grants": grants})
	if resp2.StatusCode != 201 {
		t.Fatalf("R06 create status=%d body=%s", resp2.StatusCode, raw2)
	}
	return bid, strings.Trim(resp2.Header.Get("ETag"), `"`)
}

func revokeHostBinding(t *testing.T, e *testEnv, bindingID, etag, key string) {
	t.Helper()
	resp, _, raw := coreRequest(t, "PUT", e.ts.URL+"/v2/me/bindings/"+bindingID, u1ManagerToken, key,
		map[string]string{"If-Match": `"` + etag + `"`}, map[string]any{"status": "revoked"})
	if resp.StatusCode != 200 {
		t.Fatalf("R06 revoke status=%d body=%s", resp.StatusCode, raw)
	}
}

func setAlbumPolicy(t *testing.T, e *testEnv, charID, key string, sharing, generation bool) {
	t.Helper()
	body := map[string]any{
		"mode": "standalone", "timezone": "Asia/Shanghai", "name": "大肥鱼",
		"sharing":    map[string]any{"enabled": sharing},
		"generation": map[string]any{"agent_enabled": generation},
	}
	resp, _, raw := coreRequest(t, "PUT", e.ts.URL+"/v2/characters/"+charID+"/album", u1ManagerToken, key,
		map[string]string{"If-Match": `"1"`}, body)
	if resp.StatusCode != 200 {
		t.Fatalf("R03 update status=%d body=%s", resp.StatusCode, raw)
	}
}

func simpleEnv(t *testing.T, count int) (*testEnv, string) {
	t.Helper()
	root := t.TempDir()
	assets := filepath.Join(root, "assets")
	items := make([]map[string]any, 0, count)
	for i := 0; i < count; i++ {
		name := string(rune('a' + i))
		writeFile(t, filepath.Join(assets, "home/day/"+name+".png"), makePNG(byte(31+i)))
		items = append(items, map[string]any{
			"id": name, "rel_path": "home/day/" + name + ".png", "media_type": "image",
			"scene_tag": "desk", "room": "home", "time_slot": "day", "activity": "她在书桌旁第" + name + "张。",
		})
	}
	writeFile(t, filepath.Join(assets, "manifest.json"), manifestBytes(t, items, nil))
	return startEnv(t, map[string]string{"dafeyu": assets}), assets
}

func stateBytesOrNil(t *testing.T, e *testEnv, source string) ([]byte, bool) {
	t.Helper()
	raw, err := os.ReadFile(e.statePath(source))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false
		}
		t.Fatal(err)
	}
	return raw, true
}

func writeManifestItems(t *testing.T, assets string, items, tryOn []map[string]any) {
	t.Helper()
	writeFile(t, filepath.Join(assets, "manifest.json"), manifestBytes(t, items, tryOn))
}

func parsePreview(t *testing.T, out string) legacyalbum.PreviewResult {
	t.Helper()
	var p legacyalbum.PreviewResult
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		t.Fatalf("decode preview: %v\n%s", err, out)
	}
	return p
}

// ---------- A · endpoint validation and redirect blocking ----------

func TestValidateBaseURLLoopbackOnly(t *testing.T) {
	valid := []string{
		"http://127.0.0.1:7866",
		"http://127.0.0.1",
		"http://localhost:17866",
		"http://LOCALHOST:17866/",
		"http://[::1]:7866",
		"https://127.0.0.2:8443",
	}
	for _, raw := range valid {
		if _, err := legacyalbum.ValidateBaseURL(raw); err != nil {
			t.Errorf("expected valid endpoint %q, got %v", raw, err)
		}
	}
	invalid := []string{
		"",
		"127.0.0.1:7866",
		"ftp://127.0.0.1:7866",
		"http://example.com:7866",
		"http://192.168.1.10:7866",
		"http://10.0.0.1:7866",
		"http://localhost.evil.example:7866",
		"http://localhost.:7866",
		"http://127.0.0.1.evil.example:7866",
		"http://2130706433:7866",
		"http://0x7f000001:7866",
		"http://127.1:7866",
		"http://0177.0.0.1:7866",
		"http://user:pass@127.0.0.1:7866",
		"http://127.0.0.1@evil.example:7866",
		"http://127.0.0.1:7866/path",
		"http://127.0.0.1:7866?x=1",
		"http://127.0.0.1:7866#frag",
		"http://127.0.0.1:0",
		"http://127.0.0.1:70000",
		"http://127.0.0.1:abc",
		"http://:7866",
		"not a url",
	}
	for _, raw := range invalid {
		if _, err := legacyalbum.ValidateBaseURL(raw); err == nil {
			t.Errorf("expected rejection for %q", raw)
		}
	}
}

type countingTransport struct {
	mu    sync.Mutex
	calls int
}

func (c *countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return nil, errors.New("unexpected outbound request")
}

func (c *countingTransport) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func TestNonLoopbackEndpointZeroOutbound(t *testing.T) {
	token := "synthetic-secret-manager-token"
	for _, raw := range []string{
		"http://example.com:7866",
		"http://192.0.2.10:7866",
		"http://user:pass@127.0.0.1:7866",
		"http://localhost.evil.example:7866",
		"http://2130706433:7866",
		"http://127.0.0.1@evil.example:7866",
	} {
		client := legacyalbum.NewClient(raw, token)
		stub := &countingTransport{}
		client.HTTP.Transport = stub
		if got := client.Reachable(context.Background()); got == "ok" || got == "reachable" {
			t.Fatalf("%q: Reachable should refuse, got %q", raw, got)
		}
		if _, err := client.GetMe(context.Background()); err == nil || strings.Contains(err.Error(), token) {
			t.Fatalf("%q: GetMe err=%v", raw, err)
		}
		if _, _, err := client.PreviewMedia(context.Background(), "a", "v"); err == nil || strings.Contains(err.Error(), token) {
			t.Fatalf("%q: PreviewMedia err=%v", raw, err)
		}
		if _, err := client.ImportPhotoVersion(context.Background(), "a", "k", legacyalbum.ItemPlan{Purpose: "daily", AbsPath: "x", SHA256: "y"}); err == nil || strings.Contains(err.Error(), token) {
			t.Fatalf("%q: ImportPhotoVersion err=%v", raw, err)
		}
		if _, _, err := client.CreateCharacter(context.Background(), "k", "n"); err == nil || strings.Contains(err.Error(), token) {
			t.Fatalf("%q: CreateCharacter err=%v", raw, err)
		}
		if stub.count() != 0 {
			t.Fatalf("%q: %d outbound requests attempted", raw, stub.count())
		}
	}
}

func TestCLIRejectsNonLoopbackBeforeRequests(t *testing.T) {
	e, assets := simpleEnv(t, 1)
	secret := "synthetic-secret-token-xyz"
	// Environment variable path.
	t.Setenv("TOKILIFE_CORE_URL", "http://user:"+secret+"@127.0.0.1:7866")
	for _, cmd := range []string{"probe", "preview"} {
		code, _, errOut := runCLI(t, cmd, "--config", e.cfgPath, "--json")
		if code != 1 || !strings.Contains(errOut, "Core 地址被拒绝") {
			t.Fatalf("%s via env: code=%d stderr=%s", cmd, code, errOut)
		}
		if strings.Contains(errOut, secret) {
			t.Fatalf("%s echoed credential in stderr: %s", cmd, errOut)
		}
	}
	code, _, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 1 || strings.Contains(errOut, secret) {
		t.Fatalf("apply via env: code=%d stderr=%s", code, errOut)
	}
	e.assertNoLocalUpgradeArtifacts()
	assertZero(t, e.dbCounts())

	// --base-url overrides to a non-loopback host and never connects.
	t.Setenv("TOKILIFE_CORE_URL", "")
	code, _, errOut = runCLI(t, "preview", "--config", e.cfgPath, "--base-url", "http://192.0.2.10:7866", "--json")
	if code != 1 || !strings.Contains(errOut, "回环") {
		t.Fatalf("preview non-loopback: code=%d stderr=%s", code, errOut)
	}
	code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", "http://example.com:7866", "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 1 || !strings.Contains(errOut, "回环") {
		t.Fatalf("apply non-loopback: code=%d stderr=%s", code, errOut)
	}
	writeFile(t, filepath.Join(assets, "unused.png"), makePNG(90))
	assertZero(t, e.dbCounts())
	e.assertNoLocalUpgradeArtifacts()
}

func TestRedirectsBlockedAcrossAllRequests(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect, http.StatusFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			e, _ := simpleEnv(t, 1)
			var sinkHits int32
			var sinkMu sync.Mutex
			var sinkPaths []string
			sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&sinkHits, 1)
				sinkMu.Lock()
				sinkPaths = append(sinkPaths, r.Method+" "+r.URL.Path)
				sinkMu.Unlock()
				w.WriteHeader(403)
			}))
			defer sink.Close()
			var proxyHits int32
			var sawAuth int32
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&proxyHits, 1)
				if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
					atomic.StoreInt32(&sawAuth, 1)
				}
				http.Redirect(w, r, sink.URL+r.URL.Path, status)
			}))
			defer proxy.Close()

			// probe / preview / apply through environment and flag.
			t.Setenv("TOKILIFE_CORE_URL", proxy.URL)
			code, out, errOut := runCLI(t, "probe", "--config", e.cfgPath, "--json")
			if code != 0 {
				t.Fatalf("probe code=%d stderr=%s", code, errOut)
			}
			var probeOut legacyalbum.ProbeOutput
			_ = json.Unmarshal([]byte(out), &probeOut)
			if probeOut.CoreHealth == "ok" || probeOut.CoreHealth == "reachable" {
				t.Fatalf("probe should not follow redirect: %+v", probeOut)
			}
			code, out, _ = runCLI(t, "preview", "--config", e.cfgPath, "--json")
			if code != 0 {
				t.Fatalf("preview code=%d", code)
			}
			prev := parsePreview(t, out)
			if prev.CanApply || prev.Target == nil || prev.Target.CoreHealth == "ok" {
				t.Fatalf("preview should be blocked on redirect: %+v", prev.Target)
			}
			if strings.Contains(out+errOut, u1ManagerToken) || strings.Contains(out+errOut, u1HostToken) {
				t.Fatalf("output echoed credentials")
			}
			code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
			if code != 1 {
				t.Fatalf("apply through redirect should fail, code=%d stderr=%s", code, errOut)
			}
			if strings.Contains(errOut, u1ManagerToken) {
				t.Fatalf("apply error echoed credential: %s", errOut)
			}
			e.assertNoLocalUpgradeArtifacts()
			assertZero(t, e.dbCounts())

			// Direct client calls: manage/upload/download all refuse redirects.
			c := legacyalbum.NewClient(proxy.URL, u1HostToken)
			if got := c.Reachable(context.Background()); got != "redirect_blocked" {
				t.Fatalf("Reachable=%q", got)
			}
			if _, err := c.GetMe(context.Background()); err == nil || !strings.Contains(err.Error(), "redirect_blocked") {
				t.Fatalf("GetMe err=%v", err)
			}
			if _, _, err := c.PreviewMedia(context.Background(), "album", "version"); err == nil || !strings.Contains(err.Error(), "redirect_blocked") {
				t.Fatalf("PreviewMedia err=%v", err)
			}
			// Upload path: real tiny file so the client reaches the HTTP layer.
			payload := makePNG(88)
			tmpFile := filepath.Join(t.TempDir(), "upload.png")
			writeFile(t, tmpFile, payload)
			if _, err := c.ImportPhotoVersion(context.Background(), "album", "key", legacyalbum.ItemPlan{
				Purpose: "daily", AbsPath: tmpFile, SHA256: shaHex(payload),
			}); err == nil || !strings.Contains(err.Error(), "redirect_blocked") {
				t.Fatalf("ImportPhotoVersion err=%v", err)
			}
			// Valid direct loopback Core still works after the guards.
			t.Setenv("TOKILIFE_CORE_URL", "")
			code, out, errOut = runCLI(t, "preview", "--config", e.cfgPath, "--base-url", e.ts.URL, "--json")
			if code != 0 {
				t.Fatalf("direct preview code=%d stderr=%s", code, errOut)
			}
			if p := parsePreview(t, out); !p.CanApply || p.Target == nil || p.Target.Action != "create_character_and_album" {
				t.Fatalf("direct preview should remain usable: %+v", p.Target)
			}

			if atomic.LoadInt32(&sinkHits) != 0 {
				t.Fatalf("second loopback port received %d requests: %v", sinkHits, sinkPaths)
			}
			if atomic.LoadInt32(&proxyHits) == 0 || atomic.LoadInt32(&sawAuth) == 0 {
				t.Fatalf("expected proxy to receive bounded requests with auth; hits=%d auth=%d", proxyHits, sawAuth)
			}
		})
	}
}

// ---------- B · explicit mapping and authorization before writes ----------

func TestExplicitMappingTargetValidation(t *testing.T) {
	t.Run("nonexistent_target_rejected_not_ignored", func(t *testing.T) {
		e, _ := simpleEnv(t, 1)
		cs, rec := recordingCore(t, e.srv.Handler())
		code, out, errOut := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json", "--map-character", "missing-target")
		if code != 0 {
			t.Fatalf("preview code=%d stderr=%s", code, errOut)
		}
		prev := parsePreview(t, out)
		if prev.CanApply || prev.Target == nil || !containsStr(prev.Target.Blockers, "mapped_character_not_found") {
			t.Fatalf("preview should block nonexistent mapping: %+v", prev.Target)
		}
		code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--map-character", "missing-target", "--json")
		if code != 1 || !strings.Contains(errOut, "mapped_character_not_found") {
			t.Fatalf("apply should reject nonexistent mapping: code=%d out=%s stderr=%s", code, out, errOut)
		}
		if rec.writeCount() != 0 {
			t.Fatalf("R02/R03/R07 written on rejected mapping: %v", rec.writes)
		}
		assertZero(t, e.dbCounts())
		e.assertNoLocalUpgradeArtifacts()
	})

	t.Run("name_mismatch_and_space_checked", func(t *testing.T) {
		e, _ := simpleEnv(t, 1)
		ctx := context.Background()
		other, _, err := e.client().CreateCharacter(ctx, "rework-ext-char", "someone-else")
		if err != nil {
			t.Fatal(err)
		}
		cs, rec := recordingCore(t, e.srv.Handler())
		before := e.dbCounts()
		code, out, _ := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json", "--map-character", other)
		prev := parsePreview(t, out)
		if code != 0 || prev.CanApply || prev.Target == nil || !containsStr(prev.Target.Blockers, "mapped_character_name_mismatch") {
			t.Fatalf("expected name mismatch blocker: code=%d target=%+v", code, prev.Target)
		}
		code, _, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--map-character", other, "--json")
		if code != 1 || !strings.Contains(errOut, "mapped_character_name_mismatch") {
			t.Fatalf("apply should reject name mismatch: code=%d stderr=%s", code, errOut)
		}
		if rec.writeCount() != 0 {
			t.Fatalf("writes on rejected mapping: %v", rec.writes)
		}
		after := e.dbCounts()
		if after["characters"] != before["characters"] || after["assets"] != 0 || after["operations"] != before["operations"] {
			t.Fatalf("state changed: before=%v after=%v", before, after)
		}
		e.assertNoLocalUpgradeArtifacts()
	})

	t.Run("target_owned_by_other_source_rejected", func(t *testing.T) {
		root := t.TempDir()
		assetsA := filepath.Join(root, "assets_a")
		assetsB := filepath.Join(root, "assets_b")
		writeFile(t, filepath.Join(assetsA, "home/day/a.png"), makePNG(41))
		writeFile(t, filepath.Join(assetsB, "home/day/b.png"), makePNG(42))
		writeFile(t, filepath.Join(assetsA, "manifest.json"), manifestBytes(t, []map[string]any{
			{"id": "a", "rel_path": "home/day/a.png", "media_type": "image", "activity": "她在书桌前。"},
		}, nil))
		writeFile(t, filepath.Join(assetsB, "manifest.json"), manifestBytes(t, []map[string]any{
			{"id": "b", "rel_path": "home/day/b.png", "media_type": "image", "activity": "她在床边。"},
		}, nil))
		e := startEnv(t, map[string]string{"dafeyu": assetsA, "other": assetsB})
		code, out, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "other", "--confirm", "other", "--json")
		if code != 0 {
			t.Fatalf("other apply failed: %d %s %s", code, errOut, out)
		}
		var otherRes legacyalbum.ApplyResult
		_ = json.Unmarshal([]byte(out), &otherRes)
		cs, rec := recordingCore(t, e.srv.Handler())
		before := e.dbCounts()
		code, out, _ = runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--map-character", otherRes.Target.CharacterID, "--json")
		prev := parsePreview(t, out)
		if code != 0 || prev.CanApply || prev.Target == nil || !containsStr(prev.Target.Blockers, "mapped_character_belongs_to_source:other") {
			t.Fatalf("expected ownership blocker: %+v", prev.Target)
		}
		code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--map-character", otherRes.Target.CharacterID, "--json")
		if code != 1 || !strings.Contains(errOut, "mapped_character_belongs_to_source:other") {
			t.Fatalf("apply should reject other source target: code=%d stderr=%s", code, errOut)
		}
		if rec.writeCount() != 0 {
			t.Fatalf("writes on ownership conflict: %v", rec.writes)
		}
		after := e.dbCounts()
		if after["characters"] != before["characters"] || after["assets"] != before["assets"] || after["operations"] != before["operations"] {
			t.Fatalf("state changed: before=%v after=%v", before, after)
		}
		if _, exists := stateBytesOrNil(t, e, "dafeyu"); exists {
			t.Fatal("rejected source must not have a mapping file")
		}
	})

	t.Run("existing_mapping_conflicts_with_different_map_character", func(t *testing.T) {
		e, assets := simpleEnv(t, 1)
		code, _, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
		if code != 0 {
			t.Fatalf("initial apply failed: %d %s", code, errOut)
		}
		// Add a second manifest entry and try to remap with a different flag value.
		writeFile(t, filepath.Join(assets, "home/day/b.png"), makePNG(52))
		writeManifestItems(t, assets, []map[string]any{
			{"id": "a", "rel_path": "home/day/a.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "activity": "她在书桌旁第a张。"},
			{"id": "b", "rel_path": "home/day/b.png", "media_type": "image", "activity": "新增图。"},
		}, nil)
		beforeState, _ := stateBytesOrNil(t, e, "dafeyu")
		before := e.dbCounts()
		cs, rec := recordingCore(t, e.srv.Handler())
		code, out, _ := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json", "--map-character", "different")
		prev := parsePreview(t, out)
		if code != 0 || prev.CanApply || prev.Target == nil || !containsStr(prev.Target.Blockers, "map_character_conflicts_with_mapping") {
			t.Fatalf("preview should block mapping conflict: %+v", prev.Target)
		}
		code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--map-character", "different", "--json")
		if code != 1 || !strings.Contains(errOut, "map_character_conflicts_with_mapping") {
			t.Fatalf("apply should reject mapping conflict: code=%d stderr=%s", code, errOut)
		}
		if rec.writeCount() != 0 {
			t.Fatalf("writes on mapping conflict: %v", rec.writes)
		}
		after := e.dbCounts()
		if after["assets"] != 1 || after["assets"] != before["assets"] || after["operations"] != before["operations"] || after["characters"] != before["characters"] {
			t.Fatalf("state changed: before=%v after=%v", before, after)
		}
		afterState, _ := stateBytesOrNil(t, e, "dafeyu")
		if !bytes.Equal(beforeState, afterState) {
			t.Fatal("mapping file changed on rejected run")
		}
		// Same mapping replay with the mapped id still works.
		st := e.loadState("dafeyu")
		code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--map-character", st.Target.CharacterID, "--json")
		if code != 0 {
			t.Fatalf("same mapping replay failed: %d %s", code, errOut)
		}
	})
}

func TestAppendBlockedByPolicyAndActiveGrant(t *testing.T) {
	type tc struct {
		name   string
		key    string
		apply  func(t *testing.T, e *testEnv, charID, albumID string)
		block  string
		expect bool // expect append allowed after setup
	}
	cases := []tc{
		{name: "sharing_enabled", block: "sharing_enabled", apply: func(t *testing.T, e *testEnv, charID, albumID string) {
			setAlbumPolicy(t, e, charID, "rework-policy-sharing", true, false)
		}},
		{name: "read_grant_active", block: "active_grant_exists", apply: func(t *testing.T, e *testEnv, charID, albumID string) {
			createHostBinding(t, e, "rework-grant-read", []map[string]any{{"album_id": albumID, "scopes": `["read"]`}})
		}},
		{name: "revoked_grant_allows_append", expect: true, apply: func(t *testing.T, e *testEnv, charID, albumID string) {
			bid, etag := createHostBinding(t, e, "rework-grant-revoked", []map[string]any{{"album_id": albumID, "scopes": `["read"]`}})
			revokeHostBinding(t, e, bid, etag, "rework-grant-revoked-revoke")
		}},
		{name: "other_album_grant_allows_append", expect: true, apply: func(t *testing.T, e *testEnv, charID, albumID string) {
			ctx := context.Background()
			otherChar, _, err := e.client().CreateCharacter(ctx, "rework-other-char", "other-album-owner")
			if err != nil {
				t.Fatal(err)
			}
			otherAlbum, _, _, err := e.client().CreateAlbum(ctx, otherChar, "rework-other-album", "standalone", "Asia/Shanghai", "other-album-owner")
			if err != nil {
				t.Fatal(err)
			}
			createHostBinding(t, e, "rework-grant-other", []map[string]any{{"album_id": otherAlbum, "scopes": `["read"]`}})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, assets := simpleEnv(t, 1)
			code, out, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
			if code != 0 {
				t.Fatalf("initial apply failed: %d %s %s", code, errOut, out)
			}
			var first legacyalbum.ApplyResult
			_ = json.Unmarshal([]byte(out), &first)
			charID, albumID := first.Target.CharacterID, first.Target.AlbumID
			// Preview before the external change is still clean.
			_, out, _ = runCLI(t, "preview", "--config", e.cfgPath, "--base-url", e.ts.URL, "--json")
			if prev := parsePreview(t, out); !prev.CanApply {
				t.Fatalf("preview before change should be applicable: %+v", prev.Target)
			}
			c.apply(t, e, charID, albumID)

			// Add a second manifest entry so a rerun would append if allowed.
			writeFile(t, filepath.Join(assets, "home/day/b.png"), makePNG(52))
			writeManifestItems(t, assets, []map[string]any{
				{"id": "a", "rel_path": "home/day/a.png", "media_type": "image", "scene_tag": "desk", "room": "home", "time_slot": "day", "activity": "她在书桌旁第a张。"},
				{"id": "b", "rel_path": "home/day/b.png", "media_type": "image", "activity": "新增图。"},
			}, nil)

			beforeState, _ := stateBytesOrNil(t, e, "dafeyu")
			beforeCounts := e.dbCounts()
			policyBefore, err := e.client().GetAlbum(context.Background(), charID, "")
			if err != nil {
				t.Fatal(err)
			}
			cs, rec := recordingCore(t, e.srv.Handler())
			_, out, _ = runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json")
			prev := parsePreview(t, out)

			if c.expect {
				if !prev.CanApply {
					t.Fatalf("preview should allow append: %+v", prev.Target)
				}
				code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
				if code != 0 {
					t.Fatalf("apply should append: %d %s %s", code, errOut, out)
				}
				var res legacyalbum.ApplyResult
				_ = json.Unmarshal([]byte(out), &res)
				if !res.Complete || res.Created != 1 {
					t.Fatalf("append result unexpected: %+v", res)
				}
				if got := e.dbCounts(); got["assets"] != 2 {
					t.Fatalf("expected 2 assets after append, got %v", got)
				}
				return
			}

			if prev.CanApply || prev.Target == nil || !hasBlockerPrefix(prev.Target.Blockers, c.block) {
				t.Fatalf("preview should block with %s: %+v", c.block, prev.Target)
			}
			code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
			if code != 1 || !strings.Contains(errOut, c.block) {
				t.Fatalf("apply should refuse: code=%d out=%s stderr=%s", code, out, errOut)
			}
			if rec.writeCount() != 0 {
				t.Fatalf("R02/R03/R07 written on blocked append: %v", rec.writes)
			}
			afterCounts := e.dbCounts()
			for _, k := range []string{"characters", "assets", "operations", "bindings", "grants", "deliveries", "generations"} {
				if afterCounts[k] != beforeCounts[k] {
					t.Fatalf("%s changed on blocked append: before=%v after=%v", k, beforeCounts, afterCounts)
				}
			}
			if afterCounts["assets"] != 1 {
				t.Fatalf("assets=%d want 1", afterCounts["assets"])
			}
			afterState, _ := stateBytesOrNil(t, e, "dafeyu")
			if !bytes.Equal(beforeState, afterState) {
				t.Fatal("mapping file changed on blocked append")
			}
			policyAfter, err := e.client().GetAlbum(context.Background(), charID, "")
			if err != nil {
				t.Fatal(err)
			}
			if policyAfter.Revision != policyBefore.Revision ||
				policyAfter.Configured.Sharing.Enabled != policyBefore.Configured.Sharing.Enabled ||
				policyAfter.Configured.Generation.AgentEnabled != policyBefore.Configured.Generation.AgentEnabled {
				t.Fatalf("policy was changed on blocked append: before=%+v after=%+v", policyBefore, policyAfter)
			}
		})
	}
}

func TestGenerationEnabledBlocksAppend(t *testing.T) {
	// Enabling generation on a real Core requires a usable paid channel and
	// consent, which is outside this tool's scope. A loopback stub Core stands
	// in only to present the generation-enabled policy state; any write method
	// is counted and must stay zero.
	e, _ := simpleEnv(t, 1)
	st := legacyalbum.State{
		Version: 1, SourceCharacter: "dafeyu",
		Target: legacyalbum.TargetState{
			ManagerID: "local-album-manager", SpaceID: "local-space",
			CharacterID: "ch1", AlbumID: "al1", DisplayName: "dafeyu", AlbumName: "dafeyu", Mapped: true,
		},
		Items: map[string]legacyalbum.StateItem{},
	}
	rawState, _ := json.Marshal(st)
	writeFile(t, e.statePath("dafeyu"), rawState)

	var mu sync.Mutex
	var writes []string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			mu.Lock()
			writes = append(writes, r.Method+" "+r.URL.Path)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/me":
			io.WriteString(w, `{"data":{"identity":{"type":"admin","manager_id":"local-album-manager","space_ids":["local-space"]},"characters":[{"character_id":"ch1","space_id":"local-space","display_name":"dafeyu","revision":1,"album_id":"al1","album_revision":2,"mode":"standalone","timezone":"Asia/Shanghai"}],"bindings":[],"next_cursor":""}}`)
		case "/v2/characters/ch1/album":
			io.WriteString(w, `{"data":{"character_id":"ch1","album_id":"al1","name":"dafeyu","mode":"standalone","timezone":"Asia/Shanghai","revision":2,"configured":{"sharing":{"enabled":false},"generation":{"agent_enabled":true}}}}`)
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"error":{"code":"not_found"}}`)
		}
	}))
	defer fake.Close()

	code, out, _ := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", fake.URL, "--json")
	prev := parsePreview(t, out)
	if code != 0 || prev.CanApply || prev.Target == nil || !hasBlockerPrefix(prev.Target.Blockers, "generation_enabled") {
		t.Fatalf("preview should block generation_enabled: code=%d target=%+v", code, prev.Target)
	}
	before := append([]byte(nil), rawState...)
	beforeCounts := e.dbCounts()
	code, _, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", fake.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 1 || !strings.Contains(errOut, "generation_enabled") {
		t.Fatalf("apply should refuse generation_enabled: code=%d stderr=%s", code, errOut)
	}
	mu.Lock()
	gotWrites := append([]string(nil), writes...)
	mu.Unlock()
	if len(gotWrites) != 0 {
		t.Fatalf("write requests on blocked append: %v", gotWrites)
	}
	afterState, _ := stateBytesOrNil(t, e, "dafeyu")
	if !bytes.Equal(before, afterState) {
		t.Fatal("state changed on generation_enabled refusal")
	}
	if got := e.dbCounts(); got["assets"] != beforeCounts["assets"] || got["operations"] != beforeCounts["operations"] {
		t.Fatalf("db changed: before=%v after=%v", beforeCounts, got)
	}
}

// ---------- C · reference and disabled markers ----------

func TestPlanPurposeAndEnabledMarkers(t *testing.T) {
	root := t.TempDir()
	assets := filepath.Join(root, "assets")
	writeFile(t, filepath.Join(assets, "home/day/a.png"), makePNG(31))
	items := []map[string]any{
		{"id": "ref_purpose", "rel_path": "home/day/a.png", "activity": "参考图", "media_type": "image", "purpose": "reference"},
		{"id": "disabled_explicit", "rel_path": "home/day/a.png", "activity": "停用", "media_type": "image", "enabled": false},
		{"id": "enabled_true", "rel_path": "home/day/a.png", "activity": "正常显式启用", "media_type": "image", "enabled": true},
		{"id": "enabled_absent", "rel_path": "home/day/a.png", "activity": "正常缺省", "media_type": "image"},
		{"id": "conflict_purpose_mode", "rel_path": "home/day/a.png", "activity": "矛盾一", "media_type": "image", "purpose": "daily", "mode": "try_on"},
		{"id": "ambiguous_purpose", "rel_path": "home/day/a.png", "activity": "不明一", "media_type": "image", "purpose": "poster"},
		{"id": "ambiguous_purpose_type", "rel_path": "home/day/a.png", "activity": "不明二", "media_type": "image", "purpose": 123},
		{"id": "ambiguous_mode", "rel_path": "home/day/a.png", "activity": "不明三", "media_type": "image", "mode": "panorama"},
		{"id": "ambiguous_enabled_string", "rel_path": "home/day/a.png", "activity": "不明四", "media_type": "image", "enabled": "false"},
		{"id": "ambiguous_enabled_null", "rel_path": "home/day/a.png", "activity": "不明五", "media_type": "image", "enabled": nil},
		{"id": "legacy_disabled_flag", "rel_path": "home/day/a.png", "activity": "停用二", "media_type": "image", "disabled": true},
		{"id": "legacy_reference_flag", "rel_path": "home/day/a.png", "activity": "参考二", "media_type": "image", "reference": true},
		{"id": "legacy_reference_kind", "rel_path": "home/day/a.png", "activity": "参考三", "media_type": "image", "reference_kind": "scene"},
		{"id": "legacy_status_archived", "rel_path": "home/day/a.png", "activity": "停用三", "media_type": "image", "status": "archived"},
	}
	tryOn := []map[string]any{
		{"id": "conflict_container", "rel_path": "home/day/a.png", "activity": "矛盾二", "media_type": "image", "purpose": "daily"},
		{"id": "try_ref_mode", "rel_path": "home/day/a.png", "activity": "试穿参考", "media_type": "image", "mode": "reference"},
		{"id": "try_ref_purpose", "rel_path": "home/day/a.png", "activity": "试穿参考二", "media_type": "image", "purpose": "reference"},
		{"id": "try_disabled", "rel_path": "home/day/a.png", "activity": "试穿停用", "mode": "try_on", "outfit": "floral", "media_type": "image", "enabled": false},
		{"id": "try_normal", "rel_path": "home/day/a.png", "activity": "试穿正常", "mode": "try_on", "outfit": "floral", "media_type": "image", "tags": []string{"mirror", "try_on"}},
		{"id": "try_legacy_no_mode", "rel_path": "home/day/a.png", "activity": "试穿缺省模式", "outfit": "floral", "media_type": "image"},
	}
	writeFile(t, filepath.Join(assets, "manifest.json"), manifestBytes(t, items, tryOn))
	plan := legacyalbum.BuildCharacterPlan(&config.ServiceConfig{
		Characters:     map[string]config.CharacterSettings{"dafeyu": {AssetsDir: assets, Timezone: "Asia/Shanghai"}},
		CharacterOrder: []string{"dafeyu"},
	}, "dafeyu")
	if !plan.ManifestValid || plan.ManifestEmpty || plan.EntryCount != len(items)+len(tryOn) {
		t.Fatalf("manifest flags unexpected: valid=%v empty=%v entries=%d", plan.ManifestValid, plan.ManifestEmpty, plan.EntryCount)
	}
	byID := map[string]legacyalbum.ItemPlan{}
	for _, it := range plan.Items {
		byID[it.ItemID] = it
	}
	check := func(id, status, reason, purpose string) {
		t.Helper()
		it, ok := byID[id]
		if !ok {
			t.Fatalf("missing item %s", id)
		}
		if it.Status != status || (reason != "" && it.Reason != reason) || (purpose != "" && it.Purpose != purpose) {
			t.Fatalf("%s = %s/%s/%s want %s/%s/%s", id, it.Status, it.Reason, it.Purpose, status, reason, purpose)
		}
	}
	check("ref_purpose", legacyalbum.StatusExcluded, "reference_item", "")
	check("disabled_explicit", legacyalbum.StatusExcluded, "disabled_item", "")
	check("enabled_true", legacyalbum.StatusReady, "", "daily")
	check("enabled_absent", legacyalbum.StatusReady, "", "daily")
	check("conflict_purpose_mode", legacyalbum.StatusPending, "purpose_conflict", "")
	check("conflict_container", legacyalbum.StatusPending, "purpose_conflict", "")
	check("ambiguous_purpose", legacyalbum.StatusPending, "ambiguous_purpose", "")
	check("ambiguous_purpose_type", legacyalbum.StatusPending, "ambiguous_purpose", "")
	check("ambiguous_mode", legacyalbum.StatusPending, "ambiguous_mode", "")
	check("ambiguous_enabled_string", legacyalbum.StatusPending, "ambiguous_enabled", "")
	check("ambiguous_enabled_null", legacyalbum.StatusPending, "ambiguous_enabled", "")
	check("legacy_disabled_flag", legacyalbum.StatusExcluded, "disabled_item", "")
	check("legacy_reference_flag", legacyalbum.StatusExcluded, "reference_item", "")
	check("legacy_reference_kind", legacyalbum.StatusExcluded, "reference_item", "")
	check("legacy_status_archived", legacyalbum.StatusExcluded, "disabled_item", "")
	check("try_ref_mode", legacyalbum.StatusExcluded, "reference_item", "")
	check("try_ref_purpose", legacyalbum.StatusExcluded, "reference_item", "")
	check("try_disabled", legacyalbum.StatusExcluded, "disabled_item", "")
	check("try_normal", legacyalbum.StatusReady, "", "try_on")
	check("try_legacy_no_mode", legacyalbum.StatusReady, "", "try_on")
	if plan.DailyReady != 2 || plan.TryOnReady != 2 || plan.Excluded != 9 || plan.Pending != 7 || plan.Rejected != 0 {
		t.Fatalf("counts daily=%d try_on=%d excluded=%d pending=%d rejected=%d", plan.DailyReady, plan.TryOnReady, plan.Excluded, plan.Pending, plan.Rejected)
	}
}

func TestMarkerItemsApplyIntegration(t *testing.T) {
	t.Run("reference_only_zero_import_no_false_success", func(t *testing.T) {
		root := t.TempDir()
		assets := filepath.Join(root, "assets")
		writeFile(t, filepath.Join(assets, "home/day/a.png"), makePNG(31))
		writeManifestItems(t, assets, []map[string]any{
			{"id": "a", "rel_path": "home/day/a.png", "purpose": "reference", "activity": "参考图", "media_type": "image"},
		}, nil)
		e := startEnv(t, map[string]string{"dafeyu": assets})
		cs, rec := recordingCore(t, e.srv.Handler())
		code, out, _ := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json")
		prev := parsePreview(t, out)
		if code != 0 || prev.CanApply || prev.Plan == nil || prev.Plan.Excluded != 1 || prev.Plan.DailyReady != 0 {
			t.Fatalf("reference item preview: code=%d plan=%+v can_apply=%v", code, prev.Plan, prev.CanApply)
		}
		if prev.Plan.Items[0].Status != legacyalbum.StatusExcluded || prev.Plan.Items[0].Reason != "reference_item" {
			t.Fatalf("item classification: %+v", prev.Plan.Items[0])
		}
		code, _, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
		if code != 1 || !strings.Contains(errOut, "没有可导入条目") {
			t.Fatalf("reference-only apply should refuse: code=%d stderr=%s", code, errOut)
		}
		if rec.writeCount() != 0 {
			t.Fatalf("reference-only wrote business routes: %v", rec.writes)
		}
		assertZero(t, e.dbCounts())
		e.assertNoLocalUpgradeArtifacts()
	})

	t.Run("disabled_only_zero_import_no_false_success", func(t *testing.T) {
		root := t.TempDir()
		assets := filepath.Join(root, "assets")
		writeFile(t, filepath.Join(assets, "home/day/a.png"), makePNG(32))
		writeManifestItems(t, assets, []map[string]any{
			{"id": "a", "rel_path": "home/day/a.png", "enabled": false, "activity": "停用图", "media_type": "image"},
		}, nil)
		e := startEnv(t, map[string]string{"dafeyu": assets})
		cs, rec := recordingCore(t, e.srv.Handler())
		code, out, _ := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json")
		prev := parsePreview(t, out)
		if code != 0 || prev.CanApply || prev.Plan == nil || prev.Plan.Excluded != 1 || prev.Plan.DailyReady != 0 {
			t.Fatalf("disabled item preview: code=%d plan=%+v", code, prev.Plan)
		}
		code, _, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
		if code != 1 || !strings.Contains(errOut, "没有可导入条目") {
			t.Fatalf("disabled-only apply should refuse: code=%d stderr=%s", code, errOut)
		}
		if rec.writeCount() != 0 {
			t.Fatalf("disabled-only wrote business routes: %v", rec.writes)
		}
		assertZero(t, e.dbCounts())
		e.assertNoLocalUpgradeArtifacts()
	})

	t.Run("mixed_list_imports_only_valid_items", func(t *testing.T) {
		root := t.TempDir()
		assets := filepath.Join(root, "assets")
		writeFile(t, filepath.Join(assets, "home/day/ok.png"), makePNG(33))
		writeFile(t, filepath.Join(assets, "home/day/ref.png"), makePNG(34))
		writeFile(t, filepath.Join(assets, "home/day/dis.png"), makePNG(35))
		writeFile(t, filepath.Join(assets, "home/day/conf.png"), makePNG(36))
		writeFile(t, filepath.Join(assets, "try_on/ok_try.png"), makePNG(37))
		writeFile(t, filepath.Join(assets, "try_on/ref_try.png"), makePNG(38))
		items := []map[string]any{
			{"id": "ok", "rel_path": "home/day/ok.png", "media_type": "image", "activity": "正常日常。"},
			{"id": "ref", "rel_path": "home/day/ref.png", "media_type": "image", "purpose": "reference", "activity": "参考图。"},
			{"id": "dis", "rel_path": "home/day/dis.png", "media_type": "image", "enabled": false, "activity": "停用图。"},
			{"id": "conf", "rel_path": "home/day/conf.png", "media_type": "image", "purpose": "daily", "mode": "try_on", "activity": "用途矛盾。"},
		}
		tryOn := []map[string]any{
			{"id": "ok_try", "rel_path": "try_on/ok_try.png", "media_type": "image", "mode": "try_on", "outfit": "floral", "activity": "正常试穿。"},
			{"id": "ref_try", "rel_path": "try_on/ref_try.png", "media_type": "image", "purpose": "reference", "activity": "试穿参考。"},
		}
		writeManifestItems(t, assets, items, tryOn)
		e := startEnv(t, map[string]string{"dafeyu": assets})
		cs, rec := recordingCore(t, e.srv.Handler())
		code, out, _ := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json")
		prev := parsePreview(t, out)
		if code != 0 || !prev.CanApply || prev.Plan == nil {
			t.Fatalf("mixed preview: code=%d can_apply=%v", code, prev.CanApply)
		}
		if prev.Plan.DailyReady != 1 || prev.Plan.TryOnReady != 1 || prev.Plan.Excluded != 3 || prev.Plan.Pending != 1 {
			t.Fatalf("mixed plan counts: %+v", prev.Plan)
		}
		code, out, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
		if code != 2 {
			t.Fatalf("mixed apply with pending conflict should exit 2: code=%d stderr=%s out=%s", code, errOut, out)
		}
		var res legacyalbum.ApplyResult
		_ = json.Unmarshal([]byte(out), &res)
		if res.Complete || res.Status != "incomplete" || res.Created != 2 || res.Pending != 1 || res.Excluded != 3 {
			t.Fatalf("mixed apply result: %+v", res)
		}
		r07 := 0
		rec.mu.Lock()
		for _, w := range rec.writes {
			if strings.HasSuffix(w, "/photo-versions") {
				r07++
			}
		}
		rec.mu.Unlock()
		if r07 != 2 {
			t.Fatalf("R07 requests=%d want 2 (writes=%v)", r07, rec.writes)
		}
		if got := e.dbCounts(); got["assets"] != 2 || got["characters"] != 1 {
			t.Fatalf("db counts=%v", got)
		}
		client := e.client()
		all := searchAll(t, client, res.Target.AlbumID)
		if len(all) != 2 {
			t.Fatalf("visible assets=%d want 2: %+v", len(all), all)
		}
		for _, it := range all {
			if strings.Contains(it.VisualSummary, "参考") || strings.Contains(it.VisualSummary, "停用") || strings.Contains(it.VisualSummary, "矛盾") {
				t.Fatalf("forbidden item imported: %+v", it)
			}
		}
		daily, err := client.Search(context.Background(), res.Target.AlbumID, legacyalbum.SearchRequest{Purpose: "daily", History: "any", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(daily.Items) != 1 || daily.Items[0].VisualSummary != "正常日常。" {
			t.Fatalf("daily purpose wrong: %+v", daily.Items)
		}
		tryResp, err := client.Search(context.Background(), res.Target.AlbumID, legacyalbum.SearchRequest{Purpose: "try_on", History: "any", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(tryResp.Items) != 1 || tryResp.Items[0].VisualSummary != "正常试穿。" {
			t.Fatalf("try_on purpose wrong: %+v", tryResp.Items)
		}
		st := e.loadState("dafeyu")
		if len(st.Items) != 2 {
			t.Fatalf("state imported items=%d want 2: %+v", len(st.Items), st.Items)
		}

		// Resolve the pending conflict and rerun: completes without duplicates.
		writeManifestItems(t, assets, []map[string]any{
			{"id": "ok", "rel_path": "home/day/ok.png", "media_type": "image", "activity": "正常日常。"},
			{"id": "ref", "rel_path": "home/day/ref.png", "media_type": "image", "purpose": "reference", "activity": "参考图。"},
			{"id": "dis", "rel_path": "home/day/dis.png", "media_type": "image", "enabled": false, "activity": "停用图。"},
			{"id": "conf", "rel_path": "home/day/conf.png", "media_type": "image", "category": "x", "activity": "用途确认后。"},
		}, tryOn)
		// conf still has no summary? it has activity; now plain daily entry.
		code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
		if code != 0 {
			t.Fatalf("resolved rerun failed: %d %s %s", code, errOut, out)
		}
		res = legacyalbum.ApplyResult{}
		_ = json.Unmarshal([]byte(out), &res)
		if !res.Complete || res.Created != 1 || res.Replayed != 2 {
			t.Fatalf("resolved rerun result: %+v", res)
		}
		if got := e.dbCounts(); got["assets"] != 3 {
			t.Fatalf("assets after rerun=%v", got)
		}
	})
}

// ---------- D · manifest validity and no false success ----------

func TestManifestValidityMatrix(t *testing.T) {
	cases := []struct {
		name        string
		write       func(t *testing.T, manifestPath string)
		readable    bool
		valid       bool
		empty       bool
		previewCode int
		applyMsg    string
	}{
		{
			name: "missing",
			write: func(t *testing.T, p string) {
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
			},
			readable: false, valid: false, empty: false, previewCode: 1, applyMsg: "不可读",
		},
		{
			name: "truncated_object", write: func(t *testing.T, p string) { writeFile(t, p, []byte("{")) },
			readable: true, valid: false, previewCode: 1, applyMsg: "损坏或结构非法",
		},
		{
			name: "array_top_level", write: func(t *testing.T, p string) { writeFile(t, p, []byte("[]")) },
			readable: true, valid: false, previewCode: 1, applyMsg: "损坏或结构非法",
		},
		{
			name: "null_top_level", write: func(t *testing.T, p string) { writeFile(t, p, []byte("null")) },
			readable: true, valid: false, previewCode: 1, applyMsg: "损坏或结构非法",
		},
		{
			name: "items_wrong_type", write: func(t *testing.T, p string) { writeFile(t, p, []byte(`{"items":"x"}`)) },
			readable: true, valid: false, previewCode: 1, applyMsg: "损坏或结构非法",
		},
		{
			name: "empty_object", write: func(t *testing.T, p string) { writeFile(t, p, []byte("{}")) },
			readable: true, valid: true, empty: true, previewCode: 0, applyMsg: "无需迁移",
		},
		{
			name: "empty_items", write: func(t *testing.T, p string) { writeFile(t, p, []byte(`{"version":"1.0","items":[]}`)) },
			readable: true, valid: true, empty: true, previewCode: 0, applyMsg: "无需迁移",
		},
		{
			name: "both_empty", write: func(t *testing.T, p string) {
				writeFile(t, p, []byte(`{"version":"1.0","items":[],"try_on_items":[]}`))
			},
			readable: true, valid: true, empty: true, previewCode: 0, applyMsg: "无需迁移",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			assets := filepath.Join(root, "assets")
			writeFile(t, filepath.Join(assets, "home/day/a.png"), makePNG(31))
			writeFile(t, filepath.Join(assets, "manifest.json"), manifestBytes(t, []map[string]any{
				{"id": "a", "rel_path": "home/day/a.png", "media_type": "image", "activity": "正常。"},
			}, nil))
			c.write(t, filepath.Join(assets, "manifest.json"))
			e := startEnv(t, map[string]string{"dafeyu": assets})

			// probe reports the same manifest state without writing.
			code, out, errOut := runCLI(t, "probe", "--config", e.cfgPath, "--base-url", e.ts.URL, "--json")
			if code != 0 {
				t.Fatalf("probe code=%d stderr=%s", code, errOut)
			}
			var probeOut legacyalbum.ProbeOutput
			if err := json.Unmarshal([]byte(out), &probeOut); err != nil || len(probeOut.Plans) != 1 {
				t.Fatalf("probe decode: %v %s", err, out)
			}
			pp := probeOut.Plans[0]
			if pp.ManifestReadable != c.readable || pp.ManifestValid != c.valid || pp.ManifestEmpty != c.empty {
				t.Fatalf("probe manifest flags readable=%v valid=%v empty=%v want %v/%v/%v risks=%v",
					pp.ManifestReadable, pp.ManifestValid, pp.ManifestEmpty, c.readable, c.valid, c.empty, pp.Risks)
			}

			cs, rec := recordingCore(t, e.srv.Handler())
			code, out, _ = runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json")
			if code != c.previewCode {
				t.Fatalf("preview code=%d want %d out=%s", code, c.previewCode, out)
			}
			prev := parsePreview(t, out)
			if prev.CanApply {
				t.Fatalf("preview must not be applicable: %+v", prev)
			}
			if c.empty && !strings.Contains(out, "无需迁移") {
				t.Fatalf("empty manifest preview should mention 无需迁移: %s", out)
			}

			code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
			if code != 1 || !strings.Contains(errOut, c.applyMsg) {
				t.Fatalf("apply should refuse: code=%d stderr=%s", code, errOut)
			}
			if rec.writeCount() != 0 {
				t.Fatalf("R02/R03/R07 written: %v", rec.writes)
			}
			assertZero(t, e.dbCounts())
			e.assertNoLocalUpgradeArtifacts()
		})
	}
}

func TestPreviewInvalidatedAndVerifyConsistency(t *testing.T) {
	e, assets := simpleEnv(t, 1)
	// Preview is clean, then the manifest breaks before apply.
	code, out, _ := runCLI(t, "preview", "--config", e.cfgPath, "--base-url", e.ts.URL, "--json")
	if code != 0 || !parsePreview(t, out).CanApply {
		t.Fatalf("initial preview should be applicable: %s", out)
	}
	manifestPath := filepath.Join(assets, "manifest.json")
	writeFile(t, manifestPath, []byte("{"))
	cs, rec := recordingCore(t, e.srv.Handler())
	code, _, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 1 || !strings.Contains(errOut, "损坏或结构非法") {
		t.Fatalf("apply after invalidation: code=%d stderr=%s", code, errOut)
	}
	if rec.writeCount() != 0 {
		t.Fatalf("invalidated apply wrote: %v", rec.writes)
	}
	assertZero(t, e.dbCounts())
	e.assertNoLocalUpgradeArtifacts()

	// Restore and complete a real apply.
	writeManifestItems(t, assets, []map[string]any{
		{"id": "a", "rel_path": "home/day/a.png", "media_type": "image", "activity": "她在书桌旁第a张。"},
	}, nil)
	code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("valid apply failed: %d %s %s", code, errOut, out)
	}
	beforeState, _ := stateBytesOrNil(t, e, "dafeyu")
	beforeCounts := e.dbCounts()

	// Corrupt manifest after a completed apply: apply and verify agree, no writes.
	writeFile(t, manifestPath, []byte("{"))
	cs2, rec2 := recordingCore(t, e.srv.Handler())
	code, out, _ = runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs2.URL, "--json")
	if code != 1 || parsePreview(t, out).CanApply {
		t.Fatalf("preview on corrupt manifest: code=%d out=%s", code, out)
	}
	code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs2.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 1 || !strings.Contains(errOut, "损坏或结构非法") {
		t.Fatalf("apply on corrupt manifest: code=%d stderr=%s", code, errOut)
	}
	if rec2.writeCount() != 0 {
		t.Fatalf("apply on corrupt manifest wrote: %v", rec2.writes)
	}
	if got := e.dbCounts(); got["assets"] != beforeCounts["assets"] || got["operations"] != beforeCounts["operations"] || got["characters"] != beforeCounts["characters"] {
		t.Fatalf("db changed: before=%v after=%v", beforeCounts, got)
	}
	afterState, _ := stateBytesOrNil(t, e, "dafeyu")
	if !bytes.Equal(beforeState, afterState) {
		t.Fatal("mapping file overwritten on invalid manifest")
	}
	code, out, _ = runCLI(t, "verify", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--json")
	var ver legacyalbum.VerifyResult
	_ = json.Unmarshal([]byte(out), &ver)
	if code != 1 || ver.OK || !containsStr(ver.Issues, "manifest_invalid") {
		t.Fatalf("verify on corrupt manifest: code=%d ver=%+v", code, ver)
	}

	// Empty manifest after completed apply: verify/apply also refuse.
	writeFile(t, manifestPath, []byte("{}"))
	code, out, _ = runCLI(t, "verify", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--json")
	ver = legacyalbum.VerifyResult{}
	_ = json.Unmarshal([]byte(out), &ver)
	if code != 1 || ver.OK || !containsStr(ver.Issues, "manifest_empty") {
		t.Fatalf("verify on empty manifest: code=%d ver=%+v", code, ver)
	}
	code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs2.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 1 || !strings.Contains(errOut, "无需迁移") {
		t.Fatalf("apply on empty manifest: code=%d stderr=%s", code, errOut)
	}
	if rec2.writeCount() != 0 {
		t.Fatalf("apply on empty manifest wrote: %v", rec2.writes)
	}
	afterEmptyState, _ := stateBytesOrNil(t, e, "dafeyu")
	if !bytes.Equal(beforeState, afterEmptyState) {
		t.Fatal("mapping file overwritten on empty manifest")
	}

	// Restored manifest verifies clean again.
	writeManifestItems(t, assets, []map[string]any{
		{"id": "a", "rel_path": "home/day/a.png", "media_type": "image", "activity": "她在书桌旁第a张。"},
	}, nil)
	code, out, errOut = runCLI(t, "verify", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--json")
	if code != 0 || !strings.Contains(out, `"ok": true`) {
		t.Fatalf("verify after restore failed: code=%d out=%s stderr=%s", code, out, errOut)
	}
}

func TestPartialSuccessPendingRepairAndBadState(t *testing.T) {
	root := t.TempDir()
	assets := filepath.Join(root, "assets")
	writeFile(t, filepath.Join(assets, "home/day/a.png"), makePNG(31))
	writeManifestItems(t, assets, []map[string]any{
		{"id": "a", "rel_path": "home/day/a.png", "media_type": "image", "activity": "她在书桌旁。"},
		{"id": "b", "rel_path": "home/day/b.png", "media_type": "image", "activity": "她站在窗边。"},
	}, nil)
	e := startEnv(t, map[string]string{"dafeyu": assets})
	code, out, errOut := runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 2 {
		t.Fatalf("partial apply should exit 2: code=%d stderr=%s out=%s", code, errOut, out)
	}
	var res legacyalbum.ApplyResult
	_ = json.Unmarshal([]byte(out), &res)
	if res.Complete || res.Status != "incomplete" || res.Created != 1 || res.Pending != 1 {
		t.Fatalf("partial result: %+v", res)
	}
	if got := e.dbCounts(); got["assets"] != 1 {
		t.Fatalf("partial assets=%v", got)
	}
	code, out, _ = runCLI(t, "verify", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--json")
	if code != 1 || !strings.Contains(out, "pending_item:b:missing_file") || !strings.Contains(out, "plan_incomplete:pending=1") {
		t.Fatalf("verify should locate pending b: code=%d out=%s", code, out)
	}
	goodState, _ := stateBytesOrNil(t, e, "dafeyu")
	beforeCounts := e.dbCounts()

	// Corrupted mapping: apply/verify refuse, zero writes, no overwrite.
	writeFile(t, e.statePath("dafeyu"), []byte("{"))
	cs, rec := recordingCore(t, e.srv.Handler())
	code, out, _ = runCLI(t, "preview", "--config", e.cfgPath, "--base-url", cs.URL, "--json")
	if code != 0 || parsePreview(t, out).CanApply {
		t.Fatalf("preview on bad state should be blocked: code=%d out=%s", code, out)
	}
	code, _, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", cs.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 1 || !strings.Contains(errOut, "invalid") {
		t.Fatalf("apply on bad state: code=%d stderr=%s", code, errOut)
	}
	if rec.writeCount() != 0 {
		t.Fatalf("bad state apply wrote: %v", rec.writes)
	}
	if got := e.dbCounts(); got["assets"] != beforeCounts["assets"] || got["operations"] != beforeCounts["operations"] {
		t.Fatalf("bad state changed db: before=%v after=%v", beforeCounts, got)
	}
	if raw, _ := stateBytesOrNil(t, e, "dafeyu"); string(raw) != "{" {
		t.Fatalf("corrupt state overwritten: %q", raw)
	}
	code, _, _ = runCLI(t, "verify", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--json")
	if code != 1 {
		t.Fatalf("verify on bad state should exit 1")
	}

	// Restore mapping, fix the missing file, rerun to completion.
	writeFile(t, e.statePath("dafeyu"), goodState)
	writeFile(t, filepath.Join(assets, "home/day/b.png"), makePNG(32))
	code, out, errOut = runCLI(t, "apply", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--confirm", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("repair apply failed: %d %s %s", code, errOut, out)
	}
	res = legacyalbum.ApplyResult{}
	_ = json.Unmarshal([]byte(out), &res)
	if !res.Complete || res.Created != 1 || res.Replayed != 1 {
		t.Fatalf("repair result: %+v", res)
	}
	if got := e.dbCounts(); got["assets"] != 2 {
		t.Fatalf("repaired assets=%v", got)
	}
	code, out, errOut = runCLI(t, "verify", "--config", e.cfgPath, "--base-url", e.ts.URL, "--character", "dafeyu", "--json")
	if code != 0 {
		t.Fatalf("verify after repair failed: %d %s %s", code, errOut, out)
	}
}
