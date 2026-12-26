package studio

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife/internal/studio/webui"
)

func TestStudioS4StaticContracts(t *testing.T) {
	rawCSS, err := webui.StaticFS.ReadFile("static/styles.css")
	if err != nil {
		t.Fatalf("read styles.css: %v", err)
	}
	css := string(rawCSS)
	if !strings.Contains(css, ".control-scroll { position: relative;") {
		t.Fatalf("styles.css .control-scroll must set position: relative")
	}
	for _, forbidden := range []string{"--warn", "--warn-bg", "badge warn"} {
		if strings.Contains(css, forbidden) {
			t.Fatalf("styles.css must not reintroduce forbidden token %q", forbidden)
		}
	}

	for _, name := range []string{"static/app.js", "static/index.html"} {
		raw, err := webui.StaticFS.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if strings.Contains(string(raw), "设为参考图") {
			t.Fatalf("%s must not contain legacy button text 设为参考图", name)
		}
	}
}

func TestStudioS4FrontendBehavior(t *testing.T) {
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
    href: "",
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
    removeAttribute(k) { attrs.delete(k); if (k === "src") el.src = ""; if (k === "href") el.href = ""; },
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
    showModal() {
      el.open = true;
      if (el.id === "paymentDialog") {
        el.returnValue = "confirm";
        el.open = false;
        el.dispatchEvent({ type: "close" });
      }
    },
    close(val) {
      if (val !== undefined) el.returnValue = val;
      el.open = false;
      el.dispatchEvent({ type: "close" });
    },
    _listeners: listeners,
  };
  return el;
}

async function flush(n = 6) {
  for (let i = 0; i < n; i++) await new Promise((r) => setImmediate(r));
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
    getElementById(id) {
      if (id === "stageSaveAlbum") {
        return getEl("previewActions").children.find((c) => c.id === "stageSaveAlbum") || null;
      }
      return getEl(id);
    },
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
      provider: "volcengine_seedream", model: "doubao-seedream-5-0-flash-260915", size: "1200x1600",
      transparent: false, shot_mode: "same_room_reangle", scene_tag: "sofa",
      prompt_template: "第一人称随手拍模板", prompt_without_style_anchor: "第一人称随手拍模板", use_builtin_style_anchor: false,
      reference_slots: [{ position: 1, label: "角色立绘或自拍", required: true }, { position: 2, label: "同房间 2D 空镜", required: true }],
    },
  ];
  const models = [
    { id: "doubao-seedream-5-0-flash-260915", label: "Seedream 5.0 Flash", supports_transparent: false },
    { id: "doubao-seedream-5-5-261028", label: "Seedream 5.5 旗舰", supports_transparent: true },
  ];

  let galleryItems = [
    { shot_id: "shot_1_face", preset_id: "face_anchor", scene_tag: "portrait_anchor", output_rel_path: "shot_1.png", abs_path: "/tmp/work/shot_1.png", url: "/api/studio/file?p=shot_1.png&t=100" },
    { shot_id: "shot_2_body", preset_id: "fullbody_transparent", scene_tag: "fullbody_transparent", output_rel_path: "shot_2.png", abs_path: "/tmp/work/shot_2.png", url: "/api/studio/file?p=shot_2.png&t=200" },
  ];

  let jobPollResponses = [];
  let jobsPostCount = 0;
  const timers = new Map();
  let nextTimerId = 1;
  const savedItems = [];

  const fakeFetch = async (url, opts = {}) => {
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
        ref_thumbs: { outfits: [], scenes: [] },
        refpack: { status: "idle", references_ready: false },
      });
    }
    if (url.startsWith("/api/presets")) {
      return jsonResp(200, { ok: true, default_provider: "volcengine_seedream", channel: { id: "volcengine_seedream", provider: "volcengine_seedream", label: "火山方舟" }, models, presets });
    }
    if (url.startsWith("/api/settings")) return jsonResp(200, { provider: "volcengine_seedream", has_api_key: true, api_key_masked: "****1234", source: "local" });
    if (url.startsWith("/api/studio/characters")) return jsonResp(200, { ok: true, active_character_id: "dafeyu", characters: [] });
    if (url.startsWith("/api/studio/gallery")) return jsonResp(200, { ok: true, work_dir: "/tmp/work", items: galleryItems });
    if (url.startsWith("/api/studio/estimate")) return jsonResp(200, { ok: true, plan_id: "p1", total_cny: 0.23, total_usd: 0, currency: "CNY", eta_text: "约 20 秒", count: 1, skipped: 0, breakdown: [{ action: "generate", output_rel_path: "shot_3_new.png" }], warnings: [] });
    if (url === "/api/studio/refs/promote" && opts.method === "POST") {
      return jsonResp(200, { ok: true, file: { path: "/tmp/work/shot_1.png", name: "shot_1.png", url: "/api/studio/file?p=shot_1.png" } });
    }
    if (url === "/api/studio/jobs" && opts.method === "POST") {
      jobsPostCount += 1;
      return jsonResp(200, { ok: true, job_id: "job_s4_1", eta_text: "约 15 秒" });
    }
    if (url.startsWith("/api/studio/jobs/job_s4_1")) {
      const next = jobPollResponses.shift() || { status: "running", elapsed_seconds: 1.0, completed: 0, total: 1, logs: [] };
      return jsonResp(200, { ok: true, job: next });
    }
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
    setTimeout(fn, delay) {
      const id = nextTimerId++;
      timers.set(id, { fn, delay });
      return id;
    },
    clearTimeout(id) { timers.delete(id); },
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
    return sandbox.window.mountStudioCanvas({
      root,
      fetch: fakeFetch,
      media: (u) => "/mounted" + u,
      saveToAlbum: async (item) => { savedItems.push(item); },
    });
  }
  async function runNextTimer() {
    const first = timers.entries().next();
    if (first.done) return false;
    const [id, entry] = first.value;
    timers.delete(id);
    await entry.fn();
    await flush();
    return true;
  }
  async function drainTimers(limit = 20) {
    for (let i = 0; i < limit && timers.size > 0; i++) {
      await runNextTimer();
    }
  }
  return {
    mount,
    root,
    getEl,
    controlScroll,
    runNextTimer,
    drainTimers,
    savedItems,
    getJobsPostCount: () => jobsPostCount,
    setGalleryItems(items) { galleryItems = items; },
    setJobPollResponses(resps) { jobPollResponses = resps.slice(); },
  };
}

