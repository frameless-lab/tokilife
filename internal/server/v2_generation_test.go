package server

// V1.2 slice 4 tests: generation requests (R14), recovery lookup (R15), admin
// decisions (R16) and the G01–G06 in-process execution engine. Everything runs
// through the real Core assembly with a temporary seven-table database, a
// controllable clock and a counting mock provider channel. No real paid image
// provider is ever contacted.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/v2store"
)

func mustMs(t *testing.T, rfc3339 string) int64 {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.UnixMilli()
}

type mockGenChannel struct {
	mu            sync.Mutex
	ref           string
	model         string
	units         int64
	estimateKnown bool
	ready         bool
	submitCalls   int
	pollCalls     int
	submitKeys    []string
	pollKeys      []string
	submitFn      func(req generationSubmitRequest) generationSubmitResult
	pollFn        func(jobID, dispatchKey string) generationPollResult
}

func newMockGenChannel(ref string) *mockGenChannel {
	return &mockGenChannel{
		ref: ref, model: "mock-image-v1", units: 1200, estimateKnown: true, ready: true,
		submitFn: func(req generationSubmitRequest) generationSubmitResult {
			return generationSubmitResult{Kind: genResultUnknown, Reason: "mock_timeout"}
		},
		pollFn: func(jobID, dispatchKey string) generationPollResult {
			return generationPollResult{Kind: "unknown", Reason: "mock_poll_timeout"}
		},
	}
}

func (m *mockGenChannel) ProviderRef() string { return m.ref }
func (m *mockGenChannel) Model() string       { return m.model }
func (m *mockGenChannel) ModelFor(ref string) string {
	if ref == m.ref {
		return m.model
	}
	return ""
}
func (m *mockGenChannel) Ready(ref string) bool {
	if ref != m.ref {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ready
}
func (m *mockGenChannel) setReady(v bool) {
	m.mu.Lock()
	m.ready = v
	m.mu.Unlock()
}
func (m *mockGenChannel) setQuote(units int64, known bool) {
	m.mu.Lock()
	m.units = units
	m.estimateKnown = known
	m.mu.Unlock()
}
func (m *mockGenChannel) setModel(model string) {
	m.mu.Lock()
	m.model = model
	m.mu.Unlock()
}
func (m *mockGenChannel) Estimate(_ context.Context, ref string, _ generationSubmitRequest) generationEstimate {
	if ref != m.ref {
		return generationEstimate{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.estimateKnown {
		return generationEstimate{}
	}
	return generationEstimate{Units: m.units, Known: true}
}
func (m *mockGenChannel) Submit(_ context.Context, ref string, req generationSubmitRequest) generationSubmitResult {
	m.mu.Lock()
	m.submitCalls++
	m.submitKeys = append(m.submitKeys, req.DispatchKey)
	fn := m.submitFn
	m.mu.Unlock()
	if ref != m.ref || fn == nil {
		return generationSubmitResult{Kind: genResultUnknown, Reason: "mock_unavailable"}
	}
	return fn(req)
}
func (m *mockGenChannel) Poll(_ context.Context, ref, jobID, dispatchKey string) generationPollResult {
	m.mu.Lock()
	m.pollCalls++
	m.pollKeys = append(m.pollKeys, jobID+"|"+dispatchKey)
	fn := m.pollFn
	m.mu.Unlock()
	if ref != m.ref || fn == nil {
		return generationPollResult{Kind: "unknown", Reason: "mock_unavailable"}
	}
	return fn(jobID, dispatchKey)
}
func (m *mockGenChannel) submits() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.submitCalls
}
func (m *mockGenChannel) setSubmit(fn func(req generationSubmitRequest) generationSubmitResult) {
	m.mu.Lock()
	m.submitFn = fn
	m.mu.Unlock()
}
func (m *mockGenChannel) setPoll(fn func(jobID, dispatchKey string) generationPollResult) {
	m.mu.Lock()
	m.pollFn = fn
	m.mu.Unlock()
}

func genAlbumBody(agentEnabled, sharingEnabled bool, maxCount, minIntervalMin int, maxUnits int, provider string, consent bool) map[string]any {
	gen := map[string]any{
		"agent_enabled": agentEnabled, "preset": "custom",
		"max_daily_count": maxCount, "min_interval_minutes": minIntervalMin, "max_daily_units": maxUnits,
		"provider_profile_id": provider,
	}
	if consent {
		gen["consent"] = map[string]any{
			"accepted": true, "notice_version": "notice-v1",
			"reference_scope": "character,outfit,scene_camera,style_anchor",
		}
	}
	return map[string]any{
		"mode": "standalone", "timezone": "Asia/Shanghai", "name": "",
		"sharing": map[string]any{
			"enabled": sharingEnabled, "daily_limit": 5, "daily_window_minutes": 60,
			"try_on_limit": 5, "try_on_window_minutes": 60,
		},
		"generation": gen,
	}
}

type genTestCtx struct {
	e        *v2TestEnv
	clock    *atomic.Int64
	cid      string
	albumID  string
	mock     *mockGenChannel
	binding  string
	provider string
}

func setupGenCtx(t *testing.T, startMs int64) *genTestCtx {
	t.Helper()
	e := setupV2Env(t)
	e.srv.v2.genManual.Store(true)
	clock := useFakeClock(e, startMs)
	g := &genTestCtx{e: e, clock: clock, provider: "mock1"}
	g.mock = newMockGenChannel("mock1")
	e.srv.v2.setGenChannel("mock1", g.mock)
	g.cid, g.albumID = g.createGenAlbum(tokOwnerA, "gen-album", genAlbumBody(true, true, 5, 5, 100000, "mock1", true))
	grants := []map[string]any{{"album_id": g.albumID, "scopes": `["read","request_image"]`, "is_default": true}}
	g.binding, _ = e.bindHostVia(tokOwnerA, "gen-bind", grants)
	return g
}

func (g *genTestCtx) setPollTiming(interval, maxMs int64) {
	g.e.srv.v2.updateGenConfig(func(cfg *generationConfig) {
		cfg.PollIntervalMs = interval
		cfg.PollMaxMs = maxMs
	})
}

func (g *genTestCtx) createGenAlbum(adminToken, key string, body map[string]any) (string, string) {
	g.e.t.Helper()
	resp, out := g.e.do("POST", "/v2/characters", adminToken, key+"-char", map[string]any{"display_name": "小绿"})
	cid := g.e.data(resp, out)["character_id"].(string)
	req := g.e.albumRequest("PUT", "/v2/characters/"+cid+"/album", adminToken, key+"-album", body)
	req.Header.Set("If-None-Match", "*")
	resp2, out2 := g.e.doReq(req)
	albumID := g.e.data(resp2, out2)["album_id"].(string)
	return cid, albumID
}

func (g *genTestCtx) uploadRef(prefix string, imgRGB byte, fields map[string]any) string {
	g.e.t.Helper()
	img := makePNGFor(g.e.t, 16, 16, imgRGB, imgRGB+1, imgRGB+2)
	f := map[string]any{
		"source_ref": "ref:" + prefix, "purpose": "reference",
		"sha256": sha256HexBytes(img), "visual_summary": "参考 " + prefix,
	}
	for k, v := range fields {
		f[k] = v
	}
	resp, out := g.e.uploadPath("/v2/albums/"+g.albumID+"/photo-versions", tokOwnerA, "ref-"+g.albumID+"-"+prefix, f, img)
	if resp.StatusCode != 201 {
		g.e.t.Fatalf("upload reference %s = %d %v", prefix, resp.StatusCode, out)
	}
	return g.e.data(resp, out)["version_id"].(string)
}

func TestW3HStudioGenerationReferences(t *testing.T) {
	for _, mode := range []string{"legacy", "fresh"} {
		t.Run(mode, func(t *testing.T) {
			g := setupGenCtx(t, genTestStartMs)
			v := g.e.srv.v2
			upload := func(shot, summary, kind string, rgb byte) string {
				fields := map[string]any{"source_ref": "studio:" + shot, "visual_summary": summary}
				if mode == "legacy" || kind == "" {
					fields["purpose"] = "daily"
				} else {
					fields["reference_kind"] = kind
				}
				return g.uploadRef(shot, rgb, fields)
			}
			face := upload("shot_11", "正脸锚图", "face", 11)
			body := upload("shot_12", "全身透明立绘", "character_art", 12)
			daily := upload("shot_13", "午后 · 窗边 · 第一人称自拍", "", 13)
			req := genReqBody("kitchen", "", "", "在厨房煮咖啡")
			if mode == "legacy" {
				if _, out := g.request("before-open", tokHost, req); errCode(out) != "reference_missing" {
					t.Fatalf("unexpected admission before correction: %v", out)
				}
				reopened, err := v2store.Open(v.store.Path())
				if err != nil {
					t.Fatal(err)
				}
				if err := reopened.Close(); err != nil {
					t.Fatal(err)
				}
			}
			resp, out := g.e.do("POST", "/v2/albums/"+g.albumID+"/photos/search", tokHost, "", map[string]any{
				"purpose": "daily", "allow_alternatives": true, "limit": 10,
			})
			items := g.e.data(resp, out)["items"].([]any)
			if len(items) != 1 || items[0].(map[string]any)["version_id"] != daily {
				t.Fatalf("host must see only the daily photo: %v", out)
			}
			resp, out = g.request("after-open", tokHost, req)
			gen202(t, resp, out)
			lease, err := v.genClaimNext()
			if err != nil || lease == nil {
				t.Fatalf("claim: %v %v", lease, err)
			}
			prep, reason, err := v.genPrepareSubmission(lease)
			if err != nil || reason != "" || len(prep.References) != 2 {
				t.Fatalf("read references: %s %v, prep=%v", reason, err, prep)
			}
			want := map[string]string{face: "face", body: "character_art"}
			for _, ref := range prep.References {
				if want[ref.VersionID] != ref.Kind || len(ref.Data) == 0 {
					t.Fatalf("unexpected reference %s %s", ref.VersionID, ref.Kind)
				}
				delete(want, ref.VersionID)
			}
			if _, reason := resolveApprovedReferences(prep.RefRows, "daily", genMust{}, "outfit"); reason != "reference_missing" {
				t.Fatal("outfit-only consent cannot authorize identity references")
			}
		})
	}
}

func (g *genTestCtx) addDefaultRefs() {
	g.uploadRef("face-1", 20, map[string]any{"reference_kind": "face"})
	g.uploadRef("dress01", 30, map[string]any{"reference_kind": "outfit", "outfit_id": "dress01"})
	g.uploadRef("dress02", 40, map[string]any{"reference_kind": "outfit", "outfit_id": "dress02"})
	g.uploadRef("kitchen-cam01", 50, map[string]any{"reference_kind": "scene_camera", "scene_id": "kitchen", "camera_id": "cam01"})
	g.uploadRef("kitchen-cam02", 60, map[string]any{"reference_kind": "scene_camera", "scene_id": "kitchen", "camera_id": "cam02"})
}

func (g *genTestCtx) updateAlbum(key string, body map[string]any) {
	g.e.t.Helper()
	row, err := g.e.srv.v2.store.GetCharacterByAlbum(spaceA, g.albumID)
	if err != nil {
		g.e.t.Fatal(err)
	}
	req := g.e.albumRequest("PUT", "/v2/characters/"+row.CharacterID+"/album", tokOwnerA, key, body)
	req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, row.AlbumRevision))
	resp, out := g.e.doReq(req)
	if resp.StatusCode != 200 {
		g.e.t.Fatalf("update album %s = %d %v", key, resp.StatusCode, out)
	}
}

