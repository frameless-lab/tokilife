package studio

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/imagegen"
	"github.com/frameless-lab/tokilife/internal/studio/webui"
)

func TestStudioS1StageFlowAndPresetsContract(t *testing.T) {
	// P0: Stage models and shot_mode defaults
	if got := DefaultChannel.StageModels["stage_1"]; got != modelFlagship {
		t.Fatalf("stage_1 model = %q, want %q", got, modelFlagship)
	}
	if got := DefaultChannel.StageModels["stage_2"]; got != modelFlagship {
		t.Fatalf("stage_2 model = %q, want %q", got, modelFlagship)
	}
	if got := DefaultChannel.StageModels["stage_3a"]; got != modelFlagship {
		t.Fatalf("stage_3a model = %q, want %q", got, modelFlagship)
	}
	if got := DefaultChannel.StageModels["stage_3b"]; got != modelFlagship {
		t.Fatalf("stage_3b model = %q, want %q", got, modelFlagship)
	}
	if got := DefaultChannel.StageModels["stage_4"]; got != modelFlagship {
		t.Fatalf("stage_4 model = %q, want %q", got, modelFlagship)
	}

	cfg := imagegen.DefaultProvidersConfig()
	presets := GetStarterPresets(DefaultChannel, cfg)
	byID := make(map[string]map[string]any, len(presets))
	for _, p := range presets {
		byID[p["id"].(string)] = p
	}

	// Verify 4 starter recipes preserve IDs and reflect new models, pricing, shot_mode, and prompt hygiene.
	face := byID["face_anchor"]
	fullbody := byID["fullbody_transparent"]
	life := byID["life_photo"]
	sister := byID["life_photo_pro"]
	if face == nil || fullbody == nil || life == nil || sister == nil {
		t.Fatalf("missing expected starter presets: %v", byID)
	}

	if face["model"] != modelFlagship || fullbody["model"] != modelFlagship {
		t.Fatalf("stage 1/2 models = %v / %v, want %s", face["model"], fullbody["model"], modelFlagship)
	}
	if life["model"] != modelFlagship || life["unit_price_cny"] != 0.23 || life["size"] != "1200x1600" || life["shot_mode"] != "same_room_reangle" {
		t.Fatalf("life_photo contract mismatch: model=%v price=%v size=%v shot_mode=%v", life["model"], life["unit_price_cny"], life["size"], life["shot_mode"])
	}
	if sister["model"] != modelFlagship || sister["unit_price_cny"] != 0.23 || sister["size"] != "1200x1600" || sister["shot_mode"] != "same_room_reangle" {
		t.Fatalf("life_photo_pro contract mismatch: model=%v price=%v size=%v shot_mode=%v", sister["model"], sister["unit_price_cny"], sister["size"], sister["shot_mode"])
	}

	// Verify GetStages aligns with StarterRecipes for stage_3a, stage_3b, and stage_4.
	stagesByID := make(map[string]map[string]any)
	for _, st := range GetStages(DefaultChannel) {
		stagesByID[st["id"].(string)] = st
	}
	if st3a := stagesByID["stage_3a"]; st3a["model"] != modelFlagship || st3a["size"] != "1920x1080" || st3a["shot_mode"] != "fixed_plate" {
		t.Fatalf("stage_3a mismatch: %+v", st3a)
	}
	if st3b := stagesByID["stage_3b"]; st3b["size"] != "1200x1600" || st3b["shot_mode"] != "same_room_reangle" || st3b["prompt_template"] != life["prompt_template"] {
		t.Fatalf("stage_3b must align with life_photo: %+v", st3b)
	}
	if st4 := stagesByID["stage_4"]; st4["size"] != "1200x1600" || st4["shot_mode"] != "same_room_reangle" || st4["prompt_template"] != sister["prompt_template"] {
		t.Fatalf("stage_4 must align with life_photo_pro: %+v", st4)
	}

	// P1-1: fullbody_transparent frontend prompt_template must refer to 图2 outfit and NEVER contradict with "勿沿用图2"
	fbTpl := fullbody["prompt_template"].(string)
	if !strings.Contains(fbTpl, "图2") {
		t.Fatalf("fullbody_transparent prompt_template should reference 图2 outfit: %q", fbTpl)
	}
	if strings.Contains(fbTpl, "勿沿用图2") {
		t.Fatalf("fullbody_transparent prompt_template must not contain contradictory '勿沿用图2': %q", fbTpl)
	}

	// P1-2 & S3: No hardcoded "午后" in stage 3/4 recipes; verify first-person selfie and faceless POV cues.
	lifeTpl := life["prompt_template"].(string)
	sisterTpl := sister["prompt_template"].(string)
	if strings.Contains(lifeTpl, "午后") {
		t.Fatalf("life_photo prompt must not hardcode 午后: %q", lifeTpl)
	}
	if !strings.Contains(lifeTpl, "前置镜头第一人称自拍视角，单臂自然伸向画面边缘之外，拍摄设备完全在画框外，画面中严禁出现手机或相机本体") ||
		strings.Contains(lifeTpl, "手持手机") || strings.Contains(lifeTpl, "举起手机") {
		t.Fatalf("life_photo prompt must describe first-person selfie: %q", lifeTpl)
	}
	if strings.Contains(sisterTpl, "午后") {
		t.Fatalf("life_photo_pro prompt must not hardcode 午后: %q", sisterTpl)
	}
	if !strings.Contains(sisterTpl, "第一人称") || !strings.Contains(sisterTpl, "不露脸") || !strings.Contains(sisterTpl, "袖") {
		t.Fatalf("life_photo_pro prompt must describe faceless first-person POV referencing sleeves/outfit: %q", sisterTpl)
	}
}

