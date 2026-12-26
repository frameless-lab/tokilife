((mount) => {
  if (document.currentScript?.hasAttribute("data-canvas")) window.mountStudioCanvas = mount;
  else mount();
})(async function mount({root = document, fetch = window.fetch.bind(window), media = url => url, saveToAlbum, onRefPackChange, onSettingsChanged, initialTargetAlbum = null} = {}) {

  // Display only. Keep samples out of gallery selection, references and job payloads.
  const DAY_SAMPLE = {url: "/static/seaside.webp", shot_id: "海风与晴日"};
  const NIGHT_SAMPLE = {url: "/static/moonlit-studio.webp", shot_id: "月夜画室"};

  function sampleArtwork() {
    return document.documentElement.dataset.theme === "light" ? DAY_SAMPLE : NIGHT_SAMPLE;
  }

  const STARTER_META = {
    face_anchor: {
      title: "正脸锚图",
      sub: "定五官与画风",
      placeholder: "阶段 01 正脸锚图：描述正面平视表情、发饰细节与干净浅底（5.5 旗舰定五官与画风）",
    },
    fullbody_transparent: {
      title: "全身透明立绘",
      sub: "原生透明底 + 穿搭",
      placeholder: "阶段 02 全身透明立绘：留空或微调站姿与细节，服装款式默认以图 2 穿搭参考为准（5.5 旗舰透明底）",
    },
    life_photo: {
      title: "第一人称自拍",
      sub: "竖屏精致自拍 · 同房间光影",
      placeholder: "阶段 03 第一人称自拍：描述前置镜头第一人称自拍视角下的表情、角度与同房间光影细节（5.5 旗舰 3:4 竖屏）",
    },
    life_photo_pro: {
      title: "第一人称随手拍",
      sub: "不露脸 POV · 顺向透视与穿搭",
      placeholder: "阶段 04 第一人称随手拍：描述手持热饮/点心或窗边茶几随手拍等顺应空镜透视的不露脸 POV 与衣袖细节（5.5 旗舰 3:4 竖屏）",
    },
  };

  const LIGHTING_SNIPPETS = {
    day: "日间柔和自然窗光照亮角色与房间，光影方向与室内环境一致。",
    evening: "傍晚温暖夕阳余晖与室内柔光交织，光影方向自然统一。",
    late_night: "深夜柔和暖黄台灯光照，窗外夜色，光影方向与室内暖灯一致。",
  };
  const LEGACY_LIGHTING_SNIPPETS = [
    "午后柔和窗光自然照亮角色与房间，光影方向一致。",
  ];
  const NON_ROOM_SCENE_TAGS = new Set(["", "standalone", "default", "portrait_anchor", "fullbody_transparent"]);
  const RECIPE_ICONS = {
    face_anchor: `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M3 8V5a2 2 0 0 1 2-2h3m8 0h3a2 2 0 0 1 2 2v3m0 8v3a2 2 0 0 1-2 2h-3M8 21H5a2 2 0 0 1-2-2v-3M15 9a3 3 0 1 1-6 0 3 3 0 0 1 6 0M6.7 17q5.3-6 10.6 0"/></svg>`,
    fullbody_transparent: `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M14.4 4.8a2.4 2.4 0 1 1-4.8 0 2.4 2.4 0 1 1 4.8 0M4 9l8 1 8-1m-10 1v4.5L8 21m6-11v4.5l2 6.5"/></svg>`,
    life_photo: `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M5 3h14q2 0 2 2v14q0 2-2 2H5q-2 0-2-2V5q0-2 2-2ZM3 17l5-4 3 2 5-6 5 6M10 8a1.5 1.5 0 1 1-3 0 1.5 1.5 0 1 1 3 0"/></svg>`,
    life_photo_pro: `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M10 3Q11 11 19 12Q11 13 10 21Q9 13 1 12Q9 11 10 3ZM19 2v5m-2.5-2.5h5M19 17v4m-2-2h4"/></svg>`,
  };

  function recipeIcon(recipeId) {
    return RECIPE_ICONS[recipeId] || RECIPE_ICONS.life_photo;
  }


  const state = {
    bootstrap: null,
    channel: null,
    models: new Map(),
    starterPresets: [],
    builtinScenes: [],
    builtinOutfits: [],
    library: { paths: {}, status: {}, characters: [], scenes: [], outfits: [] },
    replenish: { has_api_key: false, config: { enabled: false, preset: "conservative", max_daily_count: 2, min_interval_minutes: 120, max_daily_cny: 1.0, model: "doubao-seedream-5-5-261028" } },
    openLibraryDrawer: null,
    sceneFilter: "all",
    characterFilter: "characters",
    outfitTextEdited: false,
    selectedSceneMeta: null,
    confirmedOutfit: null,
    fullbodyRef: null,
    stageHandoff: null,
    stage4DefaultMigrated: false,
    activeStarterId: null,
    settings: { has_api_key: false, api_key_masked: "", source: "" },
    mode: "single",
    refs: [],
    galleryItems: [],
    galleryDirectory: "",
    selectedItemPath: "",
    targetAlbumId: "",
    targetAlbumLabel: "",
    targetSwitchedEmpty: false,
    pickedRefSlot: null,
    refRevision: 0,
    nextShotId: "shot_01",
    promotePending: false,
    saveAlbumPending: false,
    estimateRevision: 0,
    galleryRevision: 0,
    activeJobId: null,
    pollTimer: null,
    destroyed: false,
    rerunTarget: null,
    publishTarget: null,
    isConfirming: false,
    isSubmitting: false,
    cooldownUntil: 0,
    refThumbs: null,
    refThumbsLoading: false,
    refThumbsLoaded: false,
    refThumbsError: "",
    refThumbsSeq: 0,
    refThumbsAbort: null,
    refpack: null,
    showcaseTab: "outfits",
    refPackPollTimer: null,
    quickStartActive: false,
    promptDrafts: {},
    recipeParams: {},
    estimateOk: false,
    estimateError: "",
    promptDialogInitial: "",
    onboardingCollapsed: false,
    activeTab: "studio",
  };

  const MODEL_FLAGSHIP_ID = "doubao-seedream-5-5-261028";
  function isDeprecatedFlashModel(id) {
    const low = String(id || "").trim().toLowerCase();
    if (!low) return false;
    return low === "flash" || low === "5.0-flash" || low === "5-0-flash" ||
      low === "seedream-5.0-flash" || low === "seedream-5-0-flash" ||
      low.includes("seedream-5-0-flash") || low.includes("seedream-5.0-flash");
  }
  const LEGACY_V3_SELFIE = "以图1严格锁定角色五官、发型、发饰与当前穿搭细节，以图2保持同一房间的装修风格、家具陈设、材质与室内光影氛围。生成竖屏第一人称手持手机自拍视角，角色贴近镜头呈半身近景构图，单臂自然伸向画面前景边缘举起手机，神态自然亲切看向镜头，背景自然带出同房间局部空间与柔和景深，手机真实抓拍透视与准确手部结构，保持2D细腻日系动漫质感，无第三人称远景监控感、无文字水印。";
  const LEGACY_V3_POV = "以图1仅参考角色穿搭的衣袖面料、花纹、配色、袜子或随身小配饰以及统一画风，严禁出现角色脸部或正面人像；以图2保持同一房间的沙发、抱枕、墙面装饰画、灯具与室内光影氛围。生成竖屏第一人称不露脸日常随手拍视角（POV），例如低头俯拍窝在沙发毛毯里的双腿与袜子，或手持热饮、手机、点心的瞬间，画面下方边缘自然露出角色同款衣服袖口或手部细节，真实手机微距与日常焦段柔和光影质感，像刚拍完发给朋友的生活抓拍，无人物露脸、无文字水印。";
  const LEGACY_STAGE4_POV_TEMPLATES = new Set([
    LEGACY_V3_POV,
    "竖屏第一人称不露脸日常随手拍视角（POV），低头俯拍窝在沙发毛毯里手持热饮的瞬间",
    "竖屏第一人称不露脸日常随手拍视角（POV），低头俯拍窝在沙发毛毯里手持热饮的瞬间。",
  ]);

  function migrateLegacyStage4Draft(rawDraft, newTemplate) {
    if (typeof rawDraft !== "string" || typeof newTemplate !== "string" || !newTemplate.trim()) {
      return { migrated: false, value: rawDraft };
    }
    const lightingList = [...Object.values(LIGHTING_SNIPPETS), ...LEGACY_LIGHTING_SNIPPETS];
    let base = rawDraft.replace(/\r\n/g, "\n").trim();
    const trailingLighting = [];
    let stripped = true;
    while (stripped && base) {
      stripped = false;
      for (const snippet of lightingList) {
        if (base.endsWith(snippet)) {
          trailingLighting.unshift(snippet);
          base = base.slice(0, base.length - snippet.length).trim();
          stripped = true;
          break;
        }
      }
    }
    if (!LEGACY_STAGE4_POV_TEMPLATES.has(base)) {
      return { migrated: false, value: rawDraft };
    }
    const next = trailingLighting.length > 0
      ? `${newTemplate.trim()}\n${trailingLighting.join("\n")}`
      : newTemplate;
    return { migrated: true, value: next };
  }
  const UI_STATE_KEY = "tokilife.studio.uiState.v3";
  const LEGACY_UI_STATE_KEYS = ["tokilife.studio.uiState.v2", "tokilife.studio.uiState.v1"];

  const LOCALIZED_SCENE_NAMES = {
    living_room_afternoon: "客厅午后",
    study_desk_day: "书桌傍晚",
    bedroom_cozy_night: "卧室柔光",
    mirror_empty: "全身镜空镜 · 日间",
    balcony_evening: "阳台 · 傍晚",
    desk_evening: "书桌 · 傍晚",
    kitchen_evening: "厨房 · 傍晚",
    sofa_evening: "客厅沙发 · 傍晚",
    cam07_bedroom_wide: "卧室全景 · 深夜",
    cam08_bedroom_front: "卧室正面 · 深夜",
    cam09_bedroom_bedside: "卧室床边 · 深夜",
    cam13_balcony_rail: "阳台栏杆 · 深夜",
    cam18_kitchen_dining: "餐厨空间 · 深夜",
    entry_coat: "玄关衣帽架 · 深夜",
    entry_sofa: "玄关与沙发 · 深夜",
    entry_wide: "玄关全景 · 深夜",
    sofa_front: "客厅沙发正面 · 深夜",
    sofa_side: "客厅沙发侧面 · 深夜",
    cam07_bedroom_wide_color: "白模 · 卧室全景",
    cam08_bedroom_front_color: "白模 · 卧室正面",
    cam09_bedroom_bedside_color: "白模 · 卧室床边",
    cam10_bedroom_desk_color: "白模 · 卧室书桌",
    cam11_balcony_wide_color: "白模 · 阳台全景",
    cam12_balcony_seat_color: "白模 · 阳台座椅",
    cam13_balcony_rail_color: "白模 · 阳台栏杆",
    cam14_balcony_plants_color: "白模 · 阳台绿植",
    cam15_kitchen_wide_color: "白模 · 厨房全景",
    cam16_kitchen_stove_color: "白模 · 厨房灶台",
    cam17_kitchen_sink_color: "白模 · 厨房水槽",
    cam18_kitchen_dining_color: "白模 · 餐厨空间",
  };

  function localizeSceneName(rawName, sceneId = "") {
    const normalizeKey = (val) => String(val || "")
      .trim()
      .replace(/\.[^.]+$/, "")
      .replace(/^(?:local_scene|local_wb)_\d+_/, "")
      .replace(/^(?:day|evening|late_night)__/, "")
      .replace(/\s+/g, "_")
      .toLowerCase();
    for (const candidate of [rawName, sceneId]) {
      const key = normalizeKey(candidate);
      if (key && LOCALIZED_SCENE_NAMES[key]) return LOCALIZED_SCENE_NAMES[key];
    }
    return String(rawName || sceneId || "").trim();
  }

  function loadUiState() {
    try {
      const raw = window.localStorage.getItem(UI_STATE_KEY);
      if (raw) {
        const parsed = JSON.parse(raw);
        return parsed && typeof parsed === "object" ? parsed : null;
      }
      let legacy = null;
      for (const legacyKey of LEGACY_UI_STATE_KEYS) {
        const legacyRaw = window.localStorage.getItem(legacyKey);
        if (legacyRaw) {
          if (!legacy) {
            try {
              const parsedLegacy = JSON.parse(legacyRaw);
              if (parsedLegacy && typeof parsedLegacy === "object") legacy = parsedLegacy;
            } catch {
              // Ignore malformed legacy cache
            }
          }
          window.localStorage.removeItem(legacyKey);
        }
      }
      if (!legacy) return null;
      // Migrate non-recipe UI preferences only; drop stale v1/v2 recipeParams/promptDrafts so new vertical first-person defaults take effect immediately.
      return {
        onboardingCollapsed: Boolean(legacy.onboardingCollapsed),
        activeTab: legacy.activeTab || "studio",
        mode: legacy.mode || "single",
        activeStarterId: legacy.activeStarterId || "",
        batchJson: typeof legacy.batchJson === "string" ? legacy.batchJson : "",
      };
    } catch {
      return null;
    }
  }

  function saveUiState() {
    try {
      const payload = {
        onboardingCollapsed: Boolean(state.onboardingCollapsed),
        activeTab: state.activeTab || "studio",
        mode: state.mode || "single",
        activeStarterId: state.activeStarterId || "",
        promptDrafts: state.promptDrafts || {},
        recipeParams: state.recipeParams || {},
        stage4DefaultMigrated: Boolean(state.stage4DefaultMigrated),
        batchJson: $("batchJsonInput")?.value || "",
      };
      window.localStorage.setItem(UI_STATE_KEY, JSON.stringify(payload));
    } catch {
      // Storage may be unavailable or full.
    }
  }

  function isBackdropClick(dialog, event) {
    if (!dialog || event.target !== dialog) return false;
    const rect = dialog.getBoundingClientRect();
    return event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom;
  }

  function formatEtaRange(minSec, maxSec) {
    const low = Number(minSec);
    const high = Number(maxSec);
    if (!Number.isFinite(low) || !Number.isFinite(high) || high <= 0) return "";
    if (high < 60) return `约 ${low}–${high} 秒`;
    const fmt = (sec) => {
      const mins = Math.max(1, Math.round(sec / 60));
      if (mins >= 60) {
        const h = Math.floor(mins / 60);
        const m = mins % 60;
        return m === 0 ? `${h} 小时` : `${h} 小时 ${m} 分钟`;
      }
      return `${mins} 分钟`;
    };
    const lowMin = Math.max(1, Math.round(low / 60));
    const highMin = Math.max(lowMin, Math.round(high / 60));
    if (highMin < 60) {
      return lowMin === highMin ? `约 ${lowMin} 分钟` : `约 ${lowMin}–${highMin} 分钟`;
    }
    if (lowMin === highMin) return `约 ${fmt(high)}`;
    if (lowMin < 60) return `约 ${lowMin} 分钟–${fmt(high)}`;
    return `约 ${fmt(low)}–${fmt(high)}`;
  }

  const $ = (id) => root.getElementById(id);
  const escapeHtml = (value) => String(value ?? "").replace(/[&<>"']/g, (char) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  })[char]);

  function showToast(msg) {
    const el = $("toast");
    el.textContent = msg;
    el.classList.remove("hidden");
    setTimeout(() => el.classList.add("hidden"), 2800);
  }

  function switchTab(tabName) {
    state.activeTab = tabName;
    for (const btn of root.querySelectorAll(".tab-btn")) {
      const active = btn.dataset.tab === tabName;
      btn.classList.toggle("active", active);
      if (active) {
        btn.setAttribute("aria-current", "page");
      } else {
        btn.removeAttribute("aria-current");
      }
    }
    for (const panel of root.querySelectorAll(".tab-panel")) {
      panel.classList.toggle("active", panel.id === `tab-${tabName}`);
    }
    saveUiState();
  }

  function formatSourceLabel(src) {
    if (src === "local_file" || src === "settings_file") return "网页本地保存";
    if (src === "env") return "环境变量";
    return "未配置";
  }




  function renderKeyStatus(settings) {
    state.settings = settings || { has_api_key: false, api_key_masked: "", source: "" };
    const pill = $("keySettingsBtn");
    const envEl = $("envStatus");
    const box = $("settingsStatusBox");
    const cfgBadge = $("configKeyBadge");
    const cfgDetail = $("configKeyDetail");

    if (state.settings.has_api_key) {
      const masked = state.settings.api_key_masked || "****";
      const srcLabel = formatSourceLabel(state.settings.source);
      pill.classList.remove("is-missing");
      pill.classList.add("is-ready");
      envEl.textContent = "已配置";
      box.innerHTML = `<strong style="color:var(--ok)">已配置</strong> · <code>${escapeHtml(masked)}</code> · ${srcLabel}`;
      cfgBadge.textContent = "已就绪";
      cfgBadge.className = "badge badge-done";
      cfgDetail.textContent = `${masked} · ${srcLabel}`;
    } else {
      pill.classList.remove("is-ready");
      pill.classList.add("is-missing");
      envEl.textContent = "未配置";
      box.innerHTML = `<strong style="color:var(--text)">未配置 Key</strong> · 配置后即可生成`;
      cfgBadge.textContent = "未配置";
      cfgBadge.className = "badge";
      cfgDetail.textContent = "请填写 API Key";
    }
    if (state.replenish) {
      state.replenish.has_api_key = Boolean(state.settings.has_api_key);
      if (!state.settings.has_api_key && state.replenish.config) state.replenish.config.enabled = false;
      renderReplenishConfig();
    }
  }

  async function refreshSettings() {
    const resp = await fetch("/api/settings", { cache: "no-store" });
    const data = await resp.json();
    renderKeyStatus(data);
    return data;
  }

  // Illustrative values only. Never register these as channels or send them to /api/settings.
  const providerExamples = {
    openai: ["我的生图服务", "https://api.example.com/v1", "image-model"],
    gemini: ["Gemini 示例", "https://gemini.example.com/v1beta", "gemini-image-example"],
    custom: ["自建生图服务", "https://images.example.com/api", "custom-image-model"],
  };

  function renderProviderExample() {
    const [name, url, model] = providerExamples[$("providerExample").value];
    $("exampleName").value = name;
    $("exampleUrl").value = url;
    $("exampleModel").value = model;
  }

  function resetKeyInput() {
    $("apiKeyInput").value = "";
    $("apiKeyInput").type = "password";
    $("toggleKeyVisBtn").textContent = "显示";
  }

  function showProviderPanel(preview) {
    $("builtinProviderPanel").hidden = preview;
    $("customProviderPanel").hidden = !preview;
    $("builtinProviderBtn").setAttribute("aria-pressed", String(!preview));
    $("customProviderBtn").setAttribute("aria-pressed", String(preview));
    if (preview) {
      renderProviderExample();
      $("apiKeyInput").type = "password";
      $("toggleKeyVisBtn").textContent = "显示";
    }
  }

  function openSettingsModal(hintMsg = "", example = "") {
    const preview = Boolean(example);
    const fb = $("settingsFeedback");
    fb.textContent = hintMsg;
    fb.className = hintMsg ? "settings-feedback err" : "settings-feedback hidden";
    resetKeyInput();
    $("providerExample").value = example || "openai";
    showProviderPanel(preview);
    $("settingsModal").showModal();
    $(preview ? "providerExample" : "apiKeyInput").focus();
  }

  function closeSettingsModal() {
    $("settingsModal").close();
  }

  function requestCloseSettingsModal() {
    const dialog = $("settingsModal");
    if (!dialog.open) return true;
    const hasUnsavedKey = !$("builtinProviderPanel").hidden && $("apiKeyInput").value.trim() !== "";
    if (hasUnsavedKey && !window.confirm("API Key 尚未保存，确定放弃修改并关闭吗？")) {
      return false;
    }
    closeSettingsModal();
    return true;
  }

  function requestClosePromptDialog() {
    const dialog = $("promptDialog");
    if (!dialog.open) return true;
    const hasUnsaved = $("expandedPrompt").value !== state.promptDialogInitial;
    if (hasUnsaved && !window.confirm("画面描述有未应用的修改，确定放弃并关闭吗？")) {
      return false;
    }
    dialog.close("cancel");
    return true;
  }

  async function submitSettingsKey(rawKey) {
    if ($("builtinProviderPanel").hidden || !$("settingsModal").open) return false;
    const fb = $("settingsFeedback");
    fb.classList.add("hidden");
    const resp = await fetch("/api/settings", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(state.bootstrap.channel
        ? { channel: state.channel.id, api_key: rawKey }
        : { volcengine_api_key: rawKey }),
    });
    const data = await resp.json();
    if (!resp.ok) {
      const msg = data.detail || "保存 Key 失败";
      fb.textContent = msg;
      fb.className = "settings-feedback err";
      fb.classList.remove("hidden");
      return false;
    }
    renderKeyStatus(data);
    if (typeof onSettingsChanged === "function") onSettingsChanged(data);
    fb.textContent = data.has_api_key ? `已保存并生效（${data.api_key_masked}）` : "已清空本地保存的 Key";
    fb.className = "settings-feedback ok";
    fb.classList.remove("hidden");
    $("apiKeyInput").value = "";
    showToast(data.has_api_key ? "API Key 已保存" : "已清空本地 Key");
    return true;
  }

  function renderTrafficLight(tl) {
    const fill = (id, items) => {
      const ul = $(id);
      ul.innerHTML = "";
      for (const txt of items || []) {
        const li = document.createElement("li");
        li.textContent = txt;
        ul.appendChild(li);
      }
    };
    fill("tlGreen", tl.green);
    fill("tlYellow", tl.yellow);
    fill("tlRed", tl.red);
  }

  function getMissingRequiredSlots() {
    if (state.mode !== "single" || !state.activeStarterId) return [];
    const recipe = state.starterPresets.find((p) => p.id === state.activeStarterId);
    if (!recipe || !Array.isArray(recipe.reference_slots)) return [];
    return recipe.reference_slots.filter(
      (slot) => slot.required && !state.refs[slot.position - 1],
    );
  }

  const customSelectRegistry = new Map();

  function closeAllCustomSelects(except = null) {
    for (const entry of customSelectRegistry.values()) {
      if (entry.root === except) continue;
      entry.root.classList.remove("is-open", "open-up");
      entry.trigger.setAttribute("aria-expanded", "false");
    }
  }

  function syncCustomSelect(selectEl) {
    const entry = customSelectRegistry.get(selectEl);
    if (!entry) return;
    const { root, trigger, valueEl, menu } = entry;
    root.classList.toggle("is-disabled", Boolean(selectEl.disabled));
    trigger.disabled = Boolean(selectEl.disabled);
    const options = Array.from(selectEl.options || []);
    const selectedOpt = options.find((opt) => opt.value === selectEl.value) || options[0] || null;
    valueEl.textContent = selectedOpt ? selectedOpt.textContent : "";
    menu.innerHTML = "";
    for (const opt of options) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "cselect-option";
      btn.setAttribute("role", "option");
      const isSelected = opt.value === selectEl.value;
      btn.setAttribute("aria-selected", String(isSelected));
      const labelSpan = document.createElement("span");
      labelSpan.textContent = opt.textContent;
      const checkSvg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
      checkSvg.setAttribute("viewBox", "0 0 24 24");
      checkSvg.setAttribute("aria-hidden", "true");
      checkSvg.setAttribute("class", "cselect-option-check");
      checkSvg.innerHTML = '<path d="M5 12.5 10 17l9-10"/>';
      btn.append(labelSpan, checkSvg);
      btn.addEventListener("click", (e) => {
        e.stopPropagation();
        if (selectEl.disabled) return;
        const changed = selectEl.value !== opt.value;
        selectEl.value = opt.value;
        syncCustomSelect(selectEl);
        closeAllCustomSelects();
        if (changed) selectEl.dispatchEvent(new Event("change", { bubbles: true }));
      });
      menu.appendChild(btn);
    }
  }

  function enhanceCustomSelect(selectEl) {
    if (!selectEl || customSelectRegistry.has(selectEl)) {
      syncCustomSelect(selectEl);
      return;
    }
    const root = document.createElement("div");
    root.className = "cselect";
    const trigger = document.createElement("button");
    trigger.type = "button";
    trigger.className = "cselect-trigger";
    trigger.setAttribute("aria-haspopup", "listbox");
    trigger.setAttribute("aria-expanded", "false");
    const valueEl = document.createElement("span");
    valueEl.className = "cselect-value";
    const chevron = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    chevron.setAttribute("viewBox", "0 0 24 24");
    chevron.setAttribute("aria-hidden", "true");
    chevron.setAttribute("class", "cselect-chevron");
    chevron.innerHTML = '<path d="m6 9 6 6 6-6"/>';
    trigger.append(valueEl, chevron);

    const menu = document.createElement("div");
    menu.className = "cselect-menu";
    menu.setAttribute("role", "listbox");

    selectEl.parentNode.insertBefore(root, selectEl);
    root.append(selectEl, trigger, menu);
    selectEl.classList.add("sr-only");
    selectEl.tabIndex = -1;
    selectEl.setAttribute("aria-hidden", "true");

    trigger.addEventListener("click", (e) => {
      e.stopPropagation();
      if (selectEl.disabled) return;
      const willOpen = !root.classList.contains("is-open");
      closeAllCustomSelects(root);
      if (willOpen) {
        const rect = trigger.getBoundingClientRect();
        const spaceBelow = window.innerHeight - rect.bottom;
        root.classList.toggle("open-up", spaceBelow < 180 && rect.top > 180);
        root.classList.add("is-open");
        trigger.setAttribute("aria-expanded", "true");
      } else {
        root.classList.remove("is-open", "open-up");
        trigger.setAttribute("aria-expanded", "false");
      }
    });

    selectEl.addEventListener("change", () => syncCustomSelect(selectEl));
    customSelectRegistry.set(selectEl, { root, trigger, valueEl, menu });
    syncCustomSelect(selectEl);
  }

  function initCustomSelects() {
    for (const sel of root.querySelectorAll("select.custom-select-source")) {
      enhanceCustomSelect(sel);
    }
    root.addEventListener("click", () => closeAllCustomSelects());
    root.addEventListener("keydown", (e) => {
      if (e.key === "Escape") closeAllCustomSelects();
    });
  }

  function refreshRefMissingAlert() {
    for (const el of root.querySelectorAll(".ref-slot.is-missing")) {
      el.classList.remove("is-missing");
    }
  }

  function showRefMissingAlert(missingSlots) {
    refreshRefMissingAlert();
    const names = missingSlots.map((slot) => "图" + slot.position + " " + slot.label).join("、");
    for (const slot of missingSlots) {
      const el = root.querySelector('.ref-slot[data-slot="' + (slot.position - 1) + '"]');
      if (el) el.classList.add("is-missing");
    }
    $("refList").scrollIntoView({ block: "nearest" });
    showToast("请先上传必填参考图（" + names + "）");
  }

  function isBuiltinSceneRef(ref) {
    return Boolean(ref && (ref.isBuiltinScene || ref.isLibraryScene || String(ref.path || "").startsWith("builtin_scene:")));
  }

  function isBuiltinOutfitRef(ref) {
    return Boolean(ref && (ref.isBuiltinOutfit || ref.isLibraryOutfit || String(ref.path || "").startsWith("builtin_outfit:")));
  }

  function builtinSceneRef(scene) {
    const isLocal = scene.source === "local" && Boolean(scene.path);
    const displayName = localizeSceneName(scene.name, scene.id);
    return {
      name: displayName + (isLocal ? "" : ".png"),
      path: isLocal ? scene.path : ("builtin_scene:" + scene.id),
      url: scene.preview_url,
      source: isLocal ? "local" : "builtin",
      sceneId: scene.id,
      sceneTag: scene.scene_tag || "",
      timeSlot: scene.time_slot || "day",
      purpose: scene.purpose || "daily",
      isBuiltinScene: !isLocal,
      isLibraryScene: isLocal,
    };
  }

  function builtinOutfitRef(outfit) {
    const isLocal = outfit.source === "local" && Boolean(outfit.path);
    return {
      name: outfit.name,
      path: isLocal ? outfit.path : ("builtin_outfit:" + outfit.id),
      url: outfit.preview_url,
      source: isLocal ? "local" : "builtin",
      outfitId: outfit.id,
      outfitDescription: outfit.name,
      isBuiltinOutfit: !isLocal,
      isLibraryOutfit: isLocal,
    };
  }

  function libraryCharacterRef(item) {
    return {
      name: item.name,
      path: item.path,
      url: item.preview_url,
      isLibraryCharacter: true,
    };
  }

  function isRoomSceneTag(tag) {
    const t = String(tag || "").trim();
    return Boolean(t) && !NON_ROOM_SCENE_TAGS.has(t);
  }

  function resolveSceneTimeSlot(scene) {
    const raw = String(scene?.timeSlot || scene?.time_slot || scene?.category || "").trim();
    if (raw === "day" || raw === "evening" || raw === "late_night") return raw;
    return "";
  }

  function currentSceneTimeSlot() {
    return resolveSceneTimeSlot(state.refs[1]) ||
      resolveSceneTimeSlot(state.selectedSceneMeta) ||
      resolveSceneTimeSlot(state.stageHandoff) ||
      "day";
  }

  function applyLightingSnippet(timeSlot, { forceAppend = false, persist = true } = {}) {
    const targetSlot = ["day", "evening", "late_night"].includes(timeSlot) ? timeSlot : "";
    if (!targetSlot) return;
    const input = $("promptInput");
    if (!input) return;
    const targetSnippet = LIGHTING_SNIPPETS[targetSlot];
    const allSnippets = [...Object.values(LIGHTING_SNIPPETS), ...LEGACY_LIGHTING_SNIPPETS];
    let text = input.value || "";
    if (targetSlot !== "day" && text.includes("午后光影布局")) {
      text = text.replace(/午后光影布局/g, "自然光影布局");
    }
    let replaced = false;
    for (const snippet of allSnippets) {
      if (text.includes(snippet)) {
        text = text.split(snippet).join(targetSnippet);
        replaced = true;
      }
    }
    if (!replaced && forceAppend) {
      text = text.trim() ? `${text.trim()}\n${targetSnippet}` : targetSnippet;
    }
    // Deduplicate if multiple lines became identical targetSnippet.
    const lines = text.split("\n");
    const deduped = [];
    let seenTarget = false;
    for (const line of lines) {
      if (line.trim() === targetSnippet) {
        if (seenTarget) continue;
        seenTarget = true;
      }
      deduped.push(line);
    }
    const nextText = deduped.join("\n");
    if (nextText !== input.value) {
      input.value = nextText;
      updatePromptCounts();
      if (persist && state.activeStarterId) {
        state.promptDrafts[state.activeStarterId] = nextText;
        saveUiState();
      }
    }
  }

  function clearOutfitText(save = true) {
    const input = $("outfitTextInput");
    if (input) input.value = "";
    state.outfitTextEdited = false;
    if (state.recipeParams?.fullbody_transparent) {
      state.recipeParams.fullbody_transparent.outfitText = "";
    }
    if (save) saveUiState();
  }

  function captureConfirmedOutfit(fallbackName = "") {
    const refName = isOutfitStage() ? (state.refs[1]?.name || "") : "";
    const refPath = isOutfitStage() ? (state.refs[1]?.path || "") : "";
    const description = isOutfitStage() ? ($("outfitTextInput")?.value.trim() || "") : "";
    const name = refName || fallbackName || state.confirmedOutfit?.name || "";
    if (name || description || refPath) {
      state.confirmedOutfit = {
        name,
        description,
        refPath: refPath || state.confirmedOutfit?.refPath || "",
      };
    }
    return state.confirmedOutfit;
  }

  function syncSisterShotModeUI() {
    const bar = $("sisterShotModeBar");
    const chk = $("sisterReangleCheck");
    const hint = $("sisterShotModeHint");
    const sel = $("shotModeSelect");
    if (!bar || !chk || !sel) return;
    const show = state.mode === "single" && (state.activeStarterId === "life_photo" || state.activeStarterId === "life_photo_pro");
    bar.classList.toggle("hidden", !show);
    const isFixedPlate = sel.value === "fixed_plate";
    chk.checked = isFixedPlate;
    if (hint) {
      hint.textContent = isFixedPlate
        ? "已锁定原空镜机位（第三人称远景 fixed_plate）"
        : "默认第一人称同房间视角（same_room_reangle）";
    }
  }

  function allSceneOptions() {
    const locals = (state.library?.scenes || [])
      .filter((s) => s.category !== "whitebox")
      .map((s) => ({ ...s, name: localizeSceneName(s.name, s.id), source: "local" }));
    if (locals.length) return locals;
    return (state.builtinScenes || []).map((s) => ({
      ...s,
      name: localizeSceneName(s.name, s.id),
      category: s.category || s.time_slot || "builtin",
      source: "builtin",
    }));
  }

  function preferredDefaultScene() {
    const locals = (state.library?.scenes || []).filter((s) => s.category !== "whitebox");
    const dayPlate = locals.find((s) => s.category === "day");
    if (dayPlate) return dayPlate;
    if (locals.length) return locals[0];
    return state.builtinScenes[0] || null;
  }

  function allOutfitOptions() {
    const locals = (state.library?.outfits || []).map((o) => ({ ...o, source: "local" }));
    return locals.length ? locals : (state.builtinOutfits || []).map((o) => ({ ...o, source: "builtin" }));
  }

  function isSceneStage(recipeId = state.activeStarterId) {
    return state.mode === "single" && (recipeId === "life_photo" || recipeId === "life_photo_pro");
  }

  function isOutfitStage(recipeId = state.activeStarterId) {
    return state.mode === "single" && recipeId === "fullbody_transparent";
  }

  function renderCharacterLibrary() {
    const box = $("characterLibraryBox");
    const list = $("characterLibraryList");
    const filterBar = $("characterFilterBar");
    const chars = state.library?.characters || [];
    const outfits = state.library?.outfits || [];
    const hasAny = chars.length > 0 || outfits.length > 0;
    const show = state.mode === "single" && hasAny && state.openLibraryDrawer === "character";
    box.classList.toggle("hidden", !show);
    if (!show) {
      list.replaceChildren();
      filterBar.replaceChildren();
      return;
    }
    const tabs = [];
    if (chars.length) tabs.push(["characters", `角色锚图 (${chars.length})`]);
    if (outfits.length) tabs.push(["outfits", `穿搭全身图 (${outfits.length})`]);
    if (!tabs.some(([id]) => id === state.characterFilter) && tabs.length) {
      state.characterFilter = tabs[0][0];
    }
    filterBar.replaceChildren(...tabs.map(([id, label]) => {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "library-filter-btn" + (state.characterFilter === id ? " active" : "");
      btn.textContent = label;
      btn.addEventListener("click", () => {
        state.characterFilter = id;
        renderCharacterLibrary();
      });
      return btn;
    }));
    const items = state.characterFilter === "outfits" ? outfits : chars;
    const currentPath = state.refs[0]?.path || "";
    list.replaceChildren(...items.map((item) => {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "scene-chip outfit-chip" + (currentPath === item.path ? " active" : "");
      btn.setAttribute("aria-pressed", String(currentPath === item.path));
      const img = document.createElement("img");
      img.src = media(item.preview_url);
      img.alt = item.name;
      img.loading = "lazy";
      const label = document.createElement("span");
      label.textContent = item.name;
      btn.title = item.name;
      btn.append(img, label);
      btn.addEventListener("click", () => {
        state.refs[0] = libraryCharacterRef(item);
        state.openLibraryDrawer = null;
        renderRefs();
        showToast(`已将「${item.name}」设为图 1`);
      });
      return btn;
    }));
  }

  function renderBuiltinScenes() {
    const box = $("builtinScenesBox");
    const list = $("builtinScenesList");
    const filterBar = $("sceneFilterBar");
    const show = isSceneStage() && state.openLibraryDrawer === "scene";
    box.classList.toggle("hidden", !show);
    if (!show) {
      list.replaceChildren();
      filterBar.replaceChildren();
      return;
    }
    const all = allSceneOptions();
    const counts = {
      all: all.length,
      day: all.filter((s) => s.category === "day").length,
      evening: all.filter((s) => s.category === "evening").length,
      late_night: all.filter((s) => s.category === "late_night").length,
      try_on: all.filter((s) => s.category === "try_on").length,
    };
    const filterDefs = [
      ["all", `全部 (${counts.all})`],
      ...(counts.day ? [["day", `日间空镜 (${counts.day})`]] : []),
      ...(counts.evening ? [["evening", `傍晚空镜 (${counts.evening})`]] : []),
      ...(counts.late_night ? [["late_night", `深夜空镜 (${counts.late_night})`]] : []),
      ...(counts.try_on ? [["try_on", `试衣镜 (${counts.try_on})`]] : []),
    ];
    if (!filterDefs.some(([id]) => id === state.sceneFilter)) state.sceneFilter = "all";
    filterBar.replaceChildren(...(filterDefs.length > 1 ? filterDefs : []).map(([id, label]) => {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "library-filter-btn" + (state.sceneFilter === id ? " active" : "");
      btn.textContent = label;
      btn.addEventListener("click", () => {
        state.sceneFilter = id;
        renderBuiltinScenes();
      });
      return btn;
    }));
    const visible = all.filter((scene) => state.sceneFilter === "all" || scene.category === state.sceneFilter);
    const currentPath = state.refs[1]?.path || "";
    list.replaceChildren(...visible.map((scene) => {
      const refPath = scene.source === "local" ? scene.path : ("builtin_scene:" + scene.id);
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "scene-chip" + (currentPath === refPath ? " active" : "");
      btn.dataset.sceneId = scene.id;
      btn.setAttribute("aria-pressed", String(currentPath === refPath));
      btn.title = scene.name;
      const img = document.createElement("img");
      img.src = media(scene.preview_url);
      img.alt = scene.name;
      img.loading = "lazy";
      const label = document.createElement("span");
      label.textContent = scene.name;
      btn.append(img, label);
      btn.addEventListener("click", () => {
        state.refs[1] = builtinSceneRef(scene);
        state.selectedSceneMeta = scene;
        if (isRoomSceneTag(scene.scene_tag)) $("sceneTagInput").value = scene.scene_tag;
        const slot = resolveSceneTimeSlot(scene);
        if (slot) applyLightingSnippet(slot, { forceAppend: true });
        state.openLibraryDrawer = null;
        captureCurrentRecipeDraft();
        renderPromptChips();
        renderRefs();
        if (slot === "late_night") {
          showToast("已选深夜空镜，已自动同步「深夜暖灯」光照；也可点下方快捷键微调");
        } else if (scene.category === "try_on") {
          showToast("已选试衣镜空镜，建议点下方「+ 对镜试穿新姿势」");
        }
      });
      return btn;
    }));
  }

  function renderBuiltinOutfits() {
    const box = $("builtinOutfitsBox");
    const list = $("builtinOutfitsList");
    const show = isOutfitStage() && state.openLibraryDrawer === "outfit";
    box.classList.toggle("hidden", !show);
    $("outfitTextField").classList.toggle("hidden", !isOutfitStage());
    if (!show) {
      list.replaceChildren();
      return;
    }
    const currentPath = state.refs[1]?.path || "";
    const outfits = allOutfitOptions();
    list.replaceChildren(...outfits.map((outfit) => {
      const refPath = outfit.source === "local" ? outfit.path : ("builtin_outfit:" + outfit.id);
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "scene-chip outfit-chip" + (currentPath === refPath ? " active" : "");
      btn.dataset.outfitId = outfit.id;
      btn.setAttribute("aria-pressed", String(currentPath === refPath));
      btn.title = outfit.name;
      const img = document.createElement("img");
      img.src = media(outfit.preview_url);
      img.alt = outfit.name;
      img.loading = "lazy";
      const label = document.createElement("span");
      label.textContent = outfit.name;
      btn.append(img, label);
      btn.addEventListener("click", () => {
        state.refs[1] = builtinOutfitRef(outfit);
        clearOutfitText();
        state.openLibraryDrawer = null;
        renderRefs();
      });
      return btn;
    }));
  }

  function usesPairedSlots() {
    return isSceneStage() || isOutfitStage();
  }

  function renderRefSlot(index, label, required = false) {
    const ref = state.refs[index];
    const slot = document.createElement("div");
    slot.className = "ref-slot" + (ref ? " ref-item" : "");
    slot.dataset.slot = index;
    const title = document.createElement("div");
    title.className = "slot-label";
    if (usesPairedSlots() || index) {
      const number = document.createElement("span");
      number.textContent = "图 " + (index + 1) + " ";
      title.append(number);
    }
    const shortLabels = {
      fullbody_transparent: ["正脸锚图", "参考穿搭（可选）"],
      life_photo: ["透明立绘", "固定空镜"],
      life_photo_pro: ["角色参考", "场景空镜", "全身穿搭（可选）"],
    };
    const shortLabel = usesPairedSlots() && shortLabels[state.activeStarterId]?.[index];
    title.append(shortLabel || label);
    title.title = label;
    if (required && !ref) {
      const marker = document.createElement("span");
      marker.className = "required";
      marker.textContent = " *";
      marker.title = "必填";
      title.append(marker);
    }
    const pick = document.createElement("button");
    pick.type = "button";
    pick.className = "slot-pick" + (ref ? " filled" : "");
    pick.dataset.act = "pick";
    pick.setAttribute("aria-label", (ref ? "替换" : "上传") + title.textContent);
    pick.title = label;
    if (ref) {
      const image = document.createElement("img");
      image.addEventListener("load", () => {
        image.classList.toggle("landscape", image.naturalWidth > image.naturalHeight);
      });
      image.src = media(ref.url);
      image.alt = ref.name;
      pick.title = ref.name;
      pick.append(image);
    } else {
      pick.innerHTML = `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 18a5 5 0 0 1-.5-10 7 7 0 0 1 13.2 1.6 4.3 4.3 0 0 1-.2 8.4M12 21V11m-4 4 4-4 4 4"/></svg>
        <span><b>点击上传</b>或拖拽图片</span>
        <small>支持 Ctrl + V 粘贴</small>`;
    }
    slot.append(pick, title);
    if (state.mode === "single") {
      const charCount = (state.library?.characters?.length || 0) + (state.library?.outfits?.length || 0);
      if (index === 0 && charCount > 0) {
        const libBtn = document.createElement("button");
        libBtn.type = "button";
        libBtn.className = "slot-lib-btn" + (state.openLibraryDrawer === "character" ? " active" : "");
        libBtn.dataset.act = "toggle-lib";
        libBtn.dataset.drawer = "character";
        libBtn.setAttribute("aria-expanded", String(state.openLibraryDrawer === "character"));
        libBtn.innerHTML = `<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="8" r="3.5"/><path d="M5 20a7 7 0 0 1 14 0"/></svg><span>从角色库选</span>`;
        slot.append(libBtn);
      } else if (index === 1 && isSceneStage() && allSceneOptions().length > 0) {
        const count = allSceneOptions().length;
        const libBtn = document.createElement("button");
        libBtn.type = "button";
        libBtn.className = "slot-lib-btn" + (state.openLibraryDrawer === "scene" ? " active" : "");
        libBtn.dataset.act = "toggle-lib";
        libBtn.dataset.drawer = "scene";
        libBtn.setAttribute("aria-expanded", String(state.openLibraryDrawer === "scene"));
        libBtn.innerHTML = `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M5 3h14q2 0 2 2v14q0 2-2 2H5q-2 0-2-2V5q0-2 2-2ZM3 17l5-4 3 2 5-6 5 6"/></svg><span>从空镜库选 (${count})</span>`;
        slot.append(libBtn);
      } else if (index === 1 && isOutfitStage() && allOutfitOptions().length > 0) {
        const count = allOutfitOptions().length;
        const libBtn = document.createElement("button");
        libBtn.type = "button";
        libBtn.className = "slot-lib-btn" + (state.openLibraryDrawer === "outfit" ? " active" : "");
        libBtn.dataset.act = "toggle-lib";
        libBtn.dataset.drawer = "outfit";
        libBtn.setAttribute("aria-expanded", String(state.openLibraryDrawer === "outfit"));
        libBtn.innerHTML = `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M8 4l4 3 4-3 4 3-2 4-2-1v10H8V10l-2 1-2-4 4-3z"/></svg><span>从穿搭库选 (${count})</span>`;
        slot.append(libBtn);
      }
    }
    if (ref) {
      const remove = document.createElement("button");
      remove.type = "button";
      remove.className = "slot-remove";
      remove.dataset.act = "del";
      remove.setAttribute("aria-label", "移除图" + (index + 1));
      remove.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M5 5l14 14M5 19 19 5"/></svg>';
      slot.append(remove);
      if (index > 0 && !usesPairedSlots()) {
        const up = document.createElement("button");
        up.type = "button";
        up.dataset.act = "up";
        up.className = "text-btn";
        up.textContent = "向前移";
        slot.append(up);
      }
    }
    return slot;
  }

  function renderRefs() {
    const list = $("refList");
    const paired = usesPairedSlots();
    const recipe = state.starterPresets.find((item) => item.id === state.activeStarterId);
    list.replaceChildren();
    if (paired) {
      const pair = document.createElement("div");
      pair.className = "slot-pair";
      const swap = document.createElement("button");
      swap.type = "button";
      swap.className = "slot-swap";
      swap.dataset.act = "swap";
      swap.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M3 8h17l-4-4M21 16H4l4 4"/></svg>';
      swap.title = "互换图1与图2";
      swap.setAttribute("aria-label", swap.title);
      swap.disabled = !state.refs[0] || !state.refs[1];
      pair.append(
        renderRefSlot(0, recipe?.reference_slots?.[0]?.label || "角色立绘", recipe?.reference_slots?.[0]?.required ?? true),
        swap,
        renderRefSlot(1, recipe?.reference_slots?.[1]?.label || "2D 空镜", recipe?.reference_slots?.[1]?.required ?? true),
      );
      list.append(pair);
    } else {
      const required = state.mode === "single" ? recipe?.reference_slots?.[0] : null;
      list.append(renderRefSlot(0, required?.label || "参考图", required?.required));
    }
    const firstExtra = paired ? 2 : 1;
    const extras = document.createElement("div");
    extras.className = "extra-slots";
    const declaredSlotCount = state.mode === "single" && recipe?.reference_slots ? recipe.reference_slots.length : 0;
    const extraEnd = Math.max(state.refs.length, declaredSlotCount);
    for (let index = firstExtra; index < extraEnd; index++) {
      const declared = state.mode === "single" ? recipe?.reference_slots?.[index] : null;
      if (state.refs[index] || declared) {
        extras.append(renderRefSlot(index, declared?.label || "参考图", Boolean(declared?.required)));
      }
    }
    // The starter cards use only their documented inputs. Advanced/batch layouts
    // still offer an explicit way to append and reorder additional references.
    if (!recipe || state.mode === "batch") {
      if (state.refs.length > 0) extras.append(renderRefSlot(state.refs.length, "添加参考图"));
    }
    if (extras.childElementCount) list.append(extras);
    renderCharacterLibrary();
    renderBuiltinScenes();
    renderBuiltinOutfits();
    refreshRefMissingAlert();
    updateEstimate();
  }

  async function uploadFiles(fileList, slot = null) {
    if (!fileList || !fileList.length) return;
    const starter = state.mode === "single" && state.activeStarterId;
    const paired = usesPairedSlots();
    const activeRecipe = starter ? state.starterPresets.find((p) => p.id === state.activeStarterId) : null;
    const maxStarterSlots = activeRecipe?.reference_slots?.length || (paired ? 2 : 1);
    if (starter && fileList.length > maxStarterSlots) {
      showToast(maxStarterSlots === 1 ? "当前配方只需上传一张角色图" : `当前配方最多使用 ${maxStarterSlots} 张参考图`);
      return;
    }
    const revision = state.refRevision;
    const fd = new FormData();
    fd.append("work_dir", $("workDirInput").value.trim());
    for (const f of fileList) fd.append("files", f);
    const resp = await fetch("/api/studio/refs/upload", { method: "POST", body: fd });
    const data = await resp.json();
    if (!resp.ok || !data.ok) {
      showToast(data.detail || "上传参考图失败");
      return;
    }
    if (revision !== state.refRevision) return;
    // A pair of files replaces both inputs, including the preselected scene.
    // Paste into an empty slot first; never append an invisible third input.
    if (starter && data.files.length === 2) {
      state.refs = data.files;
      if (isOutfitStage()) clearOutfitText();
    } else if (starter) {
      const target = slot ?? (paired && state.refs[0] ? 1 : 0);
      state.refs[target] = data.files[0];
      if (isOutfitStage() && target === 1) clearOutfitText();
    } else {
      for (const [index, file] of data.files.entries()) {
        if (index === 0 && slot !== null) state.refs[slot] = file;
        else state.refs.push(file);
      }
    }
    renderRefs();
    showToast(`已添加 ${data.files.length} 张参考图`);
  }

  function pasteReferences(event) {
    const clipboard = event.clipboardData;
    const files = Array.from(clipboard?.items || [])
      .filter((item) => item.kind === "file" && item.type.startsWith("image/"))
      .map((item) => item.getAsFile())
      .filter(Boolean);
    if (!files.length) return;
    if (!$("tab-studio").classList.contains("active") ||
        $("settingsModal").open || $("lightbox").open || $("promptDialog").open ||
        !$("rerunModal").classList.contains("hidden") || !$("publishModal").classList.contains("hidden") ||
        $("paymentDialog").open) return;
    const editing = event.target.closest?.("input, textarea, [contenteditable]");
    const hasText = Array.from(clipboard.types || []).includes("text/plain");
    if (!editing || !hasText) event.preventDefault();
    uploadFiles(files).catch(() => showToast("粘贴上传失败，请检查本地 Studio 服务"));
  }

  function renderStarterRecipes() {
    const bar = $("starterRecipeBar");
    bar.innerHTML = "";
    let stepIndex = 0;
    for (const recipe of state.starterPresets) {
      stepIndex += 1;
      const stepNum = String(stepIndex).padStart(2, "0");
      const meta = STARTER_META[recipe.id] || { title: recipe.name, sub: recipe.size };
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "recipe-card";
      btn.dataset.recipe = recipe.id;
      btn.setAttribute("role", "radio");
      btn.setAttribute("aria-checked", "false");
      const priceStr = formatPrice(recipe, "unit_price");
      const etaStr = recipe.eta_min_sec && recipe.eta_max_sec
        ? `${recipe.eta_min_sec}–${recipe.eta_max_sec} 秒`
        : (recipe.eta_text || "");
      btn.title = [modelLabel(recipe.model), meta.sub, recipe.size].filter(Boolean).join(" · ");
      btn.innerHTML = `
        <span class="recipe-icon" data-kind="${escapeHtml(recipe.id)}" aria-hidden="true">${recipeIcon(recipe.id)}</span>
        <span class="recipe-title"><em class="recipe-step">${stepNum}</em>${escapeHtml(meta.title)}</span>
        <span class="recipe-flag" aria-hidden="true"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 12l5 5L20 6"/></svg></span>
        <span class="recipe-meta">${priceStr} <i></i> ${escapeHtml(etaStr)}</span>
      `;
      btn.addEventListener("click", () => {
        if (state.activeStarterId !== recipe.id) applyStarterRecipe(recipe.id, { scrollToRefs: true });
      });
      bar.appendChild(btn);
    }
  }

  function modelLabel(modelId) {
    return state.models.get(modelId)?.label || modelId;
  }

  function formatPrice(quote, field = "total") {
    const cny = quote[`${field}_cny`];
    const usd = quote[`${field}_usd`] ?? 0;
    if (![cny, usd].every(value => Number.isFinite(value) && value >= 0)) return "";
    const amounts = [];
    if (cny || (!usd && quote.currency !== "USD")) {
      amounts.push("¥" + cny.toFixed(Number(cny.toFixed(2)) === cny ? 2 : 4));
    }
    if (usd || quote.currency === "USD") amounts.push("USD " + usd.toFixed(4));
    return amounts.join(" + ");
  }

  function alignReferenceSlots() {
    state.refRevision++;
    const recipe = state.starterPresets.find((p) => p.id === state.activeStarterId);
    if (!recipe || state.mode !== "single") return;
    // Preserve slot indices even when only the second reference is filled.
    state.refs = state.refs.slice(0, recipe.reference_slots.length).map((ref) => {
      if (isBuiltinSceneRef(ref) && !isSceneStage()) return undefined;
      if (isBuiltinOutfitRef(ref) && !isOutfitStage()) return undefined;
      return ref;
    });
    if (isSceneStage() && !state.refs[1]) {
      const defScene = preferredDefaultScene();
      if (defScene) {
        state.refs[1] = builtinSceneRef(defScene);
        state.selectedSceneMeta = defScene;
        if (defScene.scene_tag) $("sceneTagInput").value = defScene.scene_tag;
      }
    }
  }

  function captureCurrentRecipeDraft({ modelCustomized = false } = {}) {
    const id = state.activeStarterId;
    if (!id) return;
    const prev = state.recipeParams[id] || {};
    state.promptDrafts[id] = $("promptInput").value;
    state.recipeParams[id] = {
      model: $("modelSelect").value,
      modelCustomized: Boolean(prev.modelCustomized || modelCustomized),
      size: $("sizeInput").value,
      transparent: $("transparentCheck").checked,
      shotMode: $("shotModeSelect").value,
      sceneTag: $("sceneTagInput").value,
      styleAnchor: $("styleAnchorCheck").checked,
      outfitText: $("outfitTextInput").value,
    };
  }

  function updateModelUsageHint() {
    const hint = $("modelUsageHint");
    if (!hint) return;
    const selected = $("modelSelect")?.value || "";
    if (selected && selected !== MODEL_FLAGSHIP_ID) {
      hint.textContent = `当前使用自定义模型（${selected}）；预估费用按 Seedream 5.5 阶梯价安全估算，自定义模型实际费用以服务商账单为准。`;
    } else {
      hint.textContent = "四阶段统一使用 Seedream 5.5 旗舰；进阶用户可在相册中心「系统设置 → 高级选项」填写自定义模型 ID。";
    }
  }

  function scrollToReferenceSection() {
    const target = $("refControlBlock") || $("refList")?.closest?.(".control-block") || $("refList");
    if (!target) return;
    const scroller = root.querySelector?.(".control-scroll");
    if (scroller && typeof scroller.scrollTo === "function") {
      let top = null;
      if (typeof scroller.getBoundingClientRect === "function" && typeof target.getBoundingClientRect === "function") {
        const scrollerRect = scroller.getBoundingClientRect();
        const targetRect = target.getBoundingClientRect();
        if (Number.isFinite(scrollerRect?.top) && Number.isFinite(targetRect?.top)) {
          top = Math.max(0, (Number(scroller.scrollTop) || 0) + (targetRect.top - scrollerRect.top) - 12);
        }
      }
      if (top === null && Number.isFinite(target.offsetTop)) {
        top = Math.max(0, target.offsetTop - 8);
      }
      if (top !== null) {
        scroller.scrollTo({ top, behavior: "smooth" });
        return;
      }
    }
    if (typeof target.scrollIntoView === "function") {
      target.scrollIntoView({ behavior: "smooth", block: "start" });
    }
  }

  function applyStarterRecipe(recipeId, { skipSaveCurrent = false, resetToDefault = false, handoff = null, scrollToRefs = false } = {}) {
    const recipe = state.starterPresets.find((p) => p.id === recipeId);
    if (!recipe) return;
    if (!skipSaveCurrent && state.activeStarterId && state.activeStarterId !== recipeId) {
      captureCurrentRecipeDraft();
    }
    state.activeStarterId = recipeId;
    if (handoff) {
      state.stageHandoff = { ...handoff };
      if (handoff.confirmedOutfit) {
        state.confirmedOutfit = { ...handoff.confirmedOutfit };
      }
    }
    alignReferenceSlots();
    if (recipeId === "fullbody_transparent" && !state.refs[1] && allOutfitOptions().length > 0) {
      state.openLibraryDrawer = "outfit";
    } else if ((recipeId === "life_photo" || recipeId === "life_photo_pro") && !state.refs[1] && allSceneOptions().length > 0) {
      state.openLibraryDrawer = "scene";
    } else {
      state.openLibraryDrawer = null;
    }
    for (const card of root.querySelectorAll(".recipe-card")) {
      const active = card.dataset.recipe === recipeId;
      card.classList.toggle("active", active);
      card.setAttribute("aria-checked", String(active));
    }
    for (const chip of root.querySelectorAll(".preset-chip")) {
      chip.classList.toggle("active", chip.dataset.preset === recipe.stage_id);
    }
    const savedParams = !resetToDefault ? state.recipeParams[recipeId] : null;
    const savedModel = savedParams?.model && !isDeprecatedFlashModel(savedParams.model) ? savedParams.model : "";
    $("modelSelect").value = (savedModel && state.models.has(savedModel)) ? savedModel : recipe.model;
    $("sizeInput").value = savedParams?.size ?? recipe.size;
    $("transparentCheck").checked = savedParams ? Boolean(savedParams.transparent) : Boolean(recipe.transparent);
    $("shotModeSelect").value = savedParams?.shotMode || recipe.shot_mode || "standard";
    const handoffSceneTag = isRoomSceneTag(handoff?.sceneTag) ? handoff.sceneTag : "";
    const activeSceneTag = isSceneStage(recipeId) && isBuiltinSceneRef(state.refs[1])
      ? (isRoomSceneTag(state.refs[1]?.sceneTag) ? state.refs[1].sceneTag : (isRoomSceneTag(state.selectedSceneMeta?.scene_tag) ? state.selectedSceneMeta.scene_tag : ""))
      : "";
    const savedSceneTag = isSceneStage(recipeId)
      ? (isRoomSceneTag(savedParams?.sceneTag) ? savedParams.sceneTag : "")
      : (savedParams?.sceneTag || "");
    const resolvedSceneTag = isSceneStage(recipeId)
      ? (handoffSceneTag || activeSceneTag || savedSceneTag || recipe.scene_tag || "default")
      : (savedSceneTag || recipe.scene_tag || "default");
    $("sceneTagInput").value = resolvedSceneTag;
    if (isSceneStage(recipeId)) {
      const handoffTimeSlot = resolveSceneTimeSlot(handoff);
      const refTimeSlot = resolveSceneTimeSlot(state.refs[1]);
      const inheritedTimeSlot = handoffTimeSlot || refTimeSlot || resolveSceneTimeSlot(state.selectedSceneMeta);
      if (inheritedTimeSlot || isRoomSceneTag(resolvedSceneTag)) {
        state.selectedSceneMeta = {
          ...(state.selectedSceneMeta || {}),
          ...(isRoomSceneTag(resolvedSceneTag) ? { scene_tag: resolvedSceneTag } : {}),
          ...(inheritedTimeSlot ? { time_slot: inheritedTimeSlot } : {}),
        };
      }
    }
    if (recipeId === "fullbody_transparent") {
      if (savedParams && typeof savedParams.outfitText === "string" && savedParams.outfitText.length > 0) {
        $("outfitTextInput").value = savedParams.outfitText;
        state.outfitTextEdited = true;
      } else {
        $("outfitTextInput").value = "";
        state.outfitTextEdited = false;
      }
    } else if (resetToDefault) {
      $("outfitTextInput").value = "";
      state.outfitTextEdited = false;
    }
    syncCustomSelect($("modelSelect"));
    syncCustomSelect($("shotModeSelect"));
    syncSisterShotModeUI();
    updateModelUsageHint();
    $("styleAnchorCheck").checked = savedParams && typeof savedParams.styleAnchor === "boolean"
      ? savedParams.styleAnchor
      : Boolean(recipe.use_builtin_style_anchor);
    const hasDraft = !resetToDefault && Object.prototype.hasOwnProperty.call(state.promptDrafts, recipeId);
    if (hasDraft) {
      $("promptInput").value = state.promptDrafts[recipeId];
      $("promptInput").scrollTop = 0;
      syncStyleAnchor(false);
    } else {
      syncStyleAnchor(true);
    }
    if (isSceneStage(recipeId)) {
      const slot = resolveSceneTimeSlot(handoff) || resolveSceneTimeSlot(state.refs[1]) || resolveSceneTimeSlot(state.selectedSceneMeta);
      if (slot && (handoff || !hasDraft)) {
        applyLightingSnippet(slot, { forceAppend: true, persist: false });
      }
    }
    const promptMeta = STARTER_META[recipeId];
    if ($("promptInput") && promptMeta?.placeholder) {
      $("promptInput").placeholder = promptMeta.placeholder;
    }
    renderPromptChips();
    renderRefShowcase();
    refreshShotId();
    renderRefs();
    if (scrollToRefs) scrollToReferenceSection();
    saveUiState();
  }

  function applyPreset(presetId) {
    const starter = state.starterPresets.find((p) => p.stage_id === presetId);
    if (starter) {
      applyStarterRecipe(starter.id);
      return;
    }
    const preset = (state.bootstrap?.presets || []).find((p) => p.id === presetId);
    if (!preset) return;
    state.activeStarterId = null;
    state.refs = state.refs.filter((ref) => ref && !isBuiltinSceneRef(ref));
    for (const card of root.querySelectorAll(".recipe-card")) {
      card.classList.remove("active");
      card.setAttribute("aria-checked", "false");
    }
    for (const chip of root.querySelectorAll(".preset-chip")) {
      chip.classList.toggle("active", chip.dataset.preset === presetId);
    }
    $("presetDesc").textContent = preset.description || "";
    $("modelSelect").value = preset.model;
    $("sizeInput").value = preset.size;
    $("transparentCheck").checked = Boolean(preset.transparent);
    $("shotModeSelect").value = preset.shot_mode || "standard";
    $("sceneTagInput").value = preset.scene_tag || "default";
    syncCustomSelect($("modelSelect"));
    syncCustomSelect($("shotModeSelect"));
    syncSisterShotModeUI();
    updateModelUsageHint();
    $("promptInput").value = preset.prompt_template || "";
    syncStyleAnchor();
    refreshShotId();
    renderRefs();
  }

  function syncStyleAnchor(resetPrompt = false) {
    const recipe = state.starterPresets.find((p) => p.id === state.activeStarterId);
    const available = state.mode === "single" && Boolean(recipe?.use_builtin_style_anchor);
    $("styleAnchorField").classList.toggle("hidden", !available);
    if (!recipe) {
      updatePromptCounts();
      return;
    }
    const useStyle = available && $("styleAnchorCheck").checked;
    const prompt = $("promptInput");
    const plain = recipe.prompt_without_style_anchor;
    if (resetPrompt || prompt.value === plain || prompt.value === recipe.prompt_template) {
      prompt.value = (useStyle ? recipe.prompt_template : plain) || "";
      prompt.scrollTop = 0;
    } else if (!useStyle && plain && recipe.prompt_template.startsWith(plain)) {
      const styleNote = recipe.prompt_template.slice(plain.length);
      if (styleNote) prompt.value = prompt.value.replace(styleNote, "").trimEnd();
    }
    updatePromptCounts();
  }

  function updatePromptCounts() {
    $("promptCount").textContent = Array.from($("promptInput").value).length + " 字";
    if ($("promptDialog").open) {
      $("expandedCount").textContent = Array.from($("expandedPrompt").value).length + " 字";
    }
  }

  function refreshShotId() {
    $("shotIdInput").value = state.nextShotId;
  }

  function syncTransparentModel(modelId, checkboxId) {
    const checkbox = $(checkboxId);
    checkbox.disabled = !state.models.get($(modelId).value)?.supports_transparent;
    if (checkbox.disabled) checkbox.checked = false;
  }

  function isJobInFlight() {
    return Boolean(state.isSubmitting || state.pollTimer !== null);
  }

  function isReferenceStageItem(item) {
    if (!item) return false;
    const recipe = inferItemRecipe(item);
    return recipe === "face_anchor" || recipe === "fullbody_transparent" || item.transparent === true;
  }

  function saveAlbumButtonMeta(item) {
    if (isReferenceStageItem(item)) {
      return {
        label: "保存为角色参考图",
        title: "保存为角色参考图，用于后续生图参考，不参与聊天日常发图",
      };
    }
    return {
      label: "保存到角色相册",
      title: "保存到角色相册作为生活照",
    };
  }

  function syncStageActionButtons() {
    const item = selectedItem();
    const hasItemUrl = Boolean(item?.url);
    const locked = isJobInFlight();
    if ($("stageSaveAlbum")) {
      const meta = saveAlbumButtonMeta(item);
      $("stageSaveAlbum").textContent = meta.label;
      $("stageSaveAlbum").title = meta.title;
      $("stageSaveAlbum").disabled = !hasItemUrl || locked || state.saveAlbumPending;
    }
    if ($("stagePromoteBtn")) {
      $("stagePromoteBtn").disabled = !hasItemUrl || state.promotePending || locked;
    }
  }

  function updateSubmitProtectionUI() {
    const btn = $("runJobBtn");
    const label = btn.querySelector("span");
    const model = state.models.get($("modelSelect").value);
    const isLongWait = $("transparentCheck").checked
      ? (model?.long_wait_transparent ?? model?.supports_transparent) : model?.long_wait;
    $("longWaitNotice").classList.toggle("hidden", !isLongWait);


    const jobRunning = state.pollTimer !== null;
    const inCooldown = Date.now() < state.cooldownUntil;
    if (state.isSubmitting) {
      btn.disabled = true;
      label.textContent = "提交中…";
    } else if (jobRunning) {
      btn.disabled = true;
      label.textContent = "生成中…";
    } else if (inCooldown) {
      btn.disabled = true;
      label.textContent = "请稍候…";
    } else if (!state.estimateOk) {
      btn.disabled = true;
      label.textContent = "开始生成";
    } else {
      btn.disabled = false;
      label.textContent = "开始生成";
    }
    syncStageActionButtons();
  }

  async function updateEstimate() {
    syncTransparentModel("modelSelect", "transparentCheck");
    const model = modelLabel($("modelSelect").value);
    const size = ($("sizeInput").value.trim() || "1920x1080").replace(/[xX]/g, " × ");
    if (state.starterPresets.length) {
      $("presetDesc").textContent = state.mode === "batch" ? "批次 JSON" : [model, size].filter(Boolean).join(" · ");
    }
    const revision = ++state.estimateRevision;
    state.estimateOk = false;
    state.estimateError = "";
    $("estCostText").textContent = "待估价";
    $("estWarnings").textContent = "";
    $("estWarnings").classList.add("hidden");
    $("estEtaText").textContent = "";
    updateSubmitProtectionUI();
    let batchShots = [];
    if (state.mode === "batch") {
      try {
        const parsed = JSON.parse($("batchJsonInput").value || "{}");
        batchShots = studioBatchShots(parsed);
      } catch {
        state.estimateOk = false;
        state.estimateError = "JSON 格式待修正";
        $("estCostText").textContent = "JSON 格式待修正";
        $("estEtaText").textContent = "";
        $("estWarnings").textContent = "请修正批次 JSON 格式后再提交生成。";
        $("estWarnings").classList.remove("hidden");
        updateSubmitProtectionUI();
        return;
      }
    }
    const payload = {
      mode: state.mode,
      provider: state.channel.provider, channel: state.channel.id,
      model: $("modelSelect").value,
      size: $("sizeInput").value.trim() || "1920x1080",
      shot_mode: $("shotModeSelect").value,
      transparent: $("transparentCheck").checked,
      ref_count: state.refs.filter(Boolean).length + Number(state.mode === "single" && !$("styleAnchorField").classList.contains("hidden") && $("styleAnchorCheck").checked),
      batch_shots: batchShots,
    };
    if (state.mode === "batch") payload.work_dir = $("workDirInput").value.trim();
    const data = await requestEstimate(payload).catch(() => ({ok: false, error: "无法获取估价，请检查 Studio 服务"}));
    if (revision !== state.estimateRevision) return;
    const warnEl = $("estWarnings");
    const warns = Array.isArray(data.warnings) ? [...data.warnings] : [];
    if (data.ok) {
      state.estimateOk = true;
      state.estimateError = "";
      $("estCostText").textContent = formatPrice(data) || "待估价";
      $("estEtaText").textContent = data.eta_min_sec && data.eta_max_sec
        ? formatEtaRange(data.eta_min_sec, data.eta_max_sec)
        : data.eta_text || "";
    } else {
      state.estimateOk = false;
      state.estimateError = data.error || "参数校验未通过";
      $("estCostText").textContent = "不可用";
      $("estEtaText").textContent = "";
      warns.unshift(state.estimateError);
    }
    if (warns.length) {
      warnEl.textContent = warns.join(" | ");
      warnEl.classList.remove("hidden");
    } else {
      warnEl.textContent = "";
      warnEl.classList.add("hidden");
    }
    updateSubmitProtectionUI();
  }

  async function requestEstimate(payload) {
    const resp = await fetch("/api/studio/estimate", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload),
    });
    return resp.ok ? resp.json() : {ok: false};
  }

  async function confirmPaidJob(payload) {
    const estimate = await requestEstimate(payload).catch(() => null);
    if (!estimate) {
      showToast("未能连接 Studio 估价服务，请检查服务是否运行");
      return null;
    }
    const amount = formatPrice(estimate);
    if (!estimate.ok || !estimate.plan_id || !amount) {
      showToast(estimate.error || "暂时无法确认费用，请检查生成参数后再试");
      return null;
    }
    if (!Array.isArray(estimate.breakdown) || !estimate.breakdown.length) {
      showToast("Studio 未返回逐张费用明细，请重启新版服务并刷新页面。未提交生成。");
      return null;
    }
    if (estimate.count === 0) {
      showToast(`待生成 0 张，跳过 ${estimate.skipped} 张已有成品`);
      return null;
    }
    const action = payload.mode === "rerun"
      ? (payload.as_new_version ? "重跑并另存新版本" : "重跑并覆盖原图")
      : (payload.mode === "batch" ? `待生成 ${estimate.count} 张，跳过 ${estimate.skipped} 张` : "开始生成");
    const labels = {generate: "生成", skip: "跳过", new_version: "生成新版本", rerun: "重跑并替换", handoff: "导出制作单"};
    const details = estimate.breakdown.map((shot) =>
      `${labels[shot.action] || shot.action} · ${shot.output_rel_path}${shot.reason ? `（${shot.reason}）` : ""}`
    );
    const dialog = $("paymentDialog");
    if (typeof dialog.showModal !== "function") {
      return window.confirm(`${action}\n${details.join("\n")}\n提交将消耗生图 API 额度，预估扣费 ${amount}，确定提交？`) ? estimate : null;
    }
    $("paymentAction").textContent = action;
    $("paymentAmount").textContent = amount;
    const list = $("paymentShots");
    list.replaceChildren(...details.map((detail) => {
      const item = document.createElement("li");
      item.textContent = detail;
      return item;
    }));
    list.classList.toggle("hidden", !details.length);
    dialog.returnValue = "cancel";
    return new Promise((resolve) => {
      dialog.addEventListener("close", () => resolve(dialog.returnValue === "confirm" ? estimate : null), {once: true});
      dialog.showModal();
    });
  }

  function studioBatchShots(parsed) {
    const shots = Array.isArray(parsed) ? parsed : (parsed.shots || parsed.tasks || parsed.items || []);
    return shots.map(shot => ({
      ...shot,
      channel: shot.channel ?? parsed.channel ?? state.channel.id,
      provider: shot.provider ?? parsed.provider ?? state.channel.provider,
    }));
  }

  function mediaVersion(item) {
    return new URL(item.url || location.href, location.href).searchParams.get("t") || "";
  }

  function selectedItem() {
    return state.galleryItems.find((item) => item.key === state.selectedItemPath);
  }

  function inferItemRecipe(item) {
    if (!item) return "";
    return item.preset_id || ({
      portrait_anchor: "face_anchor",
      fullbody_transparent: "fullbody_transparent",
      desk: "life_photo",
      life_draft: "life_photo",
      sofa: "life_photo_pro",
      life_pro: "life_photo_pro",
    })[item.scene_tag] || "";
  }

  function promoteButtonMeta(item) {
    const recipe = inferItemRecipe(item);
    if (recipe === "face_anchor" || recipe === "fullbody_transparent" || recipe === "life_photo") {
      return {
        label: "确认并进入下一阶段",
        doneLabel: "已确认并推进",
        title: "将当前成片设为图 1，并自动进入下一阶段",
      };
    }
    if (recipe === "life_photo_pro") {
      return {
        label: "设为随手拍参考",
        doneLabel: "已设为随手拍参考",
        title: "将当前成片设为图 1，继续生成同房间第一人称随手拍",
      };
    }
    return {
      label: "设为图1参考",
      doneLabel: "已设为图1",
      title: "将当前成片设为图 1 参考图",
    };
  }

  function applyTargetSwitchEmptyPreview(label = state.targetAlbumLabel) {
    state.selectedItemPath = "";
    const frames = $("galleryGrid")?.children || [];
    for (const frame of Array.from(frames)) {
      frame.setAttribute("aria-pressed", "false");
      frame.tabIndex = -1;
    }
    if ($("prevFrame")) $("prevFrame").disabled = true;
    if ($("nextFrame")) $("nextFrame").disabled = true;
    if ($("historyHint")) {
      $("historyHint").textContent = frames.length ? `已切换角色（共 ${frames.length} 条历史）` : "还没有生成记录";
    }
    const image = $("stageImage");
    if (image) {
      image.classList.add("hidden");
      image.classList.remove("night-sample", "preview-checker", "bg-dark");
      image.removeAttribute("src");
      image.alt = "";
    }
    const ambient = $("stageAmbient");
    if (ambient) {
      ambient.style.backgroundImage = "none";
      ambient.classList.remove("is-active");
    }
    $("sampleLabel")?.classList.add("hidden");
    if ($("imageName")) {
      $("imageName").textContent = label ? `已切换至「${label}」` : "已切换目标角色";
      $("imageName").title = "";
    }
    if ($("imageSize")) $("imageSize").textContent = "";
    if ($("photoOrigin")) $("photoOrigin").textContent = "";
    $("stageZoomBtn")?.classList.add("hidden");
    $("stageEmpty")?.classList.remove("hidden");
    if ($("stageEmptyTitle")) {
      $("stageEmptyTitle").textContent = label ? `已切换目标角色：${label}` : "已切换目标角色";
    }
    if ($("stageEmptyHint")) {
      $("stageEmptyHint").textContent = "已清空上一角色的成片预览。请先生成新成片，或从下方历史记录手动选择。";
    }
    $("previewActions")?.classList.add("hidden");
    if ($("stageDownload")) {
      $("stageDownload").classList.add("hidden");
      $("stageDownload").removeAttribute("href");
    }
    syncStageActionButtons();
  }

  function setTargetAlbum(albumId, label = "") {
    state.targetAlbumId = String(albumId || "").trim();
    state.targetAlbumLabel = String(label || "").trim();
    state.targetSwitchedEmpty = true;
    applyTargetSwitchEmptyPreview(state.targetAlbumLabel);
  }

  function selectFilmFrame(index, focus = false) {
    const item = state.galleryItems[index];
    state.targetSwitchedEmpty = false;
    state.selectedItemPath = item?.key || "";
    const frames = $("galleryGrid").children;
    for (const [position, frame] of Array.from(frames).entries()) {
      const active = index === position;
      frame.setAttribute("aria-pressed", String(active));
      frame.tabIndex = active ? 0 : -1;
    }
    $("prevFrame").disabled = index <= 0;
    $("nextFrame").disabled = index < 0 || index >= frames.length - 1;
    $("historyHint").textContent = item ? `${index + 1} / ${frames.length}` : "还没有生成记录";
    const preview = item || sampleArtwork();
    const filename = item?.output_rel_path?.split(/[/\\]/).pop();
    const image = $("stageImage");
    const hasImage = Boolean(preview.url);
    $("sampleLabel").classList.toggle("hidden", Boolean(item));
    $("imageName").textContent = filename || preview.shot_id;
    $("imageName").title = preview.shot_id;
    $("imageSize").textContent = "";
    $("photoOrigin").textContent = !item ? "" : item.source_label || (item.model ? "工坊制作" : "本地照片");
    $("stageZoomBtn").classList.toggle("hidden", !hasImage);
    image.classList.toggle("hidden", !hasImage);
    image.classList.toggle("night-sample", preview === NIGHT_SAMPLE);
    image.classList.toggle("preview-checker", hasImage && preview.transparent === true);
    image.classList.toggle("bg-dark", hasImage && preview.transparent !== true);
    $("stageEmpty").classList.toggle("hidden", hasImage);
    $("stageEmptyTitle").textContent = "暂无成片";
    $("stageEmptyHint").textContent = "该镜头暂无可预览图片。";
    const ambient = $("stageAmbient");
    if (hasImage) {
      image.src = media(preview.url);
      image.alt = preview.shot_id;
      if (ambient) {
        ambient.style.backgroundImage = preview.transparent ? "none" : `url("${media(preview.url)}")`;
        ambient.classList.toggle("is-active", !preview.transparent);
      }
    } else {
      image.removeAttribute("src");
      if (ambient) {
        ambient.style.backgroundImage = "none";
        ambient.classList.remove("is-active");
      }
    }
    if (item?.url) {
      $("stageDownload").href = media(item.url);
      $("stageDownload").download = filename || item.shot_id + ".png";
    } else {
      $("stageDownload").removeAttribute("href");
    }
    $("previewActions").classList.toggle("hidden", !item);
    $("stageDownload").classList.toggle("hidden", !hasImage);
    syncStageActionButtons();
    const promoteMeta = promoteButtonMeta(item);
    $("stagePromoteBtn").title = promoteMeta.title;
    $("stagePromoteBtn").querySelector("span").textContent = promoteMeta.label;
    const frame = frames[index];
    if (!frame) return;
    if (focus) frame.focus({preventScroll: true});
    // Only scroll the strip, so arriving results never move the whole page.
    const strip = $("galleryGrid");
    const left = frame.offsetLeft - 5;
    const right = frame.offsetLeft + frame.offsetWidth + 5;
    if (left < strip.scrollLeft) strip.scrollLeft = left;
    else if (right > strip.scrollLeft + strip.clientWidth) strip.scrollLeft = right - strip.clientWidth;
  }

  async function loadGallery(selectLatest = false, { manual = false } = {}) {
    const revision = ++state.galleryRevision;
    const workDir = $("workDirInput").value.trim();
    if (manual && !workDir) {
      showToast("请先填写有效的输出目录路径");
      $("outputDrawer").open = true;
      $("workDirInput").focus();
      return;
    }
    const grid = $("galleryGrid");
    grid.setAttribute("aria-busy", "true");
    try {
      const resp = await fetch("/api/studio/gallery?work_dir=" + encodeURIComponent(workDir), {cache: "no-store"});
      if (!resp.ok) throw new Error("gallery request failed");
      const data = await resp.json();
      if (revision !== state.galleryRevision || workDir !== $("workDirInput").value.trim()) return;
      if (data.exists === false) {
        state.galleryDirectory = data.work_dir || workDir;
        state.galleryWorkDir = data.work_dir || workDir;
        state.galleryItems = [];
        state.nextShotId = "shot_01";
        refreshShotId();
        $("galleryCount").textContent = "0";
        grid.replaceChildren();
        selectFilmFrame(-1);
        $("historyHint").textContent = "输出目录不存在";
        const isDefault = Boolean(state.bootstrap?.default_work_dir) && workDir === state.bootstrap.default_work_dir;
        if (manual || (workDir && !isDefault)) {
          showToast("输出目录不存在：" + (data.work_dir || workDir));
        }
        return;
      }
      const priorSelection = state.galleryDirectory === data.work_dir ? state.selectedItemPath : "";
      state.galleryDirectory = data.work_dir;
      state.galleryWorkDir = data.work_dir || workDir;
      state.galleryItems = (data.items || []).map((item, index) => ({
        ...item, key: item.abs_path || "missing:" + index,
      })).sort((left, right) => {
        const a = mediaVersion(right);
        const b = mediaVersion(left);
        return a.length - b.length || a.localeCompare(b);
      });
      state.nextShotId = data.next_shot_id || "shot_01";
      refreshShotId();
      $("galleryCount").textContent = state.galleryItems.length;
      grid.replaceChildren();
      for (const [index, item] of state.galleryItems.entries()) {
        const button = document.createElement("button");
        button.type = "button";
        button.className = "film-frame";
        button.dataset.index = index;
        button.title = item.shot_id;
        button.setAttribute("aria-label", item.shot_id + (item.url ? "" : "（无成片）"));
        if (item.url) {
          const image = document.createElement("img");
          image.src = media(item.url);
          image.alt = "";
          image.loading = "lazy";
          image.addEventListener("error", () => image.remove());
          button.append(image);
        }
        const mark = document.createElement("span");
        mark.className = "frame-check";
        mark.setAttribute("aria-hidden", "true");
        mark.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 12l5 5L20 6"/></svg>';
        button.append(mark);
        const caption = document.createElement("span");
        caption.className = "film-frame-label";
        caption.textContent = item.shot_id;
        button.append(caption);
        grid.append(button);
      }
      if (state.targetSwitchedEmpty && !selectLatest) {
        applyTargetSwitchEmptyPreview(state.targetAlbumLabel);
      } else {
        const prior = state.galleryItems.findIndex((item) => item.key === priorSelection);
        selectFilmFrame(!selectLatest && prior >= 0 ? prior : state.galleryItems.length ? 0 : -1);
      }
    } catch {
      if (revision !== state.galleryRevision) return;
      if (!$("stageImage").getAttribute("src")) {
        $("stageEmptyTitle").textContent = "画廊读取失败";
        $("stageEmptyHint").textContent = "请检查输出目录后刷新。";
      }
      showToast("无法读取画廊，请检查输出目录后重试");
    } finally {
      if (revision === state.galleryRevision) grid.setAttribute("aria-busy", "false");
    }
  }

  function openLightbox(item) {
    const img = $("lbImg");
    img.onerror = null;
    img.src = media(item.url);
    img.alt = item.shot_id;
    img.classList.toggle("night-sample", item === NIGHT_SAMPLE);
    img.classList.toggle("preview-checker", item.transparent === true);
    img.classList.toggle("bg-dark", item.transparent !== true);
    $("lbTitle").textContent = item.shot_id;
    img.classList.remove("actual-size");
    $("lbScaleBtn").textContent = "原始尺寸";
    $("lightbox").showModal();
  }

  function resolveFullbodyOutfitRef(excludePath = "") {
    if (state.fullbodyRef?.path && state.fullbodyRef.path !== excludePath) {
      return state.fullbodyRef;
    }
    const latestFullbody = (state.galleryItems || []).find((it) => {
      if (!it?.abs_path || it.abs_path === excludePath) return false;
      const r = inferItemRecipe(it);
      return r === "fullbody_transparent" || it.transparent === true;
    });
    if (latestFullbody) {
      return {
        name: latestFullbody.shot_id || "fullbody_transparent.png",
        path: latestFullbody.abs_path,
        url: latestFullbody.url || "",
        isFullbodyOutfitRef: true,
      };
    }
    if (state.confirmedOutfit?.refPath && state.confirmedOutfit.refPath !== excludePath) {
      const matched = allOutfitOptions().find((o) => {
        const p = o.source === "local" ? o.path : ("builtin_outfit:" + o.id);
        return p === state.confirmedOutfit.refPath;
      });
      if (matched) return builtinOutfitRef(matched);
    }
    return null;
  }

  async function promoteToRef(item, button) {
    const absPath = item.abs_path;
    if (!absPath) {
      showToast("该卡片暂无可用图片路径");
      return;
    }
    const showPromoted = () => {
      const label = button.querySelector("span");
      if (selectedItem()?.key !== item.key) return;
      const doneMeta = promoteButtonMeta(item);
      label.textContent = doneMeta.doneLabel;
      setTimeout(() => {
        const cur = selectedItem();
        if (cur?.key === item.key) {
          const restored = promoteButtonMeta(cur);
          label.textContent = restored.label;
          button.title = restored.title;
        }
      }, 1200);
    };
    if (state.refs[0]?.path === absPath) {
      showPromoted();
      return;
    }
    if (state.promotePending) return;
    state.promotePending = true;
    button.disabled = true;
    try {
      const resp = await fetch("/api/studio/refs/promote", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ path: absPath }),
      });
      const data = await resp.json();
      if (!resp.ok || !data.ok) {
        showToast(data.detail || "设置参考图失败");
        return;
      }
      state.refRevision++;
      const prevStarter = state.activeStarterId;
      const preservedScene = isSceneStage() && isBuiltinSceneRef(state.refs[1]) ? state.refs[1] : null;
      const handoffSceneTag = [
        preservedScene?.sceneTag,
        state.selectedSceneMeta?.scene_tag,
        item.scene_tag,
        $("sceneTagInput")?.value?.trim(),
      ].find((tag) => isRoomSceneTag(tag)) || "";
      const handoffTimeSlot = resolveSceneTimeSlot(preservedScene) ||
        resolveSceneTimeSlot(state.selectedSceneMeta) ||
        resolveSceneTimeSlot(item) ||
        "";
      const recipe = inferItemRecipe(item);
      const confirmedOutfit = (prevStarter === "fullbody_transparent" || recipe === "fullbody_transparent")
        ? captureConfirmedOutfit(item.shot_id || "")
        : state.confirmedOutfit;
      if (recipe === "fullbody_transparent" || item.transparent === true) {
        state.fullbodyRef = { ...data.file, isFullbodyOutfitRef: true };
      } else if (prevStarter === "life_photo" && state.refs[0]?.path && state.refs[0].path !== data.file.path && !state.fullbodyRef) {
        state.fullbodyRef = { ...state.refs[0], isFullbodyOutfitRef: true };
      }
      state.refs = [data.file];
      const next = ({
        face_anchor: "fullbody_transparent",
        fullbody_transparent: "life_photo",
        life_photo: "life_photo_pro",
        life_photo_pro: "life_photo_pro",
      })[recipe];
      if (next) {
        if (state.mode !== "single") root.querySelector('.mode-btn[data-mode="single"]').click();
        if ((next === "life_photo" || next === "life_photo_pro") && preservedScene) {
          state.refs[1] = preservedScene;
        }
        if (next === "life_photo_pro") {
          const outfitRef = resolveFullbodyOutfitRef(data.file.path);
          if (outfitRef) {
            state.refs[2] = outfitRef;
          }
        }
        applyStarterRecipe(next, {
          scrollToRefs: true,
          handoff: {
            sourcePreset: recipe || prevStarter || "",
            sceneTag: handoffSceneTag,
            timeSlot: handoffTimeSlot,
            confirmedOutfit,
          },
        });
      } else {
        renderRefs();
      }
      showPromoted();
    } catch {
      showToast("设置参考图失败，请检查 Studio 服务");
    } finally {
      state.promotePending = false;
      syncStageActionButtons();
    }
  }

  function openRerunModal(item) {
    const sourceChannel = item.channel || item.provider;
    if ((sourceChannel && sourceChannel !== state.channel.id) ||
        (item.provider && item.provider !== state.channel.provider) ||
        (item.model && !state.models.has(item.model))) {
      showToast("原渠道或模型未启用，无法重跑这张图片");
      return;
    }
    state.rerunTarget = {item, workDir: state.galleryWorkDir};
    $("rrShotLabel").textContent = item.output_rel_path || item.shot_id;
    $("rrReferences").textContent = (item.ref_rel_paths || []).map((path, i) => `图${i + 1} · ${path}`).join("\n") || "无参考图";
    $("rrModel").value = item.model || $("modelSelect").value;
    $("rrSize").value = item.size && item.size !== "0x0" ? item.size : $("sizeInput").value;
    $("rrTransparent").checked = Boolean(item.transparent);
    $("rrNewVersion").checked = false;
    $("rrPrompt").value = item.prompt || $("promptInput").value;
    syncTransparentModel("rrModel", "rrTransparent");
    syncCustomSelect($("rrModel"));
    $("rerunModal").classList.remove("hidden");
  }

  function describeJobError(message, status) {
    if (/SensitiveContentDetected|PolicyViolation|copyright/i.test(message)) {
      return ["平台版权或内容安全审核未通过", [
        "如为自有或获授权图片，检查边角水印或遮挡文字，优先使用无水印原图。",
        "换用干净的原创参考图，或使用仓内公开画风锚图搭配获授权的身份图。",
        "检查描述中是否含知名 IP 的专有名词，改用有权使用的原创角色描述。",
      ]];
    }
    if (status === 401 || /\b401\b|Unauthorized|InvalidApiKey|Authentication|鉴权/i.test(message)) {
      return ["API Key 无效或未开通所选模型", [`到「配置管理」检查 Key，并在${state.channel.label}确认模型调用权限。`]];
    }
    if (status === 429 || /\b429\b|RateLimit|Quota|InsufficientBalance|限流|配额|余额/i.test(message)) {
      return ["请求过频或账户余额、配额不足", [`稍等再试，或在${state.channel.label}控制台核对余额和模型配额。`]];
    }
    return ["任务未完成", [message || "请查看原始任务日志，检查参数或本地服务。"]];
  }

  function renderJobError(message = "", status) {
    $("jobError").classList.toggle("hidden", !message);
    if (!message) return;
    const [title, tips] = describeJobError(message, status);
    $("jobErrorTitle").textContent = title;
    const list = $("jobErrorTips");
    list.replaceChildren(...tips.map((tip) => {
      const li = document.createElement("li");
      li.textContent = tip;
      return li;
    }));
  }

  function submissionState(name, value) {
    try {
      const key = "feiyu.studio." + name;
      if (value === undefined) return JSON.parse(sessionStorage.getItem(key) || "null");
      if (value === null) sessionStorage.removeItem(key);
      else sessionStorage.setItem(key, JSON.stringify(value));
    } catch {
      // Generation still works when the browser disables session storage.
    }
    return null;
  }

  function clearPendingSubmission() {
    state.pendingSubmission = null;
    submissionState("pending", null);
    renderPendingNotice();
  }

  function renderPendingNotice() {
    const notice = $("pendingSubmissionNotice");
    if (!notice) return;
    const pending = state.pendingSubmission || submissionState("pending");
    if (!pending) {
      notice.classList.add("hidden");
      return;
    }
    const modeLabel = pending.body?.mode === "batch" ? "批次生图" : pending.body?.mode === "rerun" ? "重跑" : "单图生图";
    const shotHint = pending.body?.shot_id ? `（${pending.body.shot_id}）` : "";
    const summaryEl = $("pendingSubmissionSummary");
    if (summaryEl) {
      summaryEl.textContent = `上次${modeLabel}${shotHint}未收到服务端响应。为避免重复扣费，已暂停自动重发；请先核对画廊与服务商账单，再清除记录或重新确认提交。`;
    }
    notice.classList.remove("hidden");
    $("jobCard")?.classList.remove("hidden");
    if (state.pollTimer === null && !state.isSubmitting && $("jobStatusBadge")) {
      $("jobStatusBadge").textContent = "未确认";
      $("jobStatusBadge").className = "badge badge-warn";
    }
  }

  async function startJob(payload) {
    if (state.isConfirming || state.isSubmitting || state.pollTimer !== null || Date.now() < state.cooldownUntil) {
      showToast("任务正在处理中，请勿重复点击");
      return;
    }
    if (payload.mode === "single") {
      const missingSlots = getMissingRequiredSlots();
      if (missingSlots.length > 0) {
        showRefMissingAlert(missingSlots);
        return;
      }
    }
    if (!state.settings?.has_api_key) {
      showToast("请先配置 API Key");
      openSettingsModal(`未检测到${state.channel.label} API Key，请先保存 Key 再生成。`);
      return;
    }

    let submission = null;
    try {
      state.isConfirming = true;
      let estimate = null;
      try {
        estimate = await confirmPaidJob(payload);
      } finally {
        state.isConfirming = false;
      }
      if (!estimate) return;
      const key = Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, "0")).join("");
      submission = {key, body: {...payload, plan_id: estimate.plan_id}};
      state.pendingSubmission = submission;
      submissionState("pending", submission);
      $("pendingSubmissionNotice")?.classList.add("hidden");
      state.isSubmitting = true;
      updateSubmitProtectionUI();
      state.cooldownUntil = Date.now() + 2000;
      setTimeout(updateSubmitProtectionUI, 2050);
      renderJobError();
      $("jobLogDetails").open = false;
      $("jobLogs").textContent = "";
      $("jobProgress").textContent = "";
      const resp = await fetch("/api/studio/jobs", {
        method: "POST",
        headers: {"Content-Type": "application/json", "Idempotency-Key": submission.key},
        body: JSON.stringify(submission.body),
      });
      const data = await resp.json();
      if (resp.status >= 500) throw new Error("任务提交结果未知");
      if (data.ok && !data.job_id) throw new Error("任务编号缺失");
      if (data.ok) submissionState("active", {id: data.job_id, workDir: submission.body.work_dir});
      clearPendingSubmission();
      if (!resp.ok || !data.ok) {
        const detail = typeof data.detail === "string" ? data.detail : "提交任务失败，请检查生成参数。";
        showToast(detail);
        $("jobCard").classList.remove("hidden");
        $("jobCard").scrollIntoView({block: "nearest"});
        $("jobStatusBadge").textContent = "提交失败";
        $("jobStatusBadge").className = "badge badge-error";
        renderJobError(detail, resp.status);
        if (resp.status === 400 && detail.includes("API Key")) openSettingsModal(detail);
        if (resp.status === 409) updateEstimate();
        return;
      }
      if (submission.body.mode === "rerun") $("rerunModal").classList.add("hidden");
      $("jobCard").classList.remove("hidden");
      $("jobCard").scrollIntoView({block: "nearest"});
      $("jobEtaNotice").textContent = data.eta_text || "";
      pollJob(data.job_id, submission.body.work_dir);
    } catch {
      if (submission) {
        renderPendingNotice();
        showToast("未收到提交结果，已暂停自动重发；请核对画廊与账单后清除记录或重新确认提交");
      } else {
        showToast("无法打开费用确认窗口，请刷新页面。未提交生成。");
      }
    } finally {
      state.isSubmitting = false;
      updateSubmitProtectionUI();
    }
  }

  const POLL_BASE_MS = 800;
  const POLL_MAX_BACKOFF_MS = 5000;
  const POLL_MAX_ERRORS = 12;

  function pollJob(jobId, workDir) {
    if (state.pollTimer !== null) {
      clearTimeout(state.pollTimer);
      state.pollTimer = null;
    }
    if (state.destroyed) return;
    state.activeJobId = jobId;
    $("jobCard").classList.remove("hidden");
    let consecutiveErrors = 0;
    const scheduleNext = (delayMs) => {
      if (state.destroyed || state.activeJobId !== jobId) return;
      state.pollTimer = setTimeout(tick, delayMs);
    };
    const tick = async () => {
      if (state.destroyed || state.activeJobId !== jobId) return;
      try {
        const resp = await fetch(`/api/studio/jobs/${jobId}?work_dir=${encodeURIComponent(workDir)}`, {cache: "no-store"});
        if (state.destroyed || state.activeJobId !== jobId) return;
        const data = await resp.json();
        if (!data.ok && resp.status !== 404) throw new Error("查询暂不可用");
        consecutiveErrors = 0;
        const job = data.job || {status: "error", error: "任务记录不存在，请核对画廊与账单。"};
        $("jobTimer").textContent = `${Number(job.elapsed_seconds || 0).toFixed(1)}s`;
        $("jobProgress").textContent = job.total ? `已处理 ${job.completed}/${job.total} 张` : "";
        $("jobEtaNotice").textContent = job.eta_text || "";
        const badge = $("jobStatusBadge");
        badge.textContent = {queued: "排队中", running: "生成中", done: "已完成", error: "失败"}[job.status] || job.status;
        badge.className = `badge badge-${job.status}`;
        $("jobLogs").textContent = (job.logs || []).join("\n");
        if (job.status === "done" || job.status === "error") {
          state.pollTimer = null;
          state.activeJobId = null;
          submissionState("active", null);
          updateSubmitProtectionUI();
          if (job.status === "error") renderJobError(job.error || "生成失败");
          if (job.status === "done" && state.quickStartActive) {
            state.quickStartActive = false;
            const targetBtn = saveToAlbum ? $("stageSaveAlbum") : $("stagePublishBtn");
            targetBtn?.classList.add("is-highlight-pulse");
            showToast(saveToAlbum ? "首图生成成功！可点击「保存到角色相册」或预览效果" : "首图生成成功！可点击「加入素材库」或预览效果");
          } else {
            showToast(job.status === "done" ? "生成任务完成" : "生成失败，请查看提示");
          }
          loadGallery(job.status === "done");
          if (state.mode === "batch") updateEstimate();
          return;
        }
        scheduleNext(POLL_BASE_MS);
      } catch {
        if (state.destroyed || state.activeJobId !== jobId) return;
        consecutiveErrors += 1;
        if (consecutiveErrors >= POLL_MAX_ERRORS) {
          state.pollTimer = null;
          state.activeJobId = null;
          $("jobEtaNotice").textContent = "多次查询失败，已暂停自动轮询，请检查服务后刷新画廊";
          updateSubmitProtectionUI();
          return;
        }
        const backoff = Math.min(POLL_MAX_BACKOFF_MS, POLL_BASE_MS * Math.pow(2, consecutiveErrors));
        $("jobEtaNotice").textContent = `连接暂不可用，${(backoff / 1000).toFixed(1)} 秒后重试（${consecutiveErrors}/${POLL_MAX_ERRORS}）`;
        scheduleNext(backoff);
      }
    };
    state.pollTimer = setTimeout(tick, 0);
    updateSubmitProtectionUI();
  }

  const REPLENISH_PRESET_MAP = {
    conservative: { max_daily_count: 2, min_interval_minutes: 120, max_daily_cny: 1.0 },
    standard: { max_daily_count: 5, min_interval_minutes: 60, max_daily_cny: 2.0 },
    frequent: { max_daily_count: 10, min_interval_minutes: 30, max_daily_cny: 4.0 },
  };

  function markReplenishPresetActive(preset) {
    for (const btn of root.querySelectorAll("#cfgReplenishPresets [data-rpreset]")) {
      btn.classList.toggle("active", btn.dataset.rpreset === preset);
    }
    state.replenish.config.preset = preset;
  }

  function applyReplenishPresetUI(preset) {
    markReplenishPresetActive(preset);
    const values = REPLENISH_PRESET_MAP[preset];
    if (values) {
      $("cfgReplenishDailyCount").value = values.max_daily_count;
      $("cfgReplenishInterval").value = values.min_interval_minutes;
      $("cfgReplenishDailyCny").value = values.max_daily_cny;
    }
  }

  function isReplenishDirty() {
    const cfg = state.replenish?.config || {};
    const hasKey = Boolean(state.settings?.has_api_key || state.replenish?.has_api_key);
    const savedEnabled = hasKey && Boolean(cfg.enabled);
    if ($("cfgReplenishEnabled").checked !== savedEnabled) return true;
    if (String($("cfgReplenishDailyCount").value).trim() !== String(cfg.max_daily_count ?? 2)) return true;
    if (String($("cfgReplenishInterval").value).trim() !== String(cfg.min_interval_minutes ?? 120)) return true;
    if (Number($("cfgReplenishDailyCny").value) !== Number(cfg.max_daily_cny ?? 1.0)) return true;
    const normalizedCfgModel = isDeprecatedFlashModel(cfg.model) ? MODEL_FLAGSHIP_ID : (cfg.model || MODEL_FLAGSHIP_ID);
    if ($("cfgReplenishModel").value !== normalizedCfgModel) return true;
    return false;
  }

  function updateReplenishDirtyUI() {
    const badge = $("configReplenishBadge");
    const btn = $("saveReplenishConfigBtn");
    const toggle = $("cfgReplenishEnabled");
    if (!badge || !toggle) return;
    const hasKey = Boolean(state.settings?.has_api_key || state.replenish?.has_api_key);
    const dirty = isReplenishDirty();
    if (dirty) {
      badge.textContent = "已修改 · 待保存";
      badge.className = "badge badge-warn";
      if (btn) btn.textContent = "保存拍照设置（未保存）";
    } else {
      badge.textContent = !hasKey ? "需先配置 Key" : (toggle.checked ? "已开启" : "已关闭");
      badge.className = "badge" + (toggle.checked ? " badge-done" : "");
      if (btn) btn.textContent = "保存拍照设置";
    }
  }

  function renderReplenishConfig() {
    const rep = state.replenish || { has_api_key: false, config: {} };
    const cfg = rep.config || {};
    const hasKey = Boolean(state.settings?.has_api_key || rep.has_api_key);
    const toggle = $("cfgReplenishEnabled");
    const lockHint = $("cfgReplenishLockHint");
    if (!toggle) return;
    toggle.disabled = !hasKey;
    toggle.checked = hasKey && Boolean(cfg.enabled);
    if (lockHint) lockHint.textContent = hasKey ? "" : "（请先配置 API Key）";
    $("cfgReplenishDailyCount").value = cfg.max_daily_count ?? 2;
    $("cfgReplenishInterval").value = cfg.min_interval_minutes ?? 120;
    $("cfgReplenishDailyCny").value = cfg.max_daily_cny ?? 1.0;
    $("cfgReplenishModel").value = isDeprecatedFlashModel(cfg.model) ? MODEL_FLAGSHIP_ID : (cfg.model || MODEL_FLAGSHIP_ID);
    syncCustomSelect($("cfgReplenishModel"));
    markReplenishPresetActive(cfg.preset || "conservative");
    updateReplenishDirtyUI();
  }

  async function saveReplenishConfig() {
    const btn = $("saveReplenishConfigBtn");
    const rawCount = $("cfgReplenishDailyCount").value.trim();
    const rawInterval = $("cfgReplenishInterval").value.trim();
    const rawCny = $("cfgReplenishDailyCny").value.trim();
    const dailyCount = Number(rawCount);
    const interval = Number(rawInterval);
    const dailyCny = Number(rawCny);
    if (!rawCount || !Number.isFinite(dailyCount) || !Number.isInteger(dailyCount) || dailyCount < 1 || dailyCount > 50) {
      showToast("「每天最多拍几张」必须是 1–50 之间的整数");
      $("cfgReplenishDailyCount").focus();
      return;
    }
    if (!rawInterval || !Number.isFinite(interval) || !Number.isInteger(interval) || interval < 5 || interval > 1440) {
      showToast("「至少间隔（分钟）」必须是 5–1440 之间的整数");
      $("cfgReplenishInterval").focus();
      return;
    }
    if (!rawCny || !Number.isFinite(dailyCny) || dailyCny < 0.1 || dailyCny > 100) {
      showToast("「每天预算上限（¥）」必须在 0.1–100 之间");
      $("cfgReplenishDailyCny").focus();
      return;
    }
    const wantEnabled = $("cfgReplenishEnabled").checked;
    const wasEnabled = Boolean(state.replenish?.config?.enabled);
    if (wantEnabled && !wasEnabled) {
      const ok = window.confirm(
        "要开启后台自动拍日常照吗？\n\n开启后，当某个场景的照片都看过或还没有库存时，后台会自动使用你的火山方舟额度生成新照片，这会消耗你的 API 额度并产生费用。\n\n拍照在后台悄悄进行，不会让你等回复，拍得好才会收进相册，也不会上传你们的聊天记录。"
      );
      if (!ok) {
        $("cfgReplenishEnabled").checked = false;
        updateReplenishDirtyUI();
        return;
      }
    }
    btn.disabled = true;
    try {
      const payload = {
        enabled: wantEnabled,
        preset: state.replenish?.config?.preset || "custom",
        max_daily_count: dailyCount,
        min_interval_minutes: interval,
        max_daily_cny: dailyCny,
        model: $("cfgReplenishModel").value,
        acknowledged_billing: wantEnabled,
      };
      const resp = await fetch("/api/studio/replenish", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      const data = await resp.json();
      if (!resp.ok || !data.ok) {
        showToast(data.detail || "保存拍照设置失败");
        return;
      }
      state.replenish = data;
      renderReplenishConfig();
      showToast(data.config?.enabled ? "已开启自动拍照" : "已保存拍照设置（当前关闭）");
    } finally {
      btn.disabled = false;
    }
  }

  function renderLibraryConfig() {
    const lib = state.library || { paths: {}, status: {}, characters: [], scenes: [], outfits: [] };
    const paths = lib.paths || {};
    const status = lib.status || {};
    const map = [
      ["characters_dir", "cfgCharactersDir", "stCharactersDir", "sumCharacters", "张"],
      ["scenes_dir", "cfgScenesDir", "stScenesDir", "sumScenes", "张"],
      ["outfits_dir", "cfgOutfitsDir", "stOutfitsDir", "sumOutfits", "套"],
      ["target_assets_dir", "cfgTargetAssetsDir", "stTargetAssetsDir", "sumTarget", "项"],
    ];
    let readyCount = 0;
    let configuredCount = 0;
    for (const [key, inputId, statusId, sumId, unit] of map) {
      const input = $(inputId);
      const stEl = $(statusId);
      const sumEl = $(sumId);
      if (input) input.value = paths[key] || "";
      const info = status[key] || {};
      if (info.configured) configuredCount++;
      if (sumEl) {
        sumEl.textContent = info.configured && info.exists ? `${info.count || 0} ${unit}` : (info.configured ? "待检查" : "未配置");
        sumEl.classList.toggle("is-ok", Boolean(info.configured && info.exists));
      }
      if (!stEl) continue;
      if (!info.configured) {
        stEl.textContent = "未配置";
        stEl.className = "lib-status-line";
      } else if (info.exists) {
        readyCount++;
        stEl.textContent = `已就绪 · ${info.count || 0} ${unit}`;
        stEl.className = "lib-status-line is-ok";
      } else {
        stEl.textContent = "路径不存在";
        stEl.className = "lib-status-line is-warn";
      }
    }
    const drawer = $("libPathsDrawer");
    if (drawer && readyCount === 0) drawer.open = true;
    const badge = $("configLibBadge");
    if (badge) {
      const charCount = status.characters_dir?.count ?? (lib.characters?.length || 0);
      const sceneCount = status.scenes_dir?.count ?? (lib.scenes?.length || 0);
      const outfitCount = status.outfits_dir?.count ?? (lib.outfits?.length || 0);
      const totalRefs = charCount + sceneCount + outfitCount;
      if (readyCount > 0) {
        badge.textContent = `已挂载 ${totalRefs} 项参考`;
        badge.title = `角色 ${charCount} · 场景 ${sceneCount} · 穿搭 ${outfitCount}`;
        badge.className = "badge badge-done";
      } else if (configuredCount > 0) {
        badge.textContent = "路径待检查";
        badge.title = "已填写路径但目录不存在，请展开核对";
        badge.className = "badge badge-warn";
      } else {
        badge.textContent = "未配置";
        badge.title = "";
        badge.className = "badge";
      }
    }
  }

  async function saveLibraryConfig() {
    const btn = $("saveLibraryConfigBtn");
    const fields = [
      ["characters_dir", "cfgCharactersDir", "角色立绘目录"],
      ["scenes_dir", "cfgScenesDir", "2D 空镜库目录"],
      ["outfits_dir", "cfgOutfitsDir", "标准穿搭库目录"],
      ["target_assets_dir", "cfgTargetAssetsDir", "目标生活照素材库"],
    ];
    const absPathRe = /^(?:[A-Za-z]:[\\/]|\\\\|\/)/;
    const payload = {};
    let hadBlankOnly = false;
    for (const [key, inputId, label] of fields) {
      const input = $(inputId);
      const raw = input.value;
      const trimmed = raw.trim();
      if (raw.length > 0 && trimmed === "") {
        input.value = "";
        hadBlankOnly = true;
      }
      if (trimmed !== "" && !absPathRe.test(trimmed)) {
        showToast(`「${label}」请填写本机绝对路径（例如 C:\\TokiLife\\references），不支持相对路径`);
        if ($("libPathsDrawer")) $("libPathsDrawer").open = true;
        input.focus();
        return;
      }
      payload[key] = trimmed;
    }
    btn.disabled = true;
    try {
      const resp = await fetch("/api/studio/library/config", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      const data = await resp.json();
      if (!resp.ok || !data.ok) {
        showToast(data.detail || "保存本地素材库路径失败");
        return;
      }
      state.library = data;
      renderLibraryConfig();
      const pack = await fetch("/api/studio/refpack/status", { cache: "no-store" })
        .then(r => r.json()).catch(() => ({ status: "idle", references_ready: false }));
      renderRefPackStatus(pack);
      if (isSceneStage() && state.refs[1]?.isBuiltinScene) {
        const defScene = preferredDefaultScene();
        if (defScene && defScene.source === "local") {
          state.refs[1] = builtinSceneRef(defScene);
        }
      }
      renderRefs();
      const missing = fields
        .filter(([key]) => data.status?.[key]?.configured && !data.status?.[key]?.exists)
        .map(([, , label]) => label);
      if (missing.length) {
        showToast(`已保存，但以下目录不存在：${missing.join("、")}`);
      } else if (hadBlankOnly) {
        showToast("已自动清理纯空格输入并更新素材库");
      } else {
        showToast("本地素材库已更新");
      }
    } finally {
      btn.disabled = false;
    }
  }

  function renderPromptChips() {
    const box = $("promptQuickChips");
    const hint = $("promptModeHint");
    if (!box || !hint) return;
    if (state.mode !== "single") {
      box.classList.add("hidden");
      hint.classList.add("hidden");
      return;
    }
    const id = state.activeStarterId;
    const activeSlot = currentSceneTimeSlot();
    const promptVal = $("promptInput")?.value || "";
    const lightingChips = [
      { label: "+ 日间自然光", snippet: LIGHTING_SNIPPETS.day, lightingSlot: "day" },
      { label: "+ 傍晚暖光", snippet: LIGHTING_SNIPPETS.evening, lightingSlot: "evening" },
      { label: "+ 深夜暖灯", snippet: LIGHTING_SNIPPETS.late_night, lightingSlot: "late_night" },
    ];
    let chips = [];
    let hintText = "";
    if (id === "life_photo") {
      chips = [
        ...lightingChips,
        { label: "+ 伸手自拍近景", snippet: "前置镜头第一人称自拍视角，单臂自然伸向画面边缘之外，拍摄设备完全在画框外，画面中严禁出现手机或相机本体，半身近景构图。" },
        { label: "+ 微侧自拍", snippet: "前置镜头第一人称自拍视角，单臂自然伸向画面边缘之外，拍摄设备完全在画框外，画面中严禁出现手机或相机本体。脸部微侧，穿搭细节清晰。" },
        { label: "+ 柔和微笑看镜头", snippet: "神态放松亲切，带着自然柔和的微笑看向镜头，眼神灵动有光感。" },
      ];
      hintText = "提示：第一人称自拍使用 5.5 旗舰生成 3:4 竖屏精致自拍（默认同房间视角）；出图后可点「确认并进入下一阶段」进入「第一人称随手拍 (5.5 旗舰)」制作不露脸日常 POV。";
    } else if (id === "life_photo_pro") {
      chips = [
        ...lightingChips,
        { label: "+ 举杯露袖口", snippet: "第一人称手持热饮杯或点心随手拍，镜头顺应空镜透视面向室内景深，画面下方边缘自然露出同款衣服袖口与手部细节，严禁露脸。" },
        { label: "+ 窗边/茶几随手拍", snippet: "站在茶几或窗边面向室内景深的第一人称随手拍，严格顺应空镜空间透视与家具朝向，绝不出现脚朝向沙发靠背或倒坐家具的穿帮。" },
        { label: "+ 桌面日常随手拍", snippet: "第一人称低头轻拍桌面日常小物、书本或点心瞬间，边缘自然带出同款衣袖与同房间光影，严禁露脸。" },
        { label: "+ 严禁露脸与写实漂移", snippet: "严格保持第一人称不露脸视角与统一2D细腻日系动漫插画画风，严禁出现角色脸部或正面人像，禁止向写实摄影质感漂移。" },
      ];
      hintText = "提示：第一人称随手拍使用 5.5 旗舰生成 3:4 竖屏不露脸 POV（图 3 可带入第 2 步全身立绘防下装漂移），按参考图张数与输出分辨率动态估算费用。";
    }
    box.classList.toggle("hidden", !chips.length);
    box.replaceChildren(...chips.map(({ label, snippet, lightingSlot }) => {
      const btn = document.createElement("button");
      btn.type = "button";
      const isSelectedLighting = Boolean(lightingSlot && promptVal.includes(snippet));
      const isRecommended = Boolean(lightingSlot && lightingSlot === activeSlot);
      btn.className = "prompt-chip" + (isSelectedLighting ? " active" : "") + (isRecommended ? " is-recommended" : "");
      btn.dataset.snippet = snippet;
      if (lightingSlot) {
        btn.dataset.lightingSlot = lightingSlot;
        btn.setAttribute("aria-pressed", String(isSelectedLighting));
      }
      btn.textContent = label;
      return btn;
    }));
    hint.textContent = hintText;
    hint.classList.toggle("hidden", !hintText);
  }

  async function loadStudioCharacters() {
    try {
      const resp = await fetch("/api/studio/characters");
      if (!resp.ok) return;
      const data = await resp.json();
      state.charactersState = data;
      renderStudioCharacterBar();
    } catch {
      // Ignore when offline
    }
  }

  function renderStudioCharacterBar() {
    const sel = $("studioCharacterSelect");
    const hint = $("studioCharacterHint");
    const data = state.charactersState;
    if (!sel || !data) return;
    const rows = Array.isArray(data.characters) ? data.characters : [];
    sel.innerHTML = "";
    for (const row of rows) {
      const opt = document.createElement("option");
      opt.value = row.id;
      opt.textContent = `${row.name || row.id}（${row.total_assets ?? 0}张）`;
      if (row.id === data.active_character_id) opt.selected = true;
      sel.appendChild(opt);
    }
    const activeRow = rows.find((r) => r.id === data.active_character_id);
    if (hint) {
      hint.textContent = activeRow ? (activeRow.readiness_hint || "") : "";
      hint.title = hint.textContent;
    }
  }

  function syncPublishCharacterButtons() {
    const target = $("pubTarget")?.value || "";
    const isLife = target === "life_daily" || target === "life_try_on";
    const cidInput = $("pubCharacterId");
    const onlyBtn = $("pubSubmitOnlyBtn");
    const mainBtn = $("pubSubmitBtn");
    if (!cidInput || !onlyBtn || !mainBtn) return;
    const activeCid = state.charactersState?.active_character_id || "dafeyu";
    const entered = cidInput.value.trim().toLowerCase();
    const isSwitchingToOther = isLife && Boolean(entered) && entered !== activeCid;
    onlyBtn.classList.toggle("hidden", !isSwitchingToOther);
    mainBtn.textContent = isSwitchingToOther ? "归入该角色并立即切换" : "确认加入素材库";
  }

  function openPublishModal(item) {
    if (saveToAlbum) return;
    if (!item?.abs_path) {
      showToast("当前成片缺少本地文件路径");
      return;
    }
    state.publishTarget = item;
    $("pubShotLabel").textContent = item.shot_id || item.output_rel_path || "";
    $("pubPreviewImg").src = media(item.url) || "";
    $("pubPreviewName").textContent = item.output_rel_path || item.shot_id || "";
    $("pubPreviewSize").textContent = item.width && item.height ? `${item.width} × ${item.height}` : (item.size || "");

    const meta = state.selectedSceneMeta || {};
    let defaultTarget = "life_daily";
    if (item.preset_id === "face_anchor" || item.preset_id === "fullbody_transparent" || item.transparent) {
      defaultTarget = "characters";
    } else if (meta.category === "try_on" || item.scene_tag === "mirror") {
      defaultTarget = "life_try_on";
    }
    $("pubTarget").value = defaultTarget;
    $("pubAssetName").value = item.shot_id || "";
    const timeSlot = resolveSceneTimeSlot(item) || resolveSceneTimeSlot(meta) || resolveSceneTimeSlot(state.stageHandoff) || "day";
    $("pubRefTimeSlot").value = timeSlot;
    $("pubTimeSlot").value = timeSlot;
    $("pubRoom").value = "home";
    $("pubSceneTag").value = defaultTarget === "life_try_on" ? "mirror" : (isRoomSceneTag(item.scene_tag) ? item.scene_tag : (isRoomSceneTag(meta.scene_tag) ? meta.scene_tag : "sofa"));
    if (state.confirmedOutfit?.name) {
      $("pubOutfitName").value = state.confirmedOutfit.name.replace(/^\d{2}_/, "");
    } else if (state.refs[0]?.name) {
      const m = state.refs[0].name.match(/^(\d{2}_[^\.\s]+)/);
      if (m) $("pubOutfitName").value = m[1].replace(/^\d{2}_/, "");
    }
    $("pubActivity").value = "";
    $("pubKeywords").value = "";
    syncCustomSelect($("pubTarget"));
    syncCustomSelect($("pubTimeSlot"));
    syncCustomSelect($("pubRefTimeSlot"));
    if ($("pubCharacterId")) {
      $("pubCharacterId").value = state.charactersState?.active_character_id || "dafeyu";
    }
    if ($("pubCharacterName")) $("pubCharacterName").value = "";
    syncPublishTargetFields();
    syncPublishCharacterButtons();
    $("publishModal").classList.remove("hidden");
  }

  function syncPublishTargetFields() {
    const target = $("pubTarget").value;
    const isLife = target === "life_daily" || target === "life_try_on";
    $("pubLifeFields").classList.toggle("hidden", !isLife);
    $("pubRefFields").classList.toggle("hidden", isLife);
    $("pubRefSlotField").classList.toggle("hidden", target !== "scenes");
    if (target === "life_try_on") {
      $("pubSceneTag").value = "mirror";
      $("pubTimeSlot").value = "day";
      syncCustomSelect($("pubTimeSlot"));
    }
    const paths = state.library?.paths || {};
    const hintMap = {
      life_daily: paths.target_assets_dir ? `将写入：${paths.target_assets_dir} 并增量更新 manifest.json` : "尚未配置目标生活照素材库目录，请先到「配置管理」设置。",
      life_try_on: paths.target_assets_dir ? `将写入：${paths.target_assets_dir}\\try_on 并增量更新 manifest.json` : "尚未配置目标生活照素材库目录，请先到「配置管理」设置。",
      characters: paths.characters_dir ? `将复制到角色库：${paths.characters_dir}` : "尚未配置角色库目录，请先到「配置管理」设置。",
      outfits: paths.outfits_dir ? `将复制到穿搭库：${paths.outfits_dir}` : "尚未配置穿搭库目录，请先到「配置管理」设置。",
      scenes: paths.scenes_dir ? `将复制到 2D 空镜库：${paths.scenes_dir}` : "尚未配置 2D 空镜库目录，请先到「配置管理」设置。",
    };
    $("pubTargetHint").textContent = hintMap[target] || "";
  }

  async function submitPublish(activateCharacter = false) {
    const item = state.publishTarget;
    if (!item?.abs_path) return;
    const btn = $("pubSubmitBtn");
    const onlyBtn = $("pubSubmitOnlyBtn");
    btn.disabled = true;
    if (onlyBtn) onlyBtn.disabled = true;
    try {
      const target = $("pubTarget").value;
      const isLife = target === "life_daily" || target === "life_try_on";
      const keywords = $("pubKeywords").value
        .split(/[,，、\n]+/)
        .map((s) => s.trim())
        .filter(Boolean);
      const cidVal = $("pubCharacterId") ? $("pubCharacterId").value.trim() : "";
      const cnameVal = $("pubCharacterName") ? $("pubCharacterName").value.trim() : "";
      const body = isLife
        ? {
            source_path: item.abs_path,
            library_target: "life",
            character_id: cidVal,
            character_name: cnameVal,
            activate_character: Boolean(activateCharacter),
            mode: target === "life_try_on" ? "try_on" : "daily",
            room: $("pubRoom").value.trim() || "home",
            time_slot: $("pubTimeSlot").value,
            outfit: $("pubOutfit").value.trim() || "12_home_casual",
            outfit_name: $("pubOutfitName").value.trim(),
            scene_tag: $("pubSceneTag").value.trim() || "sofa",
            activity: $("pubActivity").value.trim(),
            keywords,
          }
        : {
            source_path: item.abs_path,
            library_target: target,
            asset_name: $("pubAssetName").value.trim(),
            time_slot: $("pubRefTimeSlot").value,
          };
      const resp = await fetch("/api/studio/gallery/publish", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      });
      const data = await resp.json();
      if (!resp.ok || !data.ok) {
        showToast(data.detail || "加入素材库失败");
        return;
      }
      $("publishModal").classList.add("hidden");
      if (isLife) {
        const cidLabel = data.item?.character_id ? ` · 角色 ${data.item.character_id}` : "";
        const switchedNote = activateCharacter ? "（已切换为当前生效角色）" : "";
        showToast(`已正式纳入生活照素材库${cidLabel}${switchedNote}：${data.item?.rel_path || ""}（共 ${data.total_items} 项）`);
        if (data.characters) {
          state.charactersState = { active_character_id: data.active_character_id, characters: data.characters };
          renderStudioCharacterBar();
        }
      } else {
        showToast(`已正式纳入素材库：${data.rel_path || data.name || ""}`);
      }
      const libResp = await fetch("/api/studio/library");
      if (libResp.ok) {
        state.library = await libResp.json();
        renderLibraryConfig();
        renderRefs();
      }
    } finally {
      btn.disabled = false;
      if (onlyBtn) onlyBtn.disabled = false;
    }
  }

  async function init() {
    const [bootResp, presetsResp, settingsResp, scenesResp, outfitsResp] = await Promise.all([
      fetch("/api/studio/bootstrap"),
      fetch("/api/presets"),
      fetch("/api/settings", { cache: "no-store" }),
      fetch("/api/studio/scenes"),
      fetch("/api/studio/outfits"),
    ]);
    const data = await bootResp.json();
    const presetsData = await presetsResp.json();
    const settingsData = await settingsResp.json();
    const scenesData = await scenesResp.json();
    const outfitsData = await outfitsResp.json();

    state.bootstrap = data;
    state.starterPresets = presetsData.presets || [];
    // A running pre-upgrade backend may still serve the old bootstrap until restarted.
    const provider = presetsData.default_provider;
    state.channel = presetsData.channel || { id: provider, provider, label: "生图平台" };
    const bound = new Set(state.starterPresets.map(recipe => recipe.model));
    const catalog = presetsData.models || data.models || [];
    state.models = new Map(catalog.filter(m => presetsData.channel || bound.has(m.id)).map(m => [m.id, m]));
    $("providerSelect").replaceChildren(new Option(state.channel.label, state.channel.provider));
    for (const el of root.querySelectorAll("[data-channel-label]")) el.textContent = state.channel.label;
    state.builtinScenes = scenesData.scenes || presetsData.builtin_scenes || data.builtin_scenes || [];
    state.builtinOutfits = outfitsData.outfits || presetsData.builtin_outfits || data.builtin_outfits || [];
    state.library = data.library || presetsData.library || { paths: {}, status: {}, characters: [], scenes: [], outfits: [] };
    state.replenish = data.replenish || state.replenish;
    const incomingThumbs = data.ref_thumbs;
    const hasIncomingThumbs = Boolean(
      incomingThumbs &&
      ((Array.isArray(incomingThumbs.outfits) && incomingThumbs.outfits.length > 0) ||
        (Array.isArray(incomingThumbs.scenes) && incomingThumbs.scenes.length > 0))
    );
    if (hasIncomingThumbs) {
      state.refThumbs = incomingThumbs;
      state.refThumbsLoaded = true;
      state.refThumbsLoading = false;
      state.refThumbsError = "";
    } else {
      state.refThumbs = incomingThumbs || { outfits: [], scenes: [] };
      loadRefThumbs();
    }
    state.refpack = data.refpack || null;

    $("workDirInput").value = data.default_work_dir;
    renderKeyStatus(settingsData);
    renderLibraryConfig();
    renderReplenishConfig();
    renderTrafficLight(data.traffic_light || {});

    const fillModels = (sel) => {
      sel.innerHTML = "";
      for (const m of state.models.values()) sel.add(new Option(m.label, m.id));
      syncCustomSelect(sel);
    };
    fillModels($("modelSelect"));
    fillModels($("rrModel"));
    initCustomSelects();

    renderStarterRecipes();
    $("resetPromptBtn").hidden = !state.starterPresets.length;

    // Bind events
    for (const btn of root.querySelectorAll(".tab-btn")) {
      btn.addEventListener("click", () => switchTab(btn.dataset.tab));
    }


    for (const id of ["keySettingsBtn", "openSettingsFromTabBtn"]) {
      $(id).addEventListener("click", () => {
        refreshSettings().catch(() => {});
        openSettingsModal();
      });
    }
    for (const btn of root.querySelectorAll("[data-provider-example]")) {
      btn.addEventListener("click", () => openSettingsModal("", btn.dataset.providerExample));
    }
    $("providerExample").addEventListener("change", renderProviderExample);
    $("builtinProviderBtn").addEventListener("click", () => showProviderPanel(false));
    $("customProviderBtn").addEventListener("click", () => showProviderPanel(true));
    for (const id of ["settingsCloseBtn", "settingsCancelBtn", "closePreviewBtn"]) {
      $(id).addEventListener("click", requestCloseSettingsModal);
    }
    $("settingsModal").addEventListener("cancel", (e) => {
      e.preventDefault();
      requestCloseSettingsModal();
    });
    $("settingsModal").addEventListener("close", resetKeyInput);
    $("settingsModal").addEventListener("click", (e) => {
      if (isBackdropClick(e.currentTarget, e)) {
        requestCloseSettingsModal();
      }
    });
    $("toggleKeyVisBtn").addEventListener("click", () => {
      const inp = $("apiKeyInput");
      const show = inp.type === "password";
      inp.type = show ? "text" : "password";
      $("toggleKeyVisBtn").textContent = show ? "隐藏" : "显示";
    });
    $("saveKeyBtn").addEventListener("click", async () => {
      const val = $("apiKeyInput").value.trim();
      if (!val) {
        const fb = $("settingsFeedback");
        fb.textContent = "请输入 API Key。如需移除请点「清空本地 Key」。";
        fb.className = "settings-feedback err";
        fb.classList.remove("hidden");
        return;
      }
      await submitSettingsKey(val);
    });
    $("clearKeyBtn").addEventListener("click", async () => {
      await submitSettingsKey("");
    });

    $("promptInput").addEventListener("input", () => {
      updatePromptCounts();
      if (state.activeStarterId) {
        state.promptDrafts[state.activeStarterId] = $("promptInput").value;
        saveUiState();
      }
    });
    $("expandedPrompt").addEventListener("input", updatePromptCounts);
    $("expandPromptBtn").addEventListener("click", () => {
      const dialog = $("promptDialog");
      dialog.returnValue = "cancel";
      state.promptDialogInitial = $("promptInput").value;
      $("expandedPrompt").value = state.promptDialogInitial;
      dialog.showModal();
      updatePromptCounts();
    });
    $("promptCancelBtn")?.addEventListener("click", () => {
      requestClosePromptDialog();
    });
    $("promptDialog").addEventListener("cancel", (e) => {
      e.preventDefault();
      requestClosePromptDialog();
    });
    $("promptDialog").addEventListener("click", (e) => {
      if (isBackdropClick(e.currentTarget, e)) {
        requestClosePromptDialog();
      }
    });
    $("promptDialog").addEventListener("close", () => {
      if ($("promptDialog").returnValue === "apply") {
        $("promptInput").value = $("expandedPrompt").value;
        updatePromptCounts();
        if (state.activeStarterId) {
          state.promptDrafts[state.activeStarterId] = $("promptInput").value;
          saveUiState();
        }
      }
    });
    $("promptQuickChips").addEventListener("click", (event) => {
      const chip = event.target.closest(".prompt-chip");
      if (!chip) return;
      const lightingSlot = chip.dataset.lightingSlot || "";
      const input = $("promptInput");
      if (lightingSlot) {
        applyLightingSnippet(lightingSlot, { forceAppend: true });
        renderPromptChips();
        input.focus();
        return;
      }
      const snippet = chip.dataset.snippet || "";
      if (!snippet) return;
      if (!input.value.includes(snippet)) {
        input.value = input.value.trim() ? `${input.value.trim()}\n${snippet}` : snippet;
        updatePromptCounts();
        if (state.activeStarterId) {
          state.promptDrafts[state.activeStarterId] = input.value;
          saveUiState();
        }
      }
      input.focus();
    });
    $("sisterReangleCheck")?.addEventListener("change", () => {
      const sel = $("shotModeSelect");
      if (!sel) return;
      sel.value = $("sisterReangleCheck").checked ? "fixed_plate" : "same_room_reangle";
      syncCustomSelect(sel);
      syncSisterShotModeUI();
      captureCurrentRecipeDraft();
      saveUiState();
      updateEstimate();
    });
    $("saveLibraryConfigBtn").addEventListener("click", () => {
      saveLibraryConfig().catch(() => showToast("保存本地素材库路径失败"));
    });
    $("cfgReplenishPresets").addEventListener("click", (event) => {
      const btn = event.target.closest("[data-rpreset]");
      if (!btn) return;
      applyReplenishPresetUI(btn.dataset.rpreset);
      updateReplenishDirtyUI();
    });
    for (const id of ["cfgReplenishDailyCount", "cfgReplenishInterval", "cfgReplenishDailyCny"]) {
      $(id).addEventListener("input", () => {
        markReplenishPresetActive("custom");
        updateReplenishDirtyUI();
      });
    }
    $("cfgReplenishEnabled").addEventListener("change", updateReplenishDirtyUI);
    $("cfgReplenishModel").addEventListener("change", updateReplenishDirtyUI);
    $("saveReplenishConfigBtn").addEventListener("click", () => {
      saveReplenishConfig().catch(() => showToast("保存拍照设置失败"));
    });
    $("resetPromptBtn").addEventListener("click", () => {
      if (state.activeStarterId) {
        delete state.promptDrafts[state.activeStarterId];
        delete state.recipeParams[state.activeStarterId];
        $("outfitTextInput").value = "";
        state.outfitTextEdited = false;
        applyStarterRecipe(state.activeStarterId, { skipSaveCurrent: true, resetToDefault: true });
        showToast("已恢复当前配方的默认描述与进阶参数");
      }
      $("promptInput").focus();
    });
    $("toggleTrafficBtn").addEventListener("click", () => {
      const hidden = $("trafficDrawer").classList.toggle("hidden");
      $("toggleTrafficBtn").setAttribute("aria-expanded", String(!hidden));
    });
    $("refFileInput").addEventListener("change", (event) => {
      const files = Array.from(event.target.files);
      event.target.value = "";
      uploadFiles(files, state.pickedRefSlot).catch(() => showToast("参考图上传失败"));
    });
    root.addEventListener("paste", pasteReferences);
    $("outfitTextInput").addEventListener("input", () => {
      state.outfitTextEdited = true;
      captureCurrentRecipeDraft();
      saveUiState();
    });

    const list = $("refList");
    list.addEventListener("dragover", (event) => {
      const slot = event.target.closest(".slot-pick");
      if (!slot) return;
      event.preventDefault();
      slot.classList.add("dragover");
    });
    list.addEventListener("dragleave", (event) => {
      const slot = event.target.closest(".slot-pick");
      if (slot && !slot.contains(event.relatedTarget)) slot.classList.remove("dragover");
    });
    list.addEventListener("drop", (event) => {
      const slot = event.target.closest(".slot-pick");
      if (!slot) return;
      event.preventDefault();
      slot.classList.remove("dragover");
      const index = Number(slot.closest("[data-slot]").dataset.slot);
      uploadFiles(event.dataTransfer.files, index).catch(() => showToast("参考图上传失败"));
    });
    list.addEventListener("click", (event) => {
      const button = event.target.closest("button[data-act]");
      if (!button) return;
      if (button.dataset.act === "swap") {
        if (!state.refs[0] || !state.refs[1]) return;
        [state.refs[0], state.refs[1]] = [state.refs[1], state.refs[0]];
        if (isOutfitStage()) clearOutfitText();
        renderRefs();
        return;
      }
      if (button.dataset.act === "toggle-lib") {
        const target = button.dataset.drawer;
        state.openLibraryDrawer = state.openLibraryDrawer === target ? null : target;
        renderRefs();
        return;
      }
      const index = Number(button.closest("[data-slot]").dataset.slot);
      if (button.dataset.act === "pick") {
        state.pickedRefSlot = index;
        $("refFileInput").click();
        return;
      }
      if (button.dataset.act === "up" && index > 0) {
        [state.refs[index - 1], state.refs[index]] = [state.refs[index], state.refs[index - 1]];
      } else if (button.dataset.act === "del") {
        if (usesPairedSlots() && index < 2) state.refs[index] = undefined;
        else state.refs.splice(index, 1);
        if (isOutfitStage() && index === 1) clearOutfitText();
      }
      renderRefs();
    });

    for (const btn of root.querySelectorAll(".mode-btn")) {
      btn.addEventListener("click", () => {
        state.mode = btn.dataset.mode;
        for (const b of root.querySelectorAll(".mode-btn")) {
          b.classList.toggle("active", b === btn);
          b.setAttribute("aria-pressed", String(b === btn));
        }
        alignReferenceSlots();
        $("singleModeFields").classList.toggle("hidden", state.mode !== "single");
        $("singleAdvancedFields").classList.toggle("hidden", state.mode !== "single");
        $("batchModeFields").classList.toggle("hidden", state.mode !== "batch");
        syncStyleAnchor();
        syncSisterShotModeUI();
        renderPromptChips();
        renderRefs();
        saveUiState();
      });
    }

    for (const id of ["modelSelect", "sizeInput", "transparentCheck", "shotModeSelect", "sceneTagInput"]) {
      $(id).addEventListener("input", () => {
        if (id === "shotModeSelect") syncSisterShotModeUI();
        if (id === "modelSelect") updateModelUsageHint();
        captureCurrentRecipeDraft({ modelCustomized: id === "modelSelect" });
        saveUiState();
        updateEstimate();
      });
      $(id).addEventListener("change", () => {
        if (id === "shotModeSelect") syncSisterShotModeUI();
        if (id === "modelSelect") updateModelUsageHint();
        captureCurrentRecipeDraft({ modelCustomized: id === "modelSelect" });
        saveUiState();
        updateEstimate();
      });
    }
    $("batchJsonInput").addEventListener("input", () => {
      saveUiState();
      updateEstimate();
    });
    $("batchJsonInput").addEventListener("change", () => {
      saveUiState();
      updateEstimate();
    });
    $("styleAnchorCheck").addEventListener("change", () => {
      syncStyleAnchor();
      captureCurrentRecipeDraft();
      saveUiState();
      updateEstimate();
    });

    $("batchFileInput").addEventListener("change", async (e) => {
      const file = e.target.files?.[0];
      if (!file) return;
      $("batchJsonInput").value = await file.text();
      saveUiState();
      updateEstimate();
    });

    $("fillSampleBatchBtn").addEventListener("click", () => {
      const allSamples = {
        face_anchor: ["face_anchor", "shot_01_anchor", "正面半身头像锚图，干净细腻的2D赛璐璐平涂画风，柔和自然光，纯浅灰简洁背景，无文字水印。"],
        fullbody_transparent: ["fullbody_transparent", "shot_02_full_rgba", "完整全身正面站姿立绘，以图2服装参考穿搭为准，纯透明背景（RGBA），边缘干净无白边。"],
        life_photo: ["life_photo", "shot_03_selfie_pov", "竖屏前置镜头第一人称自拍视角，单臂自然伸向画面边缘之外，拍摄设备完全在画框外，画面中严禁出现手机或相机本体。角色贴近镜头呈半身近景构图，自然微笑看向镜头，背景带出同房间局部陈设与柔和光影，2D细腻日系动漫质感。"],
        life_photo_pro: ["life_photo_pro", "shot_04_faceless_pov", "竖屏第一人称不露脸日常随手拍视角（POV），镜头顺应空镜空间透视面向室内景深，手持热饮杯或日常小物，画面下方边缘自然露出同款衣袖细节，保持统一2D日系动漫插画画风，严禁出现角色脸部。"],
      };
      const selected = state.activeStarterId && allSamples[state.activeStarterId]
        ? [allSamples[state.activeStarterId]]
        : [allSamples.face_anchor, allSamples.fullbody_transparent, allSamples.life_photo, allSamples.life_photo_pro];
      const shots = selected.flatMap(([id, shot_id, prompt]) => {
        const recipe = state.starterPresets.find(item => item.id === id);
        if (!recipe) return [];
        const {provider, model, size, transparent, shot_mode, scene_tag} = recipe;
        return [{shot_id, provider, channel: state.channel.id, model, size, transparent, shot_mode, scene_tag, prompt}];
      });
      $("batchJsonInput").value = JSON.stringify({shots}, null, 2);
      saveUiState();
      updateEstimate();
    });

    $("runJobBtn").addEventListener("click", () => {
      let batchShots = [];
      if (state.mode === "batch") {
        try {
          const parsed = JSON.parse($("batchJsonInput").value || "{}");
          batchShots = studioBatchShots(parsed);
        } catch {
          showToast("批次 JSON 格式错误");
          return;
        }
      }
      const outfitText = isOutfitStage() ? $("outfitTextInput").value.trim() : "";
      if (isOutfitStage()) captureConfirmedOutfit();
      const basePrompt = $("promptInput").value;
      const finalPrompt = outfitText ? `${basePrompt.trimEnd()}\n常服穿搭细节：${outfitText}。` : basePrompt;
      startJob({
        mode: state.mode,
        work_dir: $("workDirInput").value.trim(),
        provider: state.channel.provider, channel: state.channel.id,
        model: $("modelSelect").value,
        size: $("sizeInput").value.trim() || "1920x1080",
        transparent: $("transparentCheck").checked,
        preset_id: state.mode === "single" ? state.activeStarterId : null,
        use_builtin_style_anchor: $("styleAnchorCheck").checked,
        shot_id: $("shotIdInput").value.trim() || "shot_01",
        shot_mode: $("shotModeSelect").value,
        scene_tag: $("sceneTagInput").value.trim() || "default",
        time_slot: isSceneStage() ? currentSceneTimeSlot() : "",
        prompt: finalPrompt,
        ref_images: state.refs.filter(Boolean).map((ref) => ref.path),
        batch_shots: batchShots,
      });
    });

    $("workDirInput").addEventListener("change", () => {
      loadGallery(false, { manual: true });
      if (state.mode === "batch") updateEstimate();
    });
    $("refreshGalleryBtn").addEventListener("click", () => loadGallery(false, { manual: true }));
    $("openOutputBtn").addEventListener("click", async () => {
      const button = $("openOutputBtn");
      button.disabled = true;
      try {
        const response = await fetch("/api/studio/output/open", {
          method: "POST", headers: {"Content-Type": "application/json"},
          body: JSON.stringify({work_dir: $("workDirInput").value.trim()}),
        });
        if (response.ok) {
          showToast("已请求打开输出目录");
        } else {
          const data = await response.json();
          showToast(typeof data.detail === "string" ? data.detail : "无法打开输出目录");
          $("outputDrawer").open = true;
          $("workDirInput").focus();
        }
      } catch {
        showToast("无法打开输出目录，请检查 Studio 服务");
      } finally {
        button.disabled = false;
      }
    });
    $("outputDrawer")?.addEventListener("toggle", () => {
      if ($("outputDrawer").open) {
        $("outputDrawer").scrollIntoView({ behavior: "smooth", block: "nearest" });
      }
    });
    $("historyBtn").addEventListener("click", () => {
      const hidden = $("galleryGrid").classList.toggle("hidden");
      $("historyBtn").setAttribute("aria-expanded", String(!hidden));
    });
    for (const [id, step] of [["prevFrame", -1], ["nextFrame", 1]]) {
      $(id).addEventListener("click", () => {
        const index = state.galleryItems.indexOf(selectedItem()) + step;
        if (state.galleryItems[index]) selectFilmFrame(index);
      });
    }
    $("galleryGrid").addEventListener("click", (event) => {
      const frame = event.target.closest(".film-frame");
      if (frame) selectFilmFrame(Number(frame.dataset.index), true);
    });
    $("galleryGrid").addEventListener("keydown", (event) => {
      const frame = event.target.closest(".film-frame");
      if (!frame || !["ArrowLeft", "ArrowRight", "Home", "End"].includes(event.key)) return;
      event.preventDefault();
      const current = Number(frame.dataset.index);
      const last = state.galleryItems.length - 1;
      const next = {ArrowLeft: Math.max(0, current - 1), ArrowRight: Math.min(last, current + 1), Home: 0, End: last};
      selectFilmFrame(next[event.key], true);
    });
    root.addEventListener("studio-theme-change", () => {
      if (!$("sampleLabel").classList.contains("hidden")) selectFilmFrame(-1);
    });
    $("stageImage").addEventListener("load", (event) => {
      if (!selectedItem()) return;
      const {naturalWidth, naturalHeight} = event.target;
      $("imageSize").textContent = naturalWidth + " × " + naturalHeight;
    });
    $("stageImage").addEventListener("error", () => {
      if (!$("stageImage").getAttribute("src")) return;
      $("stageImage").classList.add("hidden");
      $("stageZoomBtn").classList.add("hidden");
      $("stageEmpty").classList.remove("hidden");
      $("stageEmptyTitle").textContent = "图片加载失败";
      $("stageEmptyHint").textContent = "请刷新画廊重试。";
    });
    $("stageZoomBtn").addEventListener("click", () => {
      const preview = selectedItem() || sampleArtwork();
      if (preview.url) openLightbox(preview);
    });
    $("stageImage").addEventListener("click", () => $("stageZoomBtn").click());
    root.querySelectorAll("[data-close-drawer]").forEach((btn) => {
      btn.addEventListener("click", () => {
        state.openLibraryDrawer = "";
        renderRefs();
      });
    });
    root.addEventListener("keydown", (event) => {
      if (event.key === "Escape" && state.openLibraryDrawer) {
        state.openLibraryDrawer = "";
        renderRefs();
      }
    });
    $("stagePromoteBtn").addEventListener("click", (event) => {
      const item = selectedItem();
      if (item?.url && !isJobInFlight()) promoteToRef(item, event.currentTarget);
    });
    if (saveToAlbum) {
      const publishBtn = $("stagePublishBtn");
      if (publishBtn) {
        publishBtn.hidden = true;
        publishBtn.disabled = true;
        publishBtn.classList.add("hidden");
      }
      const save = document.createElement("button");
      save.type = "button";
      save.className = "btn";
      save.id = "stageSaveAlbum";
      save.textContent = "保存到角色相册";
      save.addEventListener("click", async () => {
        const current = selectedItem();
        if (!current?.url || isJobInFlight() || state.saveAlbumPending) return;
        state.saveAlbumPending = true;
        syncStageActionButtons();
        try {
          const recipe = inferItemRecipe(current) || state.activeStarterId || "";
          const sceneTag = isRoomSceneTag(current.scene_tag)
            ? current.scene_tag
            : (isSceneStage(recipe) && isRoomSceneTag($("sceneTagInput")?.value?.trim())
              ? $("sceneTagInput").value.trim()
              : (current.scene_tag || ""));
          const timeSlot = resolveSceneTimeSlot(current)
            || (isSceneStage(recipe) ? currentSceneTimeSlot() : "");
          const activeChips = Array.from(root.querySelectorAll("#promptQuickChips .prompt-chip.active"))
            .map((btn) => String(btn.textContent || "").replace(/^\+\s*/, "").trim())
            .filter(Boolean);
          const promptText = String(current.prompt || $("promptInput")?.value || "").trim();
          const item = {
            ...current,
            prompt: promptText,
            preset_id: current.preset_id || recipe,
            // Use the selected output's camera, never the current editor controls.
            shot_mode: current.shot_mode || current.metadata?.shot_mode || "",
            scene_tag: sceneTag,
            time_slot: timeSlot,
            scene_name: current.scene_name || localizeSceneName(state.selectedSceneMeta?.name || "", state.selectedSceneMeta?.id || ""),
            quick_tags: Array.isArray(current.quick_tags) && current.quick_tags.length > 0 ? current.quick_tags : activeChips,
          };
          await saveToAlbum(item);
        } finally {
          state.saveAlbumPending = false;
          syncStageActionButtons();
        }
      });
      $("previewActions").prepend(save);
    }
    $("stagePublishBtn").addEventListener("click", () => {
      if (saveToAlbum) return;
      const item = selectedItem();
      if (item) openPublishModal(item);
    });
    $("clearPendingBtn")?.addEventListener("click", () => {
      clearPendingSubmission();
      showToast("已清除未确认的提交记录");
    });
    $("stageRerunBtn").addEventListener("click", () => {
      const item = selectedItem();
      if (item) openRerunModal(item);
    });
    $("pubCloseBtn").addEventListener("click", () => $("publishModal").classList.add("hidden"));
    $("pubCancelBtn").addEventListener("click", () => $("publishModal").classList.add("hidden"));
    $("publishModal").addEventListener("click", (e) => {
      if (e.target === $("publishModal")) $("publishModal").classList.add("hidden");
    });
    $("pubTarget").addEventListener("change", () => {
      syncPublishTargetFields();
      syncPublishCharacterButtons();
    });
    if ($("pubCharacterId")) {
      $("pubCharacterId").addEventListener("input", syncPublishCharacterButtons);
    }
    if ($("pubSubmitOnlyBtn")) {
      $("pubSubmitOnlyBtn").addEventListener("click", () => {
        submitPublish(false).catch(() => showToast("归档入库失败，请检查 Studio 服务"));
      });
    }
    $("pubSubmitBtn").addEventListener("click", () => {
      const activeCid = state.charactersState?.active_character_id || "dafeyu";
      const entered = $("pubCharacterId") ? $("pubCharacterId").value.trim().toLowerCase() : "";
      const shouldActivate = Boolean(entered) && entered !== activeCid;
      submitPublish(shouldActivate).catch(() => showToast("归档入库失败，请检查 Studio 服务"));
    });
    if ($("studioCharacterSelect")) {
      $("studioCharacterSelect").addEventListener("change", async (e) => {
        const cid = e.target.value;
        if (!cid) return;
        try {
          const resp = await fetch("/api/studio/characters/active", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ character_id: cid, set_active: true }),
          });
          const data = await resp.json();
          if (resp.ok && data.ok) {
            state.charactersState = data;
            renderStudioCharacterBar();
            const activeRow = (data.characters || []).find((r) => r.id === cid);
            setTargetAlbum(cid, activeRow?.name || cid);
            showToast(`已切换当前生效角色：${activeRow?.name || cid}`);
          } else {
            showToast(data.detail || "切换角色失败");
          }
        } catch {
          showToast("切换角色失败，请检查 Studio 服务");
        }
      });
    }

    $("rebuildArchiveBtn").addEventListener("click", async () => {
      const workDir = $("workDirInput").value.trim();
      if (!workDir) {
        showToast("请先填写有效的输出目录路径");
        $("outputDrawer").open = true;
        $("workDirInput").focus();
        return;
      }
      try {
        const resp = await fetch("/api/studio/gallery/rebuild", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ work_dir: workDir }),
        });
        const data = await resp.json().catch(() => ({}));
        if (!resp.ok || data.ok === false) {
          showToast(data.detail || "重建归档失败，请检查输出目录路径");
          return;
        }
        showToast(`归档重建完成（${data.valid_count || 0}/${data.total || 0}）`);
        loadGallery(false, { manual: true });
      } catch {
        showToast("重建归档失败，请检查 Studio 服务");
      }
    });

    $("lbScaleBtn").addEventListener("click", () => {
      const actual = $("lbImg").classList.toggle("actual-size");
      $("lbScaleBtn").textContent = actual ? "适应窗口" : "原始尺寸";
    });
    $("lbCloseBtn").addEventListener("click", () => $("lightbox").close());
    $("lightbox").addEventListener("click", (e) => {
      if (e.target === $("lightbox")) $("lightbox").close();
    });

    $("rrCloseBtn").addEventListener("click", () => $("rerunModal").classList.add("hidden"));
    $("rrModel").addEventListener("change", () => syncTransparentModel("rrModel", "rrTransparent"));
    $("rrSubmitBtn").addEventListener("click", () => {
      const target = state.rerunTarget;
      if (!target) return;
      const {item, workDir} = target;
      startJob({
        mode: "rerun",
        work_dir: workDir,
        rerun_output: item.output_rel_path,
        provider: item.provider || state.channel.provider,
        channel: item.channel || state.channel.id,
        model: $("rrModel").value,
        size: $("rrSize").value.trim() || "1920x1080",
        transparent: $("rrTransparent").checked,
        shot_id: item.shot_id,
        shot_mode: item.shot_mode || "standard",
        scene_tag: item.scene_tag || "default",
        prompt: $("rrPrompt").value,
        as_new_version: $("rrNewVersion").checked,
      });
    });

    const savedUi = loadUiState();
    let uiStateMutated = false;
    if (savedUi) {
      if (savedUi.promptDrafts && typeof savedUi.promptDrafts === "object") {
        state.promptDrafts = savedUi.promptDrafts;
        if (state.promptDrafts.life_photo === LEGACY_V3_SELFIE) {
          const selfie = state.starterPresets.find(p => p.id === "life_photo");
          if (selfie?.prompt_template) {
            state.promptDrafts.life_photo = selfie.prompt_template;
            uiStateMutated = true;
          }
        }
        if (typeof state.promptDrafts.life_photo_pro === "string") {
          const pov = state.starterPresets.find(p => p.id === "life_photo_pro");
          const migrated = migrateLegacyStage4Draft(state.promptDrafts.life_photo_pro, pov?.prompt_template);
          if (migrated.migrated) {
            state.promptDrafts.life_photo_pro = migrated.value;
            uiStateMutated = true;
          }
        }
      }
      if (savedUi.recipeParams && typeof savedUi.recipeParams === "object") {
        state.recipeParams = savedUi.recipeParams;
        for (const [rid, rp] of Object.entries(state.recipeParams)) {
          if (rp && typeof rp === "object" && isDeprecatedFlashModel(rp.model)) {
            const recipeDef = state.starterPresets.find(p => p.id === rid);
            rp.model = recipeDef?.model || MODEL_FLAGSHIP_ID;
            rp.modelCustomized = false;
            uiStateMutated = true;
          }
        }
      }
      state.stage4DefaultMigrated = true;
      if (typeof savedUi.batchJson === "string" && savedUi.batchJson) {
        $("batchJsonInput").value = savedUi.batchJson;
      }
      state.onboardingCollapsed = Boolean(savedUi.onboardingCollapsed);
      if (state.onboardingCollapsed) {
        $("onboardingBar")?.classList.add("is-collapsed");
        if ($("toggleOnboardingBtn")) {
          $("toggleOnboardingBtn").textContent = "展开";
          $("toggleOnboardingBtn").setAttribute("aria-expanded", "false");
        }
      }
    } else {
      state.stage4DefaultMigrated = true;
    }

    if (state.starterPresets.length) {
      const savedStarter = savedUi?.activeStarterId && state.starterPresets.some(p => p.id === savedUi.activeStarterId)
        ? savedUi.activeStarterId
        : state.starterPresets[0].id;
      applyStarterRecipe(savedStarter, { skipSaveCurrent: true });
    } else {
      applyPreset("stage_1");
    }
    if (savedUi?.mode === "batch") {
      root.querySelector('.mode-btn[data-mode="batch"]')?.click();
    }
    if (savedUi?.activeTab && ["studio", "config"].includes(savedUi.activeTab)) {
      switchTab(savedUi.activeTab);
    }
    if (uiStateMutated) {
      saveUiState();
    }
    const active = submissionState("active");
    if (active) {
      $("workDirInput").value = active.workDir;
      pollJob(active.id, active.workDir);
    } else {
      const pending = submissionState("pending");
      if (pending) {
        state.pendingSubmission = pending;
        if (pending.body?.work_dir) $("workDirInput").value = pending.body.work_dir;
        renderPendingNotice();
      }
    }
    const styleThumb = $("styleAnchorThumb");
    const stylePreviewBtn = $("styleAnchorPreviewBtn");
    if (styleThumb) {
      styleThumb.addEventListener("error", () => {
        stylePreviewBtn?.classList.add("is-broken");
      });
      styleThumb.src = media("/api/studio/style-anchor/file");
    }
    stylePreviewBtn?.addEventListener("click", () => {
      openLightbox({
        url: "/api/studio/style-anchor/file",
        shot_id: "内置画风锚图",
        transparent: false,
      });
    });

    if (initialTargetAlbum && (initialTargetAlbum.id || initialTargetAlbum.label)) {
      setTargetAlbum(initialTargetAlbum.id || "", initialTargetAlbum.label || "");
    }
    loadStudioCharacters();
    loadGallery();
    initV11Features();
  }

  function isRefPackReady() {
    return state.refpack?.references_ready === true;
  }

  function updateOnboardingUI() {
    const hasKey = Boolean(state.settings?.has_api_key);
    const packReady = isRefPackReady();
    const badge = $("onboardingStatusBadge");
    if (badge) {
      badge.textContent = hasKey && packReady ? "已就绪" : (!hasKey ? "第 2 步：待配 API" : "第 3 步：待解锁底图");
      badge.className = "onboarding-badge" + (hasKey && packReady ? " is-ok" : "");
    }
    const desc = $("onboardStep3Desc");
    if (desc) {
      desc.textContent = packReady
        ? "全量 18 套穿搭 + 24 张空镜已就绪，点下方按钮一键生成首图！"
        : "测试连通后可解锁高清参考底图，或直接用内置底图试跑首图。";
    }
    const unlockBtn = $("onboardUnlockPackBtn");
    if (unlockBtn) unlockBtn.textContent = packReady ? "重新下载/校验" : "解锁高清底图";
    const showcaseBtn = $("showcaseUnlockBtn");
    if (showcaseBtn) showcaseBtn.textContent = packReady ? "重新下载/校验" : "解锁高清底图";
  }

  function loadRefThumbs() {
    if (state.refThumbsAbort) {
      try { state.refThumbsAbort.abort(); } catch {}
    }
    const controller = typeof AbortController === "function" ? new AbortController() : null;
    state.refThumbsAbort = controller;
    const seq = ++state.refThumbsSeq;
    state.refThumbsLoading = true;
    state.refThumbsError = "";
    renderRefShowcase();
    return fetch("/api/studio/ref-thumbs", controller ? { signal: controller.signal } : undefined)
      .then(async (r) => {
        let d = null;
        try { d = await r.json(); } catch {}
        if (seq !== state.refThumbsSeq) return;
        if (!r.ok || !d || d.ok === false) {
          throw new Error((d && d.error) || ("HTTP " + r.status));
        }
        state.refThumbs = {
          outfits: Array.isArray(d.outfits) ? d.outfits : [],
          scenes: Array.isArray(d.scenes) ? d.scenes : [],
        };
        state.refThumbsLoaded = true;
        state.refThumbsLoading = false;
        state.refThumbsError = "";
        renderRefShowcase();
      })
      .catch((err) => {
        if (seq !== state.refThumbsSeq) return;
        state.refThumbsLoading = false;
        if (err && err.name === "AbortError") {
          state.refThumbsError = "";
        } else {
          state.refThumbsError = (err && err.message) || "参考底图加载失败";
        }
        renderRefShowcase();
      })
      .finally(() => {
        if (state.refThumbsAbort === controller) state.refThumbsAbort = null;
      });
  }

  function renderRefShowcase() {
    const grid = $("refShowcaseGrid");
    if (!grid) return;
    const section = $("refShowcaseSection");
    const tabOutfits = $("showcaseTabOutfits");
    const tabScenes = $("showcaseTabScenes");
    const starter = state.activeStarterId || "";
    if (starter === "face_anchor") {
      section?.classList.add("hidden");
      return;
    }
    section?.classList.remove("hidden");
    if (starter === "fullbody_transparent") {
      state.showcaseTab = "outfits";
      tabOutfits?.classList.remove("hidden");
      tabOutfits?.classList.add("is-active");
      tabScenes?.classList.add("hidden");
      tabScenes?.classList.remove("is-active");
    } else if (starter === "life_photo" || starter === "life_photo_pro") {
      state.showcaseTab = "scenes";
      tabOutfits?.classList.add("hidden");
      tabOutfits?.classList.remove("is-active");
      tabScenes?.classList.remove("hidden");
      tabScenes?.classList.add("is-active");
    } else {
      tabOutfits?.classList.remove("hidden");
      tabScenes?.classList.remove("hidden");
      tabOutfits?.classList.toggle("is-active", state.showcaseTab !== "scenes");
      tabScenes?.classList.toggle("is-active", state.showcaseTab === "scenes");
    }
    const isOutfits = state.showcaseTab !== "scenes";
    const items = isOutfits ? (state.refThumbs?.outfits || []) : (state.refThumbs?.scenes || []);
    const packReady = isRefPackReady();
    const partialMissing = !packReady && state.refpack?.partial_missing === true;
    const badge = $("refShowcaseBadge");
    if (badge) {
      badge.textContent = packReady
        ? "(高清已解锁 18+24)"
        : partialMissing
          ? "(高清原图缺失，已回退预览)"
          : "(预览 18+24)";
    }
    const hint = $("refShowcaseHint");
    if (hint) {
      hint.textContent = packReady
        ? "高清底图已解锁，点击缩略图可放大预览。"
        : partialMissing
          ? "检测到高清原图缺失，已回退缩略预览，请重新下载或校验高清包。"
          : "点击缩略图可放大预览；解锁高清底图后可搭配生成。";
    }

    grid.innerHTML = "";
    if (state.refThumbsLoading) {
      for (let i = 0; i < 6; i++) {
        const sk = document.createElement("div");
        sk.className = "tk-skeleton showcase-skeleton";
        sk.setAttribute("aria-hidden", "true");
        grid.appendChild(sk);
      }
      return;
    }
    if (state.refThumbsError && !items.length) {
      const box = document.createElement("div");
      box.className = "showcase-empty";
      const msg = document.createElement("p");
      msg.className = "hint";
      msg.textContent = "参考底图加载失败：" + state.refThumbsError;
      const retry = document.createElement("button");
      retry.type = "button";
      retry.className = "btn sm";
      retry.textContent = "重试";
      retry.addEventListener("click", () => loadRefThumbs());
      box.append(msg, retry);
      grid.appendChild(box);
      return;
    }
    if (!items.length) {
      const empty = document.createElement("p");
      empty.className = "hint showcase-empty";
      empty.textContent = isOutfits ? "暂无穿搭参考底图。" : "暂无场景空镜底图。";
      grid.appendChild(empty);
      return;
    }
    for (const item of items) {
      const displayName = isOutfits ? (item.name || item.id) : localizeSceneName(item.name, item.id);
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "showcase-card " + (isOutfits ? "is-outfit" : "is-scene");
      btn.title = displayName + (packReady ? "（高清已就绪，点击预览）" : "（轻量预览，点击放大或解锁）");

      const wrap = document.createElement("div");
      wrap.className = "showcase-thumb-wrap" + (isOutfits ? " thumb-checker-bg" : "");
      const img = document.createElement("img");
      img.src = media(item.thumb_url);
      img.alt = displayName;
      img.loading = "lazy";
      wrap.appendChild(img);

      const name = document.createElement("span");
      name.className = "showcase-name";
      name.textContent = displayName;

      const tag = document.createElement("span");
      tag.className = "showcase-tag" + (packReady ? " is-ready" : "");
      tag.textContent = packReady ? "高清" : "预览";

      btn.append(wrap, name, tag);
      btn.addEventListener("click", () => {
        // Preview in Lightbox with alpha-safe backdrop
        const lb = $("lightbox");
        const lbImg = $("lbImg");
        const title = (isOutfits ? "穿搭参考 · " : "2D 空镜 · ") + displayName;
        const preview = (fallback = false) => {
          lbImg.onerror = null;
          $("lbTitle").textContent = title + (fallback ? " · 原图缺失，已回退缩略预览" : " · 缩略预览（未安装高清包）");
          lbImg.src = media(item.thumb_url);
        };
        if (isRefPackReady() && item.rel_path) {
          $("lbTitle").textContent = title;
          const original = media("/api/studio/refpack/original?path=" + encodeURIComponent(item.rel_path));
          lbImg.onerror = () => {
            if (lbImg.getAttribute("src") !== original) return;
            preview(true);
            renderRefPackStatus({
              ...(state.refpack || {}),
              status: state.refpack?.status || "ready",
              references_ready: false,
              partial_missing: true,
            });
          };
          lbImg.src = original;
        } else preview(false);
        lbImg.className = isOutfits ? "thumb-checker-bg" : "";
        lb.showModal();
      });
      grid.appendChild(btn);
    }
    updateOnboardingUI();
  }

  async function runSettingsConnectTest(rawKeyInput = "", saveOnSuccess = true, targetMsgEl = null) {
    const msgEl = targetMsgEl || $("settingsFeedback");
    if (msgEl) {
      msgEl.textContent = "正在测试 API 连通性…";
      msgEl.className = msgEl.id === "onboardApiMsg" ? "onboard-msg" : "settings-feedback";
      msgEl.classList.remove("hidden");
    }
    try {
      const resp = await fetch("/api/settings/test", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          api_key: rawKeyInput,
          model: $("modelSelect")?.value || "",
          save: saveOnSuccess,
        }),
      });
      const data = await resp.json();
      if (data.ok) {
        if (msgEl) {
          msgEl.textContent = data.friendly || "API 连通测试通过！";
          msgEl.className = (msgEl.id === "onboardApiMsg" ? "onboard-msg ok" : "settings-feedback ok");
          msgEl.classList.remove("hidden");
        }
        const refreshed = await refreshSettings().catch(() => null);
        if (refreshed && typeof onSettingsChanged === "function") onSettingsChanged(refreshed);
        if (data.refpack) state.refpack = data.refpack;
        updateOnboardingUI();
        showToast("API 连通测试通过");
        if (!isRefPackReady()) {
          openRefPackModal(true);
        }
        return true;
      }
      const friendly = data.friendly || data.detail || "连通测试失败，请检查配置。";
      if (msgEl) {
        msgEl.textContent = friendly;
        msgEl.className = (msgEl.id === "onboardApiMsg" ? "onboard-msg err" : "settings-feedback err");
        msgEl.classList.remove("hidden");
      }
      return false;
    } catch {
      if (msgEl) {
        msgEl.textContent = "无法连接本地 Studio 服务，请确认服务正常运行。";
        msgEl.className = (msgEl.id === "onboardApiMsg" ? "onboard-msg err" : "settings-feedback err");
        msgEl.classList.remove("hidden");
      }
      return false;
    }
  }

  function renderRefPackStatus(st) {
    if (!st) return;
    state.refpack = st;
    const total = Number(st.total_bytes ?? st.expected_bytes ?? 0);
    const dl = Number(st.downloaded_bytes || 0);
    const pct = dl > 0 ? Math.min(Number(st.progress || 0), total > dl ? 99 : 100) : 0;
    const ready = isRefPackReady();
    $("refPackSizeText").textContent = `${(total / (1024 * 1024)).toFixed(1)} MB`;

    const statusMap = {
      idle: "未解锁",
      downloading: "正在下载…",
      extracting: "正在校验并解压…",
      ready: ready ? "已有本地资源可用" : "高清包不完整",
      error: "下载失败",
    };
    $("refPackStateText").textContent = statusMap[st.status] || st.status;
    const progWrap = $("refPackProgressWrap");
    const fb = $("refPackFeedback");
    const dlBtn = $("refPackDownloadBtn");
    const retryBtn = $("refPackRetryBtn");

    $("refPackTitle").textContent = ready ? "高清参考底图包" : "解锁高清参考底图包";
    dlBtn.textContent = ready ? "重新下载/校验" : "开始下载高清资源包";
    dlBtn.className = ready ? "btn ghost" : "btn solid";
    retryBtn.classList.add("hidden");
    progWrap.classList.add("hidden");
    if (st.status === "downloading" || st.status === "extracting") {
      progWrap.classList.remove("hidden");
      $("refPackProgressFill").style.width = `${pct}%`;
      $("refPackProgressPct").textContent = `${pct}%`;
      $("refPackProgressLabel").textContent = st.status === "extracting"
        ? "正在安全解压并挂载至素材库…"
        : `已下载 ${(dl / (1024 * 1024)).toFixed(1)} / ${(total / (1024 * 1024)).toFixed(1)} MB`;
      dlBtn.disabled = true;
      retryBtn.classList.add("hidden");
      fb.classList.add("hidden");
    } else if (st.status === "ready") {
      const downloaded = dl > 0 && (!total || dl >= total) && pct === 100 && !st.source_used?.startsWith("local_zip:");
      progWrap.classList.toggle("hidden", !dl);
      $("refPackProgressFill").style.width = pct + "%";
      $("refPackProgressPct").textContent = pct + "%";
      $("refPackProgressLabel").textContent = "已下载 " + dl + " 字节";
      dlBtn.disabled = false;
      const counts = "穿搭 " + (st.outfits_imported ?? 0) + " 套，空镜 " + (st.scenes_imported ?? 0) + " 张";
      fb.textContent = (ready ? (downloaded ? "本次下载完成" : "已有本地资源可用") : "高清包不完整，请重新下载") + " · 本次导入 " + counts;
      fb.className = ready ? "settings-feedback ok" : "settings-feedback err";
      fb.classList.remove("hidden");
    } else if (st.status === "error") {
      dlBtn.disabled = false;

      fb.textContent = st.error || "下载失败，可点击重试或使用下方手动导入本地 .zip。";
      fb.className = "settings-feedback err";
      fb.classList.remove("hidden");
    } else {
      progWrap.classList.add("hidden");
      dlBtn.disabled = false;
      retryBtn.classList.add("hidden");
      fb.classList.add("hidden");
    }
    updateOnboardingUI();
    renderRefShowcase();
    if (!renderRefPackStatus._suppress && typeof onRefPackChange === "function") onRefPackChange(st);
  }

  function pollRefPackProgress() {
    if (state.refPackPollTimer) {
      clearInterval(state.refPackPollTimer);
      state.refPackPollTimer = null;
    }
    if (state.destroyed) return;
    const tick = async () => {
      if (state.destroyed) return;
      try {
        const resp = await fetch("/api/studio/refpack/status", { cache: "no-store" });
        if (state.destroyed) return;
        const st = await resp.json();
        renderRefPackStatus(st);
        if (st.status === "ready" || st.status === "error" || st.status === "idle") {
          clearInterval(state.refPackPollTimer);
          state.refPackPollTimer = null;
          if (st.status === "ready") {
            const libResp = await fetch("/api/studio/library", { cache: "no-store" });
            if (state.destroyed) return;
            const libData = await libResp.json();
            if (libData.ok) {
              state.library = libData;
              renderLibraryConfig();
              updateOnboardingUI();
              renderRefShowcase();
            }
          }
        }
      } catch {
        // ignore transient polling error
      }
    };
    state.refPackPollTimer = setInterval(tick, 600);
    tick();
  }

  function openRefPackModal(autoFromTest = false) {
    fetch("/api/studio/refpack/status", { cache: "no-store" })
      .then(r => r.json())
      .then(st => renderRefPackStatus(st))
      .catch(() => {});
    if (state.refpack) renderRefPackStatus(state.refpack);
    const modal = $("refPackModal");
    if (modal && !modal.open) modal.showModal();
    if (autoFromTest && $("refPackFeedback")) {
      $("refPackFeedback").textContent = "API 已连通！推荐立即下载完整高清参考底图包（约 44.6 MB）解锁全部穿搭与空镜。";
      $("refPackFeedback").className = "settings-feedback ok";
      $("refPackFeedback").classList.remove("hidden");
    }
  }

  function initV11Features() {
    renderRefShowcase();
    updateOnboardingUI();

    $("toggleOnboardingBtn")?.addEventListener("click", () => {
      const bar = $("onboardingBar");
      const collapsed = bar.classList.toggle("is-collapsed");
      state.onboardingCollapsed = collapsed;
      $("toggleOnboardingBtn").textContent = collapsed ? "展开" : "收起";
      $("toggleOnboardingBtn").setAttribute("aria-expanded", String(!collapsed));
      saveUiState();
    });

    $("showcaseTabOutfits")?.addEventListener("click", () => {
      state.showcaseTab = "outfits";
      $("showcaseTabOutfits").classList.add("is-active");
      $("showcaseTabScenes").classList.remove("is-active");
      renderRefShowcase();
    });
    $("showcaseTabScenes")?.addEventListener("click", () => {
      state.showcaseTab = "scenes";
      $("showcaseTabScenes").classList.add("is-active");
      $("showcaseTabOutfits").classList.remove("is-active");
      renderRefShowcase();
    });

    const handleUnlockTrigger = () => {
      if (!isRefPackReady() && !state.settings?.has_api_key) {
        openSettingsModal("解锁高清参考底图前，请先配置并测试你的生图 API Key。");
        return;
      }
      openRefPackModal(false);
    };
    $("showcaseUnlockBtn")?.addEventListener("click", handleUnlockTrigger);
    $("onboardUnlockPackBtn")?.addEventListener("click", handleUnlockTrigger);
    $("openRefPackModalBtn")?.addEventListener("click", () => openRefPackModal(false));

    $("onboardConfigKeyBtn")?.addEventListener("click", () => openSettingsModal());
    $("onboardTestApiBtn")?.addEventListener("click", async () => {
      if (!state.settings?.has_api_key) {
        openSettingsModal("请先输入你的 API Key，然后点击「测试连通」。");
        return;
      }
      await runSettingsConnectTest("", false, $("onboardApiMsg"));
    });

    $("testKeyBtn")?.addEventListener("click", async () => {
      const inp = $("apiKeyInput").value.trim();
      await runSettingsConnectTest(inp, Boolean(inp), $("settingsFeedback"));
    });

    $("refPackCloseBtn")?.addEventListener("click", () => $("refPackModal").close());
    $("refPackModal")?.addEventListener("click", (e) => {
      if (isBackdropClick(e.currentTarget, e)) $("refPackModal").close();
    });

    const triggerDownload = async () => {
      const resp = await fetch("/api/studio/refpack/download", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: "{}",
      });
      const data = await resp.json();
      if (!resp.ok && data.detail) {
        const fb = $("refPackFeedback");
        fb.textContent = data.detail;
        fb.className = "settings-feedback err";
        fb.classList.remove("hidden");
        return;
      }
      renderRefPackStatus._suppress = true;
    try {
      renderRefPackStatus(data);
    } finally {
      renderRefPackStatus._suppress = false;
    }
      pollRefPackProgress();
    };
    $("refPackDownloadBtn")?.addEventListener("click", triggerDownload);
    $("refPackRetryBtn")?.addEventListener("click", triggerDownload);

    $("refPackImportBtn")?.addEventListener("click", async () => {
      const fileInput = $("refPackFileInput");
      const file = fileInput?.files?.[0];
      const fb = $("refPackFeedback");
      if (!file) {
        fb.textContent = "请先选择本地 tokilife-studio-references.zip 文件。";
        fb.className = "settings-feedback err";
        fb.classList.remove("hidden");
        return;
      }
      const fd = new FormData();
      fd.append("file", file);
      fb.textContent = "正在校验并导入本地 .zip 资源包…";
      fb.className = "settings-feedback";
      fb.classList.remove("hidden");
      try {
        const resp = await fetch("/api/studio/refpack/import", { method: "POST", body: fd });
        const data = await resp.json();
        if (!resp.ok) {
          fb.textContent = data.detail || "导入本地资源包失败。";
          fb.className = "settings-feedback err";
          fb.classList.remove("hidden");
          return;
        }
        if (data.library) {
          state.library = data.library;
          renderLibraryConfig();
        }
        renderRefPackStatus._suppress = true;
    try {
      renderRefPackStatus(data);
    } finally {
      renderRefPackStatus._suppress = false;
    }
        showToast(isRefPackReady() ? "本地资源包导入成功！" : "高清包不完整，请重新下载。");
      } catch {
        fb.textContent = "导入请求失败，请确认文件大小与网络状态。";
        fb.className = "settings-feedback err";
        fb.classList.remove("hidden");
      }
    });

    $("onboardQuickStartBtn")?.addEventListener("click", async () => {
      if (!state.settings?.has_api_key) {
        openSettingsModal("请先配置并测试 API Key，即可一键生成你的第一张图。");
        return;
      }
      if (state.mode !== "single") {
        root.querySelector('.mode-btn[data-mode="single"]')?.click();
      }
      // Pre-fill recommended starter recipe (life_photo) + builtin outfit + builtin scene
      const dailyPreset = state.starterPresets.find(p => p.id === "life_photo") || state.starterPresets[0];
      if (dailyPreset) applyStarterRecipe(dailyPreset.id);
      if (state.builtinOutfits.length) {
        state.refs[0] = builtinOutfitRef(state.builtinOutfits[0]);
      }
      if (state.builtinScenes.length) {
        state.refs[1] = builtinSceneRef(state.builtinScenes[0]);
      }
      state.openLibraryDrawer = null;
      renderRefs();
      await updateEstimate();
      if (!state.estimateOk) return;
      state.quickStartActive = true;
      $("runJobBtn")?.click();
    });
  }

  async function refreshRefPack(nextStatus = null) {
    let data = nextStatus;
    if (!data || typeof data !== "object") {
      const resp = await fetch("/api/studio/refpack/status", { cache: "no-store" });
      if (!resp.ok) throw new Error("refpack status failed");
      data = await resp.json();
    }
    renderRefPackStatus._suppress = true;
    try {
      renderRefPackStatus(data);
    } finally {
      renderRefPackStatus._suppress = false;
    }
    return data;
  }

  function destroy() {
    state.destroyed = true;
    if (state.pollTimer !== null) {
      clearTimeout(state.pollTimer);
      state.pollTimer = null;
    }
    state.activeJobId = null;
    if (state.refPackPollTimer !== null) {
      clearInterval(state.refPackPollTimer);
      state.refPackPollTimer = null;
    }
    if (state.refThumbsAbort) {
      state.refThumbsAbort.abort();
      state.refThumbsAbort = null;
    }
  }

  await init();
  return {refreshSettings, refreshRefPack, setTargetAlbum, destroy};
});