func genReqBody(scene, outfit, view, intent string) map[string]any {
	must := map[string]any{"scene_tag": scene}
	if outfit != "" {
		must["outfit_id"] = outfit
	}
	if view != "" {
		must["view"] = view
	}
	return map[string]any{"purpose": "daily", "must": must, "visual_intent": intent}
}

func (g *genTestCtx) request(key, token string, body map[string]any) (*http.Response, map[string]any) {
	g.e.t.Helper()
	return g.e.do("POST", "/v2/albums/"+g.albumID+"/generations", token, key, body)
}

func (g *genTestCtx) tick() {
	g.e.t.Helper()
	if err := g.e.srv.v2.runGenerationTick(context.Background()); err != nil {
		g.e.t.Fatalf("runGenerationTick: %v", err)
	}
}

func (g *genTestCtx) genRow(taskID string) *v2store.GenerationRow {
	g.e.t.Helper()
	row, err := g.e.srv.v2.store.GetGenerationInAlbum(spaceA, g.albumID, taskID)
	if err != nil {
		g.e.t.Fatalf("get generation %s: %v", taskID, err)
	}
	return row
}

func (g *genTestCtx) genCount() int {
	g.e.t.Helper()
	var n int
	if err := g.e.srv.v2.store.DB().QueryRow(`SELECT COUNT(*) FROM generations WHERE album_id = ?`, g.albumID).Scan(&n); err != nil {
		g.e.t.Fatal(err)
	}
	return n
}

func (g *genTestCtx) taskItem(taskID string) map[string]any {
	g.e.t.Helper()
	resp, out := g.e.do("GET", "/v2/albums/"+g.albumID+"/generations?task_id="+taskID, tokHost, "", nil)
	if resp.StatusCode != 200 {
		g.e.t.Fatalf("R15 task = %d %v", resp.StatusCode, out)
	}
	items := g.e.data(resp, out)["items"].([]any)
	if len(items) == 0 {
		g.e.t.Fatalf("task %s not listed", taskID)
	}
	return items[0].(map[string]any)
}

func gen202(t *testing.T, resp *http.Response, out map[string]any) map[string]any {
	t.Helper()
	if resp.StatusCode != 202 {
		t.Fatalf("expected 202, got %d %v", resp.StatusCode, out)
	}
	d, ok := out["data"].(map[string]any)
	if !ok {
		t.Fatalf("missing 202 data: %v", out)
	}
	return d
}

var genTestStartMs = mustMsForTest("2026-12-17T15:00:00+08:00")

func mustMsForTest(rfc3339 string) int64 {
	parsed, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		panic(err)
	}
	return parsed.UnixMilli()
}

// --- 授权与输入 ---------------------------------------------------------------

func TestGenerationR14AuthorizationAndInputRefusals(t *testing.T) {
	g := setupGenCtx(t, genTestStartMs)
	g.addDefaultRefs()
	e := g.e

	// Admin and legacy owner credentials never stand in for a trusted host.
	if resp, out := g.request("a-admin", tokOwnerA, genReqBody("kitchen", "dress01", "", "在厨房煮咖啡")); resp.StatusCode != 403 {
		t.Fatalf("admin request = %d %v", resp.StatusCode, out)
	}
	// Unbound host → 403 binding_required.
	if resp, out := g.request("a-unbound", tokHost2, genReqBody("kitchen", "dress01", "", "在厨房煮咖啡")); resp.StatusCode != 403 || errCode(out) != "binding_required" {
		t.Fatalf("unbound host = %d %v", resp.StatusCode, out)
	}
	// Host with a read-only grant cannot request generation.
	e.bindDeliveryHost(tokHost2, tokOwnerA, "readonly-bind", g.albumID)
	if resp, out := g.request("a-ro", tokHost2, genReqBody("kitchen", "dress01", "", "在厨房煮咖啡")); resp.StatusCode != 403 {
		t.Fatalf("read-only host generation = %d %v", resp.StatusCode, out)
	}
	// Cross-space admin token cannot see the album.
	if resp, out := e.do("POST", "/v2/albums/"+g.albumID+"/generations", tokOwnerB, "a-cross", genReqBody("kitchen", "dress01", "", "x")); resp.StatusCode != 403 {
		t.Fatalf("cross-space request = %d %v", resp.StatusCode, out)
	}

	// Input checks: unknown event/trigger fields, missing hard condition or intent are 422.
	bad := []struct {
		name string
		body map[string]any
	}{
		{"unknown-trigger", map[string]any{"must": map[string]any{"scene_tag": "kitchen"}, "visual_intent": "x", "trigger": "auto"}},
		{"unknown-anchor", map[string]any{"must": map[string]any{"scene_tag": "kitchen"}, "visual_intent": "x", "anchor_version_id": "v1"}},
		{"missing-must", map[string]any{"purpose": "daily", "visual_intent": "x"}},
		{"missing-scene", map[string]any{"must": map[string]any{"outfit_id": "dress01"}, "visual_intent": "x"}},
		{"missing-intent", map[string]any{"must": map[string]any{"scene_tag": "kitchen"}}},
		{"blank-intent", map[string]any{"must": map[string]any{"scene_tag": "kitchen"}, "visual_intent": "   "}},
		{"bad-purpose", map[string]any{"purpose": "wallpaper", "must": map[string]any{"scene_tag": "kitchen"}, "visual_intent": "x"}},
		{"tryon-without-outfit", map[string]any{"purpose": "try_on", "must": map[string]any{"scene_tag": "kitchen"}, "visual_intent": "x"}},
		{"unknown-must", map[string]any{"must": map[string]any{"scene_tag": "kitchen", "weather": "sunny"}, "visual_intent": "x"}},
	}
	for i, tc := range bad {
		resp, out := g.request(fmt.Sprintf("a-bad-%d", i), tokHost, tc.body)
		if resp.StatusCode != 422 || errCode(out) != "invalid_argument" {
			t.Fatalf("%s: status=%d out=%v, want 422 invalid_argument", tc.name, resp.StatusCode, out)
		}
	}
	// Missing idempotency key → 400.
	if resp, _ := e.do("POST", "/v2/albums/"+g.albumID+"/generations", tokHost, "", genReqBody("kitchen", "dress01", "", "在厨房煮咖啡")); resp.StatusCode != 400 {
		t.Fatalf("missing key = %d", resp.StatusCode)
	}

	// Rejected business paths never create a task and never call the provider.
	expectReject := func(name, key, token string, body map[string]any, wantStatus int, wantCode string) map[string]any {
		t.Helper()
		before := g.genCount()
		resp, out := g.request(key, token, body)
		if resp.StatusCode != wantStatus || errCode(out) != wantCode {
			t.Fatalf("%s: status=%d out=%v, want %d %s", name, resp.StatusCode, out, wantStatus, wantCode)
		}
		if g.genCount() != before {
			t.Fatalf("%s: rejected request created a task", name)
		}
		if g.mock.submits() != 0 {
			t.Fatalf("%s: provider was called on a rejected request (%d)", name, g.mock.submits())
		}
		return out
	}

	// Reference missing: outfit not approved/present.
	expectReject("reference-missing", "a-ref-missing", tokHost, genReqBody("kitchen", "dress99", "", "穿这件"), 409, "reference_missing")
	// Camera condition without matching approved camera reference.
	bodyCam := genReqBody("kitchen", "dress01", "", "镜头")
	bodyCam["must"].(map[string]any)["camera_id"] = "cam99"
	expectReject("camera-missing", "a-cam-missing", tokHost, bodyCam, 409, "reference_missing")
	// Revoked reference: revoke dress01 then ask again.
	var refRow string
	if err := e.srv.v2.store.DB().QueryRow(`SELECT version_id FROM assets WHERE album_id = ? AND outfit_id = 'dress01' AND purpose = 'reference'`, g.albumID).Scan(&refRow); err != nil {
		t.Fatal(err)
	}
	revReq := e.albumRequest("DELETE", "/v2/albums/"+g.albumID+"/photos/"+refRow, tokOwnerA, "revoke-dress01-"+refRow, nil)
	revReq.Header.Set("If-Match", `"1"`)
	dresp, dout := e.doReq(revReq)
	if dresp.StatusCode != 200 {
		t.Fatalf("revoke reference = %d %v", dresp.StatusCode, dout)
	}
	expectReject("reference-revoked", "a-ref-revoked", tokHost, genReqBody("kitchen", "dress01", "", "穿这件"), 409, "reference_missing")

	// Channel unavailable: the enabled profile's adapter disappears before R14.
	savedMock := e.srv.v2.getGenChannel("mock1")
	e.srv.v2.deleteGenChannel("mock1")
	expectReject("channel-unavailable", "a-chan", tokHost, genReqBody("kitchen", "dress02", "", "在厨房"), 409, "channel_unavailable")
	e.srv.v2.setGenChannel("mock1", savedMock)

	// Estimate unknown: no price quote → refuse before creating.
	g.mock.mu.Lock()
	g.mock.estimateKnown = false
	g.mock.mu.Unlock()
	expectReject("estimate-unknown", "a-est", tokHost, genReqBody("kitchen", "dress02", "", "在厨房"), 409, "estimate_unknown")
	g.mock.mu.Lock()
	g.mock.estimateKnown = true
	g.mock.mu.Unlock()

	// Already available: a suitable current daily photo satisfies the gap.
	img := makePNGFor(t, 16, 16, 9, 9, 9)
	fields := dailyUploadFields(img, "local:kitchen-existing", "厨房里已有的照片")
	fields["scene_tag"] = "kitchen"
	fields["outfit_id"] = "dress02"
	uresp, uout := e.uploadPath("/v2/albums/"+g.albumID+"/photo-versions", tokOwnerA, "a-existing-upload", fields, img)
	if uresp.StatusCode != 201 {
		t.Fatalf("upload existing = %d %v", uresp.StatusCode, uout)
	}
	expectReject("already-available", "a-existing", tokHost, genReqBody("kitchen", "dress02", "", "在厨房"), 409, "already_available")

	// Sharing paused blocks new submissions even though generation is enabled.
	g.updateAlbum("a-pause", genAlbumBody(true, false, 5, 5, 100000, "mock1", true))
	expectReject("sharing-paused", "a-paused", tokHost, genReqBody("kitchen", "", "", "在厨房"), 409, "sharing_paused")
	g.updateAlbum("a-resume", genAlbumBody(true, true, 5, 5, 100000, "mock1", true))

	// Agent switch off blocks new submissions.
	g.updateAlbum("a-agent-off", genAlbumBody(false, true, 5, 5, 100000, "mock1", false))
	if resp, out := g.request("a-off", tokHost, genReqBody("kitchen", "", "", "在厨房")); resp.StatusCode != 403 || errCode(out) != "generation_disabled" {
		t.Fatalf("agent disabled = %d %v", resp.StatusCode, out)
	}

	// R03: switching channel or raising limits without fresh consent is refused.
	g.updateAlbum("a-agent-on", genAlbumBody(true, true, 5, 5, 100000, "mock1", true))
	row, _ := e.srv.v2.store.GetCharacterByAlbum(spaceA, g.albumID)
	raise := genAlbumBody(true, true, 8, 5, 100000, "mock1", false)
	req := e.albumRequest("PUT", "/v2/characters/"+row.CharacterID+"/album", tokOwnerA, "a-raise", raise)
	req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, row.AlbumRevision))
	if resp, out := e.doReq(req); resp.StatusCode != 422 {
		t.Fatalf("raise limits without consent = %d %v", resp.StatusCode, out)
	}
	// With explicit fresh consent the same change is accepted.
	g.updateAlbum("a-raise-consent", genAlbumBody(true, true, 8, 5, 100000, "mock1", true))

	// Replay and key conflict semantics (fresh gaps only, none submitted yet).
	body := genReqBody("bedroom", "", "", "在卧室看书")
	resp, out := g.request("a-ok", tokHost, body)
	d := gen202(t, resp, out)
	if d["decision"] != "accepted" || d["state"] != "queued" {
		t.Fatalf("applied response = %v", d)
	}
	taskID := d["task_id"].(string)
	resp2, out2 := g.request("a-ok", tokHost, body)
	if resp2.StatusCode != 202 || resp2.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("replay = %d %v", resp2.StatusCode, out2)
	}
	if gen202(t, resp2, out2)["task_id"] != taskID {
		t.Fatal("replay returned a different task")
	}
	resp3, out3 := g.request("a-ok", tokHost, genReqBody("bedroom", "", "", "换个说法"))
	if resp3.StatusCode != 409 || errCode(out3) != "key_conflict" {
		t.Fatalf("key conflict = %d %v", resp3.StatusCode, out3)
	}
	// Rejections are replayed from the receipt too.
	resp4, out4 := g.request("a-ref-missing", tokHost, genReqBody("kitchen", "dress99", "", "穿这件"))
	if resp4.StatusCode != 409 || errCode(out4) != "reference_missing" || resp4.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("rejected replay = %d %v", resp4.StatusCode, out4)
	}
	if g.mock.submits() != 0 {
		t.Fatalf("provider called %d times before any engine tick", g.mock.submits())
	}
	if g.genCount() != 1 {
		t.Fatalf("generation rows = %d, want 1", g.genCount())
	}
}

