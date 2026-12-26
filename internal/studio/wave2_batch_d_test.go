package studio

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/studio/webui"
)

func TestWave2BatchDStudioEmbedAndStaticContracts(t *testing.T) {
	tmp := t.TempDir()
	srv, err := New(Options{
		DefaultWorkDir: filepath.Join(tmp, "work"),
		SettingsStore:  config.NewLocalSettingsStore(filepath.Join(tmp, "settings.json")),
	})
	if err != nil {
		t.Fatalf("studio.New: %v", err)
	}
	t.Cleanup(srv.Shutdown)

	apiTS := httptest.NewServer(srv.APIHandler())
	t.Cleanup(apiTS.Close)

	getAsset := func(asset string) string {
		t.Helper()
		resp, err := apiTS.Client().Get(apiTS.URL + "/canvas/" + asset)
		if err != nil {
			t.Fatalf("GET /canvas/%s: %v", asset, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /canvas/%s status=%d", asset, resp.StatusCode)
		}
		return string(raw)
	}

	html := getAsset("index.html")
	for _, tok := range []string{"pendingSubmissionNotice", "pendingSubmissionSummary", "clearPendingBtn", "stagePublishBtn", "runJobBtn"} {
		if !strings.Contains(html, tok) {
			t.Fatalf("canvas index.html missing %q", tok)
		}
	}

	css := getAsset("styles.css")
	for _, tok := range []string{".studio-root #stagePublishBtn { display: none; }", ".pending-notice"} {
		if !strings.Contains(css, tok) {
			t.Fatalf("canvas styles.css missing %q", tok)
		}
	}

	js := getAsset("app.js")
	for _, forbidden := range []string{`"daily_scene"`, `$("generateBtn")`, `payload.mode !== "batch"`} {
		if strings.Contains(js, forbidden) {
			t.Fatalf("canvas app.js must not contain regressed token %q", forbidden)
		}
	}
	for _, required := range []string{
		`p.id === "life_photo"`,
		"builtinOutfitRef(",
		"builtinSceneRef(",
		"clearPendingSubmission",
		"renderPendingNotice",
		"POLL_MAX_BACKOFF_MS",
		"onSettingsChanged",
		"return {refreshSettings, refreshRefPack, setTargetAlbum, destroy}",
	} {
		if !strings.Contains(js, required) {
			t.Fatalf("canvas app.js missing required token %q", required)
		}
	}
}

func TestWave2BatchDStudioFrontendBehavior(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available in PATH")
	}

	appJS, err := webui.StaticFS.ReadFile("static/app.js")
	if err != nil {
		t.Fatalf("read embedded studio app.js: %v", err)
	}

	tmp := t.TempDir()
	appPath := filepath.Join(tmp, "app.js")
	if err := os.WriteFile(appPath, appJS, 0o600); err != nil {
		t.Fatalf("write temp app.js: %v", err)
	}

	harness := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const crypto = require("node:crypto");

const appCode = fs.readFileSync(process.argv[2], "utf8");
process.on("unhandledRejection", (err) => { console.error("UNHANDLED REJECTION:", err); process.exit(1); });

function makeClassList(el) {
  const set = new Set();
  return {
    add(...cls) { for (const c of cls) set.add(c); },
    remove(...cls) { for (const c of cls) set.delete(c); },
    toggle(c, force) {
      if (force === undefined) {
        if (set.has(c)) { set.delete(c); return false; }
        set.add(c); return true;
      }
      if (force) set.add(c); else set.delete(c);
      return Boolean(force);
    },
    contains(c) { return set.has(c); },
    _set: set,
  };
}

function createElement(tag = "div", id = "") {
  const listeners = new Map();
  const children = [];
  const attrs = new Map();
  const el = {
    tagName: tag.toUpperCase(),
    id,
    value: "",
    textContent: "",
    innerHTML: "",
    title: "",
    type: "",
    checked: false,
    disabled: false,
    hidden: false,
    open: false,
    returnValue: "",
    dataset: {},
    style: {},
    options: [],
    files: [],
    scrollTop: 0,
    naturalWidth: 1024,
    naturalHeight: 1024,
    children,
    className: "",
    classList: makeClassList(),
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    dispatchEvent(evt) {
      const e = evt || { type: "" };
      e.currentTarget = el;
      e.target = e.target || el;
      e.preventDefault = e.preventDefault || (() => {});
      for (const fn of listeners.get(e.type) || []) fn(e);
      return true;
    },
    click() {
      if (el.disabled) return;
      el.dispatchEvent({ type: "click" });
    },
    focus() {},
    scrollIntoView() {},
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
    hasAttribute(k) { return attrs.has(k); },
    removeAttribute(k) { attrs.delete(k); },
    append(...nodes) { children.push(...nodes); },
    appendChild(node) { children.push(node); return node; },
    prepend(...nodes) { children.unshift(...nodes); },
    replaceChildren(...nodes) { children.length = 0; children.push(...nodes); },
    add(opt) { el.options.push(opt); if (!el.value) el.value = opt.value; },
    closest() { return null; },
    querySelector(sel) {
      if (sel === "span") return el._span || (el._span = createElement("span"));
      return null;
    },
    querySelectorAll() { return []; },
    showModal() {
      el.open = true;
      if (el._onShowModal) el._onShowModal(el);
    },
    close(val) {
      if (val !== undefined) el.returnValue = val;
      el.open = false;
      el.dispatchEvent({ type: "close" });
    },
  };
  return el;
}

function createHarness({ hasApiKey = true, initialPending = null, saveToAlbum = null, onSettingsChanged = null, autoConfirmPayment = true, jobFetchMode = "done" } = {}) {
  const elements = new Map();
  const modeBtns = ["single", "batch"].map((m) => {
    const b = createElement("button");
    b.dataset.mode = m;
    b.classList.toggle("active", m === "single");
    return b;
  });

  function getEl(id) {
    if (!elements.has(id)) {
      const tag = id.includes("Modal") || id.includes("Dialog") || id === "lightbox" ? "dialog" : "div";
      const el = createElement(tag, id);
      if (id === "pendingSubmissionNotice" || id === "jobCard" || id === "publishModal" || id === "rerunModal" || id === "jobError" || id === "settingsFeedback") {
        el.classList.add("hidden");
      }
      elements.set(id, el);
    }
    return elements.get(id);
  }

  const rootListeners = new Map();
  const root = {
    getElementById: getEl,
    querySelector(sel) {
      if (sel === '.mode-btn[data-mode="single"]') return modeBtns[0];
      if (sel === '.mode-btn[data-mode="batch"]') return modeBtns[1];
      return null;
    },
    querySelectorAll(sel) {
      if (sel === ".mode-btn") return modeBtns;
      return [];
    },
    addEventListener(type, fn) {
      if (!rootListeners.has(type)) rootListeners.set(type, []);
      rootListeners.get(type).push(fn);
    },
    dispatchEvent() {},
    contains() { return true; },
  };

  const sessionMap = new Map();
  if (initialPending) {
    sessionMap.set("feiyu.studio.pending", JSON.stringify(initialPending));
  }
  const sessionStorage = {
    getItem(k) { return sessionMap.has(k) ? sessionMap.get(k) : null; },
    setItem(k, v) { sessionMap.set(k, String(v)); },
    removeItem(k) { sessionMap.delete(k); },
  };
  const localMap = new Map();
  const localStorage = {
    getItem(k) { return localMap.has(k) ? localMap.get(k) : null; },
    setItem(k, v) { localMap.set(k, String(v)); },
    removeItem(k) { localMap.delete(k); },
  };

  const calls = {
    jobsPosted: [],
    estimates: [],
    publishPosted: 0,
    settingsPosted: [],
    jobPolls: 0,
    paymentModalOpens: 0,
    settingsModalOpens: 0,
  };

  getEl("paymentDialog")._onShowModal = (dlg) => {
    calls.paymentModalOpens += 1;
    if (autoConfirmPayment) {
      queueMicrotask(() => dlg.close("confirm"));
    } else {
      queueMicrotask(() => dlg.close("cancel"));
    }
  };
  getEl("settingsModal")._onShowModal = () => {
    calls.settingsModalOpens += 1;
  };

  const scheduledTimers = [];
  let nextTimerId = 1;
  const fakeSetTimeout = (fn, ms = 0) => {
    const id = nextTimerId++;
    scheduledTimers.push({ id, fn, ms, cleared: false });
    return id;
  };
  const fakeClearTimeout = (id) => {
    const t = scheduledTimers.find((x) => x.id === id);
    if (t) t.cleared = true;
  };

  const bootstrapPayload = {
    ok: true,
    id: "volcengine_seedream",
    provider: "volcengine_seedream",
    label: "火山方舟",
    default_work_dir: "/tmp/work",
    has_api_key: hasApiKey,
    models: [{ id: "doubao-seedream-5-0-flash-260915", label: "5.0 Flash", supports_transparent: false }],
    presets: [
      {
        id: "face_anchor",
        stage_id: "stage_1",
        name: "正脸锚图",
        model: "doubao-seedream-5-0-flash-260915",
        size: "1536x1536",
        transparent: false,
        shot_mode: "standard",
        scene_tag: "portrait_anchor",
        prompt: "face prompt",
        reference_slots: [{ position: 1, label: "原图", required: true }],
      },
      {
        id: "life_photo",
        stage_id: "stage_3",
        name: "生活照打底",
        model: "doubao-seedream-5-0-flash-260915",
        size: "1920x1080",
        transparent: false,
        shot_mode: "fixed_plate",
        scene_tag: "desk",
        prompt: "life prompt",
        reference_slots: [
          { position: 1, label: "透明立绘", required: true },
          { position: 2, label: "2D 空镜", required: true },
        ],
      },
    ],
    builtin_outfits: [{ id: "home_casual", name: "居家休闲风", preview_url: "/api/studio/outfits/home_casual/file" }],
    builtin_scenes: [{ id: "study_desk_day", name: "书桌傍晚", preview_url: "/api/studio/scenes/study_desk_day/file", scene_tag: "desk" }],
    library: { paths: {}, status: {}, characters: [], scenes: [], outfits: [] },
    replenish: { has_api_key: hasApiKey, config: { enabled: false, preset: "conservative", max_daily_count: 2, min_interval_minutes: 120, max_daily_cny: 1.0, model: "doubao-seedream-5-0-flash-260915" } },
    ref_thumbs: { outfits: [], scenes: [] },
    refpack: { status: "idle", references_ready: false },
  };

  let currentHasKey = hasApiKey;
  const fakeFetch = async (url, opts = {}) => {
    const method = (opts.method || "GET").toUpperCase();
    const jsonResp = (status, body) => ({
      ok: status >= 200 && status < 300,
      status,
      async json() { return body; },
    });
    if (url.startsWith("/api/studio/bootstrap")) return jsonResp(200, { ...bootstrapPayload, has_api_key: currentHasKey });
    if (url.startsWith("/api/presets")) {
      return jsonResp(200, {
        ok: true,
        default_provider: "volcengine_seedream",
        channel: { id: "volcengine_seedream", provider: "volcengine_seedream", label: "火山方舟" },
        models: bootstrapPayload.models,
        presets: bootstrapPayload.presets,
      });
    }
    if (url.startsWith("/api/settings") && method === "GET") {
      return jsonResp(200, { provider: "volcengine_seedream", has_api_key: currentHasKey, api_key_masked: currentHasKey ? "****1234" : "", source: currentHasKey ? "local" : "none" });
    }
    if (url.startsWith("/api/settings") && method === "POST") {
      const body = JSON.parse(opts.body || "{}");
      calls.settingsPosted.push(body);
      currentHasKey = Boolean(body.api_key || body.volcengine_api_key);
      return jsonResp(200, { provider: "volcengine_seedream", has_api_key: currentHasKey, api_key_masked: currentHasKey ? "****9999" : "", source: currentHasKey ? "local" : "none" });
    }
    if (url.startsWith("/api/studio/characters")) return jsonResp(200, { ok: true, active_character_id: "dafeyu", characters: [] });
    if (url.startsWith("/api/studio/gallery/publish")) {
      calls.publishPosted += 1;
      return jsonResp(200, { ok: true });
    }
    if (url.startsWith("/api/studio/gallery")) {
      return jsonResp(200, {
        ok: true,
        work_dir: "/tmp/work",
        items: [{ shot_id: "shot_01", output_rel_path: "shot_01.png", abs_path: "/tmp/work/shot_01.png", url: "/api/studio/file?p=shot_01.png", thumb_url: "/api/studio/file?p=shot_01.png" }],
      });
    }
    if (url.startsWith("/api/studio/ref-thumbs")) return jsonResp(200, { ok: true, outfits: [], scenes: [] });
    if (url.startsWith("/api/studio/estimate")) {
      const body = JSON.parse(opts.body || "{}");
      calls.estimates.push(body);
      return jsonResp(200, {
        ok: true,
        plan_id: "plan_" + calls.estimates.length,
        total_cny: 0.12,
        total_usd: 0,
        currency: "CNY",
        eta_text: "约 12 秒",
        count: 1,
        skipped: 0,
        breakdown: [{ action: "generate", output_rel_path: "shot_01.png" }],
        warnings: [],
      });
    }
    if (url.startsWith("/api/studio/jobs") && method === "POST") {
      const body = JSON.parse(opts.body || "{}");
      calls.jobsPosted.push({ headers: opts.headers || {}, body });
      return jsonResp(200, { ok: true, job_id: "0123456789abcdef0123456789abcdef", eta_text: "约 12 秒" });
    }
    if (url.startsWith("/api/studio/jobs/") && method === "GET") {
      calls.jobPolls += 1;
      if (jobFetchMode === "network_error") {
        throw new Error("ECONNREFUSED");
      }
      return jsonResp(200, { ok: true, job: { status: "done", elapsed_seconds: 1.2, total: 1, completed: 1, logs: ["done"] } });
    }
    return jsonResp(200, { ok: true });
  };

  const sandbox = {
    window: {},
    document: {
      currentScript: { hasAttribute: (a) => a === "data-canvas" },
      documentElement: { dataset: { theme: "dark" } },
      body: createElement("body"),
      createElement: (tag) => createElement(tag),
      addEventListener() {},
    },
    Option: function Option(text, value) { return { text, value }; },
    Event: function Event(type) { this.type = type; },
    AbortController,
    crypto: { getRandomValues: (arr) => crypto.randomFillSync(arr) },
    sessionStorage,
    localStorage,
    setTimeout: fakeSetTimeout,
    clearTimeout: fakeClearTimeout,
    setInterval: fakeSetTimeout,
    clearInterval: fakeClearTimeout,
    fetch: fakeFetch,
    URL,
    URLSearchParams,
    console,
  };
  sandbox.window = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(appCode, sandbox);

  async function mount() {
    return sandbox.window.mountStudioCanvas({
      root,
      fetch: fakeFetch,
      media: (u) => u,
      saveToAlbum,
      onSettingsChanged,
    });
  }

  return { mount, getEl, calls, sessionStorage, scheduledTimers, modeBtns };
}

(async () => {
  // 1. P0-04: Quick start populates ref objects (not raw strings), selects life_photo, triggers #runJobBtn -> payment dialog -> POST /api/studio/jobs
  {
    const h = createHarness({ hasApiKey: true, autoConfirmPayment: true });
    const api = await h.mount();
    assert.equal(typeof api.destroy, "function", "mountStudioCanvas must expose destroy()");
    h.getEl("onboardQuickStartBtn").click();
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    assert.equal(h.calls.paymentModalOpens, 1, "quick start must open payment confirmation via #runJobBtn; calls=" + JSON.stringify(h.calls) + " runBtnDisabled=" + h.getEl("runJobBtn").disabled);
    assert.equal(h.calls.jobsPosted.length, 1, "quick start must submit job after confirmation");
    const submitted = h.calls.jobsPosted[0].body;
    assert.equal(submitted.preset_id, "life_photo", "quick start must select life_photo preset");
    assert.deepEqual(submitted.ref_images, ["builtin_outfit:home_casual", "builtin_scene:study_desk_day"], "quick start must populate valid ref object paths (never undefined)");
    api.destroy();
  }

  // 2. P0-04: Embedded mode hides & disables #stagePublishBtn and blocks publish modal
  {
    const h = createHarness({ hasApiKey: true, saveToAlbum: async () => {} });
    const api = await h.mount();
    const pubBtn = h.getEl("stagePublishBtn");
    assert.equal(pubBtn.hidden, true, "embedded mode must hide #stagePublishBtn");
    assert.equal(pubBtn.disabled, true, "embedded mode must disable #stagePublishBtn");
    assert.equal(pubBtn.classList.contains("hidden"), true, "embedded mode must add hidden class to #stagePublishBtn");
    pubBtn.disabled = false;
    pubBtn.click();
    assert.equal(h.getEl("publishModal").classList.contains("hidden"), true, "embedded mode must never open #publishModal");
    assert.equal(h.calls.publishPosted, 0, "embedded mode must never post to V1 publish endpoint");
    api.destroy();
  }

  // 3. P1-04: Residual feiyu.studio.pending on init() NEVER auto-submits, shows notice, clearPendingBtn clears it, and new submit is NEVER hijacked or confirmation-bypassed
  {
    const stalePending = {
      key: "stale_key_123",
      body: { mode: "single", work_dir: "/tmp/work", prompt: "OLD_STALE_PROMPT", ref_images: ["builtin_outfit:home_casual"] },
    };
    const h = createHarness({ hasApiKey: true, initialPending: stalePending, autoConfirmPayment: true });
    const api = await h.mount();
    await new Promise((r) => setImmediate(r));
    assert.equal(h.calls.jobsPosted.length, 0, "init() must NEVER auto-submit pending paid job");
    assert.equal(h.getEl("pendingSubmissionNotice").classList.contains("hidden"), false, "init() must show pending notice");

    // Modify prompt and click #runJobBtn without clearing first -> must still confirm and submit NEW prompt, not OLD_STALE_PROMPT
    h.getEl("promptInput").value = "NEW_USER_PROMPT";
    // Fill required slot for face_anchor via quick-start or direct click on onboardQuickStartBtn? Let's switch to batch or click clearPendingBtn after testing hijack!
    // First test hijack prevention using batch mode with valid JSON so required single-mode ref slots don't block
    h.modeBtns[1].click();
    h.getEl("batchJsonInput").value = JSON.stringify({ shots: [{ shot_id: "new_shot", prompt: "NEW_USER_PROMPT" }] });
    h.getEl("runJobBtn").disabled = false;
    h.getEl("runJobBtn").click();
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    assert.equal(h.calls.paymentModalOpens, 1, "new submit with residual pending must NOT skip payment confirmation");
    assert.equal(h.calls.jobsPosted.length, 1, "new submit should proceed after confirmation");
    assert.equal(h.calls.jobsPosted[0].body.mode, "batch", "new submit must NOT be hijacked by stale single-mode pending");
    assert.equal(h.calls.jobsPosted[0].body.batch_shots[0].prompt, "NEW_USER_PROMPT", "new submit must use new user payload");
    assert.equal(h.sessionStorage.getItem("feiyu.studio.pending"), null, "pending must be cleared after definitive response");
    api.destroy();
  }

  // 4. P1-04: clearPendingBtn removes residual sessionStorage entry and hides notice
  {
    const stalePending = { key: "k2", body: { mode: "single", work_dir: "/tmp/work", prompt: "OLD" } };
    const h = createHarness({ hasApiKey: true, initialPending: stalePending });
    const api = await h.mount();
    assert.equal(h.getEl("pendingSubmissionNotice").classList.contains("hidden"), false);
    h.getEl("clearPendingBtn").click();
    assert.equal(h.sessionStorage.getItem("feiyu.studio.pending"), null, "clearPendingBtn must clear sessionStorage");
    assert.equal(h.getEl("pendingSubmissionNotice").classList.contains("hidden"), true, "clearPendingBtn must hide notice");
    api.destroy();
  }

  // 5. P1-04: Batch mode without API Key is intercepted before payment dialog and job POST
  {
    const h = createHarness({ hasApiKey: false, autoConfirmPayment: true });
    const api = await h.mount();
    h.modeBtns[1].click();
    h.getEl("batchJsonInput").value = JSON.stringify({ shots: [{ shot_id: "b1", prompt: "batch test" }] });
    h.getEl("runJobBtn").disabled = false;
    h.getEl("runJobBtn").click();
    await new Promise((r) => setImmediate(r));
    assert.equal(h.calls.paymentModalOpens, 0, "batch mode without API key must NOT open payment dialog");
    assert.equal(h.calls.jobsPosted.length, 0, "batch mode without API key must NOT post job");
    assert.equal(h.calls.settingsModalOpens, 1, "batch mode without API key must open settings modal");
    api.destroy();
  }

  // 6. P2-02: PollJob exponential backoff on network errors + destroy() cancels timers + onSettingsChanged callback
  {
    let settingsChangedPayload = null;
    const h = createHarness({
      hasApiKey: true,
      autoConfirmPayment: true,
      jobFetchMode: "network_error",
      onSettingsChanged: (d) => { settingsChangedPayload = d; },
    });
    const api = await h.mount();

    // Test onSettingsChanged when saving Key in settings modal
    h.getEl("settingsModal").open = true;
    h.getEl("builtinProviderPanel").hidden = false;
    h.getEl("apiKeyInput").value = "ark-new-key-9999";
    h.getEl("saveKeyBtn").click();
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    assert.ok(settingsChangedPayload && settingsChangedPayload.has_api_key === true, "saving key must invoke onSettingsChanged");

    // Start a job whose poll fails with network error -> verify backoff delays grow (1600, 3200, 5000) and destroy stops polling
    h.scheduledTimers.length = 0;
    h.modeBtns[1].click();
    h.getEl("batchJsonInput").value = JSON.stringify({ shots: [{ shot_id: "p1", prompt: "poll test" }] });
    h.getEl("runJobBtn").disabled = false;
    h.getEl("runJobBtn").click();
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));

    const pollDelays = [];
    for (let i = 0; i < 4; i++) {
      const next = h.scheduledTimers.find((t) => !t.cleared && t.ms !== 2050 && t.ms !== 2800);
      assert.ok(next, "expected scheduled poll timer at step " + i);
      next.cleared = true;
      pollDelays.push(next.ms);
      await next.fn();
    }
    assert.deepEqual(pollDelays, [0, 1600, 3200, 5000], "pollJob must back off exponentially up to 5000ms");

    api.destroy();
    const activeAfterDestroy = h.scheduledTimers.filter((t) => !t.cleared && t.ms !== 2050 && t.ms !== 2800);
    assert.equal(activeAfterDestroy.length, 0, "destroy() must cancel active poll timers");
  }
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
`

	scriptPath := filepath.Join(tmp, "verify_studio.js")
	if err := os.WriteFile(scriptPath, []byte(harness), 0o600); err != nil {
		t.Fatalf("write temp harness: %v", err)
	}

	cmd := exec.Command(nodeBin, scriptPath, appPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node frontend behavior test failed: %v\n%s", err, string(out))
	}
}