func TestStudioS1BuiltinScenesMetadata(t *testing.T) {
	scenes := listBuiltinScenes()
	if len(scenes) != 3 {
		t.Fatalf("expected 3 builtin scenes, got %d", len(scenes))
	}
	want := map[string]struct {
		timeSlot string
		sceneTag string
	}{
		"living_room_afternoon": {timeSlot: "day", sceneTag: "sofa"},
		"study_desk_day":        {timeSlot: "evening", sceneTag: "desk"},
		"bedroom_cozy_night":    {timeSlot: "late_night", sceneTag: "bed"},
	}
	for _, sc := range scenes {
		id, _ := sc["id"].(string)
		exp, ok := want[id]
		if !ok {
			t.Fatalf("unexpected builtin scene id %q", id)
		}
		if sc["time_slot"] != exp.timeSlot || sc["scene_tag"] != exp.sceneTag {
			t.Fatalf("scene %s metadata mismatch: got time_slot=%v scene_tag=%v, want %s/%s",
				id, sc["time_slot"], sc["scene_tag"], exp.timeSlot, exp.sceneTag)
		}
		if sc["name"] == "" || sc["preview_url"] == "" {
			t.Fatalf("scene %s missing required legacy fields: %+v", id, sc)
		}
	}
}

func TestStudioS1PlanFullbodyMappingAndTimeSlotArchive(t *testing.T) {
	t.Setenv("ARK_API_KEY", "mock-local-only")
	root := t.TempDir()
	calls := make(chan map[string]any, 4)
	output := base64.StdEncoding.EncodeToString(makeTestPNG(t, 64, 64))
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		calls <- body
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"b64_json": output}}})
	}))
	defer mock.Close()

	cfg := imagegen.DefaultProvidersConfig()
	pc := cfg.Providers[config.SeedreamProvider]
	pc.BaseURL = mock.URL
	cfg.Providers[config.SeedreamProvider] = pc
	s, err := New(Options{ProviderConfig: cfg, DefaultWorkDir: root, HTTPClient: mock.Client()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Shutdown()
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	apiURL := ts.URL + "/api/studio/"

	face := filepath.Join(root, "face.png")
	outfit := filepath.Join(root, "outfit.png")
	if err := os.WriteFile(face, makeTestPNG(t, 40, 40), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outfit, makeTestPNG(t, 40, 44), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Verify fullbody_transparent with 2 refs + builtin style anchor sends outfit as ref2 and style anchor as ref3 with accurate prompt numbering.
	fbReq := map[string]any{
		"mode":                     "single",
		"preset_id":                "fullbody_transparent",
		"ref_images":               []string{face, outfit},
		"shot_id":                  "fb_s1",
		"transparent":              true,
		"use_builtin_style_anchor": true,
	}
	_, fbEst := doJSON(t, "POST", apiURL+"estimate", fbReq, nil)
	if fbEst["ok"] != true {
		t.Fatalf("fullbody estimate failed: %+v", fbEst)
	}
	fbReq["plan_id"] = fbEst["plan_id"]
	_, fbJob := doJSON(t, "POST", apiURL+"jobs", fbReq, map[string]string{"Idempotency-Key": "s1-fb"})
	if fbJob["ok"] != true {
		t.Fatalf("fullbody job failed: %+v", fbJob)
	}
	waitJobDone(t, apiURL, fbJob["job_id"].(string))
	fbCall := <-calls
	fbPrompt := fbCall["prompt"].(string)
	if len(fbCall["image"].([]any)) != 3 {
		t.Fatalf("expected 3 refs (face, outfit, style), got %d", len(fbCall["image"].([]any)))
	}
	if !strings.Contains(fbPrompt, "图2") || !strings.Contains(fbPrompt, "勿沿用图3") || strings.Contains(fbPrompt, "勿沿用图2") {
		t.Fatalf("unexpected fullbody dispatched prompt: %q", fbPrompt)
	}

	// 2. Verify life_photo persists optional time_slot and scene_tag into gallery archive.
	lifeReq := map[string]any{
		"mode":       "single",
		"preset_id":  "life_photo",
		"shot_mode":  "fixed_plate",
		"scene_tag":  "sofa",
		"time_slot":  "late_night",
		"ref_images": []string{face, "builtin_scene:bedroom_cozy_night"},
		"shot_id":    "life_s1",
	}
	_, lifeEst := doJSON(t, "POST", apiURL+"estimate", lifeReq, nil)
	if lifeEst["ok"] != true || lifeEst["total_cny"] != 0.23 {
		t.Fatalf("life_photo estimate mismatch: %+v", lifeEst)
	}
	lifeReq["plan_id"] = lifeEst["plan_id"]
	_, lifeJob := doJSON(t, "POST", apiURL+"jobs", lifeReq, map[string]string{"Idempotency-Key": "s1-life"})
	if lifeJob["ok"] != true {
		t.Fatalf("life_photo job failed: %+v", lifeJob)
	}
	waitJobDone(t, apiURL, lifeJob["job_id"].(string))
	lifeCall := <-calls
	if lifeCall["model"] != modelFlagship {
		t.Fatalf("life_photo dispatched model=%v, want %s", lifeCall["model"], modelFlagship)
	}

	_, gal := doJSON(t, "GET", apiURL+"gallery", nil, nil)
	items := gal["items"].([]any)
	found := false
	for _, raw := range items {
		it := raw.(map[string]any)
		if it["shot_id"] == "life_s1" {
			found = true
			if it["scene_tag"] != "sofa" || it["time_slot"] != "late_night" {
				t.Fatalf("gallery item missing scene_tag/time_slot: %+v", it)
			}
		}
	}
	if !found {
		t.Fatalf("life_s1 not found in gallery: %+v", items)
	}
}

func waitJobDone(t *testing.T, apiURL, jobID string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		_, r := doJSON(t, "GET", apiURL+"jobs/"+jobID, nil, nil)
		job := r["job"].(map[string]any)
		if job["status"] == "done" {
			return
		}
		if job["status"] == "error" {
			t.Fatalf("job failed: %+v", job)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("job %s timed out", jobID)
}

func TestStudioS1FrontendBehavior(t *testing.T) {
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
    scrollIntoView() {},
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
      if (sel === ".prompt-chip") return el.className.split(/\s+/).includes("prompt-chip");
      if (sel === "button[data-act]") return el.tagName === "BUTTON" && Boolean(el.dataset.act);
      if (sel === "[data-slot]") return el.dataset.slot !== undefined;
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
      return findAll(el, sel)[0] || null;
    },
    querySelectorAll(sel) { return findAll(el, sel); },
    showModal() {
      el.open = true;
      if (el._onShowModal) el._onShowModal(el);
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

function findAll(node, sel, out = []) {
  for (const child of node.children || []) {
    if (sel === ".recipe-card" && child.className.split(/\s+/).includes("recipe-card")) out.push(child);
    else if (sel === ".prompt-chip" && child.className.split(/\s+/).includes("prompt-chip")) out.push(child);
    else if (sel === "button[data-act]" && child.tagName === "BUTTON" && child.dataset.act) out.push(child);
    else if (sel === ".scene-chip" && child.className.split(/\s+/).includes("scene-chip")) out.push(child);
    else if (sel === ".outfit-chip" && child.className.split(/\s+/).includes("outfit-chip")) out.push(child);
    else if (sel === ".film-frame" && child.className.split(/\s+/).includes("film-frame")) out.push(child);
    else if (sel.startsWith("[data-act=") && child.dataset.act === sel.slice(11, -2)) out.push(child);
    findAll(child, sel, out);
  }
  return out;
}

function createHarness({ initialLocalStorage = {}, galleryItems = null } = {}) {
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
  const sessionStorage = {
    getItem(k) { return sessionMap.has(k) ? sessionMap.get(k) : null; },
    setItem(k, v) { sessionMap.set(k, String(v)); },
    removeItem(k) { sessionMap.delete(k); },
  };
  const localMap = new Map(Object.entries(initialLocalStorage));
  const localStorage = {
    getItem(k) { return localMap.has(k) ? localMap.get(k) : null; },
    setItem(k, v) { localMap.set(k, String(v)); },
    removeItem(k) { localMap.delete(k); },
  };

  const calls = { jobsPosted: [], estimates: [], promotes: [] };
  getEl("paymentDialog")._onShowModal = (dlg) => {
    queueMicrotask(() => dlg.close("confirm"));
  };

  const presets = [
    {
      id: "face_anchor",
      stage_id: "stage_1",
      name: "阶段1 正脸锚",
      model: "doubao-seedream-5-5-261028",
      size: "1536x1536",
      transparent: false,
      shot_mode: "standard",
      scene_tag: "portrait_anchor",
      prompt_template: "正脸模板图2只参考其线条",
      prompt_without_style_anchor: "正脸模板",
      use_builtin_style_anchor: true,
      reference_slots: [{ position: 1, label: "原图", required: true }],
    },
    {
      id: "fullbody_transparent",
      stage_id: "stage_2",
      name: "阶段2 全身透明底",
      model: "doubao-seedream-5-5-261028",
      size: "1280x1920",
      transparent: true,
      shot_mode: "standard",
      scene_tag: "fullbody_transparent",
      prompt_template: "全身立绘以图2穿搭为准。画风参考图（图3，未选穿搭图时为图2）只参考其线条。",
      prompt_without_style_anchor: "全身立绘以图2穿搭为准。",
      use_builtin_style_anchor: true,
      reference_slots: [
        { position: 1, label: "正脸锚图", required: true },
        { position: 2, label: "参考穿搭（可选）", required: false },
      ],
    },
    {
      id: "life_photo",
      stage_id: "stage_3b",
      name: "阶段3B 第一人称自拍",
      model: "doubao-seedream-5-5-261028",
      size: "1200x1600",
      transparent: false,
      shot_mode: "same_room_reangle",
      scene_tag: "desk",
      prompt_template: "以图1严格锁定角色五官、发型、发饰与当前穿搭细节，以图2保持同一房间的装修风格、家具陈设、材质与室内光影氛围。竖屏前置镜头第一人称自拍视角，单臂自然伸向画面边缘之外，拍摄设备完全在画框外，画面中严禁出现手机或相机本体。",
      prompt_without_style_anchor: "以图1严格锁定角色五官、发型、发饰与当前穿搭细节，以图2保持同一房间的装修风格、家具陈设、材质与室内光影氛围。竖屏前置镜头第一人称自拍视角，单臂自然伸向画面边缘之外，拍摄设备完全在画框外，画面中严禁出现手机或相机本体。",
      use_builtin_style_anchor: false,
      reference_slots: [
        { position: 1, label: "角色透明全身立绘", required: true },
        { position: 2, label: "同房间 2D 空镜", required: true },
      ],
    },
    {
      id: "life_photo_pro",
      stage_id: "stage_4",
      name: "阶段4 第一人称随手拍",
      model: "doubao-seedream-5-5-261028",
      size: "1200x1600",
      transparent: false,
      shot_mode: "same_room_reangle",
      scene_tag: "sofa",
      prompt_template: "以图1仅参考角色穿搭的衣袖面料、花纹、配色、袜子或随身小配饰以及统一画风，严禁出现角色脸部或正面人像；生成竖屏第一人称不露脸日常随手拍视角（POV）。",
      prompt_without_style_anchor: "以图1仅参考角色穿搭的衣袖面料、花纹、配色、袜子或随身小配饰以及统一画风，严禁出现角色脸部或正面人像；生成竖屏第一人称不露脸日常随手拍视角（POV）。",
      use_builtin_style_anchor: false,
      reference_slots: [
        { position: 1, label: "角色立绘或自拍（仅参考衣袖穿搭）", required: true },
        { position: 2, label: "同房间 2D 空镜", required: true },
      ],
    },
  ];

  const models = [
    { id: "doubao-seedream-5-0-flash-260915", label: "Seedream 5.0 Flash", supports_transparent: false },
    { id: "doubao-seedream-5-5-261028", label: "Seedream 5.5 旗舰", supports_transparent: true },
  ];

  const builtinScenes = [
    { id: "living_room_afternoon", name: "客厅午后", time_slot: "day", scene_tag: "sofa", preview_url: "/api/studio/scenes/living_room_afternoon/file" },
    { id: "study_desk_day", name: "书桌傍晚", time_slot: "evening", scene_tag: "desk", preview_url: "/api/studio/scenes/study_desk_day/file" },
    { id: "bedroom_cozy_night", name: "卧室柔光", time_slot: "late_night", scene_tag: "bed", preview_url: "/api/studio/scenes/bedroom_cozy_night/file" },
  ];

  const builtinOutfits = [
    { id: "beige_coat_gray_skirt", name: "米色外套深灰长裙", preview_url: "/api/studio/outfits/beige_coat_gray_skirt/file" },
    { id: "home_casual", name: "居家休闲风", preview_url: "/api/studio/outfits/home_casual/file" },
  ];

  let currentGallery = galleryItems || [
    {
      shot_id: "shot_life_01",
      preset_id: "life_photo",
      scene_tag: "sofa",
      time_slot: "late_night",
      output_rel_path: "shot_life_01.png",
      abs_path: "/tmp/work/shot_life_01.png",
      url: "/api/studio/file?p=shot_life_01.png",
    },
  ];

  const fakeFetch = async (url, opts = {}) => {
    const method = (opts.method || "GET").toUpperCase();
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
        builtin_outfits: builtinOutfits,
        builtin_scenes: builtinScenes,
        library: {
          paths: {},
          status: {},
          characters: [],
          scenes: [
            { id: "sofa_night", name: "深夜暖灯客厅", category: "late_night", time_slot: "late_night", scene_tag: "sofa", path: "/lib/scenes/sofa_night.png", preview_url: "/api/studio/file?p=sofa_night.png" },
            { id: "desk_evening", name: "傍晚书桌", category: "evening", time_slot: "evening", scene_tag: "desk", path: "/lib/scenes/desk_evening.png", preview_url: "/api/studio/file?p=desk_evening.png" },
          ],
          outfits: [],
        },
        replenish: { has_api_key: true, config: { enabled: false, preset: "conservative", max_daily_count: 2, min_interval_minutes: 120, max_daily_cny: 1.0, model: "doubao-seedream-5-5-261028" } },
        ref_thumbs: { outfits: [], scenes: [] },
        refpack: { status: "idle", references_ready: false },
      });
    }
    if (url.startsWith("/api/presets")) {
      return jsonResp(200, {
        ok: true,
        default_provider: "volcengine_seedream",
        channel: { id: "volcengine_seedream", provider: "volcengine_seedream", label: "火山方舟" },
        models,
        presets,
      });
    }
    if (url.startsWith("/api/settings")) {
      return jsonResp(200, { provider: "volcengine_seedream", has_api_key: true, api_key_masked: "****1234", source: "local" });
    }
    if (url.startsWith("/api/studio/characters")) return jsonResp(200, { ok: true, active_character_id: "dafeyu", characters: [] });
    if (url.startsWith("/api/studio/gallery")) return jsonResp(200, { ok: true, work_dir: "/tmp/work", items: currentGallery });
    if (url.startsWith("/api/studio/refs/promote")) {
      const body = JSON.parse(opts.body || "{}");
      calls.promotes.push(body);
      return jsonResp(200, { ok: true, file: { name: "promoted.png", path: body.path, url: "/api/studio/file?p=promoted.png" } });
    }
    if (url.startsWith("/api/studio/estimate")) {
      const body = JSON.parse(opts.body || "{}");
      calls.estimates.push(body);
      return jsonResp(200, { ok: true, plan_id: "plan_" + calls.estimates.length, total_cny: 0.12, total_usd: 0, currency: "CNY", eta_text: "约 12 秒", count: 1, skipped: 0, breakdown: [{ action: "generate", output_rel_path: "shot_01.png" }], warnings: [] });
    }
    if (url.startsWith("/api/studio/jobs") && method === "POST") {
      const body = JSON.parse(opts.body || "{}");
      calls.jobsPosted.push(body);
      return jsonResp(200, { ok: true, job_id: "0123456789abcdef0123456789abcdef", eta_text: "约 12 秒" });
    }
    if (url.startsWith("/api/studio/jobs/") && method === "GET") {
      return jsonResp(200, { ok: true, job: { status: "done", elapsed_seconds: 1.0, total: 1, completed: 1, logs: ["done"] } });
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
    sessionStorage,
    localStorage,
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
    return sandbox.window.mountStudioCanvas({ root, fetch: fakeFetch, media: (u) => u });
  }

  function clickRecipe(id) {
    const card = getEl("starterRecipeBar").children.find((c) => c.dataset.recipe === id);
    assert.ok(card, "recipe card not found: " + id);
    card.click();
  }

  return { mount, getEl, calls, localStorage, clickRecipe };
}

(async () => {
  // W3-C: migrate exactly the previous v3 default, preserving even whitespace edits.
  const oldSelfie = "以图1严格锁定角色五官、发型、发饰与当前穿搭细节，以图2保持同一房间的装修风格、家具陈设、材质与室内光影氛围。生成竖屏第一人称手持手机自拍视角，角色贴近镜头呈半身近景构图，单臂自然伸向画面前景边缘举起手机，神态自然亲切看向镜头，背景自然带出同房间局部空间与柔和景深，手机真实抓拍透视与准确手部结构，保持2D细腻日系动漫质感，无第三人称远景监控感、无文字水印。";
  for (const draft of [oldSelfie, oldSelfie + " ", oldSelfie.replace("自然亲切", "微笑")]) {
    const key = "tokilife.studio.uiState.v3";
    const json = JSON.stringify({ activeStarterId: "life_photo", promptDrafts: {life_photo: draft} });
    const h = createHarness({initialLocalStorage: {[key]: json}});
    const api = await h.mount();
    const prompt = h.getEl("promptInput").value;
    if (draft === oldSelfie) {
      assert.match(prompt, /拍摄设备完全在画框外/);
      assert.doesNotMatch(prompt, /手持手机|举起手机/);
    } else {
      assert.equal(prompt, draft);
    }
    h.clickRecipe("life_photo_pro");
    assert.equal(JSON.parse(h.localStorage.getItem(key)).promptDrafts.life_photo, prompt);
    api.destroy();
  }

  // 0. S3: Stale localStorage v2/v1 recipeParams (1920x1080/fixed_plate) and promptDrafts must NOT survive migration to v3
  {
    const staleV2 = JSON.stringify({
      onboardingCollapsed: true,
      activeStarterId: "life_photo_pro",
      recipeParams: {
        life_photo: { model: "doubao-seedream-5-0-flash-260915", size: "1920x1080", shotMode: "fixed_plate" },
        life_photo_pro: { model: "doubao-seedream-5-5-261028", size: "1920x1080", shotMode: "fixed_plate", sceneTag: "" },
      },
      promptDrafts: {
        life_photo: "旧横屏第三人称草稿",
        life_photo_pro: "旧姊妹图固定机位草稿",
      },
    });
    const h = createHarness({
      initialLocalStorage: {
        "tokilife.studio.uiState.v2": staleV2,
        "tokilife.studio.uiState.v1": staleV2,
      },
    });
    const api = await h.mount();
    assert.equal(h.localStorage.getItem("tokilife.studio.uiState.v2"), null, "legacy v2 key must be cleaned");
    assert.equal(h.localStorage.getItem("tokilife.studio.uiState.v1"), null, "legacy v1 key must be cleaned");
    assert.ok(h.localStorage.getItem("tokilife.studio.uiState.v3"), "v3 state key must be written");
    assert.equal(h.getEl("modelSelect").value, "doubao-seedream-5-5-261028", "life_photo_pro must use 5.5 flagship");
    assert.equal(h.getEl("sizeInput").value, "1200x1600", "life_photo_pro must default to 1200x1600 vertical");
    assert.equal(h.getEl("shotModeSelect").value, "same_room_reangle", "life_photo_pro must default to same_room_reangle");
    assert.equal(h.getEl("sisterShotModeBar").classList.contains("hidden"), false, "stage 4 must show shot mode toggle");
    assert.equal(h.getEl("sisterReangleCheck").checked, false, "lock fixed_plate checkbox must default unchecked");
    assert.equal(h.getEl("promptInput").value.includes("旧姊妹图固定机位草稿"), false, "stale v2 promptDraft must not survive");
    h.clickRecipe("life_photo");
    assert.equal(h.getEl("modelSelect").value, "doubao-seedream-5-5-261028", "life_photo must use 5.5 flagship");
    assert.equal(h.getEl("sizeInput").value, "1200x1600", "life_photo must default to 1200x1600 vertical");
    assert.equal(h.getEl("shotModeSelect").value, "same_room_reangle", "life_photo must default to same_room_reangle");
    assert.equal(h.getEl("sisterShotModeBar").classList.contains("hidden"), false, "stage 3 must also show shot mode toggle");
    assert.equal(h.getEl("sisterReangleCheck").checked, false, "stage 3 lock fixed_plate checkbox must default unchecked");
    assert.equal(h.getEl("promptInput").value.includes("旧横屏第三人称草稿"), false, "stale v2 promptDraft must not survive");
    api.destroy();
  }

  // 1. P1-1: Selecting outfit keeps #outfitTextInput blank; switching/clearing/swapping outfit clears manual text
  {
    const h = createHarness();
    const api = await h.mount();
    h.clickRecipe("fullbody_transparent");
    const outfitBtns = h.getEl("builtinOutfitsList").children;
    assert.ok(outfitBtns.length >= 2, "expected at least 2 outfit options");
    outfitBtns[0].click();
    assert.equal(h.getEl("outfitTextInput").value, "", "selecting outfit must NOT auto-fill #outfitTextInput");

    // User types custom note, then switches outfit -> must clear immediately
    h.getEl("outfitTextInput").value = "加一条红色围巾";
    h.getEl("outfitTextInput").dispatchEvent({ type: "input" });
    // Re-open outfit drawer via toggle-lib button on slot 1
    const libBtns = findAll(h.getEl("refList"), "button[data-act]").filter((b) => b.dataset.act === "toggle-lib" && b.dataset.drawer === "outfit");
    assert.ok(libBtns.length === 1, "expected outfit drawer button");
    libBtns[0].click();
    h.getEl("builtinOutfitsList").children[1].click();
    assert.equal(h.getEl("outfitTextInput").value, "", "switching outfit must clear old #outfitTextInput text");

    // Type again, then delete slot 2 -> must clear immediately
    h.getEl("outfitTextInput").value = "旧毛衣描述";
    h.getEl("outfitTextInput").dispatchEvent({ type: "input" });
    const delBtns = findAll(h.getEl("refList"), "button[data-act]").filter((b) => b.dataset.act === "del");
    assert.ok(delBtns.length >= 1, "expected delete button for outfit slot");
    delBtns[delBtns.length - 1].click();
    assert.equal(h.getEl("outfitTextInput").value, "", "clearing slot 2 must clear #outfitTextInput");
    api.destroy();
  }

  // 2. P1-2: Selecting late_night scene syncs lighting without "午后", and lighting chips replace mutually exclusively
  {
    const h = createHarness();
    const api = await h.mount();
    h.clickRecipe("life_photo");
    // Open scene drawer and pick sofa_night (late_night)
    const libBtns = findAll(h.getEl("refList"), "button[data-act]").filter((b) => b.dataset.act === "toggle-lib" && b.dataset.drawer === "scene");
    assert.ok(libBtns.length === 1, "expected scene drawer button");
    libBtns[0].click();
    const sofaNightBtn = h.getEl("builtinScenesList").children.find((b) => b.dataset.sceneId === "sofa_night");
    assert.ok(sofaNightBtn, "sofa_night scene chip must exist");
    sofaNightBtn.click();
    const promptAfterNight = h.getEl("promptInput").value;
    assert.equal(promptAfterNight.includes("午后"), false, "prompt must not contain 午后 after selecting late_night scene");
    assert.equal(promptAfterNight.includes("深夜柔和暖黄台灯光照"), true, "prompt must auto-sync late_night lighting");

    // Click "+ 傍晚暖光" -> replaces late_night snippet instead of stacking both
    const chips = h.getEl("promptQuickChips").children;
    const eveningChip = chips.find((c) => c.dataset.lightingSlot === "evening");
    const dayChip = chips.find((c) => c.dataset.lightingSlot === "day");
    const nightChip = chips.find((c) => c.dataset.lightingSlot === "late_night");
    assert.ok(dayChip && eveningChip && nightChip, "all 3 lighting chips must be present in life_photo");
    eveningChip.click();
    const promptAfterEvening = h.getEl("promptInput").value;
    assert.equal(promptAfterEvening.includes("傍晚温暖夕阳余晖"), true, "evening lighting must be applied");
    assert.equal(promptAfterEvening.includes("深夜柔和暖黄台灯光照"), false, "late_night lighting must be replaced, not stacked");
    api.destroy();
  }

  // 3. P1-3 + S3: Stage 2 -> Stage 3 -> Stage 4 full handoff (confirmedOutfit, refs, sceneTag=sofa ignoring stale draft, timeSlot=late_night, default same_room_reangle + 1200x1600)
  {
    const preSeededV3 = JSON.stringify({
      activeStarterId: "fullbody_transparent",
      recipeParams: {
        life_photo_pro: { sceneTag: "", shotMode: "same_room_reangle" },
      },
      promptDrafts: {},
    });
    const h = createHarness({
      initialLocalStorage: { "tokilife.studio.uiState.v3": preSeededV3 },
      galleryItems: [
        {
          shot_id: "shot_fb_01",
          preset_id: "fullbody_transparent",
          scene_tag: "fullbody_transparent",
          output_rel_path: "shot_fb_01.png",
          abs_path: "/tmp/work/shot_fb_01.png",
          url: "/api/studio/file?p=shot_fb_01.png",
        },
        {
          shot_id: "shot_life_01",
          preset_id: "life_photo",
          scene_tag: "sofa",
          time_slot: "late_night",
          output_rel_path: "shot_life_01.png",
          abs_path: "/tmp/work/shot_life_01.png",
          url: "/api/studio/file?p=shot_life_01.png",
        },
      ],
    });
    const api = await h.mount();
    for (let i = 0; i < 4; i++) await new Promise((r) => setImmediate(r));

    // Step 2: select outfit ("米色外套深灰长裙") and promote stage 2 fullbody (shot_fb_01) -> stage 3 life_photo
    const outfitBtn = h.getEl("builtinOutfitsList").children[0];
    assert.ok(outfitBtn, "outfit option expected");
    outfitBtn.click();
    assert.equal(h.getEl("outfitTextInput").value, "", "stage 2 #outfitTextInput stays blank after picking outfit");
    const initFrames = findAll(h.getEl("galleryGrid"), ".film-frame");
    assert.ok(initFrames.length >= 2, "expected 2 gallery frames, got=" + initFrames.length + " galleryCount=" + h.getEl("galleryCount").textContent + " empty=" + h.getEl("stageEmptyTitle").textContent + " children=" + h.getEl("galleryGrid").children.length);
    // Gallery renders newest-first or array order; locate shot_fb_01 by checking which frame promotes to fullbody_transparent -> life_photo
    initFrames[0].click();
    h.getEl("stagePromoteBtn").click();
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    assert.equal(h.getEl("modelSelect").value, "doubao-seedream-5-5-261028", "promoting stage 2 must enter stage 3 life_photo (5.5 flagship)");

    // Select sofa + late_night scene in stage 3
    const libBtns = findAll(h.getEl("refList"), "button[data-act]").filter((b) => b.dataset.act === "toggle-lib" && b.dataset.drawer === "scene");
    assert.ok(libBtns.length === 1, "expected scene drawer button in stage 3");
    libBtns[0].click();
    const sofaNightBtn = h.getEl("builtinScenesList").children.find((b) => b.dataset.sceneId === "sofa_night");
    assert.ok(sofaNightBtn, "expected sofa_night scene chip");
    sofaNightBtn.click();
    assert.equal(h.getEl("sceneTagInput").value, "sofa", "stage 3 sceneTag must be sofa");

    // Select gallery item 2 (life_photo, sofa, late_night) and promote -> stage 4 (life_photo_pro)
    const frames = findAll(h.getEl("galleryGrid"), ".film-frame");
    assert.ok(frames.length >= 2, "expected 2 gallery frames");
    frames[1].click();
    h.getEl("stagePromoteBtn").click();
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    assert.equal(h.getEl("sceneTagInput").value, "sofa", "stage 4 must inherit sceneTag=sofa and NOT be overwritten by empty savedParams.sceneTag");
    assert.equal(h.getEl("promptInput").value.includes("深夜柔和暖黄台灯光照"), true, "stage 4 must inherit late_night lighting");
    assert.equal(h.getEl("sizeInput").value, "1200x1600", "stage 4 must default to 1200x1600");
    assert.equal(h.getEl("shotModeSelect").value, "same_room_reangle", "stage 4 must default to same_room_reangle");
    assert.equal(h.getEl("sisterShotModeBar").classList.contains("hidden"), false, "stage 4 must show explicit shot mode toggle");
    assert.equal(h.getEl("sisterReangleCheck").checked, false, "lock fixed_plate checkbox defaults unchecked");

    // Verify confirmedOutfit + timeSlot inherited through stage 2 -> 3 -> 4 into publish modal prefill
    h.getEl("stagePublishBtn").click();
    assert.equal(h.getEl("pubOutfitName").value, "米色外套深灰长裙", "confirmedOutfit must be inherited through stage 2 -> 3 -> 4");
    assert.equal(h.getEl("pubTimeSlot").value, "late_night", "inherited timeSlot must prefill publish modal");
    assert.equal(h.getEl("pubSceneTag").value, "sofa", "inherited sceneTag must prefill publish modal");

    // Submit with default same_room_reangle + 1200x1600
    h.getEl("runJobBtn").disabled = false;
    h.getEl("runJobBtn").click();
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    assert.equal(h.calls.jobsPosted.length, 1, "expected first stage 4 submit");
    assert.equal(h.calls.jobsPosted[0].shot_mode, "same_room_reangle", "default stage 4 submit must use same_room_reangle");
    assert.equal(h.calls.jobsPosted[0].size, "1200x1600", "default stage 4 submit must use 1200x1600");
    assert.equal(h.calls.jobsPosted[0].scene_tag, "sofa", "stage 4 submit must carry inherited scene_tag=sofa");
    assert.equal(h.calls.jobsPosted[0].time_slot, "late_night", "stage 4 submit must carry inherited time_slot=late_night");
    assert.deepEqual(h.calls.jobsPosted[0].ref_images, ["/tmp/work/shot_life_01.png", "/lib/scenes/sofa_night.png"], "stage 4 must preserve promoted ref1 and scene ref2");

    // Explicitly check lock fixed_plate -> switches to fixed_plate, unchecking returns to same_room_reangle
    h.getEl("sisterReangleCheck").checked = true;
    h.getEl("sisterReangleCheck").dispatchEvent({ type: "change" });
    assert.equal(h.getEl("shotModeSelect").value, "fixed_plate", "checking lock checkbox must sync #shotModeSelect to fixed_plate");
    h.getEl("sisterReangleCheck").checked = false;
    h.getEl("sisterReangleCheck").dispatchEvent({ type: "change" });
    assert.equal(h.getEl("shotModeSelect").value, "same_room_reangle", "unchecking lock checkbox must restore same_room_reangle");

    api.destroy();
  }

  // 4. S3 stage 3 & stage 4 shot_mode submit tests (default same_room_reangle + explicit lock fixed_plate)
  {
    // 4a. Stage 3 default -> same_room_reangle + 1200x1600, plus selfie chips
    const h = createHarness();
    const api = await h.mount();
    for (let i = 0; i < 4; i++) await new Promise((r) => setImmediate(r));
    h.clickRecipe("life_photo");
    h.getEl("stagePromoteBtn").click();
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    // Re-select stage 3 after promote (promote from life_photo advances to stage 4)
    h.clickRecipe("life_photo");
    assert.equal(h.getEl("sisterShotModeBar").classList.contains("hidden"), false, "stage 3 must show shot mode toggle");
    assert.equal(h.getEl("shotModeSelect").value, "same_room_reangle");
    assert.equal(h.getEl("sisterReangleCheck").checked, false);
    const s3Labels = h.getEl("promptQuickChips").children.map((c) => c.textContent);
    assert.equal(s3Labels.includes("+ 伸手自拍近景"), true, "stage 3 must include selfie quick chip");
    assert.ok(s3Labels.includes("+ 微侧自拍"));
    for (const chip of h.getEl("promptQuickChips").children.filter(c => c.textContent.includes("自拍"))) {
      assert.ok(chip.dataset.snippet.includes("前置镜头第一人称自拍视角，单臂自然伸向画面边缘之外，拍摄设备完全在画框外，画面中严禁出现手机或相机本体"));
      assert.doesNotMatch(chip.dataset.snippet, /手持手机|举起手机/);
    }
    h.getEl("runJobBtn").disabled = false;
    h.getEl("runJobBtn").click();
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    assert.equal(h.calls.jobsPosted.length, 1, "expected stage 3 default submit");
    assert.equal(h.calls.jobsPosted[0].shot_mode, "same_room_reangle", "stage 3 default submit must use same_room_reangle");
    assert.equal(h.calls.jobsPosted[0].size, "1200x1600", "stage 3 default submit must use 1200x1600");
    api.destroy();
  }
  {
    // 4b. Stage 3 explicit lock fixed_plate -> submits fixed_plate + 1200x1600
    const h = createHarness();
    const api = await h.mount();
    for (let i = 0; i < 4; i++) await new Promise((r) => setImmediate(r));
    h.getEl("stagePromoteBtn").click();
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    h.clickRecipe("life_photo");
    h.getEl("sisterReangleCheck").checked = true;
    h.getEl("sisterReangleCheck").dispatchEvent({ type: "change" });
    assert.equal(h.getEl("shotModeSelect").value, "fixed_plate");
    h.getEl("runJobBtn").disabled = false;
    h.getEl("runJobBtn").click();
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    assert.equal(h.calls.jobsPosted.length, 1, "expected stage 3 locked fixed_plate submit");
    assert.equal(h.calls.jobsPosted[0].shot_mode, "fixed_plate", "checking lock in stage 3 must submit fixed_plate");
    assert.equal(h.calls.jobsPosted[0].size, "1200x1600", "stage 3 locked submit must keep 1200x1600");
    api.destroy();
  }
  {
    // 4c. Stage 4 explicit lock fixed_plate -> submits fixed_plate + 1200x1600, plus faceless POV chips
    const h = createHarness();
    const api = await h.mount();
    for (let i = 0; i < 4; i++) await new Promise((r) => setImmediate(r));
    h.clickRecipe("life_photo_pro");
    h.getEl("stagePromoteBtn").click();
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    const s4Labels = h.getEl("promptQuickChips").children.map((c) => c.textContent);
    assert.equal(s4Labels.includes("+ 窝沙发盖毯看脚"), false, "stage 4 must not include legacy reverse-sofa chip");
    assert.equal(s4Labels.includes("+ 窗边/茶几随手拍"), true, "stage 4 must include perspective-safe POV chip");
    assert.equal(s4Labels.includes("+ 举杯露袖口"), true, "stage 4 must include sleeve POV chip");
    assert.equal(s4Labels.includes("+ 严禁露脸与写实漂移"), true, "stage 4 must include no-face and anime-style chip");
    h.getEl("sisterReangleCheck").checked = true;
    h.getEl("sisterReangleCheck").dispatchEvent({ type: "change" });
    assert.equal(h.getEl("shotModeSelect").value, "fixed_plate");
    h.getEl("runJobBtn").disabled = false;
    h.getEl("runJobBtn").click();
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    assert.equal(h.calls.jobsPosted.length, 1, "expected stage 4 locked fixed_plate submit");
    assert.equal(h.calls.jobsPosted[0].shot_mode, "fixed_plate", "checking lock in stage 4 must submit fixed_plate");
    assert.equal(h.calls.jobsPosted[0].size, "1200x1600", "stage 4 submit must keep 1200x1600");
    api.destroy();
  }
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
`

	scriptPath := filepath.Join(tmp, "verify_studio_s1.js")
	if err := os.WriteFile(scriptPath, []byte(harness), 0o600); err != nil {
		t.Fatalf("write temp harness: %v", err)
	}

	cmd := exec.Command(nodeBin, scriptPath, appPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node studio-s1 frontend behavior test failed: %v\n%s", err, string(out))
	}
}