// --- 合并、缺口、边界与频率 -----------------------------------------------------

// R14 uses album budgets even when the host derives independent keys per session.
func TestW3IGenerationBudgetSharedAcrossSessions(t *testing.T) {
	g := setupGenCtx(t, genTestStartMs)
	g.addDefaultRefs()
	g.updateAlbum("limited", genAlbumBody(true, true, 1, 5, 100000, "mock1", true))
	r, out := g.request("session-A-request", tokHost, genReqBody("kitchen", "", "", "厨房做饭"))
	gen202(t, r, out)
	g.clock.Store(genTestStartMs + int64(31*time.Minute/time.Millisecond))
	r, out = g.request("session-B-request", tokHost, genReqBody("bed", "", "", "床边读书"))
	if r.StatusCode != 409 || errCode(out) != "budget_exhausted" || g.genCount() != 1 {
		t.Fatalf("new session bypassed daily budget: %d %v", r.StatusCode, out)
	}
}

func TestGenerationDedupeQuotaAndGapBoundaries(t *testing.T) {
	start := genTestStartMs // 2026-12-17 15:00 +08
	g := setupGenCtx(t, start)
	g.addDefaultRefs()
	_ = g.uploadRef("bedroom-cam01", 70, map[string]any{"reference_kind": "scene_camera", "scene_id": "bedroom", "camera_id": "cam01"})

	// Gap digest ignores wording and differs for purpose / necessary conditions.
	p1 := genPayload{Purpose: "daily", Must: genMust{SceneTag: "Kitchen", OutfitID: "Dress01"}, VisualIntent: "在厨房煮咖啡"}
	p2 := genPayload{Purpose: "daily", Must: genMust{SceneTag: " kitchen ", OutfitID: "DRESS01"}, VisualIntent: "完全不同措辞"}
	if generationGapDigest(p1) != generationGapDigest(p2) {
		t.Fatal("gap digest must ignore wording, case and surrounding spaces")
	}
	if generationGapDigest(p1) == generationGapDigest(genPayload{Purpose: "try_on", Must: p1.Must}) {
		t.Fatal("daily and try_on must not share a gap")
	}
	if generationGapDigest(p1) == generationGapDigest(genPayload{Purpose: "daily", Must: genMust{SceneTag: "kitchen", OutfitID: "dress02"}}) {
		t.Fatal("different outfit must not share a gap")
	}

	// Same gap, different wording and different keys: applied then joined.
	resp, out := g.request("q1", tokHost, genReqBody("kitchen", "dress01", "", "在厨房煮咖啡"))
	first := gen202(t, resp, out)
	taskA := first["task_id"].(string)
	resp, out = g.request("q2", tokHost, genReqBody("kitchen", "dress01", "", "换个说法还是厨房那杯咖啡"))
	second := gen202(t, resp, out)
	if second["decision"] != "joined" || second["task_id"] != taskA {
		t.Fatalf("same gap request = %v, want joined to %s", second, taskA)
	}
	if g.genCount() != 1 {
		t.Fatalf("same-gap requests created %d tasks, want 1", g.genCount())
	}

	// Different purpose / necessary outfit / camera are separate gaps. Each new
	// creation advances past the minimum interval and 30-minute rolling window.
	g.clock.Store(start + int64(31*time.Minute/time.Millisecond))
	resp, out = g.request("q3", tokHost, map[string]any{
		"purpose": "try_on", "must": map[string]any{"scene_tag": "kitchen", "outfit_id": "dress01"}, "visual_intent": "试穿裙装",
	})
	third := gen202(t, resp, out)
	if third["decision"] != "accepted" || third["task_id"] == taskA {
		t.Fatalf("try_on gap = %v", third)
	}
	g.clock.Store(start + int64(62*time.Minute/time.Millisecond))
	resp, out = g.request("q4", tokHost, genReqBody("kitchen", "dress02", "", "另一套穿搭"))
	if d := gen202(t, resp, out); d["decision"] != "accepted" {
		t.Fatalf("different outfit gap = %v", d)
	}
	g.clock.Store(start + int64(93*time.Minute/time.Millisecond))
	camA := genReqBody("bedroom", "", "", "卧室")
	camA["must"].(map[string]any)["camera_id"] = "cam01"
	resp, out = g.request("q5", tokHost, camA)
	if d := gen202(t, resp, out); d["decision"] != "accepted" {
		t.Fatalf("different room gap = %v", d)
	}
	if g.genCount() != 4 {
		t.Fatalf("distinct gaps rows = %d, want 4", g.genCount())
	}
	// Different album (second character) with the same gap is not merged.
	cid2, album2 := g.createGenAlbum(tokOwnerA, "gen-album2", genAlbumBody(true, true, 5, 5, 100000, "mock1", true))
	_ = cid2
	g2 := &genTestCtx{e: g.e, clock: g.clock, cid: cid2, albumID: album2, mock: g.mock, provider: "mock1"}
	g2.addDefaultRefs()
	g.e.bindHostToken(tokHost2, tokOwnerA, "gen-bind-album2", []map[string]any{{"album_id": album2, "scopes": `["read","request_image"]`, "is_default": true}})
	resp2, out2 := g2.request("q1", tokHost2, genReqBody("kitchen", "dress01", "", "另一个相册"))
	if d := gen202(t, resp2, out2); d["decision"] != "accepted" || d["task_id"] == taskA {
		t.Fatalf("second album request = %v", d)
	}

	// Budget count exhausted → 409 with retry_at at next local midnight; next day resets.
	g.updateAlbum("q-tight", genAlbumBody(true, true, 2, 5, 100000, "mock1", true))
	// Existing 4 tasks already occupy today; max 2 means new gaps are exhausted.
	resp, out = g.request("q6", tokHost, genReqBody("bedroom", "dress01", "", "超限"))
	if resp.StatusCode != 409 || errCode(out) != "budget_exhausted" {
		t.Fatalf("exhausted = %d %v", resp.StatusCode, out)
	}
	errObj := out["error"].(map[string]any)
	if errObj["retry_at"] != "2026-12-17T16:00:00Z" {
		t.Fatalf("retry_at = %v, want next local midnight UTC", errObj["retry_at"])
	}
	g.clock.Store(start + int64(24*time.Hour/time.Millisecond) + 1000) // next day 15:00
	resp, out = g.request("q7", tokHost, genReqBody("bedroom", "dress01", "", "新的一天"))
	if d := gen202(t, resp, out); d["decision"] != "accepted" {
		t.Fatalf("next day after quota reset = %v", d)
	}

	// Rolling 30-minute window: max 2 accepted in any 30 minutes regardless of day.
	roll := setupGenCtx(t, start)
	roll.addDefaultRefs()
	roll.updateAlbum("r-policy", genAlbumBody(true, true, 50, 5, 1000000, "mock1", true))
	if resp, out := roll.request("r1", tokHost, genReqBody("kitchen", "dress01", "", "一")); resp.StatusCode != 202 {
		t.Fatalf("r1 = %d %v", resp.StatusCode, out)
	}
	roll.clock.Store(start + int64(6*time.Minute/time.Millisecond))
	if resp, out := roll.request("r2", tokHost, genReqBody("kitchen", "dress02", "", "二")); resp.StatusCode != 202 {
		t.Fatalf("r2 = %d %v", resp.StatusCode, out)
	}
	roll.clock.Store(start + int64(7*time.Minute/time.Millisecond))
	resp, out = roll.request("r3", tokHost, genReqBody("bedroom", "dress01", "", "三"))
	if resp.StatusCode != 409 || errCode(out) != "budget_exhausted" {
		t.Fatalf("rolling limit = %d %v", resp.StatusCode, out)
	}
	if got := out["error"].(map[string]any)["retry_at"]; got != msToRFC3339(start+int64(30*time.Minute/time.Millisecond)) {
		t.Fatalf("rolling retry_at = %v", got)
	}
	roll.clock.Store(start + int64(30*time.Minute/time.Millisecond))
	if resp, out := roll.request("r4", tokHost, genReqBody("bedroom", "dress01", "", "三")); resp.StatusCode != 202 {
		t.Fatalf("after rolling window = %d %v", resp.StatusCode, out)
	}

	// Estimated units cap: max_units 1000 with unit 600 → only one task per day.
	unit := setupGenCtx(t, start)
	unit.addDefaultRefs()
	unit.mock.units = 600
	unit.updateAlbum("u-policy", genAlbumBody(true, true, 50, 5, 1000, "mock1", true))
	if resp, out := unit.request("u1", tokHost, genReqBody("kitchen", "dress01", "", "一")); resp.StatusCode != 202 {
		t.Fatalf("u1 = %d %v", resp.StatusCode, out)
	}
	unit.clock.Store(start + int64(6*time.Minute/time.Millisecond))
	resp, out = unit.request("u2", tokHost, genReqBody("kitchen", "dress02", "", "二"))
	if resp.StatusCode != 409 || errCode(out) != "budget_exhausted" {
		t.Fatalf("unit cap = %d %v", resp.StatusCode, out)
	}
	unit.clock.Store(start + int64(24*time.Hour/time.Millisecond) + int64(6*time.Minute/time.Millisecond))
	if resp, out := unit.request("u3", tokHost, genReqBody("kitchen", "dress02", "", "二")); resp.StatusCode != 202 {
		t.Fatalf("unit cap next day = %d %v", resp.StatusCode, out)
	}

	// Queued task crossing local midnight re-validates the new day's quota
	// before any outbound call; a full new day cancels it without submitting.
	rollCtx := setupGenCtx(t, start)
	rollCtx.addDefaultRefs()
	rollCtx.updateAlbum("m-policy", genAlbumBody(true, true, 1, 5, 100000, "mock1", true))
	// Fill day 2026-12-18 with an old occupying task (created long ago, no interval effect).
	oldCreated := start
	if _, err := rollCtx.e.srv.v2.store.DB().Exec(`INSERT INTO generations
		(task_id, owner_id, character_id, album_id, gap_digest, trigger_kind, state, estimate_units, quota_day, quota_timezone, dispatched_ms, created_ms, updated_ms)
		VALUES ('g-day2-fill', ?, ?, ?, 'gapfill', 'agent', 'completed', 100, '2026-12-18', 'Asia/Shanghai', ?, ?, ?)`,
		spaceA, rollCtx.cid, rollCtx.albumID, oldCreated, oldCreated, oldCreated); err != nil {
		t.Fatal(err)
	}
	midnight := mustMs(t, "2026-12-18T00:00:00+08:00")
	rollCtx.clock.Store(midnight - int64(time.Minute/time.Millisecond)) // 23:59 day1
	resp, out = rollCtx.request("m1", tokHost, genReqBody("kitchen", "dress01", "", "跨日排队"))
	if resp.StatusCode != 202 {
		t.Fatalf("queued before midnight = %d %v", resp.StatusCode, out)
	}
	task := gen202(t, resp, out)["task_id"].(string)
	if row := rollCtx.genRow(task); row.State != "queued" || row.QuotaDay != "2026-12-17" {
		t.Fatalf("queued row = %s quota_day=%s", row.State, row.QuotaDay)
	}
	rollCtx.clock.Store(midnight + 1000)
	rollCtx.tick()
	if row := rollCtx.genRow(task); row.State != "cancelled" || row.Reason.String != "quota_recheck_failed" {
		t.Fatalf("cross-day recheck row = %s reason=%s, want cancelled", row.State, row.Reason.String)
	}
	if rollCtx.mock.submits() != 0 {
		t.Fatalf("cross-day cancelled task submitted %d times", rollCtx.mock.submits())
	}
}

