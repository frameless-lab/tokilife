/*
 * TokiLife · 朝夕见 相册中心
 * - 左栏导航：角色管理 / 生图工坊 / 聊天接入 / 相册策略 / 回收站
 * - 全部数据来自 /manage/api 与同源 /manage/studio-api
 * - 真实数据驱动，无 iframe 套娃、无第二套顶栏
 */
(() => {
  "use strict";

  // =========================================================================
  // 基础工具
  // =========================================================================

  const $ = (id) => document.getElementById(id);
  const metaContent = (name) => {
    const el = document.querySelector(`meta[name="${name}"]`);
    return el ? el.getAttribute("content") || "" : "";
  };
  const CSRF = metaContent("tokilife-manage-csrf");
  const SPACE_ID = metaContent("tokilife-manage-space");
  const API_BASE = "/manage/api";
  const STUDIO_BASE = "/manage/studio-api";

  const TIERS = [
    { id: "none", label: "关闭访问", scopes: [] },
    { id: "read", label: "仅查看相册", scopes: ["read"] },
    { id: "read_deliver", label: "查看并分享照片", scopes: ["read", "deliver"] },
    { id: "read_deliver_request_image", label: "查看、分享与按需补拍", scopes: ["read", "deliver", "request_image"] },
  ];
  const TIER_BY_ID = Object.fromEntries(TIERS.map((t) => [t.id, t]));
  const TIER_SEQ = ["none", "read", "read_deliver", "read_deliver_request_image"];

  function tierFromScopes(scopes) {
    const list = Array.isArray(scopes) ? scopes.slice().sort() : [];
    if (list.length === 0) return "none";
    if (list.includes("request_image")) return "read_deliver_request_image";
    if (list.includes("deliver")) return "read_deliver";
    if (list.includes("read")) return "read";
    return "none";
  }

  const PRESETS = {
    conservative: { count: 2, interval: 120, units: 10000 },
    standard: { count: 5, interval: 60, units: 20000 },
    frequent: { count: 10, interval: 30, units: 40000 },
  };

  // 免费聊天分享频率：与下方按日计费、带积分上限的自动补图档位分开。
  const SHARE_PRESETS = {
    gentle: { label: "克制", limit: 5, window_minutes: 60 },
    natural: { label: "自然", limit: 12, window_minutes: 60 },
    enthusiastic: { label: "热情", limit: 30, window_minutes: 60 },
  };
  const SHARE_DEFAULTS = { limit: 12, window_minutes: 60 };
  const SHARE_LIMITS = { maxLimit: 100, maxWindowMinutes: 1440 };

  function escapeHtml(value) {
    return String(value == null ? "" : value)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  function noticeIconSvg(kind) {
    const paths = {
      info: "M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0M12 7v6m0 4v-.2",
      block: "M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0M12 8v4.5m0 3.5v.2",
      danger: "M3 6h18M9 6V3h6v3M5 6l1 15h12l1-15M10 10v7m4-7v7",
    };
    return `<svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-linecap="round" stroke-linejoin="round"><path d="${paths[kind] || paths.info}"/></svg>`;
  }

  function noticeHTML(kind, title, copyHtml) {
    const tone = kind === "block" ? "block" : kind === "danger" ? "danger" : "info";
    return `<span class="notice-mark" aria-hidden="true">${noticeIconSvg(tone)}</span><div class="notice-body"><strong class="notice-title">${escapeHtml(title)}</strong><div class="notice-copy">${copyHtml}</div></div>`;
  }

  function uuid() {
    try {
      if (window.crypto && typeof window.crypto.randomUUID === "function") return window.crypto.randomUUID();
      const bytes = new Uint8Array(16);
      window.crypto.getRandomValues(bytes);
      bytes[6] = (bytes[6] & 0x0f) | 0x40;
      bytes[8] = (bytes[8] & 0x3f) | 0x80;
      const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
      return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
    } catch (_) {
      return `k-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 12)}`;
    }
  }

  function todayString() {
    const now = new Date();
    const y = now.getFullYear();
    const m = String(now.getMonth() + 1).padStart(2, "0");
    const d = String(now.getDate()).padStart(2, "0");
    return `${y}-${m}-${d}`;
  }

  // =========================================================================
  // 时区偏好（只保存“新建相册”的默认时区偏好，按空间隔离）
  // =========================================================================

  const TZ_STORAGE_PREFIX = "tokilife:album-tz:v1:";
  const FALLBACK_TIMEZONES = [
    "Asia/Shanghai", "Asia/Hong_Kong", "Asia/Tokyo", "Asia/Seoul", "Asia/Singapore",
    "Asia/Bangkok", "Asia/Kolkata", "Asia/Dubai", "Europe/London", "Europe/Paris",
    "Europe/Berlin", "Europe/Moscow", "America/New_York", "America/Chicago",
    "America/Denver", "America/Los_Angeles", "America/Sao_Paulo", "Australia/Sydney",
    "Pacific/Auckland", "UTC",
  ];

  function tzStorageKey() {
    return TZ_STORAGE_PREFIX + (SPACE_ID || "default");
  }

  function isValidIanaTimezone(value) {
    const tz = String(value || "").trim();
    if (!tz || tz.length > 64 || /\s/.test(tz)) return false;
    try {
      new Intl.DateTimeFormat("en-US", { timeZone: tz }).format(new Date());
      return true;
    } catch (_) {
      return false;
    }
  }

  function detectBrowserTimezone() {
    try {
      const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
      return isValidIanaTimezone(tz) ? tz : "";
    } catch (_) {
      return "";
    }
  }

  let tzOptionCache = null;

  function timezoneOptions(extra) {
    if (!tzOptionCache) {
      let list = [];
      try {
        if (typeof Intl.supportedValuesOf === "function") list = Intl.supportedValuesOf("timeZone");
      } catch (_) {
        list = [];
      }
      if (!Array.isArray(list) || list.length === 0) list = FALLBACK_TIMEZONES.slice();
      const merged = new Set(list.filter(isValidIanaTimezone));
      for (const tz of FALLBACK_TIMEZONES) merged.add(tz);
      tzOptionCache = Array.from(merged).sort((a, b) => a.localeCompare(b));
    }
    const out = tzOptionCache.slice();
    for (const tz of extra || []) {
      if (isValidIanaTimezone(tz) && !out.includes(String(tz).trim())) out.push(String(tz).trim());
    }
    return out;
  }

  // 读取已保存的新建相册时区偏好：auto（移除存储项）或 manual（有效 IANA 名称）。
  // 存储不可用或已存值无效时返回明确提示，绝不静默改动历史用量或提交空时区。
  function readTzPreference() {
    let raw = null;
    try {
      raw = window.localStorage.getItem(tzStorageKey());
    } catch (_) {
      return { mode: "auto", timezone: "", unavailable: true, error: "浏览器本地存储不可用，本次只能使用自动识别的本机时区，手动选择不会保存。" };
    }
    if (!raw) return { mode: "auto", timezone: "", unavailable: false, error: "" };
    try {
      const parsed = JSON.parse(raw);
      if (parsed && parsed.mode === "manual" && isValidIanaTimezone(parsed.timezone)) {
        return { mode: "manual", timezone: String(parsed.timezone).trim(), unavailable: false, error: "" };
      }
      return { mode: "auto", timezone: "", unavailable: false, error: "已保存的时区偏好无效，已忽略；可重新选择后保存。" };
    } catch (_) {
      return { mode: "auto", timezone: "", unavailable: false, error: "已保存的时区偏好无法读取，已忽略；可重新选择后保存。" };
    }
  }

  function writeTzPreference(mode, timezone) {
    try {
      if (mode === "manual") {
        if (!isValidIanaTimezone(timezone)) return { ok: false, error: "请选择有效的 IANA 时区名称。" };
        window.localStorage.setItem(tzStorageKey(), JSON.stringify({ mode: "manual", timezone: String(timezone).trim() }));
      } else {
        window.localStorage.removeItem(tzStorageKey());
      }
      return { ok: true, error: "" };
    } catch (_) {
      return { ok: false, error: "浏览器本地存储不可用，无法保存时区偏好；本次手动选择仍然有效。" };
    }
  }

  // 按相册时区（R01 的 timezone）用 formatToParts 计算 YYYY-MM-DD；跨日重读以相册时区为准。
  function dateStringInTimeZone(timeZone) {
    const tz = String(timeZone || "").trim();
    if (isValidIanaTimezone(tz)) {
      try {
        const parts = new Intl.DateTimeFormat("en-US", {
          timeZone: tz, year: "numeric", month: "2-digit", day: "2-digit",
        }).formatToParts(new Date());
        const map = {};
        for (const part of parts) if (part.type !== "literal") map[part.type] = part.value;
        if (map.year && map.month && map.day) return `${map.year}-${map.month}-${map.day}`;
      } catch (_) {
        // fall through to browser local date
      }
    }
    return todayString();
  }

  function albumDay(album) {
    const zone = (album && album.detail && album.detail.timezone) || (album && album.timezone) || "";
    if (isValidIanaTimezone(zone)) return dateStringInTimeZone(zone);
    return todayString();
  }

  function formatTime(iso) {
    if (iso == null || iso === "") return "";
    let value = iso;
    if (typeof value === "number") {
      value = value > 0 && value < 1e12 ? value * 1000 : value;
    }
    const t = new Date(value);
    if (Number.isNaN(t.getTime())) return String(iso);
    const pad = (n) => String(n).padStart(2, "0");
    return `${t.getFullYear()}-${pad(t.getMonth() + 1)}-${pad(t.getDate())} ${pad(t.getHours())}:${pad(t.getMinutes())}`;
  }

  function formatRelativeTime(value) {
    if (value == null || value === "") return "";
    let ms = typeof value === "number" ? value : Number(value);
    if (!Number.isFinite(ms) || ms <= 0) {
      const parsed = new Date(value).getTime();
      if (Number.isNaN(parsed)) return String(value);
      ms = parsed;
    } else if (ms < 1e12) {
      ms = ms * 1000;
    }
    const diff = Date.now() - ms;
    if (diff < 60000) return "刚刚";
    const minutes = Math.floor(diff / 60000);
    if (minutes < 60) return `${minutes}分钟前`;
    const hours = Math.floor(minutes / 60);
    if (hours < 24) return `${hours}小时前`;
    const days = Math.floor(hours / 24);
    if (days < 30) return `${days}天前`;
    return formatTime(ms);
  }

  const BINDING_STATUS_LABELS = {
    mounted: "已连接",
    saved_pending: "待下次对话生效",
    offline_waiting: "离线",
    auth_expired: "授权失效",
    mount_failed: "接入失败",
    tools_blocked_by_preset: "预设已拦截工具",
  };

  function bindingStatusLabel(binding) {
    if (binding && binding.status && BINDING_STATUS_LABELS[binding.status]) {
      return BINDING_STATUS_LABELS[binding.status];
    }
    if (binding && binding.online === false) return "离线";
    return (binding && binding.status) || "状态未知";
  }

  function boundSessionHeading(binding) {
    const title = (binding && binding.session_title) || "未命名会话";
    const workspace = (binding && (binding.workspace_label || binding.workspace)) || "";
    return workspace ? `${workspace} · ${title}` : title;
  }

  function formatBytes(n) {
    const size = Number(n) || 0;
    if (size < 1024) return `${size} B`;
    if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KB`;
    return `${(size / 1024 / 1024).toFixed(2)} MB`;
  }

  function shortText(text, max) {
    const s = String(text || "").trim();
    if (s.length <= max) return s;
    return `${s.slice(0, max)}…`;
  }

  // =========================================================================
  // 错误与请求层
  // =========================================================================

  class ApiError extends Error {
    constructor(code, message, status, field) {
      super(message || code || "请求失败");
      this.code = code || "error";
      this.status = Number(status) || 0;
      this.field = field || "";
    }
  }

  const ERROR_TEXT = {
    manage_session_required: "连接已过期，请重新从 DSH 设置 → TokiLife 打开相册中心。",
    manage_csrf_rejected: "会话凭证已更新，请刷新当前页面后重试。",
    manage_origin_rejected: "请求来源未通过校验，请从本机相册中心页面重试。",
    network_error: "无法连接到本地相册服务，请确认 TokiLife 正在运行。",
    core_management_unavailable: "本地相册服务暂时不可用，请稍后重试。",
    pending_operation_exists: "还有一步操作没有确认完成，请先处理上方提示后再继续。",
    pending_store_unavailable: "读取未确认操作的状态失败，请刷新重试；当前内容已为你保留。",
    invalid_response: "本地相册服务响应不完整，请刷新或重试。",
    key_conflict: "这次提交的内容和之前不一致，请刷新后重新操作。",
    precondition_required: "版本信息还没有准备好，请刷新后重试。",
    revision_conflict: "内容已被其他操作更新，请刷新最新内容后再试。",
    confirmation_required: "开启自动补图或提高额度前，需要先确认费用。",
    api_key_required: "请先在「系统设置 → 生图服务」里保存火山方舟 ARK API Key，再开启自动补图。",
    settings_unavailable: "本地设置读不出来，请检查文件夹权限。",
    invalid_argument: "填写内容有误，请检查后重试",
    payload_too_large: "上传的内容超过大小限制。",
    not_found: "没有找到目标内容，可能已被移除。",
    host_handoff_timeout: "DSH 没有及时响应，请确认 DSH 正在运行后重试。",
    host_handoff_unavailable: "聊天接入服务暂时不可用，请稍后重试。",
    authorization_not_ready: "聊天权限状态还没有准备好，请刷新后重试。",
    studio_unavailable: "生图工坊没有成功启动，请稍后重试或检查本地设置。",
    legacy_album_busy: "已有旧版相册正在导入，请稍候。",
    legacy_album_apply_failed: "旧版相册导入失败，请查看预览详情或稍后重试。",
  };

  function makeError(status, data) {
    const err = data && typeof data.error === "object" && data.error ? data.error : {};
    let code = err.code || (data && data.error_code) || "";
    let message = err.reason || err.message || (data && (data.message || data.detail)) || "";
    const field = err.field || "";
    if (typeof (data && data.error) === "string") {
      if (!message) message = data.error;
      if (!code) code = "studio_error";
    }
    if (!code && data && typeof data.error === "string") {
      code = "studio_error";
      if (!message) message = data.error;
    }
    if (!code) code = status ? `http_${status}` : "error";
    if (!message) message = ERROR_TEXT[code] || "";
    if (!message) message = `请求失败（HTTP ${status || "?"}）`;
    else if (ERROR_TEXT[code] && code !== "invalid_argument" && !message.includes(ERROR_TEXT[code])) {
      message = `${ERROR_TEXT[code]}（${message}）`;
    } else if (ERROR_TEXT[code] && code === "invalid_argument") {
      message = `${ERROR_TEXT[code]}${message ? `：${message}` : ""}`;
    }
    return new ApiError(code, message, status, field);
  }

  async function readResponseJSON(resp) {
    const text = await resp.text();
    if (!text) return {};
    try {
      return JSON.parse(text);
    } catch (_) {
      return { raw: text };
    }
  }

  function createAbortController() {
    try {
      if (typeof AbortController === "function") return new AbortController();
    } catch (_) {
      // ignore
    }
    return null;
  }

  function abortController(ac) {
    if (!ac) return;
    try { ac.abort(); } catch (_) { /* ignore */ }
  }

  function isAbortError(err, signal) {
    return Boolean((err && (err.name === "AbortError" || err.code === "ABORT_ERR")) || (signal && signal.aborted));
  }

  async function requestJSON(base, path, opts = {}) {
    const method = (opts.method || "GET").toUpperCase();
    const headers = Object.assign({ Accept: "application/json" }, opts.headers || {});
    let body;
    if (opts.form) {
      body = opts.form;
    } else if (typeof opts.rawBody === "string") {
      headers["Content-Type"] = "application/json";
      body = opts.rawBody;
    } else if (opts.body !== undefined) {
      headers["Content-Type"] = "application/json";
      body = JSON.stringify(opts.body);
    }
    if (method !== "GET" && method !== "HEAD") {
      headers["X-Tokilife-CSRF"] = CSRF;
      if (opts.idempotencyKey) headers["Idempotency-Key"] = opts.idempotencyKey;
    }
    if (opts.ifMatch) headers["If-Match"] = opts.ifMatch;
    // 仅允许幂等读请求或显式标记 abortable 的只读查询透传 AbortSignal，严禁中止非幂等写操作。
    const canAbort = method === "GET" || method === "HEAD" || opts.abortable === true;
    const signal = canAbort && opts.signal ? opts.signal : undefined;
    const fetchOpts = {
      method,
      headers,
      body,
      credentials: "same-origin",
      cache: "no-store",
    };
    if (signal) fetchOpts.signal = signal;
    let resp;
    try {
      resp = await fetch(base + path, fetchOpts);
    } catch (err) {
      if (isAbortError(err, signal)) throw err;
      setOnline(false, "无法连接本地相册服务");
      throw new ApiError("network_error", ERROR_TEXT.network_error, 0);
    }
    setOnline(true, "");
    const data = await readResponseJSON(resp);
    if (!resp.ok || data.ok === false) {
      throw makeError(resp.status, data);
    }
    return { data, resp };
  }

  const apiJSON = (path, opts) => requestJSON(API_BASE, path, opts);
  function studioPublicURL(url) {
    const u = String(url || "");
    if (!u) return "";
    if (u.startsWith("/api/")) return STUDIO_BASE + u;
    if (u.startsWith("/static/")) return STUDIO_BASE + "/canvas/" + u.slice(8);
    return u;
  }

  // =========================================================================
  // SHA-256（优先 WebCrypto，降级纯 JS 实现）
  // =========================================================================

  function sha256Fallback(bytes) {
    const K = [
      0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
      0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
      0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
      0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
      0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
      0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
      0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
      0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
    ];
    const H = [0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19];
    const l = bytes.length;
    const total = ((l + 9 + 63) >> 6) << 6;
    const buf = new Uint8Array(total);
    buf.set(bytes);
    buf[l] = 0x80;
    const bitLen = l * 8;
    buf[total - 4] = (bitLen >>> 24) & 0xff;
    buf[total - 3] = (bitLen >>> 16) & 0xff;
    buf[total - 2] = (bitLen >>> 8) & 0xff;
    buf[total - 1] = bitLen & 0xff;
    const w = new Uint32Array(64);
    const rotr = (x, n) => (x >>> n) | (x << (32 - n));
    for (let off = 0; off < total; off += 64) {
      for (let i = 0; i < 16; i++) {
        w[i] = (buf[off + i * 4] << 24) | (buf[off + i * 4 + 1] << 16) | (buf[off + i * 4 + 2] << 8) | buf[off + i * 4 + 3];
      }
      for (let i = 16; i < 64; i++) {
        const s0 = rotr(w[i - 15], 7) ^ rotr(w[i - 15], 18) ^ (w[i - 15] >>> 3);
        const s1 = rotr(w[i - 2], 17) ^ rotr(w[i - 2], 19) ^ (w[i - 2] >>> 10);
        w[i] = (w[i - 16] + s0 + w[i - 7] + s1) >>> 0;
      }
      let [a, b, c, d, e, f, g, h] = H;
      for (let i = 0; i < 64; i++) {
        const S1 = rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25);
        const ch = (e & f) ^ (~e & g);
        const t1 = (h + S1 + ch + K[i] + w[i]) >>> 0;
        const S0 = rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22);
        const maj = (a & b) ^ (a & c) ^ (b & c);
        const t2 = (S0 + maj) >>> 0;
        h = g; g = f; f = e; e = (d + t1) >>> 0;
        d = c; c = b; b = a; a = (t1 + t2) >>> 0;
      }
      H[0] = (H[0] + a) >>> 0; H[1] = (H[1] + b) >>> 0; H[2] = (H[2] + c) >>> 0; H[3] = (H[3] + d) >>> 0;
      H[4] = (H[4] + e) >>> 0; H[5] = (H[5] + f) >>> 0; H[6] = (H[6] + g) >>> 0; H[7] = (H[7] + h) >>> 0;
    }
    return H.map((x) => x.toString(16).padStart(8, "0")).join("");
  }

  async function sha256Hex(arrayBuffer) {
    const bytes = new Uint8Array(arrayBuffer);
    if (window.crypto && window.crypto.subtle) {
      try {
        const digest = await window.crypto.subtle.digest("SHA-256", arrayBuffer);
        return Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, "0")).join("");
      } catch (_) {
        // fall through to the pure JS implementation
      }
    }
    return sha256Fallback(bytes);
  }

  // =========================================================================
  // 全局状态
  // =========================================================================

  const ONBOARDING_OPEN_KEY = "tokilife.manage.onboardingOpen";

  function readOnboardingOpenPref() {
    try {
      return window.localStorage && window.localStorage.getItem(ONBOARDING_OPEN_KEY) === "open";
    } catch (_) {
      return false;
    }
  }

  function writeOnboardingOpenPref(open) {
    try {
      if (!window.localStorage) return;
      if (open) window.localStorage.setItem(ONBOARDING_OPEN_KEY, "open");
      else window.localStorage.setItem(ONBOARDING_OPEN_KEY, "closed");
    } catch (_) {
      // storage unavailable
    }
  }

  const COVER_EXCLUDED_SUMMARY_RE = /(?:第一人称|空镜|无人|空房间|空沙发|空桌|被子|枕头|风景|窗外|桌面静物|餐具|食物|杯子特写|\bpov\b|first[_\s-]?person|empty\s+room|no\s+person|quilt|blanket)/i;
  const COVER_PORTRAIT_SUMMARY_RE = /(?:自拍|对镜|女孩|少女|女生|男孩|少年|角色|人物|出镜|半身|全身|肖像|正脸|侧脸|微笑|看向镜头|试穿|穿搭|人像|\bselfie\b|\bportrait\b|\bmirror\b|\bgirl\b|\bboy\b|\bcharacter\b|\bperson\b|\btry[_\s-]?on\b|\boutfit\b)/i;

  function classifyCoverCandidate(photo) {
    if (!photo || !photo.photoUrl) return "excluded";
    const view = String(photo.view || "").toLowerCase();
    const scene = String(photo.scene_tag || "").toLowerCase();
    const tags = Array.isArray(photo.tags) ? photo.tags.map((t) => String(t).toLowerCase()) : [];
    const matched = Array.isArray(photo.matched) ? photo.matched.map((m) => String(m).toLowerCase()) : [];
    const summary = String(photo.visual_summary || "");

    const isExplicitExcluded =
      view === "pov" ||
      view === "first_person" ||
      view === "first-person" ||
      scene.includes("empty") ||
      scene.includes("空镜") ||
      tags.some((t) => t === "pov" || t === "first_person" || t === "first-person" || t === "empty" || t === "空镜") ||
      matched.some((m) => m === "view:pov" || m === "view:first_person" || m === "view:first-person" || m === "scene:empty") ||
      COVER_EXCLUDED_SUMMARY_RE.test(summary);
    if (isExplicitExcluded) return "excluded";

    const isExplicitPortrait =
      view === "selfie" ||
      view === "mirror" ||
      matched.some((m) => m === "view:selfie" || m === "view:mirror") ||
      tags.some((t) => t === "selfie" || t === "mirror" || t === "portrait" || t === "自拍" || t === "对镜" || t === "人像") ||
      COVER_PORTRAIT_SUMMARY_RE.test(summary);
    if (isExplicitPortrait) return "portrait";

    return "unknown";
  }

  function isPovOrEmptyPhoto(photo) {
    return classifyCoverCandidate(photo) === "excluded";
  }

  function pickAlbumCover(album) {
    if (!album) return undefined;
    const version = album.coverVersion;
    if (version) return {
      version_id: version,
      photoUrl: `/manage/api/albums/${encodeURIComponent(album.albumId)}/photos/${encodeURIComponent(version)}/media`,
    };
    const outfitItems = album.outfitLane && Array.isArray(album.outfitLane.items) ? album.outfitLane.items : [];
    const baseTryOnItems = !album.hasActiveFilters && Array.isArray(album.tryOnPhotos) ? album.tryOnPhotos : [];
    const baseDailyItems = !album.hasActiveFilters && Array.isArray(album.dailyPhotos) ? album.dailyPhotos : [];

    // 1. 形象/试穿主图：明确人像优先，其次未知（均排除明确 POV/空镜）
    const primaryPools = [outfitItems, baseTryOnItems];
    for (const pool of primaryPools) {
      const hit = pool.find((item) => classifyCoverCandidate(item) === "portrait");
      if (hit) return hit;
    }
    for (const pool of primaryPools) {
      const hit = pool.find((item) => classifyCoverCandidate(item) === "unknown");
      if (hit) return hit;
    }
    // 2. 日常照片：明确本人出镜优先（未知候选不得抢在明确人像之前）
    const dailyPortrait = baseDailyItems.find((item) => classifyCoverCandidate(item) === "portrait");
    if (dailyPortrait) return dailyPortrait;
    const dailyUnknown = baseDailyItems.find((item) => classifyCoverCandidate(item) === "unknown");
    if (dailyUnknown) return dailyUnknown;
    // 3. 兜底：保留已有非排除封面或任意首图
    if (album.cover && album.cover.photoUrl && !isPovOrEmptyPhoto(album.cover)) return album.cover;
    return baseDailyItems[0] || outfitItems[0] || baseTryOnItems[0] || (album.cover && album.cover.photoUrl ? album.cover : undefined);
  }

  function renderLoadingInline(text) {
    return `<span class="tk-loading-inline" role="status" aria-live="polite"><span class="tk-spinner" aria-hidden="true"></span><span>${escapeHtml(text)}</span></span>`;
  }

  function renderSkeletonCards(count, kind) {
    const mediaCls = kind === "photo" ? "tk-skeleton tk-skeleton-media is-photo" : kind === "tryon" ? "tk-skeleton tk-skeleton-media is-tryon" : "tk-skeleton tk-skeleton-media";
    const gridCls = kind === "tryon" ? "tk-skeleton-grid is-tryon" : "tk-skeleton-grid";
    const items = [];
    for (let i = 0; i < count; i++) {
      items.push(`
        <div class="tk-skeleton-card" aria-hidden="true">
          <div class="${mediaCls}"></div>
          <div class="tk-skeleton-body">
            <div class="tk-skeleton tk-skeleton-line w-80"></div>
            <div class="tk-skeleton tk-skeleton-line w-40"></div>
          </div>
        </div>
      `);
    }
    return `<div class="${gridCls}" role="status" aria-label="正在加载">${items.join("")}</div>`;
  }

  const state = {
    activeNav: "albums",
    booted: false,
    loading: true,
    bootError: "",
    me: null,
    chars: [],
    albums: [],
    selectedAlbumId: "",
    albumDetailOpen: false,
    detailTab: "album",
    photoPurpose: "all",
    photoHistory: "any",
    photoSceneTag: "",
    photoView: "",
    photoFilter: "all",
    searchKeyword: "",
    bindingsCount: 0,
    pending: null,
    pendingBusy: false,
    pendingError: "",
    // 授权缓存：albumId -> { granted, scopes }
    authzCache: {},
    access: { albumId: "", tier: "read", tierDirty: false, confirmTier: "", confirmAction: null, status: null, loading: false, error: "", busy: false, message: "", messageKind: "ok", copyMessage: "", copyKind: "ok", copySeq: 0, tierPanelOverride: null },
    sessions: { limit: 5, data: null, loading: false, error: "", busy: "", searchQuery: "", reqSeq: 0, abort: null },
    settings: { data: null, loading: false, error: "", keyDraft: "", keyEditing: false, keyBusy: false, keyMessage: "", keyMessageKind: "ok", genBaseUrlDraft: "", genModelDraft: "", genDraftDirty: false, genTestBusy: false, genTestResult: null },
    policy: { albumId: "", day: "", etag: "", detail: null, draft: null, base: null, loading: false, error: "", saving: false, message: "", messageKind: "ok", confirm: null },
    legacy: { status: null, statusError: "", probe: null, dismissed: false, preview: null, previewCharacter: "", previewBusy: false, previewSeq: 0, previewAbort: null, previewConsumed: false, applying: false, modalOpen: false, error: "", result: null },
    studio: { loading: false, canvas: null, savingKey: "", saveError: "", boundAlbumId: null },
    create: { existing: "__new__", name: "", mode: "standalone", busy: false, error: "" },
    importDraft: { file: null, previewUrl: "", desc: "", busy: false, error: "", fileName: "", size: 0, sha256: "", key: "" },
    exportPack: { busyAlbumId: "" },
    packPreview: { open: false, file: null, targetAlbumId: "", busy: false, progressPhase: "", uploadPercent: null, error: "", result: null, seq: 0, previewId: "", mode: "new", displayName: "", idempotencyKey: "", importing: false, resuming: false, importSeq: 0, importResult: null },
    lightbox: { albumId: "", item: null, src: "", busy: false, error: "" },
    online: null,
    system: {
      loaded: false,
      statusLoading: false,
      refpack: null,
      refpackError: "",
      refpackBusy: "",
      refpackMessage: "",
      refpackMessageKind: "ok",
      refpackPollTimer: 0,
      refpackSeq: 0,
      refpackWriteEpoch: 0,
      refpackWriteInFlight: false,
      refpackPollGen: 0,
      refpackStatusPromise: null,
      tzMode: "auto",
      tzManual: "",
      tzSessionOverride: null,
      tzMessage: "",
      tzMessageKind: "ok",
      tzMessageFor: "",
    },
    onboardingOpen: readOnboardingOpenPref(),
    readyGuideOpen: false,
    guide: null,
    tourActive: false,
    tourIndex: 0,
    toastTimer: 0,
  };

  // =========================================================================
  // Toast 与弹窗
  // =========================================================================

  // 在线状态来自真实请求结果：任何接口返回即视为在线，网络失败才显示断开；初始为“正在检查”。
  function setOnline(ok, detail) {
    state.online = ok;
    const pill = $("authStatusBtn");
    const label = $("authStatusLabel");
    if (pill) {
      pill.classList.toggle("is-verified", ok === true);
      pill.classList.toggle("is-unverified", ok === false);
      pill.title = ok === true ? "已连接本地相册服务" : ok === false ? (detail || "无法连接本地相册服务") + "，点击重新连接" : "正在读取本地服务状态";
      if (pill.tagName === "BUTTON") pill.disabled = ok === true;
    }
    if (label) label.textContent = ok === true ? "已连接" : ok === false ? "未连接" : "正在检查";
  }

  function showToast(message, kind) {
    const el = $("toast");
    if (!el) return;
    const normalized = kind === "error" || kind === "warn" || kind === "info" ? kind : "ok";
    el.textContent = message;
    el.hidden = false;
    el.classList.remove("ok", "warn", "error", "info", "hidden");
    el.classList.add(normalized);
    el.setAttribute("role", normalized === "error" ? "alert" : "status");
    el.setAttribute("aria-live", normalized === "error" ? "assertive" : "polite");
    window.clearTimeout(state.toastTimer);
    state.toastTimer = window.setTimeout(() => {
      el.classList.add("hidden");
      el.hidden = true;
    }, 3800);
  }

  const openModals = new Set();

  function openModal(id) {
    openModals.add(id);
    const el = $(id);
    if (el) el.classList.remove("hidden");
  }

  function closeModal(id) {
    openModals.delete(id);
    if (id === "importPhotoModal") {
      resetImportDraft();
      renderImportModal();
    }
    const el = $(id);
    if (el) el.classList.add("hidden");
  }

  // =========================================================================
  // 初始化装载（真实接口）
  // =========================================================================

  async function loadSettingsData() {
    state.settings.loading = true;
    try {
      const { data } = await apiJSON("/settings");
      state.settings.data = data;
      state.settings.error = "";
      if (!state.settings.genDraftDirty && data && data.generation) {
        state.settings.genBaseUrlDraft = String(data.generation.base_url || "");
        state.settings.genModelDraft = String(data.generation.model || "");
      }
    } catch (err) {
      state.settings.error = err.message;
    }
    state.settings.loading = false;
  }

  async function loadLegacyUpgradeStatus() {
    try {
      const { data } = await apiJSON("/legacy-album/status");
      state.legacy.status = data;
      state.legacy.statusError = "";
    } catch (_) {
      state.legacy.status = null;
      state.legacy.statusError = "";
    }
  }

  async function loadMe() {
    const { data } = await apiJSON("/me");
    // "pending" must always be present (object or null): a response without it
    // cannot prove whether a previous write is still pending, so treat it as a
    // failed load and keep new writes blocked until a reload succeeds.
    if (!data || typeof data !== "object" || !Object.prototype.hasOwnProperty.call(data, "pending")) {
      throw new ApiError("invalid_response", "本地相册服务响应不完整，请刷新或重试。", 502);
    }
    state.me = data;
    state.chars = Array.isArray(data.characters) ? data.characters : [];
    state.bindingsCount = Number(data.bindings && data.bindings.count) || 0;
    state.pending = data.pending || null;
    syncAlbumsFromChars();
  }

  function makePhotoLane() {
    return { items: [], loaded: false, loading: false, error: "", nextCursor: "", request: null, queryKey: "", match: "", visibleCount: 0 };
  }

  function ensureAlbumLanes(alb) {
    if (!alb.lanes) {
      alb.lanes = { daily: makePhotoLane(), try_on: makePhotoLane() };
    } else {
      if (!alb.lanes.daily) alb.lanes.daily = makePhotoLane();
      if (!alb.lanes.try_on) alb.lanes.try_on = makePhotoLane();
      if (!alb.lanes.reference) alb.lanes.reference = makePhotoLane();
    }
    return alb.lanes;
  }

  function makeQueryKey(albumId, purpose, query) {
    return JSON.stringify({
      albumId: albumId || "",
      purpose: purpose || "",
      history: (query && query.history) || "any",
      sceneTag: (query && query.sceneTag) || "",
      view: (query && query.view) || "",
      keyword: (query && query.keyword) || "",
    });
  }

  function currentAlbumQuery(alb) {
    return {
      history: alb.searchedHistory || "any",
      sceneTag: alb.searchedSceneTag || "",
      view: alb.searchedView || "",
      keyword: alb.searchedKeyword || "",
    };
  }

  function hasFiltersForQuery(query) {
    return Boolean(query && (query.keyword || query.sceneTag || query.view || (query.history && query.history !== "any")));
  }

  function isLaneCurrent(alb, purpose, query = currentAlbumQuery(alb)) {
    const lanes = ensureAlbumLanes(alb);
    const lane = lanes[purpose];
    if (!lane) return false;
    return Boolean(lane.loaded && lane.queryKey === makeQueryKey(alb.albumId, purpose, query));
  }

  const BASE_PHOTO_QUERY = { history: "any", sceneTag: "", view: "", keyword: "" };

  function outfitQueryKey(albumId) {
    return makeQueryKey(albumId, "try_on", BASE_PHOTO_QUERY);
  }

  function ensureAlbumOutfitLane(alb) {
    if (!alb.outfitLane) alb.outfitLane = makePhotoLane();
    return alb.outfitLane;
  }

  function ensureAlbumBaseState(alb) {
    if (!alb.baseLoaded) alb.baseLoaded = { daily: false, try_on: false, reference: false };
    else if (alb.baseLoaded.reference === undefined) alb.baseLoaded.reference = false;
    if (!alb.baseCounts) alb.baseCounts = { daily: 0, try_on: 0, reference: 0 };
    else if (alb.baseCounts.reference === undefined) alb.baseCounts.reference = 0;
  }

  function mergeAlbumPhotos(alb) {
    const lanes = ensureAlbumLanes(alb);
    ensureAlbumBaseState(alb);
    const query = currentAlbumQuery(alb);
    const dailyKey = makeQueryKey(alb.albumId, "daily", query);
    const tryOnKey = makeQueryKey(alb.albumId, "try_on", query);
    const refKey = makeQueryKey(alb.albumId, "reference", query);
    const dailyMatches = lanes.daily.queryKey === dailyKey;
    const tryOnMatches = lanes.try_on.queryKey === tryOnKey;
    const refMatches = lanes.reference.queryKey === refKey;
    const dailyItems = dailyMatches ? lanes.daily.items : [];
    const tryOnItems = tryOnMatches ? lanes.try_on.items : [];
    const refItems = refMatches ? lanes.reference.items : [];

    const seen = new Set();
    const merged = [];
    for (const item of dailyItems) {
      const vid = item.version_id || "";
      if (vid && seen.has(vid)) continue;
      if (vid) seen.add(vid);
      merged.push(item);
    }
    for (const item of tryOnItems) {
      const vid = item.version_id || "";
      if (vid && seen.has(vid)) continue;
      if (vid) seen.add(vid);
      merged.push(item);
    }
    for (const item of refItems) {
      const vid = item.version_id || "";
      if (vid && seen.has(vid)) continue;
      if (vid) seen.add(vid);
      merged.push(item);
    }
    alb.allMergedPhotos = merged;
    alb.dailyPhotos = dailyItems.slice();
    alb.tryOnPhotos = tryOnItems.slice();
    alb.referencePhotos = refItems.slice();
    alb.dailyError = dailyMatches ? lanes.daily.error : "";
    alb.tryOnError = tryOnMatches ? lanes.try_on.error : "";
    alb.referenceError = refMatches ? lanes.reference.error : "";
    alb.dailyNextCursor = dailyMatches ? lanes.daily.nextCursor : "";
    alb.tryOnNextCursor = tryOnMatches ? lanes.try_on.nextCursor : "";
    alb.referenceNextCursor = refMatches ? lanes.reference.nextCursor : "";
    alb.dailyLoaded = dailyMatches && lanes.daily.loaded;
    alb.tryOnLoaded = tryOnMatches && lanes.try_on.loaded;
    alb.referenceLoaded = refMatches && lanes.reference.loaded;
    alb.dailyLoading = dailyMatches && lanes.daily.loading;
    alb.tryOnLoading = tryOnMatches && lanes.try_on.loading;
    alb.referenceLoading = refMatches && lanes.reference.loading;

    const activePurpose = alb.activePurpose || "all";
    if (activePurpose === "daily") {
      alb.photos = alb.dailyPhotos;
      alb.nextCursor = alb.dailyNextCursor;
      alb.photosError = alb.dailyError;
    } else if (activePurpose === "try_on") {
      alb.photos = alb.tryOnPhotos;
      alb.nextCursor = alb.tryOnNextCursor;
      alb.photosError = alb.tryOnError;
    } else if (activePurpose === "reference") {
      alb.photos = alb.referencePhotos;
      alb.nextCursor = alb.referenceNextCursor;
      alb.photosError = alb.referenceError;
    } else {
      alb.photos = merged;
      alb.nextCursor = alb.dailyNextCursor || alb.tryOnNextCursor || alb.referenceNextCursor || "";
      alb.photosError = [alb.dailyError, alb.tryOnError, alb.referenceError].filter(Boolean).join("；");
    }
    alb.photosLoaded = alb.dailyLoaded || alb.tryOnLoaded || alb.referenceLoaded;
    alb.photosLoading = alb.dailyLoading || alb.tryOnLoading || alb.referenceLoading;

    const dailyVis = dailyMatches ? Number(lanes.daily.visibleCount) || 0 : 0;
    const tryOnVis = tryOnMatches ? Number(lanes.try_on.visibleCount) || 0 : 0;
    const vis = Math.max(dailyVis, tryOnVis);
    if (!alb.hasActiveFilters) {
      if (vis > 0) alb.visibleCount = vis;
      else if (alb.dailyLoaded && alb.tryOnLoaded && !alb.dailyLoading && !alb.tryOnLoading) alb.visibleCount = dailyItems.length + tryOnItems.length;
    }

    if (!alb.hasActiveFilters) {
      alb.cover = pickAlbumCover(alb);
    } else if (!alb.cover) {
      alb.cover = pickAlbumCover(alb);
    }
  }

  function syncAlbumsFromChars() {
    const prev = new Map(state.albums.map((a) => [a.albumId, a]));
    const next = [];
    for (const c of state.chars) {
      const albumId = c.album_id || "";
      if (!albumId) continue;
      let alb = prev.get(albumId);
      if (!alb) {
        alb = {
          albumId,
          characterId: c.character_id,
          characterName: c.display_name || c.character_id,
          mode: c.mode || "",
          timezone: c.timezone || "",
          albumRevision: Number(c.album_revision) || 0,
          detail: null,
          etag: "",
          detailError: "",
          detailReqSeq: 0,
          detailAbort: null,
          photos: [],
          allMergedPhotos: [],
          dailyPhotos: [],
          tryOnPhotos: [],
          referencePhotos: [],
          baseLoaded: { daily: false, try_on: false, reference: false },
          baseCounts: { daily: 0, try_on: 0, reference: 0 },
          dailyError: "",
          tryOnError: "",
          referenceError: "",
          dailyNextCursor: "",
          tryOnNextCursor: "",
          referenceNextCursor: "",
          dailyLoaded: false,
          tryOnLoaded: false,
          referenceLoaded: false,
          dailyLoading: false,
          tryOnLoading: false,
          referenceLoading: false,
          lanes: { daily: makePhotoLane(), try_on: makePhotoLane(), reference: makePhotoLane() },
          outfitLane: makePhotoLane(),
          mutationSeq: 0,
          activePurpose: "all",
          hasActiveFilters: false,
          photosLoaded: false,
          photosLoading: false,
          photosError: "",
          nextCursor: "",
          visibleCount: 0,
          searchedKeyword: "",
          searchedHistory: "any",
          searchedSceneTag: "",
          searchedView: "",
        };
      } else {
        alb.characterId = c.character_id;
        alb.characterName = c.display_name || alb.characterName;
        alb.mode = c.mode || alb.mode;
        alb.timezone = c.timezone || alb.timezone;
        alb.albumRevision = Number(c.album_revision) || alb.albumRevision;
        ensureAlbumLanes(alb);
      }
      if (alb.coverVersion !== c.cover_version_id) alb.cover = null;
      alb.coverVersion = c.cover_version_id;
      next.push(alb);
    }
    state.albums = next;
    if (state.selectedAlbumId && !next.some((a) => a.albumId === state.selectedAlbumId)) {
      state.selectedAlbumId = "";
      state.albumDetailOpen = false;
    }
    if (!state.selectedAlbumId && next.length > 0) state.selectedAlbumId = next[0].albumId;
    if (!state.access.albumId || !next.some((a) => a.albumId === state.access.albumId)) state.access.albumId = state.selectedAlbumId || (next[0] && next[0].albumId) || "";
    if (!state.policy.albumId || !next.some((a) => a.albumId === state.policy.albumId)) {
      state.policy.albumId = state.selectedAlbumId || (next[0] && next[0].albumId) || "";
      state.policy.detail = null;
      state.policy.etag = "";
      state.policy.draft = null;
    }
  }

  function getAlbum(albumId) {
    return state.albums.find((a) => a.albumId === albumId) || null;
  }

  function getSelectedAlbum() {
    return getAlbum(state.selectedAlbumId) || state.albums[0] || null;
  }

  function bumpAlbumDetailSeq(album) {
    if (!album) return 0;
    album.detailReqSeq = (Number(album.detailReqSeq) || 0) + 1;
    if (album.detailAbort) {
      abortController(album.detailAbort);
      album.detailAbort = null;
    }
    return album.detailReqSeq;
  }

  function abortAllAlbumDetailReads() {
    for (const alb of state.albums) {
      if (alb && alb.detailAbort) {
        bumpAlbumDetailSeq(alb);
        alb.detailLoading = false;
      }
    }
  }

  async function loadAlbumDetail(album, day) {
    if (!album) return;
    const seq = bumpAlbumDetailSeq(album);
    const ac = createAbortController();
    album.detailAbort = ac;
    album.detailLoading = true;
    try {
      const useDay = day || albumDay(album);
      const { data, resp } = await apiJSON(
        `/characters/${encodeURIComponent(album.characterId)}/album?day=${encodeURIComponent(useDay)}`,
        ac ? { signal: ac.signal } : {}
      );
      if (seq !== album.detailReqSeq || getAlbum(album.albumId) !== album) return;
      album.detail = data.data || data;
      album.etag = resp.headers.get("ETag") || "";
      album.detailError = "";
      album.day = useDay;
      // R04：用量日期按 R01 返回的相册时区计算；若与列表时区算出的日期不同，按最新时区重读一次。
      if (!day && isValidIanaTimezone(album.detail && album.detail.timezone)) {
        const zoned = albumDay(album);
        if (zoned !== useDay) {
          album.detailLoading = false;
          if (album.detailAbort === ac) album.detailAbort = null;
          await loadAlbumDetail(album, zoned);
          return;
        }
      }
    } catch (err) {
      if (seq !== album.detailReqSeq || getAlbum(album.albumId) !== album) return;
      if (isAbortError(err, ac ? ac.signal : null)) {
        album.detailLoading = false;
        if (album.detailAbort === ac) album.detailAbort = null;
        return;
      }
      album.detailError = err.message;
    }
    if (seq === album.detailReqSeq && getAlbum(album.albumId) === album) {
      album.detailLoading = false;
      if (album.detailAbort === ac) album.detailAbort = null;
    }
  }

  function isReferencePhoto(photo) {
    if (!photo || typeof photo !== "object") return false;
    if (photo.purpose === "reference") return true;
    if (typeof photo.reference_kind === "string" && photo.reference_kind.trim()) return true;
    const sceneTag = typeof photo.scene_tag === "string" ? photo.scene_tag.trim().toLowerCase() : "";
    if (sceneTag === "portrait_anchor" || sceneTag === "fullbody_transparent") return true;
    if (Array.isArray(photo.tags) && photo.tags.some((t) => {
      const low = String(t || "").trim().toLowerCase();
      return low === "portrait_anchor" || low === "fullbody_transparent";
    })) return true;
    const summary = typeof photo.visual_summary === "string" ? photo.visual_summary.trim() : "";
    if (!summary) return false;
    const lower = summary.toLowerCase();
    if (lower.includes("portrait_anchor") || lower.includes("fullbody_transparent")) return true;
    return summary.startsWith("正脸锚图") || summary.startsWith("全身透明立绘");
  }

  function buildSearchPayload(purpose, query, cursor) {
    if (purpose === "reference") {
      const payload = { projection: "album_references", limit: 10 };
      if (cursor) payload.cursor = cursor;
      return payload;
    }
    const payload = { purpose, limit: 10 };
    if (query.history && query.history !== "any") payload.history = query.history;
    const must = {};
    if (query.keyword) {
      const kws = query.keyword.split(/\s+/).filter(Boolean).slice(0, 8);
      if (kws.length) must.keywords = kws;
    }
    if (query.sceneTag) must.scene_tag = query.sceneTag;
    if (query.view && ["mirror", "selfie", "pov"].includes(query.view)) must.view = query.view;
    if (Object.keys(must).length > 0) payload.must = must;
    if (cursor) payload.cursor = cursor;
    return payload;
  }

  async function searchAlbumLane(album, purpose, query, opts = {}) {
    const lanes = ensureAlbumLanes(album);
    ensureAlbumBaseState(album);
    const lane = lanes[purpose];
    if (!lane) return;
    const queryKey = makeQueryKey(album.albumId, purpose, query);
    if (opts.append && (lane.loading || !lane.nextCursor || lane.queryKey !== queryKey)) return;
    const request = Symbol();
    const startMutationSeq = album.mutationSeq || 0;
    lane.request = request;
    lane.loading = true;
    lane.error = "";
    if (!opts.append) {
      if (lane.queryKey !== queryKey) {
        lane.items = [];
        lane.nextCursor = "";
        lane.loaded = false;
        lane.visibleCount = 0;
        lane.match = "";
      }
      lane.queryKey = queryKey;
    }
    mergeAlbumPhotos(album);
    try {
      let cursor = opts.append ? lane.nextCursor : "";
      let accumulated = opts.append ? lane.items.slice() : [];
      const seenCursors = new Set();
      const seenVersions = new Set(accumulated.map((x) => x.version_id).filter(Boolean));
      const isBaseQuery = !hasFiltersForQuery(query);
      for (let page = 0; page < 10; page++) {
        seenCursors.add(cursor);
        const payload = buildSearchPayload(purpose, query, cursor);
        const { data } = await apiJSON(`/albums/${encodeURIComponent(album.albumId)}/photos/search`, {
          method: "POST",
          body: payload,
        });
        if (lane.request !== request || (album.mutationSeq || 0) !== startMutationSeq) return;
        const result = data.data || {};
        if (purpose === "reference" && result.projection !== "album_references") {
          lane.items = [];
          lane.visibleCount = 0;
          lane.match = "";
          lane.loaded = true;
          lane.nextCursor = "";
          if (isBaseQuery) {
            album.baseLoaded.reference = true;
            album.baseCounts.reference = 0;
          }
          mergeAlbumPhotos(album);
          break;
        }
        const items = Array.isArray(result.items) ? result.items : [];
        for (const it of items) {
          if (purpose !== "reference" && isReferencePhoto(it)) continue;
          if (purpose === "reference" && !isBaseQuery) {
            if (query.history && query.history !== "any" && query.history === "shared") continue;
            if (query.view) continue;
            if (query.sceneTag && it.scene_tag !== query.sceneTag) continue;
            if (query.keyword) {
              const hay = String(it.visual_summary || "").toLowerCase();
              const kws = query.keyword.toLowerCase().split(/\s+/).filter(Boolean);
              if (!kws.every((k) => hay.includes(k))) continue;
            }
          }
          const vid = it.version_id || "";
          if (vid && seenVersions.has(vid)) continue;
          if (vid) seenVersions.add(vid);
          accumulated.push({
            ...it,
            purpose: purpose === "reference" || isReferencePhoto(it) ? "reference" : (it.purpose || purpose),
            photoUrl: `/manage/api/albums/${encodeURIComponent(album.albumId)}/photos/${encodeURIComponent(vid)}/media`,
          });
        }
        lane.items = accumulated;
        lane.visibleCount = Number(result.visible_count) || accumulated.length;
        lane.match = result.match || "";
        lane.loaded = true;
        if (isBaseQuery) {
          album.baseLoaded[purpose] = true;
          album.baseCounts[purpose] = accumulated.length;
        }
        cursor = result.next_cursor || "";
        lane.nextCursor = cursor;
        if (isBaseQuery && purpose === "try_on") {
          const outfit = ensureAlbumOutfitLane(album);
          if (!outfit.loading) {
            outfit.items = accumulated.slice();
            outfit.loaded = true;
            outfit.error = "";
            outfit.nextCursor = cursor;
            outfit.queryKey = outfitQueryKey(album.albumId);
            outfit.match = lane.match;
            outfit.visibleCount = lane.visibleCount;
          }
        }
        mergeAlbumPhotos(album);
        if (!cursor) break;
        if (seenCursors.has(cursor)) {
          lane.nextCursor = "";
          throw new Error("照片列表未能继续加载，请重新搜索。");
        }
      }
    } catch (err) {
      if (lane.request !== request || (album.mutationSeq || 0) !== startMutationSeq) return;
      if (purpose === "reference" && err && (err.status === 422 || err.code === "invalid_argument")) {
        lane.items = [];
        lane.nextCursor = "";
        lane.loaded = true;
        lane.error = "";
        if (!hasFiltersForQuery(query)) {
          album.baseLoaded.reference = true;
          album.baseCounts.reference = 0;
        }
      } else {
        lane.error = err.message || "查询失败";
      }
      if (!hasFiltersForQuery(query) && purpose === "try_on") {
        const outfit = ensureAlbumOutfitLane(album);
        if (!outfit.loading) {
          outfit.error = lane.error;
          outfit.queryKey = outfitQueryKey(album.albumId);
        }
      }
    }
    if (lane.request === request && (album.mutationSeq || 0) === startMutationSeq) {
      lane.loading = false;
      mergeAlbumPhotos(album);
    }
  }

  async function loadOutfitLane(album, opts = {}) {
    if (!album) return;
    ensureAlbumBaseState(album);
    const outfit = ensureAlbumOutfitLane(album);
    const key = outfitQueryKey(album.albumId);
    if (opts.append && (outfit.loading || !outfit.nextCursor || outfit.queryKey !== key)) return;
    const request = Symbol();
    const startMutationSeq = album.mutationSeq || 0;
    outfit.request = request;
    outfit.loading = true;
    outfit.error = "";
    outfit.queryKey = key;
    if (!opts.append) {
      outfit.items = [];
      outfit.nextCursor = "";
      outfit.loaded = false;
      outfit.visibleCount = 0;
      outfit.match = "";
    }
    try {
      let cursor = opts.append ? outfit.nextCursor : "";
      let accumulated = opts.append ? outfit.items.slice() : [];
      const seenCursors = new Set();
      const seenVersions = new Set(accumulated.map((x) => x.version_id).filter(Boolean));
      for (let page = 0; page < 10; page++) {
        seenCursors.add(cursor);
        const payload = buildSearchPayload("try_on", BASE_PHOTO_QUERY, cursor);
        const { data } = await apiJSON(`/albums/${encodeURIComponent(album.albumId)}/photos/search`, {
          method: "POST",
          body: payload,
        });
        if (outfit.request !== request || (album.mutationSeq || 0) !== startMutationSeq) return;
        const result = data.data || {};
        const items = Array.isArray(result.items) ? result.items : [];
        for (const it of items) {
          const vid = it.version_id || "";
          if (vid && seenVersions.has(vid)) continue;
          if (vid) seenVersions.add(vid);
          accumulated.push({
            ...it,
            purpose: it.purpose || "try_on",
            photoUrl: `/manage/api/albums/${encodeURIComponent(album.albumId)}/photos/${encodeURIComponent(vid)}/media`,
          });
        }
        outfit.items = accumulated;
        outfit.visibleCount = Number(result.visible_count) || accumulated.length;
        outfit.match = result.match || "";
        outfit.loaded = true;
        album.baseLoaded.try_on = true;
        album.baseCounts.try_on = accumulated.length;
        cursor = result.next_cursor || "";
        outfit.nextCursor = cursor;
        if (!album.hasActiveFilters) {
          const lanes = ensureAlbumLanes(album);
          if (lanes.try_on.queryKey === key || !lanes.try_on.queryKey) {
            lanes.try_on.items = accumulated.slice();
            lanes.try_on.loaded = true;
            lanes.try_on.error = "";
            lanes.try_on.nextCursor = cursor;
            lanes.try_on.queryKey = key;
            lanes.try_on.match = outfit.match;
            lanes.try_on.visibleCount = outfit.visibleCount;
            mergeAlbumPhotos(album);
          }
        }
        if (!cursor) break;
        if (seenCursors.has(cursor)) {
          outfit.nextCursor = "";
          throw new Error("试穿照列表未能继续加载，请重试。");
        }
      }
    } catch (err) {
      if (outfit.request !== request || (album.mutationSeq || 0) !== startMutationSeq) return;
      outfit.error = err.message || "查询失败";
    }
    if (outfit.request === request && (album.mutationSeq || 0) === startMutationSeq) {
      outfit.loading = false;
    }
  }

  function removePhotoFromAlbumState(album, versionId, deletedPurpose) {
    if (!album || !versionId) return;
    ensureAlbumLanes(album);
    ensureAlbumBaseState(album);
    const outfit = ensureAlbumOutfitLane(album);
    album.mutationSeq = (album.mutationSeq || 0) + 1;

    const filterOut = (list) => (Array.isArray(list) ? list.filter((p) => !p || p.version_id !== versionId) : []);

    // Invalidate any in-flight requests so late pre-delete responses cannot resurrect removed photos.
    const dailyLane = album.lanes.daily;
    const tryOnLane = album.lanes.try_on;
    const refLane = album.lanes.reference;
    for (const lane of [dailyLane, tryOnLane, refLane, outfit]) {
      if (!lane) continue;
      const before = lane.items.length;
      lane.items = filterOut(lane.items);
      // R09 visible_count 是全册总数，日常与试穿缓存都持有删除前的值。
      if (deletedPurpose !== "reference" && lane.visibleCount > 0) lane.visibleCount -= 1;
      if (lane.items.length !== before) {
        lane.nextCursor = "";
      }
      lane.request = null;
      lane.loading = false;
    }

    album.allMergedPhotos = filterOut(album.allMergedPhotos);
    album.dailyPhotos = filterOut(album.dailyPhotos);
    album.tryOnPhotos = filterOut(album.tryOnPhotos);
    album.referencePhotos = filterOut(album.referencePhotos);
    album.photos = filterOut(album.photos);

    if (deletedPurpose === "try_on" || album.baseLoaded.try_on) {
      if (outfit.loaded && outfit.queryKey === outfitQueryKey(album.albumId)) {
        album.baseCounts.try_on = outfit.items.length;
      } else if (tryOnLane.loaded && tryOnLane.queryKey === outfitQueryKey(album.albumId)) {
        album.baseCounts.try_on = tryOnLane.items.length;
      } else if (deletedPurpose === "try_on" && album.baseCounts.try_on > 0) {
        album.baseCounts.try_on -= 1;
      }
    }
    if (deletedPurpose === "daily" || album.baseLoaded.daily) {
      if (dailyLane.loaded && dailyLane.queryKey === makeQueryKey(album.albumId, "daily", BASE_PHOTO_QUERY)) {
        album.baseCounts.daily = dailyLane.items.length;
      } else if (deletedPurpose === "daily" && album.baseCounts.daily > 0) {
        album.baseCounts.daily -= 1;
      }
    }
    if (deletedPurpose === "reference" || album.baseLoaded.reference) {
      if (refLane && refLane.loaded && refLane.queryKey === makeQueryKey(album.albumId, "reference", BASE_PHOTO_QUERY)) {
        album.baseCounts.reference = refLane.items.length;
      } else if (deletedPurpose === "reference" && album.baseCounts.reference > 0) {
        album.baseCounts.reference -= 1;
      }
    }

    // 局部分页数量不能代替总数。刷新失败时也保留本次已确认的变更。
    if (deletedPurpose !== "reference" && album.visibleCount > 0) album.visibleCount -= 1;

    if (album.cover && album.cover.version_id === versionId) {
      album.cover = undefined;
      album.cover = pickAlbumCover(album);
    }
    if (state.lightbox && state.lightbox.albumId === album.albumId && state.lightbox.item && state.lightbox.item.version_id === versionId) {
      closeModal("lightboxModal");
      state.lightbox = { albumId: "", item: null, src: "", busy: false, error: "" };
    }
    mergeAlbumPhotos(album);
  }

  async function searchAlbumPhotos(album, opts = {}) {
    if (!album) return;
    ensureAlbumLanes(album);
    ensureAlbumBaseState(album);
    const purpose = opts.purpose || album.activePurpose || "all";
    const history = opts.history != null ? String(opts.history) : album.searchedHistory || "any";
    const sceneTag = String(opts.sceneTag != null ? opts.sceneTag : album.searchedSceneTag || "").trim();
    const view = String(opts.view != null ? opts.view : album.searchedView || "").trim();
    const keyword = String(opts.keyword != null ? opts.keyword : album.searchedKeyword || "").trim();
    const query = { history, sceneTag, view, keyword };

    album.activePurpose = purpose;
    album.searchedHistory = history;
    album.searchedSceneTag = sceneTag;
    album.searchedView = view;
    album.searchedKeyword = keyword;
    album.hasActiveFilters = hasFiltersForQuery(query);
    mergeAlbumPhotos(album);

    if (opts.append) {
      const targetPurposes =
        opts.appendPurpose && (opts.appendPurpose === "daily" || opts.appendPurpose === "try_on" || opts.appendPurpose === "reference")
          ? [opts.appendPurpose]
          : purpose === "daily"
            ? ["daily"]
            : purpose === "try_on"
              ? ["try_on"]
              : purpose === "reference"
                ? ["reference"]
                : ["daily", "try_on", "reference"].filter((p) => {
                    const lane = album.lanes[p];
                    return lane && lane.queryKey === makeQueryKey(album.albumId, p, query) && lane.nextCursor;
                  });
      await Promise.all(targetPurposes.map((p) => searchAlbumLane(album, p, query, { append: true })));
      return;
    }

    let targets = purpose === "daily" || purpose === "try_on" || purpose === "reference"
      ? [purpose]
      : ["daily", "try_on", "reference"];
    if (opts.onlyStale) {
      targets = targets.filter((p) => !isLaneCurrent(album, p, query));
      if (targets.length === 0) return;
    }
    await Promise.all(targets.map((p) => searchAlbumLane(album, p, query, { append: false })));
  }

  async function reloadAlbumsData() {
    const jobs = state.albums.map(async (album) => {
      await loadAlbumDetail(album);
      await searchAlbumPhotos(album, {
        purpose: album.activePurpose || "all",
        history: album.searchedHistory || "any",
        sceneTag: album.searchedSceneTag || "",
        view: album.searchedView || "",
        keyword: album.searchedKeyword || "",
      });
    });
    await Promise.all(jobs);
  }

  async function refreshAllData() {
    await loadMe();
    await reloadAlbumsData();
    if (state.access.albumId) {
      // 仅当访问页已加载过状态时刷新，避免在未打开时触发权限等待
      if (state.access.loadedOnce) await loadAccessStatus({ silent: true });
    }
    if (state.policy.albumId) {
      await loadPolicy(state.policy.albumId);
    }
    renderAll();
  }

  async function ackTrustedPendingAfterSuccess() {
    try {
      const { data } = await apiJSON("/me");
      state.pending = data.pending || null;
      state.chars = Array.isArray(data.characters) ? data.characters : [];
      state.bindingsCount = Number(data.bindings && data.bindings.count) || 0;
      syncAlbumsFromChars();
      const p = state.pending;
      if (p && p.result_known) {
        const { data: ackData } = await apiJSON("/pending/ack", {
          method: "POST",
          body: { pending_id: p.id || "", idempotency_key: p.idempotency_key || "" },
        });
        if (ackData && ackData.ok) state.pending = null;
      }
    } catch (_) {
      // 未确认记录清理失败不阻断主流程；下一次 /me 会继续显示待确认提示
    }
  }

  // =========================================================================
  // 顶栏 / 视图切换 / 引导进度 / 导览
  // =========================================================================

  function guideInput() {
    let totalShareable = 0;
    for (const album of state.albums) {
      const baseLoaded = album.baseLoaded || {};
      const baseCounts = album.baseCounts || {};
      // 仅使用成功的未筛选 daily 查询证据，严禁用 visible_count - try_on 推算或读取筛选数组
      if (baseLoaded.daily) {
        totalShareable += Number(baseCounts.daily) || 0;
      }
    }
    const authorizedAlbumCount = state.albums.filter((a) => state.authzCache[a.albumId] && state.authzCache[a.albumId].granted).length;
    const key = state.settings.data && state.settings.data.api_key ? state.settings.data.api_key : null;
    return {
      albums: state.albums,
      totalShareable,
      authorizedAlbumCount,
      boundSessionCount: Number(state.bindingsCount) || 0,
      apiKeyConfigured: Boolean(key && key.configured),
      apiKeyMasked: (key && key.masked) || "",
    };
  }

  function renderGuide() {
    const engine = window.TokiLifeGuide;
    if (!engine || typeof engine.computeGuideProgress !== "function") return;
    const isLoading = Boolean(state.loading);
    const isBootUnavailable = isLoading || Boolean(state.bootError) || !state.me;
    const pill = $("guideProgressPill");
    const toggle = $("guideToggleBtn");
    const shell = $("onboardingShell");

    if (isBootUnavailable) {
      if (pill) {
        pill.textContent = isLoading ? "…" : "—";
        pill.classList.remove("is-done");
      }
      if (toggle) {
        toggle.classList.remove("is-open");
        toggle.setAttribute("aria-expanded", "false");
      }
      if (shell) shell.hidden = true;
      return;
    }

    const guide = engine.computeGuideProgress(guideInput());
    state.guide = guide;

    if (pill) {
      pill.textContent = guide.progressText;
      pill.classList.toggle("is-done", guide.allDone);
    }
    const open = guide.allDone ? state.readyGuideOpen : state.onboardingOpen;
    const compactAllDone = Boolean(guide.allDone && !open);
    if (toggle) {
      toggle.classList.toggle("is-open", open);
      toggle.classList.toggle("is-all-done-compact", compactAllDone);
      toggle.setAttribute("aria-expanded", String(open));
      if (compactAllDone) {
        toggle.title = "4 步上手已完成，点击可重看";
        toggle.setAttribute("aria-label", "4 步上手已完成，点击可重看");
      } else {
        toggle.title = guide.allDone ? "收起 4 步上手清单" : `上手进度 ${guide.doneCount}/${guide.totalCount}`;
        toggle.setAttribute("aria-label", guide.allDone ? "收起 4 步上手清单" : `上手进度 ${guide.doneCount}/${guide.totalCount}`);
      }
    }
    if (shell) shell.hidden = !open;

    const fill = $("onboardingProgressFill");
    if (fill) fill.style.width = `${guide.percent}%`;
    const label = $("onboardingProgressLabel");
    if (label) label.textContent = guide.allDone ? `已就绪 ${guide.doneCount}/${guide.totalCount}` : `${guide.doneCount}/${guide.totalCount}`;
    const badge = $("onboardingStateBadge");
    if (badge) {
      badge.textContent = guide.allDone ? "已就绪 4/4" : "完成一步亮一步";
      badge.className = guide.allDone ? "badge ok" : "badge";
    }

    const grid = $("onboardingGrid");
    if (!grid) return;
    grid.innerHTML = guide.steps
      .map((step) => {
        const actionBtn = `<button class="btn ${step.done ? "ghost" : "solid"} sm" type="button" data-guide-action="${escapeHtml(step.action)}">${escapeHtml(step.primaryLabel)}</button>`;
        const secondaryBtn = step.secondaryLabel
          ? `<button class="btn ghost sm" type="button" data-guide-action="step2-studio">${escapeHtml(step.secondaryLabel)}</button>`
          : "";
        return `
          <article class="onboarding-step-card ${step.done ? "is-done" : ""}" data-guide-step="${step.step}">
            <div class="onboarding-step-top">
              <div class="onboarding-step-title-wrap">
                <span class="onboarding-step-icon">${step.done ? "✓" : step.step}</span>
                <h3>${escapeHtml(step.title)}${step.optional ? ` <span class="badge">可选</span>` : ""}</h3>
              </div>
              <span class="badge ${step.done ? "ok" : ""}">${step.done ? "已完成" : "待完成"}</span>
            </div>
            <p class="onboarding-step-desc">${escapeHtml(step.desc)}</p>
            <div class="onboarding-step-status">${escapeHtml(step.status)}</div>
            <div class="onboarding-step-actions">${actionBtn}${secondaryBtn}</div>
          </article>
        `;
      })
      .join("");

    grid.querySelectorAll("[data-guide-action]").forEach((btn) => {
      btn.onclick = () => handleGuideAction(btn.dataset.guideAction);
    });
  }

  function handleGuideAction(action) {
    if (action === "step1") {
      switchNav("albums");
      if (state.albums.length === 0) openCreateAlbumModal();
    } else if (action === "step2") {
      switchNav("albums");
      const album = getSelectedAlbum();
      if (!album) {
        openCreateAlbumModal();
        return;
      }
      state.selectedAlbumId = album.albumId;
      state.albumDetailOpen = true;
      openImportPhotoModal();
    } else if (action === "step2-studio") {
      switchNav("studio");
    } else if (action === "step3") {
      switchNav("access");
    } else if (action === "step4") {
      switchNav("system");
    }
  }

  const NAV_LABELS = {
    albums: "角色管理",
    recycle: "回收站",
    studio: "生图工坊",
    access: "聊天接入",
    settings: "相册策略",
    system: "系统设置",
  };

  const TOUR_STEPS = [
    {
      selector: '[data-tour="nav-albums"]',
      nav: "albums",
      title: "① 角色管理",
      desc: "这里集中管理每个角色的相册：为喜欢的角色建册、导入本地照片，也可以按照片描述搜索想找的画面。",
      tip: "点进角色相册可以查看大图、删除单张照片；检测到旧版相册时会出现安全导入的提示条。",
    },
    {
      selector: '[data-tour="nav-studio"]',
      nav: "studio",
      title: "② 生图工坊",
      desc: "准备角色照片。你可以导入本地照片，也可以在工坊选择配方与参考图，预估费用后生成成片。",
      tip: "满意的成片可以保存到当前角色相册。导入本地照片无需配置生图服务。",
    },
    {
      selector: '[data-tour="nav-access"]',
      nav: "access",
      title: "③ 聊天接入",
      desc: "选择 4 档聊天权限，再把最近会话一键绑定到角色的相册；之后也可以随时改绑或解绑。",
      tip: "想让角色看到相册选「仅查看相册」，想让它发图选「查看并分享照片」，需要补拍再选最后一档。",
    },
    {
      selector: '[data-tour="nav-settings"]',
      nav: "settings",
      title: "④ 相册策略与系统设置",
      desc: "查看今日用量，按需开启自动补图并调整每日张数、间隔和积分上限；API Key 与高清参考包已移到左下角的「系统设置」。",
      tip: "开启自动补图或提高额度前会再确认一次费用，用不到的选项保持关闭就好。",
    },
    {
      selector: "#guideToggleBtn",
      nav: "albums",
      title: "⑤ 4 步上手进度",
      desc: "点击顶栏的进度按钮，查看还需要完成哪些步骤。",
      tip: "完成 4/4 后，收起的清单会变成 ✓ 图标。点击它可以重新查看。",
    },
  ];

  function startTour(index) {
    state.tourActive = true;
    state.tourIndex = Math.max(0, Math.min(TOUR_STEPS.length - 1, Number(index) || 0));
    window.addEventListener("keydown", onTourKeydown);
    window.addEventListener("resize", positionTour);
    window.addEventListener("scroll", positionTour, true);
    $("tourClickMask").classList.remove("hidden");
    $("tourPopover").classList.remove("hidden");
    renderTour();
  }

  function exitTour() {
    state.tourActive = false;
    window.removeEventListener("keydown", onTourKeydown);
    window.removeEventListener("resize", positionTour);
    window.removeEventListener("scroll", positionTour, true);
    $("tourClickMask").classList.add("hidden");
    $("tourSpotlight").classList.add("hidden");
    $("tourPopover").classList.add("hidden");
  }

  function onTourKeydown(event) {
    if (!state.tourActive) return;
    if (event.key === "Escape") {
      event.preventDefault();
      exitTour();
    } else if (event.key === "ArrowRight") {
      event.preventDefault();
      tourNext();
    } else if (event.key === "ArrowLeft") {
      event.preventDefault();
      tourPrev();
    }
  }

  function tourNext() {
    if (state.tourIndex >= TOUR_STEPS.length - 1) {
      exitTour();
      showToast("5 步导览已完成，随时可以从顶栏重新开始。", "ok");
      return;
    }
    state.tourIndex += 1;
    renderTour();
  }

  function tourPrev() {
    if (state.tourIndex <= 0) return;
    state.tourIndex -= 1;
    renderTour();
  }

  function renderTour() {
    if (!state.tourActive) return;
    const step = TOUR_STEPS[state.tourIndex];
    if (!step) return;
    if (step.nav && state.activeNav !== step.nav) {
      switchNav(step.nav);
    }
    $("tourStepTag").textContent = `${state.tourIndex + 1}/${TOUR_STEPS.length}`;
    $("tourTitle").textContent = step.title;
    $("tourDesc").textContent = step.desc;
    $("tourTip").textContent = step.tip;
    $("tourPrevBtn").disabled = state.tourIndex === 0;
    $("tourNextBtn").textContent = state.tourIndex === TOUR_STEPS.length - 1 ? "完成导览" : "下一步";
    window.requestAnimationFrame(positionTour);
  }

  function positionTour() {
    if (!state.tourActive) return;
    const step = TOUR_STEPS[state.tourIndex];
    const spot = $("tourSpotlight");
    const pop = $("tourPopover");
    const target = step && step.selector ? document.querySelector(step.selector) : null;
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    let rect = null;
    if (target) {
      const r = target.getBoundingClientRect();
      const cs = window.getComputedStyle(target);
      const visible = cs && cs.visibility !== "hidden" && cs.display !== "none";
      const inViewport = r.right > 0 && r.bottom > 0 && r.left < vw && r.top < vh;
      // 侧栏完全收起后（visibility:hidden / width:0）侧栏导航没有可定位的可见目标，
      // 此时与移动端抽屉关闭一样退化为居中展示，不把高亮框画在已隐藏的区域上。
      if (visible && r.width > 0 && r.height > 0 && inViewport) rect = r;
    }
    const pw = Math.min(360, vw - 24);
    const ph = pop.offsetHeight || 220;
    if (rect) {
      const pad = 6;
      const top = Math.max(6, rect.top - pad);
      const left = Math.max(6, rect.left - pad);
      const width = Math.min(vw - 12, rect.width + pad * 2);
      const height = Math.min(vh - 12, rect.height + pad * 2);
      spot.classList.remove("hidden");
      spot.style.top = `${top}px`;
      spot.style.left = `${left}px`;
      spot.style.width = `${width}px`;
      spot.style.height = `${height}px`;
      let pTop = top + height + 14;
      if (pTop + ph > vh - 10) pTop = Math.max(10, top - ph - 14);
      const pLeft = Math.min(Math.max(10, left), Math.max(10, vw - pw - 10));
      pop.style.top = `${pTop}px`;
      pop.style.left = `${pLeft}px`;
    } else {
      spot.classList.add("hidden");
      pop.style.top = `${Math.max(20, (vh - 280) / 2)}px`;
      pop.style.left = `${Math.max(12, (vw - pw) / 2)}px`;
    }
  }

  function updateHeader() {
    document.querySelectorAll(".nav-item[data-nav]").forEach((btn) => {
      const active = btn.dataset.nav === state.activeNav;
      btn.classList.toggle("active", active);
      if (active) btn.setAttribute("aria-current", "page");
      else btn.removeAttribute("aria-current");
    });
    const crumb = $("crumbCurrent");
    if (crumb) crumb.textContent = state.activeNav === "albums" && state.albumDetailOpen
      ? "← 角色管理" : NAV_LABELS[state.activeNav] || "相册中心";
    const trail = $("crumbTrail");
    if (trail) {
      let trailText = "";
      if (state.activeNav === "albums" && state.albumDetailOpen) {
        const album = getSelectedAlbum();
        if (album) trailText = ` / ${album.characterName}`;
      }
      trail.textContent = trailText;
    }
    document.title = `${NAV_LABELS[state.activeNav] || "相册中心"} · 朝夕见 TokiLife`;
    const summary = $("contextSummary");
    if (summary) {
      summary.textContent = `已建立 ${state.albums.length} 个角色相册 · 已绑定 ${state.bindingsCount} 个聊天会话`;
    }
  }

  function renderAll() {
    updateHeader();
    renderPendingBanner();
    renderGuide();
    if (state.activeNav === "recycle") renderRecycle();
    else if (state.activeNav === "albums") renderAlbums();
    else if (state.activeNav === "access") renderAccess();
    else if (state.activeNav === "studio") renderStudio();
    else if (state.activeNav === "settings") renderSettings();
    else if (state.activeNav === "system") renderSystem();
  }

  function switchNav(nav) {
    if (!["albums", "access", "studio", "settings", "system", "recycle"].includes(nav)) return;
    const prevNav = state.activeNav;
    if (nav !== "system") stopRefPackPolling();
    if (prevNav === "access" && nav !== "access") {
      abortSessionsLoad();
      discardAccessDraft();
    }
    if (prevNav === "albums" && nav !== "albums") abortAllAlbumDetailReads();
    state.activeNav = nav;
    $("mainWrap")?.classList.toggle("is-studio-mode", nav === "studio");
    document.querySelectorAll(".view[data-view]").forEach((v) => {
      v.hidden = v.dataset.view !== nav;
    });
    document.body.classList.remove("side-open");
    updateHeader();
    if (nav === "recycle") {
      stopAutoRefreshPolling();
      renderRecycle();
      loadRecycle();
    } else if (nav === "albums") {
      renderAlbums();
      if (state.me && !state.loading && prevNav && prevNav !== "albums") {
        void silentRefreshActiveView("nav");
      }
      syncAutoRefreshPolling();
    } else if (nav === "access") {
      renderAccess();
      ensureAccessLoaded({ forceRefresh: Boolean(state.sessions.data) });
      syncAutoRefreshPolling();
    } else if (nav === "studio") {
      stopAutoRefreshPolling();
      renderStudio();
      if (state.studio.canvas) {
        syncStudioTargetAlbum();
        loadRefPackStatus();
        state.studio.canvas.refreshSettings?.().catch(() => {});
      }
      ensureStudioLoaded();
    } else if (nav === "settings") {
      renderSettings();
      ensureSettingsLoaded();
      if (state.me && !state.loading && state.policy.detail && prevNav && prevNav !== "settings") {
        void silentRefreshActiveView("nav");
      }
      syncAutoRefreshPolling();
    } else if (nav === "system") {
      stopAutoRefreshPolling();
      renderSystem();
      ensureSystemLoaded();
    }
  }

  // =========================================================================
  // 操作未完成时的恢复提示条
  // =========================================================================

  function renderPendingBanner() {
    const host = $("pendingBannerHost");
    if (!host) return;
    const p = state.pending;
    if (!p) {
      host.hidden = true;
      host.innerHTML = "";
      return;
    }
    host.hidden = false;
    const stageLabel = p.stage === "character" ? "创建角色" : p.stage === "album" ? "创建相册" : p.stage === "photo" ? "导入照片" : p.stage || "修改操作";
    let detail = "";
    if (p.stage === "character") {
      let name = "";
      try { name = (JSON.parse(p.body || "{}").display_name) || ""; } catch (_) { name = ""; }
      detail = `角色名称：${name || "（未记录）"}`;
    } else if (p.stage === "album") {
      detail = `相册创建结果还没有确认${p.result && p.result.album_id ? `（已记录相册：${p.result.album_id}）` : ""}`;
    } else if (p.stage === "photo") {
      detail = `文件：${p.file_name || "（未记录）"}${p.visual_summary ? `；描述：${p.visual_summary}` : ""}`;
    }
    const canRetryDirect = p.stage === "character" || p.stage === "album";
    const photoRetry = p.stage === "photo"
      ? `<label class="btn shortcut sm" style="cursor:pointer;">选择原文件重试<input id="pendingPhotoFile" type="file" accept="image/png,image/jpeg,image/webp,image/gif" hidden></label>`
      : "";
    const readback = p.stage === "character" && p.result && p.result.character_id
      ? `<button class="btn shortcut sm" id="pendingReadbackBtn" type="button">检查保存结果</button>`
      : p.stage === "album" && p.character_id
        ? `<button class="btn shortcut sm" id="pendingReadbackBtn" type="button">检查保存结果</button>`
        : "";
    host.innerHTML = `
      <div class="auth-banner-body">
        <span class="notice-mark" aria-hidden="true">${noticeIconSvg("block")}</span>
        <div class="notice-body">
          <h3>有一步操作尚未确认完成（${escapeHtml(stageLabel)}）</h3>
          <p>${escapeHtml(detail)}。为避免重复创建或重复导入，完成核对前会暂停新的修改。请先重试上次操作或检查保存结果，确认无误后清除这条提示。</p>
          ${state.pendingError ? `<p style="color:var(--notice-coral);">${escapeHtml(state.pendingError)}</p>` : ""}
        </div>
      </div>
      <div class="page-actions" style="gap:8px;">
        ${canRetryDirect ? `<button class="btn solid sm" id="pendingRetryBtn" type="button" ${state.pendingBusy ? "disabled" : ""}>重试上次操作</button>` : ""}
        ${photoRetry}
        ${photoRetry ? `<button class="btn solid sm" id="pendingPhotoRetryBtn" type="button" ${state.pendingBusy ? "disabled" : ""}>重试上次操作</button>` : ""}
        ${readback}
        <button class="btn ghost sm" id="pendingAckBtn" type="button" ${state.pendingBusy || !p.result_known ? "disabled title=\"确认结果已保存后才能清除\"" : ""}>确认无误并清除</button>
      </div>
    `;

    if ($("pendingRetryBtn")) $("pendingRetryBtn").onclick = retryPendingDirect;
    if ($("pendingReadbackBtn")) $("pendingReadbackBtn").onclick = readbackPending;
    if ($("pendingAckBtn")) $("pendingAckBtn").onclick = ackPending;
    if ($("pendingPhotoRetryBtn")) $("pendingPhotoRetryBtn").onclick = retryPendingPhoto;
  }

  async function retryPendingDirect() {
    const p = state.pending;
    if (!p || state.pendingBusy) return;
    state.pendingBusy = true;
    state.pendingError = "";
    renderPendingBanner();
    try {
      if (p.stage === "character") {
        await apiJSON("/characters", { method: "POST", rawBody: p.body || "{}", idempotencyKey: p.idempotency_key });
      } else if (p.stage === "album") {
        await apiJSON(`/characters/${encodeURIComponent(p.character_id)}/album`, { method: "PUT", rawBody: p.body || "{}", idempotencyKey: p.idempotency_key });
      }
      await ackTrustedPendingAfterSuccess();
      await refreshAllData();
      showToast("上次操作已重试成功。", "ok");
    } catch (err) {
      state.pendingError = err.message;
      await loadMe().catch(() => {});
    }
    state.pendingBusy = false;
    renderAll();
  }

  async function retryPendingPhoto() {
    const p = state.pending;
    const input = $("pendingPhotoFile");
    if (!p || state.pendingBusy) return;
    const file = input && input.files && input.files[0];
    if (!file) {
      state.pendingError = "请选择上次导入时使用的原始图片，再重试。";
      renderPendingBanner();
      return;
    }
    state.pendingBusy = true;
    state.pendingError = "";
    renderPendingBanner();
    try {
      const buf = await file.arrayBuffer();
      const sha = await sha256Hex(buf);
      if (sha !== (p.sha256 || "")) {
        throw new ApiError("invalid_argument", "选择的文件与上次导入的不一致，请换成原始图片后重试。", 422);
      }
      const form = new FormData();
      form.append("file", file, p.file_name || file.name);
      form.append("purpose", p.purpose || "daily");
      if (p.reference_kind) form.append("reference_kind", p.reference_kind);
      form.append("source_ref", p.source_ref || "");
      form.append("sha256", p.sha256 || "");
      form.append("visual_summary", p.visual_summary || "");
      if (Array.isArray(p.tags) && p.tags.length) form.append("tags", JSON.stringify(p.tags));
      await apiJSON(`/albums/${encodeURIComponent(p.album_id)}/photo-versions`, {
        method: "POST",
        form,
        idempotencyKey: p.idempotency_key,
      });
      await ackTrustedPendingAfterSuccess();
      await refreshAllData();
      showToast("照片已重试导入成功。", "ok");
    } catch (err) {
      state.pendingError = err.message;
      await loadMe().catch(() => {});
    }
    state.pendingBusy = false;
    renderAll();
  }

  async function readbackPending() {
    const p = state.pending;
    if (!p || state.pendingBusy) return;
    state.pendingBusy = true;
    state.pendingError = "";
    renderPendingBanner();
    try {
      if (p.stage === "character" && p.result && p.result.character_id) {
        await apiJSON(`/characters/${encodeURIComponent(p.result.character_id)}`);
      } else if (p.stage === "album" && p.character_id) {
        await apiJSON(`/characters/${encodeURIComponent(p.character_id)}`);
      }
      await loadMe();
      await refreshAllData();
      showToast("已检查保存结果。", "ok");
    } catch (err) {
      state.pendingError = err.message;
    }
    state.pendingBusy = false;
    renderAll();
  }

  async function ackPending() {
    const p = state.pending;
    if (!p || state.pendingBusy) return;
    state.pendingBusy = true;
    state.pendingError = "";
    renderPendingBanner();
    try {
      const { data } = await apiJSON("/pending/ack", {
        method: "POST",
        body: { pending_id: p.id || "", idempotency_key: p.idempotency_key || "" },
      });
      if (!data.cleared) throw new ApiError("pending_not_clearable", "还没有可确认的保存结果，请先重试上次操作或检查保存结果。", 409);
      state.pending = null;
      await refreshAllData();
      showToast("提示已清除。", "ok");
    } catch (err) {
      state.pendingError = err.message;
    }
    state.pendingBusy = false;
    renderAll();
  }

  // =========================================================================
  // 视图 1：角色相册
  // =========================================================================

  function legacyBannerHTML() {
    const probe = state.legacy.probe;
    if (!probe || !probe.has_importable || state.legacy.dismissed) return "";
    const plans = Array.isArray(probe.plans) ? probe.plans : [];
    const names = plans.map((p) => p.display_name || p.source_character || "未命名").join("、");
    return `
      <section class="callout info" id="legacyAlbumBanner" style="margin-bottom:16px;">
        <span class="notice-mark" aria-hidden="true">${noticeIconSvg("info")}</span>
        <div class="notice-body">
          <strong class="notice-title">检测到旧版相册（${plans.length} 个角色可导入）</strong>
          <p>${escapeHtml(names)}。可先预览导入内容，再确认安全导入；不会改动原图文件，导入后可随时复核。</p>
          <div class="page-actions" style="gap:8px;margin-top:10px;flex-wrap:wrap;">
            <button class="btn solid sm" id="legacyPreviewBtn" type="button">预览并安全导入</button>
            <button class="btn ghost sm" id="legacyDismissBtn" type="button">暂不处理</button>
          </div>
        </div>
      </section>
    `;
  }

  function bindLegacyBanner() {
    const previewBtn = $("legacyPreviewBtn");
    if (previewBtn) previewBtn.onclick = openLegacyPreview;
    const dismissBtn = $("legacyDismissBtn");
    if (dismissBtn) dismissBtn.onclick = () => {
      state.legacy.dismissed = true;
      renderAlbums();
    };
  }

  function compactAccessBadgeFor(album) {
    const cached = state.authzCache[album.albumId];
    const hasDetail = Boolean(album && album.detail && album.detail.configured && album.detail.configured.sharing);
    const sharingOn = hasDetail ? sharingEnabled(album.detail) : null;
    if (!cached) {
      if (sharingOn === true) return { cls: "badge badge-active", text: "查看并分享照片" };
      return { cls: "badge badge-pending", text: "待确认" };
    }
    if (!cached.granted) {
      if (sharingOn === true) return { cls: "badge badge-active", text: "查看并分享照片" };
      return { cls: "badge badge-readonly", text: "仅保存" };
    }
    const tierId = tierFromScopes(cached.scopes);
    if (tierId === "read") {
      if (sharingOn === true) return { cls: "badge badge-active", text: "查看并分享照片" };
      return { cls: "badge badge-readonly", text: "仅查看相册" };
    }
    if (tierId === "read_deliver") {
      if (sharingOn === false) return { cls: "badge badge-paused", text: "分享已暂停" };
      return { cls: "badge badge-active", text: "查看并分享照片" };
    }
    if (tierId === "read_deliver_request_image") {
      if (sharingOn === false) return { cls: "badge badge-paused", text: "分享已暂停" };
      return { cls: "badge badge-active", text: (TIER_BY_ID[tierId] || {}).label || "查看并分享照片" };
    }
    if (sharingOn === true) return { cls: "badge badge-active", text: "查看并分享照片" };
    return { cls: "badge badge-readonly", text: "仅保存" };
  }

  function accessBadgeFor(album) {
    const cached = state.authzCache[album.albumId];
    if (!cached) return { cls: "badge badge-pending", text: "聊天权限：待确认" };
    if (!cached.granted) return { cls: "badge badge-readonly", text: "聊天权限：未开启" };
    const tierId = tierFromScopes(cached.scopes);
    const tier = TIER_BY_ID[tierId] || TIERS[1];
    return { cls: tierId === "read" ? "badge badge-readonly" : "badge badge-active", text: `聊天权限：${tier.label}` };
  }

  function genSummaryFor(album) {
    const gen = album.detail && album.detail.configured && album.detail.configured.generation;
    if (!gen) return "未读取";
    if (!gen.agent_enabled) return "已关闭";
    return `已开启（${gen.max_daily_count} 张/日 · 间隔 ${gen.min_interval_minutes} 分钟 · 上限 ${gen.max_daily_units} 积分/日）`;
  }

  function albumModeLabel(mode) {
    return mode === "upstream" ? "同步已有角色" : "独立相册";
  }

  function tierOptionDesc(tier) {
    if (tier.id === "none") return "关闭这个相册的聊天访问，角色将无法查看这里的照片。";
    if (tier.id === "read") return "角色可以查看相册里的照片。";
    if (tier.id === "read_deliver") return "角色可以查看相册，也可以在聊天中分享照片。";
    return "角色可以查看、分享照片，还可以请你按需补拍新照片。";
  }

  function renderImportRoleButton() {
    // V12-041-A: temporarily hidden until 041-C/D ZIP character-pack import ships.
    return "";
  }

  function bindImportRoleButton() {
    // No-op while the home import entry is temporarily hidden.
  }

  const recycle = { snapshot: null, tab: "characters", filter: "", seq: 0, error: "" };
  const lifeErrors = {
    photo_version_conflict: "这张照片已有新版本，无法恢复旧版本。",
    original_unavailable: "找不到原始图片或文件已变化，请检查硬盘上的原件。",
    character_purged: "原角色已彻底删除，无法恢复照片。",
    purged: "该项目已彻底删除，无法恢复。",
    batch_mismatch: "删除批次已变化，请重新选择角色。",
    character_in_recycle_bin: "原角色已被删除，请连同原角色一并恢复。",
    recycle_bin_changed: "回收站已变化，请核对最新内容后再清空。",
    not_in_recycle_bin: "该项目已不在回收站。",
    active_bindings_require_confirm: "授权状态已变化，请重新确认删除。",
  };

  function roleTool(id, remove = false) {
    const label = remove ? "删除角色" : "修改角色名称";
    const path = remove ? "M3 6h18M9 6V3h6v3M5 6l1 15h12l1-15M10 10v7m4-7v7" : "M4 16 16 4a2.8 2.8 0 0 1 4 4L8 20l-5 1zM14 6l4 4";
    return `<button class="role-tool" type="button" data-role-action="${remove ? "delete" : "rename"}" data-role-id="${escapeHtml(id)}" title="${label}" aria-label="${label}"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-linejoin="round" stroke-linecap="round" stroke-width="1.7" aria-hidden="true"><path d="${path}"/></svg></button>`;
  }

  function roleTools(id) {
    return `<span class="role-tools">${roleTool(id)}${roleTool(id, true)}</span>`;
  }

  function profileWrite(c, method, body) {
    if (!c?.revision) throw new Error("角色版本缺失，请刷新页面。");
    return apiJSON("/characters/" + encodeURIComponent(c.character_id), {
      method, body, ifMatch: `"${c.revision}"`, idempotencyKey: uuid(),
    });
  }

  async function refreshLife(message, { reloadRecycle = true } = {}) {
    const binTask = reloadRecycle ? loadRecycle() : Promise.resolve();
    try {
      await refreshAllData();
      showToast(message, "ok");
    } catch (_) {
      showToast("操作已完成，列表刷新失败，请刷新页面。", "warn");
    }
    await binTask;
  }

  function lifeDialog({ title, copy, action, danger, name, reloadRecycle = true, submit }) {
    const form = $("lifeForm");
    const input = $("lifeName");
    const button = $("lifeSubmit");
    $("lifeTitle").textContent = title;
    $("lifeCopy").textContent = copy || "";
    $("lifeCopy").classList.toggle("life-danger", Boolean(danger));
    $("lifeField").hidden = name === undefined;
    input.value = name || "";
    button.className = danger ? "btn danger" : "btn solid";
    button.textContent = action;
    $("lifeError").textContent = "";
    const cancel = () => { if (!button.disabled) closeModal("lifeModal"); };
    $("lifeClose").onclick = $("lifeCancel").onclick = cancel;
    form.onsubmit = async (event) => {
      event.preventDefault();
      if (button.disabled) return;
      const value = input.value.trim();
      if (name !== undefined && (!value || Array.from(value).length > 64)) {
        $("lifeError").textContent = "请输入 1 至 64 个字符的角色名称。";
        return;
      }
      button.disabled = true;
      let message;
      try {
        message = await submit(value);
      } catch (err) {
        if (err.code === "delete_mode_changed" && !danger && form.dataset.target) {
          closeModal("lifeModal");
          return confirmRoleDelete(state.chars.find(c => c.character_id === form.dataset.target), true);
        }
        const conflict = err.status === 412 || err.code === "delete_mode_changed";
        const text = conflict ? "角色信息已变化，请核对后重新操作。" : lifeErrors[err.code] || err.message;
        if (conflict || [409, 410, 404].includes(err.status)) {
          closeModal("lifeModal");
          if (reloadRecycle) await loadRecycle();
          try { await loadMe(); renderAll(); } catch (_) { /* keep original error */ }
          showToast(text, "warn");
        } else $("lifeError").textContent = text;
        return;
      } finally {
        button.disabled = false;
      }
      closeModal("lifeModal");
      await refreshLife(message, { reloadRecycle });
    };
    openModal("lifeModal");
    (name !== undefined ? input : $("lifeCancel")).focus();
  }

  function confirmRoleDelete(c, hiddenAssets = false) {
    if (!c) return;
    const album = getAlbum(c.album_id);
    const count = album ? album.visibleCount : 0;
    const grants = Number(c.active_grant_count) || 0;
    const soft = Boolean(hiddenAssets || count > 0 || recycle.snapshot?.photos.some(p => p.character_id === c.character_id));
    const summary = `有效聊天授权 ${grants} 个。`;
    $("lifeForm").dataset.target = c.character_id;
    lifeDialog({
      title: `删除「${c.display_name}」？`,
      copy: soft
        ? `在用照片 ${count} 张，${summary}角色与在用照片、参考图将移入回收站，可一键恢复。系统将自动解除全部聊天会话授权，关闭聊天共享与自动补图。`
        : `${summary}空白角色将直接删除，无法恢复。${grants ? "同时解除全部聊天会话授权。" : ""}`,
      action: soft ? "移入回收站" : "删除空白角色",
      danger: soft,
      submit: async () => {
        await profileWrite(c, "DELETE", {
          expected_mode: soft ? "moved_to_recycle_bin" : "direct_deleted",
          confirm_disconnect_bindings: Boolean(soft || grants),
        });
        if (c.album_id && state.selectedAlbumId === c.album_id) state.albumDetailOpen = false;
        return soft ? "角色已移入回收站。" : "空白角色已删除。";
      },
    });
  }

  function roleClick(event) {
    const button = event.target.closest("[data-role-action]");
    if (!button) return;
    event.stopPropagation();
    const c = state.chars.find(row => row.character_id === button.dataset.roleId);
    if (!c) return;
    if (button.dataset.roleAction === "delete") return confirmRoleDelete(c);
    lifeDialog({
      title: "修改角色名称", name: c.display_name, action: "保存", reloadRecycle: false,
      submit: async display_name => {
        await profileWrite(c, "PATCH", { display_name });
        return "角色名称已更新，不影响已有聊天会话绑定。";
      },
    });
  }

  function bindPhotoCover(album, item) {
    const c = state.chars.find(row => row.character_id === album.characterId);
    const current = c && c.cover_version_id === item.version_id;
    const btn = $("lightboxCover");
    $("currentCover").hidden = !current;
    btn.hidden = !c || !item.photo_id || isReferencePhoto(item) || (item.availability && item.availability !== "current");
    btn.textContent = current ? "恢复自动封面" : "设为角色封面";
    btn.onclick = async () => {
      if (btn.disabled) return;
      btn.disabled = true;
      try {
        const cover = current ? null : { photo_id: item.photo_id, version_id: item.version_id };
        await profileWrite(c, "PATCH", { cover });
        closeModal("lightboxModal");
        await refreshLife(current ? "已恢复自动封面。" : "角色封面已更新。", { reloadRecycle: false });
      } catch (err) {
        if (err.status === 412) {
          closeModal("lightboxModal");
          await refreshLife("角色信息已变化，请核对后重试。", { reloadRecycle: false });
        } else showToast(err.message, "error");
      } finally { btn.disabled = false; }
    };
  }

  async function loadRecycle() {
    const seq = ++recycle.seq;
    try {
      const { data } = await apiJSON("/recycle-bin");
      if (seq !== recycle.seq) return;
      const bin = data.data;
      if (!bin?.counts || !Array.isArray(bin.characters) || !Array.isArray(bin.photos)) throw new Error();
      recycle.snapshot = bin;
      recycle.error = "";
      $("binCount").textContent = String(bin.counts.total);
      $("binCount").hidden = !bin.counts.total;
    } catch (_) {
      if (seq !== recycle.seq) return;
      recycle.error = "回收站读取失败，请重试。";
      recycle.snapshot = null;
      $("binCount").hidden = true;
    }
    if (state.activeNav === "recycle") renderRecycle();
  }

  function binThumb(photo) {
    if (!photo?.album_id || photo.original_available === false) return `<div class="bin-thumb">${photo ? "原件缺失" : "暂无照片"}</div>`;
    const src = `${API_BASE}/recycle-bin/albums/${encodeURIComponent(photo.album_id)}/photos/${encodeURIComponent(photo.version_id)}/media`;
    return `<div class="bin-thumb"><img loading="lazy" alt="" src="${escapeHtml(src)}"></div>`;
  }

  function binConfirm(row, isPhoto, purge) {
    const scope = !row ? "all" : isPhoto ? "photo" : "character";
    const linked = Boolean(isPhoto && row.character_in_recycle_bin);
    const revision = recycle.snapshot.recycle_bin_revision;
    const title = purge ? (row ? "彻底删除" : "清空回收站") : isPhoto ? "恢复照片" : "一键恢复角色";
    const copy = purge
      ? (scope === "character" ? "该角色和名下所有回收照片将一并彻底删除。" : "") + "彻底删除后将永久移出回收站且无法恢复；为保障历史投递记录安全，此操作不会删除你硬盘上的原始图片文件。"
      : (linked ? "原角色仍在回收站。将同时恢复原角色与这张照片，其他照片留在回收站。" : isPhoto ? "照片将回到原角色的相册。" : "仅恢复随角色删除的照片和参考图。") +
        (!isPhoto || linked ? "恢复后默认保持聊天共享与自动补图关闭，原会话授权不会恢复。" : "");
    lifeDialog({
      title: title + "？", copy, danger: purge, action: !purge && linked ? "连同原角色一并恢复" : title,
      submit: async () => {
        const target = scope === "all" ? { recycle_bin_revision: revision } : isPhoto ? { version_id: row.version_id } : { character_id: row.character_id };
        const path = purge ? "/recycle-bin/purge" : isPhoto
          ? `/recycle-bin/photos/${encodeURIComponent(row.version_id)}/restore`
          : `/recycle-bin/characters/${encodeURIComponent(row.character_id)}/restore`;
        const body = purge ? { scope, ...target } : isPhoto ? { restore_character: linked } : { delete_batch_id: row.delete_batch_id };
        await apiJSON(path, { method: "POST", body, idempotencyKey: uuid() });
        return purge ? "已永久移出回收站。" : "恢复成功。";
      },
    });
  }

  function renderRecycle() {
    const host = $("view-recycle");
    const bin = recycle.snapshot;
    if (!bin) {
      host.innerHTML = `<div class="card bin-empty">${recycle.error || "正在读取回收站…"} <button class="btn ghost sm" id="binReload">刷新</button></div>`;
      $("binReload").onclick = loadRecycle;
      return;
    }
    const photos = recycle.tab === "photos";
    const names = new Map([...state.chars, ...bin.characters].map(c => [c.character_id, c.display_name]));
    const owners = [...new Set(bin.photos.map(p => p.character_id))];
    if (!owners.includes(recycle.filter)) recycle.filter = "";
    const rows = photos ? bin.photos.filter(p => !recycle.filter || recycle.filter === p.character_id) : bin.characters;
    const cards = rows.map((row, i) => {
      const children = photos ? [] : bin.photos.filter(p => p.character_id === row.character_id);
      const image = photos ? row : children.find(p => p.version_id === row.cover_version_id) || children.find(p => p.original_available) || children[0];
      const name = escapeHtml(names.get(row.character_id) || "原角色");
      const time = escapeHtml(formatTime(photos ? row.removed_at : row.deleted_at));
      return `<article class="card bin-item">
        ${binThumb(image)}
        <div class="bin-info"><h3>${name}</h3>
          <p class="muted">${photos ? (row.delete_source === "single_delete" ? "单独删除" : "随角色删除") : children.length + " 张照片"} · ${time}</p>
          <div class="bin-actions">
            <button class="btn solid sm" data-restore="${i}">${photos ? "恢复照片" : "一键恢复角色"}</button>
            ${children.length ? '<button class="btn ghost sm" data-browse="' + i + '">查看照片</button>' : ""}
            <button class="btn ghost sm" data-purge="${i}">彻底删除</button>
          </div>
        </div></article>`;
    }).join("");
    host.innerHTML = `<div class="page-header"><div class="page-header-text"><h1>回收站</h1>
        <p>删除的内容会保留在这里，直到你手动清理。</p></div>
        <button class="btn ghost" id="binClear" ${bin.counts.total ? "" : "disabled"}>清空回收站</button></div>
      <div class="detail-tabs">
        <button class="detail-tab ${photos ? "" : "active"}" aria-pressed="${!photos}" id="binCharacters">已删除角色 · ${bin.characters.length}</button>
        <button class="detail-tab ${photos ? "active" : ""}" aria-pressed="${photos}" id="binPhotos">已删除照片 · ${bin.photos.length}</button>
      </div>
      ${photos && owners.length ? `<select id="binFilter" aria-label="按原角色筛选"><option value="">全部角色</option>${owners.map(id => `<option value="${escapeHtml(id)}" ${id === recycle.filter ? "selected" : ""}>${escapeHtml(names.get(id) || "原角色")}</option>`).join("")}</select>` : ""}
      ${cards ? `<div class="bin-grid ${photos ? "bin-photos" : ""}">${cards}</div>` : `<div class="card bin-empty">暂无已删除${photos ? "照片" : "角色"}</div>`}`;
    const select = (tab, filter = "") => {
      recycle.tab = tab;
      recycle.filter = filter;
      renderRecycle();
    };
    $("binCharacters").onclick = () => select("characters");
    $("binPhotos").onclick = () => select("photos");
    $("binClear").onclick = () => binConfirm(null, false, true);
    if ($("binFilter")) $("binFilter").onchange = event => select("photos", event.target.value);
    host.querySelectorAll("[data-browse]").forEach(btn => btn.onclick = () => select("photos", rows[btn.dataset.browse].character_id));
    host.querySelectorAll("[data-restore]").forEach(btn => btn.onclick = () => binConfirm(rows[btn.dataset.restore], photos, false));
    host.querySelectorAll("[data-purge]").forEach(btn => btn.onclick = () => binConfirm(rows[btn.dataset.purge], photos, true));
    host.querySelectorAll(".bin-thumb img").forEach(img => img.onerror = () => { img.parentElement.textContent = "原件暂不可用"; });
  }

  function renderAlbums() {
    const container = $("view-albums");
    if (!container) return;
    if (state.loading) {
      container.innerHTML = `
        <div class="page-header">
          <div class="page-header-text">
            <h1>角色管理</h1>
            <p>${renderLoadingInline("正在读取角色与相册数据…")}</p>
          </div>
        </div>
        ${renderSkeletonCards(3, "album")}
      `;
      return;
    }
    if (state.bootError) {
      container.innerHTML = `
        <div class="card callout error" style="margin-bottom:16px;">
          <strong>载入失败</strong>
          <p>${escapeHtml(state.bootError)}</p>
          <button class="btn solid sm" id="bootRetryBtn" type="button">重试</button>
        </div>`;
      const btn = $("bootRetryBtn");
      if (btn) btn.onclick = () => bootConsole();
      return;
    }

    const albumlessChars = state.chars.filter((c) => !c.album_id);

    // 确实空库（无任何角色，也无相册）
    if (state.albums.length === 0 && albumlessChars.length === 0) {
      container.innerHTML = `
        <div class="page-header">
          <div class="page-header-text">
            <h1>角色管理</h1>
            <p>为喜欢的角色建立相册、导入照片，再按需开放给聊天会话。</p>
          </div>
          <div class="page-actions">
            ${renderImportRoleButton("openImportRoleBtn")}
            <button class="btn ghost" id="openImportPackBtn" type="button">导入角色包</button>
            <button class="btn solid" id="openCreateAlbumBtn" type="button">+ 新建角色</button>
          </div>
        </div>
        <section class="card empty-hero">
          <div class="empty-hero-icon" aria-hidden="true">
            <svg class="icon" style="width:28px;height:28px;" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7">
              <rect x="3" y="4" width="18" height="16" rx="2.5"></rect>
              <circle cx="8.5" cy="9.5" r="1.5"></circle>
              <path d="M21 15l-4.5-4.5L9 18"></path>
            </svg>
          </div>
          <h2>还没有任何角色相册</h2>
          <p>这里只打理角色的视觉档案、相册与照片，不导入、修改或同步宿主人格、提示词、聊天记录与记忆。</p>
          <div class="page-actions" style="margin-top:4px;">
            <button class="btn solid lg" id="heroCreateAlbumBtn" type="button">+ 新建角色</button>
            <button class="btn ghost lg" id="heroGoStudioBtn" type="button">去生图工坊</button>
            <button class="btn ghost lg" id="heroGoAccessBtn" type="button">聊天接入</button>
          </div>
          <div class="empty-steps">
            <div class="step-card">
              <span class="step-num">1</span>
              <strong>新建角色与独立相册</strong>
              <p>仅需填写角色名，自动建好视觉档案与独立相册。</p>
            </div>
            <div class="step-card">
              <span class="step-num">2</span>
              <strong>导入单张日常照片</strong>
              <p>上传本地图片并补充简短描述，手动导图无需 API Key。</p>
            </div>
            <div class="step-card">
              <span class="step-num">3</span>
              <strong>去聊天接入开放权限</strong>
              <p>在「聊天接入」选择 4 档权限之一，再绑定最近会话。</p>
            </div>
          </div>
        </section>
      `;
      bindImportRoleButton("openImportRoleBtn");
      if ($("openImportPackBtn")) $("openImportPackBtn").onclick = () => openImportPackModal();
      const openCreate = () => openCreateAlbumModal();
      if ($("openCreateAlbumBtn")) $("openCreateAlbumBtn").onclick = openCreate;
      if ($("heroCreateAlbumBtn")) $("heroCreateAlbumBtn").onclick = openCreate;
      if ($("heroGoStudioBtn")) $("heroGoStudioBtn").onclick = () => switchNav("studio");
      if ($("heroGoAccessBtn")) $("heroGoAccessBtn").onclick = () => switchNav("access");
      return;
    }

    // 相册详情
    if (state.albumDetailOpen) {
      const album = getSelectedAlbum();
      if (album) {
        renderAlbumDetail(container, album);
        return;
      }
      state.albumDetailOpen = false;
    }

    // 角色列表（有册 + 无册独立呈现，不可按名字合并）
    const totalChars = state.albums.length + albumlessChars.length;
    const albumCardsHtml = state.albums
      .map((alb) => {
        const cover = pickAlbumCover(alb) || alb.photos[0];
        const badge = compactAccessBadgeFor(alb);
        const genOn = Boolean(alb.detail && alb.detail.configured && alb.detail.configured.generation && alb.detail.configured.generation.agent_enabled);
        const countLabel = alb.photosLoaded
          ? `相册照片 <strong>${alb.visibleCount}</strong>`
          : alb.photosError
            ? "照片读取失败"
            : alb.photosLoading
              ? renderLoadingInline("正在读取…")
              : "等待读取";
        const dailyCount = alb.baseLoaded && alb.baseLoaded.daily ? alb.baseCounts.daily : alb.dailyPhotos.length;
        const tryOnCount = alb.baseLoaded && alb.baseLoaded.try_on ? alb.baseCounts.try_on : alb.tryOnPhotos.length;
        const footStats = (alb.photosLoaded || (alb.baseLoaded && (alb.baseLoaded.daily || alb.baseLoaded.try_on)))
          ? `日常 ${dailyCount} · 试穿 ${tryOnCount}`
          : escapeHtml(albumModeLabel(alb.mode));
        return `
          <article class="card album-card" data-open-album="${escapeHtml(alb.albumId)}" tabindex="0" role="button" aria-label="进入 ${escapeHtml(alb.characterName)} 的相册">
            <div class="album-cover">
              ${
                cover
                  ? `<img src="${escapeHtml(cover.photoUrl)}" alt="${escapeHtml(alb.characterName)}" loading="lazy">`
                  : `<div class="album-cover-empty">
                      <svg class="icon" style="width:26px;height:26px;" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7">
                        <rect x="3" y="4" width="18" height="16" rx="2.5"></rect>
                        <circle cx="8.5" cy="9.5" r="1.5"></circle>
                        <path d="M21 15l-4.5-4.5L9 18"></path>
                      </svg>
                      <span>${alb.visibleCount ? "暂无封面" : "已建册 · 暂无照片"}</span>
                    </div>`
              }
            </div>
            <div class="album-body">
              <div class="album-title-row">
                <h3>${escapeHtml(alb.characterName)}</h3>
              </div>
              <div class="album-badges-row">
                <span class="${badge.cls}">${escapeHtml(badge.text)}</span>
                ${alb.mode === "upstream" ? `<span class="badge">同步已有角色</span>` : ""}
                ${genOn ? `<span class="badge ok">自动补图已开</span>` : ""}
              </div>
              <div class="album-meta-row">
                <span>${countLabel}</span>
              </div>
              <div class="album-foot">
                <span>${footStats}</span>
                ${roleTools(alb.characterId)}
              </div>
            </div>
          </article>
        `;
      })
      .join("");

    const albumlessCardsHtml = albumlessChars
      .map((c) => {
        const displayName = c.display_name || c.character_id;
        return `
          <article class="card album-card is-albumless" data-continue-character="${escapeHtml(c.character_id)}">
            <div class="album-cover">
              <div class="album-cover-empty">
                <svg class="icon" style="width:26px;height:26px;" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7">
                  <rect x="3" y="4" width="18" height="16" rx="2.5"></rect>
                  <path d="M12 8v8M8 12h8"></path>
                </svg>
                <span>尚未建立相册</span>
              </div>
              <div class="album-cover-badges">
                <span class="badge">待建册</span>
              </div>
            </div>
            <div class="album-body">
              <div class="album-title-row">
                <h3>${escapeHtml(displayName)}</h3>
              </div>
              <div class="album-meta-row">
                <span class="muted">已有视觉档案，可直接继续建册</span>
              </div>
              <div class="album-foot">
                <button class="btn solid sm" type="button" data-continue-btn="${escapeHtml(c.character_id)}">继续建册</button>
                ${roleTools(c.character_id)}
              </div>
            </div>
          </article>
        `;
      })
      .join("");

    const newCardHtml = `
      <button class="card album-card-new" id="gridCreateAlbumCard" type="button" aria-label="新建角色相册">
        <span class="album-card-new-icon" aria-hidden="true">+</span>
        <strong>新建角色相册</strong>
        <span>创建新角色并独立管理照片</span>
      </button>
    `;

    container.innerHTML = `
      <div class="page-header">
        <div class="page-header-text">
          <h1>角色管理</h1>
        </div>
        <div class="page-actions">
          ${renderImportRoleButton("openImportRoleBtn")}
          <button class="btn ghost" id="openImportPackBtn" type="button">导入角色包</button>
          <button class="btn solid" id="listCreateAlbumBtn" type="button">+ 新建角色</button>
        </div>
      </div>
      <div class="album-grid">
        ${albumCardsHtml}
        ${albumlessCardsHtml}
        ${newCardHtml}
      </div>
    `;
    bindImportRoleButton("openImportRoleBtn");
    if ($("openImportPackBtn")) $("openImportPackBtn").onclick = () => openImportPackModal();
    if ($("listCreateAlbumBtn")) $("listCreateAlbumBtn").onclick = () => openCreateAlbumModal();
    if ($("gridCreateAlbumCard")) $("gridCreateAlbumCard").onclick = () => openCreateAlbumModal();
    container.querySelectorAll(".album-card[data-open-album]").forEach((card) => {
      const openAlb = () => {
        state.selectedAlbumId = card.dataset.openAlbum;
        state.albumDetailOpen = true;
        state.detailTab = "album";
        state.photoPurpose = "all";
        state.photoHistory = "any";
        state.photoSceneTag = "";
        state.photoView = "";
        state.photoFilter = "all";
        const sel = getSelectedAlbum();
        state.searchKeyword = sel ? sel.searchedKeyword || "" : "";
        renderAlbums();
        updateHeader();
        if (sel && state.me && !state.loading) {
          void silentRefreshActiveView("album_open");
        }
      };
      card.onclick = (e) => {
        if (e && e.target && typeof e.target.closest === "function" && e.target.closest("button, a, input, select")) return;
        openAlb();
      };
      card.onkeydown = (e) => {
        if (e.target && e.target !== card) return;
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          openAlb();
        }
      };
    });
    container.querySelectorAll("[data-continue-btn]").forEach((btn) => {
      btn.onclick = (e) => {
        e.stopPropagation();
        const cid = btn.dataset.continueBtn;
        const ch = state.chars.find((item) => item.character_id === cid);
        if (ch) openCreateAlbumModal({ characterId: ch.character_id, displayName: ch.display_name || ch.character_id });
      };
    });
  }

  function filteredPhotos(album) {
    let list = Array.isArray(album.photos) ? album.photos.slice() : [];
    if (state.photoFilter === "unshared") list = list.filter((p) => p.history === "unshared");
    else if (state.photoFilter === "shared") list = list.filter((p) => p.history === "shared");
    return list;
  }

  async function copyAlbumId(album) {
    if (!album || !album.albumId) return false;
    try {
      if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
        await navigator.clipboard.writeText(album.albumId);
        showToast("相册 ID 已复制。", "ok");
        return true;
      }
      throw new Error("clipboard_unavailable");
    } catch (_) {
      showToast("无法复制相册 ID，请检查浏览器剪贴板权限。", "warn");
      return false;
    }
  }

  // 对齐 internal/taxonomy/taxonomy.go 的 CanonicalSceneTags（不含 default）。
  const COMMON_SCENES = [
    { value: "", label: "全部场景" },
    { value: "sofa", label: "沙发" },
    { value: "bed", label: "床边" },
    { value: "desk", label: "书桌" },
    { value: "balcony", label: "阳台" },
    { value: "kitchen", label: "厨房" },
    { value: "mirror", label: "镜子" },
    { value: "gaming", label: "电竞" },
    { value: "chores", label: "家务" },
  ];

  function buildSceneOptions(allMerged, activeScene) {
    const known = new Set(COMMON_SCENES.map((s) => s.value));
    const options = COMMON_SCENES.slice();
    const extras = new Set();
    if (Array.isArray(allMerged)) {
      for (const photo of allMerged) {
        const tag = String((photo && photo.scene_tag) || "").trim();
        if (tag && tag !== "default" && !known.has(tag)) extras.add(tag);
      }
    }
    const cur = String(activeScene || "").trim();
    if (cur && cur !== "default" && !known.has(cur)) extras.add(cur);
    for (const tag of Array.from(extras).sort()) {
      options.push({ value: tag, label: tag });
    }
    return options;
  }

  function renderSendIndicator(history) {
    if (history === "shared") return `<span class="send-indicator"><span class="send-dot" aria-hidden="true"></span><span title="历史曾发送，其他会话仍可分享">已发送</span></span>`;
    if (history === "unshared") return `<span class="send-indicator"><span class="send-dot is-unshared" aria-hidden="true"></span><span>未发送</span></span>`;
    return `<span class="send-indicator"><span class="send-dot is-unknown" aria-hidden="true"></span><span>状态未知</span></span>`;
  }

  function parseDownloadFilename(contentDisposition, fallback) {
    const raw = String(contentDisposition || "");
    const utf8Match = /filename\*\s*=\s*UTF-8''([^;\s]+)/i.exec(raw);
    if (utf8Match && utf8Match[1]) {
      try {
        const decoded = decodeURIComponent(utf8Match[1]).replace(/[\\/:*?"<>|]/g, "").trim();
        if (decoded) return decoded;
      } catch (_) {}
    }
    const asciiMatch = /filename\s*=\s*"?([^";\r\n]+)"?/i.exec(raw);
    if (asciiMatch && asciiMatch[1]) {
      const cleaned = asciiMatch[1].replace(/[\\/:*?"<>|]/g, "").trim();
      if (cleaned) return cleaned;
    }
    return fallback || "character-pack.zip";
  }

  function exportPackErrorMessage(code) {
    switch (code) {
      case "empty_pack":
        return "当前相册没有可导出的有效照片。";
      case "unsafe_media":
        return "部分照片无法安全清理隐私信息，导出已取消。";
      case "album_changed":
        return "相册内容在导出期间发生变化，请重试。";
      case "unsupported_profile":
        return "当前版本仅支持导出标准角色包。";
      case "manage_session_required":
        return "登录状态已过期，请重新从 DSH 打开相册中心。";
      case "not_found":
        return "未找到该角色相册。";
      default:
        return "角色包导出失败，请稍后重试。";
    }
  }

  async function exportCharacterPack(album) {
    if (!album || !album.albumId) return;
    if (state.exportPack && state.exportPack.busyAlbumId) return;
    state.exportPack.busyAlbumId = album.albumId;
    showToast("正在打包导出角色包，请稍候…", "info");
    renderAlbums();
    try {
      const res = await fetch("/manage/api/albums/" + encodeURIComponent(album.albumId) + "/character-pack", {
        method: "GET",
        credentials: "same-origin",
      });
      if (!res.ok) {
        let code = "";
        try {
          const data = await res.json();
          code = data && data.error && typeof data.error.code === "string" ? data.error.code : "";
        } catch (_) {}
        showToast(exportPackErrorMessage(code), "error");
        return;
      }
      const blob = await res.blob();
      const fileName = parseDownloadFilename(res.headers && res.headers.get ? res.headers.get("Content-Disposition") : "", "character-pack.zip");
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = fileName;
      a.rel = "noopener";
      a.style.display = "none";
      document.body.appendChild(a);
      a.click();
      document.body.removeChild(a);
      setTimeout(() => {
        try { URL.revokeObjectURL(url); } catch (_) {}
      }, 1000);
      showToast("已开始下载角色包。", "ok");
    } catch (_) {
      showToast("网络异常，角色包导出失败，请稍后重试。", "error");
    } finally {
      state.exportPack.busyAlbumId = "";
      renderAlbums();
    }
  }

  function packPreviewErrorMessage(status, code) {
    if (status === 413 || code === "payload_too_large") {
      return "角色包或图片超出大小/数量/像素限制，无法预览。";
    }
    if (code === "unsupported_profile") {
      return "当前版本仅支持 V1.2 标准角色包，暂不支持完整工程包。";
    }
    if (code === "album_changed") {
      return "目标相册在预览期间发生变化，请重新预览。";
    }
    if (code === "not_found") {
      return "目标相册不存在或当前空间无权访问。";
    }
    if (code === "manage_session_required") {
      return "管理会话已过期，请从 DSH 重新打开相册中心。";
    }
    if (code === "core_management_unavailable") {
      return "暂无法读取目标相册策略或清单，请稍后重试。";
    }
    if (status === 422 || code === "invalid_pack" || code === "invalid_argument") {
      return "角色包格式校验未通过（可能包含不安全路径、夹带参考文件、摘要不匹配或非标准清单）。";
    }
    return "角色包预览失败，请稍后重试。";
  }

  async function deleteStagedPackPreview(previewId) {
    const id = String(previewId || "").trim();
    if (!id) return;
    const headers = {};
    if (CSRF) headers["X-Tokilife-CSRF"] = CSRF;
    try {
      await fetch("/manage/api/character-packs/previews/" + encodeURIComponent(id), {
        method: "DELETE",
        credentials: "same-origin",
        headers,
      });
    } catch (_) {}
  }

  function albumPhotoTotalCount(alb) {
    if (!alb) return null;
    const baseLoaded = alb.baseLoaded || {};
    const baseCounts = alb.baseCounts || {};
    if (baseLoaded.daily || baseLoaded.try_on) {
      return (Number(baseCounts.daily) || 0) + (Number(baseCounts.try_on) || 0);
    }
    if (alb.photosLoaded) {
      const merged = Array.isArray(alb.allMergedPhotos) ? alb.allMergedPhotos.length : 0;
      return Math.max(merged, Number(alb.visibleCount) || 0);
    }
    return null;
  }

  function resolveAlbumDisplayName(alb) {
    if (!alb) return "";
    const direct = String(alb.characterName || "").trim();
    if (direct && direct !== alb.albumId) return direct;
    const ch = (state.chars || []).find((c) => c && (c.album_id === alb.albumId || c.character_id === alb.characterId));
    const fromChar = ch && ch.display_name ? String(ch.display_name).trim() : "";
    return fromChar || direct || "未命名角色";
  }

  function shortAlbumTail(albumId) {
    const clean = String(albumId || "").replace(/[^a-zA-Z0-9]/g, "");
    return clean.length > 4 ? clean.slice(-4) : clean;
  }

  function populatePackTargetSelect() {
    const sel = $("importPackTargetSelect");
    if (!sel) return;
    const albums = Array.isArray(state.albums) ? state.albums : [];
    const prev = state.packPreview.targetAlbumId || "";
    const nameCounts = new Map();
    for (const alb of albums) {
      const name = resolveAlbumDisplayName(alb);
      nameCounts.set(name, (nameCounts.get(name) || 0) + 1);
    }
    const opts = ['<option value="">导入为新角色</option>'];
    for (const alb of albums) {
      const name = resolveAlbumDisplayName(alb);
      const count = albumPhotoTotalCount(alb);
      const duplicate = (nameCounts.get(name) || 0) > 1;
      const tail = duplicate ? shortAlbumTail(alb.albumId) : "";
      const metaParts = [];
      if (count != null) metaParts.push(`${count} 张`);
      if (tail) metaParts.push(`#${tail}`);
      const label = metaParts.length > 0 ? `${name}（${metaParts.join(" · ")}）` : name;
      opts.push(`<option value="${escapeHtml(alb.albumId)}">${escapeHtml(label)}</option>`);
    }
    sel.innerHTML = opts.join("");
    sel.value = albums.some((a) => a.albumId === prev) ? prev : "";
  }

  function packAppendBlockedMessage(reason) {
    switch (String(reason || "").trim()) {
      case "sharing_enabled":
        return "当前相册的「允许在聊天中分享照片」开关处于开启状态（即使未绑定聊天会话也会阻止追加）。请先在「相册策略」中关闭该开关，或直接导入为新角色。";
      case "generation_enabled":
        return "当前相册已开启「自动补图」，请先在「相册策略」中关闭自动补图，或直接导入为新角色。";
      case "both_enabled":
        return "当前相册已开启「允许在聊天中分享照片」和「自动补图」，请先在「相册策略」中关闭这两项，或直接导入为新角色。";
      default:
        return "请先在「相册策略」中暂停共享或自动补图，或直接导入为新角色。";
    }
  }

  function packAppendBlockedActionLabel(reason) {
    switch (String(reason || "").trim()) {
      case "sharing_enabled":
        return "去相册策略关闭分享";
      case "generation_enabled":
        return "去相册策略关闭补图";
      case "both_enabled":
        return "去相册策略关闭这两项";
      default:
        return "前往相册策略";
    }
  }

  function packImportErrorMessage(status, code, field) {
    if (status === 410 || code === "preview_expired") {
      return "当前预览已过期或不可用，请重新上传预览后再导入。";
    }
    if (code === "append_blocked") {
      return packAppendBlockedMessage(field);
    }
    if (code === "album_changed") {
      return "目标相册在确认前发生变化，请重新预览后再追加导入。";
    }
    if (code === "idempotency_conflict") {
      return "当前导入请求正在处理或参数已变更，请勿重复提交，必要时请重新预览。";
    }
    if (code === "manage_session_required") {
      return "管理会话已过期，请从 DSH 重新打开相册中心。";
    }
    if (code === "not_found") {
      return "目标相册不存在或当前空间无权访问。";
    }
    if (code === "core_management_unavailable") {
      return "相册服务暂不可用，请稍后重试。";
    }
    if (status === 422 || code === "invalid_argument" || code === "invalid_pack") {
      return "导入参数或角色包校验未通过，请检查显示名或重新预览。";
    }
    return "角色包导入失败，请稍后重试。";
  }

  function packItemReasonLabel(reasonCode) {
    switch (String(reasonCode || "")) {
      case "duplicate_current": return "已存在相同照片，已跳过";
      case "conflict_removed": return "命中已撤销照片（撤销优先，拒绝恢复）";
      case "conflict_non_current": return "命中历史或缺失照片，未自动恢复";
      case "conflict_cross_purpose": return "跨用途重复冲突，未自动写入";
      case "album_changed": return "写入期间相册发生变化，已暂停";
      case "aborted": return "前序步骤中断，待续传";
      default:
        if (String(reasonCode || "").startsWith("append_blocked_")) {
          return "写入期间策略已开启，已暂停";
        }
        return reasonCode ? String(reasonCode) : "未完成";
    }
  }

  function renderPackGallery(p) {
    const gallery = $("packGallery");
    const photos = p.result?.photos;
    const id = photos?.length && !p.importResult ? p.previewId : "";
    gallery.classList.toggle("hidden", !id);
    if (gallery.dataset.preview === id) return;
    gallery.dataset.preview = id;
    const grid = $("packGrid");
    const filters = $("packFilters");
    grid.innerHTML = "";
    filters.innerHTML = "";
    if (!id) return;

    const groups = [["all", "全部"], ["daily", "日常"], ["try_on", "试穿"], ["reference", "角色参考图"]];
    function filterBy(kind) {
      const subset = (key) => photos.filter(photo => key === "all" || photo.purpose === key);
      filters.innerHTML = groups.map(([key, label]) =>
        `<button type="button" data-kind="${key}" aria-pressed="${key === kind}">${label} ${subset(key).length}</button>`
      ).join("");
      grid.innerHTML = subset(kind).map(photo => {
        const badge = photo.status === "duplicate" ? "重复" : photo.status === "conflict" ? "冲突" : "";
        return `<button type="button" data-index="${Number(photo.index)}">
          <img loading="lazy" src="${photoURL(photo)}" alt="${escapeHtml(photo.visual_summary)}">
          ${badge ? "<span>" + badge + "</span>" : ""}
        </button>`;
      }).join("");
      grid.scrollTop = 0;
    }
    function photoURL(photo) {
      return "/manage/api/character-packs/previews/" + encodeURIComponent(id) + "/photos/" + Number(photo.index);
    }
    filters.onclick = e => {
      const kind = e.target.dataset.kind;
      if (!kind) return;
      filterBy(kind);
      filters.querySelector?.('[aria-pressed="true"]')?.focus();
    };
    grid.onclick = e => {
      const button = e.target.closest("button[data-index]");
      if (!button) return;
      const photo = photos.find(item => item.index === Number(button.dataset.index));
      if (!photo) return;
      const dialog = $("packZoom");
      $("packLarge").src = photoURL(photo);
      $("packCaption").textContent = photo.visual_summary;
      dialog.onclose = () => {
        $("packLarge").removeAttribute("src");
        button.focus();
      };
      dialog.showModal();
    };
    filterBy("all");
  }

  function renderPackPreviewModal() {
    const p = state.packPreview;
    const errEl = $("importPackError");
    const blockedEl = $("importPackBlocked");
    const blockedActionsEl = $("importPackBlockedActions");
    const warnEl = $("importPackWarnings");
    const resEl = $("importPackResult");
    const coverEl = $("importPackCoverImg");
    const nameEl = $("importPackDisplayName");
    const statsEl = $("importPackStats");
    const expiryEl = $("importPackExpiry");
    const modeNewEl = $("importPackModeNew");
    const modeAppendEl = $("importPackModeAppend");
    const modeAppendLabel = $("importPackModeAppendLabel");
    const newNameField = $("importPackNewNameField");
    const newNameInput = $("importPackNewNameInput");
    const fileInputEl = $("importPackFileInput");
    const targetSelectEl = $("importPackTargetSelect");
    const confirmBtn = $("importPackConfirmBtn");
    const outcomeEl = $("importPackOutcome");
    const progressEl = $("importPackProgress");
    const progressTextEl = $("importPackProgressText");
    const progressBarEl = $("importPackProgressBar");

    // Lock file and target selectors while an import request is in flight (D-B05).
    const selected = Boolean(p.file);
    $("packChoose").disabled = Boolean(p.importing);
    $("packChoose").textContent = selected ? "更换文件" : "选择文件";
    $("packFileName").textContent = selected ? p.file.name || "角色包.zip" : "尚未选择文件";
    $("packUploadIcon").classList.toggle("hidden", selected);
    $("packZipIcon").classList.toggle("hidden", !selected);
    $("packFileState").textContent = p.busy ? "校验中…" : p.result ? "✓ 已校验" : "";
    renderPackGallery(p);
    if (fileInputEl) fileInputEl.disabled = Boolean(p.importing);
    if (targetSelectEl) targetSelectEl.disabled = Boolean(p.importing);

    if (progressEl) {
      if (p.busy || p.importing) {
        let text = "正在处理，请稍候…";
        let indeterminate = true;
        let pct = 0;
        if (p.importing) {
          const total = p.result && Number.isFinite(Number(p.result.total_count))
            ? Number(p.result.total_count)
            : ((Number(p.result && p.result.daily_count) || 0) + (Number(p.result && p.result.try_on_count) || 0) + (Number(p.result && p.result.reference_count) || 0));
          text = p.resuming
            ? "正在续传未完成照片到相册，请稍候…"
            : (total > 0 ? `正在导入 ${total} 张照片到相册，请稍候…` : "正在导入照片到相册，请稍候…");
          indeterminate = true;
        } else if (p.progressPhase === "uploading" && Number.isFinite(p.uploadPercent)) {
          pct = Math.max(0, Math.min(100, Math.round(p.uploadPercent)));
          text = `正在上传角色包 ${pct}%`;
          indeterminate = false;
        } else if (p.progressPhase === "switching") {
          text = "正在核对目标相册策略与重复照片…";
          indeterminate = true;
        } else if (p.progressPhase === "validating") {
          text = "上传完成，正在做安全校验与图片解码…";
          indeterminate = true;
        } else {
          text = "正在上传并校验角色包，请稍候…";
          indeterminate = true;
        }
        progressEl.classList.remove("hidden");
        if (progressTextEl) progressTextEl.textContent = text;
        if (progressBarEl) {
          if (indeterminate) {
            progressBarEl.classList.add("is-indeterminate");
            progressBarEl.style.width = "";
          } else {
            progressBarEl.classList.remove("is-indeterminate");
            progressBarEl.style.width = `${pct}%`;
          }
        }
      } else {
        progressEl.classList.add("hidden");
        if (progressTextEl) progressTextEl.textContent = "";
        if (progressBarEl) {
          progressBarEl.classList.remove("is-indeterminate");
          progressBarEl.style.width = "0%";
        }
      }
    }
    const outcomeTitleEl = $("importPackOutcomeTitle");
    const outcomeStatsEl = $("importPackOutcomeStats");
    const outcomeListEl = $("importPackOutcomeList");
    const outcomeActionsEl = $("importPackOutcomeActions");

    if (errEl) {
      if (p.error) {
        errEl.textContent = p.error;
        errEl.classList.remove("hidden");
      } else {
        errEl.textContent = "";
        errEl.classList.add("hidden");
      }
    }

    const r = p.result;
    const imp = p.importResult;

    if (outcomeEl) {
      if (imp) {
        outcomeEl.classList.remove("hidden");
        const isPartial = imp.status === "partial";
        const note = $("packCoverNote");
        const warnings = Array.isArray(imp.warnings) ? imp.warnings : [];
        note.hidden = isPartial || !warnings.some(code => ["cover_revision_conflict", "cover_not_applied"].includes(code));
        note.textContent = warnings.includes("cover_revision_conflict")
          ? "导入期间角色资料已更新，已保留你的封面选择。"
          : "照片已导入，封面未能设置。可在照片详情中重新选择。";
        if (outcomeTitleEl) {
          outcomeTitleEl.textContent = isPartial
            ? "导入部分完成，可继续导入未完成项"
            : (imp.mode === "new" ? "新角色导入完成（共享与自动补图默认关闭）" : "追加导入完成");
        }
        if (outcomeStatsEl) {
          outcomeStatsEl.innerHTML = [
            `<span>新增 <strong>${escapeHtml(String(imp.added ?? 0))}</strong> 张</span>`,
            `<span>跳过 <strong>${escapeHtml(String(imp.skipped ?? 0))}</strong> 张</span>`,
            `<span>冲突 <strong>${escapeHtml(String(imp.conflict ?? 0))}</strong> 张</span>`,
            `<span>失败 <strong>${escapeHtml(String(imp.failed ?? 0))}</strong> 张</span>`,
          ].join("");
        }
        const items = Array.isArray(imp.items) ? imp.items : [];
        const notable = items.filter((it) => it && it.status !== "added");
        if (outcomeListEl) {
          if (notable.length > 0) {
            outcomeListEl.innerHTML = notable
              .map((it) => `<li>${escapeHtml(it.file || "")}：${escapeHtml(packItemReasonLabel(it.reason_code))}</li>`)
              .join("");
            outcomeListEl.classList.remove("hidden");
          } else {
            outcomeListEl.innerHTML = "";
            outcomeListEl.classList.add("hidden");
          }
        }
        if (outcomeActionsEl) {
          const buttons = [];
          if (isPartial && imp.resume_token) {
            buttons.push(`<button class="btn solid" id="importPackResumeBtn" type="button"${p.importing ? " disabled" : ""}>${p.importing ? "正在续传…" : "继续导入未完成项"}</button>`);
          }
          if (!isPartial && imp.mode === "new" && imp.album_id) {
            buttons.push(`<button class="btn solid" id="importPackGoAccessBtn" type="button">前往开启聊天接入</button>`);
          }
          outcomeActionsEl.innerHTML = buttons.join("");
          if ($("importPackResumeBtn")) {
            $("importPackResumeBtn").onclick = () => submitPackImport({ resume: true });
          }
          if ($("importPackGoAccessBtn")) {
            $("importPackGoAccessBtn").onclick = async () => {
              const targetAlbumId = String(imp.album_id || "");
              await closeImportPackModal();
              if (targetAlbumId) {
                state.access.albumId = targetAlbumId;
                switchNav("access");
              }
            };
          }
        }
      } else {
        outcomeEl.classList.add("hidden");
        if (outcomeTitleEl) outcomeTitleEl.textContent = "";
        if (outcomeStatsEl) outcomeStatsEl.innerHTML = "";
        if (outcomeListEl) {
          outcomeListEl.innerHTML = "";
          outcomeListEl.classList.add("hidden");
        }
        if (outcomeActionsEl) outcomeActionsEl.innerHTML = "";
      }
    }

    if (!r) {
      if (confirmBtn) {
        confirmBtn.disabled = true;
        confirmBtn.textContent = "确认导入";
      }
      if (resEl) resEl.classList.add("hidden");
      if (blockedEl) {
        blockedEl.innerHTML = "";
        blockedEl.textContent = "";
        blockedEl.classList.add("hidden");
      }
      if (blockedActionsEl) {
        blockedActionsEl.innerHTML = "";
        blockedActionsEl.classList.add("hidden");
      }
      if (warnEl) {
        warnEl.innerHTML = "";
        warnEl.classList.add("hidden");
      }
      if (modeAppendEl) modeAppendEl.disabled = true;
      if (modeAppendLabel) modeAppendLabel.classList.add("is-disabled");
      if (modeNewEl) modeNewEl.checked = true;
      if (newNameField) newNameField.classList.add("hidden");
      return;
    }

    if (resEl) resEl.classList.remove("hidden");
    if (coverEl) {
      coverEl.src = r.cover_preview_url || "";
      coverEl.alt = (r.display_name || "角色") + " 封面预览";
    }
    if (nameEl) nameEl.textContent = r.display_name || "未命名角色";
    if (statsEl) {
      const hasTarget = r.target_album_id != null && r.target_album_id !== "";
      const dupText = hasTarget && r.duplicate_count != null ? String(r.duplicate_count) : "—";
      const confText = hasTarget && r.conflict_count != null ? String(r.conflict_count) : "—";
      statsEl.innerHTML = [
        `<span>日常 <strong>${escapeHtml(String(r.daily_count ?? 0))}</strong> 张</span>`,
        `<span>试穿 <strong>${escapeHtml(String(r.try_on_count ?? 0))}</strong> 张</span>`,
        `<span>角色参考图 <strong>${escapeHtml(String(r.reference_count ?? 0))}</strong> 张</span>`,
        hasTarget
          ? `<span>重复 <strong>${escapeHtml(dupText)}</strong> 张</span><span>冲突 <strong>${escapeHtml(confText)}</strong> 张</span>`
          : `<span>未选定目标（重复/冲突待选目标后核对）</span>`,
      ].join("");
    }
    if (expiryEl) {
      expiryEl.textContent = r.expires_at ? `预览暂存有效期至：${formatTime(r.expires_at)}` : "请核对信息后点击「确认导入」。";
    }

    if (blockedEl) {
      if (r.append_allowed === false) {
        blockedEl.innerHTML = noticeHTML("block", "当前暂不可追加", `<p>${escapeHtml(packAppendBlockedMessage(r.append_blocked_reason))}</p>`);
        blockedEl.classList.remove("hidden");
      } else {
        blockedEl.innerHTML = "";
        blockedEl.textContent = "";
        blockedEl.classList.add("hidden");
      }
    }
    if (blockedActionsEl) {
      const targetId = String(r.target_album_id || p.targetAlbumId || "");
      if (r.append_allowed === false && targetId) {
        const label = packAppendBlockedActionLabel(r.append_blocked_reason);
        blockedActionsEl.innerHTML = `<button class="btn shortcut" id="importPackGoPolicyBtn" type="button">${escapeHtml(label)}</button>`;
        blockedActionsEl.classList.remove("hidden");
        const goPolicyBtn = $("importPackGoPolicyBtn");
        if (goPolicyBtn) {
          goPolicyBtn.onclick = async () => {
            await closeImportPackModal();
            state.policy.albumId = targetId;
            switchNav("settings");
          };
        }
      } else {
        blockedActionsEl.innerHTML = "";
        blockedActionsEl.classList.add("hidden");
      }
    }

    const canAppend = r.append_allowed === true;
    if (!canAppend && p.mode === "append") {
      p.mode = "new";
    }
    if (modeAppendEl) {
      modeAppendEl.disabled = !canAppend || p.importing || Boolean(imp);
      modeAppendEl.checked = canAppend && p.mode === "append";
    }
    if (modeNewEl) {
      modeNewEl.disabled = p.importing || Boolean(imp);
      modeNewEl.checked = p.mode !== "append";
    }
    if (modeAppendLabel) {
      if (canAppend) modeAppendLabel.classList.remove("is-disabled");
      else modeAppendLabel.classList.add("is-disabled");
    }

    if (newNameField) {
      if (p.mode === "new" && !imp) {
        newNameField.classList.remove("hidden");
      } else {
        newNameField.classList.add("hidden");
      }
    }
    if (newNameInput) {
      if (newNameInput.value !== p.displayName) {
        newNameInput.value = p.displayName || "";
      }
      newNameInput.disabled = p.importing || Boolean(imp);
    }

    if (warnEl) {
      const warnings = Array.isArray(r.warnings) ? r.warnings : [];
      if (warnings.length > 0) {
        warnEl.innerHTML = noticeHTML("info", "导入提示", warnings.map((w) => `<p>${escapeHtml(w.message || w.code || "")}</p>`).join(""));
        warnEl.classList.remove("hidden");
      } else {
        warnEl.innerHTML = "";
        warnEl.textContent = "";
        warnEl.classList.add("hidden");
      }
    }

    if (confirmBtn) {
      const hasValidName = p.mode === "append" || String(p.displayName || "").trim() !== "";
      const canSubmit = Boolean(p.previewId) && !p.busy && !p.importing && !imp && hasValidName;
      confirmBtn.disabled = !canSubmit;
      confirmBtn.textContent = p.importing ? "导入中…" : "确认导入";
    }
  }

  function uploadPackPreviewRequest(formData, headers, onProgress) {
    if (typeof XMLHttpRequest === "function") {
      return new Promise((resolve, reject) => {
        const xhr = new XMLHttpRequest();
        xhr.open("POST", "/manage/api/character-packs/preview", true);
        xhr.withCredentials = true;
        if (headers && typeof headers === "object") {
          for (const [k, v] of Object.entries(headers)) {
            if (v) xhr.setRequestHeader(k, v);
          }
        }
        if (xhr.upload) {
          xhr.upload.onprogress = (e) => {
            if (e && e.lengthComputable && e.total > 0) {
              const pct = Math.min(99, Math.round((e.loaded / e.total) * 100));
              onProgress("uploading", pct);
            }
          };
          xhr.upload.onload = () => {
            onProgress("validating", 100);
          };
        }
        xhr.onload = () => {
          const status = xhr.status || 0;
          const text = xhr.responseText || "";
          resolve({
            ok: status >= 200 && status < 300,
            status,
            json: async () => JSON.parse(text),
          });
        };
        xhr.onerror = () => reject(new Error("network_error"));
        xhr.onabort = () => reject(new Error("aborted"));
        xhr.send(formData);
      });
    }
    return fetch("/manage/api/character-packs/preview", {
      method: "POST",
      credentials: "same-origin",
      headers,
      body: formData,
    });
  }

  async function switchPackPreviewTarget() {
    const p = state.packPreview;
    if (!p.open || p.importing) return;
    const sourcePreviewId = String(p.previewId || "");
    if (!sourcePreviewId) {
      if (p.file) return requestPackPreview();
      return;
    }

    const seq = ++p.seq;
    p.importSeq += 1;
    p.previewId = "";
    p.busy = true;
    p.progressPhase = "switching";
    p.uploadPercent = null;
    p.error = "";
    p.result = null;
    p.importResult = null;
    p.importing = false;
    p.resuming = false;
    p.idempotencyKey = "";
    p.mode = "new";
    renderPackPreviewModal();

    const headers = { "Content-Type": "application/json" };
    if (CSRF) headers["X-Tokilife-CSRF"] = CSRF;
    let shouldFallbackToUpload = false;

    try {
      const res = await fetch("/manage/api/character-packs/preview", {
        method: "POST",
        credentials: "same-origin",
        headers,
        body: JSON.stringify({
          source_preview_id: sourcePreviewId,
          album_id: String(p.targetAlbumId || ""),
        }),
      });
      if (!res.ok) {
        if (seq !== p.seq || !p.open) return;
        let code = "";
        try {
          const errData = await res.json();
          code = errData && errData.error && errData.error.code ? String(errData.error.code) : "";
        } catch (_) {}
        if (res.status === 410 || code === "preview_expired") {
          shouldFallbackToUpload = Boolean(p.file);
          if (!shouldFallbackToUpload) {
            p.error = "当前预览已过期，请重新上传角色包后再预览。";
          }
        } else {
          p.error = packPreviewErrorMessage(res.status, code);
          p.result = null;
        }
      } else {
        let data = null;
        try {
          data = await res.json();
        } catch (_) {
          if (seq !== p.seq || !p.open) return;
          p.error = packPreviewErrorMessage(res.status, "");
          p.result = null;
          return;
        }
        if (seq !== p.seq || !p.open) {
          if (data && data.preview_id) {
            await deleteStagedPackPreview(data.preview_id);
          }
          return;
        }
        p.result = data;
        p.previewId = data && data.preview_id ? String(data.preview_id) : "";
        p.displayName = data && data.display_name ? String(data.display_name) : "";
        p.mode = "new";
        p.idempotencyKey = p.previewId ? uuid() : "";
        p.error = "";
      }
    } catch (_) {
      if (seq !== p.seq || !p.open) return;
      p.error = "网络异常，切换目标相册核对失败，请稍后重试。";
      p.result = null;
    } finally {
      if (seq === p.seq && p.open) {
        p.busy = false;
        p.progressPhase = "";
        p.uploadPercent = null;
        renderPackPreviewModal();
      }
    }

    if (shouldFallbackToUpload && seq === p.seq && p.open && p.file) {
      return requestPackPreview();
    }
  }

  async function requestPackPreview() {
    const p = state.packPreview;
    if (!p.file || !p.open || p.importing) return;

    // Immediately advance and capture seq before any async cleanup or fetch so
    // rapid target switches and modal closes invalidate prior in-flight calls.
    const seq = ++p.seq;
    p.importSeq += 1;
    const prevId = p.previewId;
    p.previewId = "";
    p.busy = true;
    p.progressPhase = typeof XMLHttpRequest === "function" ? "uploading" : "validating";
    p.uploadPercent = typeof XMLHttpRequest === "function" ? 0 : null;
    p.error = "";
    p.result = null;
    p.importResult = null;
    p.importing = false;
    p.resuming = false;
    p.idempotencyKey = "";
    p.mode = "new";
    renderPackPreviewModal();

    const fd = new FormData();
    fd.append("file", p.file);
    if (p.targetAlbumId) {
      fd.append("album_id", p.targetAlbumId);
    }
    const headers = {};
    if (CSRF) headers["X-Tokilife-CSRF"] = CSRF;

    if (prevId) {
      await deleteStagedPackPreview(prevId);
      if (seq !== p.seq || !p.open) return;
    }

    try {
      const res = await uploadPackPreviewRequest(fd, headers, (phase, pct) => {
        if (seq !== p.seq || !p.open || !p.busy) return;
        p.progressPhase = phase;
        p.uploadPercent = pct;
        renderPackPreviewModal();
      });
      if (!res.ok) {
        if (seq !== p.seq || !p.open) return;
        let code = "";
        try {
          const data = await res.json();
          code = data && data.error && data.error.code ? String(data.error.code) : "";
        } catch (_) {}
        p.error = packPreviewErrorMessage(res.status, code);
        p.result = null;
        return;
      }
      // Always parse preview_id even if the request became stale while in flight,
      // so orphaned server-side staged previews are always deleted via DELETE.
      let data = null;
      try {
        data = await res.json();
      } catch (_) {
        if (seq !== p.seq || !p.open) return;
        p.error = packPreviewErrorMessage(res.status, "");
        p.result = null;
        return;
      }
      if (seq !== p.seq || !p.open) {
        if (data && data.preview_id) {
          await deleteStagedPackPreview(data.preview_id);
        }
        return;
      }
      p.result = data;
      p.previewId = data && data.preview_id ? String(data.preview_id) : "";
      p.displayName = data && data.display_name ? String(data.display_name) : "";
      p.mode = "new";
      p.idempotencyKey = p.previewId ? uuid() : "";
      p.error = "";
    } catch (_) {
      if (seq !== p.seq || !p.open) return;
      p.error = "网络异常，角色包预览失败，请稍后重试。";
      p.result = null;
    } finally {
      if (seq === p.seq && p.open) {
        p.busy = false;
        p.progressPhase = "";
        p.uploadPercent = null;
        renderPackPreviewModal();
      }
    }
  }

  async function submitPackImport({ resume = false } = {}) {
    const p = state.packPreview;
    if (!p.open || p.importing || !p.previewId || !p.result) return;
    const mode = p.mode === "append" ? "append" : "new";
    if (mode === "append" && p.result.append_allowed !== true) {
      p.error = packAppendBlockedMessage(p.result.append_blocked_reason);
      p.mode = "new";
      renderPackPreviewModal();
      return;
    }
    const displayName = mode === "new" ? String(p.displayName || "").trim() : "";
    if (mode === "new" && !displayName) {
      p.error = "请填写新角色显示名。";
      renderPackPreviewModal();
      return;
    }
    if (!p.idempotencyKey) {
      p.idempotencyKey = uuid();
    }
    const body = {
      preview_id: p.previewId,
      mode,
      idempotency_key: p.idempotencyKey,
    };
    if (mode === "new") {
      body.display_name = displayName;
    } else {
      body.album_id = String(p.result.target_album_id || p.targetAlbumId || "");
    }
    if (resume && p.importResult && p.importResult.resume_token) {
      body.resume_token = String(p.importResult.resume_token);
    }

    const reqSeq = ++p.importSeq;
    const reqPreviewId = p.previewId;
    p.importing = true;
    p.resuming = Boolean(resume);
    p.error = "";
    renderPackPreviewModal();

    const headers = {
      "Content-Type": "application/json",
      "Idempotency-Key": p.idempotencyKey,
    };
    if (CSRF) headers["X-Tokilife-CSRF"] = CSRF;

    try {
      const res = await fetch("/manage/api/character-packs/import", {
        method: "POST",
        credentials: "same-origin",
        headers,
        body: JSON.stringify(body),
      });
      let data = null;
      try {
        data = await res.json();
      } catch (_) {}
      // Ignore stale import responses if modal closed or preview switched (D-B05).
      if (reqSeq !== p.importSeq || reqPreviewId !== p.previewId || !p.open) {
        return;
      }
      if (!res.ok) {
        const code = data && data.error && data.error.code ? String(data.error.code) : "";
        const field = data && data.error && data.error.field ? String(data.error.field) : "";
        p.error = packImportErrorMessage(res.status, code, field);
        if (res.status === 409 && code === "append_blocked") {
          p.result = { ...p.result, append_allowed: false, append_blocked_reason: field };
          p.mode = "new";
        } else if (res.status === 410 || (res.status === 409 && code === "album_changed")) {
          p.previewId = "";
          p.result = null;
          p.importResult = null;
        }
        return;
      }
      p.importResult = data;
      p.error = "";
      if (data && data.status === "completed") {
        // Server has already consumed and removed the staged preview file.
        p.previewId = "";
      }
      p.importing = false;
      p.resuming = false;
      renderPackPreviewModal();
      const shouldRefresh = Boolean(data && (data.status === "completed" || Number(data.added || 0) > 0));
      if (shouldRefresh) {
        try {
          await refreshAllData();
        } catch (_) {
          try {
            await loadMe();
          } catch (_) {}
          renderAll();
        }
        if (p.open) {
          populatePackTargetSelect();
          renderPackPreviewModal();
        }
      }
    } catch (_) {
      if (reqSeq !== p.importSeq || reqPreviewId !== p.previewId || !p.open) {
        return;
      }
      p.error = "网络异常，角色包导入失败，请稍后重试。";
    } finally {
      if (reqSeq === p.importSeq && p.open) {
        p.importing = false;
        p.resuming = false;
        renderPackPreviewModal();
      }
    }
  }

  function openImportPackModal() {
    const p = state.packPreview;
    const prevId = p.previewId;
    p.seq += 1;
    p.importSeq += 1;
    p.previewId = "";
    p.open = true;
    p.busy = false;
    p.progressPhase = "";
    p.uploadPercent = null;
    p.importing = false;
    p.resuming = false;
    p.error = "";
    p.result = null;
    p.importResult = null;
    p.file = null;
    p.targetAlbumId = "";
    p.mode = "new";
    p.displayName = "";
    p.idempotencyKey = "";
    const fileInput = $("importPackFileInput");
    if (fileInput) fileInput.value = "";
    const nameInput = $("importPackNewNameInput");
    if (nameInput) nameInput.value = "";
    populatePackTargetSelect();
    renderPackPreviewModal();
    openModal("importPackModal");
    if (prevId) {
      deleteStagedPackPreview(prevId);
    }
  }

  async function closeImportPackModal() {
    const p = state.packPreview;
    const prevId = p.previewId;
    p.seq += 1;
    p.importSeq += 1;
    p.open = false;
    p.file = null;
    p.targetAlbumId = "";
    p.busy = false;
    p.progressPhase = "";
    p.uploadPercent = null;
    p.importing = false;
    p.resuming = false;
    p.error = "";
    p.result = null;
    p.importResult = null;
    p.previewId = "";
    p.mode = "new";
    p.displayName = "";
    p.idempotencyKey = "";
    const fileInput = $("importPackFileInput");
    if (fileInput) fileInput.value = "";
    const nameInput = $("importPackNewNameInput");
    if (nameInput) nameInput.value = "";
    const coverEl = $("importPackCoverImg");
    if (coverEl) coverEl.removeAttribute("src");
    closeModal("importPackModal");
    if (prevId) {
      await deleteStagedPackPreview(prevId);
    }
  }

  function renderAlbumDetail(container, album) {
    ensureAlbumLanes(album);
    ensureAlbumBaseState(album);
    const badge = accessBadgeFor(album);
    const cachedAuth = state.authzCache[album.albumId];
    const isGranted = Boolean(cachedAuth && cachedAuth.granted);
    const cover = pickAlbumCover(album) || album.photos[0];
    const activeTab = state.detailTab === "outfit" ? "outfit" : "album";
    const activePurpose = album.activePurpose || "all";
    const activeHistory = album.searchedHistory || "any";
    const activeScene = album.searchedSceneTag || "";
    const activeView = album.searchedView || "";
    const hasFilters = Boolean(album.hasActiveFilters);
    const photos = filteredPhotos(album);
    const dailyLane = album.lanes.daily;
    const tryOnLane = album.lanes.try_on;
    const allMerged = Array.isArray(album.allMergedPhotos) ? album.allMergedPhotos : album.photos;
    const allHasMore = Boolean(album.dailyNextCursor || album.tryOnNextCursor);
    const allTabReady = Boolean(album.dailyLoaded && album.tryOnLoaded);
    const hasMore =
      activePurpose === "daily"
        ? Boolean(album.dailyNextCursor)
        : activePurpose === "try_on"
          ? Boolean(album.tryOnNextCursor)
          : allHasMore;
    const refPhotos = Array.isArray(album.referencePhotos) ? album.referencePhotos : [];
    const hasPartialError = Boolean(album.dailyError || album.tryOnError || album.referenceError);
    const isAlbumConfirmedEmpty =
      !hasFilters &&
      !hasPartialError &&
      !album.photosLoading &&
      album.baseLoaded.daily &&
      album.baseLoaded.try_on &&
      album.baseCounts.daily === 0 &&
      album.baseCounts.try_on === 0 &&
      album.baseCounts.reference === 0 &&
      allMerged.length === 0;
    const avatarHtml = cover
      ? `<img src="${escapeHtml(cover.photoUrl)}" alt="${escapeHtml(album.characterName)}">`
      : `<svg class="icon" style="width:24px;height:24px;" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><rect x="3" y="4" width="18" height="16" rx="2.5"></rect><circle cx="8.5" cy="9.5" r="1.5"></circle><path d="M21 15l-4.5-4.5L9 18"></path></svg>`;

    const countSummary = hasFilters
      ? `当前筛选已加载 <strong>${allMerged.length}</strong> 张`
      : allHasMore || !allTabReady
        ? `已加载 <strong>${allMerged.length}</strong> 张（总可见 ${album.visibleCount || allMerged.length}）`
        : `日常 ${album.dailyPhotos.length} · 试穿 ${album.tryOnPhotos.length}${refPhotos.length ? ` · 角色参考图 ${refPhotos.length}` : ""}${album.visibleCount && album.visibleCount > (album.dailyPhotos.length + album.tryOnPhotos.length) ? `（总可见 ${album.visibleCount}）` : ""}`;

    const sceneOptions = buildSceneOptions(allMerged, activeScene);
    const sceneSelectOptions = sceneOptions
      .map((s) => `<option value="${escapeHtml(s.value)}" ${activeScene === s.value ? "selected" : ""}>${escapeHtml(s.label)}</option>`)
      .join("");

    const albumTabBody =
      isAlbumConfirmedEmpty
        ? `
          <section class="card album-empty-photos">
            <div class="empty-hero-icon" aria-hidden="true">
              <svg class="icon" style="width:26px;height:26px;" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7">
                <path d="M12 16V6m0 0l-4 4m4-4l4 4"></path>
                <path d="M4 16.5v1A2.5 2.5 0 0 0 6.5 20h11a2.5 2.5 0 0 0 2.5-2.5v-1"></path>
              </svg>
            </div>
            <h2>相册已建立，还没有照片</h2>
            <p class="muted" style="max-width:520px;">你可以直接导入一张本地照片快速完成体验，或前往生图工坊制作新照片。手动导入照片无需开启自动补图，也不需要 API Key。</p>
            <div class="page-actions" style="margin-top:6px;">
              <button class="btn solid" id="emptyImportPhotoBtn" type="button">+ 导入第一张照片</button>
              <button class="btn ghost" id="emptyGoStudioBtn" type="button">生成照片</button>
            </div>
          </section>
        `
        : `
          <div class="filter-bar">
            <div class="filter-tabs" role="tablist" aria-label="按用途筛选照片">
              <button class="filter-tab ${activePurpose === "all" ? "active" : ""}" data-purpose="all" type="button">${allHasMore || !allTabReady ? "全部已加载" : "全部"} (${allMerged.length})</button>
              <button class="filter-tab ${activePurpose === "daily" ? "active" : ""}" data-purpose="daily" type="button">日常 (${album.dailyPhotos.length})</button>
              <button class="filter-tab ${activePurpose === "try_on" ? "active" : ""}" data-purpose="try_on" type="button">试穿 (${album.tryOnPhotos.length})</button>
              <button class="filter-tab ${activePurpose === "reference" ? "active" : ""}" data-purpose="reference" type="button">角色参考图 (${refPhotos.length})</button>
            </div>
            <div class="filter-controls">
              <select id="albumHistorySelect" class="filter-select" aria-label="发送状态">
                <option value="any" ${activeHistory === "any" ? "selected" : ""}>全部发送状态</option>
                <option value="unshared" ${activeHistory === "unshared" ? "selected" : ""}>未发送</option>
                <option value="shared" ${activeHistory === "shared" ? "selected" : ""}>已发送</option>
              </select>
              <select id="albumSceneSelect" class="filter-select" aria-label="场景">
                ${sceneSelectOptions}
              </select>
              <select id="albumViewSelect" class="filter-select" aria-label="拍摄视角">
                <option value="" ${activeView === "" ? "selected" : ""}>全部视角</option>
                <option value="mirror" ${activeView === "mirror" ? "selected" : ""}>对镜</option>
                <option value="selfie" ${activeView === "selfie" ? "selected" : ""}>自拍</option>
                <option value="pov" ${activeView === "pov" ? "selected" : ""}>第一人称</option>
              </select>
              <input id="albumSearchInput" class="filter-input" type="search" placeholder="按照片描述搜索" value="${escapeHtml(state.searchKeyword)}">
              <button class="btn ghost sm" id="albumSearchBtn" type="button">搜索</button>
              ${hasFilters ? `<button class="btn ghost sm" id="albumFilterClearBtn" type="button">清空</button>` : ""}
            </div>
          </div>
          ${
            album.dailyError
              ? `<div class="card callout error" style="margin-bottom:10px;display:flex;align-items:center;justify-content:space-between;gap:10px;">
                  <span>日常照片查询失败：${escapeHtml(album.dailyError)}</span>
                  <button class="btn ghost sm" id="retryDailyLaneBtn" type="button">重试日常</button>
                </div>`
              : ""
          }
          ${
            album.tryOnError
              ? `<div class="card callout error" style="margin-bottom:10px;display:flex;align-items:center;justify-content:space-between;gap:10px;">
                  <span>试穿照片查询失败：${escapeHtml(album.tryOnError)}</span>
                  <button class="btn ghost sm" id="retryTryOnLaneBtn" type="button">重试试穿</button>
                </div>`
              : ""
          }
          ${
            photos.length === 0
              ? hasPartialError
                ? `<div class="card album-empty-photos"><p class="muted">查询失败，请点击上方重试按钮。</p></div>`
                : album.photosLoading
                  ? `<div style="margin-bottom:12px;">${renderLoadingInline("正在加载照片…")}</div>${renderSkeletonCards(4, "photo")}`
                  : `<div class="card album-empty-photos"><p class="muted">${album.searchedKeyword ? `未找到包含「${escapeHtml(album.searchedKeyword)}」的照片。` : hasFilters ? "当前筛选条件下暂无匹配照片。" : activePurpose === "reference" ? "当前还没有角色参考图（正脸锚图 / 全身立绘）。" : activePurpose === "try_on" ? "当前分类下还没有试穿照片。" : activePurpose === "daily" ? "当前分类下还没有日常照片。" : "当前还没有照片。"}</p></div>`
              : `
                <div class="photo-grid">
                  ${photos
                    .map(
                      (photo) => {
                        const isRef = isReferencePhoto(photo);
                        const isTryOn = !isRef && photo.purpose === "try_on";
                        const summaryText = formatPhotoCardSummary(photo.visual_summary);
                        const sceneTagLower = String(photo.scene_tag || "").trim().toLowerCase();
                        const badgeText = isRef
                          ? (photo.reference_kind === "face" || sceneTagLower === "portrait_anchor" || summaryText.startsWith("正脸锚图") ? "角色参考图 · 正脸" : photo.reference_kind === "character_art" || sceneTagLower === "fullbody_transparent" || summaryText.startsWith("全身透明立绘") ? "角色参考图 · 立绘" : "角色参考图")
                          : (isTryOn ? "试穿照片" : "日常照片");
                        const badgeCls = isRef ? "badge-readonly" : isTryOn ? "" : "accent";
                        const metaHtml = isRef
                          ? '<span class="muted">仅作生图参考 · 不参与聊天发图</span>'
                          : renderSendIndicator(photo.history);
                        return `
                    <article class="card photo-card${isRef ? " is-reference" : ""}">
                      <div class="photo-thumb" data-version-id="${escapeHtml(photo.version_id)}" role="button" tabindex="0" aria-label="查看大图">
                        <img src="${escapeHtml(photo.photoUrl)}" alt="${escapeHtml(summaryText || "照片")}" loading="lazy">
                        <span class="photo-usage-badge badge ${badgeCls}">${badgeText}</span>
                      </div>
                      <div class="photo-info">
                        <p class="photo-desc">${escapeHtml(summaryText)}</p>
                        <div class="photo-meta">
                          ${metaHtml}
                        </div>
                      </div>
                    </article>
                  `;
                      }
                    )
                    .join("")}
                </div>
                `
          }
          ${hasMore ? '<div class="page-actions" style="margin-top:16px;"><button class="btn ghost" id="albumLoadMoreBtn" type="button">加载更多</button></div>' : ""}
        `;

    const outfitLane = ensureAlbumOutfitLane(album);
    const outfitTabBody = `
      <div class="card card-subtle" style="margin-bottom:14px;">
        <div class="card-bd" style="display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap;">
          <div>
            <strong>专属试穿照</strong>
            <p class="hint" style="margin-top:4px;">这里只展示当前角色可读的专属试穿照。公共服装、空镜与白模素材请在生图工坊查看；独立形象参考库将在后续版本提供。</p>
          </div>
          <button class="btn ghost sm" id="outfitGoStudioBtn" type="button">去生图工坊</button>
        </div>
      </div>
      ${
        outfitLane.error
          ? `<div class="card callout error" style="margin-bottom:12px;display:flex;align-items:center;justify-content:space-between;gap:10px;">
              <span>试穿照查询失败：${escapeHtml(outfitLane.error)}</span>
              <button class="btn ghost sm" id="retryTryOnLaneBtn" type="button">重试</button>
            </div>`
          : ""
      }
      ${
        outfitLane.items.length === 0
          ? outfitLane.loading || (!outfitLane.error && !outfitLane.loaded)
            ? `<div style="margin-bottom:12px;">${renderLoadingInline("正在加载试穿照…")}</div>${renderSkeletonCards(4, "tryon")}`
            : `<div class="card album-empty-photos"><p class="muted">${outfitLane.error ? "试穿照加载失败，请点击上方重试。" : "当前角色还没有专属试穿照。"}</p></div>`
          : `
            <div class="tryon-grid">
              ${outfitLane.items
                .map(
                  (photo) => `
                  <article class="card photo-card tryon-card">
                    <div class="photo-thumb" data-version-id="${escapeHtml(photo.version_id)}" role="button" tabindex="0" aria-label="查看大图">
                      <img src="${escapeHtml(photo.photoUrl)}" alt="${escapeHtml(formatPhotoCardSummary(photo.visual_summary) || "试穿照")}" loading="lazy">
                    </div>
                    <div class="photo-info">
                      <p class="photo-desc">${escapeHtml(formatPhotoCardSummary(photo.visual_summary))}</p>
                      <div class="photo-meta">${renderSendIndicator(photo.history)}</div>
                    </div>
                  </article>
                `
                )
                .join("")}
            </div>
          `
      }
      ${outfitLane.nextCursor ? '<div class="page-actions" style="margin-top:16px;"><button class="btn ghost" id="tryOnLoadMoreBtn" type="button">加载更多试穿照</button></div>' : ""}
    `;

    container.innerHTML = `
      <section class="card detail-summary">
        <div class="detail-identity">
          <div class="detail-avatar">${avatarHtml}</div>
          <div style="min-width:0;">
            <div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap;">
              <h1>${escapeHtml(album.characterName)}</h1>${roleTool(album.characterId)}
              <span class="${badge.cls}">${escapeHtml(badge.text)}</span>
              <button class="btn ghost sm copy-id-btn" id="copyAlbumIdBtn" type="button">复制相册 ID</button>
            </div>
            <div class="detail-stats">
              <span class="detail-stat-item">${countSummary}</span>
              <span class="detail-stat-item">${escapeHtml(albumModeLabel(album.mode))}${album.timezone ? ` · ${escapeHtml(album.timezone)}` : ""}</span>
            </div>
            ${album.detailError ? `<p class="muted" style="color:var(--danger);margin-top:6px;">相册详情读取失败：${escapeHtml(album.detailError)}</p>` : ""}
          </div>
        </div>
        <div class="page-actions">
          ${!isGranted ? `<button class="btn ghost" id="detailGoAccessBtn" type="button">去聊天接入</button>` : `<button class="btn ghost" id="detailGoAccessBtn" type="button">聊天接入</button>`}
          <button class="btn ghost" id="detailGoStudioBtn" type="button">生成照片</button>
          <button class="btn ghost" id="detailExportPackBtn" type="button" title="角色包包含日常照、试穿照及正脸和立绘参考图"${state.exportPack && state.exportPack.busyAlbumId === album.albumId ? ' disabled aria-busy="true"' : ""}>${state.exportPack && state.exportPack.busyAlbumId === album.albumId ? '<span class="tk-spinner sm" aria-hidden="true"></span> 正在打包导出…' : "导出角色包"}</button>
          <button class="btn solid" id="detailImportPhotoBtn" type="button">+ 导入单张照片</button>
        </div>
      </section>

      <div class="detail-tabs" role="tablist" aria-label="角色详情分页">
        <button class="detail-tab ${activeTab === "album" ? "active" : ""}" data-detail-tab="album" type="button" role="tab" aria-selected="${activeTab === "album"}">生活相册</button>
        <button class="detail-tab ${activeTab === "outfit" ? "active" : ""}" data-detail-tab="outfit" type="button" role="tab" aria-selected="${activeTab === "outfit"}">形象与穿搭</button>
      </div>

      ${activeTab === "outfit" ? outfitTabBody : albumTabBody}
      <div class="role-danger-zone"><span>危险操作</span><button type="button" class="btn danger sm" data-role-action="delete" data-role-id="${escapeHtml(album.characterId)}">删除角色</button></div>
    `;

    const runSearch = async (overrides = {}) => {
      const nextPurpose = overrides.purpose != null ? overrides.purpose : album.activePurpose || "all";
      const nextHistory = overrides.history != null ? overrides.history : $("albumHistorySelect") ? $("albumHistorySelect").value : album.searchedHistory || "any";
      const sceneSelectVal = $("albumSceneSelect") ? $("albumSceneSelect").value : "";
      const nextScene = overrides.sceneTag != null ? overrides.sceneTag : sceneSelectVal || album.searchedSceneTag || "";
      const nextView = overrides.view != null ? overrides.view : $("albumViewSelect") ? $("albumViewSelect").value : album.searchedView || "";
      const nextKeyword = overrides.keyword != null ? overrides.keyword : $("albumSearchInput") ? $("albumSearchInput").value.trim() : state.searchKeyword;
      state.searchKeyword = nextKeyword;
      state.photoPurpose = nextPurpose;
      state.photoHistory = nextHistory;
      state.photoSceneTag = nextScene;
      state.photoView = nextView;
      await searchAlbumPhotos(album, { purpose: nextPurpose, history: nextHistory, sceneTag: nextScene, view: nextView, keyword: nextKeyword });
      renderAlbums();
      renderGuide();
    };

    if ($("copyAlbumIdBtn")) $("copyAlbumIdBtn").onclick = () => copyAlbumId(album);
    if ($("detailGoAccessBtn")) {
      $("detailGoAccessBtn").onclick = () => {
        state.access.albumId = album.albumId;
        switchNav("access");
      };
    }
    const goStudioWithTarget = () => {
      state.selectedAlbumId = album.albumId;
      state.studio.forceClearPreviewOnMount = true;
      switchNav("studio");
      if (state.studio.canvas) {
        state.studio.forceClearPreviewOnMount = false;
        syncStudioTargetAlbum(true);
      }
    };
    if ($("detailGoStudioBtn")) $("detailGoStudioBtn").onclick = goStudioWithTarget;
    if ($("outfitGoStudioBtn")) $("outfitGoStudioBtn").onclick = goStudioWithTarget;
    if ($("emptyGoStudioBtn")) $("emptyGoStudioBtn").onclick = goStudioWithTarget;
    if ($("detailExportPackBtn")) $("detailExportPackBtn").onclick = () => exportCharacterPack(album);
    if ($("detailImportPhotoBtn")) $("detailImportPhotoBtn").onclick = openImportPhotoModal;
    if ($("emptyImportPhotoBtn")) $("emptyImportPhotoBtn").onclick = openImportPhotoModal;

    container.querySelectorAll(".detail-tab[data-detail-tab]").forEach((btn) => {
      btn.onclick = async () => {
        const nextTab = btn.dataset.detailTab;
        state.detailTab = nextTab;
        renderAlbums();
        if (nextTab === "outfit") {
          const outfit = ensureAlbumOutfitLane(album);
          const ready = outfit.loaded && outfit.queryKey === outfitQueryKey(album.albumId) && !outfit.error;
          if (!ready && !outfit.loading) {
            await loadOutfitLane(album, { append: false });
            renderAlbums();
          }
        }
      };
    });
    container.querySelectorAll(".filter-tab[data-purpose]").forEach((btn) => {
      btn.onclick = async () => {
        const nextPurpose = btn.dataset.purpose;
        album.activePurpose = nextPurpose;
        state.photoPurpose = nextPurpose;
        mergeAlbumPhotos(album);
        renderAlbums();
        const query = currentAlbumQuery(album);
        const needDaily = (nextPurpose === "daily" || nextPurpose === "all") && !isLaneCurrent(album, "daily", query);
        const needTryOn = (nextPurpose === "try_on" || nextPurpose === "all") && !isLaneCurrent(album, "try_on", query);
        const needRef = (nextPurpose === "reference" || nextPurpose === "all") && !isLaneCurrent(album, "reference", query);
        if (needDaily || needTryOn || needRef) {
          await searchAlbumPhotos(album, { purpose: nextPurpose, ...query, onlyStale: true });
          renderAlbums();
        }
      };
    });
    if ($("albumHistorySelect")) $("albumHistorySelect").onchange = (e) => runSearch({ history: e.target.value });
    if ($("albumSceneSelect")) {
      $("albumSceneSelect").onchange = (e) => {
        runSearch({ sceneTag: e.target.value });
      };
    }
    if ($("albumViewSelect")) $("albumViewSelect").onchange = (e) => runSearch({ view: e.target.value });
    if ($("albumSearchBtn")) $("albumSearchBtn").onclick = () => runSearch();
    if ($("albumSearchInput")) {
      $("albumSearchInput").onkeydown = (e) => {
        if (e.key === "Enter") {
          e.preventDefault();
          runSearch({ keyword: e.target.value.trim() });
        }
      };
    }
    if ($("albumFilterClearBtn")) {
      $("albumFilterClearBtn").onclick = () => {
        if ($("albumSceneSelect")) $("albumSceneSelect").value = "";
        runSearch({ history: "any", sceneTag: "", view: "", keyword: "" });
      };
    }
    if ($("retryDailyLaneBtn")) {
      $("retryDailyLaneBtn").onclick = async () => {
        await searchAlbumLane(album, "daily", {
          history: album.searchedHistory || "any",
          sceneTag: album.searchedSceneTag || "",
          view: album.searchedView || "",
          keyword: album.searchedKeyword || "",
        });
        renderAlbums();
      };
    }
    if ($("retryTryOnLaneBtn")) {
      $("retryTryOnLaneBtn").onclick = async () => {
        if (state.detailTab === "outfit") {
          await loadOutfitLane(album, { append: false });
        } else {
          await searchAlbumLane(album, "try_on", currentAlbumQuery(album));
        }
        renderAlbums();
      };
    }
    const more = $("albumLoadMoreBtn");
    if (more) {
      more.onclick = async () => {
        more.disabled = true;
        more.textContent = "正在加载…";
        await searchAlbumPhotos(album, { append: true });
        renderAlbums();
      };
    }
    const moreTryOn = $("tryOnLoadMoreBtn");
    if (moreTryOn) {
      moreTryOn.onclick = async () => {
        moreTryOn.disabled = true;
        moreTryOn.textContent = "正在加载…";
        await loadOutfitLane(album, { append: true });
        renderAlbums();
      };
    }
    container.querySelectorAll(".photo-thumb[data-version-id]").forEach((el) => {
      const openPreview = () => openLightbox(album, el.dataset.versionId);
      el.onclick = openPreview;
      el.onkeydown = (e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          openPreview();
        }
      };
    });
  }

  // -------------------------------------------------------------------------
  // 大图预览与删除
  // -------------------------------------------------------------------------

  function findAlbumPhotoByVersionId(album, versionId) {
    if (!album || !versionId) return null;
    const lanes = ensureAlbumLanes(album);
    const outfit = ensureAlbumOutfitLane(album);
    const sources = [
      { list: album.allMergedPhotos, hint: "" },
      { list: album.photos, hint: "" },
      { list: outfit.items, hint: "try_on" },
      { list: lanes.try_on.items, hint: "try_on" },
      { list: lanes.daily.items, hint: "daily" },
      { list: lanes.reference ? lanes.reference.items : [], hint: "reference" },
      { list: album.tryOnPhotos, hint: "try_on" },
      { list: album.dailyPhotos, hint: "daily" },
      { list: album.referencePhotos, hint: "reference" },
    ];
    for (const src of sources) {
      if (!Array.isArray(src.list)) continue;
      const item = src.list.find((p) => p && p.version_id === versionId);
      if (item) {
        const purpose = isReferencePhoto(item) ? "reference" : (item.purpose === "try_on" || item.purpose === "daily" || item.purpose === "reference" ? item.purpose : src.hint || "daily");
        return { item, purpose };
      }
    }
    return null;
  }

  // 灯箱可以关闭和重开，删除请求的生命周期独立于弹窗实例。
  const pendingPhotoDeletes = new Set();

  function photoDeleteKey(albumId, versionId) {
    return JSON.stringify([albumId, versionId]);
  }

  function syncLightboxDeleteButton() {
    const lb = state.lightbox;
    if (!lb.item) return;
    lb.busy = pendingPhotoDeletes.has(photoDeleteKey(lb.albumId, lb.item.version_id));
    const btn = $("lightboxDeleteBtn");
    if (btn) {
      btn.disabled = lb.busy;
      btn.textContent = lb.busy ? "删除中…" : "删除这张照片";
    }
  }

  function openLightbox(album, versionId) {
    const found = findAlbumPhotoByVersionId(album, versionId);
    if (!found) return;
    const { item, purpose } = found;
    const isRef = purpose === "reference" || isReferencePhoto(item);
    const isTryOn = !isRef && purpose === "try_on";
    const usageLabel = isRef ? "角色参考图" : isTryOn ? "试穿照片" : "日常照片";
    state.lightbox = { albumId: album.albumId, item: { ...item, purpose }, src: item.photoUrl, busy: false, error: "" };
    $("lightboxImg").src = item.photoUrl;
    $("lightboxImg").alt = item.visual_summary || usageLabel;
    $("lightboxTitle").textContent = "照片详情";
    $("lightboxBadge").textContent = usageLabel;
    $("lightboxBadge").className = isRef ? "badge badge-readonly" : isTryOn ? "badge" : "badge accent";
    $("lightboxDesc").textContent = item.visual_summary || "（无描述）";
    const sendState = isRef ? "不参与聊天发图（仅作生图参考）" : item.history === "shared" ? "已发送（历史记录，按会话独立去重）" : item.history === "unshared" ? "未发送" : "发送记录未知";
    $("lightboxMeta").textContent = `用途：${usageLabel} · 发送状态：${sendState}`;
    syncLightboxDeleteButton();
    bindPhotoCover(album, item);
    openModal("lightboxModal");
  }

  async function deleteLightboxPhoto() {
    const lb = state.lightbox;
    if (!lb.albumId || !lb.item || lb.busy) return;
    const album = getAlbum(lb.albumId);
    if (!album) return;
    const revision = lb.item.revision;
    if (revision == null) {
      showToast("照片信息还没加载完整，请刷新页面后再试。", "warn");
      return;
    }
    const targetAlbumId = album.albumId;
    const targetVersionId = lb.item.version_id;
    const targetPurpose = lb.item.purpose || "";
    const key = photoDeleteKey(targetAlbumId, targetVersionId);
    if (pendingPhotoDeletes.has(key)) return;
    pendingPhotoDeletes.add(key);
    syncLightboxDeleteButton();
    try {
      await apiJSON(`/albums/${encodeURIComponent(targetAlbumId)}/photos/${encodeURIComponent(targetVersionId)}`, {
        method: "DELETE",
        ifMatch: `"${revision}"`,
        idempotencyKey: uuid(),
      });
    } catch (err) {
      showToast(err.message, "warn");
      return;
    } finally {
      pendingPhotoDeletes.delete(key);
      syncLightboxDeleteButton();
    }

    // DELETE 已成功：立即关闭灯箱、清除本地旧引用，并阻止删除前的迟到查询复活旧卡。
    loadRecycle();
    removePhotoFromAlbumState(album, targetVersionId, targetPurpose);
    renderAlbums();

    try {
      await loadMe();
      const fresh = getAlbum(targetAlbumId);
      if (fresh) {
        await loadAlbumDetail(fresh);
        const query = currentAlbumQuery(fresh);
        await Promise.all([
          searchAlbumLane(fresh, "daily", query, { append: false }),
          searchAlbumLane(fresh, "try_on", query, { append: false }),
          searchAlbumLane(fresh, "reference", query, { append: false }),
          ...(fresh.hasActiveFilters || state.detailTab === "outfit" ? [loadOutfitLane(fresh, { append: false })] : []),
        ]);
      }
      if (state.access.albumId && state.access.loadedOnce) await loadAccessStatus({ silent: true });
      if (state.policy.albumId) await loadPolicy(state.policy.albumId);
      renderAll();
      showToast("照片已删除。", "ok");
    } catch (_) {
      renderAll();
      showToast("照片已删除，但列表刷新失败，请刷新页面重试（无需重复删除）。", "warn");
    }
  }

  // -------------------------------------------------------------------------
  // 新建角色相册
  // -------------------------------------------------------------------------

  // 建角色与建册的内部幂等重试上下文（独立保存，避免污染 state.create 草稿键集）
  let createRetry = { existingName: "", charKey: "", charBody: "", albumKey: "", albumBody: "", albumCharId: "", albumTimezone: "", albumMode: "standalone" };

  function openCreateAlbumModal(opts = {}) {
    const existingCharId = opts && opts.characterId ? String(opts.characterId) : "";
    const existingName = opts && opts.displayName ? String(opts.displayName) : "";
    const reuseAlbumAttempt = existingCharId && createRetry.albumCharId === existingCharId && createRetry.albumKey && createRetry.albumBody;
    createRetry = {
      existingName,
      charKey: "",
      charBody: "",
      albumKey: reuseAlbumAttempt ? createRetry.albumKey : "",
      albumBody: reuseAlbumAttempt ? createRetry.albumBody : "",
      albumCharId: reuseAlbumAttempt ? createRetry.albumCharId : "",
      albumTimezone: reuseAlbumAttempt ? createRetry.albumTimezone : "",
      albumMode: reuseAlbumAttempt ? createRetry.albumMode : "standalone",
    };
    state.create = {
      existing: existingCharId || "__new__",
      name: "",
      mode: "standalone",
      busy: false,
      error: "",
    };
    renderCreateModal();
    openModal("createAlbumModal");
  }

  // 新建相册不再在弹窗里选时区：优先使用当前会话已生效的内存偏好（兼容存储写入失败），
  // 未修改时读取「系统设置 → 通用与时区」保存的默认偏好；没有手动偏好时按当前本机 IANA 时区识别。
  // 提交体仍为 {mode, timezone}，不写空时区。
  function resolveNewAlbumTimezone() {
    const sys = state.system;
    const override = sys && sys.tzSessionOverride;
    if (override) {
      if (override.mode === "manual" && isValidIanaTimezone(override.timezone)) {
        return { timezone: String(override.timezone).trim(), mode: "manual", error: "" };
      }
      const detected = detectBrowserTimezone();
      if (detected && isValidIanaTimezone(detected)) {
        return { timezone: detected, mode: "auto", error: "" };
      }
      return {
        timezone: "",
        mode: override.mode,
        error: "无法自动识别本机时区，请先在「系统设置 → 通用与时区」手动选择默认时区后再创建。",
      };
    }
    const pref = readTzPreference();
    if (pref.mode === "manual" && isValidIanaTimezone(pref.timezone)) {
      return { timezone: String(pref.timezone).trim(), mode: "manual", error: "" };
    }
    const detected = detectBrowserTimezone();
    if (detected && isValidIanaTimezone(detected)) {
      return { timezone: detected, mode: "auto", error: "" };
    }
    return {
      timezone: "",
      mode: pref.mode,
      error: "无法自动识别本机时区，请先在「系统设置 → 通用与时区」手动选择默认时区后再创建。",
    };
  }

  function renderCreateModal() {
    const st = state.create;
    const isNew = !st.existing || st.existing === "__new__";
    const titleEl = $("createAlbumTitle");
    if (titleEl) titleEl.textContent = isNew ? "新建角色" : "继续建册";
    const nameField = $("createAlbumNameField");
    if (nameField) nameField.style.display = isNew ? "" : "none";
    const nameInput = $("createAlbumName");
    if (nameInput) nameInput.value = st.name || "";
    const continueInfo = $("createAlbumContinueInfo");
    if (continueInfo) {
      if (isNew) {
        continueInfo.classList.add("hidden");
        continueInfo.textContent = "";
      } else {
        const ch = state.chars.find((c) => c.character_id === st.existing);
        const label = createRetry.existingName || (ch && ch.display_name) || st.existing;
        continueInfo.textContent = `将为已有视觉档案「${label}」继续建立独立相册，不会重复创建角色。`;
        continueInfo.classList.remove("hidden");
      }
    }
    const errEl = $("createAlbumError");
    if (errEl) {
      errEl.textContent = st.error || "";
      errEl.classList.toggle("hidden", !st.error);
    }
    const submit = $("createAlbumSubmitBtn");
    if (submit) {
      submit.disabled = st.busy;
      submit.textContent = st.busy ? (isNew ? "正在创建…" : "正在建册…") : isNew ? "创建角色" : "继续建册";
    }
    const cancel = $("createAlbumCancelBtn");
    if (cancel) cancel.disabled = st.busy;
  }

  async function submitCreateAlbum() {
    const st = state.create;
    if (st.busy) return;
    st.error = "";
    if (state.bootError) {
      // 初始加载失败（含上次操作状态不可确认）时不接受新写入；先重试刷新。
      st.error = "载入失败，暂时无法确认上次操作的状态，请先重试刷新后再提交。";
      renderCreateModal();
      return;
    }
    const useExisting = Boolean(st.existing && st.existing !== "__new__");
    const name = String(st.name || "").trim();
    if (!useExisting && !name) {
      st.error = "请填写角色名称。";
      renderCreateModal();
      return;
    }
    const mode = createRetry.albumCharId && useExisting && createRetry.albumCharId === st.existing
      ? createRetry.albumMode || "standalone"
      : st.mode || "standalone";
    if (mode !== "standalone" && mode !== "upstream") {
      st.error = "请选择相册类型。";
      renderCreateModal();
      return;
    }

    // 同一角色建册重试时复用原时区、原键和原体，避免偏好变更导致幂等漂移。
    const reusingAlbumAttempt = Boolean(useExisting && createRetry.albumCharId === st.existing && createRetry.albumKey && createRetry.albumBody);
    let tz = reusingAlbumAttempt ? createRetry.albumTimezone : "";
    if (!tz) {
      const tzResult = resolveNewAlbumTimezone();
      if (!tzResult.timezone) {
        st.error = tzResult.error || "无法确定新相册的时区，请先在「系统设置 → 通用与时区」手动选择默认时区后再创建。";
        renderCreateModal();
        return;
      }
      tz = tzResult.timezone;
    }

    st.busy = true;
    renderCreateModal();
    try {
      let characterId = useExisting ? st.existing : "";
      if (!useExisting) {
        const charBody = JSON.stringify({ display_name: name });
        const charKey = createRetry.charBody === charBody && createRetry.charKey ? createRetry.charKey : uuid();
        createRetry.charBody = charBody;
        createRetry.charKey = charKey;
        const { data } = await apiJSON("/characters", {
          method: "POST",
          body: { display_name: name },
          idempotencyKey: charKey,
        });
        characterId = (data.data && data.data.character_id) || (data.character && data.character.character_id) || "";
        if (!characterId) throw new ApiError("invalid_response", "角色已经创建好了，但暂时没有拿到角色信息，请刷新后查看待确认提示。");
        // R02 成功后立即锁定已创建角色身份，后续任何 R03 失败或重开均不得重复建角色。
        st.existing = characterId;
        createRetry.existingName = name;
        createRetry.charKey = "";
        createRetry.charBody = "";
        await ackTrustedPendingAfterSuccess();
      }

      if (createRetry.albumCharId !== characterId || !createRetry.albumKey || !createRetry.albumBody) {
        createRetry.albumCharId = characterId;
        createRetry.albumMode = mode;
        createRetry.albumTimezone = tz;
        createRetry.albumKey = uuid();
        createRetry.albumBody = JSON.stringify({ mode, timezone: tz, sharing: { enabled: false } });
      }
      await apiJSON(`/characters/${encodeURIComponent(characterId)}/album`, {
        method: "PUT",
        body: JSON.parse(createRetry.albumBody),
        idempotencyKey: createRetry.albumKey,
      });
      createRetry.albumKey = "";
      createRetry.albumBody = "";
      createRetry.albumCharId = "";
      createRetry.albumTimezone = "";
      createRetry.albumMode = "standalone";
      await ackTrustedPendingAfterSuccess();
      await refreshAllData();
      closeModal("createAlbumModal");
      const created = state.chars.find((c) => c.character_id === characterId);
      if (created && created.album_id) {
        state.selectedAlbumId = created.album_id;
        if (state.activeNav !== "studio") state.albumDetailOpen = true;
        if (state.activeNav === "studio" && state.studio.canvas) {
          syncStudioTargetAlbum();
        }
      }
      renderAll();
      showToast("角色相册已创建。", "ok");
    } catch (err) {
      st.error = err.message;
      // 409 冲突或 R03 失败时回读最新状态，并同步更新角色列表与界面，
      // 保证关闭弹窗即可看到已建成的无册角色和「继续建册」入口。
      await loadMe().catch(() => {});
      syncAlbumsFromChars();
      renderAlbums();
      renderPendingBanner();
      renderGuide();
      updateHeader();
    }
    st.busy = false;
    renderCreateModal();
  }

  // -------------------------------------------------------------------------
  // 导入单张照片
  // -------------------------------------------------------------------------

  function resetImportDraft() {
    if (state.importDraft.previewUrl) {
      try { URL.revokeObjectURL(state.importDraft.previewUrl); } catch (_) { /* ignore */ }
    }
    state.importDraft = { file: null, previewUrl: "", desc: "", busy: false, error: "", fileName: "", size: 0, sha256: "", key: "" };
  }

  function openImportPhotoModal() {
    resetImportDraft();
    const album = getSelectedAlbum();
    if (!album) {
      showToast("请先创建一个角色相册，再导入照片。", "warn");
      return;
    }
    if ($("importPhotoTitle")) $("importPhotoTitle").textContent = `导入单张照片 · ${album.characterName}`;
    renderImportModal();
    openModal("importPhotoModal");
  }

  function renderImportModal() {
    const d = state.importDraft;
    const input = $("importPhotoInput");
    if (input) input.value = "";
    const box = $("importPreviewBox");
    const img = $("importPreviewImg");
    const meta = $("importPreviewMeta");
    $("importDropzone")?.classList.toggle("hidden", !!d.previewUrl);
    if (box) box.classList.toggle("hidden", !d.previewUrl);
    if (!d.previewUrl) {
      img?.removeAttribute("src");
      if (meta) meta.textContent = "";
    }
    for (const id of ["importRemoveBtn", "importReplaceBtn"]) {
      if ($(id)) $(id).disabled = d.busy;
    }
    if (d.previewUrl) {
      if (img) img.src = d.previewUrl;
      if (meta) meta.textContent = `${d.fileName} · ${formatBytes(d.size)}`;
    }
    const desc = $("importPhotoDesc");
    if (desc) desc.value = d.desc;
    const errEl = $("importPhotoError");
    if (errEl) {
      errEl.textContent = d.error || "";
      errEl.classList.toggle("hidden", !d.error);
    }
    const submit = $("importPhotoSubmitBtn");
    if (submit) {
      submit.disabled = d.busy;
      submit.textContent = d.busy ? "正在导入…" : "导入相册";
    }
    const cancel = $("importPhotoCancelBtn");
    if (cancel) cancel.disabled = d.busy;
  }

  function setImportFile(file) {
    const d = state.importDraft;
    if (!file || d.busy) return;
    d.error = "";
    if (!/^image\/(png|jpeg|webp|gif)$/i.test(file.type || "")) {
      d.error = "仅支持 PNG / JPEG / WebP / GIF 图片。";
      renderImportModal();
      return;
    }
    if (file.size <= 0 || file.size > 20 * 1024 * 1024) {
      d.error = "图片大小需在 0 到 20 MB 之间。";
      renderImportModal();
      return;
    }
    if (d.previewUrl) {
      try { URL.revokeObjectURL(d.previewUrl); } catch (_) { /* ignore */ }
    }
    d.file = file;
    d.fileName = file.name || "photo";
    d.size = file.size;
    d.previewUrl = URL.createObjectURL(file);
    d.sha256 = "";
    d.key = "";
    renderImportModal();
  }

  async function submitImportPhoto() {
    const d = state.importDraft;
    if (d.busy) return;
    const album = getSelectedAlbum();
    if (!album) {
      d.error = "没有选中的角色相册。";
      renderImportModal();
      return;
    }
    d.error = "";
    if (!d.file) {
      d.error = "请先选择一张图片文件。";
      renderImportModal();
      return;
    }
    const desc = String(d.desc || "").trim();
    if (!desc) {
      d.error = "请填写照片描述，角色找照片时会用到它。";
      renderImportModal();
      return;
    }
    if (desc.length > 2000) {
      d.error = "照片描述不能超过 2000 字。";
      renderImportModal();
      return;
    }
    d.busy = true;
    renderImportModal();
    try {
      if (!d.sha256) {
        const buf = await d.file.arrayBuffer();
        d.sha256 = await sha256Hex(buf);
      }
      if (!d.key) d.key = uuid();
      const sourceRef = `manual:${d.fileName}:${d.sha256.slice(0, 16)}`.slice(0, 256);
      const form = new FormData();
      form.append("file", d.file, d.fileName);
      form.append("purpose", "daily");
      form.append("source_ref", sourceRef);
      form.append("sha256", d.sha256);
      form.append("visual_summary", desc);
      await apiJSON(`/albums/${encodeURIComponent(album.albumId)}/photo-versions`, {
        method: "POST",
        form,
        idempotencyKey: d.key,
      });
      await ackTrustedPendingAfterSuccess();
      closeModal("importPhotoModal");
      await refreshAllData();
      const fresh = getAlbum(album.albumId);
      if (fresh) {
        await loadAlbumDetail(fresh);
        await searchAlbumPhotos(fresh, { keyword: fresh.searchedKeyword || "" });
      }
      renderAll();
      showToast("照片已导入角色相册。", "ok");
    } catch (err) {
      d.error = err.message;
      await loadMe().catch(() => {});
      syncAlbumsFromChars();
      renderPendingBanner();
    }
    d.busy = false;
    renderImportModal();
  }

  // -------------------------------------------------------------------------
  // 旧版相册预览与安全导入
  // -------------------------------------------------------------------------

  function cancelLegacyPreview() {
    state.legacy.previewSeq = (state.legacy.previewSeq || 0) + 1;
    if (state.legacy.previewAbort) {
      try { state.legacy.previewAbort.abort(); } catch (_) { /* ignore */ }
      state.legacy.previewAbort = null;
    }
    state.legacy.previewBusy = false;
  }

  async function fetchLegacyPreview(character) {
    cancelLegacyPreview();
    const seq = state.legacy.previewSeq;
    let ac = null;
    try {
      if (typeof AbortController === "function") ac = new AbortController();
    } catch (_) {
      ac = null;
    }
    state.legacy.previewAbort = ac;
    state.legacy.previewCharacter = character;
    state.legacy.preview = null;
    state.legacy.previewConsumed = false;
    state.legacy.result = null;
    state.legacy.error = "";
    state.legacy.previewBusy = true;
    renderLegacyModal({ loading: true });
    try {
      const { data } = await apiJSON(`/legacy-album/preview?character=${encodeURIComponent(character)}`, ac ? { signal: ac.signal } : {});
      if (seq !== state.legacy.previewSeq || !state.legacy.modalOpen) return;
      state.legacy.preview = data.preview || null;
    } catch (err) {
      if (seq !== state.legacy.previewSeq || !state.legacy.modalOpen) return;
      if (err && err.name === "AbortError") return;
      state.legacy.error = err.message;
    }
    if (seq === state.legacy.previewSeq) {
      state.legacy.previewBusy = false;
      state.legacy.previewAbort = null;
      renderLegacyModal();
    }
  }

  async function openLegacyPreview() {
    const probe = state.legacy.probe;
    if (!probe) return;
    const plans = Array.isArray(probe.plans) ? probe.plans : [];
    if (plans.length === 0) {
      showToast("没有可预览的旧版相册。", "warn");
      return;
    }
    const first = plans[0];
    const character = first.source_character || (probe.characters && probe.characters[0]) || "";
    state.legacy.previewPlans = plans;
    state.legacy.modalOpen = true;
    openModal("legacyImportModal");
    await fetchLegacyPreview(character);
  }

  function legacyPlanStats(plan) {
    if (!plan) return "";
    return `共 ${plan.entry_count || 0} 条：可处理日常 ${plan.daily_ready || 0}、试穿 ${plan.try_on_ready || 0}；待处理 ${plan.pending || 0}、跳过 ${plan.excluded || 0}、未通过 ${plan.rejected || 0}、冲突 ${plan.conflict || 0}`;
  }

  function legacyStatsGridHTML(plan) {
    if (!plan) return "";
    const tiles = [
      ["总条目", plan.entry_count || 0],
      ["日常就绪", plan.daily_ready || 0],
      ["试穿就绪", plan.try_on_ready || 0],
      ["待处理", plan.pending || 0],
      ["跳过", plan.excluded || 0],
      ["未通过", plan.rejected || 0],
      ["冲突", plan.conflict || 0],
    ];
    return `<div class="legacy-stats-grid">${tiles.map(([label, val]) => `<div class="legacy-stat-tile"><strong>${Number(val) || 0}</strong><span>${escapeHtml(label)}</span></div>`).join("")}</div>`;
  }

  function legacyBlockerMessage(reason) {
    const code = String(reason).split(":")[0];
    switch (code) {
      case "active_grant_exists":
        return "该角色相册已开启聊天权限。请先在「聊天接入」临时关闭访问，导入完成后再重新开启。";
      case "sharing_enabled":
        return "请先关闭目标相册的照片分享，再重新预览。";
      case "generation_enabled":
        return "请先关闭目标相册的自动补拍，再重新预览。";
      case "album_mode_not_standalone":
        return "目标相册不是独立相册，暂时无法导入。";
      case "no_importable_items":
        return "没有可导入的照片，请检查旧版相册中的原图。";
      case "core_unreachable":
        return "无法连接相册服务，请确认服务已启动后重试。";
      case "manager_not_configured":
      case "manager_credential_invalid":
      case "manager_unauthorized":
        return "无法验证管理权限，请重新打开相册中心后重试。";
      case "existing_v2_characters_require_mapping":
      case "existing_album_conflict":
      case "mapped_album_mismatch":
        return "请先核对旧版角色与已有相册的对应关系，再重新预览。";
      default:
        return "暂时无法安全导入，请核对角色、目标相册和管理权限后重试。";
    }
  }

  function renderLegacyModal(extra) {
    const body = $("legacyImportBody");
    const confirmBtn = $("legacyImportConfirmBtn");
    if (!body) return;
    const plans = state.legacy.previewPlans || (state.legacy.probe && state.legacy.probe.plans) || [];
    const preview = state.legacy.preview;
    const plan = preview && preview.plan;
    const target = preview && preview.target;
    const result = state.legacy.result;
    const blockers = target && Array.isArray(target.blockers) ? target.blockers : [];
    const canApply = Boolean(
      preview &&
        preview.can_apply &&
        !state.legacy.previewConsumed &&
        !preview.state_error &&
        blockers.length === 0 &&
        plan &&
        plan.source_character &&
        !state.legacy.applying &&
        !state.legacy.previewBusy
    );
    const planOptions = plans
      .map((p) => `<option value="${escapeHtml(p.source_character)}" ${(state.legacy.previewCharacter || (preview && preview.selected_character)) === p.source_character ? "selected" : ""}>${escapeHtml(p.display_name || p.source_character)}（${escapeHtml(p.source_character)}）</option>`)
      .join("");
    const sourceSelectHtml =
      plans.length > 0
        ? `<div class="field">
            <label for="legacyPreviewSelect">选择旧版相册来源</label>
            <select id="legacyPreviewSelect" ${state.legacy.previewBusy || state.legacy.applying ? "disabled" : ""}>${planOptions}</select>
          </div>`
        : "";
    if (extra && extra.loading) {
      body.innerHTML = `
        ${sourceSelectHtml}
        <div class="legacy-loading" role="status" aria-live="polite">
          <div class="legacy-loading-bar" aria-hidden="true"></div>
          <div style="display:flex;align-items:center;justify-content:space-between;gap:10px;">
            <span class="muted">正在生成只读预览（不会改动原图文件）…</span>
            <button class="btn ghost sm" id="legacyCancelPreviewBtn" type="button">取消</button>
          </div>
        </div>
      `;
      if ($("legacyCancelPreviewBtn")) {
        $("legacyCancelPreviewBtn").onclick = () => {
          cancelLegacyPreview();
          state.legacy.error = "已取消预览。";
          renderLegacyModal();
        };
      }
      if (confirmBtn) {
        confirmBtn.disabled = true;
        confirmBtn.textContent = "确认安全导入";
      }
      return;
    }
    const targetAlbumId = target && target.album_id ? String(target.album_id) : "";
    const hasAccessBlocker = blockers.some((b) => String(b).startsWith("active_grant_exists"));
    const hasPolicyBlocker = blockers.some((b) => String(b).startsWith("sharing_enabled") || String(b).startsWith("generation_enabled"));
    body.innerHTML = `
      ${sourceSelectHtml}
      ${state.legacy.error ? `<div class="callout error" style="margin-top:10px;">${escapeHtml(state.legacy.error)} <button class="btn ghost sm" id="legacyRetryPreviewBtn" type="button" style="margin-left:8px;">重新预览</button></div>` : ""}
      ${
        preview
          ? `
          <div class="card card-subtle" style="margin-top:12px;">
            <div class="card-bd">
              <strong>${escapeHtml((plan && (plan.display_name || plan.source_character)) || preview.selected_character || "角色")}</strong>
              <p class="muted" style="margin-top:6px;">${escapeHtml(legacyPlanStats(plan))}</p>
              ${legacyStatsGridHTML(plan)}
              <p class="muted" style="margin-top:10px;">导入状态：${canApply ? "可以导入" : "暂不可导入"}${targetAlbumId ? " · 目标为已有的角色相册" : ""}${blockers.length ? ` · 需要先处理：${escapeHtml([...new Set(blockers.map(legacyBlockerMessage))].join(" "))}` : ""}</p>
              <p class="hint" style="margin-top:4px;">预览仅统计源文件分类，实际导入结果以确认执行后的返回为准（不在此推测本次新增数量）。</p>
              ${
                targetAlbumId && (hasAccessBlocker || hasPolicyBlocker)
                  ? `<div class="page-actions" style="margin-top:10px;gap:8px;">
                      ${hasAccessBlocker ? `<button class="btn ghost sm" id="legacyJumpAccessBtn" type="button">去聊天接入</button>` : ""}
                      ${hasPolicyBlocker ? `<button class="btn ghost sm" id="legacyJumpSettingsBtn" type="button">去相册策略</button>` : ""}
                      <button class="btn ghost sm" id="legacyRepreviewBtn" type="button">调整后重新预览</button>
                    </div>`
                  : ""
              }
              ${preview.state_error ? `<p style="color:var(--danger);margin-top:6px;">本地导入状态读取异常，暂不允许执行导入。</p>` : ""}
              ${Array.isArray(preview.notes) && preview.notes.length ? `<ul class="legacy-notes">${preview.notes.map((n) => `<li>${escapeHtml(n)}</li>`).join("")}</ul>` : ""}
              <p class="hint" style="margin-top:8px;">导入只会读取原图文件，不会改动或删除原图；只有点击下方确认按钮后才会开始写入。</p>
            </div>
          </div>`
          : ""
      }
      ${
        result
          ? `
          <div class="card card-subtle" style="margin-top:12px;">
            <div class="card-bd">
              <strong>导入结果：${result.complete ? "全部完成" : "部分完成"}</strong>
              <p class="muted" style="margin-top:6px;">新增 ${result.created || 0} 张 · 已有 ${result.reused || 0} 张 · 复查 ${result.replayed || 0} 张 · 跳过 ${result.skipped || 0} 张 · 失败 ${result.failed || 0} 张 · 冲突 ${result.conflict || 0} 张 · 待处理 ${result.pending || 0} 张</p>
              ${result.note ? `<p class="hint" style="margin-top:6px;">${escapeHtml(result.note)}</p>` : ""}
            </div>
          </div>`
          : ""
      }
    `;
    const select = $("legacyPreviewSelect");
    if (select) {
      select.onchange = () => fetchLegacyPreview(select.value);
    }
    if ($("legacyRetryPreviewBtn")) {
      $("legacyRetryPreviewBtn").onclick = () => {
        const ch = state.legacy.previewCharacter || (plans[0] && plans[0].source_character) || "";
        if (ch) fetchLegacyPreview(ch);
      };
    }
    if ($("legacyRepreviewBtn")) {
      $("legacyRepreviewBtn").onclick = () => {
        const ch = state.legacy.previewCharacter || (preview && preview.selected_character) || "";
        if (ch) fetchLegacyPreview(ch);
      };
    }
    if ($("legacyJumpAccessBtn")) {
      $("legacyJumpAccessBtn").onclick = () => {
        closeModal("legacyImportModal");
        state.legacy.modalOpen = false;
        state.access.albumId = targetAlbumId;
        switchNav("access");
      };
    }
    if ($("legacyJumpSettingsBtn")) {
      $("legacyJumpSettingsBtn").onclick = () => {
        closeModal("legacyImportModal");
        state.legacy.modalOpen = false;
        state.policy.albumId = targetAlbumId;
        state.policy.detail = null;
        state.policy.etag = "";
        state.policy.draft = null;
        switchNav("settings");
      };
    }
    if (confirmBtn) {
      confirmBtn.disabled = !canApply;
      confirmBtn.textContent = state.legacy.applying
        ? "正在安全导入…"
        : state.legacy.previewConsumed && result
          ? "已完成导入"
          : "确认安全导入";
    }
  }

  async function applyLegacyImport() {
    const preview = state.legacy.preview;
    const blockers = preview && preview.target && Array.isArray(preview.target.blockers) ? preview.target.blockers : [];
    if (
      state.legacy.previewConsumed ||
      !preview ||
      !preview.can_apply ||
      preview.state_error ||
      blockers.length > 0 ||
      !preview.plan ||
      state.legacy.applying
    ) {
      return;
    }
    const character = preview.plan.source_character || state.legacy.previewCharacter;
    if (!character) return;
    state.legacy.applying = true;
    state.legacy.error = "";
    renderLegacyModal();
    try {
      const { data } = await apiJSON("/legacy-album/apply", {
        method: "POST",
        body: { character, confirm: character, confirmed: true },
      });
      state.legacy.result = data.result || null;
      state.legacy.previewConsumed = true;
      state.legacy.preview = null;
      await loadLegacyUpgradeStatus();
      await refreshAllData();
      renderLegacyModal();
      renderAll();
      showToast("旧版相册已安全导入，原图文件未改动。", "ok");
    } catch (err) {
      state.legacy.error = err.message;
      renderLegacyModal();
    }
    state.legacy.applying = false;
    renderLegacyModal();
  }

  // =========================================================================
  // 视图 2：聊天接入
  // =========================================================================

  function ensureAccessLoaded(opts = {}) {
    if (!state.sessions.loading && (!state.sessions.data || opts.forceRefresh)) {
      loadSessions(state.sessions.limit, { silent: Boolean(state.sessions.data && opts.forceRefresh) });
    }
    loadAccessStatus({ silent: Boolean(state.access.loadedOnce && opts.forceRefresh) });
  }

  let accessRequest = 0;
  function discardAccessDraft() {
    if (!state.access.tierDirty) return;
    ++accessRequest; // Ignore any pending preview of the abandoned tier.
    state.access.loading = false;
    state.access.tierDirty = false;
    state.access.status = null;
  }

  async function loadAccessStatus(opts = {}) {
    const album = getAlbum(state.access.albumId) || getSelectedAlbum();
    if (!album) return;
    state.access.albumId = album.albumId;
    const request = ++accessRequest;
    state.access.loading = true;
    if (!opts.silent) state.access.error = "";
    try {
      const tier = TIER_BY_ID[state.access.tier] ? state.access.tier : "read";
      const { data } = await apiJSON(`/authorization/status?album_id=${encodeURIComponent(album.albumId)}&tier=${encodeURIComponent(tier)}`);
      if (request !== accessRequest || state.access.albumId !== album.albumId) return;
      const actual = data.target && data.target.granted ? tierFromScopes(data.target.scopes) : "none";
      if (actual === tier) state.access.tierDirty = false;
      if (!opts.preview && !state.access.tierDirty && actual !== tier) {
        state.access.tier = actual;
        // The server computes action and can_confirm for the requested tier.
        return loadAccessStatus({ silent: true, preview: true });
      }
      state.access.status = data;
      state.access.loadedOnce = true;
      if (!state.access.busy) state.access.error = "";
      const granted = Boolean(data.target && data.target.granted);
      const scopes = (data.target && Array.isArray(data.target.scopes) && data.target.scopes) || [];
      state.authzCache[album.albumId] = { granted, scopes };
      state.access.hostState = data.host_state || "";
      state.access.hostCode = data.host_code || "";
      if (!state.access.tierDirty && accessPanelAutoExpand(data)) state.access.tierPanelOverride = null;
      if (pendingSharing.has(data.operation?.id)) await finishSharingGrant(album, data);
      renderGuide();
    } catch (err) {
      if (request !== accessRequest) return;
      state.access.status = null;
      state.access.error = err.message;
      state.access.tierPanelOverride = null;
    }
    state.access.loading = false;
    if (state.activeNav === "access") renderAccess();
  }

  // 首屏加载授权缓存（不修改当前授权页状态）：为每个已建册角色读取目标册授权，
  // 填充 authzCache 供 4 步新手指引直接点亮第 3 步，无需用户先切到授权页。
  async function loadAuthzCache() {
    const albums = state.albums.slice();
    if (albums.length === 0) return;
    await Promise.all(
      albums.map(async (album) => {
        try {
          const { data } = await apiJSON(`/authorization/status?album_id=${encodeURIComponent(album.albumId)}&tier=read`);
          const granted = Boolean(data && data.target && data.target.granted);
          const scopes = (data && data.target && Array.isArray(data.target.scopes) && data.target.scopes) || [];
          state.authzCache[album.albumId] = { granted, scopes };
          renderGuide();
        } catch (_) {
          // 授权状态读取失败不阻断首屏；保留未授权默认，可在「聊天接入」页刷新重试。
        }
      })
    );
  }

  function abortSessionsLoad() {
    state.sessions.reqSeq = (Number(state.sessions.reqSeq) || 0) + 1;
    if (state.sessions.abort) {
      abortController(state.sessions.abort);
      state.sessions.abort = null;
    }
    state.sessions.loading = false;
  }

  async function loadSessions(limit, opts = {}) {
    const silent = Boolean(opts && opts.silent);
    state.sessions.limit = limit === 20 ? 20 : 5;
    const seq = (Number(state.sessions.reqSeq) || 0) + 1;
    state.sessions.reqSeq = seq;
    if (state.sessions.abort) {
      abortController(state.sessions.abort);
      state.sessions.abort = null;
    }
    const ac = createAbortController();
    state.sessions.abort = ac;
    if (!silent) {
      state.sessions.loading = true;
      state.sessions.error = "";
      state.sessions.errorTitle = "";
      if (state.activeNav === "access") renderAccess();
    }
    try {
      const { data } = await apiJSON(
        `/sessions/snapshot?limit=${state.sessions.limit}`,
        ac ? { signal: ac.signal } : {}
      );
      if (seq !== state.sessions.reqSeq) return;
      state.sessions.data = data;
      state.sessions.error = "";
      state.sessions.errorTitle = "";
    } catch (err) {
      if (seq !== state.sessions.reqSeq) return;
      if (isAbortError(err, ac ? ac.signal : null)) {
        state.sessions.loading = false;
        if (state.sessions.abort === ac) state.sessions.abort = null;
        return;
      }
      if (!silent) {
        state.sessions.error = err.message;
        state.sessions.errorTitle = "会话列表读取失败";
      }
    }
    if (seq !== state.sessions.reqSeq) return;
    state.sessions.loading = false;
    if (state.sessions.abort === ac) state.sessions.abort = null;
    if (state.activeNav === "access" && (!silent || canSilentRefreshSafely())) {
      renderWithScrollPreserved(renderAccess);
    }
  }

  async function mutateBinding(body, busyKey) {
    if (state.sessions.busy) return;
    state.sessions.busy = busyKey;
    state.sessions.error = "";
    state.sessions.errorTitle = "";
    renderAccess();
    try {
      await apiJSON("/sessions/bindings", { method: "POST", body });
      await loadSessions(state.sessions.limit);
      await loadMe();
      renderGuide();
      showToast(body.action === "unbind" ? "会话已解绑。" : body.action === "rebind" ? "会话已改绑。" : "会话已绑定。", "ok");
    } catch (err) {
      state.sessions.errorTitle = "会话绑定未完成";
      if (err.code === "album_not_authorized") {
        state.sessions.error = "当前相册尚未开启聊天权限，无法绑定或改绑会话。请先在上方「聊天权限档位」选择权限并点击「确认保存权限」，完成后再试。";
        state.access.tierPanelOverride = true;
        showToast("请先开启当前相册的聊天权限，再绑定会话。", "warn");
      } else if (err.code === "revision_conflict" || err.code === "binding_changed") {
        state.sessions.error = "会话绑定状态已变化，已为你自动刷新，请核对后重试。";
        await loadSessions(state.sessions.limit).catch(() => {});
      } else {
        state.sessions.error = err.message;
      }
    }
    state.sessions.busy = "";
    if (state.activeNav === "access") renderAccess();
    renderAll();
  }

  function authorizationConfirmBlockedMessage() {
    return "当前状态暂时不能保存权限修改，请先查看上方说明，或处理未确认的操作后再试。";
  }

  // 打开聊天权限确认弹窗：只展示将保存的相册与权限档位，不发起任何写入。
  function openAuthorizationConfirm() {
    const album = getAlbum(state.access.albumId) || getSelectedAlbum();
    if (!album || state.access.busy) return;
    const current = state.access.status;
    if (!current || current.can_confirm !== true) {
      state.access.message = authorizationConfirmBlockedMessage();
      state.access.messageKind = "warn";
      renderAccess();
      return;
    }
    const tierId = TIER_BY_ID[state.access.tier] ? state.access.tier : "read";
    const tier = TIER_BY_ID[tierId];
    state.access.confirmAction = null;
    state.access.confirmTier = tierId;
    state.access.message = "";
    state.access.error = "";
    const title = $("accessConfirmTitle");
    if (title) title.textContent = tier.id === "none" ? "确认关闭访问" : "确认聊天权限";
    const body = $("accessConfirmBody");
    if (body) {
      const scopeText = tier.id === "read"
        ? "保存后，角色可以查看这个相册里的照片。"
        : tier.id === "read_deliver"
          ? "保存后，角色可以查看相册，也可以在聊天中分享照片。"
          : tier.id === "read_deliver_request_image"
            ? "保存后，角色可以查看、分享照片，还可以请你按需补拍新照片。"
            : "保存后会关闭这个相册的聊天访问，角色将无法查看这里的照片。";
      body.textContent = [
        `目标相册：${album.characterName}`,
        `聊天权限：${tier.label}`,
        "影响范围：修改当前宿主（DSH）下本相册的整体访问权限，而非单个会话。",
        scopeText,
        ...(tier.scopes.includes("deliver") && !sharingEnabled(album.detail) ? ["确认后会同时恢复相册分享，已获分享权限的聊天也能发送已有照片。"] : []),
        "点击确认后立即生效；点击取消不会改动当前权限。",
      ].join("\n");
    }
    const ok = $("accessConfirmOkBtn");
    if (ok) {
      ok.disabled = false;
      ok.textContent = tier.id === "none" ? "确认关闭访问" : "确认保存权限";
    }
    renderAccess();
    openModal("accessConfirmModal");
  }

  // 打开会话改绑/解绑确认弹窗：明确说明影响范围，取消零写入。
  function openBindingConfirm(action) {
    if (!action || state.sessions.busy || state.access.busy) return;
    state.access.confirmAction = action;
    state.access.confirmTier = "";
    state.access.message = "";
    state.access.error = "";
    const title = $("accessConfirmTitle");
    if (title) title.textContent = action.title;
    const body = $("accessConfirmBody");
    if (body) body.textContent = action.message;
    const ok = $("accessConfirmOkBtn");
    if (ok) {
      ok.disabled = false;
      ok.textContent = action.okLabel;
    }
    openModal("accessConfirmModal");
  }

  // 取消确认：关闭弹窗，零写入，状态保持未变更。
  function cancelAuthorizationConfirm() {
    if (state.access.busy || state.sessions.busy) return;
    const wasBinding = Boolean(state.access.confirmAction);
    closeModal("accessConfirmModal");
    state.access.confirmAction = null;
    state.access.confirmTier = "";
    if (!wasBinding) state.access.tierDirty = false;
    state.access.message = wasBinding ? "已取消，会话绑定保持不变。" : "已取消，当前权限保持不变。";
    state.access.messageKind = "ok";
    renderAccess();
  }

  // 确认弹窗内的提交按钮：关闭弹窗后走正式确认写入链路。
  function submitAuthorizationConfirm() {
    if (state.access.busy || state.sessions.busy) return;
    const pending = state.access.confirmAction;
    if (pending) {
      state.access.confirmAction = null;
      closeModal("accessConfirmModal");
      mutateBinding(pending.body, pending.busyKey);
      return;
    }
    closeModal("accessConfirmModal");
    confirmAuthorization();
  }

  // Only a new explicit grant can resume sharing. Polls of historic grants
  // must never undo a later manual pause.
  const pendingSharing = new Map();

  function grantSucceeded(op) {
    return op?.outcome === "granted" || op?.outcome === "committed";
  }

  async function finishSharingGrant(album, data, tier) {
    const op = data.operation;
    if (data.in_progress || (op?.album_id && op.album_id !== album.albumId)) return;
    let desired = true;
    if (tier) {
      desired = Boolean(TIER_BY_ID[tier] && TIER_BY_ID[tier].scopes.includes("deliver"));
      if (desired && data.already_revoked) return;
      if (!album.detail || !album.etag) await loadAlbumDetail(album);
      if (album.detailError || !album.etag) {
        state.access.error = "未能核对分享设置，请刷新相册后检查。";
        return;
      }
      if (sharingEnabled(album.detail) === desired) return;
      if (op?.in_flight && op.id) {
        pendingSharing.set(op.id, { albumId: album.albumId, etag: album.etag, desired });
        return;
      }
    } else {
      const pending = pendingSharing.get(op?.id);
      if (!pending || op.in_flight) return;
      pendingSharing.delete(op.id);
      if (pending.albumId !== album.albumId || pending.etag !== album.etag) return;
      desired = pending.desired !== false;
    }
    if (desired) {
      if (data.already_granted || (grantSucceeded(op) && (!op.scopes || op.scopes.includes("deliver")))) {
        await setSharingEnabled(album, true);
      }
    } else {
      if (data.already_revoked || (grantSucceeded(op) && (!op.scopes || !op.scopes.includes("deliver")))) {
        await setSharingEnabled(album, false);
      }
    }
  }

  async function confirmAuthorization() {
    const album = getAlbum(state.access.albumId) || getSelectedAlbum();
    if (!album || state.access.busy) return;
    const current = state.access.status;
    if (!current || current.can_confirm !== true) {
      // 未加载状态、已授权/已撤权、其他空间停止或存在未确认操作时，前端不发出新的确认写入。
      closeModal("accessConfirmModal");
      state.access.confirmTier = "";
      state.access.message = authorizationConfirmBlockedMessage();
      state.access.messageKind = "warn";
      renderAccess();
      return;
    }
    const tier = TIER_BY_ID[state.access.confirmTier]
      ? state.access.confirmTier
      : TIER_BY_ID[state.access.tier]
        ? state.access.tier
        : "read";
    state.access.busy = true;
    state.access.message = "";
    state.access.error = "";
    renderAccess();
    try {
      const grantVersion = album.etag;
      const body = { album_id: album.albumId, confirm: true, tier };
      const { data } = await apiJSON("/authorization/confirm", { method: "POST", body });
      if (data.in_progress && !data.operation) {
        state.access.message = data.message || "上一次权限操作还在处理中，请稍候。";
        state.access.messageKind = "warn";
      } else if (data.already_granted) {
        state.access.message = "当前相册已经拥有所选权限，无需重复保存。";
        state.access.messageKind = "ok";
      } else if (data.already_revoked) {
        state.access.message = "当前相册已关闭聊天访问。";
        state.access.messageKind = "ok";
      } else if (data.operation && data.operation.in_flight) {
        state.access.message = data.timed_out ? "DSH 响应有点慢，可以点击「检查权限进度」查看结果。" : "已提交，正在等待 DSH 确认…";
        state.access.messageKind = data.timed_out ? "warn" : "ok";
      } else if (data.operation) {
        state.access.message = data.operation.message || "权限操作已提交，结果确认后会自动更新。";
        state.access.messageKind = grantSucceeded(data.operation) ? "ok" : "warn";
      }
      if (state.access.albumId === album.albumId && state.access.tier === tier &&
          (data.already_granted || data.already_revoked || grantSucceeded(data.operation) || data.operation?.outcome === "revoked" || data.operation?.in_flight)) {
        state.access.tierDirty = false;
      }
      if (album.etag === grantVersion) await finishSharingGrant(album, data, tier);
      await loadAccessStatus({ silent: true });
      await loadMe().catch(() => {});
    } catch (err) {
      state.access.error = err.message;
      state.access.tierPanelOverride = null;
    }
    state.access.busy = false;
    state.access.confirmTier = "";
    renderAll();
  }

  async function checkAuthorization() {
    const album = getAlbum(state.access.albumId) || getSelectedAlbum();
    if (!album || state.access.busy) return;
    state.access.busy = true;
    state.access.message = "";
    state.access.error = "";
    renderAccess();
    try {
      const { data } = await apiJSON("/authorization/check", { method: "POST", body: { album_id: album.albumId } });
      if (!data.operation) {
        state.access.message = data.message || "没有待处理的权限操作。";
        state.access.messageKind = "ok";
      } else {
        const op = data.operation;
        state.access.message = `${op.message || "已更新最新权限状态。"}${data.timed_out ? "（DSH 会稍后响应，可以稍后再检查一次。）" : ""}`;
        state.access.messageKind = grantSucceeded(op) ? "ok" : "warn";
      }
      await loadAccessStatus({ silent: true });
      await finishSharingGrant(album, data);
      await loadMe().catch(() => {});
    } catch (err) {
      state.access.error = err.message;
      state.access.tierPanelOverride = null;
    }
    state.access.busy = false;
    renderAll();
  }

  function hostStateText(status) {
    switch (status && status.host_state) {
      case "bound": return "在线";
      case "unbound": return "在线 · 未授权";
      case "timeout": return "响应超时";
      case "error": return "离线";
      case "unavailable": return "离线";
      default: return "正在检查";
    }
  }

  function hostStateDotClass(status) {
    switch (status && status.host_state) {
      case "bound":
      case "unbound":
        return "is-online";
      case "timeout":
      case "error":
      case "unavailable":
        return "is-warn";
      default:
        return "";
    }
  }

  // 清洗聊天预览中的 Markdown 图片语法与本机路径，防止泄露本机文件路径。
  function cleanSessionPreview(raw) {
    let text = String(raw || "");
    if (!text) return "";
    // 会话摘要可能在图片地址中途截断。
    text = text.replace(/!?\[[^\]\n]*\]\([^\n)]*\)?/g, "[图片]");
    // 裸露的 file:// 或 Windows/Unix 本机路径
    text = text.replace(/file:\/\/\S+/gi, "[图片]");
    text = text.replace(/[a-zA-Z]:[\\/][^\s)"'<>]+/g, "[图片]");
    // 合并连续的 [图片] 与多余空白
    text = text.replace(/(\[图片\]\s*){2,}/g, "[图片] ");
    text = text.replace(/\s+/g, " ").trim();
    return text;
  }

  function shortSessionId(id) {
    const s = String(id || "").trim();
    return s.length > 8 ? s.slice(0, 8) : s;
  }

  function sharingEnabled(detail) {
    return (detail?.configured?.sharing?.enabled ?? detail?.effective?.sharing?.enabled) !== false;
  }

  function putPolicy(album, body, etag) {
    return apiJSON(`/characters/${encodeURIComponent(album.characterId)}/album`, {
      method: "PUT", body, ifMatch: etag, idempotencyKey: uuid(),
    });
  }

  function invalidatePolicy(album, message) {
    bumpAlbumDetailSeq(album);
    album.etag = "";
    if (state.policy.albumId === album.albumId) {
      state.policy.etag = "";
      state.policy.error = message;
    }
  }

  function applyPolicyDetail(album, detail, etag, fields) {
    bumpAlbumDetailSeq(album);
    album.detail = detail;
    album.etag = etag;
    album.detailError = "";
    const policy = state.policy;
    if (policy.albumId !== album.albumId) return;
    const nextBase = policyDraftFromDetail(detail);
    // 用户可在读取期间继续编辑，按响应到达时的草稿合并。
    policy.draft = mergePolicyDraft(nextBase, policy.base, policy.draft, fields);
    policy.base = nextBase;
    policy.detail = detail;
    policy.etag = etag;
    policy.error = policy.message = "";
    policy.messageKind = "";
  }

  function verifiedSharing(album, detail, etag) {
    return etag && detail?.album_id === album.albumId &&
      (!detail.character_id || detail.character_id === album.characterId) &&
      typeof detail.configured?.sharing?.enabled === "boolean";
  }

  // 不传目标值时仅重读，绝不重发上次写入。
  async function setSharingEnabled(album, desired) {
    const retry = desired === undefined;
    const policy = state.policy;
    if (!album || policy.saving || policy.loading) return;
    if (!retry && (!album.etag || sharingEnabled(album.detail) === desired)) return;
    const current = () => state.activeNav === "access" && state.access.albumId === album.albumId;
    policy.saving = true;
    if (current()) {
      state.access.error = "";
      if ($("toast")) $("toast").hidden = true;
      const toggle = $("accessSharingToggle");
      if (toggle) {
        toggle.checked = sharingEnabled(album.detail);
        toggle.setAttribute("aria-disabled", "true");
      }
      $("accessSharingRetryBtn")?.setAttribute("aria-disabled", "true");
    }
    let conflict = false;
    try {
      let detail, etag;
      if (!retry) {
        try {
          const { data, resp } = await putPolicy(album, { sharing: { enabled: desired } }, album.etag);
          detail = data.data || data;
          etag = resp.headers.get("ETag");
        } catch (err) {
          if (err.code !== "revision_conflict" && err.status !== 412) throw err;
          conflict = true;
        }
      }
      if (!verifiedSharing(album, detail, etag) || detail.configured.sharing.enabled !== desired) {
        const { data, resp } = await apiJSON(`/characters/${encodeURIComponent(album.characterId)}/album?day=${encodeURIComponent(albumDay(album))}`);
        detail = data.data || data;
        etag = resp.headers.get("ETag");
        if (!verifiedSharing(album, detail, etag)) throw new Error("unverified_sharing");
      }
      if (getAlbum(album.albumId) !== album) return;
      const saved = !retry && !conflict && sharingEnabled(detail) === desired;
      const edited = policy.albumId === album.albumId && policyFieldChanged("sharing_enabled", policy.draft, policy.base);
      applyPolicyDetail(album, detail, etag, [
        ...SHARING_FIELDS.filter(field => !saved || field !== "sharing_enabled"), ...GENERATION_FIELDS,
      ]);
      if (saved && edited) {
        policy.message = "分享总开关已在「聊天接入」页更新，已同步最新状态并保留你的其他未保存草稿。";
        policy.messageKind = "warn";
      }
      if (current() && !retry) {
        if (saved) showToast(desired ? "已开启聊天分享。" : "已暂停聊天分享。", "ok");
        else state.access.error = "相册设置已更新，请核对后再试。";
      }
    } catch {
      if (getAlbum(album.albumId) === album) {
        const message = conflict
          ? "相册设置已变更，未能读取最新版本，请重新读取。"
          : "未能核实分享状态，已暂停保存，请重新读取。";
        invalidatePolicy(album, message);
        if (current()) {
          state.access.error = message;
          showToast(message, "warn");
        }
      }
    } finally {
      policy.saving = false;
      const focusId = state.activeNav === "access" ? document.activeElement?.id : "";
      if (state.activeNav === "access") renderAccess();
      else if (state.activeNav === "settings") renderSettings();
      if (focusId) {
        const target = current() && ["accessSharingToggle", "accessSharingRetryBtn"].includes(focusId)
          ? (album.etag ? "accessSharingToggle" : "accessSharingRetryBtn") : focusId;
        const control = $(target);
        control?.focus?.({ preventScroll: true });
        // 窄屏切换期间侧栏仍会改变正文宽度，等布局稳定后再核对键盘焦点。
        if (target === "accessSharingToggle" || target === "accessSharingRetryBtn") {
          const transitions = control?.closest?.(".workspace")?.getAnimations?.() || [];
          Promise.allSettled(transitions.map(item => item.finished)).then(() => {
            if (!current() || !control || document.activeElement !== control) return;
            const box = control.getBoundingClientRect();
            if (box.top < 48 || box.bottom > window.innerHeight) control.scrollIntoView?.({ block: "center" });
          });
        }
      }
    }
  }

  function enableSharing(album) {
    return setSharingEnabled(album, true);
  }

  function accessPanelAutoExpand(status) {
    if (state.access.error) return true;
    if (state.access.message && state.access.messageKind === "warn") return true;
    if (state.access.busy) return true;
    if (!status) return false;
    const op = status.operation;
    if (op && (op.in_flight || !op.result_known)) return true;
    if (status.requires_reconfirm) return true;
    if (status.host_state && status.host_state !== "bound" && status.host_state !== "unbound") return true;
    if (status.action === "wait_pending" || status.action === "reconfirm" || status.action === "stop_other_space") return true;
    return false;
  }

  function renderAccess() {
    const container = $("view-access");
    if (!container) return;

    if (state.albums.length === 0) {
      container.innerHTML = `
        <div class="page-header">
          <div class="page-header-text">
            <h1>聊天接入</h1>
            <p>先建立角色相册，才能开放聊天权限并绑定最近会话。</p>
          </div>
        </div>
        <div class="card empty-hero">
          <h2>还没有可以开放的相册</h2>
          <p>请先在「角色相册」新建角色相册并导入照片。</p>
          <button class="btn solid" id="accessGoAlbumsBtn" type="button">去角色相册</button>
        </div>`;
      const btn = $("accessGoAlbumsBtn");
      if (btn) btn.onclick = () => switchNav("albums");
      return;
    }

    const album = getAlbum(state.access.albumId) || getSelectedAlbum();
    if (album && state.access.albumId !== album.albumId) state.access.albumId = album.albumId;
    const status = state.access.status;
    const target = status && status.target;
    const binding = status && status.binding;
    const op = status && status.operation;
    const activeTier = state.access.tier;
    const currentTierLabel = !status
      ? "读取中…"
      : target && target.granted
        ? ((TIER_BY_ID[tierFromScopes(target.scopes)] || {}).label || TIER_SEQ[0])
        : "未开启";
    const autoExpanded = accessPanelAutoExpand(status);
    const panelExpanded = state.access.tierPanelOverride === null ? autoExpanded : Boolean(state.access.tierPanelOverride);
    const actionHint = status && status.message
      ? status.message
      : status && status.can_confirm === false && status.action
        ? (status.action === "already_granted"
            ? "当前相册已拥有所选权限，无需重复保存。"
            : status.action === "stop_other_space"
              ? "这个会话已绑定在其他相册上，请先在已绑定列表中处理，当前权限保持不变。"
              : status.action === "already_revoked"
                ? "当前相册已关闭聊天访问。"
                : "请先处理未确认的操作或刷新状态后再试。")
        : "";
    const sessionsData = state.sessions.data;
    const sessions = (sessionsData && Array.isArray(sessionsData.sessions) && sessionsData.sessions) || [];
    const bindings = ((sessionsData && Array.isArray(sessionsData.bindings) && sessionsData.bindings) || [])
      .slice()
      .sort((a, b) => {
        const aExp = a && a.status === "auth_expired" ? 1 : 0;
        const bExp = b && b.status === "auth_expired" ? 1 : 0;
        if (aExp !== bExp) return aExp - bExp;
        const aTime = Number(a && (a.updated_at || a.bound_at)) || 0;
        const bTime = Number(b && (b.updated_at || b.bound_at)) || 0;
        return bTime - aTime;
      });
    const bindingBySession = new Map(bindings.map((b) => [b.session_id, b]));
    const sessionById = new Map(sessions.map((s) => [s.id, s]));
    const searchQuery = String(state.sessions.searchQuery || "").trim().toLowerCase();
    const filteredSessions = searchQuery
      ? sessions.filter((s) => {
          const hay = [
            s.title,
            cleanSessionPreview(s.preview),
            s.workspace,
            s.short_id,
            s.id,
          ].filter(Boolean).join(" ").toLowerCase();
          return hay.includes(searchQuery);
        })
      : sessions;

    const targetGranted = Boolean(status && target && target.granted && status.album_id === album.albumId);
    const bindBlockedByAuth = Boolean(status && status.album_id === album.albumId && !targetGranted);
    const renderRecentSessionRows = (list) => {
      if (sessions.length === 0) {
        return `<p class="muted">${state.sessions.error ? "读取会话失败，请确认 DSH 正在运行后重试。" : "DSH 没有返回会话。"}</p>`;
      }
      if (list.length === 0) {
        return `<p class="muted">没有找到匹配「${escapeHtml(state.sessions.searchQuery)}」的会话。</p>`;
      }
      return `<div class="session-list">${list
        .map((s) => {
          const existing = bindingBySession.get(s.id);
          const sameAlbum = existing && existing.album_id === album.albumId;
          const bindDisabledAttr = state.sessions.busy || bindBlockedByAuth ? "disabled" : "";
          const bindBlockedTitle = bindBlockedByAuth ? ` title="请先点击上方「调整权限」为「${escapeHtml(album.characterName)}」开启聊天权限"` : "";
          let actionHTML = "";
          if (existing && sameAlbum) {
            actionHTML = `<span class="badge ok">已绑定当前相册</span>`;
          } else if (existing) {
            actionHTML = `<span class="badge">已绑定 ${escapeHtml(existing.album_name || existing.album_id)}</span>
              <button class="btn solid sm" data-rebind-session="${escapeHtml(s.id)}" data-rebind-binding="${escapeHtml(existing.binding_id)}" data-rebind-rev="${escapeHtml(existing.revision)}" data-rebind-from="${escapeHtml(existing.album_id)}" type="button" ${bindDisabledAttr}${bindBlockedTitle}>改绑到当前相册</button>`;
          } else {
            actionHTML = `<button class="btn solid sm" data-bind-session="${escapeHtml(s.id)}" type="button" ${bindDisabledAttr}${bindBlockedTitle}>${state.sessions.busy === `bind:${s.id}` ? "绑定中…" : `绑定到 ${escapeHtml(album.characterName)}`}</button>`;
          }
          const updatedLabel = s.updated_at ? formatRelativeTime(s.updated_at) : "";
          const sidShort = s.short_id || shortSessionId(s.id);
          const previewText = cleanSessionPreview(s.preview);
          return `
            <div class="session-row ${s.is_current ? "is-current" : ""}" title="${s.updated_at ? escapeHtml(formatTime(s.updated_at)) : ""}">
              <div class="session-meta">
                <div class="session-title-line">
                  <strong>${escapeHtml(s.title || sidShort || s.id)}</strong>
                  ${s.is_current ? `<span class="badge accent">当前会话</span>` : ""}
                  ${s.online ? `<span class="badge ok">在线</span>` : `<span class="badge">离线</span>`}
                  ${s.running ? `<span class="badge">运行中</span>` : ""}
                </div>
                <div class="session-sub">${escapeHtml(s.workspace || "未命名工作区")}${updatedLabel ? ` · ${escapeHtml(updatedLabel)}` : ""}${sidShort ? ` · #${escapeHtml(sidShort)}` : ""}</div>
                ${previewText ? `<div class="session-sub">「${escapeHtml(previewText)}」</div>` : ""}
              </div>
              <div class="session-actions">${actionHTML}</div>
            </div>`;
        })
        .join("")}</div>`;
    };

    container.innerHTML = `
      <div class="page-header">
        <div class="page-header-text">
          <h1>聊天接入</h1>
          <p>管理相册聊天权限，并把最近会话绑定到角色的相册。</p>
        </div>
        <div class="page-actions">
          <button class="btn ghost" id="accessRefreshBtn" type="button" ${state.access.loading ? "disabled" : ""}>刷新权限状态</button>
          <button class="btn ghost" id="sessionsRefreshBtn" type="button" ${state.sessions.loading ? "disabled" : ""}>刷新最近会话</button>
        </div>
      </div>

      <div class="album-selector-bar access-overview-bar">
        <label for="accessAlbumSelect">目标角色相册</label>
        <select id="accessAlbumSelect">
          ${state.albums.map((a) => `<option value="${escapeHtml(a.albumId)}" ${a.albumId === album.albumId ? "selected" : ""}>${escapeHtml(a.characterName)}</option>`).join("")}
        </select>
        <div class="access-tier-summary">
          <span class="access-tier-pill" id="accessCurrentTierSummary">当前权限：<strong>${escapeHtml(currentTierLabel)}</strong></span>
          ${status && status.requires_reconfirm ? `<span class="badge badge-pending">需要重新确认</span>` : ""}
          <button class="btn ghost sm" id="accessToggleTierBtn" type="button" aria-expanded="${panelExpanded ? "true" : "false"}" aria-controls="accessAuthPanel">${panelExpanded ? "收起权限设置" : "调整权限"}</button>
        </div>
        <div class="access-sharing-toggle-wrap">
          <label class="toggle-switch" title="影响已获授权聊天中的已有照片分享">
            <input id="accessSharingToggle" type="checkbox" aria-label="允许在聊天中分享照片" ${album && sharingEnabled(album.detail) ? "checked" : ""} ${state.policy.saving || state.policy.loading || state.access.busy || !album || !album.etag ? "disabled" : ""}>
            <span class="toggle-slider"></span>
          </label>
          <span class="badge ${!album.etag ? "badge-pending" : sharingEnabled(album.detail) ? "badge-active" : "badge-paused"}">${!album.etag ? "分享状态待核实" : sharingEnabled(album.detail) ? "分享已开启" : "分享已暂停"}</span>
          ${!album.etag ? `<button class="btn ghost sm" id="accessSharingRetryBtn" type="button" ${state.policy.saving || state.policy.loading ? "disabled" : ""}>重新读取</button>` : ""}
          <span class="hint">影响已获授权聊天中的已有照片分享</span>
        </div>
        <span class="hint access-host-status">${status ? `<span class="access-host-dot ${hostStateDotClass(status)}" aria-hidden="true"></span>${escapeHtml(hostStateText(status))}` : state.access.error ? "聊天权限状态读取失败" : state.access.loading ? renderLoadingInline("正在读取聊天权限状态…") : "尚未读取聊天权限状态"}</span>
      </div>

      <section class="card access-auth-card ${panelExpanded ? "" : "is-collapsed"}" id="accessAuthPanel" ${panelExpanded ? "" : "hidden"} style="margin-bottom:16px;">
        <div class="card-hd">
          <h2>聊天权限档位</h2>
          <span class="hint">影响本宿主下该相册的整体权限，非逐会话独立授权</span>
        </div>
        <div class="card-bd">
          ${status && (status.requires_reconfirm || status.action === "reconfirm") ? `<div class="callout warn" id="accessReconfirmNotice" style="margin-bottom:12px;">${noticeHTML("block", "需要重新确认权限", `<p>${escapeHtml(actionHint || "聊天权限已变更，请重新确认会话授权。")}</p>`)}</div>` : ""}
          ${state.access.error ? `<div class="callout error" style="margin-bottom:10px;">${escapeHtml(state.access.error)}</div>` : ""}
          ${state.access.message ? `<div class="callout ${state.access.messageKind === "warn" ? "warn" : "info"}" style="margin-bottom:10px;">${noticeHTML(state.access.messageKind === "warn" ? "block" : "info", "权限状态提醒", `<p>${escapeHtml(state.access.message)}</p>`)}</div>` : ""}
          ${album && !sharingEnabled(album.detail) ? `
            <div class="callout info" style="margin-bottom:12px;">
              ${noticeHTML("info", "分享已暂停", "<p>该相册已手动暂停分享，或在导入后默认暂停。开启顶部「允许在聊天中分享照片」总开关后，已获分享权限的聊天即可发图。</p>")}
            </div>` : ""}
          <div class="radio-cards access-tier-grid" role="radiogroup" aria-label="聊天权限">
            ${TIERS.map(
              (tier) => `
              <label class="radio-card ${activeTier === tier.id ? "is-selected" : ""}">
                <input type="radio" name="accessTier" value="${tier.id}" ${activeTier === tier.id ? "checked" : ""}>
                <div>
                  <div class="radio-card-head">${escapeHtml(tier.label)}</div>
                  <p>${escapeHtml(tierOptionDesc(tier))}</p>
                </div>
              </label>`
            ).join("")}
          </div>
          <div class="page-actions" style="margin-top:12px;">
            <button class="btn solid" id="accessConfirmBtn" type="button" ${state.access.busy || state.access.loading || !status || activeTier === (target && target.granted ? tierFromScopes(target.scopes) : "none") || status.can_confirm !== true ? "disabled" : ""}>${state.access.busy ? "正在提交…" : activeTier === "none" ? "确认关闭访问" : "确认保存权限"}</button>
            <button class="btn ghost" id="accessCheckBtn" type="button" ${state.access.busy ? "disabled" : ""}>检查权限进度</button>
          </div>
          ${actionHint && !(status && (status.requires_reconfirm || status.action === "reconfirm")) ? `<p class="hint access-status-hint" id="accessStatusHint">${escapeHtml(actionHint)}</p>` : ""}
          ${
            op
              ? `<div class="access-op-strip" id="accessLastOp">
                  <span class="access-op-label">最近一次权限操作：</span>
                  <span>${op.in_flight ? "正在处理中" : op.result_known ? "结果已确认" : "等待确认结果"}${op.updated_at ? ` · 更新于 ${escapeHtml(formatTime(op.updated_at))}` : ""}${op.message ? ` · ${escapeHtml(op.message)}` : ""}</span>
                </div>`
              : ""
          }
        </div>
      </section>

      <div class="access-sessions">
        <section class="card access-bound-card">
          <div class="card-hd">
            <h2>已绑定会话</h2>
            <span class="hint">共 ${bindings.length} 个会话</span>
          </div>
          <div class="card-bd">
            ${
              bindings.length === 0
                ? `<p class="muted">还没有绑定会话。开启聊天权限后，在右侧最近会话里点击「绑定」就能接上。</p>`
                : `<div class="bound-list">${bindings
                    .map(
                      (b) => {
                        const matched = sessionById.get(b.session_id);
                        const activeTime = b.updated_at || (matched && matched.updated_at) || "";
                        const activeLabel = activeTime ? formatRelativeTime(activeTime) : "";
                        const shortId = (matched && matched.short_id) || shortSessionId(b.session_id);
                        const previewText = cleanSessionPreview(b.preview || (matched && matched.preview) || "");
                        const isExpired = b.status === "auth_expired";
                        const isPresetBlocked = b.status === "tools_blocked_by_preset";
                        const isMountFailed = b.status === "mount_failed";
                        const isOtherAlbum = Boolean(album && b.album_id && b.album_id !== album.albumId);
                        const badgeClass = b.status === "mounted" ? "badge-active" : b.status === "offline_waiting" ? "badge-readonly" : (isExpired || isPresetBlocked || isMountFailed) ? "badge-paused" : "badge-pending";
                        const mountNoticeText = b.mount_error || (isPresetBlocked ? "当前会话处于纯聊天（Chat）预设，工具白名单已拦截相册工具；请切换到标准（Standard）模式会话，或在预设中放行相册工具。" : "");
                        const mountNoticeTitle = isPresetBlocked ? "会话预设已拦截相册工具" : "会话挂载异常";
                        const liveAlbum = b.album_id ? getAlbum(b.album_id) : null;
                        const albumLabel = (liveAlbum && liveAlbum.characterName) || b.character_name || b.album_name || b.album_id || "";
                        return `
                      <div class="bound-row">
                        <div class="session-meta">
                          <div class="session-title-line">
                            <strong>${escapeHtml(boundSessionHeading(b))}</strong>
                            <span class="badge ${badgeClass}">${escapeHtml(bindingStatusLabel(b))}</span>
                          </div>
                          <div class="session-sub">${escapeHtml(albumLabel)}${isOtherAlbum ? "（其他相册）" : ""}${activeLabel ? ` · ${escapeHtml(activeLabel)}` : ""}${shortId ? ` · #${escapeHtml(shortId)}` : ""}</div>
                          ${isExpired ? `<div class="session-sub">该角色已删除或授权已撤销，会话小图标与相册工具已停用，可点击「解绑」清理。</div>` : ""}
                          ${previewText ? `<div class="session-sub">「${escapeHtml(previewText)}」</div>` : ""}
                          ${mountNoticeText ? `<div class="callout warn" style="margin-top:8px;">${noticeHTML("block", mountNoticeTitle, `<p>${escapeHtml(mountNoticeText)}</p>`)}</div>` : ""}
                        </div>
                        <div class="session-actions">
                          <button class="btn ghost sm" data-unbind-id="${escapeHtml(b.binding_id)}" data-unbind-rev="${escapeHtml(b.revision)}" data-unbind-session="${escapeHtml(b.session_id)}" type="button" ${state.sessions.busy ? "disabled" : ""}>${state.sessions.busy === `unbind:${b.binding_id}` ? "解绑中…" : "解绑"}</button>
                        </div>
                      </div>`;
                      }
                    )
                    .join("")}</div>`
            }
            ${state.sessions.error ? `<div class="callout info" style="margin-top:10px;">${noticeHTML("info", state.sessions.errorTitle || "会话列表读取失败", `<p>${escapeHtml(state.sessions.error)}</p>`)}</div>` : ""}
          </div>
        </section>

        <section class="card access-recent-card">
          <div class="card-hd">
            <h2>最近会话（${sessionsData ? `${sessions.length}${sessionsData.has_more ? "+" : ""} / 共 ${sessionsData.total || sessions.length}` : "…"}）</h2>
            <div class="page-actions" style="gap:8px;">
              <button class="btn ghost sm ${state.sessions.limit === 5 ? "active" : ""}" id="sessionsLimit5Btn" type="button" ${state.sessions.loading ? "disabled" : ""}>最近 5 条</button>
              <button class="btn ghost sm ${state.sessions.limit === 20 ? "active" : ""}" id="sessionsLimit20Btn" type="button" ${state.sessions.loading ? "disabled" : ""}>展开 20 条</button>
            </div>
          </div>
          <div class="card-bd">
            <p class="hint" style="margin:0 0 10px;">空白新会话需先发送一条消息，才会出现在可绑定列表中。</p>
            ${
              bindBlockedByAuth
                ? `<div class="callout info" style="margin-bottom:10px;">${noticeHTML("info", "请先开启聊天权限", `<p>当前角色「${escapeHtml(album.characterName)}」尚未开启聊天权限。请先点击上方「调整权限」选择档位并保存，再绑定或改绑会话。</p>`)}</div>`
                : ""
            }
            ${
              sessions.length > 0
                ? `<div class="sessions-search-row">
                    <input id="sessionsSearchInput" class="sessions-search-input" type="search" placeholder="搜索会话名、摘要或 ID…" value="${escapeHtml(state.sessions.searchQuery || "")}" aria-label="搜索最近会话">
                    ${searchQuery ? `<button class="btn ghost sm" id="sessionsSearchClearBtn" type="button">清空</button>` : ""}
                  </div>`
                : ""
            }
            <div id="recentSessionsBody">
            ${
              state.sessions.loading
                ? `<div class="tk-loading-panel">${renderLoadingInline("正在读取最近会话…")}</div>`
                : renderRecentSessionRows(filteredSessions)
            }
            </div>
          </div>
        </section>

        <section class="card access-astrbot-card">
          <div class="card-hd">
            <h2>外部宿主（AstrBot）配对指引</h2>
            <span class="badge">手动配对</span>
          </div>
          <div class="card-bd">
            <p class="hint">外部宿主需独立登记、配对并取得相册权限，复制相册 ID 不代表已完成授权或配对。本页不展示外部宿主会话列表或实时在线状态。</p>
            ${(() => {
              const copyAllowed = Boolean(album && status && target && target.granted && status.album_id === album.albumId && !state.access.loading);
              return `
            <div class="access-album-id-row" style="margin-top:10px;">
              <div>
                <div class="hint">${copyAllowed ? "当前已授权相册 ID" : "当前相册 ID（请先开启聊天权限并等待状态加载完成）"}</div>
                <code class="mono-inline" id="accessAstrbotAlbumId">${escapeHtml(album.albumId)}</code>
              </div>
              <button class="btn ghost sm" id="accessCopyAlbumIdBtn" type="button" ${copyAllowed ? "" : "disabled"}>复制相册 ID</button>
            </div>
            ${!copyAllowed ? `<p class="hint" style="margin-top:6px;">请先在上方为「${escapeHtml(album.characterName)}」开启聊天权限，权限确认加载后再复制相册 ID。</p>` : ""}`;
            })()}
            ${state.access.copyMessage ? `<p class="hint" style="margin-top:6px;color:${state.access.copyKind === "warn" ? "var(--fg)" : "var(--ok)"};">${escapeHtml(state.access.copyMessage)}</p>` : ""}
            <ol class="hint" style="margin:10px 0 0 18px;display:grid;gap:4px;">
              <li>确认已在上方为「${escapeHtml(album.characterName)}」开启所需聊天权限。</li>
              <li>复制相册 ID，在 AstrBot 等外部宿主配置中独立登记本地服务地址与该 ID。</li>
              <li>完成配对与授权后在外部宿主发起对话验证。</li>
            </ol>
          </div>
        </section>
      </div>
    `;

    if ($("accessRefreshBtn")) $("accessRefreshBtn").onclick = () => loadAccessStatus();
    if ($("sessionsRefreshBtn")) $("sessionsRefreshBtn").onclick = () => loadSessions(state.sessions.limit);
    if ($("accessToggleTierBtn")) {
      $("accessToggleTierBtn").onclick = () => {
        state.access.tierPanelOverride = !panelExpanded;
        renderAccess();
        $("accessToggleTierBtn")?.focus?.({ preventScroll: true });
      };
    }
    if ($("accessAlbumSelect")) {
      $("accessAlbumSelect").onchange = (e) => {
        discardAccessDraft();
        state.access.albumId = e.target.value;
        state.selectedAlbumId = e.target.value;
        state.access.status = null;
        state.access.tierPanelOverride = null;
        state.access.copySeq += 1;
        state.access.copyMessage = "";
        state.access.copyKind = "ok";
        loadAccessStatus();
      };
    }
    container.querySelectorAll('input[name="accessTier"]').forEach((input) => {
      input.onchange = () => {
        if (!input.checked) return;
        state.access.tierDirty = true;
        state.access.tier = input.value;
        state.access.status = null;
        renderAccess();
        loadAccessStatus({ silent: true, preview: true });
      };
    });
    if ($("accessSharingRetryBtn")) $("accessSharingRetryBtn").onclick = () => setSharingEnabled(album);
    if ($("accessSharingToggle")) {
      $("accessSharingToggle").onchange = (e) => {
        if (state.policy.saving || state.policy.loading) {
          $("accessSharingToggle").checked = sharingEnabled(album.detail);
          return;
        }
        const next = Boolean(e && e.target ? e.target.checked : !sharingEnabled(album.detail));
        return setSharingEnabled(album, next);
      };
    }
    if ($("accessConfirmBtn")) $("accessConfirmBtn").onclick = openAuthorizationConfirm;
    if ($("accessCheckBtn")) $("accessCheckBtn").onclick = checkAuthorization;
    if ($("sessionsLimit5Btn")) $("sessionsLimit5Btn").onclick = () => loadSessions(5);
    if ($("sessionsLimit20Btn")) $("sessionsLimit20Btn").onclick = () => loadSessions(20);

    if ($("accessCopyAlbumIdBtn")) {
      $("accessCopyAlbumIdBtn").onclick = async () => {
        const copyAllowed = Boolean(album && status && target && target.granted && status.album_id === album.albumId && !state.access.loading);
        if (!copyAllowed) return;
        const seq = ++state.access.copySeq;
        const targetAlbumId = album.albumId;
        const ok = await copyAlbumId(album);
        if (seq !== state.access.copySeq || state.access.albumId !== targetAlbumId) return;
        if (ok) {
          state.access.copyMessage = "已复制相册 ID。";
          state.access.copyKind = "ok";
        } else {
          state.access.copyMessage = "复制失败，请手动选中上方相册 ID 复制。";
          state.access.copyKind = "warn";
        }
        renderAccess();
      };
    }
    const bindSessionRowActions = () => {
      container.querySelectorAll("[data-bind-session]").forEach((btn) => {
        btn.onclick = () => mutateBinding({ action: "bind", session_id: btn.dataset.bindSession, album_id: album.albumId }, `bind:${btn.dataset.bindSession}`);
      });
      container.querySelectorAll("[data-rebind-session]").forEach((btn) => {
        btn.onclick = () => {
          const body = {
            action: "rebind",
            session_id: btn.dataset.rebindSession,
            album_id: album.albumId,
            binding_id: btn.dataset.rebindBinding,
            binding_revision: Number(btn.dataset.rebindRev) || 0,
          };
          if (btn.dataset.rebindFrom) body.from_album_id = btn.dataset.rebindFrom;
          openBindingConfirm({
            kind: "rebind",
            body,
            busyKey: `rebind:${btn.dataset.rebindSession}`,
            title: "确认改绑会话",
            okLabel: "确认改绑",
            message: [
              `目标相册：${album.characterName}`,
              "影响范围：仅将此会话从原相册改绑到当前相册，不影响当前宿主对各相册的整体权限授权。",
              "点击取消不会改动现有绑定。",
            ].join("\n"),
          });
        };
      });
    };
    bindSessionRowActions();
    if ($("sessionsSearchInput")) {
      $("sessionsSearchInput").oninput = (e) => {
        state.sessions.searchQuery = e.target.value;
        const q = String(state.sessions.searchQuery || "").trim().toLowerCase();
        const nextList = q
          ? sessions.filter((s) => [s.title, cleanSessionPreview(s.preview), s.workspace, s.short_id, s.id].filter(Boolean).join(" ").toLowerCase().includes(q))
          : sessions;
        const host = $("recentSessionsBody");
        if (host) {
          host.innerHTML = renderRecentSessionRows(nextList);
          bindSessionRowActions();
        }
      };
    }
    if ($("sessionsSearchClearBtn")) {
      $("sessionsSearchClearBtn").onclick = () => {
        state.sessions.searchQuery = "";
        renderAccess();
      };
    }
    container.querySelectorAll("[data-unbind-id]").forEach((btn) => {
      btn.onclick = () => {
        const sid = btn.dataset.unbindSession || "";
        const bid = btn.dataset.unbindId;
        const b = bindings.find((item) => item.binding_id === bid) || bindingBySession.get(sid) || {};
        const matched = sessionById.get(sid);
        const title = boundSessionHeading(b) || sid;
        const activeTime = b.updated_at || (matched && matched.updated_at) || "";
        const preview = cleanSessionPreview(b.preview || (matched && matched.preview) || "");
        const sidShort = (matched && matched.short_id) || shortSessionId(sid);
        const lines = [`目标会话：${title}${sidShort ? `（#${sidShort}）` : ""}`];
        if (activeTime) lines.push(`最后活跃：${formatTime(activeTime)}`);
        if (preview) lines.push(`最近摘要：${preview}`);
        lines.push("影响范围：仅解除此会话与相册的绑定关系，不关闭当前宿主对相册的整体权限，也不删除任何照片。");
        lines.push("点击取消不会改动现有绑定。");
        openBindingConfirm({
          kind: "unbind",
          body: {
            action: "unbind",
            session_id: sid,
            binding_id: bid,
            binding_revision: Number(btn.dataset.unbindRev) || 0,
          },
          busyKey: `unbind:${bid}`,
          title: "确认解绑会话",
          okLabel: "确认解绑",
          message: lines.join("\n"),
        });
      };
    });
  }

  // =========================================================================
  // 视图 3：生图工坊
  // =========================================================================

  const studioNonce = document.currentScript?.nonce;

  async function studioFetch(path, options = {}) {
    if (!path.startsWith("/api/")) throw new Error("工坊请求地址无效。");
    const headers = new Headers(options.headers);
    if (options.method && options.method !== "GET") headers.set("X-Tokilife-CSRF", CSRF);
    return fetch(STUDIO_BASE + path, { ...options, credentials: "same-origin", headers });
  }

  async function ensureStudioLoaded() {
    const st = state.studio;
    if (st.canvas || st.loading) return;
    st.loading = true;
    const host = $("studioCanvas");
    const root = host.shadowRoot || host.attachShadow({ mode: "open" });
    root.textContent = "正在加载生图工坊…";
    try {
      const base = STUDIO_BASE + "/canvas/";
      const scriptReady = window.mountStudioCanvas || new Promise((resolve, reject) => {
        const script = document.createElement("script");
        script.nonce = studioNonce;
        script.dataset.canvas = "";
        script.src = base + "app.js";
        script.onload = () => resolve(window.mountStudioCanvas);
        script.onerror = reject;
        document.head.append(script);
      });
      const [mount, fragment] = await Promise.all([scriptReady, fetch(base + "index.html")]);
      if (!fragment.ok) throw new Error();
      const wrapper = document.createElement("div");
      wrapper.className = "studio-root";
      wrapper.innerHTML = await fragment.text();
      const style = document.createElement("link");
      style.rel = "stylesheet";
      style.href = base + "styles.css";
      const styled = new Promise((resolve, reject) => {
        style.onload = resolve;
        style.onerror = reject;
      });
      wrapper.hidden = true;
      root.replaceChildren(style, wrapper);
      await styled;
      const syncTheme = () => {
        wrapper.dataset.theme = document.documentElement.dataset.theme;
        root.dispatchEvent(new Event("studio-theme-change"));
      };
      syncTheme();
      wrapper.hidden = false;
      const initId = String(state.selectedAlbumId || "");
      const initAlbum = getAlbum(initId);
      const shouldForceClear = Boolean(st.forceClearPreviewOnMount);
      st.forceClearPreviewOnMount = false;
      st.canvas = await mount({
        root,
        fetch: studioFetch,
        media: studioPublicURL,
        saveToAlbum: saveStudioOutputToAlbum,
        onRefPackChange: handleStudioRefPackChange,
        onSettingsChanged: handleStudioSettingsChange,
        initialTargetAlbum: shouldForceClear && initId ? { id: initId, label: initAlbum ? initAlbum.characterName : "" } : null,
      });
      syncStudioTargetAlbum(shouldForceClear);
      document.addEventListener("studio-theme-change", syncTheme);
      syncTheme();
    } catch {
      const retry = document.createElement("button");
      retry.className = "btn";
      retry.textContent = "工坊加载失败，点击重试";
      retry.onclick = ensureStudioLoaded;
      root.replaceChildren(retry);
    } finally {
      st.loading = false;
    }
  }

  function syncStudioTargetAlbum(forceClear = false) {
    const st = state.studio;
    if (!st.canvas) return;
    const nextId = String(state.selectedAlbumId || "");
    if (!forceClear && st.boundAlbumId === null) {
      st.boundAlbumId = nextId;
      return;
    }
    if (!forceClear && st.boundAlbumId === nextId) return;
    st.boundAlbumId = nextId;
    const album = getAlbum(nextId);
    st.canvas.setTargetAlbum?.(nextId, album ? album.characterName : "");
  }

  const STUDIO_TIME_SLOT_LABELS = {
    day: "日间",
    evening: "傍晚",
    late_night: "深夜",
    morning: "清晨",
    afternoon: "午后",
    night: "夜晚",
  };

  const STUDIO_SCENE_LABELS = {
    sofa: "客厅沙发",
    desk: "书桌",
    bed: "卧室床边",
    kitchen: "厨房",
    window_outdoor: "窗边",
    bedroom: "卧室",
    living_room: "客厅",
    balcony: "阳台",
    cafe: "咖啡馆",
    outdoor: "户外",
  };

  const STUDIO_STAGE_LABELS = {
    face_anchor: "正脸锚图",
    portrait_anchor: "正脸锚图",
    fullbody_transparent: "全身透明立绘",
    life_photo: "第一人称自拍",
    life_draft: "第一人称自拍",
    life_photo_pro: "第一人称随手拍",
    life_pro: "第一人称随手拍",
  };

  const STUDIO_PROMPT_BOILERPLATE_RE = /(?:严格保持图\s*1|以图\s*1|参考图\s*[123]|Camera constraint|RGBA|无白边|严禁出现角色脸部|单臂自然伸向画面前景|3D白模|画风参考图)/i;

  const STUDIO_SEMANTIC_VOCAB = [
    "热饮", "咖啡", "奶茶", "热茶", "茶", "杯子", "马克杯", "举杯", "点心", "甜点", "零食", "早餐", "晚餐", "夜宵",
    "茶几", "毛毯", "毯子", "抱枕", "沙发", "书桌", "桌面", "书本", "笔记本", "电脑", "键盘", "台灯",
    "窗边", "窗户", "窗帘", "阳台", "厨房", "卧室", "床边", "客厅", "地板", "地毯", "花瓶", "绿植", "镜子", "咖啡馆", "户外",
    "长裤", "短裤", "裙子", "卫衣", "毛衣", "睡衣", "家居服", "外套", "衬衫", "袖口", "衣袖", "袜子", "拖鞋", "围巾", "发带", "眼镜",
    "日间", "白天", "自然光", "清晨", "午后", "傍晚", "暖光", "黄昏", "深夜", "暖灯", "夜晚", "阴天", "雨天", "晴天", "阳光", "夕阳", "月光",
    "自拍", "随手拍", "生活照", "微笑", "托腮", "看书", "发呆", "靠窗",
  ];

  const STUDIO_SEMANTIC_SCENE_TAGS = {
    sofa: ["客厅", "沙发"],
    living_room: ["客厅"],
    desk: ["书桌", "桌面"],
    bed: ["卧室", "床边"],
    bedroom: ["卧室"],
    kitchen: ["厨房"],
    window_outdoor: ["窗边", "户外"],
    balcony: ["阳台"],
    cafe: ["咖啡馆", "咖啡"],
    outdoor: ["户外"],
  };

  const STUDIO_SEMANTIC_TIME_TAGS = {
    day: ["日间", "白天"],
    morning: ["清晨"],
    afternoon: ["午后"],
    evening: ["傍晚"],
    late_night: ["深夜", "夜晚"],
    night: ["夜晚"],
  };

  const STUDIO_BOILERPLATE_CLAUSE_RE = /(?:严格保持[^。；;\n]*|以图\s*[123][^。；;\n]*|参考图\s*[123][^。；;\n]*|Camera constraint[^。；;\n]*|严禁出现[^。；;\n]*|严禁露脸[^。；;\n]*|禁止向写实[^。；;\n]*|单臂自然伸向画面[^。；;\n]*|拍摄设备完全在画框外[^。；;\n]*|画面中严禁出现手机[^。；;\n]*|3D白模[^。；;\n]*|RGBA[^。；;\n]*|无白边[^。；;\n]*|绝不出现[^。；;\n]*|统一2D[^。；;\n]*)/gi;

  function utf8ByteLength(str) {
    try {
      return new TextEncoder().encode(str).length;
    } catch (_) {
      return str.length * 3;
    }
  }

  function extractStudioSemanticTags(item) {
    if (!item || typeof item !== "object") return [];
    const tags = [];
    const seen = new Set();
    const pushTag = (raw) => {
      const t = String(raw || "").trim();
      if (!t || seen.has(t) || utf8ByteLength(t) > 64) return;
      if (STUDIO_PROMPT_BOILERPLATE_RE.test(t) || /^shot_/i.test(t) || /^生图工坊成片/.test(t)) return;
      seen.add(t);
      tags.push(t);
    };

    const timeSlot = String(item.time_slot || "").trim();
    for (const t of STUDIO_SEMANTIC_TIME_TAGS[timeSlot] || []) pushTag(t);

    const sceneTag = String(item.scene_tag || "").trim();
    for (const t of STUDIO_SEMANTIC_SCENE_TAGS[sceneTag] || []) pushTag(t);

    const presetId = String(item.preset_id || "").trim();
    const stageKey = presetId || sceneTag;
    const fixedDaily = item.shot_mode === "fixed_plate" &&
      ["life_photo", "life_photo_pro", "life_draft", "life_pro"].includes(stageKey);
    if (fixedDaily) {
      pushTag("生活照");
    } else if (stageKey === "life_photo" || stageKey === "life_draft") {
      pushTag("自拍");
    } else if (stageKey === "life_photo_pro" || stageKey === "life_pro") {
      pushTag("随手拍");
    }

    const rawParts = [];
    if (typeof item.scene_name === "string" && item.scene_name.trim()) rawParts.push(item.scene_name.trim());
    if (Array.isArray(item.quick_tags)) {
      for (const qt of item.quick_tags) {
        const cleaned = String(qt || "").replace(/^\+\s*/, "").trim();
        if (!cleaned || /严禁露脸|写实漂移/.test(cleaned)) continue;
        rawParts.push(cleaned);
      }
    }
    if (typeof item.prompt === "string" && item.prompt.trim()) {
      const stripped = item.prompt.replace(STUDIO_BOILERPLATE_CLAUSE_RE, " ");
      if (stripped.trim()) rawParts.push(stripped);
    }
    const combined = rawParts.join(" ");
    for (const word of STUDIO_SEMANTIC_VOCAB) {
      if (combined.includes(word)) pushTag(word);
    }
    if (Array.isArray(item.tags)) {
      for (const t of item.tags) pushTag(t);
    }
    return tags.slice(0, 24);
  }

  function formatStudioPhotoSummary(item) {
    const presetId = String(item?.preset_id || "").trim();
    const sceneTag = String(item?.scene_tag || "").trim();
    const timeSlot = String(item?.time_slot || "").trim();
    const stageKey = presetId || sceneTag;
    const fixedDaily = item?.shot_mode === "fixed_plate" &&
      ["life_photo", "life_photo_pro", "life_draft", "life_pro"].includes(stageKey);
    const stageLabel = fixedDaily ? "生活照" : STUDIO_STAGE_LABELS[stageKey] || "";
    if (stageKey === "face_anchor" || stageKey === "portrait_anchor" || stageKey === "fullbody_transparent") {
      return stageLabel;
    }
    const timeLabel = STUDIO_TIME_SLOT_LABELS[timeSlot] || "";
    const sceneLabel = STUDIO_SCENE_LABELS[sceneTag] || "";
    const parts = [timeLabel, sceneLabel, stageLabel].filter(Boolean);
    if (parts.length > 0) return parts.join(" · ");
    const rawPrompt = String(item?.prompt || "").trim();
    if (rawPrompt && rawPrompt.length <= 32 && !/[\r\n]/.test(rawPrompt) && !STUDIO_PROMPT_BOILERPLATE_RE.test(rawPrompt) && !/^生图工坊成片\b/.test(rawPrompt)) {
      return rawPrompt;
    }
    return "工坊日常照片";
  }

  function formatPhotoCardSummary(rawSummary) {
    const text = typeof rawSummary === "string" ? rawSummary.trim() : "";
    if (!text) return "（无描述）";
    const hasLegacyPrefix = /^生图工坊成片(?:\s|[：:]|$)/.test(text);
    const hasPromptBoilerplate = STUDIO_PROMPT_BOILERPLATE_RE.test(text);
    if (!hasLegacyPrefix) return text;

    const stripped = text.replace(/^生图工坊成片(?:\s+shot_[^\s：:]+)?\s*[：:]?\s*/i, "").trim();
    const neutral = /第三人称|固定机位|fixed_plate|保持原机位|同一机位|锁定原空镜|非第一人称|不是第一人称|非自拍|非\s*POV/i.test(stripped);
    const legacyDaily = neutral || /^生图工坊成片\s+shot_0?4(?!\d)/i.test(text) || /姊妹图|随手拍|露袖口/.test(stripped);
    if (!legacyDaily && stripped && stripped.length <= 40 && !hasPromptBoilerplate) {
      return stripped;
    }
    const clues = [];
    if (/深夜/.test(stripped)) clues.push("深夜");
    else if (/傍晚/.test(stripped)) clues.push("傍晚");
    else if (/清晨/.test(stripped)) clues.push("清晨");
    else if (/午后/.test(stripped)) clues.push("午后");
    else if (/日间|白天/.test(stripped)) clues.push("日间");

    if (/沙发/.test(stripped)) clues.push("客厅沙发");
    else if (/书桌|桌面/.test(stripped)) clues.push("书桌");
    else if (/卧室|床边|上床/.test(stripped)) clues.push("卧室床边");
    else if (/厨房/.test(stripped)) clues.push("厨房");
    else if (/阳台/.test(stripped)) clues.push("阳台");
    else if (/窗边/.test(stripped)) clues.push("窗边");
    else if (/户外/.test(stripped)) clues.push("户外");

    // 旧姊妹图可能把立绘写作参考，镜头编号本身也不能证明是 POV。
    if (neutral) clues.push("生活照");
    else if (/不露脸|POV/i.test(stripped)) clues.push("第一人称随手拍");
    else if (/自拍/.test(stripped)) clues.push("第一人称自拍");
    else if (/第一人称/.test(stripped)) clues.push("第一人称随手拍");
    else if (legacyDaily) clues.push("生活照");
    else if (/全身.*立绘|透明背景|RGBA/i.test(stripped)) clues.push("全身透明立绘");
    else if (/正脸锚|正面平视胸像|定五官/.test(stripped)) clues.push("正脸锚图");

    if (clues.length > 0) return clues.join(" · ");
    return "工坊制作照片";
  }

  async function saveStudioOutputToAlbum(item) {
    const st = state.studio;
    if (st.savingKey) return;
    // 工坊目标角色只认明确选中的相册，未选择时不默认套用同名或第一本相册。
    const album = getAlbum(state.selectedAlbumId);
    if (!album) {
      st.saveError = "请先在「角色管理」建立并选中一个角色相册，再保存成片。";
      renderStudio();
      return;
    }
    const key = item.abs_path || item.output_rel_path || item.shot_id || item.url;
    st.savingKey = key;
    st.saveError = "";
    renderStudio();
    try {
      const url = studioPublicURL(item.url || "");
      if (!url) throw new ApiError("invalid_argument", "成片没有可读取的文件地址。", 422);
      const resp = await fetch(url, { credentials: "same-origin", cache: "no-store" });
      if (!resp.ok) throw new ApiError("studio_file_failed", `读取成片文件失败（HTTP ${resp.status}）`, resp.status);
      const blob = await resp.blob();
      const buf = await blob.arrayBuffer();
      const sha = await sha256Hex(buf);
      const fileName = String(item.output_rel_path || item.shot_id || "studio-output.png").split("/").pop() || "studio-output.png";
      const summary = formatStudioPhotoSummary(item);
      const stageKey = String(item?.preset_id || "").trim() || String(item?.scene_tag || "").trim();
      const isFaceAnchor = stageKey === "face_anchor" || stageKey === "portrait_anchor";
      const isFullbodyRef = stageKey === "fullbody_transparent" || item?.transparent === true;
      const isRefAsset = isFaceAnchor || isFullbodyRef;
      const form = new FormData();
      form.append("file", new File([blob], fileName, { type: blob.type || "image/png" }), fileName);
      form.append("purpose", isRefAsset ? "reference" : "daily");
      if (isRefAsset) form.append("reference_kind", isFaceAnchor ? "face" : "character_art");
      form.append("source_ref", `studio:${(item.shot_id || fileName)}`.slice(0, 256));
      form.append("sha256", sha);
      form.append("visual_summary", summary.slice(0, 2000));
      if (!isRefAsset) {
        const semanticTags = extractStudioSemanticTags(item);
        if (semanticTags.length > 0) {
          form.append("tags", JSON.stringify(semanticTags));
        }
      }
      await apiJSON(`/albums/${encodeURIComponent(album.albumId)}/photo-versions`, {
        method: "POST",
        form,
        idempotencyKey: uuid(),
      });
      await ackTrustedPendingAfterSuccess();
      await loadMe();
      const fresh = getAlbum(album.albumId);
      if (fresh) {
        await loadAlbumDetail(fresh);
        await searchAlbumPhotos(fresh, { keyword: fresh.searchedKeyword || "" });
      }
      state.selectedAlbumId = album.albumId;
      showToast(
        isRefAsset
          ? `已保存为「${album.characterName}」的角色参考图（用于后续生图参考，不参与聊天日常发图）。`
          : `成片已保存到相册「${album.characterName}」。`,
        "ok"
      );
      renderAll();
    } catch (err) {
      st.saveError = err.message;
    }
    st.savingKey = "";
    renderStudio();
  }

  function handleStudioSettingsChange() {
    loadSettingsData().then(() => {
      renderGuide();
      if (state.activeNav === "settings") renderSettings();
      if (state.activeNav === "system") renderSystem();
    }).catch(() => {});
  }

  function handleStudioRefPackChange(nextStatus) {
    if (!nextStatus || typeof nextStatus !== "object") return;
    state.system.refpack = nextStatus;
    state.system.refpackError = "";
    if (state.settings.data && state.settings.data.reference_pack) {
      state.settings.data.reference_pack.ready = nextStatus.references_ready === true;
    }
    if (state.studio.canvas || state.activeNav === "studio") renderStudio();
    if (state.activeNav === "system") renderSystem();
  }

  function renderStudio() {
    const container = $("view-studio");
    if (!container) return;
    if (!$("studioCanvas")) {
      container.innerHTML = `
        <div id="studioToolbarHost"></div>
        <div class="studio-status-line" role="status" id="studioStatus"></div>
        <div id="studioCanvas"></div>`;
    }
    const st = state.studio;
    const album = getAlbum(state.selectedAlbumId);
    const host = $("studioToolbarHost");
    if (host) {
      const currentId = album ? album.albumId : "";
      const options = state.albums
        .map((a) => `<option value="${escapeHtml(a.albumId)}" ${a.albumId === currentId ? "selected" : ""}>${escapeHtml(a.characterName)}</option>`)
        .join("");
      const sysRp = state.system.refpack;
      const sysRpErr = state.system.refpackError;
      const settingsRef = (state.settings.data && state.settings.data.reference_pack) || {};
      const refUnverified = Boolean(sysRpErr);
      const refPartialMissing = !refUnverified && Boolean(sysRp && sysRp.partial_missing === true && sysRp.references_ready !== true);
      const refReady = !refUnverified && (sysRp ? sysRp.references_ready === true : settingsRef.ready === true);
      const refBadgeCls = refReady ? "badge-active" : (refUnverified || refPartialMissing) ? "badge-pending" : "badge-readonly";
      const refBadgeText = refUnverified
        ? "高清参考包状态未核实"
        : refReady
          ? "高清参考包已就绪"
          : refPartialMissing
            ? "高清原图缺失，已回退预览"
            : "高清参考包未就绪";
      const mark = album ? escapeHtml((album.characterName || "?").slice(0, 1)) : "—";
      host.innerHTML = `
        <div class="studio-toolbar" id="studioToolbar" role="group" aria-label="生图工坊目标角色">
          <span class="studio-target-mark" aria-hidden="true">${mark}</span>
          <div class="studio-target-info">
            <small>目标角色</small>
            <strong id="studioTargetName">${album ? escapeHtml(album.characterName) : "未选择相册"}</strong>
          </div>
          <select id="studioAlbumSelect" aria-label="选择保存成片的角色相册">
            <option value="" ${currentId ? "" : "selected"}>${state.albums.length === 0 ? "请先建立角色相册" : "未选择相册"}</option>
            ${options}
            <option value="__create_new__">+ 新建角色…</option>
          </select>
          <span class="toolbar-spacer"></span>
          <span class="badge ${refBadgeCls}" id="studioPackBadge">${refBadgeText}</span>
          <button class="btn ghost sm" id="studioManagePackBtn" type="button" title="前往系统设置管理高清参考包">管理参考包</button>
          <button class="btn ghost sm" id="studioGoAlbumsBtn" type="button">角色管理</button>
        </div>`;
      if ($("studioAlbumSelect")) {
        $("studioAlbumSelect").onchange = (e) => {
          if (e.target.value === "__create_new__") {
            e.target.value = currentId;
            openCreateAlbumModal();
            return;
          }
          state.selectedAlbumId = e.target.value || "";
          syncStudioTargetAlbum();
          renderStudio();
        };
      }
      if ($("studioGoAlbumsBtn")) $("studioGoAlbumsBtn").onclick = () => switchNav("albums");
      if ($("studioManagePackBtn")) $("studioManagePackBtn").onclick = () => switchNav("system");
    }
    const statusEl = $("studioStatus");
    if (statusEl) {
      statusEl.textContent = st.saveError || (st.savingKey ? "正在保存成片…" :
        album ? "成片保存到「" + album.characterName + "」" : "先在「角色管理」选择相册，即可保存成片。");
    }
  }

  // =========================================================================
  // 视图 4：设置与用量（自动补图策略、ARK Key、本地素材库）
  // =========================================================================

  function ensureSettingsLoaded() {
    if (!state.settings.data && !state.settings.loading) {
      loadSettingsData().then(() => {
        renderGuide();
        if (state.activeNav === "settings") renderSettings();
      });
    }
    if (state.policy.albumId && !state.policy.detail && !state.policy.loading) {
      loadPolicy(state.policy.albumId);
    }
  }

  const SHARING_FIELDS = ["sharing_enabled", "sharing_daily_limit", "sharing_daily_window_minutes"];
  const GENERATION_FIELDS = ["agent_enabled", "preset", "max_daily_count", "min_interval_minutes", "max_daily_units"];
  let policyRequestSeq = 0;

  function policyFieldChanged(field, a, b) {
    if (!a || !b) return false;
    if (field === "sharing_enabled" || field === "agent_enabled") {
      return Boolean(a[field]) !== Boolean(b[field]);
    }
    if (field === "preset") {
      return String(a[field] ?? "") !== String(b[field] ?? "");
    }
    if (a[field] === "" || b[field] === "") {
      return String(a[field] ?? "") !== String(b[field] ?? "");
    }
    return Number(a[field]) !== Number(b[field]);
  }

  function mergePolicyDraft(nextBase, prevBase, prevDraft, fields) {
    const nextDraft = Object.assign({}, nextBase);
    if (!prevBase || !prevDraft || !Array.isArray(fields)) return nextDraft;
    for (const field of fields) {
      if (policyFieldChanged(field, prevDraft, prevBase)) {
        nextDraft[field] = prevDraft[field];
      }
    }
    return nextDraft;
  }

  function numOrDefault(value, fallback) {
    if (value === undefined || value === null || value === "") return fallback;
    const n = Number(value);
    return Number.isFinite(n) && n >= 0 ? Math.floor(n) : fallback;
  }

  function policyDraftFromDetail(detail) {
    const gen = (detail && detail.configured && detail.configured.generation) || {};
    const sharing = (detail && detail.configured && detail.configured.sharing) ||
      (detail && detail.effective && detail.effective.sharing) || {};
    const dailyLimit = Number(sharing.daily_limit);
    const dailyWindow = Number(sharing.daily_window_minutes);
    return {
      sharing_enabled: sharingEnabled(detail),
      sharing_daily_limit: Number.isFinite(dailyLimit) && dailyLimit > 0 ? Math.floor(dailyLimit) : SHARE_DEFAULTS.limit,
      sharing_daily_window_minutes: Number.isFinite(dailyWindow) && dailyWindow > 0 ? Math.floor(dailyWindow) : SHARE_DEFAULTS.window_minutes,
      agent_enabled: Boolean(gen.agent_enabled),
      preset: gen.preset || "standard",
      max_daily_count: numOrDefault(gen.max_daily_count, PRESETS.standard.count),
      min_interval_minutes: numOrDefault(gen.min_interval_minutes, PRESETS.standard.interval),
      max_daily_units: numOrDefault(gen.max_daily_units, PRESETS.standard.units),
    };
  }

  // 策略读写统一入口：按相册找到角色 ID，读取今日用量并记录当前数据的版本标识。
  // 返回 { status: "ok" | "error" | "stale", ... }，确保保存与冲突恢复能严格区分结果。
  async function loadPolicy(albumId, opts = {}) {
    const album = getAlbum(albumId);
    if (!album) return { status: "stale" };
    const silent = Boolean(opts && opts.silent);
    if (silent && (state.policy.loading || state.policy.saving || policyDirty())) {
      return { status: "skipped" };
    }
    const reqId = ++policyRequestSeq;
    const mergeFields = opts.preserveFields ?? [...SHARING_FIELDS, ...GENERATION_FIELDS];
    state.policy.albumId = album.albumId;
    if (!silent) {
      state.policy.loading = true;
      state.policy.error = "";
    }
    // R04：用量日期由当前相册时区计算，切换相册或跨天重读时不沿用上一本相册的日期。
    const day = albumDay(album);
    state.policy.day = day;
    if (!silent && state.activeNav === "settings") renderSettings();
    try {
      const { data, resp } = await apiJSON(`/characters/${encodeURIComponent(album.characterId)}/album?day=${encodeURIComponent(day)}`);
      if (reqId !== policyRequestSeq || state.policy.albumId !== albumId) return { status: "stale" };
      if (silent && (state.policy.saving || policyDirty())) return { status: "skipped" };
      const detail = data.data || data;
      const etag = resp.headers.get("ETag") || "";
      if ((detail.album_id && detail.album_id !== albumId) ||
          (detail.character_id && detail.character_id !== album.characterId)) {
        throw new Error("回读的相册目标与当前选择不一致，已暂停保存，请点击「重新读取」。");
      }
      if (!etag) throw new Error("未能读取到有效版本信息，已暂停保存，请点击「重新读取」。");
      if (album.detail?.album_id && typeof album.detail.configured?.sharing?.enabled === "boolean" &&
          !verifiedSharing(album, detail, etag)) {
        throw new Error("未能核实分享状态，已暂停保存，请重新读取。");
      }
      album.detail = detail;
      if (isValidIanaTimezone(detail && detail.timezone)) {
        const zonedDay = albumDay(album);
        if (zonedDay !== day) {
          if (!silent) state.policy.loading = false;
          return loadPolicy(album.albumId, opts);
        }
      }
      applyPolicyDetail(album, detail, etag, mergeFields);
      state.authzCache[album.albumId] = state.authzCache[album.albumId] || { granted: false, scopes: [] };
      if (!silent) state.policy.loading = false;
      if (!silent && state.activeNav === "settings") renderSettings();
      return { status: "ok", etag, base: state.policy.base, detail };
    } catch (err) {
      if (reqId !== policyRequestSeq || state.policy.albumId !== albumId) return { status: "stale" };
      if (silent) return { status: "error", error: err };
      invalidatePolicy(album, err.message);
      state.policy.loading = false;
      if (state.activeNav === "settings") renderSettings();
      return { status: "error", error: err };
    } finally {
      if (!silent && reqId === policyRequestSeq && state.activeNav === "access") renderAccess();
    }
  }

  function sharingCardDirty(d = state.policy.draft, b = state.policy.base) {
    if (!d || !b) return false;
    return Boolean(d.sharing_enabled) !== Boolean(b.sharing_enabled) || sharingFrequencyDirty(d, b);
  }

  function policyDirty() {
    const d = state.policy.draft;
    const b = state.policy.base;
    return !!d && !!b && (sharingCardDirty(d, b) || generationDirty(d, b));
  }

  function sharingFrequencyDirty(d = state.policy.draft, b = state.policy.base) {
    if (!d || !b) return false;
    return (
      Number(d.sharing_daily_limit) !== Number(b.sharing_daily_limit) ||
      Number(d.sharing_daily_window_minutes) !== Number(b.sharing_daily_window_minutes)
    );
  }

  function sharingFrequencyError(d) {
    if (!d) return "";
    const limit = Number(d.sharing_daily_limit);
    const minutes = Number(d.sharing_daily_window_minutes);
    if (!Number.isInteger(limit) || limit < 1 || limit > SHARE_LIMITS.maxLimit) {
      return `窗口上限需为 1–${SHARE_LIMITS.maxLimit} 的整数。`;
    }
    if (!Number.isInteger(minutes) || minutes < 1 || minutes > SHARE_LIMITS.maxWindowMinutes) {
      return `窗口时长需为 1–${SHARE_LIMITS.maxWindowMinutes} 的整数分钟。`;
    }
    return "";
  }

  function generationDirty(d, b) {
    return (
      Boolean(d.agent_enabled) !== Boolean(b.agent_enabled) ||
      String(d.preset) !== String(b.preset) ||
      Number(d.max_daily_count) !== Number(b.max_daily_count) ||
      Number(d.min_interval_minutes) !== Number(b.min_interval_minutes) ||
      Number(d.max_daily_units) !== Number(b.max_daily_units)
    );
  }

  function policyNeedsConfirm() {
    const d = state.policy.draft;
    const b = state.policy.base;
    if (!d || !b) return false;
    const enabling = Boolean(d.agent_enabled) && !Boolean(b.agent_enabled);
    const raising =
      Number(d.max_daily_count) > Number(b.max_daily_count) ||
      Number(d.max_daily_units) > Number(b.max_daily_units) ||
      (Number(d.min_interval_minutes) > 0 && Number(b.min_interval_minutes) > 0 && Number(d.min_interval_minutes) < Number(b.min_interval_minutes));
    return enabling || raising;
  }

  async function savePolicy(confirmed, scope = "all") {
    const album = getAlbum(state.policy.albumId);
    const d = state.policy.draft ? Object.assign({}, state.policy.draft) : null;
    const b = state.policy.base ? Object.assign({}, state.policy.base) : null;
    if (!album || !d || !b || state.policy.loading || state.policy.saving) return;
    if (!state.policy.etag) {
      state.policy.message = "版本信息还没有准备好，请先点一下「重新读取」后再保存。";
      state.policy.messageKind = "warn";
      renderSettings();
      return;
    }
    const saveSharing = scope === "sharing" || scope === "all";
    const saveGeneration = scope === "generation" || scope === "all";
    const otherSharingDirty = !saveSharing && sharingCardDirty(d, b);
    const otherGenDirty = !saveGeneration && generationDirty(d, b);

    if (saveSharing && sharingFrequencyDirty(d, b)) {
      const shareErr = sharingFrequencyError(d);
      if (shareErr) {
        state.policy.message = shareErr;
        state.policy.messageKind = "warn";
        state.policy.error = "";
        renderSettings();
        return;
      }
    }
    state.policy.saving = true;
    state.policy.message = "";
    state.policy.error = "";
    renderSettings();
    try {
      const configuredSharing = (state.policy.detail && state.policy.detail.configured && state.policy.detail.configured.sharing) || {};
      // 双卡隔离：保存免费卡时仅取免费卡草稿，不附带付费草稿；
      // 保存付费卡时，sharing 字段必须取服务端已保存基线，绝不顺带提交免费卡未确认草稿。
      const sharing = saveSharing
        ? { ...configuredSharing, enabled: Boolean(d.sharing_enabled) }
        : { ...configuredSharing, enabled: Boolean(b.sharing_enabled) };
      if (saveSharing && sharingFrequencyDirty(d, b)) {
        sharing.daily_limit = Math.trunc(Number(d.sharing_daily_limit));
        sharing.daily_window_minutes = Math.trunc(Number(d.sharing_daily_window_minutes));
      }
      const body = { sharing };
      if (saveGeneration && (scope === "generation" || generationDirty(d, b))) {
        body.generation = {
          agent_enabled: Boolean(d.agent_enabled),
          preset: String(d.preset || "standard"),
          max_daily_count: Number(d.max_daily_count) || 0,
          min_interval_minutes: Number(d.min_interval_minutes) || 0,
          max_daily_units: Number(d.max_daily_units) || 0,
        };
      }
      if (confirmed && saveGeneration) body.confirm_billing = true;
      await putPolicy(album, body, state.policy.etag);
      closeModal("confirmSettingsModal");
      state.policy.confirm = null;
      const otherFields = [
        ...(otherSharingDirty ? SHARING_FIELDS : []),
        ...(otherGenDirty ? GENERATION_FIELDS : []),
      ];
      const readRes = await loadPolicy(album.albumId, { preserveFields: otherFields });
      if (!readRes || readRes.status === "stale" || state.policy.albumId !== album.albumId) {
        state.policy.saving = false;
        renderSettings();
        return;
      }
      const sharingMismatch = saveSharing && (
        Boolean(readRes.base && readRes.base.sharing_enabled) !== Boolean(d.sharing_enabled) ||
        (sharingFrequencyDirty(d, b) && sharingFrequencyDirty(d, readRes.base))
      );
      const genMismatch = saveGeneration && (scope === "generation" || generationDirty(d, b)) &&
        readRes.base && generationDirty({
          agent_enabled: Boolean(d.agent_enabled),
          preset: String(d.preset || "standard"),
          max_daily_count: Number(d.max_daily_count) || 0,
          min_interval_minutes: Number(d.min_interval_minutes) || 0,
          max_daily_units: Number(d.max_daily_units) || 0,
        }, readRes.base);
      if (readRes.status !== "ok") {
        // 回读失败或版本失效：保留输入并明确提示未能核实，绝不误报成功。
        state.policy.draft = Object.assign({}, state.policy.draft || {}, d);
        state.policy.message = "已提交，但未能核实最新状态。已保留输入并暂停保存，请点击「重新读取」确认。";
        state.policy.messageKind = "warn";
      } else if (sharingMismatch || genMismatch) {
        if (sharingMismatch) {
          state.policy.draft = Object.assign({}, state.policy.draft || d, {
            sharing_enabled: d.sharing_enabled,
            sharing_daily_limit: d.sharing_daily_limit,
            sharing_daily_window_minutes: d.sharing_daily_window_minutes,
          });
        }
        if (genMismatch) {
          state.policy.draft = Object.assign({}, state.policy.draft || d, {
            agent_enabled: d.agent_enabled,
            preset: d.preset,
            max_daily_count: d.max_daily_count,
            min_interval_minutes: d.min_interval_minutes,
            max_daily_units: d.max_daily_units,
          });
        }
        state.policy.message = "已提交，但回读结果与本次提交不一致。已保留输入，请重新读取核对。";
        state.policy.messageKind = "warn";
      } else if (otherGenDirty) {
        state.policy.message = "";
        state.policy.messageKind = "ok";
        showToast("免费分享设置已更新，自动补图未保存草稿已保留。", "ok");
      } else if (otherSharingDirty) {
        state.policy.message = "";
        state.policy.messageKind = "ok";
        showToast("自动补图策略已更新，免费分享未保存草稿已保留。", "ok");
      } else {
        state.policy.message = "";
        state.policy.messageKind = "ok";
        showToast("策略已保存。", "ok");
      }
    } catch (err) {
      if (err.code === "revision_conflict" || err.status === 412) {
        closeModal("confirmSettingsModal");
        state.policy.confirm = null;
        const readRes = await loadPolicy(album.albumId, {
          preserveFields: [...SHARING_FIELDS, ...GENERATION_FIELDS],
        });
        if (readRes && readRes.status !== "stale" && state.policy.albumId === album.albumId) {
          if (readRes.status === "ok") {
            state.policy.message = "保存失败，策略版本已变化。已保留你实际修改的字段并更新最新基线，请核对后重新确认保存。";
          } else {
            state.policy.message = "保存失败，策略版本已变化，且未能获取最新版本。已保留草稿并暂停保存，请点击「重新读取」。";
          }
          state.policy.messageKind = "warn";
        }
      } else if (err.code === "api_key_required") {
        closeModal("confirmSettingsModal");
        state.policy.confirm = null;
        state.policy.error = err.message;
      } else {
        closeModal("confirmSettingsModal");
        state.policy.confirm = null;
        state.policy.error = err.message;
      }
    }
    state.policy.saving = false;
    renderAll();
  }

  async function saveApiKey(opts = {}) {
    const st = state.settings;
    if (st.keyBusy || st.genTestBusy) return;
    const key = String(st.keyDraft || "").trim();
    const baseUrl = String(st.genBaseUrlDraft || "").trim();
    const model = String(st.genModelDraft || "").trim();
    const allowWithoutKey = Boolean(opts && opts.allowWithoutKey);
    st.keyMessage = "";
    if (!key && !allowWithoutKey) {
      st.keyMessage = "请填写火山方舟 ARK API Key。";
      st.keyMessageKind = "warn";
      renderSystem();
      return;
    }
    const confirmed = confirmSavedKeyOrigin(st, key, baseUrl, "保存");
    if (confirmed === false) return;
    st.keyBusy = true;
    renderSystem();
    try {
      const payload = {};
      if (confirmed) payload.confirm_saved_key_origin = confirmed;
      if (key) payload.api_key = key;
      if (st.genDraftDirty || allowWithoutKey) {
        payload.base_url = baseUrl;
        payload.model = model;
      }
      const { data } = await apiJSON("/settings/api-key", { method: "PUT", body: payload });
      if (st.data) {
        st.data.api_key = data.api_key || st.data.api_key;
        if (data.generation) st.data.generation = data.generation;
      }
      st.keyDraft = "";
      st.keyEditing = false;
      st.genDraftDirty = false;
      st.keyMessage = key
        ? `配置已保存（${(data.api_key && data.api_key.masked) || "已脱敏"}，来源：${apiKeySourceLabel(data.api_key && data.api_key.source)}）。`
        : "生图接口地址与模型配置已保存，立即生效。";
      st.keyMessageKind = "ok";
      await loadSettingsData();
      await state.studio.canvas?.refreshSettings().catch(() => {});
      renderAll();
      showToast(key ? "火山方舟 API Key 已保存。" : "生图接口配置已保存。", "ok");
    } catch (err) {
      st.keyMessage = err.message;
      st.keyMessageKind = "warn";
    }
    st.keyBusy = false;
    renderSystem();
  }

  function apiKeySourceLabel(source) {
    if (source === "local_file") return "网页本地保存";
    if (source === "env") return "系统环境变量";
    return "未配置";
  }

  async function clearApiKey() {
    const st = state.settings;
    if (st.keyBusy) return;
    st.keyBusy = true;
    st.keyMessage = "";
    renderSystem();
    try {
      const { data } = await apiJSON("/settings/api-key", { method: "DELETE" });
      const info = data.api_key || { configured: false, masked: "", source: "none" };
      if (st.data) st.data.api_key = info;
      if (info.configured && info.source === "env") {
        st.keyMessage = `网页保存的 Key 已清空；当前回退使用系统环境变量提供的 Key（${info.masked || "已脱敏"}）。`;
      } else {
        st.keyMessage = "API Key 已清空；自动补图与工坊生成将不可用。";
      }
      st.keyMessageKind = "ok";
      st.keyDraft = "";
      st.keyEditing = false;
      await loadSettingsData();
      await state.studio.canvas?.refreshSettings().catch(() => {});
      renderGuide();
      renderAll();
      showToast("API Key 设置已更新。", "ok");
    } catch (err) {
      st.keyMessage = err.message;
      st.keyMessageKind = "warn";
    }
    st.keyBusy = false;
    renderSystem();
  }

  async function testApiKey() {
    const st = state.settings;
    if (st.keyBusy || st.genTestBusy) return;
    st.keyBusy = true;
    st.keyMessage = "正在测试连接…";
    st.keyMessageKind = "ok";
    renderSystem();
    try {
      const body = {};
      if (String(st.keyDraft || "").trim()) body.api_key = String(st.keyDraft).trim();
      const { data } = await apiJSON("/settings/api-key/test", { method: "POST", body });
      st.keyMessage = data.ok ? `连接测试通过${data.masked ? `（${data.masked}）` : ""}${data.message ? `：${data.message}` : ""}` : `连接测试未通过：${data.message || "请检查 API Key 和网络后重试"}`;
      st.keyMessageKind = data.ok ? "ok" : "warn";
    } catch (err) {
      st.keyMessage = `连接测试未通过：${err.message}`;
      st.keyMessageKind = "warn";
    }
    st.keyBusy = false;
    renderSystem();
  }

  function confirmSavedKeyOrigin(st, key, endpoint, action) {
    if (!endpoint || (key && !key.includes("****")) || !st.data?.api_key?.configured) return "";
    let target;
    try {
      target = new URL(endpoint).origin;
      if (target === new URL(st.data.generation?.base_url).origin) return "";
    } catch {
      // The server rejects invalid addresses. Never confirm an unparseable target.
      if (!target) return "";
    }
    return window.confirm(`接入点已更改。继续${action}将允许向 ${target} 发送已保存的 API Key。确认信任该地址吗？取消后可重新输入 Key。`) ? target : false;
  }

  async function testGenerationInterface() {
    const st = state.settings;
    if (st.genTestBusy || st.keyBusy) return;
    const draftKey = String(st.keyDraft || "").trim();
    const draftBaseUrl = String(st.genBaseUrlDraft || "").trim();
    const confirmed = confirmSavedKeyOrigin(st, draftKey, draftBaseUrl, "测试");
    if (confirmed === false) return;
    st.genTestBusy = true;
    st.genTestResult = { pending: true, ok: false, message: "正在发起 1 次 1024x1024 最小规格真实生图测试（按所选模型计费，Seedream 5.5 无参考图估算 ¥0.13），请稍候…" };
    renderSystem();
    try {
      const body = { provider: "volcengine_seedream" };
      if (confirmed) body.confirm_saved_key_origin = confirmed;
      const draftModel = String(st.genModelDraft || "").trim();
      if (draftKey) body.api_key = draftKey;
      if (draftBaseUrl) body.base_url = draftBaseUrl;
      if (draftModel) body.model = draftModel;
      const { data } = await apiJSON("/settings/generation/test", { method: "POST", body });
      const elapsed = typeof data.elapsed_ms === "number" ? `${data.elapsed_ms} ms` : "";
      if (data.ok) {
        st.genTestResult = {
          pending: false,
          ok: true,
          message: `接口测试通过${elapsed ? `（耗时 ${elapsed}）` : ""}${data.masked ? ` · ${data.masked}` : ""}${data.message ? `：${data.message}` : ""}`,
        };
      } else {
        const statusTag = data.status_code ? `HTTP ${data.status_code}` : (data.code || "失败");
        st.genTestResult = {
          pending: false,
          ok: false,
          message: `接口测试未通过（${statusTag}${elapsed ? ` · 耗时 ${elapsed}` : ""}）：${data.message || "请检查接口配置和网络后重试"}`,
        };
      }
    } catch (err) {
      st.genTestResult = {
        pending: false,
        ok: false,
        message: `接口测试未通过：${(err && err.message) || "请检查接口配置和网络后重试"}`,
      };
    }
    st.genTestBusy = false;
    renderSystem();
  }

  function renderSettings() {
    const container = $("view-settings");
    if (!container) return;
    const st = state.settings;
    const album = getAlbum(state.policy.albumId) || getSelectedAlbum();
    const detail = state.policy.detail;
    const usage = detail && detail.usage;
    const draft = state.policy.draft;
    const base = state.policy.base;
    const sharingDirty = sharingCardDirty(draft, base);
    const genDirty = Boolean(draft && base && generationDirty(draft, base));
    const needsConfirm = policyNeedsConfirm();
    const apiKeyConfigured = Boolean(st.data && st.data.api_key && st.data.api_key.configured);
    const usageCount = usage ? usage.generation_count : null;
    const shareWindow = usage && usage.share_windows && usage.share_windows.daily ? usage.share_windows.daily : null;
    const shareUsed = shareWindow ? shareWindow.used : null;
    const shareLimit = shareWindow && shareWindow.limit != null ? shareWindow.limit : (draft ? draft.sharing_daily_limit : null);
    const shareWindowMinutes = shareWindow && shareWindow.window_minutes != null ? shareWindow.window_minutes : (draft ? draft.sharing_daily_window_minutes : null);
    const activeSharePreset = draft
      ? Object.keys(SHARE_PRESETS).find((key) => {
          const p = SHARE_PRESETS[key];
          return Number(draft.sharing_daily_limit) === p.limit && Number(draft.sharing_daily_window_minutes) === p.window_minutes;
        }) || ""
      : "";
    const activeGenPreset = draft
      ? Object.keys(PRESETS).find((name) => {
          const p = PRESETS[name];
          return Number(draft.max_daily_count) === p.count && Number(draft.min_interval_minutes) === p.interval && Number(draft.max_daily_units) === p.units;
        }) || ""
      : "";

    container.innerHTML = `
      <div class="page-header">
        <div class="page-header-text">
          <h1>相册策略</h1>
          <p>管理当前相册的免费聊天分享与付费自动补图策略。</p>
        </div>
        <div class="page-actions">
          <button class="btn ghost" id="settingsRefreshBtn" type="button" ${st.loading || state.policy.saving || state.policy.loading ? "disabled" : ""}>刷新设置</button>
        </div>
      </div>

      ${
        state.albums.length === 0
          ? `<div class="card" style="margin-bottom:16px;"><div class="card-bd"><p class="muted">还没有角色相册，无法读写补图策略。请先在「角色管理」新建角色相册。</p></div></div>`
          : `
          <section class="card" style="margin-bottom:16px;">
            <div class="card-hd">
              <h2>相册概览与今日用量</h2>
            </div>
            <div class="card-bd">
              <div class="album-selector-bar">
                <label for="policyAlbumSelect">角色相册</label>
                <select id="policyAlbumSelect" ${state.policy.saving ? "disabled" : ""}>
                  ${state.albums.map((a) => `<option value="${escapeHtml(a.albumId)}" ${album && a.albumId === album.albumId ? "selected" : ""}>${escapeHtml(a.characterName)}</option>`).join("")}
                </select>
                <button class="btn ghost sm" id="policyReloadBtn" type="button" ${state.policy.loading || state.policy.saving ? "disabled" : ""}>${state.policy.loading ? "读取中…" : "重新读取"}</button>
              </div>
              ${state.policy.error ? `<div class="callout error" style="margin-top:10px;">${escapeHtml(state.policy.error)}</div>` : ""}
              ${state.policy.message ? `<div class="callout ${state.policy.messageKind === "warn" ? "warn" : "info"}" style="margin-top:10px;">${noticeHTML(state.policy.messageKind === "warn" ? "block" : "info", "策略提示", `<p>${escapeHtml(state.policy.message)}</p>`)}</div>` : ""}
              ${
                usage
                  ? `<div class="metric-grid" style="margin-top:12px;">
                      <div class="metric-box"><span class="label">今日补图次数<small class="metric-day-sub">${escapeHtml(usage.day || state.policy.day)}</small></span><span class="value">${escapeHtml(usageCount != null ? usageCount : "-")}</span></div>
                      <div class="metric-box"><span class="label">预估消耗积分</span><span class="value">${escapeHtml(usage.estimated_units != null ? usage.estimated_units : "-")}</span></div>
                    </div>`
                  : `<p class="hint" style="margin-top:10px;">还没有读取到今日用量，点一下「重新读取」试试。</p>`
              }
            </div>
          </section>

          ${draft && detail ? `
          <section class="card policy-card" id="sharingPolicyCard" style="margin-bottom:16px;">
            <div class="card-hd">
              <div class="sharing-frequency-head">
                <h2>聊天分享频率</h2>
                <span class="badge ok">免费</span>
              </div>
              <span class="muted sharing-frequency-usage" id="sharingWindowUsage">当前窗口已用 ${escapeHtml(shareUsed != null ? shareUsed : "-")} / ${escapeHtml(shareLimit != null ? shareLimit : "-")} 张${shareWindowMinutes != null ? `（每 ${escapeHtml(shareWindowMinutes)} 分钟）` : ""}</span>
            </div>
            <div class="card-bd">
              <div class="switch-row">
                <div>
                  <strong>允许在聊天中分享照片</strong>
                  <p class="hint">${draft.sharing_enabled ? "已获分享权限的聊天可发送已有照片，分享本身不收费。" : "分享已暂停（旧版相册导入后默认关闭）。开启并保存后，已获权限的聊天可发送已有照片。"}</p>
                </div>
                <label class="toggle-switch">
                  <input id="policySharingEnabled" aria-label="允许在聊天中分享照片" type="checkbox" ${draft.sharing_enabled ? "checked" : ""} ${state.policy.saving ? "disabled" : ""}>
                  <span class="toggle-slider"></span>
                </label>
              </div>
              <div class="sharing-frequency" id="sharingFrequencyPanel" style="margin-top:12px;">
                <p class="hint">只调整聊天中分享已有照片的频率，不消耗积分。</p>
                <div class="quick-chips" role="group" aria-label="聊天分享频率预设" style="margin-top:8px;">
                  ${Object.entries(SHARE_PRESETS).map(([key, p]) => `<button class="quick-chip ${activeSharePreset === key ? "active" : ""}" data-sharing-preset="${key}" type="button">${escapeHtml(p.label)} ${p.limit} 张/${p.window_minutes} 分钟</button>`).join("")}
                  <span class="badge ${activeSharePreset ? "hidden" : ""}" id="sharingCustomBadge">自定义</span>
                </div>
                <div class="two-col-grid" style="margin-top:10px;">
                  <div class="field">
                    <label for="policySharingDailyLimit">窗口上限（张，1–${SHARE_LIMITS.maxLimit}）</label>
                    <input id="policySharingDailyLimit" type="number" min="1" max="${SHARE_LIMITS.maxLimit}" step="1" value="${escapeHtml(draft.sharing_daily_limit)}" ${state.policy.saving ? "disabled" : ""}>
                  </div>
                  <div class="field">
                    <label for="policySharingWindowMinutes">窗口时长（分钟，1–${SHARE_LIMITS.maxWindowMinutes}）</label>
                    <input id="policySharingWindowMinutes" type="number" min="1" max="${SHARE_LIMITS.maxWindowMinutes}" step="1" value="${escapeHtml(draft.sharing_daily_window_minutes)}" ${state.policy.saving ? "disabled" : ""}>
                  </div>
                </div>
              </div>
              <div class="dirty-bar" id="sharingDirtyBar" style="margin-top:12px;">
                <span class="hint">${sharingDirty ? "免费分享有未保存修改。" : "当前草稿与已保存分享设置一致。"}</span>
                <div class="page-actions" style="gap:8px;">
                  <button class="btn ghost sm" id="sharingResetBtn" type="button" ${sharingDirty && !state.policy.saving ? "" : "disabled"}>还原修改</button>
                  <button type="button" class="btn solid sm" id="sharingSaveBtn" ${sharingDirty && state.policy.etag && !state.policy.loading && !state.policy.saving ? "" : "disabled"}>${state.policy.saving ? "正在保存…" : "保存分享设置"}</button>
                </div>
              </div>
            </div>
          </section>

          <section class="card policy-card" id="generationPolicyCard" style="margin-bottom:16px;">
            <div class="card-hd">
              <div class="sharing-frequency-head">
                <h2>自动补图（付费）</h2>
                <span class="badge">付费</span>
              </div>
              <span class="hint">调用生图引擎按日限额计费</span>
            </div>
            <div class="card-bd">
              ${!apiKeyConfigured ? `<div class="callout info" style="margin-bottom:12px;">${noticeHTML("info", "未配置生图 API Key", "<p>暂无法开启付费自动补图，免费聊天分享不受影响。</p>")}</div>` : ""}
              <div class="switch-row">
                <div>
                  <strong>允许自动补图</strong>
                  <p class="hint" id="policyPricingDisclaimer">按日计费和积分预估（1 元 = 10000 积分）；费用按火山方舟 Seedream 5.5 公开刊例价结合参考图张数与输出分辨率估算，实际扣费以火山引擎费用中心账单（含套餐包/代金券/折扣）为准；自定义模型实际费用以服务商账单为准。开启或提高额度前会再次确认费用。</p>
                </div>
                <label class="toggle-switch">
                  <input id="policyAgentEnabled" type="checkbox" ${draft.agent_enabled ? "checked" : ""} ${state.policy.saving ? "disabled" : ""}>
                  <span class="toggle-slider"></span>
                </label>
              </div>
              ${!draft.agent_enabled ? `<p class="gen-dimmed-hint" id="genDimmedHint">开启自动补图后以下限额生效</p>` : ""}
              <div class="settings-fields ${draft.agent_enabled ? "" : "is-dimmed"}" style="margin-top:12px;">
                <div class="field">
                  <label>常用档位 <span class="badge ${activeGenPreset ? "hidden" : ""}" id="genCustomBadge">自定义</span></label>
                  <div class="quick-chips" style="margin-top:6px;">
                    ${Object.entries(PRESETS).map(([name, p]) => `<button class="quick-chip ${activeGenPreset === name ? "active" : ""}" data-policy-preset="${name}" type="button">${name === "conservative" ? "保守" : name === "standard" ? "标准" : "高频"}（${p.count} 张/日 · 间隔 ${p.interval} 分钟 · ${p.units} 积分/日）</button>`).join("")}
                  </div>
                </div>
                <div class="two-col-grid">
                  <div class="field">
                    <label for="policyMaxDailyCount">每日最多补图张数</label>
                    <input id="policyMaxDailyCount" type="number" min="0" value="${escapeHtml(draft.max_daily_count)}" ${state.policy.saving ? "disabled" : ""}>
                  </div>
                  <div class="field">
                    <label for="policyMinInterval">最小间隔（分钟）</label>
                    <input id="policyMinInterval" type="number" min="0" value="${escapeHtml(draft.min_interval_minutes)}" ${state.policy.saving ? "disabled" : ""}>
                  </div>
                  <div class="field">
                    <label for="policyMaxDailyUnits">每日积分上限</label>
                    <input id="policyMaxDailyUnits" type="number" min="0" value="${escapeHtml(draft.max_daily_units)}" ${state.policy.saving ? "disabled" : ""}>
                  </div>
                </div>
              </div>
              <div class="dirty-bar" id="generationDirtyBar" style="margin-top:12px;">
                <span class="hint">${genDirty ? "自动补图策略有未保存修改。" : "当前草稿与已保存补图策略一致。"}${needsConfirm && genDirty ? " 保存前将弹出费用二次确认。" : ""}</span>
                <div class="page-actions" style="gap:8px;">
                  <button class="btn ghost sm" id="policyResetBtn" type="button" ${genDirty && !state.policy.saving ? "" : "disabled"}>还原修改</button>
                  <button class="btn solid" id="policySaveBtn" type="button" ${genDirty && state.policy.etag && !state.policy.loading && !state.policy.saving ? "" : "disabled"}>${state.policy.saving ? "正在保存…" : "保存补图策略"}</button>
                </div>
              </div>
            </div>
          </section>` : state.policy.loading
            ? `<section class="card" style="margin-bottom:16px;"><div class="card-bd">${renderLoadingInline("正在读取最新策略…")}</div></section>`
            : state.policy.error
              ? `<section class="card" id="policyErrorCard" style="margin-bottom:16px;"><div class="card-bd"><div class="callout error" style="margin-bottom:10px;">策略读取失败：${escapeHtml(state.policy.error)}</div><button class="btn ghost sm" id="policyRetryLoadBtn" type="button">重新读取</button></div></section>`
              : `<section class="card" style="margin-bottom:16px;"><div class="card-bd" style="display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap;"><span class="muted">尚未读取到相册策略。</span><button class="btn ghost sm" id="policyRetryLoadBtn" type="button">重新读取</button></div></section>`}`
      }
    `;

    if ($("settingsRefreshBtn")) {
      $("settingsRefreshBtn").onclick = async () => {
        await loadSettingsData();
        if (album && album.albumId === state.policy.albumId && !state.policy.saving && !state.policy.loading) await loadPolicy(album.albumId);
        renderGuide();
        renderSettings();
      };
    }
    if ($("policyAlbumSelect")) {
      $("policyAlbumSelect").onchange = (e) => {
        state.policy.albumId = e.target.value;
        state.selectedAlbumId = e.target.value;
        state.policy.detail = null;
        state.policy.etag = "";
        state.policy.draft = null;
        state.policy.base = null;
        state.policy.message = "";
        state.policy.error = "";
        state.policy.confirm = null;
        loadPolicy(e.target.value);
      };
    }
    if ($("policyReloadBtn")) {
      $("policyReloadBtn").onclick = () => {
        if (album && !state.policy.saving && !state.policy.loading) return loadPolicy(album.albumId);
      };
    }
    if ($("policyRetryLoadBtn")) {
      $("policyRetryLoadBtn").onclick = () => {
        if (album && !state.policy.saving && !state.policy.loading) return loadPolicy(album.albumId);
      };
    }
    if ($("policySharingEnabled")) {
      $("policySharingEnabled").onchange = (e) => {
        draft.sharing_enabled = e.target.checked;
        renderSettings();
      };
    }
    if ($("policyAgentEnabled")) {
      $("policyAgentEnabled").onchange = (e) => {
        if (!draft) return;
        draft.agent_enabled = e.target.checked;
        renderSettings();
      };
    }
    container.querySelectorAll("[data-policy-preset]").forEach((btn) => {
      btn.onclick = () => {
        if (!draft) return;
        const name = btn.dataset.policyPreset;
        const p = PRESETS[name];
        if (!p) return;
        draft.preset = name;
        draft.max_daily_count = p.count;
        draft.min_interval_minutes = p.interval;
        draft.max_daily_units = p.units;
        renderSettings();
      };
    });
    container.querySelectorAll("[data-sharing-preset]").forEach((btn) => {
      btn.onclick = () => {
        if (!draft || state.policy.saving) return;
        const p = SHARE_PRESETS[btn.dataset.sharingPreset];
        if (!p) return;
        draft.sharing_daily_limit = p.limit;
        draft.sharing_daily_window_minutes = p.window_minutes;
        state.policy.message = "";
        state.policy.error = "";
        renderSettings();
      };
    });
    const refreshPolicyDirtyUi = () => {
      const sDirty = sharingCardDirty();
      const gDirty = Boolean(draft && state.policy.base && generationDirty(draft, state.policy.base));
      const shareSaveBtn = $("sharingSaveBtn");
      if (shareSaveBtn) shareSaveBtn.disabled = !(sDirty && state.policy.etag && !state.policy.loading && !state.policy.saving);
      const shareResetBtn = $("sharingResetBtn");
      if (shareResetBtn) shareResetBtn.disabled = !(sDirty && !state.policy.saving);
      const saveBtn = $("policySaveBtn");
      if (saveBtn) saveBtn.disabled = !(gDirty && state.policy.etag && !state.policy.loading && !state.policy.saving);
      const resetBtn = $("policyResetBtn");
      if (resetBtn) resetBtn.disabled = !(gDirty && !state.policy.saving);
      const shareHint = document.querySelector("#sharingDirtyBar .hint");
      if (shareHint) {
        shareHint.textContent = sDirty ? "免费分享有未保存修改。" : "当前草稿与已保存分享设置一致。";
      }
      const genHint = document.querySelector("#generationDirtyBar .hint");
      if (genHint) {
        genHint.textContent = (gDirty ? "自动补图策略有未保存修改。" : "当前草稿与已保存补图策略一致。") +
          (policyNeedsConfirm() && gDirty ? " 保存前将弹出费用二次确认。" : "");
      }
      const sPreset = draft
        ? Object.keys(SHARE_PRESETS).find((key) => {
            const p = SHARE_PRESETS[key];
            return Number(draft.sharing_daily_limit) === p.limit && Number(draft.sharing_daily_window_minutes) === p.window_minutes;
          }) || ""
        : "";
      container.querySelectorAll("[data-sharing-preset]").forEach((btn) => {
        btn.classList?.toggle?.("active", btn.dataset?.sharingPreset === sPreset);
      });
      if ($("sharingCustomBadge")) $("sharingCustomBadge").classList?.toggle?.("hidden", Boolean(sPreset));
      const gPreset = draft
        ? Object.keys(PRESETS).find((name) => {
            const p = PRESETS[name];
            return Number(draft.max_daily_count) === p.count && Number(draft.min_interval_minutes) === p.interval && Number(draft.max_daily_units) === p.units;
          }) || ""
        : "";
      if (draft && !gPreset) draft.preset = "custom";
      else if (draft && gPreset) draft.preset = gPreset;
      container.querySelectorAll("[data-policy-preset]").forEach((btn) => {
        btn.classList?.toggle?.("active", btn.dataset?.policyPreset === gPreset);
      });
      if ($("genCustomBadge")) $("genCustomBadge").classList?.toggle?.("hidden", Boolean(gPreset));
    };
    const bindNumber = (id, field) => {
      const el = $(id);
      if (!el) return;
      el.onwheel = (e) => {
        if (e && typeof e.preventDefault === "function") e.preventDefault();
        el.blur();
      };
      el.oninput = () => {
        if (!draft) return;
        const v = Number(el.value);
        draft[field] = field.startsWith("sharing_") ? (el.value === "" ? "" : v) :
          (Number.isFinite(v) && v >= 0 ? Math.floor(v) : 0);
        refreshPolicyDirtyUi();
      };
    };
    bindNumber("policySharingDailyLimit", "sharing_daily_limit");
    bindNumber("policySharingWindowMinutes", "sharing_daily_window_minutes");
    bindNumber("policyMaxDailyCount", "max_daily_count");
    bindNumber("policyMinInterval", "min_interval_minutes");
    bindNumber("policyMaxDailyUnits", "max_daily_units");
    if ($("sharingResetBtn")) {
      $("sharingResetBtn").onclick = () => {
        if (!state.policy.draft || !state.policy.base) return;
        state.policy.draft.sharing_enabled = state.policy.base.sharing_enabled;
        state.policy.draft.sharing_daily_limit = state.policy.base.sharing_daily_limit;
        state.policy.draft.sharing_daily_window_minutes = state.policy.base.sharing_daily_window_minutes;
        state.policy.message = "";
        state.policy.error = "";
        renderSettings();
      };
    }
    if ($("policyResetBtn")) {
      $("policyResetBtn").onclick = () => {
        if (!state.policy.draft || !state.policy.base) return;
        state.policy.draft.agent_enabled = state.policy.base.agent_enabled;
        state.policy.draft.preset = state.policy.base.preset;
        state.policy.draft.max_daily_count = state.policy.base.max_daily_count;
        state.policy.draft.min_interval_minutes = state.policy.base.min_interval_minutes;
        state.policy.draft.max_daily_units = state.policy.base.max_daily_units;
        state.policy.message = "";
        state.policy.error = "";
        renderSettings();
      };
    }
    if ($("sharingSaveBtn")) {
      $("sharingSaveBtn").onclick = () => {
        if (!draft || state.policy.saving) return;
        // 免费分享卡片永不弹出付费确认，也永不提交自动补图草稿
        savePolicy(false, "sharing");
      };
    }
    if ($("policySaveBtn")) {
      $("policySaveBtn").onclick = () => {
        if (!draft || state.policy.saving) return;
        if (policyNeedsConfirm()) {
          state.policy.confirm = { snapshot: Object.assign({}, draft) };
          const items = [];
          if (draft.agent_enabled && !(state.policy.base && state.policy.base.agent_enabled)) items.push("将开启自动补图（按所选档位产生实际费用）。");
          if (state.policy.base && Number(draft.max_daily_count) > Number(state.policy.base.max_daily_count)) items.push(`每日补图张数将从 ${state.policy.base.max_daily_count} 提高到 ${draft.max_daily_count}。`);
          if (state.policy.base && Number(draft.max_daily_units) > Number(state.policy.base.max_daily_units)) items.push(`每日积分上限将从 ${state.policy.base.max_daily_units} 提高到 ${draft.max_daily_units}。`);
          if (state.policy.base && Number(draft.min_interval_minutes) > 0 && Number(state.policy.base.min_interval_minutes) > 0 && Number(draft.min_interval_minutes) < Number(state.policy.base.min_interval_minutes)) items.push(`最小间隔将从 ${state.policy.base.min_interval_minutes} 分钟缩短为 ${draft.min_interval_minutes} 分钟。`);
          $("confirmSettingsBody").textContent = "你正在修改自动补图策略，以下变更会带来实际费用或提高调用频率，请确认：";
          $("confirmSettingsList").innerHTML = noticeHTML("info", "确认后将消耗生图额度", `<p>${items.map((t) => `• ${escapeHtml(t)}`).join("<br>")}</p>`);
          openModal("confirmSettingsModal");
          return;
        }
        savePolicy(false, "generation");
      };
    }
  }

  // =========================================================================
  // 视图 5：系统设置（通用与时区、生图服务、工坊高清参考包、外观与诊断）
  // =========================================================================

  function systemDraftDirty() {
    const { keyDraft, genDraftDirty } = state.settings;
    const sys = state.system;
    const pref = readTzPreference();
    return Boolean(keyDraft || genDraftDirty || (sys.loaded &&
      (sys.tzMode !== pref.mode || (sys.tzMode === "manual" && sys.tzManual !== pref.timezone))));
  }

  function ensureSystemLoaded() {
    const sys = state.system;
    if (!sys.loaded) {
      const pref = readTzPreference();
      sys.tzMode = pref.mode;
      sys.tzManual = pref.timezone || "";
      sys.loaded = true;
      if (pref.error && !sys.tzMessage) {
        sys.tzMessage = pref.error;
        sys.tzMessageKind = "warn";
      }
    }
    if (!state.settings.data && !state.settings.loading) {
      loadSettingsData().then(() => {
        renderGuide();
        if (state.activeNav === "system") renderSystem();
      });
    }
    loadRefPackStatus();
  }

  function refPackActiveStatus(status) {
    return status === "downloading" || status === "extracting";
  }

  function stopRefPackPolling() {
    const sys = state.system;
    sys.refpackPollGen += 1;
    if (sys.refpackPollTimer) {
      window.clearTimeout(sys.refpackPollTimer);
      sys.refpackPollTimer = 0;
    }
    if (sys.refpackAbort) {
      abortController(sys.refpackAbort);
      sys.refpackAbort = null;
    }
  }

  function startRefPackPolling() {
    stopRefPackPolling();
    const sys = state.system;
    if (state.activeNav !== "system" || sys.refpackWriteInFlight) return;
    const gen = sys.refpackPollGen;
    sys.refpackPollTimer = window.setTimeout(() => {
      if (gen !== sys.refpackPollGen) return;
      sys.refpackPollTimer = 0;
      pollRefPackStatus();
    }, 700);
  }

  async function fetchRefPackStatus() {
    const sys = state.system;
    const controller = createAbortController();
    sys.refpackAbort = controller;
    let timer;
    let timedOut = false;
    const timeout = new Promise((_, reject) => {
      timer = window.setTimeout(() => {
        timedOut = true;
        reject(new Error("读取参考包状态超时"));
        abortController(controller);
      }, 15000);
    });
    try {
      const request = studioFetch("/api/studio/refpack/status", {
        cache: "no-store", signal: controller?.signal,
      }).then(async (resp) => {
        const data = await readResponseJSON(resp);
        if (!resp.ok || data.ok === false || !data.status) {
          throw new Error((typeof data.error === "string" && data.error) || data.detail || data.message || `读取参考包状态失败（HTTP ${resp.status}）`);
        }
        return data;
      });
      return await Promise.race([request, timeout]);
    } catch (err) {
      if (!timedOut && isAbortError(err, controller ? controller.signal : null)) throw err;
      throw err;
    } finally {
      window.clearTimeout(timer);
      if (sys.refpackAbort === controller) sys.refpackAbort = null;
    }
  }

  async function syncStudioRefPack(data) {
    if (!data || typeof data !== "object") return;
    try {
      await state.studio.canvas?.refreshRefPack?.(data);
    } catch (_) {
      // 画布参考包刷新失败不影响管理端状态展示
    }
    if (state.studio.canvas || state.activeNav === "studio") renderStudio();
  }

  async function loadRefPackStatus(options = {}) {
    const sys = state.system;
    // 写操作 POST 在途时，读取不得取消写入结果、推进序号或清除忙态。
    if (sys.refpackWriteInFlight) return sys.refpack;
    const force = Boolean(options && options.force);
    // 导航与轮询共用在途读取。强制刷新可替代旧读，只有最新读取负责后续调度。
    if (!force && sys.refpackStatusPromise) return sys.refpackStatusPromise;
    stopRefPackPolling();
    const writeEpoch = sys.refpackWriteEpoch;
    const seq = ++sys.refpackSeq;
    sys.statusLoading = true;
    const p = (async () => {
      try {
        const wasBusy = Boolean(sys.refpackBusy) || refPackActiveStatus(sys.refpack?.status);
        const prevReady = Boolean(sys.refpack && sys.refpack.references_ready === true);
        const data = await fetchRefPackStatus();
        if (writeEpoch !== sys.refpackWriteEpoch || seq !== sys.refpackSeq) return;
        sys.refpack = data;
        sys.refpackError = "";
        if (refPackActiveStatus(data.status)) {
          if (prevReady !== (data.references_ready === true)) await syncStudioRefPack(data);
        } else {
          stopRefPackPolling();
          const changed = prevReady !== (data.references_ready === true);
          await onRefPackSettled(data, { fromOperation: wasBusy, seq, syncCanvas: wasBusy || force || changed });
        }
      } catch (err) {
        if (writeEpoch !== sys.refpackWriteEpoch || seq !== sys.refpackSeq) return;
        if (isAbortError(err)) return;
        sys.refpackError = err.message;
        if (state.studio.canvas || state.activeNav === "studio") renderStudio();
      } finally {
        if (sys.refpackStatusPromise === p) {
          sys.refpackStatusPromise = null;
          sys.statusLoading = false;
        }
        if (writeEpoch === sys.refpackWriteEpoch && seq === sys.refpackSeq && state.activeNav === "system") {
          // 以完成时所在页面为准，允许离开后快速重入，离页则不续排。
          if (!sys.refpackError && refPackActiveStatus(sys.refpack?.status)) startRefPackPolling();
          if (force || (!systemDraftDirty() && !isUserEditingControl())) renderSystem();
        }
      }
    })();
    sys.refpackStatusPromise = p;
    return p;
  }

  // 参考包状态更新后的统一收尾：操作完成提示与普通重检分开；包状态同步优先于 Key/设置刷新，不重挂载画布。
  async function onRefPackSettled(data, options = {}) {
    const sys = state.system;
    if (options.writeEpoch !== undefined && options.writeEpoch !== sys.refpackWriteEpoch) return;
    if (options.seq !== undefined && options.seq !== sys.refpackSeq) return;
    sys.refpack = data;
    sys.refpackError = "";
    const fromOperation = options.fromOperation !== undefined ? Boolean(options.fromOperation) : Boolean(sys.refpackBusy);
    const wasBusy = sys.refpackBusy;
    if (fromOperation) {
      sys.refpackBusy = "";
      if (data.status === "ready") {
        const ready = data.references_ready === true;
        if (!wasBusy || sys.refpackMessageKind !== "import") {
          sys.refpackMessage = ready
            ? "参考包校验完成：54 / 54 张原图已就绪。"
            : "参考包不完整：完整性校验未通过，请重新下载或导入完整的资源包。";
          sys.refpackMessageKind = ready ? "ok" : "warn";
        }
      } else if (data.status === "error") {
        sys.refpackMessage = `参考包处理失败：${data.error || "请稍后重试"}。`;
        sys.refpackMessageKind = "warn";
      }
    }
    // 先把已核实的包状态同步到工坊与当前视图，不让 Key/设置刷新失败阻断包状态同步。
    if (options.syncCanvas !== false) await syncStudioRefPack(data);
    else if (state.studio.canvas || state.activeNav === "studio") renderStudio();
    if (state.activeNav === "system") renderSystem();
    const settingsPromise = loadSettingsData().catch(() => {});
    renderGuide();
    await settingsPromise;
    if (options.writeEpoch !== undefined && options.writeEpoch !== sys.refpackWriteEpoch) return;
    if (options.seq !== undefined && options.seq !== sys.refpackSeq) return;
    try {
      await state.studio.canvas?.refreshSettings?.();
    } catch (_) {
      // 设置/Key 刷新失败不阻断已取得的包状态同步
    }
    if (state.activeNav === "system") renderSystem();
  }

  function pollRefPackStatus() {
    if (state.activeNav === "system") return loadRefPackStatus();
  }

  function beginRefPackWrite() {
    const sys = state.system;
    stopRefPackPolling();
    // 写前已发出的 GET 不能供写后重入复用，其返回值由 writeEpoch 拦截。
    sys.refpackStatusPromise = null;
    sys.statusLoading = false;
    sys.refpackWriteInFlight = true;
    return ++sys.refpackWriteEpoch;
  }

  async function startRefPackDownload() {
    const sys = state.system;
    if (sys.refpackWriteInFlight || sys.refpackBusy || refPackActiveStatus(sys.refpack && sys.refpack.status)) return;
    const writeEpoch = beginRefPackWrite();
    const seq = ++sys.refpackSeq;
    sys.refpackBusy = "download";
    sys.refpackMessage = "";
    sys.refpackError = "";
    if (state.activeNav === "system") renderSystem();
    try {
      const resp = await studioFetch("/api/studio/refpack/download", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: "{}",
      });
      const data = await readResponseJSON(resp);
      if (!resp.ok || data.ok === false) {
        throw new Error((typeof data.error === "string" && data.error) || data.detail || data.message || `启动下载失败（HTTP ${resp.status}）`);
      }
      if (writeEpoch !== sys.refpackWriteEpoch) return;
      sys.refpackWriteInFlight = false;
      sys.refpack = data;
      sys.refpackError = "";
      if (refPackActiveStatus(data.status)) {
        if (state.activeNav === "system") startRefPackPolling();
        else stopRefPackPolling();
        if (state.activeNav === "system") renderSystem();
      } else {
        await onRefPackSettled(data, { fromOperation: true, seq, writeEpoch });
      }
    } catch (err) {
      if (writeEpoch !== sys.refpackWriteEpoch) return;
      sys.refpackWriteInFlight = false;
      sys.refpackBusy = "";
      sys.refpackMessage = `启动下载失败：${err.message}`;
      sys.refpackMessageKind = "warn";
      if (state.activeNav === "system") renderSystem();
    } finally {
      if (writeEpoch === sys.refpackWriteEpoch) sys.refpackWriteInFlight = false;
    }
  }

  async function importRefPackFile(file) {
    const sys = state.system;
    if (!file || sys.refpackWriteInFlight || sys.refpackBusy || refPackActiveStatus(sys.refpack && sys.refpack.status)) return;
    if (!/\.zip$/i.test(file.name || "")) {
      sys.refpackMessage = "请选择 .zip 格式的参考包文件。";
      sys.refpackMessageKind = "warn";
      renderSystem();
      return;
    }
    const writeEpoch = beginRefPackWrite();
    const seq = ++sys.refpackSeq;
    sys.refpackBusy = "import";
    sys.refpackMessage = "正在上传、校验并解压本地资源包…";
    sys.refpackMessageKind = "ok";
    sys.refpackError = "";
    renderSystem();
    try {
      const form = new FormData();
      form.append("file", file, file.name || "references.zip");
      const resp = await studioFetch("/api/studio/refpack/import", { method: "POST", body: form });
      const data = await readResponseJSON(resp);
      if (!resp.ok || data.ok === false) {
        throw new Error((typeof data.error === "string" && data.error) || data.detail || data.message || `导入失败（HTTP ${resp.status}）`);
      }
      if (writeEpoch !== sys.refpackWriteEpoch) return;
      sys.refpackWriteInFlight = false;
      sys.refpack = data;
      sys.refpackError = "";
      const ready = data.references_ready === true;
      const outfits = Number(data.outfits_imported);
      const scenes = Number(data.scenes_imported);
      const counts = Number.isFinite(outfits) || Number.isFinite(scenes)
        ? `本次解压：穿搭 ${Number.isFinite(outfits) ? outfits : 0} 套、空镜 ${Number.isFinite(scenes) ? scenes : 0} 张。`
        : "";
      sys.refpackBusy = "";
      sys.refpackMessage = ready
        ? `本地资源包导入完成，54 张原图校验通过。${counts}`
        : `本地资源包已解压，但 54 张原图校验未通过，请检查资源包是否完整。${counts}`;
      sys.refpackMessageKind = ready ? "ok" : "warn";
      await syncStudioRefPack(data);
      if (state.activeNav === "system") renderSystem();
      const settingsPromise = loadSettingsData().catch(() => {});
      renderGuide();
      await settingsPromise;
      if (writeEpoch !== sys.refpackWriteEpoch || seq !== sys.refpackSeq) return;
      try {
        await state.studio.canvas?.refreshSettings?.();
      } catch (_) {
        // 设置/Key 刷新失败不影响导入结果
      }
    } catch (err) {
      if (writeEpoch !== sys.refpackWriteEpoch) return;
      sys.refpackWriteInFlight = false;
      sys.refpackBusy = "";
      sys.refpackMessage = `导入失败：${err.message}`;
      sys.refpackMessageKind = "warn";
      try {
        const latest = await fetchRefPackStatus();
        if (writeEpoch === sys.refpackWriteEpoch && seq === sys.refpackSeq) sys.refpack = latest;
      } catch (_) {
        // keep last known status
      }
    } finally {
      if (writeEpoch === sys.refpackWriteEpoch) {
        sys.refpackWriteInFlight = false;
        if (sys.refpackBusy === "import") sys.refpackBusy = "";
      }
    }
    if (writeEpoch === sys.refpackWriteEpoch && state.activeNav === "system") renderSystem();
  }

  function legacyUpgradeStatusLabel(status) {
    if (status === "partial") return "部分完成";
    if (status === "blocked") return "需要处理";
    if (status === "failed") return "暂时失败";
    if (status === "running") return "检查中";
    if (status === "completed") return "已完成";
    if (status === "none") return "无旧版数据";
    return "待检查";
  }

  function legacyUpgradeReasonLabel(code) {
    const map = {
      sharing_enabled: "目标相册已开启聊天分享，未自动写入或关闭权限。",
      generation_enabled: "目标相册已开启自动补图，未自动写入或关闭权限。",
      active_grant_exists: "目标相册存在活动中的聊天授权，未自动写入或更改授权。",
      ambiguous_target: "检测到多个同名或未映射的目标角色，未自动合并。",
      existing_album_conflict: "目标角色已存在非本次升级创建的相册，已跳过。",
      content_conflict: "旧版源文件与已记录摘要不一致，未覆盖现有照片。",
      version_revoked_or_missing: "部分已导入版本已被移除或撤销，未自动恢复。",
      target_missing: "原有升级映射的目标角色或相册不存在，未自动重建。",
      target_mismatch: "原有升级映射与当前角色或空间信息不一致，已跳过。",
      state_corrupt: "升级状态记录损坏，已停止自动写入。",
      manifest_unreadable: "旧版相册清单无法读取，已跳过。",
      manifest_invalid: "旧版相册清单格式无效，已跳过。",
      plan_incomplete: "旧版相册存在待处理或被拒绝的条目，已跳过。",
      core_unavailable: "启动检查时相册服务尚未就绪，可稍后重启服务重试。",
      manager_not_configured: "缺少本机管理身份配置，无法执行自动升级。",
      manager_unauthorized: "本机管理身份未获授权，请检查安装配置。",
      manager_space_mismatch: "管理身份与当前空间不一致，已停止自动升级。",
      upgrade_busy: "已有其他升级任务正在运行，未并发执行。",
      cancelled: "服务停止前未完成检查，下次启动将继续。",
      media_mismatch: "已保存照片摘要与旧版原图不一致，未覆盖。",
      media_unavailable: "读取已保存照片校验时失败，可稍后重启服务重试。",
      original_unreadable: "无法读取旧版原图文件，已跳过。",
      verification_failed: "升级结果核验未通过，未标记完成。",
      import_failed: "部分照片写入失败，下次启动将按原记录续传。",
      target_blocked: "目标相册当前状态不允许自动写入，已保留原数据与权限。",
      lock_failed: "无法取得升级锁，请稍后重试。",
    };
    return map[code] || "存在未完成或受阻项，已保留原有数据与权限。";
  }

  function renderLegacyUpgradeSystemCard() {
    const st = state.legacy.status;
    if (!st || !["partial", "blocked", "failed"].includes(st.status)) return "";
    const statusText = legacyUpgradeStatusLabel(st.status);
    const badgeCls = st.status === "failed" ? "badge-paused" : "badge-pending";
    const roles = Array.isArray(st.roles) ? st.roles : [];
    const roleRows = roles.map((role) => {
      const name = escapeHtml(role.display_name || "未命名角色");
      const reason = role.reason_code ? legacyUpgradeReasonLabel(role.reason_code) : "已完成核验";
      const counts = `扫描 ${Number(role.scanned) || 0} · 已核验 ${Number(role.previously_verified) || 0} · 新增 ${Number(role.added) || 0} · 待处理 ${Number(role.pending) || 0}`;
      const retryTag = role.reason_code ? (role.retryable ? " · 可重试" : " · 需处理") : "";
      return `
        <div class="sys-row">
          <div class="sys-row-main">
            <span class="sys-row-title">${name}</span>
            <span class="sys-row-desc">${escapeHtml(counts)}${escapeHtml(retryTag)}</span>
            ${role.reason_code ? `<span class="hint">${escapeHtml(reason)}</span>` : ""}
          </div>
        </div>`;
    }).join("");
    return `
      <section class="card sys-card" id="sysCardLegacyUpgrade">
        <div class="card-hd">
          <h2>旧版相册升级</h2>
          <span class="badge ${badgeCls}" id="legacyUpgradeStatusBadge">${escapeHtml(statusText)}</span>
        </div>
        <div class="card-bd">
          <div class="callout warn" id="legacyUpgradeReasonText">${noticeHTML("block", "升级未完成", `<p>${escapeHtml(legacyUpgradeReasonLabel(st.reason_code))}</p>`)}</div>
          ${roleRows ? `<div style="margin-top:10px;">${roleRows}</div>` : ""}
          <p class="hint" style="margin-top:10px;">系统不会自动覆盖照片、恢复已移除项或关闭已有聊天权限。如需查看状态，可点击右上角「刷新状态」。</p>
        </div>
      </section>
    `;
  }

  function renderSystem() {
    const container = $("view-system");
    if (!container) return;
    const st = state.settings;
    const sdata = st.data;
    const sys = state.system;
    const keyInfo = (sdata && sdata.api_key) || { configured: false, masked: "", source: "none" };
    const dirs = (sdata && sdata.directories) || {};
    const settingsRef = (sdata && sdata.reference_pack) || { ready: false, path: "", missing_dirs: [] };
    const rp = sys.refpack;
    const rpBusy = Boolean(sys.refpackBusy) || Boolean(rp && refPackActiveStatus(rp.status));
    const rpImporting = sys.refpackBusy === "import";
    const rpUnverified = Boolean(sys.refpackError);
    const rpReady = !rpUnverified && Boolean(rp && rp.references_ready === true);
    const rpStatus = rp ? rp.status : "";
    const detected = detectBrowserTimezone();
    const pref = readTzPreference();
    const selectedTz = sys.tzMode === "manual" ? (sys.tzManual || "") : (detected || "");
    const tzOptions = timezoneOptions([detected, sys.tzManual, pref.timezone]);
    const theme = document.documentElement.dataset.theme === "dark" ? "dark" : "light";

    const rpBadgeText = rpUnverified
      ? "状态未核实"
      : rpReady
        ? "已完整就绪 · 54 / 54"
        : rpBusy
          ? (rpStatus === "extracting" ? "正在校验并解压" : "正在下载")
          : rpStatus === "ready"
            ? "校验未通过"
            : "未安装";
    const rpBadgeCls = rpUnverified ? "badge-pending" : rpReady ? "badge-active" : rpBusy ? "badge-pending" : rpStatus === "ready" ? "badge-paused" : "badge-readonly";
    const rpProgress = rpBusy
      ? Math.max(0, Math.min(100, Number(rp && rp.progress) || 0))
      : 0;
    const rpDownloaded = Number(rp && rp.downloaded_bytes) || 0;
    const rpTotal = Number(rp && rp.total_bytes) || 0;
    let rpStateHTML = "";
    if (rpBusy && !rpUnverified) {
      const label = rpStatus === "extracting"
        ? "正在校验并解压…"
        : `正在下载… ${formatBytes(rpDownloaded)}${rpTotal > 0 ? ` / ${formatBytes(rpTotal)}` : ""} · ${rpProgress}%`;
      rpStateHTML = `
        <div class="sys-progress" id="refPackProgress" role="status">
          <div class="sys-progress-track"><div class="sys-progress-fill" id="refPackProgressFill" style="width:${rpProgress}%"></div></div>
          <span class="hint" id="refPackProgressLabel">${escapeHtml(label)}</span>
        </div>`;
    } else if (rpUnverified) {
      rpStateHTML = `<div class="callout error" id="refPackErrorText">状态未核实：无法读取参考包状态（${escapeHtml(sys.refpackError)}）。当前不会沿用旧的就绪状态，请点击「刷新状态」重试。</div>`;
    } else if (rpReady) {
      rpStateHTML = `<p class="sys-lead" id="refPackReadyText">参考图已校验完成，可直接使用。</p>`;
    } else if (rpStatus === "ready") {
      rpStateHTML = `<div class="callout warn" id="refPackIncompleteText">${noticeHTML("block", "参考包校验未通过", "<p>安装目录中存在缺失或内容不一致的原图（仅数量或状态不能视为可用）。请重新下载并校验，或导入完整的本地资源包。</p>")}</div>`;
    } else if (rpStatus === "error") {
      rpStateHTML = `<div class="callout error" id="refPackErrorText">参考包处理失败：${escapeHtml(rp.error || "请稍后重试")}。可点击「重试下载」，或使用「导入本地 .zip」。</div>`;
    } else if (rp) {
      rpStateHTML = `<p class="hint" id="refPackIdleText">尚未下载或用本地资源包导入高清参考包；下载进度为 0% 时不会显示虚假进度。</p>`;
    } else if (sys.refpackError) {
      rpStateHTML = `<div class="callout error" id="refPackErrorText">无法读取参考包状态：${escapeHtml(sys.refpackError)}</div>`;
    } else if (sys.statusLoading) {
      rpStateHTML = `<div id="refPackIdleText">${renderLoadingInline("正在读取工坊参考包状态…")}</div>`;
    } else {
      rpStateHTML = `<p class="muted" id="refPackIdleText">尚未读取工坊参考包状态。</p>`;
    }
    const rpPaths = [
      ["安装位置", rp && rp.target_dir ? rp.target_dir : settingsRef.path || "-"],
      ["数据位置", dirs.data_dir || "-"],
      ["设置位置", dirs.settings_file || "-"],
      ["角色素材", dirs.characters_dir || "-"],
      ["场景素材", dirs.scenes_dir || "-"],
      ["白模机位", dirs.whitebox_dir || "-"],
      ["穿搭素材", dirs.outfits_dir || "-"],
    ];

    container.innerHTML = `
      <div class="page-header">
        <div class="page-header-text">
          <h1>系统设置</h1>
          <p>通用与时区、生图服务、工坊高清参考包、外观与诊断。</p>
        </div>
        <div class="page-actions">
          <button class="btn ghost" id="systemRefreshBtn" type="button" ${sys.statusLoading || st.loading ? "disabled" : ""}>刷新状态</button>
        </div>
      </div>

      ${renderLegacyUpgradeSystemCard()}

      <section class="card sys-card" id="sysCardGeneral">
        <div class="card-hd">
          <h2>默认时区</h2>
        </div>
        <div class="card-bd">
          <p class="sys-lead">新建角色相册时使用的默认时区，不影响已有相册与历史统计。</p>
          <div class="sys-row">
            <div class="sys-row-main">
              <span class="sys-row-title">当前设备时区</span>
              <span class="sys-row-desc" id="sysTzDetected">${detected ? `已识别为 ${escapeHtml(detected)}` : "无法识别本机时区，请使用手动选择"}</span>
            </div>
          </div>
          <div class="radio-cards" id="sysTzModeGroup" style="margin:2px 0;">
            <label class="radio-card ${sys.tzMode !== "manual" ? "is-selected" : ""}">
              <input type="radio" name="sysTzMode" value="auto" ${sys.tzMode !== "manual" ? "checked" : ""}>
              <div>
                <div class="radio-card-head">自动跟随本机时区</div>
                <p>保存偏好时会移除手动设置；新建相册每次按当时的本机时区识别。</p>
              </div>
            </label>
            <label class="radio-card ${sys.tzMode === "manual" ? "is-selected" : ""}">
              <input type="radio" name="sysTzMode" value="manual" ${sys.tzMode === "manual" ? "checked" : ""}>
              <div>
                <div class="radio-card-head">手动选择时区</div>
                <p>保存后作为后续新建相册的默认时区。</p>
                <select id="sysTzManualSelect" aria-label="手动选择默认时区" ${sys.tzMode === "manual" ? "" : "disabled"}>
                  ${tzOptions.map((tz) => `<option value="${escapeHtml(tz)}" ${tz === (sys.tzManual || detected) ? "selected" : ""}>${escapeHtml(tz)}</option>`).join("")}
                </select>
              </div>
            </label>
          </div>
          <div class="sys-row">
            <span class="hint" id="sysTzStored">${pref.unavailable ? "浏览器本地存储不可用：无法保存偏好。" : pref.mode === "manual" ? `已保存偏好：${escapeHtml(pref.timezone)}` : "当前为自动模式（未保存手动偏好）。"}</span>
            <span class="hint">下次新建相册将使用：<strong id="sysTzEffective">${selectedTz ? escapeHtml(selectedTz) : "无法确定（请手动选择）"}</strong></span>
            <button class="btn solid" id="sysTzSaveBtn" type="button">保存时区偏好</button>
          </div>
          ${
            pref.error && !sys.tzMessage
              ? `<div class="callout info" id="sysTzPrefNotice">${noticeHTML("info", "时区偏好提示", `<p>${escapeHtml(pref.error)}</p>`)}</div>`
              : ""
          }
          ${sys.tzMessage ? `<div class="callout ${sys.tzMessageKind === "warn" ? "warn" : "info"}" id="sysTzMessage">${noticeHTML(sys.tzMessageKind === "warn" ? "block" : "info", "时区设置", `<p>${escapeHtml(sys.tzMessage)}</p>`)}</div>` : ""}
        </div>
      </section>

      <section class="card sys-card" id="sysCardService">
        <div class="card-hd">
          <h2>生图服务</h2>
          <span class="badge ${keyInfo.configured ? "ok" : "badge-pending"}" id="apiKeyStatusBadge">${keyInfo.configured ? `已配置 · ${escapeHtml(keyInfo.masked || "****")}` : "未配置"}</span>
        </div>
        <div class="card-bd">
          <div class="sys-row">
            <div class="sys-row-main">
              <span class="sys-row-title">生图引擎</span>
              <span class="sys-row-desc">当前仅支持火山方舟；ComfyUI 与第三方生图插件将在后续版本支持。</span>
            </div>
            <span class="badge" id="sysEngineBadge">火山方舟（Seedream）</span>
          </div>

          <div class="sys-row">
            <div class="sys-row-main">
              <span class="sys-row-title">火山方舟 API Key</span>
              <span class="sys-row-desc" id="apiKeySourceHint">${keyInfo.configured ? `当前来源：${escapeHtml(apiKeySourceLabel(keyInfo.source))}（${escapeHtml(keyInfo.masked || "已脱敏")}）${keyInfo.source === "env" ? "；清空网页保存后会回退使用环境变量" : ""}` : "尚未配置。仅显示脱敏尾号；密钥不会写入地址栏、浏览器持久化存储、日志或提示消息。"}</span>
            </div>
            <div class="page-actions" style="gap:8px;">
              ${!st.keyEditing ? `<button class="btn ghost sm" id="apiKeyEditBtn" type="button" ${st.genTestBusy ? "disabled" : ""}>${keyInfo.configured ? "更换 Key" : "填写 Key"}</button>` : ""}
              ${keyInfo.configured ? `<button class="btn ghost sm" id="apiKeyTestBtn" type="button" ${st.keyBusy || st.genTestBusy ? "disabled" : ""}>测试连接</button>` : ""}
              ${keyInfo.configured && !st.keyEditing ? `<button class="btn ghost sm" id="genInterfaceTestBtn" type="button" ${st.keyBusy || st.genTestBusy ? "disabled" : ""}>${st.genTestBusy ? "测试中…" : "测试接口"}</button>` : ""}
              ${keyInfo.configured ? `<button class="btn danger sm" id="apiKeyClearBtn" type="button" ${st.keyBusy || st.genTestBusy ? "disabled" : ""}>清空 Key</button>` : ""}
            </div>
          </div>
          ${
            st.keyEditing || !keyInfo.configured
              ? `<div class="apikey-form sys-field-row" id="apiKeyForm">
                  <input id="apiKeyInput" type="password" placeholder="粘贴火山方舟 ARK API Key" autocomplete="off" value="${escapeHtml(st.keyDraft)}">
                  <button class="btn solid" id="apiKeySaveBtn" type="button" ${st.keyBusy || st.genTestBusy ? "disabled" : ""}>${st.keyBusy ? "处理中…" : "保存 Key"}</button>
                  <button class="btn ghost" id="genInterfaceTestDraftBtn" type="button" ${st.keyBusy || st.genTestBusy ? "disabled" : ""}>${st.genTestBusy ? "测试中…" : "测试接口"}</button>
                  <button class="btn ghost" id="apiKeyTestDraftBtn" type="button" ${st.keyBusy || st.genTestBusy ? "disabled" : ""}>测试连接</button>
                  ${keyInfo.configured ? `<button class="btn ghost" id="apiKeyCancelEditBtn" type="button" ${st.keyBusy || st.genTestBusy ? "disabled" : ""}>取消</button>` : ""}
                </div>`
              : ""
          }
          ${st.keyMessage ? `<div class="callout ${st.keyMessageKind === "warn" ? "warn" : "info"}" id="apiKeyMessage">${noticeHTML(st.keyMessageKind === "warn" ? "block" : "info", "API Key 状态", `<p>${escapeHtml(st.keyMessage)}</p>`)}</div>` : ""}
          ${st.genTestResult ? `<div class="callout ${st.genTestResult.pending ? "info" : st.genTestResult.ok ? "info" : "warn"}" id="genInterfaceTestResult">${noticeHTML(st.genTestResult.pending ? "info" : st.genTestResult.ok ? "info" : "block", "生图接口测试", `<p>${escapeHtml(st.genTestResult.message)}</p>`)}</div>` : ""}
          ${st.error ? `<div class="callout error">${escapeHtml(st.error)}</div>` : ""}
          <p class="hint" id="genInterfaceTestHint">「测试接口」将发起 1 次 1024x1024 真实生图并按所选模型计费（默认 Seedream 5.5 旗舰，无参考图估算 ¥0.13）；测试图仅内存校验，不写入相册或本地目录，也不会自动保存当前表单。测通后再点击保存即可立即生效。费用按火山方舟 Seedream 5.5 公开刊例价结合参考图张数与输出分辨率估算，实际扣费以火山引擎费用中心账单（含套餐包/代金券/折扣）为准。</p>

          <details class="sys-details" id="sysServiceAdvanced"${st.genDraftDirty ? " open" : ""}>
            <summary>高级选项 · 自定义接口地址与模型</summary>
            <div class="sys-field-row" style="margin-top:8px;">
              <input id="genBaseUrlInput" type="text" placeholder="https://ark.cn-beijing.volces.com/api/v3/images/generations" autocomplete="off" value="${escapeHtml(st.genBaseUrlDraft)}">
              <input id="genModelInput" type="text" placeholder="doubao-seedream-5-5-261028" autocomplete="off" value="${escapeHtml(st.genModelDraft)}">
            </div>
            <div class="page-actions" style="gap:8px;margin-top:8px;">
              <button class="btn solid sm" id="genConfigSaveBtn" type="button" ${st.keyBusy || st.genTestBusy ? "disabled" : ""}>${st.keyBusy ? "保存中…" : "保存接口配置"}</button>
              <button class="btn ghost sm" id="genAdvancedTestBtn" type="button" ${st.keyBusy || st.genTestBusy ? "disabled" : ""}>${st.genTestBusy ? "测试中…" : "测试接口"}</button>
            </div>
            <p class="hint" style="margin-top:6px;">默认内置火山方舟 Seedream 5.5 旗舰（doubao-seedream-5-5-261028）；进阶用户可在此填写自定义接入点或真实可用模型 ID（自定义模型实际费用以服务商账单为准）。支持先填未保存的新地址/模型点击「测试接口」验证，通过后再保存（无需重启服务）。若更换接入点或模型 ID，请确认其兼容 1024x1024 最小测试规格。</p>
          </details>
        </div>
      </section>

      <section class="card sys-card" id="sysCardRefpack">
        <div class="card-hd">
          <h2>工坊高清参考包</h2>
          <span class="badge ${rpBadgeCls}" id="refPackBadge">${rpBusy ? escapeHtml(rpBadgeText) : rpBadgeText}</span>
        </div>
        <div class="card-bd">
          <p class="sys-lead">包含 18 套穿搭、24 张空镜与 12 张白模机位（共 54 张原图），校验通过后即可在工坊使用。</p>
          ${rpStateHTML}
          <div class="page-actions">
            <button class="btn ${rpReady ? "ghost" : "solid"}" id="refPackDownloadBtn" type="button" ${rpBusy || rpImporting ? "disabled" : ""}>${rpUnverified && rpBusy ? "待核实下载状态" : rpBusy ? (rpStatus === "extracting" ? "正在校验并解压…" : "正在下载…") : rpReady ? "重新下载并校验" : rpStatus === "error" ? "重试下载" : "开始下载"}</button>
            <button class="btn ghost" id="refPackImportBtn" type="button" ${rpBusy ? "disabled" : ""}>${rpImporting ? "正在导入…" : "导入本地 .zip"}</button>
            <input id="refPackFileInput" type="file" accept=".zip,application/zip" hidden>
            <button class="btn ghost sm" id="refPackRefreshBtn" type="button" ${sys.statusLoading || (rpBusy && !rpUnverified) ? "disabled" : ""}>刷新状态</button>
          </div>
          ${sys.refpackMessage ? `<div class="callout ${sys.refpackMessageKind === "warn" ? "warn" : "info"}" id="refPackMessage">${noticeHTML(sys.refpackMessageKind === "warn" ? "block" : "info", "参考包提示", `<p>${escapeHtml(sys.refpackMessage)}</p>`)}</div>` : ""}
          <details class="sys-details" id="sysRefPathDetails">
            <summary>本地素材库路径</summary>
            <dl class="sys-kv">
              ${rpPaths.map(([k, v]) => `<dt>${escapeHtml(k)}</dt><dd><code>${escapeHtml(v)}</code></dd>`).join("")}
              ${Array.isArray(settingsRef.missing_dirs) && settingsRef.missing_dirs.length ? `<dt>缺少目录</dt><dd>${escapeHtml(settingsRef.missing_dirs.join("、"))}</dd>` : ""}
            </dl>
          </details>
        </div>
      </section>

      <section class="card sys-card" id="sysCardAppearance">
        <div class="card-hd">
          <h2>外观与诊断</h2>
          <span class="badge" id="sysThemeBadge">${theme === "dark" ? "暗色" : "浅色"}</span>
        </div>
        <div class="card-bd">
          <div class="sys-row">
            <div class="sys-row-main">
              <span class="sys-row-title">界面主题</span>
              <span class="sys-row-desc">与顶栏及生图工坊保持同步；未手动设置时默认暗色。</span>
            </div>
            <button class="btn ghost" id="sysThemeToggleBtn" type="button">切换为${theme === "dark" ? "浅色" : "暗色"}</button>
          </div>
          <div class="sys-row">
            <div class="sys-row-main">
              <span class="sys-row-title">新手引导与界面导览</span>
              <span class="sys-row-desc">重新查看 5 步界面导览：角色管理、生图工坊、聊天接入、相册策略与系统设置、上手进度。</span>
            </div>
            <button class="btn ghost" id="sysTourBtn" type="button">重新开始导览</button>
          </div>
          <details class="sys-details" id="sysLogDetails">
            <summary>运行日志</summary>
            <p class="sys-lead">日志文件管理功能暂未开放，当前不会读写本地日志文件。</p>
            <fieldset class="sys-log-fieldset" disabled>
              <legend>文件日志（暂未开放）</legend>
              <label class="sys-choice-row"><input type="checkbox"> 记录排障日志</label>
              <label class="sys-choice-row">日志级别 <select aria-label="日志级别"><option>标准（INFO）</option></select></label>
              <label class="sys-choice-row">日志目录 <input type="text" value="./logs" readonly aria-label="日志目录"></label>
            </fieldset>
          </details>
        </div>
      </section>
    `;

    if ($("systemRefreshBtn")) {
      $("systemRefreshBtn").onclick = async () => {
        await Promise.all([
          loadSettingsData().catch(() => {}),
          loadLegacyUpgradeStatus(),
          loadRefPackStatus({ force: true }),
        ]);
        renderGuide();
        if (state.activeNav === "system") renderSystem();
      };
    }
    if ($("sysTzSaveBtn")) {
      $("sysTzSaveBtn").onclick = () => {
        if (sys.tzMode === "manual") {
          const tz = String(sys.tzManual || "").trim();
          if (!tz || !isValidIanaTimezone(tz)) {
            sys.tzMessage = "请选择有效的 IANA 时区名称后再保存。";
            sys.tzMessageKind = "warn";
            renderSystem();
            return;
          }
          const result = writeTzPreference("manual", tz);
          sys.tzSessionOverride = result.ok ? null : { mode: "manual", timezone: tz };
          sys.tzMessage = result.ok ? `已保存手动时区偏好：${tz}。` : result.error;
          sys.tzMessageKind = result.ok ? "ok" : "warn";
        } else {
          const result = writeTzPreference("auto", "");
          sys.tzSessionOverride = result.ok ? null : { mode: "auto", timezone: "" };
          sys.tzMessage = result.ok ? "已切换为自动跟随本机时区，并移除手动偏好。" : result.error;
          sys.tzMessageKind = result.ok ? "ok" : "warn";
        }
        renderSystem();
      };
    }
    container.querySelectorAll('input[name="sysTzMode"]').forEach((input) => {
      input.onchange = () => {
        if (!input.checked) return;
        sys.tzMode = input.value === "manual" ? "manual" : "auto";
        if (sys.tzMode === "manual" && !sys.tzManual) sys.tzManual = detected || tzOptions[0] || "UTC";
        sys.tzMessage = "";
        renderSystem();
      };
    });
    if ($("sysTzManualSelect")) {
      $("sysTzManualSelect").onchange = (e) => {
        sys.tzManual = e.target.value;
        sys.tzMessage = "";
        renderSystem();
      };
    }
    if ($("apiKeyEditBtn")) $("apiKeyEditBtn").onclick = () => { st.keyEditing = true; st.keyMessage = ""; renderSystem(); };
    if ($("apiKeyCancelEditBtn")) $("apiKeyCancelEditBtn").onclick = () => { st.keyEditing = false; st.keyDraft = ""; st.keyMessage = ""; renderSystem(); };
    if ($("apiKeySaveBtn")) $("apiKeySaveBtn").onclick = () => saveApiKey();
    if ($("apiKeyClearBtn")) $("apiKeyClearBtn").onclick = clearApiKey;
    if ($("apiKeyTestBtn")) $("apiKeyTestBtn").onclick = testApiKey;
    if ($("apiKeyTestDraftBtn")) $("apiKeyTestDraftBtn").onclick = testApiKey;
    if ($("genInterfaceTestBtn")) $("genInterfaceTestBtn").onclick = testGenerationInterface;
    if ($("genInterfaceTestDraftBtn")) $("genInterfaceTestDraftBtn").onclick = testGenerationInterface;
    if ($("genAdvancedTestBtn")) $("genAdvancedTestBtn").onclick = testGenerationInterface;
    if ($("genConfigSaveBtn")) $("genConfigSaveBtn").onclick = () => saveApiKey({ allowWithoutKey: true });
    if ($("apiKeyInput")) {
      $("apiKeyInput").oninput = (e) => { st.keyDraft = e.target.value; };
    }
    if ($("genBaseUrlInput")) {
      $("genBaseUrlInput").oninput = (e) => { st.genBaseUrlDraft = e.target.value; st.genDraftDirty = true; };
    }
    if ($("genModelInput")) {
      $("genModelInput").oninput = (e) => { st.genModelDraft = e.target.value; st.genDraftDirty = true; };
    }
    if ($("refPackDownloadBtn")) $("refPackDownloadBtn").onclick = startRefPackDownload;
    if ($("refPackImportBtn")) $("refPackImportBtn").onclick = () => { if ($("refPackFileInput")) $("refPackFileInput").click(); };
    if ($("refPackFileInput")) {
      $("refPackFileInput").onchange = (e) => {
        const file = e.target.files && e.target.files[0];
        e.target.value = "";
        if (file) importRefPackFile(file);
      };
    }
    if ($("refPackRefreshBtn")) $("refPackRefreshBtn").onclick = () => loadRefPackStatus({ force: true });
    if ($("sysThemeToggleBtn")) {
      $("sysThemeToggleBtn").onclick = () => {
        const next = document.documentElement.dataset.theme === "dark" ? "light" : "dark";
        const btn = document.querySelector(`[data-theme-choice="${next}"]`);
        if (btn && typeof btn.click === "function") btn.click();
        else if (state.activeNav === "system") renderSystem();
      };
    }
    if ($("sysTourBtn")) $("sysTourBtn").onclick = () => startTour(0);
  }

  // =========================================================================
  // 事件绑定与启动
  // =========================================================================

  const SIDEBAR_KEY = "tokilife:console-sidebar:v1";

  function applySidebarState() {
    const collapsed = document.body.classList.contains("side-collapsed");
    const btn = $("sidebarToggleBtn");
    if (btn) {
      btn.setAttribute("aria-expanded", String(!collapsed));
      btn.title = collapsed ? "展开侧栏" : "折叠侧栏";
      btn.setAttribute("aria-label", collapsed ? "展开侧栏" : "折叠侧栏");
    }
  }

  function initSidebar() {
    try {
      if (window.localStorage.getItem(SIDEBAR_KEY) === "collapsed") document.body.classList.add("side-collapsed");
    } catch (_) {
      // storage unavailable: default expanded
    }
    applySidebarState();
  }

  function toggleSidebar() {
    if (window.matchMedia && window.matchMedia("(max-width: 800px)").matches) {
      document.body.classList.toggle("side-open");
      return;
    }
    document.body.classList.toggle("side-collapsed");
    try {
      window.localStorage.setItem(SIDEBAR_KEY, document.body.classList.contains("side-collapsed") ? "collapsed" : "expanded");
    } catch (_) {
      // Applying the collapse does not depend on persisting it.
    }
    applySidebarState();
  }

  // =========================================================================
  // 控制台状态自动刷新（视图切换 / 回到前台 / 前台轻量轮询，严守无打扰红线）
  // =========================================================================

  const AUTO_REFRESH_THROTTLE_MS = 3000;
  const AUTO_REFRESH_POLL_MS = 12000;
  let autoRefreshTimer = 0;
  let lastAutoRefreshAt = 0;
  let autoRefreshInflight = false;

  function hasOpenModalOrDialog() {
    if (openModals.size > 0) return true;
    const modalIds = [
      "lifeModal", "lightboxModal", "importPackModal", "legacyImportModal",
      "confirmSettingsModal", "accessConfirmModal", "importPhotoModal", "createAlbumModal",
    ];
    for (const id of modalIds) {
      const el = $(id);
      if (el && el.classList && el.classList.contains("modal") && !el.classList.contains("hidden")) return true;
    }
    if ($("packZoom")?.open || $("photoZoom")?.open) return true;
    return false;
  }

  function isUserEditingControl() {
    const active = document.activeElement;
    if (!active) return false;
    const tag = String(active.tagName || "").toUpperCase();
    if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return true;
    if (active.isContentEditable) return true;
    return false;
  }

  function canSilentRefreshSafely() {
    if (state.loading || state.bootError || !state.me) return false;
    if (state.activeNav === "studio") return false;
    if (state.activeNav === "access" && state.access.tierDirty) return false;
    if (state.activeNav === "settings" && policyDirty()) return false;
    if (state.activeNav === "system" && systemDraftDirty()) return false;
    if (state.access.busy || state.sessions.busy || state.policy.saving) return false;
    if (state.importDraft.busy || state.create.busy || state.studio.savingKey) return false;
    if (state.legacy.applying || state.packPreview.importing || state.tourActive) return false;
    if (hasOpenModalOrDialog()) return false;
    if (isUserEditingControl()) return false;
    return true;
  }

  function renderWithScrollPreserved(renderFn) {
    const winY = typeof window.scrollY === "number" ? window.scrollY : 0;
    const mainEl = $("mainWrap");
    const mainTop = mainEl && typeof mainEl.scrollTop === "number" ? mainEl.scrollTop : 0;
    renderFn();
    if (mainEl && typeof mainEl.scrollTop === "number" && mainEl.scrollTop !== mainTop) {
      mainEl.scrollTop = mainTop;
    }
    if (typeof window.scrollTo === "function" && typeof window.scrollY === "number" && window.scrollY !== winY) {
      window.scrollTo(0, winY);
    }
  }

  async function silentRefreshActiveView(reason = "poll", opts = {}) {
    if (autoRefreshInflight) return false;
    if (document.visibilityState === "hidden") return false;
    if (state.activeNav !== "access" && state.activeNav !== "albums" && state.activeNav !== "settings") return false;
    if (!canSilentRefreshSafely()) return false;
    const now = Date.now();
    const force = Boolean(opts && opts.force) || reason === "nav" || reason === "album_open";
    if (!force && now - lastAutoRefreshAt < AUTO_REFRESH_THROTTLE_MS) return false;
    lastAutoRefreshAt = now;
    autoRefreshInflight = true;
    try {
      if (state.activeNav === "access") {
        await Promise.all([
          loadSessions(state.sessions.limit, { silent: true }).catch(() => {}),
          loadAccessStatus({ silent: true }).catch(() => {}),
        ]);
        if (state.activeNav === "access" && canSilentRefreshSafely()) {
          renderWithScrollPreserved(renderAccess);
        }
        return true;
      }
      if (state.activeNav === "albums") {
        await loadMe().catch(() => {});
        const album = getSelectedAlbum();
        if (album) {
          await loadAlbumDetail(album).catch(() => {});
          await searchAlbumPhotos(album, {
            purpose: album.activePurpose || "all",
            history: album.searchedHistory || "any",
            sceneTag: album.searchedSceneTag || "",
            view: album.searchedView || "",
            keyword: album.searchedKeyword || "",
          }).catch(() => {});
        }
        if (state.activeNav === "albums" && canSilentRefreshSafely()) {
          renderWithScrollPreserved(renderAlbums);
        }
        return true;
      }
      if (state.activeNav === "settings") {
        if (state.policy.albumId && !state.policy.loading && !state.policy.saving && !policyDirty()) {
          await loadPolicy(state.policy.albumId, { silent: true }).catch(() => {});
        }
        if (state.activeNav === "settings" && canSilentRefreshSafely()) {
          renderWithScrollPreserved(renderSettings);
        }
        return true;
      }
      return false;
    } finally {
      autoRefreshInflight = false;
    }
  }

  function stopAutoRefreshPolling() {
    if (autoRefreshTimer) {
      clearInterval(autoRefreshTimer);
      autoRefreshTimer = 0;
    }
  }

  function syncAutoRefreshPolling() {
    const shouldPoll =
      document.visibilityState !== "hidden" &&
      (state.activeNav === "access" || state.activeNav === "albums" || state.activeNav === "settings");
    if (!shouldPoll) {
      stopAutoRefreshPolling();
      return;
    }
    if (autoRefreshTimer || typeof setInterval !== "function") return;
    const timer = setInterval(() => {
      if (document.visibilityState === "hidden") {
        stopAutoRefreshPolling();
        return;
      }
      void silentRefreshActiveView("poll");
    }, AUTO_REFRESH_POLL_MS);
    if (timer && typeof timer.unref === "function") timer.unref();
    autoRefreshTimer = timer;
  }

  function handleForegroundRefresh() {
    if (document.visibilityState === "hidden") {
      stopAutoRefreshPolling();
      return;
    }
    syncAutoRefreshPolling();
    void silentRefreshActiveView("foreground");
  }

  function abortAllReadRequests() {
    cancelLegacyPreview();
    stopRefPackPolling();
    stopAutoRefreshPolling();
    abortSessionsLoad();
    abortAllAlbumDetailReads();
  }

  function bindStaticEvents() {
    window.addEventListener("pagehide", abortAllReadRequests);
    window.addEventListener("beforeunload", abortAllReadRequests);
    window.addEventListener("focus", handleForegroundRefresh);
    document.addEventListener("visibilitychange", handleForegroundRefresh);
    $("view-albums").onclick = roleClick;
    document.querySelectorAll(".nav-item[data-nav]").forEach((btn) => {
      btn.onclick = () => {
        if (btn.dataset.nav === "albums") state.albumDetailOpen = false;
        switchNav(btn.dataset.nav);
      };
    });
    if ($("sidebarToggleBtn")) $("sidebarToggleBtn").onclick = toggleSidebar;
    if ($("authStatusBtn")) {
      $("authStatusBtn").onclick = () => {
        if (state.online === false) return bootConsole();
      };
    }
    if ($("crumbCurrent")) {
      $("crumbCurrent").onclick = () => {
        if (state.activeNav === "albums" && state.albumDetailOpen) {
          state.albumDetailOpen = false;
          renderAlbums();
          updateHeader();
        } else {
          switchNav(state.activeNav);
        }
      };
    }
    if ($("guideToggleBtn")) {
      $("guideToggleBtn").onclick = () => {
        if (state.loading || state.bootError || !state.me) {
          renderGuide();
          return;
        }
        if (state.guide?.allDone) {
          state.readyGuideOpen = !state.readyGuideOpen;
        } else {
          state.onboardingOpen = !state.onboardingOpen;
          writeOnboardingOpenPref(state.onboardingOpen);
        }
        renderGuide();
      };
    }
    if ($("onboardingCollapseBtn")) {
      $("onboardingCollapseBtn").onclick = () => {
        if (state.guide?.allDone) {
          state.readyGuideOpen = false;
        } else {
          state.onboardingOpen = false;
          writeOnboardingOpenPref(false);
        }
        renderGuide();
      };
    }
    if ($("tourRestartBtn")) $("tourRestartBtn").onclick = () => startTour(0);
    if ($("tourClickMask")) $("tourClickMask").onclick = () => exitTour();
    if ($("tourCloseBtn")) $("tourCloseBtn").onclick = () => exitTour();
    if ($("tourSkipBtn")) $("tourSkipBtn").onclick = () => exitTour();
    if ($("tourPrevBtn")) $("tourPrevBtn").onclick = () => tourPrev();
    if ($("tourNextBtn")) $("tourNextBtn").onclick = () => tourNext();

    // 新建角色弹窗
    if ($("createAlbumCloseBtn")) $("createAlbumCloseBtn").onclick = () => { if (!state.create.busy) closeModal("createAlbumModal"); };
    if ($("createAlbumCancelBtn")) $("createAlbumCancelBtn").onclick = () => { if (!state.create.busy) closeModal("createAlbumModal"); };
    if ($("createAlbumSubmitBtn")) $("createAlbumSubmitBtn").onclick = submitCreateAlbum;
    if ($("createAlbumName")) {
      $("createAlbumName").oninput = (e) => { state.create.name = e.target.value; };
    }

    // 导入照片弹窗
    if ($("importPhotoCloseBtn")) $("importPhotoCloseBtn").onclick = () => { if (!state.importDraft.busy) closeModal("importPhotoModal"); };
    if ($("importPhotoCancelBtn")) $("importPhotoCancelBtn").onclick = () => { if (!state.importDraft.busy) closeModal("importPhotoModal"); };
    if ($("importPhotoSubmitBtn")) $("importPhotoSubmitBtn").onclick = submitImportPhoto;
    if ($("importPhotoInput")) {
      $("importPhotoInput").onchange = (e) => setImportFile(e.target.files && e.target.files[0]);
    }
    if ($("importReplaceBtn")) $("importReplaceBtn").onclick = () => $("importPhotoInput").click();
    if ($("importRemoveBtn")) $("importRemoveBtn").onclick = () => {
      if (state.importDraft.busy) return;
      const desc = state.importDraft.desc;
      resetImportDraft();
      state.importDraft.desc = desc;
      renderImportModal();
      $("importDropzone").focus();
    };
    if ($("importDropzone")) {
      const dz = $("importDropzone");
      dz.onclick = () => { if (!state.importDraft.busy) $("importPhotoInput").click(); };
      dz.onkeydown = (e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          $("importPhotoInput").click();
        }
      };
    }
    for (const dz of [$("importDropzone"), $("importPreviewBox")]) {
      if (!dz) continue;
      dz.ondragover = (e) => {
        e.preventDefault();
        dz.classList.add("is-dragover");
      };
      dz.ondragleave = () => dz.classList.remove("is-dragover");
      dz.ondrop = (e) => {
        e.preventDefault();
        dz.classList.remove("is-dragover");
        if (state.importDraft.busy) return;
        const file = e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files[0];
        if (file) setImportFile(file);
      };
    }
    if ($("importPhotoDesc")) {
      $("importPhotoDesc").oninput = (e) => { state.importDraft.desc = e.target.value; };
    }

    // 二次确认弹窗
    const closeConfirm = () => {
      closeModal("confirmSettingsModal");
      state.policy.confirm = null;
    };
    if ($("confirmSettingsCloseBtn")) $("confirmSettingsCloseBtn").onclick = closeConfirm;
    if ($("confirmSettingsCancelBtn")) $("confirmSettingsCancelBtn").onclick = closeConfirm;
    if ($("confirmSettingsConfirmBtn")) {
      $("confirmSettingsConfirmBtn").onclick = () => {
        if (state.policy.saving) return;
        closeModal("confirmSettingsModal");
        savePolicy(true, "generation");
      };
    }

    // 授权确认弹窗（取消零写入）
    if ($("accessConfirmCloseBtn")) $("accessConfirmCloseBtn").onclick = cancelAuthorizationConfirm;
    if ($("accessConfirmCancelBtn")) $("accessConfirmCancelBtn").onclick = cancelAuthorizationConfirm;
    if ($("accessConfirmOkBtn")) $("accessConfirmOkBtn").onclick = submitAuthorizationConfirm;

    // 旧版相册弹窗
    const closeLegacy = () => {
      if (state.legacy.applying) return;
      cancelLegacyPreview();
      closeModal("legacyImportModal");
      state.legacy.modalOpen = false;
    };
    if ($("legacyImportCloseBtn")) $("legacyImportCloseBtn").onclick = closeLegacy;
    if ($("legacyImportCancelBtn")) $("legacyImportCancelBtn").onclick = closeLegacy;
    if ($("legacyImportConfirmBtn")) $("legacyImportConfirmBtn").onclick = applyLegacyImport;

    // 角色包预览与确认导入弹窗（041-C / 041-D）
    if ($("importPackCloseBtn")) $("importPackCloseBtn").onclick = () => closeImportPackModal();
    if ($("importPackCancelBtn")) $("importPackCancelBtn").onclick = () => closeImportPackModal();
    if ($("importPackConfirmBtn")) $("importPackConfirmBtn").onclick = () => submitPackImport({ resume: false });
    if ($("importPackModeNew")) {
      $("importPackModeNew").onchange = () => {
        state.packPreview.mode = "new";
        renderPackPreviewModal();
      };
    }
    if ($("importPackModeAppend")) {
      $("importPackModeAppend").onchange = () => {
        if (state.packPreview.result && state.packPreview.result.append_allowed === true) {
          state.packPreview.mode = "append";
        } else {
          state.packPreview.mode = "new";
        }
        renderPackPreviewModal();
      };
    }
    if ($("importPackNewNameInput")) {
      $("importPackNewNameInput").oninput = (e) => {
        if (state.packPreview.importing) return;
        state.packPreview.displayName = e && e.target ? String(e.target.value || "") : "";
        const confirmBtn = $("importPackConfirmBtn");
        if (confirmBtn) {
          const p = state.packPreview;
          const hasValidName = p.mode === "append" || String(p.displayName || "").trim() !== "";
          confirmBtn.disabled = !(Boolean(p.previewId) && !p.busy && !p.importing && !p.importResult && hasValidName);
        }
      };
    }
    if ($("importPackFileInput")) {
      const picker = $("packPicker");
      const input = $("importPackFileInput");
      const choose = file => {
        if (!file || state.packPreview.importing) return;
        state.packPreview.file = file;
        return requestPackPreview();
      };
      input.onchange = e => choose(e.target.files?.[0]);
      picker.onclick = e => {
        if (e.target !== input && !state.packPreview.importing) input.click();
      };
      picker.ondragover = e => {
        e.preventDefault();
        picker.classList.toggle("dragging", !state.packPreview.importing);
      };
      picker.ondragleave = () => picker.classList.remove("dragging");
      picker.ondrop = e => {
        e.preventDefault();
        picker.classList.remove("dragging");
        const file = e.dataTransfer.files[0];
        if (!state.packPreview.importing && /\.zip$/i.test(file?.name)) {
          input.value = "";
          return choose(file);
        }
      };
      const dialog = $("packZoom");
      $("packZoomClose").onclick = () => dialog.close();
      dialog.onclick = e => { if (e.target === dialog) dialog.close(); };
    }
    if ($("importPackTargetSelect")) {
      $("importPackTargetSelect").onchange = (e) => {
        if (state.packPreview.importing) return;
        state.packPreview.targetAlbumId = e && e.target ? String(e.target.value || "") : "";
        if (state.packPreview.previewId) {
          return switchPackPreviewTarget();
        }
        if (state.packPreview.file) {
          return requestPackPreview();
        }
      };
    }

    // 大图弹窗
    const zoom = $("photoZoom");
    if (zoom && $("photoZoomBtn")) {
      $("photoZoomBtn").onclick = () => {
        const img = $("lightboxImg");
        $("photoZoomImg").src = img.src;
        $("photoZoomImg").alt = img.alt;
        zoom.showModal();
      };
      zoom.onclick = () => zoom.close();
      zoom.onclose = () => {
        $("photoZoomImg").removeAttribute("src");
        $("photoZoomBtn").focus();
      };
    }
    if ($("lightboxCloseBtn")) $("lightboxCloseBtn").onclick = () => closeModal("lightboxModal");
    if ($("lightboxDismissBtn")) $("lightboxDismissBtn").onclick = () => closeModal("lightboxModal");
    if ($("lightboxDeleteBtn")) $("lightboxDeleteBtn").onclick = deleteLightboxPhoto;

    // ESC 关闭最上层弹窗（导览优先由导览自己处理）
    window.addEventListener("keydown", (e) => {
      if (e.key !== "Escape" || state.tourActive) return;
      if ($("packZoom")?.open) {
        e.preventDefault();
        $("packZoom").close();
        return;
      }
      if (zoom?.open) {
        e.preventDefault();
        zoom.close();
        return;
      }
      if (!$("lifeModal").classList.contains("hidden") && $("lifeSubmit").disabled) return;
      ["lifeModal", "lightboxModal", "importPackModal", "legacyImportModal", "confirmSettingsModal", "accessConfirmModal", "importPhotoModal", "createAlbumModal"].some((id) => {
        const el = $(id);
        if (el && !el.classList.contains("hidden")) {
          if (id === "importPhotoModal" && state.importDraft.busy) return false;
          if (id === "createAlbumModal" && state.create.busy) return false;
          if (id === "legacyImportModal" && state.legacy.applying) return false;
          if (id === "importPackModal") {
            closeImportPackModal();
            return true;
          }
          if (id === "accessConfirmModal") {
            cancelAuthorizationConfirm();
            return true;
          }
          closeModal(id);
          return true;
        }
        return false;
      });
    });
  }

  async function bootConsole() {
    state.loading = true;
    state.bootError = "";
    renderAll();
    try {
      await loadMe();
      loadRecycle();
      await loadSettingsData();
      await loadLegacyUpgradeStatus();
      await reloadAlbumsData();
      await loadAuthzCache();
      state.loading = false;
    } catch (err) {
      state.loading = false;
      state.bootError = err.message;
      if (err && err.code === "network_error") setOnline(false, "无法连接本地相册服务");
    }
    renderAll();
    syncAutoRefreshPolling();
  }

  function init() {
    initSidebar();
    bindStaticEvents();
    switchNav("albums");
    renderGuide();
    document.addEventListener("studio-theme-change", () => {
      if (state.activeNav === "system") renderSystem();
    });
    bootConsole();
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init, { once: true });
  } else {
    init();
  }
})();