(async () => {
  const h = createHarness();
  const api = await h.mount();
  await flush();

  assert.equal(typeof api.setTargetAlbum, "function", "mountStudioCanvas must expose setTargetAlbum");
  const saveBtn = h.root.getElementById("stageSaveAlbum");
  const promoteBtn = h.getEl("stagePromoteBtn");
  assert.ok(saveBtn, "stageSaveAlbum must exist when saveToAlbum is provided");

  // Initial gallery load selects latest item (shot_2_body)
  assert.equal(h.getEl("stageImage").classList.contains("hidden"), false, "initial load shows gallery image");
  assert.equal(saveBtn.disabled, false, "stageSaveAlbum enabled on valid gallery selection");
  assert.equal(promoteBtn.disabled, false, "stagePromoteBtn enabled on valid gallery selection");

  // 1. P1: setTargetAlbum clears preview to empty state without falling back to sampleArtwork or removing filmstrip
  api.setTargetAlbum("alb_new", "星澜");
  assert.equal(h.getEl("stageImage").classList.contains("hidden"), true, "stageImage must hide after setTargetAlbum");
  assert.equal(h.getEl("stageEmpty").classList.contains("hidden"), false, "stageEmpty must show after setTargetAlbum");
  assert.equal(h.getEl("sampleLabel").classList.contains("hidden"), true, "must not fall back to sampleArtwork");
  assert.ok(h.getEl("stageEmptyTitle").textContent.includes("星澜"), "empty state title must mention target character");
  assert.equal(h.getEl("previewActions").classList.contains("hidden"), true, "previewActions must hide after setTargetAlbum");
  assert.equal(saveBtn.disabled, true, "stageSaveAlbum must disable after setTargetAlbum");
  assert.equal(promoteBtn.disabled, true, "stagePromoteBtn must disable after setTargetAlbum");
  assert.equal(h.getEl("galleryGrid").children.length, 2, "history filmstrip must remain intact");

  // Manual click on a filmstrip frame restores preview and re-enables buttons
  h.getEl("galleryGrid").children[1].click();
  assert.equal(h.getEl("stageImage").classList.contains("hidden"), false, "manual frame click restores preview");
  assert.equal(h.getEl("previewActions").classList.contains("hidden"), false, "manual frame click shows previewActions");
  assert.equal(saveBtn.disabled, false, "manual frame click re-enables stageSaveAlbum");
  assert.equal(promoteBtn.disabled, false, "manual frame click re-enables stagePromoteBtn");

  // 2. P2: scrollToReferenceSection uses getBoundingClientRect relative to .control-scroll,
  //    and promoteToRef does NOT trigger redundant second renderRefs() after scrolling.
  h.controlScroll.scrollTop = 100;
  h.controlScroll.getBoundingClientRect = () => ({ top: 80 });
  h.getEl("refControlBlock").getBoundingClientRect = () => ({ top: 340 });
  const refList = h.getEl("refList");
  const origReplaceChildren = refList.replaceChildren.bind(refList);
  const events = [];
  refList.replaceChildren = (...nodes) => {
    events.push("renderRefs");
    return origReplaceChildren(...nodes);
  };
  h.controlScroll.scrollCalls.length = 0;
  const origScrollTo = h.controlScroll.scrollTo.bind(h.controlScroll);
  h.controlScroll.scrollTo = (opts) => {
    events.push("scrollTo:" + opts.top);
    return origScrollTo(opts);
  };

  // Promote shot_1_face (face_anchor -> fullbody_transparent)
  promoteBtn.click();
  await flush();

  // Expected top = 100 + (340 - 80) - 12 = 348
  assert.equal(h.controlScroll.scrollCalls.length, 1, "promoteToRef must trigger one scrollTo call");
  assert.equal(h.controlScroll.scrollCalls[0].opts.top, 348, "scrollTo top must be computed from getBoundingClientRect relative to .control-scroll");
  assert.equal(events[events.length - 1], "scrollTo:348", "promoteToRef must not call renderRefs() after scrollTo");
  const renderCount = events.filter((e) => e === "renderRefs").length;
  assert.equal(renderCount, 1, "promoteToRef must renderRefs only once during stage handoff");

  // 3. P1: During startJob -> pollJob, stageSaveAlbum and stagePromoteBtn stay disabled even if clicking filmstrip
  await h.drainTimers();
  assert.equal(h.getEl("runJobBtn").disabled, false, "runJobBtn must be enabled after estimate settles");
  api.setTargetAlbum("alb_new_2", "新角色");
  h.setJobPollResponses([
    { status: "running", elapsed_seconds: 1.5, completed: 0, total: 1, logs: ["running"] },
    { status: "done", elapsed_seconds: 4.0, completed: 1, total: 1, logs: ["done"] },
  ]);
  // Click runJobBtn (stage 2 now has ref[0] from promoteToRef above)
  h.getEl("runJobBtn").click();
  await flush();
  assert.equal(h.getJobsPostCount(), 1, "startJob must submit POST /api/studio/jobs");

  assert.equal(saveBtn.disabled, true, "stageSaveAlbum must stay disabled while job is running");
  assert.equal(promoteBtn.disabled, true, "stagePromoteBtn must stay disabled while job is running");

  // Even if user clicks an old filmstrip frame while job is running, action buttons MUST remain locked
  h.getEl("galleryGrid").children[0].click();
  assert.equal(saveBtn.disabled, true, "clicking filmstrip while job is running must NOT unlock stageSaveAlbum");
  assert.equal(promoteBtn.disabled, true, "clicking filmstrip while job is running must NOT unlock stagePromoteBtn");

  // Drain cooldown timer + first poll tick (running)
  await h.runNextTimer();
  await h.runNextTimer();
  assert.equal(saveBtn.disabled, true, "stageSaveAlbum remains disabled while pollJob is running");
  assert.equal(promoteBtn.disabled, true, "stagePromoteBtn remains disabled while pollJob is running");

  // Prepare new generated output in gallery before done tick
  h.setGalleryItems([
    { shot_id: "shot_3_new", preset_id: "fullbody_transparent", scene_tag: "fullbody_transparent", output_rel_path: "shot_3_new.png", abs_path: "/tmp/work/shot_3_new.png", url: "/api/studio/file?p=shot_3_new.png&t=300" },
    { shot_id: "shot_2_body", preset_id: "fullbody_transparent", scene_tag: "fullbody_transparent", output_rel_path: "shot_2.png", abs_path: "/tmp/work/shot_2.png", url: "/api/studio/file?p=shot_2.png&t=200" },
  ]);

  // Drain done poll tick -> loadGallery(true) selects latest output and unlocks buttons
  await h.runNextTimer();
  await flush();
  assert.equal(h.getEl("stageImage").classList.contains("hidden"), false, "done job must exit empty preview and display latest output");
  assert.equal(h.getEl("imageName").textContent, "shot_3_new.png", "done job must auto-select latest output");
  assert.equal(saveBtn.disabled, false, "done job must unlock stageSaveAlbum");
  assert.equal(promoteBtn.disabled, false, "done job must unlock stagePromoteBtn");

  // Clicking saveBtn passes enriched metadata to saveToAlbum
  saveBtn.click();
  await flush();
  assert.equal(h.savedItems.length, 1, "saveToAlbum must be invoked");
  assert.equal(h.savedItems[0].preset_id, "fullbody_transparent", "saveToAlbum item must carry preset_id");

  api.destroy();
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
`

	scriptPath := filepath.Join(tmp, "verify_studio_s4.js")
	if err := os.WriteFile(scriptPath, []byte(harness), 0o600); err != nil {
		t.Fatalf("write temp harness: %v", err)
	}

	cmd := exec.Command(nodeBin, scriptPath, appPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node studio-s4 frontend behavior test failed: %v\n%s", err, string(out))
	}
}