// --- 单次外发与重启恢复 ---------------------------------------------------------

func TestGenerationSingleSubmitAndRecovery(t *testing.T) {
	g := setupGenCtx(t, genTestStartMs)
	g.addDefaultRefs()

	// Sync result: one dispatch, one outbound call, staged original, completed version.
	img := makePNGFor(t, 16, 16, 120, 30, 40)
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultSync, Media: img, MimeType: "image/png"}
	})
	resp, out := g.request("s1", tokHost, genReqBody("kitchen", "dress01", "", "在厨房煮咖啡"))
	task := gen202(t, resp, out)["task_id"].(string)
	g.tick()
	row := g.genRow(task)
	if row.State != "completed" || !row.OutputVersionID.Valid {
		t.Fatalf("sync task = state=%s reason=%s", row.State, row.Reason.String)
	}
	if g.mock.submits() != 1 {
		t.Fatalf("submit calls = %d, want 1", g.mock.submits())
	}
	asset, err := g.e.srv.v2.store.GetAssetInAlbum(spaceA, g.albumID, row.OutputVersionID.String)
	if err != nil {
		t.Fatalf("generated version missing: %v", err)
	}
	if asset.SourceRef != "generation:"+task || asset.Availability != "current" || asset.SceneTag.String != "kitchen" || asset.OutfitID.String != "dress01" {
		t.Fatalf("generated asset = %+v", asset)
	}
	if asset.Sha256 != sha256HexBytes(img) {
		t.Fatalf("generated asset sha mismatch")
	}
	// Replay after completion: original decision + current completed state, no new call.
	resp2, out2 := g.request("s1", tokHost, genReqBody("kitchen", "dress01", "", "在厨房煮咖啡"))
	d2 := gen202(t, resp2, out2)
	if resp2.Header.Get("Idempotency-Replayed") != "true" || d2["state"] != "completed" || d2["task_id"] != task {
		t.Fatalf("post-completion replay = %v", d2)
	}
	g.tick()
	if g.mock.submits() != 1 {
		t.Fatalf("replay or extra tick submitted again: %d", g.mock.submits())
	}

	// G04: repeated staging with the same digest reuses the original; a different
	// digest for the same task conflicts and never overwrites it.
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultUnknown, Reason: "hold"}
	})
	g.clock.Store(genTestStartMs + int64(6*time.Minute/time.Millisecond))
	resp, out = g.request("s2", tokHost, genReqBody("bedroom", "dress01", "", "卧室"))
	task2 := gen202(t, resp, out)["task_id"].(string)
	lease, err := g.e.srv.v2.genClaimNext()
	if err != nil || lease == nil || lease.TaskID != task2 {
		t.Fatalf("G01 claim = %+v err=%v", lease, err)
	}
	if again, _ := g.e.srv.v2.genClaimNext(); again != nil {
		t.Fatalf("G01 claimed a leased task twice: %+v", again)
	}
	// G06 renew before expiry succeeds; expired lease cannot renew.
	if _, ok, err := g.e.srv.v2.genRenewLease(task2, lease.LeaseID, lease.Worker); err != nil || !ok {
		t.Fatalf("G06 renew before expiry ok=%v err=%v", ok, err)
	}
	prep, reason, err := g.e.srv.v2.genPrepareSubmission(lease)
	if err != nil || reason != "" {
		t.Fatalf("G02 prepare reason=%q err=%v", reason, err)
	}
	permit, refuse, err := g.e.srv.v2.genAuthorizeDispatch(lease, prep)
	if err != nil || refuse != "" || permit == nil {
		t.Fatalf("G03 authorize refuse=%q err=%v", refuse, err)
	}
	if g.genRow(task2).State != "dispatched" || g.genRow(task2).DispatchKey.String == "" {
		t.Fatalf("G03 did not persist dispatched permit: %+v", g.genRow(task2))
	}
	// A second authorize with the same lease cannot write a second permit.
	if _, refuse2, _ := g.e.srv.v2.genAuthorizeDispatch(lease, prep); refuse2 == "" {
		t.Fatalf("second G03 authorize must conflict")
	}
	imgA := makePNGFor(t, 12, 12, 1, 2, 3)
	imgB := makePNGFor(t, 12, 12, 9, 8, 7)
	ref1, sha1, bad, err := g.e.srv.v2.genStoreOutput(task2, lease.LeaseID, imgA, "image/png")
	if err != nil || bad != "" || ref1 == "" {
		t.Fatalf("G04 first store ref=%q bad=%q err=%v", ref1, bad, err)
	}
	ref2, sha2, bad2, err := g.e.srv.v2.genStoreOutput(task2, lease.LeaseID, imgA, "image/png")
	if err != nil || bad2 != "" || ref2 != ref1 || sha2 != sha1 {
		t.Fatalf("G04 same digest must reuse: ref=%q bad=%q err=%v", ref2, bad2, err)
	}
	if _, _, bad3, err := g.e.srv.v2.genStoreOutput(task2, lease.LeaseID, imgB, "image/png"); err != nil || bad3 != "output_conflict" {
		t.Fatalf("G04 different digest = bad=%q err=%v, want output_conflict", bad3, err)
	}
	// Old/expired lease: renew after expiry conflicts, and a reclaimed lease
	// makes the old lease id stale.
	g.clock.Store(g.clock.Load() + g.e.srv.v2.genConfig.LeaseTTLMs + 1000)
	if _, ok, _ := g.e.srv.v2.genRenewLease(task2, lease.LeaseID, lease.Worker); ok {
		t.Fatal("G06 expired lease must not renew")
	}
	leaseBroken, _ := g.e.srv.v2.genClaimNext()
	if leaseBroken != nil {
		t.Fatalf("dispatched task must not be claimable again: %+v", leaseBroken)
	}
	// Recover the staged original after lease expiry: published without resubmitting.
	g.tick()
	row2 := g.genRow(task2)
	if row2.State != "completed" {
		t.Fatalf("recovered staged task = state=%s reason=%s, want completed", row2.State, row2.Reason.String)
	}
	if g.mock.submits() != 1 {
		t.Fatalf("submit calls after recovery = %d, want 1 (no resubmit)", g.mock.submits())
	}

	// Async accepted: job id persisted immediately, bounded polling, single submit.
	g.clock.Store(genTestStartMs + int64(36*time.Minute/time.Millisecond))
	g.setPollTiming(1000, 60_000)
	pollCount := 0
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultAccepted, RemoteJobID: "job-async-1"}
	})
	g.mock.setPoll(func(jobID, dispatchKey string) generationPollResult {
		pollCount++
		if pollCount < 3 {
			return generationPollResult{Kind: genPollRunning}
		}
		if jobID != "job-async-1" || dispatchKey == "" {
			return generationPollResult{Kind: "unknown", Reason: "wrong job or key"}
		}
		return generationPollResult{Kind: genPollSucceeded, Media: imgA, MimeType: "image/png"}
	})
	s3Body := genReqBody("kitchen", "", "", "异步")
	s3Body["must"].(map[string]any)["camera_id"] = "cam01"
	resp, out = g.request("s3", tokHost, s3Body)
	task3 := gen202(t, resp, out)["task_id"].(string)
	g.tick()
	row3 := g.genRow(task3)
	if row3.State != "remote_running" || row3.RemoteJobID.String != "job-async-1" || !row3.CheckDeadlineMs.Valid {
		t.Fatalf("accepted task row = state=%s job=%s deadline=%v", row3.State, row3.RemoteJobID.String, row3.CheckDeadlineMs)
	}
	pollsBefore := g.mock.pollCalls
	for i := 0; i < 10 && g.genRow(task3).State == "remote_running"; i++ {
		g.clock.Store(g.clock.Load() + 10_000)
		g.tick()
	}
	row3 = g.genRow(task3)
	if row3.State != "completed" {
		t.Fatalf("async task = state=%s reason=%s", row3.State, row3.Reason.String)
	}
	if g.mock.submits() != 2 { // s1 + s3
		t.Fatalf("submit calls = %d, want 2", g.mock.submits())
	}
	if g.mock.pollCalls-pollsBefore < 3 {
		t.Fatalf("poll calls = %d, want >= 3", g.mock.pollCalls-pollsBefore)
	}

	// Crash between G03 permit commit and the outbound call: never resubmit.
	g.clock.Store(genTestStartMs + int64(42*time.Minute/time.Millisecond))
	g.e.srv.v2.genHooks.afterAuthorizeBeforeSubmit = func(taskID string) error { return fmt.Errorf("simulated crash") }
	submitsBefore := g.mock.submits()
	s4Body := genReqBody("kitchen", "dress01", "", "崩溃")
	s4Body["must"].(map[string]any)["camera_id"] = "cam01"
	resp, out = g.request("s4", tokHost, s4Body)
	task4 := gen202(t, resp, out)["task_id"].(string)
	g.tick()
	if row := g.genRow(task4); row.State != "dispatched" || row.RemoteJobID.Valid || row.OutputRef.Valid {
		t.Fatalf("crashed task = state=%s job=%v out=%v", row.State, row.RemoteJobID, row.OutputRef)
	}
	g.e.srv.v2.genHooks.afterAuthorizeBeforeSubmit = nil
	g.clock.Store(g.clock.Load() + g.e.srv.v2.genConfig.LeaseTTLMs + 1000)
	g.tick()
	row4 := g.genRow(task4)
	if row4.State != "failed_uncertain" || row4.Reason.String != "interrupted_after_dispatch" {
		t.Fatalf("recovered dispatched-without-evidence = state=%s reason=%s", row4.State, row4.Reason.String)
	}
	if g.mock.submits() != submitsBefore {
		t.Fatalf("recovery resubmitted a dispatched task")
	}
	// Later ticks never call the provider for this uncertain task again.
	g.clock.Store(g.clock.Load() + int64(10*time.Minute/time.Millisecond))
	g.tick()
	if g.mock.submits() != submitsBefore {
		t.Fatalf("uncertain task was submitted later")
	}

	// Definite not-consumed → failed_refundable with released quota, no blockage.
	g.clock.Store(genTestStartMs + int64(66*time.Minute/time.Millisecond))
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultNotConsumed, Reason: "provider_explicit_no_charge"}
	})
	resp, out = g.request("s5", tokHost, genReqBody("kitchen", "dress02", "", "未扣费"))
	task5 := gen202(t, resp, out)["task_id"].(string)
	g.tick()
	row5 := g.genRow(task5)
	if row5.State != "failed_refundable" || !row5.QuotaReleasedMs.Valid {
		t.Fatalf("not-consumed row = state=%s quota_released=%v", row5.State, row5.QuotaReleasedMs)
	}

	// Provider bad bytes after a real submission → consumed failure (quota kept).
	g.clock.Store(genTestStartMs + int64(72*time.Minute/time.Millisecond))
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultSync, Media: []byte("not-an-image"), MimeType: "image/png"}
	})
	resp, out = g.request("s6", tokHost, genReqBody("bedroom", "dress02", "", "坏图"))
	task6 := gen202(t, resp, out)["task_id"].(string)
	g.tick()
	row6 := g.genRow(task6)
	if row6.State != "failed_consumed" || row6.QuotaReleasedMs.Valid {
		t.Fatalf("quality-rejected row = state=%s quota_released=%v", row6.State, row6.QuotaReleasedMs)
	}
}

