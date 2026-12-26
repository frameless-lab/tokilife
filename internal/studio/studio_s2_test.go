package studio

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife"
	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/studio/webui"
)

func TestStudioS2StyleAnchorPreviewRoute(t *testing.T) {
	tmp := t.TempDir()
	srv, err := New(Options{
		DefaultWorkDir: filepath.Join(tmp, "work"),
		SettingsStore:  config.NewLocalSettingsStore(filepath.Join(tmp, "settings.json")),
	})
	if err != nil {
		t.Fatalf("studio.New: %v", err)
	}
	t.Cleanup(srv.Shutdown)

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// GET returns 200, image/png, nosniff, and exact bytes matching tokilife.StyleAnchorPNG.
	resp, err := ts.Client().Get(ts.URL + "/api/studio/style-anchor/file")
	if err != nil {
		t.Fatalf("GET style-anchor: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET status=%d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type=%q, want image/png", ct)
	}
	if nosniff := resp.Header.Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("X-Content-Type-Options=%q, want nosniff", nosniff)
	}
	if cc := resp.Header.Get("Cache-Control"); cc == "" {
		t.Fatalf("Cache-Control header must be set")
	}
	if !bytes.Equal(body, tokilife.StyleAnchorPNG) {
		t.Fatalf("GET body length=%d does not match StyleAnchorPNG length=%d", len(body), len(tokilife.StyleAnchorPNG))
	}

	// HEAD returns 200 with empty body.
	headResp, err := ts.Client().Head(ts.URL + "/api/studio/style-anchor/file")
	if err != nil {
		t.Fatalf("HEAD style-anchor: %v", err)
	}
	headBody, _ := io.ReadAll(headResp.Body)
	_ = headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK || len(headBody) != 0 {
		t.Fatalf("HEAD status=%d len=%d, want 200 and 0", headResp.StatusCode, len(headBody))
	}

	// POST is rejected with 405 Method Not Allowed.
	postResp, err := ts.Client().Post(ts.URL+"/api/studio/style-anchor/file", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("POST style-anchor: %v", err)
	}
	_ = postResp.Body.Close()
	if postResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST status=%d, want 405", postResp.StatusCode)
	}
}

func TestStudioS2LayoutOrderAndStaticContracts(t *testing.T) {
	rawHTML, err := webui.StaticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}
	html := string(rawHTML)

	// P2-7: Prompt block must appear AFTER reference block and BEFORE refShowcaseSection.
	refIdx := strings.Index(html, `id="refControlBlock"`)
	promptIdx := strings.Index(html, `id="promptControlBlock"`)
	showcaseIdx := strings.Index(html, `id="refShowcaseSection"`)
	if refIdx < 0 || promptIdx < 0 || showcaseIdx < 0 {
		t.Fatalf("missing expected section IDs: ref=%d prompt=%d showcase=%d", refIdx, promptIdx, showcaseIdx)
	}
	if !(refIdx < promptIdx && promptIdx < showcaseIdx) {
		t.Fatalf("control-scroll order must be refControlBlock < promptControlBlock < refShowcaseSection, got %d, %d, %d",
			refIdx, promptIdx, showcaseIdx)
	}

	// P2-5 & P2-8 required DOM tokens.
	for _, tok := range []string{
		`id="stagePromoteBtn"`,
		"确认并进入下一阶段",
		`id="styleAnchorField"`,
		`id="styleAnchorCheck"`,
		`id="styleAnchorPreviewBtn"`,
		`id="styleAnchorThumb"`,
		`id="refShowcaseGrid"`,
	} {
		if !strings.Contains(html, tok) {
			t.Fatalf("index.html missing required token %q", tok)
		}
	}
}

