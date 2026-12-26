package studio

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/imagegen"
	"github.com/frameless-lab/tokilife/internal/studio/webui"
)

func TestW3DFourStageFlagshipAndSceneLocalization(t *testing.T) {
	// 1. All 4 starter stages default to Seedream 5.5 flagship; Flash is retired and silently falls back to 5.5.
	cfg := imagegen.DefaultProvidersConfig()
	presets := GetStarterPresets(DefaultChannel, cfg)
	if len(presets) != 4 {
		t.Fatalf("expected 4 starter presets, got %d", len(presets))
	}
	totalCNY := 0.0
	byID := make(map[string]map[string]any, len(presets))
	for _, p := range presets {
		id := p["id"].(string)
		byID[id] = p
		if p["model"] != modelFlagship {
			t.Fatalf("preset %s model = %v, want %s", id, p["model"], modelFlagship)
		}
		totalCNY += p["unit_price_cny"].(float64)
	}
	// Each of the 4 stages defaults to 2 required/builtin refs in <= 2.61M px tier: 4 * ¥0.23 = ¥0.92.
	if math.Abs(totalCNY-0.92) > 0.001 {
		t.Fatalf("4-stage total CNY = %.4f, want 0.92", totalCNY)
	}
	if len(DefaultChannel.Models) != 1 || DefaultChannel.Models[0].ID != modelFlagship {
		t.Fatalf("DefaultChannel.Models must only expose Seedream 5.5 flagship: %+v", DefaultChannel.Models)
	}
	if resolved, err := DefaultChannel.Model(legacyModelFlash); err != nil || resolved.ID != modelFlagship {
		t.Fatalf("retired Flash model must silently fall back to %s, got %+v err=%v", modelFlagship, resolved, err)
	}

	// 2. Stage 4 POV template enforces perspective alignment, anime style, and fullbody outfit slot 3.
	s4 := byID["life_photo_pro"]
	tpl := s4["prompt_template"].(string)
	for _, banned := range []string{"窝在沙发毛毯里的双腿", "真实手机微距"} {
		if strings.Contains(tpl, banned) {
			t.Fatalf("stage 4 prompt must not contain banned phrase %q: %s", banned, tpl)
		}
	}
	for _, required := range []string{"顺应图2空镜的自然空间透视", "绝不出现脚朝向沙发靠背或倒坐家具", "禁止向写实摄影质感漂移", "图3"} {
		if !strings.Contains(tpl, required) {
			t.Fatalf("stage 4 prompt missing required constraint %q: %s", required, tpl)
		}
	}
	slots := s4["reference_slots"].([]map[string]any)
	if len(slots) != 3 || slots[2]["id"] != "fullbody_outfit_ref" || slots[2]["required"] != false {
		t.Fatalf("stage 4 reference_slots must expose optional slot 3 fullbody_outfit_ref: %+v", slots)
	}

	// 3. Local scene library names are localized to Chinese without changing underlying id/scene_tag/path.
	tmp := t.TempDir()
	eveningDir := filepath.Join(tmp, "scenes", "evening")
	if err := os.MkdirAll(eveningDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sofaFile := filepath.Join(eveningDir, "sofa_evening.webp")
	if err := os.WriteFile(sofaFile, []byte("RIFFxxxxWEBPVP8 "), 0o600); err != nil {
		t.Fatal(err)
	}
	payload := ScanLibraryPayload(config.LibraryPaths{ScenesDir: filepath.Join(tmp, "scenes")})
	scenes := payload["scenes"].([]map[string]any)
	if len(scenes) != 1 {
		t.Fatalf("expected 1 scanned scene, got %d", len(scenes))
	}
	sc := scenes[0]
	if sc["name"] != "客厅沙发 · 傍晚" {
		t.Fatalf("sofa_evening display name = %q, want %q", sc["name"], "客厅沙发 · 傍晚")
	}
	if !strings.HasSuffix(sc["id"].(string), "_sofa_evening") || sc["scene_tag"] != "sofa" || sc["path"] != sofaFile {
		t.Fatalf("underlying scene id/scene_tag/path must stay intact: %+v", sc)
	}
}

func TestW3DFrontendMigrationPreviewGuardAndOutfitHandoff(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available in PATH")
	}
	rawApp, err := webui.StaticFS.ReadFile("static/app.js")
	if err != nil {
		t.Fatalf("read embedded app.js: %v", err)
	}
	tmp := t.TempDir()
	appPath := filepath.Join(tmp, "app.js")
	if err := os.WriteFile(appPath, rawApp, 0o600); err != nil {
		t.Fatalf("write temp app.js: %v", err)
	}

	harness := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");

const appCode = fs.readFileSync(process.argv[2], "utf8");

function makeClassList(initial = []) {
  const set = new Set(initial);
  return {
    add: (...cls) => cls.forEach((c) => set.add(c)),
    remove: (...cls) => cls.forEach((c) => set.delete(c)),
    toggle: (c, force) => {
      if (force === undefined) {
        if (set.has(c)) { set.delete(c); return false; }
        set.add(c); return true;
      }
      if (force) set.add(c); else set.delete(c);
      return Boolean(force);
    },
    contains: (c) => set.has(c),
  };
}

function makeEl(tag, id = "") {
  const attrs = new Map();
  const listeners = new Map();
  const el = {
    tagName: tag.toUpperCase(),
    id,
    value: "",
    textContent: "",
    innerHTML: "",
    title: "",
    placeholder: "",
    disabled: false,
    checked: false,
    hidden: false,
    open: false,
    tabIndex: 0,
    dataset: {},
    style: {},
    children: [],
    options: [],
    parentNode: null,
    classList: makeClassList(),
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
    removeAttribute(k) { attrs.delete(k); },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    dispatchEvent(evt) {
      const e = typeof evt === "string" ? { type: evt } : evt;
      if (!e.target) e.target = el;
      e.currentTarget = el;
      let stopped = false;
      e.stopPropagation = () => { stopped = true; };
      e.preventDefault = e.preventDefault || (() => {});
      for (const fn of listeners.get(e.type) || []) fn(e);
      if (!stopped && e.type === "click" && el.parentNode && el.parentNode.dispatchEvent) {
        el.parentNode.dispatchEvent(e);
      }
      return true;
    },
    click() { if (!el.disabled) el.dispatchEvent({ type: "click" }); },
    focus() {},
    scrollIntoView() {},
    showModal() { el.open = true; },
    close(val) { el.open = false; if (val !== undefined) el.returnValue = val; el.dispatchEvent({ type: "close" }); },
    append(...nodes) {
      for (const n of nodes) {
        if (typeof n === "string") el.textContent += n;
        else if (n) { n.parentNode = el; el.children.push(n); }
      }
    },
    prepend(...nodes) {
      for (const n of nodes.reverse()) {
        if (n && typeof n !== "string") { n.parentNode = el; el.children.unshift(n); }
      }
    },
    appendChild(n) { el.append(n); return n; },
    insertBefore(n, ref) { n.parentNode = el; const i = el.children.indexOf(ref); if (i >= 0) el.children.splice(i, 0, n); else el.children.push(n); return n; },
    replaceChildren(...nodes) { el.children = []; el.append(...nodes); },
    add(opt) { el.options.push(opt); if (el.options.length === 1 && !el.value) el.value = opt.value; },
    querySelector(sel) { return findAll(el, sel)[0] || null; },
    querySelectorAll(sel) { return findAll(el, sel); },
    closest(sel) {
      let cur = el;
      while (cur) {
        if (matches(cur, sel)) return cur;
        cur = cur.parentNode;
      }
      return null;
    },
    get childElementCount() { return el.children.length; },
    get className() { return Array.from(el._classSet || []).join(" "); },
    set className(v) {
      el._classSet = new Set(String(v || "").split(/\s+/).filter(Boolean));
      el.classList = makeClassList(Array.from(el._classSet));
    },
  };
  return el;
}

function matches(el, sel) {
  if (!el || !sel) return false;
  if (sel.startsWith("#")) return el.id === sel.slice(1);
  if (sel.startsWith(".")) return Boolean(el.classList && el.classList.contains(sel.slice(1)));
  if (sel === "[data-slot]") return Boolean(el.dataset && el.dataset.slot !== undefined);
  if (/^[a-z]+$/.test(sel)) return el.tagName.toLowerCase() === sel;
  return false;
}

function findAll(rootEl, sel) {
  const out = [];
  const walk = (node) => {
    for (const ch of node.children || []) {
      if (matches(ch, sel)) out.push(ch);
      walk(ch);
    }
  };
  walk(rootEl);
  return out;
}

function createHarness({ initialLocalStorage = {}, initialTargetAlbum = null, saveToAlbum = null } = {}) {
  const elements = new Map();
  const getEl = (id) => {
    if (!elements.has(id)) {
      const el = makeEl(id.includes("Select") ? "select" : "div", id);
      if (id === "stagePromoteBtn") {
        const sp = makeEl("span");
        el.append(sp);
      }
      if (id === "runJobBtn") {
        const sp = makeEl("span");
        el.append(sp);
      }
      elements.set(id, el);
    }
    return elements.get(id);
  };
  const root = {
    getElementById: getEl,
    querySelector: (sel) => {
      for (const el of elements.values()) {
        if (matches(el, sel)) return el;
        const hit = findAll(el, sel)[0];
        if (hit) return hit;
      }
      return null;
    },
    querySelectorAll: (sel) => {
      const out = [];
      for (const el of elements.values()) {
        if (matches(el, sel)) out.push(el);
        out.push(...findAll(el, sel));
      }
      return out;
    },
    addEventListener() {},
  };

  const store = new Map(Object.entries(initialLocalStorage));
  const localStorage = {
    getItem: (k) => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => store.set(k, String(v)),
    removeItem: (k) => store.delete(k),
  };

  const presetsPayload = {
    channel: { id: "volcengine_seedream", provider: "volcengine_seedream", label: "火山方舟" },
    default_provider: "volcengine_seedream",
    models: [
      { id: "doubao-seedream-5-5-261028", label: "Seedream 5.5 旗舰", supports_transparent: true },
      { id: "ep-custom-model-01", label: "自定义模型 (ep-custom-model-01)", supports_transparent: true },
    ],
    presets: [
      {
        id: "face_anchor", stage_id: "stage_1", name: "阶段1 正脸锚",
        model: "doubao-seedream-5-5-261028", size: "1536x1536", transparent: false, shot_mode: "standard", scene_tag: "portrait_anchor",
        prompt_template: "face_tpl", prompt_without_style_anchor: "face_plain", use_builtin_style_anchor: true,
        reference_slots: [{ position: 1, id: "identity", label: "角色身份原图", required: true }],
      },
      {
        id: "fullbody_transparent", stage_id: "stage_2", name: "阶段2 全身透明底",
        model: "doubao-seedream-5-5-261028", size: "1280x1920", transparent: true, shot_mode: "standard", scene_tag: "fullbody_transparent",
        prompt_template: "fullbody_tpl", prompt_without_style_anchor: "fullbody_plain", use_builtin_style_anchor: true,
        reference_slots: [{ position: 1, id: "face_anchor", label: "正脸锚图", required: true }, { position: 2, id: "outfit_ref", label: "穿搭参考", required: false }],
      },
      {
        id: "life_photo", stage_id: "stage_3b", name: "阶段3B 第一人称自拍",
        model: "doubao-seedream-5-5-261028", size: "1200x1600", transparent: false, shot_mode: "same_room_reangle", scene_tag: "desk",
        prompt_template: "selfie_tpl", prompt_without_style_anchor: "selfie_tpl", use_builtin_style_anchor: false,
        reference_slots: [{ position: 1, id: "fullbody_transparent", label: "透明立绘", required: true }, { position: 2, id: "scene_plate", label: "2D 空镜", required: true }],
      },
      {
        id: "life_photo_pro", stage_id: "stage_4", name: "阶段4 第一人称随手拍",
        model: "doubao-seedream-5-5-261028", size: "1200x1600", transparent: false, shot_mode: "same_room_reangle", scene_tag: "sofa",
        prompt_template: "NEW_SAFE_POV_PROMPT", prompt_without_style_anchor: "NEW_SAFE_POV_PROMPT", use_builtin_style_anchor: false,
        reference_slots: [
          { position: 1, id: "draft_or_character", label: "角色参考", required: true },
          { position: 2, id: "scene_or_constraint", label: "场景空镜", required: true },
          { position: 3, id: "fullbody_outfit_ref", label: "全身立绘 / 穿搭参考（可选，防下装漂移）", required: false },
        ],
      },
    ],
  };

  const mockFetch = async (url, opts = {}) => {
    const u = String(url);
    const json = (obj) => ({ ok: true, status: 200, json: async () => obj });
    if (u.startsWith("/api/studio/bootstrap")) {
      return json({
        ok: true, default_work_dir: "/tmp/work", presets: [],
        models: presetsPayload.models,
        traffic_light: { green: [], yellow: [], red: [] },
        builtin_scenes: [{ id: "living_room_afternoon", name: "客厅午后", time_slot: "day", scene_tag: "sofa", preview_url: "/api/studio/scenes/living_room_afternoon/file" }],
        builtin_outfits: [{ id: "home_casual", name: "居家休闲风", preview_url: "/api/studio/outfits/home_casual/file" }],
        library: {
          paths: {}, status: {}, characters: [], outfits: [],
          scenes: [{ id: "local_scene_000_sofa_evening", name: "sofa evening", path: "/tmp/scenes/sofa_evening.webp", preview_url: "/api/studio/file?p=sofa", category: "evening", time_slot: "evening", scene_tag: "sofa", source: "local" }],
        },
        ref_thumbs: { outfits: [], scenes: [{ id: "evening__sofa_evening", name: "sofa evening", thumb_url: "/thumb/sofa.webp" }] },
      });
    }
    if (u.startsWith("/api/presets")) return json(presetsPayload);
    if (u.startsWith("/api/settings")) return json({ has_api_key: true, api_key_masked: "****1234", source: "local_file" });
    if (u.startsWith("/api/studio/scenes")) return json({ ok: true, scenes: [{ id: "living_room_afternoon", name: "客厅午后", time_slot: "day", scene_tag: "sofa", preview_url: "/api/studio/scenes/living_room_afternoon/file" }] });
    if (u.startsWith("/api/studio/outfits")) return json({ ok: true, outfits: [{ id: "home_casual", name: "居家休闲风", preview_url: "/api/studio/outfits/home_casual/file" }] });
    if (u.startsWith("/api/studio/characters")) return json({ active_character_id: "c1", characters: [{ id: "c1", name: "小鱼" }] });
    if (u.startsWith("/api/studio/estimate")) return json({ ok: true, total_cny: 0.23, total_usd: 0, currency: "CNY", eta_text: "20-30s", count: 1, skipped: 0, plan_id: "p1", breakdown: [{ action: "generate", output_rel_path: "shot_01.png" }] });
    if (u.startsWith("/api/studio/refs/promote")) {
      const body = JSON.parse(opts.body || "{}");
      return json({ ok: true, file: { name: body.path.split("/").pop(), path: body.path, url: "/api/studio/file?p=" + encodeURIComponent(body.path) } });
    }
    if (u.startsWith("/api/studio/gallery")) {
      return json({
        exists: true, work_dir: "/tmp/work", next_shot_id: "shot_11",
        items: [
          { shot_id: "shot_10", preset_id: "life_photo", scene_tag: "sofa", time_slot: "evening", output_rel_path: "shot_10.png", abs_path: "/tmp/work/shot_10.png", url: "/api/studio/file?p=shot_10.png&t=300" },
          { shot_id: "shot_02_body", preset_id: "fullbody_transparent", scene_tag: "fullbody_transparent", transparent: true, output_rel_path: "shot_02_body.png", abs_path: "/tmp/work/shot_02_body.png", url: "/api/studio/file?p=shot_02_body.png&t=200" },
          { shot_id: "shot_01_face", preset_id: "face_anchor", scene_tag: "portrait_anchor", transparent: false, output_rel_path: "shot_01_face.png", abs_path: "/tmp/work/shot_01_face.png", url: "/api/studio/file?p=shot_01_face.png&t=100" },
        ],
      });
    }
    return json({ ok: true });
  };

  const sandbox = {
    window: { localStorage, fetch: mockFetch, innerHeight: 900, confirm: () => true },
    document: {
      currentScript: { hasAttribute: (a) => a === "data-canvas" },
      documentElement: { dataset: { theme: "dark" } },
      createElement: (tag) => {
        const node = makeEl(tag);
        let _id = "";
        Object.defineProperty(node, "id", {
          get() { return _id; },
          set(v) { _id = String(v || ""); if (_id) elements.set(_id, node); },
          enumerable: true,
        });
        return node;
      },
      createElementNS: (_ns, tag) => makeEl(tag),
    },
    Option: function(text, value) { return { textContent: text, value }; },
    Event: function(type) { this.type = type; },
    URL,
    location: { href: "http://127.0.0.1:7865/" },
    localStorage,
    sessionStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    setTimeout, clearTimeout, setInterval, clearInterval,
    console,
  };
  vm.createContext(sandbox);
  vm.runInContext(appCode, sandbox);
  const mount = () => sandbox.window.mountStudioCanvas({
    root, fetch: mockFetch, media: (u) => u, saveToAlbum, initialTargetAlbum,
  });
  const clickRecipe = (id) => {
    const card = getEl("starterRecipeBar").children.find((c) => c.dataset.recipe === id);
    assert.ok(card, "recipe card not found: " + id);
    card.click();
  };
  return { mount, getEl, localStorage, clickRecipe };
}

(async () => {
  // 1. Draft migration: untouched stage 4 Flash migrates to 5.5; user-customized stage 4 Flash is preserved.
  {
    const legacyPov = "以图1仅参考角色穿搭的衣袖面料、花纹、配色、袜子或随身小配饰以及统一画风，严禁出现角色脸部或正面人像；以图2保持同一房间的沙发、抱枕、墙面装饰画、灯具与室内光影氛围。生成竖屏第一人称不露脸日常随手拍视角（POV），例如低头俯拍窝在沙发毛毯里的双腿与袜子，或手持热饮、手机、点心的瞬间，画面下方边缘自然露出角色同款衣服袖口或手部细节，真实手机微距与日常焦段柔和光影质感，像刚拍完发给朋友的生活抓拍，无人物露脸、无文字水印。";
    const key = "tokilife.studio.uiState.v3";
    const oldDefault = JSON.stringify({
      activeStarterId: "life_photo_pro",
      recipeParams: { life_photo_pro: { model: "doubao-seedream-5-0-flash-260915", size: "1200x1600", shotMode: "same_room_reangle" } },
      promptDrafts: { life_photo_pro: legacyPov },
    });
    const h = createHarness({ initialLocalStorage: { [key]: oldDefault } });
    const api = await h.mount();
    assert.equal(h.getEl("modelSelect").value, "doubao-seedream-5-5-261028", "unmodified stage 4 draft must migrate to 5.5 flagship");
    assert.equal(h.getEl("promptInput").value, "NEW_SAFE_POV_PROMPT", "unmodified legacy POV prompt must migrate");
    api.destroy();
  }
  {
    const key = "tokilife.studio.uiState.v3";
    const lightingLateNight = "深夜柔和暖黄台灯光照，窗外夜色，光影方向与室内暖灯一致。";
    const lightingEvening = "傍晚温暖夕阳余晖与室内柔光交织，光影方向自然统一。";
    const legacyPov = "以图1仅参考角色穿搭的衣袖面料、花纹、配色、袜子或随身小配饰以及统一画风，严禁出现角色脸部或正面人像；以图2保持同一房间的沙发、抱枕、墙面装饰画、灯具与室内光影氛围。生成竖屏第一人称不露脸日常随手拍视角（POV），例如低头俯拍窝在沙发毛毯里的双腿与袜子，或手持热饮、手机、点心的瞬间，画面下方边缘自然露出角色同款衣服袖口或手部细节，真实手机微距与日常焦段柔和光影质感，像刚拍完发给朋友的生活抓拍，无人物露脸、无文字水印。";
    // Legacy V3 POV + trailing lighting suffix migrates, preserves lighting suffix, and persists back to localStorage.
    const withLighting = JSON.stringify({
      activeStarterId: "life_photo_pro",
      stage4DefaultMigrated: true,
      recipeParams: { life_photo_pro: { model: "doubao-seedream-5-5-261028", size: "1200x1600", shotMode: "same_room_reangle" } },
      promptDrafts: { life_photo_pro: "  " + legacyPov + "\n" + lightingLateNight + "  " },
    });
    const h1 = createHarness({ initialLocalStorage: { [key]: withLighting } });
    const api1 = await h1.mount();
    const expected1 = "NEW_SAFE_POV_PROMPT\n" + lightingLateNight;
    assert.equal(h1.getEl("promptInput").value, expected1, "legacy V3 POV with lighting suffix must migrate and keep lighting");
    const persisted1 = JSON.parse(h1.localStorage.getItem(key));
    assert.equal(persisted1.promptDrafts.life_photo_pro, expected1, "migrated draft must be persisted back to localStorage");
    api1.destroy();

    // Legacy short stage-4 variant + evening lighting suffix migrates and persists back to localStorage.
    const shortLegacy = "竖屏第一人称不露脸日常随手拍视角（POV），低头俯拍窝在沙发毛毯里手持热饮的瞬间";
    const withVariant = JSON.stringify({
      activeStarterId: "life_photo_pro",
      stage4DefaultMigrated: true,
      recipeParams: { life_photo_pro: { model: "doubao-seedream-5-5-261028", size: "1200x1600", shotMode: "same_room_reangle" } },
      promptDrafts: { life_photo_pro: shortLegacy + "\n" + lightingEvening },
    });
    const h2 = createHarness({ initialLocalStorage: { [key]: withVariant } });
    const api2 = await h2.mount();
    const expected2 = "NEW_SAFE_POV_PROMPT\n" + lightingEvening;
    assert.equal(h2.getEl("promptInput").value, expected2, "legacy short stage-4 variant must migrate and keep lighting");
    const persisted2 = JSON.parse(h2.localStorage.getItem(key));
    assert.equal(persisted2.promptDrafts.life_photo_pro, expected2, "migrated short variant must be persisted back to localStorage");
    api2.destroy();

    // Even previously user-customized Flash drafts silently fall back to Seedream 5.5 flagship,
    // while user-customized prompt text is preserved untouched.
    const customWithLighting = "我的自定义随手拍提示词\n" + lightingEvening;
    const userCustomFlash = JSON.stringify({
      activeStarterId: "life_photo_pro",
      recipeParams: { life_photo_pro: { model: "doubao-seedream-5-0-flash-260915", modelCustomized: true, size: "1200x1600", shotMode: "same_room_reangle" } },
      promptDrafts: { life_photo_pro: customWithLighting },
    });
    const h = createHarness({ initialLocalStorage: { [key]: userCustomFlash } });
    const api = await h.mount();
    assert.equal(h.getEl("modelSelect").value, "doubao-seedream-5-5-261028", "retired Flash model in draft must silently fall back to 5.5 flagship");
    assert.equal(h.getEl("promptInput").value, customWithLighting, "user-customized prompt with lighting must be preserved");
    api.destroy();

    // Non-Flash custom model ID in localStorage draft is preserved when available in models.
    const userCustomModel = JSON.stringify({
      activeStarterId: "life_photo_pro",
      recipeParams: { life_photo_pro: { model: "ep-custom-model-01", modelCustomized: true, size: "1200x1600", shotMode: "same_room_reangle" } },
      promptDrafts: { life_photo_pro: customWithLighting },
    });
    const hCustom = createHarness({ initialLocalStorage: { [key]: userCustomModel } });
    const apiCustom = await hCustom.mount();
    assert.equal(hCustom.getEl("modelSelect").value, "ep-custom-model-01", "non-Flash custom model ID must be preserved");
    apiCustom.destroy();
  }

  // 2. Entering Studio from character detail ("生成照片") with initialTargetAlbum clears stale preview (shot_10) & disables save/promote.
  {
    const h = createHarness({
      initialTargetAlbum: { id: "alb_new_char", label: "小满" },
      saveToAlbum: async () => {},
    });
    const api = await h.mount();
    for (let i = 0; i < 4; i++) await new Promise((r) => setImmediate(r));
    assert.equal(h.getEl("stageImage").classList.contains("hidden"), true, "stale shot_10 image must stay hidden on target entry");
    assert.equal(h.getEl("stageEmpty").classList.contains("hidden"), false, "empty state must show for switched target");
    assert.equal(h.getEl("previewActions").classList.contains("hidden"), true, "preview actions must stay hidden");
    assert.equal(h.getEl("stageSaveAlbum").disabled, true, "save button must be disabled before selecting/generating");
    assert.equal(h.getEl("stagePromoteBtn").disabled, true, "promote button must be disabled before selecting/generating");

    // 3. Selecting 01/02 shows "保存为角色参考图"; selecting 03 shows "保存到角色相册".
    const frames = h.getEl("galleryGrid").children;
    const fFace = frames.find((f) => f.title === "shot_01_face");
    const fBody = frames.find((f) => f.title === "shot_02_body");
    const fLife = frames.find((f) => f.title === "shot_10");
    fFace.click();
    assert.equal(h.getEl("stageSaveAlbum").textContent, "保存为角色参考图", "stage 1 face anchor must use reference save label");
    fBody.click();
    assert.equal(h.getEl("stageSaveAlbum").textContent, "保存为角色参考图", "stage 2 fullbody must use reference save label");
    fLife.click();
    assert.equal(h.getEl("stageSaveAlbum").textContent, "保存到角色相册", "stage 3 selfie must use album photo save label");

    // 4. Promoting stage 3 (shot_10) to stage 4 auto-fills slot 3 with available stage 2 fullbody transparent ref.
    h.getEl("stagePromoteBtn").click();
    for (let i = 0; i < 4; i++) await new Promise((r) => setImmediate(r));
    const slot2 = h.getEl("refList").querySelectorAll("[data-slot]").find((s) => String(s.dataset.slot) === "2");
    assert.ok(slot2, "stage 4 must render optional slot 3 for fullbody outfit ref");
    const slot2Img = slot2.querySelectorAll("button").find((b) => b.dataset.act === "pick");
    assert.ok(slot2Img && slot2Img.title.includes("shot_02_body"), "slot 3 must auto-populate stage 2 fullbody ref");

    // 5. Scene showcase & scene library localize "sofa evening" -> "客厅沙发 · 傍晚".
    const showcaseNames = h.getEl("refShowcaseGrid").children.map((c) => c.title);
    assert.equal(showcaseNames.some((n) => n.includes("客厅沙发 · 傍晚")), true, "showcase must localize sofa evening");
    assert.equal(showcaseNames.some((n) => /sofa[\s_]evening/i.test(n)), false, "showcase must not leak raw English scene filename");

    api.destroy();
  }
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
`
	scriptPath := filepath.Join(tmp, "verify_w3d.js")
	if err := os.WriteFile(scriptPath, []byte(harness), 0o600); err != nil {
		t.Fatalf("write temp harness: %v", err)
	}
	cmd := exec.Command(nodeBin, scriptPath, appPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node w3d frontend regression failed: %v\n%s", err, string(out))
	}
}

func TestW3LPricingDisclaimerAndCustomModelEstimate(t *testing.T) {
	// 1. Studio HTML has billing disclaimer and zero Flash options.
	htmlBytes, err := webui.StaticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatalf("read studio index.html: %v", err)
	}
	htmlStr := string(htmlBytes)
	if strings.Contains(strings.ToLower(htmlStr), "5-0-flash") || strings.Contains(htmlStr, "5.0 Flash") {
		t.Fatalf("studio index.html still contains retired Flash option/copy")
	}
	const wantDisclaimer = "费用按火山方舟 Seedream 5.5 公开刊例价结合参考图张数与输出分辨率估算，实际扣费以火山引擎费用中心账单（含套餐包/代金券/折扣）为准"
	if !strings.Contains(htmlStr, wantDisclaimer) {
		t.Fatalf("studio index.html missing billing disclaimer")
	}

	// 2. Studio estimate API computes tiered Seedream 5.5 prices & supports custom model from .local_settings.json.
	workDir := filepath.Join(t.TempDir(), "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(t.TempDir(), ".local_settings.json")
	store := config.NewLocalSettingsStore(settingsPath)
	if err := store.SaveGenerationOverride(config.DefaultV2GenerationProfileID, config.GenerationChannelOverride{
		Model: "ep-custom-w3l-test",
	}); err != nil {
		t.Fatalf("SaveGenerationOverride: %v", err)
	}
	srv, err := New(Options{DefaultWorkDir: workDir, SettingsPath: settingsPath})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Bootstrap exposes Seedream 5.5 + custom model, never Flash.
	bResp, bBody := doJSON(t, http.MethodGet, ts.URL+"/api/studio/bootstrap", nil, nil)
	if bResp.StatusCode != 200 {
		t.Fatalf("bootstrap status=%d", bResp.StatusCode)
	}
	models, _ := bBody["models"].([]any)
	foundFlagship, foundCustom := false, false
	for _, rawM := range models {
		m, _ := rawM.(map[string]any)
		id, _ := m["id"].(string)
		if strings.Contains(strings.ToLower(id), "flash") {
			t.Fatalf("bootstrap must not expose Flash model: %+v", models)
		}
		if id == modelFlagship {
			foundFlagship = true
		}
		if id == "ep-custom-w3l-test" {
			foundCustom = true
		}
	}
	if !foundFlagship || !foundCustom {
		t.Fatalf("bootstrap models missing flagship(%v) or custom(%v): %+v", foundFlagship, foundCustom, models)
	}

	// Dynamic tiered estimate matrix via HTTP /api/studio/estimate.
	cases := []struct {
		model     string
		size      string
		refCount  int
		wantCNY   float64
		wantUnits float64
	}{
		{modelFlagship, "1200x1600", 0, 0.13, 1300},
		{modelFlagship, "1200x1600", 1, 0.18, 1800},
		{modelFlagship, "1200x1600", 2, 0.23, 2300},
		{modelFlagship, "1200x1600", 3, 0.28, 2800},
		{modelFlagship, "2048x2048", 1, 0.28, 2800},
		{modelFlagship, "2048x2048", 2, 0.33, 3300},
		{"ep-custom-w3l-test", "1200x1600", 1, 0.18, 1800},
	}
	for _, tc := range cases {
		raw, _ := json.Marshal(map[string]any{
			"mode":      "single",
			"model":     tc.model,
			"size":      tc.size,
			"ref_count": tc.refCount,
			"prompt":    "tiered estimate check",
		})
		resp, body := postJSONMap(t, ts.URL+"/api/studio/estimate", raw)
		if resp.StatusCode != 200 || body["ok"] != true {
			t.Fatalf("estimate(%+v) failed: %d %+v", tc, resp.StatusCode, body)
		}
		if body["total_cny"] != tc.wantCNY || body["total_units"] != tc.wantUnits {
			t.Fatalf("estimate(%+v) = cny:%v units:%v, want cny:%v units:%v", tc, body["total_cny"], body["total_units"], tc.wantCNY, tc.wantUnits)
		}
	}
}