// --- 待核与迟到 -----------------------------------------------------------------

func TestGenerationUncertainBlockDecisionsAndLateArtifact(t *testing.T) {
	// 2026-12-17 23:40:00 +08:00
	const start = int64(1797522000000)
	g := setupGenCtx(t, start)
	g.addDefaultRefs()
	_ = g.uploadRef("bedroom-cam01", 70, map[string]any{"reference_kind": "scene_camera", "scene_id": "bedroom", "camera_id": "cam01"})
	e := g.e

	// Submission outcome unknown → failed_uncertain (no refund, no automatic retry).
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultUnknown, Reason: "submit_timeout"}
	})
	resp, out := g.request("u1", tokHost, genReqBody("kitchen", "dress01", "", "第一张"))
	taskA := gen202(t, resp, out)["task_id"].(string)
	g.tick()
	rowA := g.genRow(taskA)
	if rowA.State != "failed_uncertain" || rowA.QuotaReleasedMs.Valid || rowA.BlockReleasedMs.Valid {
		t.Fatalf("unknown outcome row = state=%s quota=%v block=%v", rowA.State, rowA.QuotaReleasedMs, rowA.BlockReleasedMs)
	}
	if g.mock.submits() != 1 {
		t.Fatalf("uncertain submit calls = %d, want 1", g.mock.submits())
	}

	// Same gap, new key, same local day → blocked with retry_at at next local midnight.
	g.clock.Store(start + int64(time.Minute/time.Millisecond))
	resp, out = g.request("u2", tokHost, genReqBody("kitchen", "dress01", "", "同缺口重试"))
	if resp.StatusCode != 409 || errCode(out) != "generation_uncertain" {
		t.Fatalf("same-day same-gap = %d %v", resp.StatusCode, out)
	}
	if got := out["error"].(map[string]any)["retry_at"]; got != "2026-12-17T16:00:00Z" {
		t.Fatalf("uncertain retry_at = %v, want 2026-12-17T16:00:00Z", got)
	}
	// Original key still replays the original decision and current uncertain state.
	resp, out = g.request("u1", tokHost, genReqBody("kitchen", "dress01", "", "第一张"))
	if resp.StatusCode != 202 || resp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("old key replay = %d %v", resp.StatusCode, out)
	}
	if d := gen202(t, resp, out); d["decision"] != "accepted" || d["state"] != "failed_uncertain" {
		t.Fatalf("old key replay data = %v", d)
	}

	// Another gap can still use the remaining quota (after the min interval).
	g.clock.Store(start + int64(6*time.Minute/time.Millisecond))
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultUnknown, Reason: "submit_timeout"}
	})
	resp, out = g.request("u3", tokHost, genReqBody("kitchen", "dress02", "", "另一条"))
	taskOther := gen202(t, resp, out)["task_id"].(string)
	g.tick()
	if row := g.genRow(taskOther); row.State != "failed_uncertain" {
		t.Fatalf("other gap row = %s", row.State)
	}
	if g.mock.submits() != 2 {
		t.Fatalf("other gap submits = %d, want 2", g.mock.submits())
	}

	// R16 decisions: only space admins; precondition required; stale revision 412.
	decPath := func(task string) string { return "/v2/albums/" + g.albumID + "/generations/" + task + "/decisions" }
	if r, o := e.do("POST", decPath(taskA), tokHost, "d-host", map[string]any{"resolution": "release_gap"}); r.StatusCode != 403 {
		t.Fatalf("host decision = %d %v", r.StatusCode, o)
	}
	if r, o := e.do("POST", decPath(taskA), tokOwnerA, "d-nomatch", map[string]any{"resolution": "release_gap"}); r.StatusCode != 428 || errCode(o) != "precondition_required" {
		t.Fatalf("missing If-Match = %d %v", r.StatusCode, o)
	}
	decReq := func(token, key, task, ifMatch string, body map[string]any) (*http.Response, map[string]any) {
		req := e.albumRequest("POST", decPath(task), token, key, body)
		if ifMatch != "" {
			req.Header.Set("If-Match", ifMatch)
		}
		return e.doReq(req)
	}
	if r, o := decReq(tokOwnerA, "d-stale", taskA, `"999"`, map[string]any{"resolution": "release_gap"}); r.StatusCode != 412 {
		t.Fatalf("stale If-Match = %d %v", r.StatusCode, o)
	}
	// Release gap: blocks lifted, quota still occupied; replay does not release twice.
	r, o := decReq(tokOwnerA, "d-release", taskA, fmt.Sprintf(`"%d"`, rowA.Revision), map[string]any{"resolution": "release_gap"})
	if r.StatusCode != 200 {
		t.Fatalf("release_gap = %d %v", r.StatusCode, o)
	}
	d := e.data(r, o)
	if d["state"] != "failed_uncertain" || d["block_released_at"] == nil || d["decision_ref"] == "" || d["resolution"] != "release_gap" {
		t.Fatalf("release_gap data = %v", d)
	}
	revAfter := int64(d["revision"].(float64))
	r2, o2 := decReq(tokOwnerA, "d-release", taskA, fmt.Sprintf(`"%d"`, rowA.Revision), map[string]any{"resolution": "release_gap"})
	if r2.StatusCode != 200 || r2.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("release replay = %d %v", r2.StatusCode, o2)
	}
	if int64(e.data(r2, o2)["revision"].(float64)) != revAfter {
		t.Fatal("replay bumped revision again")
	}
	if r3, o3 := decReq(tokOwnerA, "d-release-again", taskA, fmt.Sprintf(`"%d"`, revAfter), map[string]any{"resolution": "release_gap"}); r3.StatusCode != 409 {
		t.Fatalf("second release with new key = %d %v", r3.StatusCode, o3)
	}
	// Released gap: a new independent request can be accepted after the interval.
	g.clock.Store(start + int64(37*time.Minute/time.Millisecond))
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultSync, Media: makePNGFor(t, 8, 8, 5, 5, 5), MimeType: "image/png"}
	})
	resp, out = g.request("u4", tokHost, genReqBody("kitchen", "dress01", "", "解阻后"))
	taskNew := gen202(t, resp, out)["task_id"].(string)
	g.tick()
	if row := g.genRow(taskNew); row.State != "completed" {
		t.Fatalf("after release new task = %s reason=%s", row.State, row.Reason.String)
	}

	// verified_unused requires evidence, releases original-day quota once, and
	// removes the block; close_consumed keeps consumption.
	rowOther := g.genRow(taskOther)
	if r, o := decReq(tokOwnerA, "d-verify-noev", taskOther, fmt.Sprintf(`"%d"`, rowOther.Revision), map[string]any{"resolution": "verified_unused"}); r.StatusCode != 422 {
		t.Fatalf("verified_unused without evidence = %d %v", r.StatusCode, o)
	}
	day := rowOther.QuotaDay
	_, unitsBefore, _ := e.srv.v2.store.DayOccupancy(spaceA, g.albumID, day, "")
	r, o = decReq(tokOwnerA, "d-verify", taskOther, fmt.Sprintf(`"%d"`, rowOther.Revision), map[string]any{
		"resolution": "verified_unused", "evidence": "provider-statement:no-charge:0001",
	})
	if r.StatusCode != 200 {
		t.Fatalf("verified_unused = %d %v", r.StatusCode, o)
	}
	rowOther = g.genRow(taskOther)
	if rowOther.State != "failed_refundable" || !rowOther.QuotaReleasedMs.Valid {
		t.Fatalf("verified_unused row = %s quota=%v", rowOther.State, rowOther.QuotaReleasedMs)
	}
	_, unitsAfter, _ := e.srv.v2.store.DayOccupancy(spaceA, g.albumID, day, "")
	if unitsAfter != unitsBefore-rowOther.EstimateUnits {
		t.Fatalf("quota release: before=%d after=%d est=%d", unitsBefore, unitsAfter, rowOther.EstimateUnits)
	}
	if r, o := decReq(tokOwnerA, "d-verify-again", taskOther, fmt.Sprintf(`"%d"`, rowOther.Revision), map[string]any{"resolution": "verified_unused", "evidence": "again"}); r.StatusCode != 409 {
		t.Fatalf("second verified_unused = %d %v", r.StatusCode, o)
	}

	// close_consumed keeps the quota occupation.
	g.clock.Store(start + int64(43*time.Minute/time.Millisecond))
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultUnknown, Reason: "submit_timeout"}
	})
	resp, out = g.request("u5", tokHost, genReqBody("bedroom", "dress01", "", "再一张"))
	taskC := gen202(t, resp, out)["task_id"].(string)
	g.tick()
	rowC := g.genRow(taskC)
	_, unitsC1, _ := e.srv.v2.store.DayOccupancy(spaceA, g.albumID, rowC.QuotaDay, "")
	r, o = decReq(tokOwnerA, "d-consume", taskC, fmt.Sprintf(`"%d"`, rowC.Revision), map[string]any{"resolution": "close_consumed"})
	if r.StatusCode != 200 {
		t.Fatalf("close_consumed = %d %v", r.StatusCode, o)
	}
	rowC = g.genRow(taskC)
	_, unitsC2, _ := e.srv.v2.store.DayOccupancy(spaceA, g.albumID, rowC.QuotaDay, "")
	if rowC.State != "failed_consumed" || unitsC2 != unitsC1 {
		t.Fatalf("close_consumed = %s units %d→%d", rowC.State, unitsC1, unitsC2)
	}
	// Completed tasks cannot be undone by a decision.
	rowDone := g.genRow(taskNew)
	if r, o := decReq(tokOwnerA, "d-cancel-done", taskNew, fmt.Sprintf(`"%d"`, rowDone.Revision), map[string]any{"resolution": "cancel"}); r.StatusCode != 409 {
		t.Fatalf("cancel completed = %d %v", r.StatusCode, o)
	}

	// --- 迟到产物：待核过期后只允许独立新请求；旧产物按原 generation_id 直接入册 ---
	late := setupGenCtx(t, start)
	late.addDefaultRefs()
	late.setPollTiming(1000, 60_000)
	late.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultAccepted, RemoteJobID: "job-late-1"}
	})
	late.mock.setPoll(func(jobID, dispatchKey string) generationPollResult {
		return generationPollResult{Kind: genPollRunning}
	})
	resp, out = late.request("l1", tokHost, genReqBody("kitchen", "dress01", "", "迟到"))
	taskL := gen202(t, resp, out)["task_id"].(string)
	late.tick()
	if row := late.genRow(taskL); row.State != "remote_running" || row.RemoteJobID.String != "job-late-1" {
		t.Fatalf("late accepted row = %s %s", row.State, row.RemoteJobID.String)
	}
	// Deadline exhausted → failed_uncertain with the original job id kept.
	late.clock.Store(start + int64(2*time.Minute/time.Millisecond))
	late.tick()
	rowL := late.genRow(taskL)
	if rowL.State != "failed_uncertain" || rowL.Reason.String != "check_deadline_exhausted" || rowL.RemoteJobID.String != "job-late-1" {
		t.Fatalf("deadline row = %s reason=%s job=%s", rowL.State, rowL.Reason.String, rowL.RemoteJobID.String)
	}
	// Allowed once: independent new request after manual gap release.
	req := late.e.albumRequest("POST", "/v2/albums/"+late.albumID+"/generations/"+taskL+"/decisions", tokOwnerA, "l-release", map[string]any{"resolution": "release_gap"})
	req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, rowL.Revision))
	if r, o := late.e.doReq(req); r.StatusCode != 200 {
		t.Fatalf("late release_gap = %d %v", r.StatusCode, o)
	}
	late.clock.Store(start + int64(8*time.Minute/time.Millisecond))
	late.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultUnknown, Reason: "hold_new"}
	})
	resp, out = late.request("l2", tokHost, genReqBody("kitchen", "dress01", "", "新单"))
	taskB := gen202(t, resp, out)["task_id"].(string)
	if taskB == taskL || late.genRow(taskB).State != "queued" {
		t.Fatalf("new task = %s want queued", late.genRow(taskB).State)
	}
	// Late artifact arrives on the ORIGINAL job. Reconcile directly while the new
	// task is still queued: old task goes straight to completed (bypassing
	// downloaded) and the new queued task stays separate.
	lateImg := makePNGFor(t, 10, 10, 77, 66, 55)
	late.mock.setPoll(func(jobID, dispatchKey string) generationPollResult {
		if jobID == "job-late-1" && dispatchKey == "gdk_"+taskL {
			return generationPollResult{Kind: genPollSucceeded, Media: lateImg, MimeType: "image/png"}
		}
		return generationPollResult{Kind: "unknown", Reason: "unexpected"}
	})
	changed, err := late.e.srv.v2.genReconcileUncertain(context.Background())
	if err != nil || changed != 1 {
		t.Fatalf("reconcile changed=%d err=%v", changed, err)
	}
	rowL = late.genRow(taskL)
	if rowL.State != "completed" || !rowL.OutputVersionID.Valid {
		t.Fatalf("late task = %s version=%v", rowL.State, rowL.OutputVersionID)
	}
	lateAsset, err := late.e.srv.v2.store.GetAssetInAlbum(spaceA, late.albumID, rowL.OutputVersionID.String)
	if err != nil || lateAsset.SourceRef != "generation:"+taskL || lateAsset.Sha256 != sha256HexBytes(lateImg) {
		t.Fatalf("late asset = %+v err=%v", lateAsset, err)
	}
	if rowB := late.genRow(taskB); rowB.State != "queued" {
		t.Fatalf("new task changed during reconcile: %s", rowB.State)
	}
	// Next tick: the new task rechecks the gap, finds the late artifact, and is
	// cancelled without a second provider submission.
	late.tick()
	if rowB := late.genRow(taskB); rowB.State != "cancelled" || rowB.Reason.String != "gap_filled" {
		t.Fatalf("new queued task after late artifact = %s reason=%s", rowB.State, rowB.Reason.String)
	}
	if late.mock.submits() != 1 {
		t.Fatalf("late flow submits = %d, want 1", late.mock.submits())
	}
	// Contradictory evidence after closure is ignored (state and version stay).
	late.mock.setPoll(func(jobID, dispatchKey string) generationPollResult {
		return generationPollResult{Kind: genPollSucceeded, Media: makePNGFor(t, 10, 10, 1, 1, 1), MimeType: "image/png"}
	})
	if _, err := late.e.srv.v2.genReconcileUncertain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if again := late.genRow(taskL); again.State != "completed" || again.OutputVersionID.String != rowL.OutputVersionID.String {
		t.Fatalf("closed task was rewritten by contradictory evidence: %+v", again)
	}

	// --- 零点后阻断解除：旧时区次日零点后独立新请求可重评 ---
	mid := setupGenCtx(t, mustMs(t, "2026-12-17T23:59:00+08:00"))
	mid.addDefaultRefs()
	mid.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultUnknown, Reason: "submit_timeout"}
	})
	resp, out = mid.request("md1", tokHost, genReqBody("kitchen", "dress01", "", "零点前"))
	taskM := gen202(t, resp, out)["task_id"].(string)
	mid.tick()
	if row := mid.genRow(taskM); row.State != "failed_uncertain" {
		t.Fatalf("pre-midnight row = %s", row.State)
	}
	// 00:04:05 next day: past the min interval, new local day not blocked.
	mid.clock.Store(mustMs(t, "2026-12-18T00:04:05+08:00"))
	mid.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultSync, Media: makePNGFor(t, 8, 8, 3, 3, 3), MimeType: "image/png"}
	})
	resp, out = mid.request("md2", tokHost, genReqBody("kitchen", "dress01", "", "零点后"))
	if resp.StatusCode != 202 {
		t.Fatalf("after midnight new request = %d %v", resp.StatusCode, out)
	}
	taskM2 := gen202(t, resp, out)["task_id"].(string)
	mid.tick()
	if row := mid.genRow(taskM2); row.State != "completed" {
		t.Fatalf("post-midnight task = %s reason=%s", row.State, row.Reason.String)
	}
	if row := mid.genRow(taskM); row.State != "failed_uncertain" {
		t.Fatalf("old uncertain task was modified: %s", row.State)
	}
}