func TestStudioS2FrontendBehavior(t *testing.T) {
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

function makeClassList() {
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
  let _innerHTML = "";
  const el = {
    tagName: tag.toUpperCase(),
    id,
    value: "",
    placeholder: "",
    textContent: "",
    get innerHTML() { return _innerHTML; },
    set innerHTML(v) { _innerHTML = String(v); if (_innerHTML === "") children.length = 0; },
    title: "",
    src: "",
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
    offsetTop: 220,
    scrollCalls: [],
    naturalWidth: 1024,
    naturalHeight: 1024,
    children,
    parentNode: null,
    className: "",
    classList: makeClassList(),
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    dispatchEvent(evt) {
      const e = evt || { type: "" };
      e.target = e.target || el;
      e.preventDefault = e.preventDefault || (() => {});
      let cur = el;
      while (cur) {
        e.currentTarget = cur;
        for (const fn of (cur._listeners?.get(e.type) || [])) fn(e);
        cur = cur.parentNode;
      }
      return true;
    },
    click() {
      if (el.disabled) return;
      el.dispatchEvent({ type: "click" });
    },
    focus() {},
    scrollIntoView(opts) { el.scrollCalls.push({ kind: "scrollIntoView", opts }); },
    scrollTo(opts) { el.scrollCalls.push({ kind: "scrollTo", opts }); },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
    hasAttribute(k) { return attrs.has(k); },
    removeAttribute(k) { attrs.delete(k); },
    append(...nodes) {
      for (const n of nodes) {
        if (n && typeof n === "object") { n.parentNode = el; children.push(n); }
      }
    },
    appendChild(node) {
      if (node && typeof node === "object") { node.parentNode = el; children.push(node); }
      return node;
    },
    prepend(...nodes) {
      for (const n of [...nodes].reverse()) {
        if (n && typeof n === "object") { n.parentNode = el; children.unshift(n); }
      }
    },
    replaceChildren(...nodes) {
      children.length = 0;
      for (const n of nodes) {
        if (n && typeof n === "object") { n.parentNode = el; children.push(n); }
      }
    },
    add(opt) { el.options.push(opt); if (!el.value) el.value = opt.value; },
    matches(sel) {
      if (sel === ".film-frame") return el.className.split(/\s+/).includes("film-frame");
      return false;
    },
    closest(sel) {
      let cur = el;
      while (cur) {
        if (cur.matches && cur.matches(sel)) return cur;
        cur = cur.parentNode;
      }
      return null;
    },
    querySelector(sel) {
      if (sel === "span") return el._span || (el._span = createElement("span"));
      return null;
    },
    querySelectorAll() { return []; },
    showModal() { el.open = true; },
    close(val) { if (val !== undefined) el.returnValue = val; el.open = false; },
    _listeners: listeners,
  };
  return el;
}

function createHarness() {
  const elements = new Map();
  const modeBtns = ["single", "batch"].map((m) => {
    const b = createElement("button");
    b.dataset.mode = m;
    b.classList.toggle("active", m === "single");
    return b;
  });
  const controlScroll = createElement("div");
  controlScroll.className = "control-scroll";

  function getEl(id) {
    if (!elements.has(id)) {
      const tag = id.includes("Modal") || id.includes("Dialog") || id === "lightbox" ? "dialog" : "div";
      const el = createElement(tag, id);
      if (["pendingSubmissionNotice", "jobCard", "publishModal", "rerunModal", "jobError", "settingsFeedback", "sisterShotModeBar"].includes(id)) {
        el.classList.add("hidden");
      }
      elements.set(id, el);
    }
    return elements.get(id);
  }

  const root = {
    getElementById: getEl,
    querySelector(sel) {
      if (sel === '.mode-btn[data-mode="single"]') return modeBtns[0];
      if (sel === '.mode-btn[data-mode="batch"]') return modeBtns[1];
      if (sel === '.control-scroll') return controlScroll;
      return null;
    },
    querySelectorAll(sel) {
      if (sel === ".mode-btn") return modeBtns;
      if (sel === ".recipe-card") return getEl("starterRecipeBar").children;
      return [];
    },
    addEventListener() {},
    dispatchEvent() {},
    contains() { return true; },
  };

  const sessionMap = new Map();
  const localMap = new Map();
  const storageOf = (m) => ({
    getItem(k) { return m.has(k) ? m.get(k) : null; },
    setItem(k, v) { m.set(k, String(v)); },
    removeItem(k) { m.delete(k); },
  });

  const presets = [
    {
      id: "face_anchor", stage_id: "stage_1", name: "阶段1 正脸锚",
      provider: "volcengine_seedream", model: "doubao-seedream-5-5-261028", size: "1536x1536",
      transparent: false, shot_mode: "standard", scene_tag: "portrait_anchor",
      prompt_template: "正脸模板", prompt_without_style_anchor: "正脸模板", use_builtin_style_anchor: true,
      reference_slots: [{ position: 1, label: "原图", required: true }],
    },
    {
      id: "fullbody_transparent", stage_id: "stage_2", name: "阶段2 全身透明底",
      provider: "volcengine_seedream", model: "doubao-seedream-5-5-261028", size: "1280x1920",
      transparent: true, shot_mode: "standard", scene_tag: "fullbody_transparent",
      prompt_template: "全身模板", prompt_without_style_anchor: "全身模板", use_builtin_style_anchor: true,
      reference_slots: [{ position: 1, label: "正脸锚图", required: true }, { position: 2, label: "参考穿搭", required: false }],
    },
    {
      id: "life_photo", stage_id: "stage_3b", name: "阶段3B 第一人称自拍",
      provider: "volcengine_seedream", model: "doubao-seedream-5-5-261028", size: "1200x1600",
      transparent: false, shot_mode: "same_room_reangle", scene_tag: "desk",
      prompt_template: "第一人称自拍模板", prompt_without_style_anchor: "第一人称自拍模板", use_builtin_style_anchor: false,
      reference_slots: [{ position: 1, label: "角色透明全身立绘", required: true }, { position: 2, label: "同房间 2D 空镜", required: true }],
    },
    {
      id: "life_photo_pro", stage_id: "stage_4", name: "阶段4 第一人称随手拍",
      provider: "volcengine_seedream", model: "doubao-seedream-5-5-261028", size: "1200x1600",
      transparent: false, shot_mode: "same_room_reangle", scene_tag: "sofa",
      prompt_template: "第一人称随手拍模板", prompt_without_style_anchor: "第一人称随手拍模板", use_builtin_style_anchor: false,
      reference_slots: [{ position: 1, label: "角色立绘或自拍（仅参考衣袖穿搭）", required: true }, { position: 2, label: "同房间 2D 空镜", required: true }],
    },
  ];
  const models = [
    { id: "doubao-seedream-5-0-flash-260915", label: "Seedream 5.0 Flash", supports_transparent: false },
    { id: "doubao-seedream-5-5-261028", label: "Seedream 5.5 旗舰", supports_transparent: true },
  ];

  const galleryItems = [
    { shot_id: "shot_1_face", preset_id: "face_anchor", scene_tag: "portrait_anchor", output_rel_path: "shot_1.png", abs_path: "/tmp/work/shot_1.png", url: "/api/studio/file?p=shot_1.png" },
    { shot_id: "shot_2_body", preset_id: "fullbody_transparent", scene_tag: "fullbody_transparent", output_rel_path: "shot_2.png", abs_path: "/tmp/work/shot_2.png", url: "/api/studio/file?p=shot_2.png" },
    { shot_id: "shot_3_life", preset_id: "life_photo", scene_tag: "sofa", output_rel_path: "shot_3.png", abs_path: "/tmp/work/shot_3.png", url: "/api/studio/file?p=shot_3.png" },
    { shot_id: "shot_4_sister", preset_id: "life_photo_pro", scene_tag: "sofa", output_rel_path: "shot_4.png", abs_path: "/tmp/work/shot_4.png", url: "/api/studio/file?p=shot_4.png" },
    { shot_id: "shot_5_loose", preset_id: "", scene_tag: "standalone", output_rel_path: "shot_5.png", abs_path: "/tmp/work/shot_5.png", url: "/api/studio/file?p=shot_5.png" },
  ];

  const fakeFetch = async (url) => {
    const jsonResp = (status, body) => ({ ok: status >= 200 && status < 300, status, async json() { return body; } });
    if (url.startsWith("/api/studio/bootstrap")) {
      return jsonResp(200, {
        ok: true,
        channel: { id: "volcengine_seedream", provider: "volcengine_seedream", label: "火山方舟" },
        default_provider: "volcengine_seedream",
        default_work_dir: "/tmp/work",
        has_api_key: true,
        models,
        presets,
        builtin_outfits: [{ id: "home_casual", name: "居家休闲风", preview_url: "/api/studio/outfits/home_casual/file" }],
        builtin_scenes: [{ id: "bedroom_cozy_night", name: "卧室柔光", time_slot: "late_night", scene_tag: "bed", preview_url: "/api/studio/scenes/bedroom_cozy_night/file" }],
        library: { paths: {}, status: {}, characters: [], scenes: [], outfits: [] },
        replenish: { has_api_key: true, config: { enabled: false, preset: "conservative", max_daily_count: 2, min_interval_minutes: 120, max_daily_cny: 1.0, model: "doubao-seedream-5-5-261028" } },
        ref_thumbs: {
          outfits: [{ id: "o1", name: "冬日学院风", thumb_url: "/api/studio/ref-thumbs/file/outfits/o1.webp" }],
          scenes: [
            { id: "s1", name: "深夜客厅", thumb_url: "/api/studio/ref-thumbs/file/scenes/s1.webp" },
            { id: "s2", name: "傍晚书桌", thumb_url: "/api/studio/ref-thumbs/file/scenes/s2.webp" },
          ],
        },
        refpack: { status: "idle", references_ready: false },
      });
    }
    if (url.startsWith("/api/presets")) {
      return jsonResp(200, { ok: true, default_provider: "volcengine_seedream", channel: { id: "volcengine_seedream", provider: "volcengine_seedream", label: "火山方舟" }, models, presets });
    }
    if (url.startsWith("/api/settings")) return jsonResp(200, { provider: "volcengine_seedream", has_api_key: true, api_key_masked: "****1234", source: "local" });
    if (url.startsWith("/api/studio/characters")) return jsonResp(200, { ok: true, active_character_id: "dafeyu", characters: [] });
    if (url.startsWith("/api/studio/gallery")) return jsonResp(200, { ok: true, work_dir: "/tmp/work", items: galleryItems });
    if (url.startsWith("/api/studio/estimate")) return jsonResp(200, { ok: true, plan_id: "p1", total_cny: 0.23, total_usd: 0, currency: "CNY", eta_text: "约 20 秒", count: 1, skipped: 0, breakdown: [], warnings: [] });
    return jsonResp(200, { ok: true });
  };

  const sandbox = {
    window: {},
    location: { origin: "http://127.0.0.1:7865", href: "http://127.0.0.1:7865/" },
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
    sessionStorage: storageOf(sessionMap),
    localStorage: storageOf(localMap),
    setTimeout: () => 1,
    clearTimeout: () => {},
    setInterval: () => 1,
    clearInterval: () => {},
    fetch: fakeFetch,
    URL,
    URLSearchParams,
    console,
  };
  sandbox.window = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(appCode, sandbox);

  async function mount() {
    return sandbox.window.mountStudioCanvas({ root, fetch: fakeFetch, media: (u) => "/mounted" + u });
  }
  function clickRecipe(id) {
    const card = getEl("starterRecipeBar").children.find((c) => c.dataset.recipe === id);
    assert.ok(card, "recipe card not found: " + id);
    card.click();
  }
  return { mount, getEl, clickRecipe, controlScroll };
}

(async () => {
  const h = createHarness();
  const api = await h.mount();
  for (let i = 0; i < 4; i++) await new Promise((r) => setImmediate(r));

  // Initial load MUST NOT auto-scroll .control-scroll
  assert.equal(h.controlScroll.scrollCalls.length, 0, "initial mount must not auto-scroll control-scroll");

  // P2-8: Style anchor preview thumb uses media() prefix and opens lightbox on click
  assert.equal(h.getEl("styleAnchorThumb").src, "/mounted/api/studio/style-anchor/file", "styleAnchorThumb must load via media() helper");
  h.getEl("styleAnchorPreviewBtn").click();
  assert.equal(h.getEl("lightbox").open, true, "clicking styleAnchorPreviewBtn must open lightbox");
  assert.equal(h.getEl("lbImg").src, "/mounted/api/studio/style-anchor/file", "lightbox image must use style-anchor preview URL");
  h.getEl("lightbox").close();

  // P2-7: Stage 1 (face_anchor) hides refShowcaseSection
  assert.equal(h.getEl("refShowcaseSection").classList.contains("hidden"), true, "stage 1 must hide refShowcaseSection");
  assert.ok(h.getEl("promptInput").placeholder.includes("01"), "stage 1 placeholder must align with stage 01");

  // P2-7: Clicking stage 2 (fullbody_transparent) scrolls to ref section and shows ONLY outfits tab
  h.clickRecipe("fullbody_transparent");
  assert.equal(h.controlScroll.scrollCalls.length, 1, "switching recipe must scroll .control-scroll to reference section");
  assert.equal(h.getEl("refShowcaseSection").classList.contains("hidden"), false, "stage 2 must show refShowcaseSection");
  assert.equal(h.getEl("showcaseTabOutfits").classList.contains("hidden"), false, "stage 2 must show outfits tab");
  assert.equal(h.getEl("showcaseTabScenes").classList.contains("hidden"), true, "stage 2 must hide scenes tab");
  assert.equal(h.getEl("refShowcaseGrid").children.length, 1, "stage 2 must render outfit cards");
  assert.ok(h.getEl("promptInput").placeholder.includes("02"), "stage 2 placeholder must align with stage 02");

  // P2-7: Clicking stage 3 (life_photo) shows ONLY scenes tab
  h.clickRecipe("life_photo");
  assert.equal(h.controlScroll.scrollCalls.length, 2, "switching to stage 3 must scroll .control-scroll");
  assert.equal(h.getEl("refShowcaseSection").classList.contains("hidden"), false, "stage 3 must show refShowcaseSection");
  assert.equal(h.getEl("showcaseTabOutfits").classList.contains("hidden"), true, "stage 3 must hide outfits tab");
  assert.equal(h.getEl("showcaseTabScenes").classList.contains("hidden"), false, "stage 3 must show scenes tab");
  assert.equal(h.getEl("refShowcaseGrid").children.length, 2, "stage 3 must render scene cards");
  assert.ok(h.getEl("promptInput").placeholder.includes("03"), "stage 3 placeholder must align with stage 03");

  // P2-8 & S3: Batch sample button aligns with active stage (1200x1600 + same_room_reangle + first-person) and contains no legacy "午后"
  h.getEl("fillSampleBatchBtn").click();
  const sampleLife = JSON.parse(h.getEl("batchJsonInput").value);
  assert.equal(sampleLife.shots.length, 1, "stage 3 sample should match active stage");
  assert.equal(sampleLife.shots[0].model, "doubao-seedream-5-5-261028", "stage 3 sample must use 5.5 flagship");
  assert.equal(sampleLife.shots[0].size, "1200x1600", "stage 3 sample must use 1200x1600");
  assert.equal(sampleLife.shots[0].shot_mode, "same_room_reangle", "stage 3 sample must use same_room_reangle");
  assert.ok(sampleLife.shots[0].prompt.includes("前置镜头第一人称自拍视角，单臂自然伸向画面边缘之外，拍摄设备完全在画框外，画面中严禁出现手机或相机本体"));
  assert.doesNotMatch(sampleLife.shots[0].prompt, /手持手机|举起手机/);
  assert.equal(sampleLife.shots[0].prompt.includes("午后"), false, "stage 3 sample must not contain legacy 午后");

  // Stage 4 (life_photo_pro): scenes only + Flash 1200x1600 same_room_reangle faceless POV batch sample
  h.clickRecipe("life_photo_pro");
  assert.equal(h.getEl("showcaseTabOutfits").classList.contains("hidden"), true, "stage 4 must hide outfits tab");
  assert.equal(h.getEl("showcaseTabScenes").classList.contains("hidden"), false, "stage 4 must show scenes tab");
  assert.ok(h.getEl("promptInput").placeholder.includes("04"), "stage 4 placeholder must align with stage 04");
  h.getEl("fillSampleBatchBtn").click();
  const sampleSister = JSON.parse(h.getEl("batchJsonInput").value);
  assert.equal(sampleSister.shots[0].model, "doubao-seedream-5-5-261028", "stage 4 sample must use 5.5 flagship");
  assert.equal(sampleSister.shots[0].size, "1200x1600", "stage 4 sample must use 1200x1600");
  assert.equal(sampleSister.shots[0].shot_mode, "same_room_reangle", "stage 4 sample must use same_room_reangle");
  assert.equal(sampleSister.shots[0].prompt.includes("不露脸"), true, "stage 4 sample must describe faceless POV");

  // P2-5 & S3: #stagePromoteBtn copy adapts to selected gallery item stage
  const frames = h.getEl("galleryGrid").children;
  assert.equal(frames.length, 5, "expected 5 gallery frames");
  const labelFor = (title) => {
    const f = frames.find((x) => x.title === title);
    assert.ok(f, "frame not found: " + title);
    f.click();
    return h.getEl("stagePromoteBtn").querySelector("span").textContent;
  };
  assert.equal(labelFor("shot_1_face"), "确认并进入下一阶段");
  assert.equal(labelFor("shot_2_body"), "确认并进入下一阶段");
  assert.equal(labelFor("shot_3_life"), "确认并进入下一阶段");
  assert.equal(labelFor("shot_4_sister"), "设为随手拍参考");
  assert.equal(labelFor("shot_5_loose"), "设为图1参考");

  api.destroy();
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
`

	scriptPath := filepath.Join(tmp, "verify_studio_s2.js")
	if err := os.WriteFile(scriptPath, []byte(harness), 0o600); err != nil {
		t.Fatalf("write temp harness: %v", err)
	}

	cmd := exec.Command(nodeBin, scriptPath, appPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node studio-s2 frontend behavior test failed: %v\n%s", err, string(out))
	}
}