// --- R15 找回与越界不泄露 -------------------------------------------------------

func TestGenerationR15LookupDecisionCancelAndIsolation(t *testing.T) {
	g := setupGenCtx(t, genTestStartMs)
	g.addDefaultRefs()
	e := g.e
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultUnknown, Reason: "hold"}
	})

	resp, out := g.request("k1", tokHost, genReqBody("kitchen", "dress01", "", "一"))
	task1 := gen202(t, resp, out)["task_id"].(string)
	resp, out = g.request("k2", tokHost, genReqBody("kitchen", "dress01", "", "换个说法"))
	if d := gen202(t, resp, out); d["decision"] != "joined" || d["task_id"] != task1 {
		t.Fatalf("k2 joined = %v", d)
	}

	// Host looks up by request_key: original decision + latest task state.
	resp, out = e.do("GET", "/v2/albums/"+g.albumID+"/generations?request_key=k2", tokHost, "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("R15 request_key = %d %v", resp.StatusCode, out)
	}
	items := e.data(resp, out)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("R15 request_key items = %v", items)
	}
	it := items[0].(map[string]any)
	if it["task_id"] != task1 || it["decision"] != "joined" || it["state"] != "queued" {
		t.Fatalf("R15 request_key item = %v", it)
	}
	// Host view stays minimal: no admin-only disposal fields.
	if _, has := it["quota_released_at"]; has {
		t.Fatalf("host view leaked admin fields: %v", it)
	}
	// Admin view includes revision and admin fields; ETag present.
	respA, outA := e.do("GET", "/v2/albums/"+g.albumID+"/generations?task_id="+task1, tokOwnerA, "", nil)
	if respA.StatusCode != 200 || respA.Header.Get("ETag") == "" {
		t.Fatalf("admin R15 = %d %v", respA.StatusCode, outA)
	}
	itemA := e.data(respA, outA)["items"].([]any)[0].(map[string]any)
	if itemA["revision"].(float64) < 1 {
		t.Fatalf("admin item = %v", itemA)
	}
	if _, has := itemA["decision"]; has {
		t.Fatalf("task_id lookup must not carry a decision: %v", itemA)
	}
	// Unknown request key → empty list; another operation's key never leaks.
	resp, out = e.do("GET", "/v2/albums/"+g.albumID+"/generations?request_key=no-such-key", tokHost, "", nil)
	if resp.StatusCode != 200 || len(e.data(resp, out)["items"].([]any)) != 0 {
		t.Fatalf("unknown request_key = %d %v", resp.StatusCode, out)
	}
	// Admin's own album-create key (different action) on the generations route.
	resp, out = e.do("GET", "/v2/albums/"+g.albumID+"/generations?request_key=gen-album-album", tokOwnerA, "", nil)
	if resp.StatusCode != 200 || len(e.data(resp, out)["items"].([]any)) != 0 {
		t.Fatalf("foreign operation key leaked: %d %v", resp.StatusCode, out)
	}
	// Unknown task id → 404; unknown query parameter → 422; bad state → 422.
	if r, o := e.do("GET", "/v2/albums/"+g.albumID+"/generations?task_id=g_missing", tokHost, "", nil); r.StatusCode != 404 {
		t.Fatalf("unknown task = %d %v", r.StatusCode, o)
	}
	if r, o := e.do("GET", "/v2/albums/"+g.albumID+"/generations?trigger=auto", tokHost, "", nil); r.StatusCode != 422 {
		t.Fatalf("unknown query = %d %v", r.StatusCode, o)
	}
	if r, o := e.do("GET", "/v2/albums/"+g.albumID+"/generations?state=bogus", tokHost, "", nil); r.StatusCode != 422 {
		t.Fatalf("bad state = %d %v", r.StatusCode, o)
	}
	// Unbound host and cross-space caller get no task data.
	if r, o := e.do("GET", "/v2/albums/"+g.albumID+"/generations?task_id="+task1, tokHost2, "", nil); r.StatusCode != 403 {
		t.Fatalf("unbound lookup = %d %v", r.StatusCode, o)
	}
	if r, o := e.do("GET", "/v2/albums/"+g.albumID+"/generations?task_id="+task1, tokOwnerB, "", nil); r.StatusCode != 404 {
		t.Fatalf("cross-space lookup = %d %v", r.StatusCode, o)
	}

	// A stored receipt whose target no longer exists reports state unavailable.
	orphanFP := v2store.Fingerprint("POST", "/v2/albums/"+g.albumID+"/generations", "orphan", "")
	orphanEv, _ := json.Marshal(genReceiptEvidence{AlbumID: g.albumID})
	if _, err := e.srv.v2.store.RunIdempotent(v2store.IdempotentOp{
		PrincipalKey: v2store.BoundHostPrincipal(g.binding), IdempotencyKey: "orphan-key", Action: genActionRequest,
		Fingerprint: orphanFP, Source: "http",
	}, func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
		return v2store.ExecOutcome{Decision: v2store.DecisionApplied, TargetType: "generation", TargetID: "g_gone", ResultCode: "queued", Evidence: string(orphanEv)}, nil
	}); err != nil {
		t.Fatal(err)
	}
	resp, out = e.do("GET", "/v2/albums/"+g.albumID+"/generations?request_key=orphan-key", tokHost, "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("orphan lookup = %d %v", resp.StatusCode, out)
	}
	orphan := e.data(resp, out)["items"].([]any)[0].(map[string]any)
	if orphan["state"] != "unavailable" || orphan["reason"] != "state_unavailable" || orphan["decision"] != "accepted" {
		t.Fatalf("orphan item = %v", orphan)
	}

	// List pagination with state filter and opaque cursor.
	for i := 0; i < 3; i++ {
		g.clock.Store(g.clock.Load() + int64(31*time.Minute/time.Millisecond))
		scene := []string{"bedroom", "kitchen", "bedroom"}[i]
		outfit := []string{"dress02", "", "dress01"}[i]
		r, o := g.request(fmt.Sprintf("pg-%d", i), tokHost, genReqBody(scene, outfit, "", fmt.Sprintf("第%d张", i)))
		if r.StatusCode != 202 {
			t.Fatalf("page task %d = %d %v", i, r.StatusCode, o)
		}
	}
	resp, out = e.do("GET", "/v2/albums/"+g.albumID+"/generations?state=queued&limit=2", tokHost, "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("list = %d %v", resp.StatusCode, out)
	}
	p1 := e.data(resp, out)
	if len(p1["items"].([]any)) != 2 || p1["next_cursor"] == "" {
		t.Fatalf("page1 = %v", p1)
	}
	resp, out = e.do("GET", "/v2/albums/"+g.albumID+"/generations?state=queued&limit=2&cursor="+p1["next_cursor"].(string), tokHost, "", nil)
	p2 := e.data(resp, out)
	if len(p2["items"].([]any)) != 2 || p2["next_cursor"] != "" {
		t.Fatalf("page2 = %v", p2)
	}
	seen := map[string]bool{}
	for _, it := range append(p1["items"].([]any), p2["items"].([]any)...) {
		id := it.(map[string]any)["task_id"].(string)
		if seen[id] {
			t.Fatalf("duplicate item across pages: %s", id)
		}
		seen[id] = true
	}
	if len(seen) != 4 {
		t.Fatalf("distinct queued tasks = %d, want 4", len(seen))
	}
	if r, o := e.do("GET", "/v2/albums/"+g.albumID+"/generations?cursor=not-a-cursor", tokHost, "", nil); r.StatusCode != 409 || errCode(o) != "stale_cursor" {
		t.Fatalf("bad cursor = %d %v", r.StatusCode, o)
	}

	// R16 cancel: queued task cancelled before dispatch → no submit at all.
	row := g.genRow(task1)
	req := e.albumRequest("POST", "/v2/albums/"+g.albumID+"/generations/"+task1+"/decisions", tokOwnerA, "cancel-1", map[string]any{"resolution": "cancel"})
	req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, row.Revision))
	r, o := e.doReq(req)
	if r.StatusCode != 200 {
		t.Fatalf("cancel = %d %v", r.StatusCode, o)
	}
	cd := e.data(r, o)
	if cd["state"] != "cancelled" || cd["resolution"] != "cancel" {
		t.Fatalf("cancel data = %v", cd)
	}
	// Replay with the same key and original If-Match returns the same receipt.
	req2 := e.albumRequest("POST", "/v2/albums/"+g.albumID+"/generations/"+task1+"/decisions", tokOwnerA, "cancel-1", map[string]any{"resolution": "cancel"})
	req2.Header.Set("If-Match", fmt.Sprintf(`"%d"`, row.Revision))
	r2, o2 := e.doReq(req2)
	if r2.StatusCode != 200 || r2.Header.Get("Idempotency-Replayed") != "true" || int64(e.data(r2, o2)["revision"].(float64)) != int64(cd["revision"].(float64)) {
		t.Fatalf("cancel replay = %d %v", r2.StatusCode, o2)
	}
	// Same payload with the new revision but a new key is a state conflict.
	if r3, o3 := e.doReq((func() *http.Request {
		q := e.albumRequest("POST", "/v2/albums/"+g.albumID+"/generations/"+task1+"/decisions", tokOwnerA, "cancel-2", map[string]any{"resolution": "cancel"})
		q.Header.Set("If-Match", fmt.Sprintf(`"%d"`, int64(cd["revision"].(float64))))
		return q
	})()); r3.StatusCode != 409 {
		t.Fatalf("cancel already cancelled = %d %v", r3.StatusCode, o3)
	}
	// Cancelled task frees quota and is never submitted by the engine.
	dayCountCancelled, dayUnitsCancelled, errOcc := e.srv.v2.store.DayOccupancy(spaceA, g.albumID, g.genRow(task1).QuotaDay, task1)
	if errOcc != nil || dayCountCancelled < 0 || dayUnitsCancelled < 0 {
		t.Fatalf("occupancy excluding cancelled task: count=%d units=%d err=%v", dayCountCancelled, dayUnitsCancelled, errOcc)
	}
	_, dayUnitsWithCancelled, _ := e.srv.v2.store.DayOccupancy(spaceA, g.albumID, g.genRow(task1).QuotaDay, "")
	if dayUnitsWithCancelled != dayUnitsCancelled {
		t.Fatalf("cancelled task still occupies quota: with=%d without=%d", dayUnitsWithCancelled, dayUnitsCancelled)
	}
	g.tick()
	// The cancelled task is never submitted. The remaining three queued tasks
	// were accepted ahead of time but processed together now; the minimum
	// interval is evaluated against already-issued submissions at permit time,
	// so exactly one first task is submitted and the two later backlog tasks are
	// cancelled instead of bypassing the interval.
	if g.genRow(task1).State != "cancelled" || g.mock.submits() != 1 {
		t.Fatalf("after tick state=%s submits=%d, want cancelled/1", g.genRow(task1).State, g.mock.submits())
	}
	cancelledBacklog := 0
	uncertainBacklog := 0
	for _, list := range [][]any{p1["items"].([]any), p2["items"].([]any)} {
		for _, item := range list {
			switch st := g.genRow(item.(map[string]any)["task_id"].(string)).State; st {
			case "cancelled":
				cancelledBacklog++
			case "failed_uncertain":
				uncertainBacklog++
			}
		}
	}
	if cancelledBacklog != 3 || uncertainBacklog != 1 {
		t.Fatalf("after backlog tick cancelled=%d uncertain=%d, want 3 cancelled (1 admin + 2 rate-limited) and 1 submitted", cancelledBacklog, uncertainBacklog)
	}

	// Wrong routes/methods never leak.
	rawStatus := func(req *http.Request) int {
		t.Helper()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if st := rawStatus(e.albumRequest("GET", "/v2/albums/"+g.albumID+"/generations/"+task1, tokOwnerA, "", nil)); st != 404 {
		t.Fatalf("GET single generation route = %d, want 404", st)
	}
	if st := rawStatus(e.albumRequest("DELETE", "/v2/albums/"+g.albumID+"/generations/"+task1, tokOwnerA, "", nil)); st != 404 {
		t.Fatalf("DELETE generation route = %d, want 404", st)
	}

	// Cancel racing with dispatch: whoever writes the queued row first wins, the
	// other gets a conflict and the task is never submitted twice or lost.
	race := setupGenCtx(t, genTestStartMs)
	race.addDefaultRefs()
	entered := make(chan struct{})
	release := make(chan struct{})
	race.e.srv.v2.genHooks.afterAuthorizeBeforeSubmit = func(taskID string) error {
		close(entered)
		<-release
		return nil
	}
	race.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultSync, Media: makePNGFor(t, 8, 8, 4, 4, 4), MimeType: "image/png"}
	})
	resp, out = race.request("race-1", tokHost, genReqBody("kitchen", "dress01", "", "竞态"))
	taskR := gen202(t, resp, out)["task_id"].(string)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = race.e.srv.v2.runGenerationTick(context.Background())
	}()
	<-entered
	rowR := race.genRow(taskR)
	decRace := race.e.albumRequest("POST", "/v2/albums/"+race.albumID+"/generations/"+taskR+"/decisions", tokOwnerA, "race-cancel", map[string]any{"resolution": "cancel"})
	decRace.Header.Set("If-Match", fmt.Sprintf(`"%d"`, rowR.Revision))
	rRace, oRace := race.e.doReq(decRace)
	close(release)
	<-done
	if rRace.StatusCode != 409 || errCode(oRace) != "state_conflict" {
		t.Fatalf("cancel during dispatch = %d %v", rRace.StatusCode, oRace)
	}
	if row := race.genRow(taskR); row.State != "completed" {
		t.Fatalf("raced task = %s", row.State)
	}
	if race.mock.submits() != 1 {
		t.Fatalf("raced submits = %d, want 1", race.mock.submits())
	}

	// Cancel racing where cancel wins first: dispatch refuses and no submit.
	race2 := setupGenCtx(t, genTestStartMs)
	race2.addDefaultRefs()
	resp, out = race2.request("race2-1", tokHost, genReqBody("kitchen", "dress01", "", "取消优先"))
	taskR2 := gen202(t, resp, out)["task_id"].(string)
	rowR2 := race2.genRow(taskR2)
	cReq := race2.e.albumRequest("POST", "/v2/albums/"+race2.albumID+"/generations/"+taskR2+"/decisions", tokOwnerA, "race2-cancel", map[string]any{"resolution": "cancel"})
	cReq.Header.Set("If-Match", fmt.Sprintf(`"%d"`, rowR2.Revision))
	if r, o := race2.e.doReq(cReq); r.StatusCode != 200 {
		t.Fatalf("cancel-first = %d %v", r.StatusCode, o)
	}
	race2.tick()
	if row := race2.genRow(taskR2); row.State != "cancelled" || row.DispatchKey.Valid {
		t.Fatalf("cancel-first row = %s dispatch_key=%v", row.State, row.DispatchKey)
	}
	if race2.mock.submits() != 0 {
		t.Fatalf("cancel-first submits = %d, want 0", race2.mock.submits())
	}
}
