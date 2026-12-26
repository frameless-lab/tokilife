// UX-01 Stage 3 shared harness: runs the real embedded console app.js in a
// Node VM with a tiny fake DOM and a fake fetch router, so page tests exercise
// the actual new frontend logic (no second shell, no old inline page script).
import { webcrypto } from 'node:crypto'
import { File } from 'node:buffer'
import fs from 'node:fs'
import path from 'node:path'
import vm from 'node:vm'

const repoRoot = path.resolve(import.meta.dirname, '../../..')
const staticDir = path.join(repoRoot, 'internal/manage/webui/static')

export function makeElement(id = '', tag = '') {
  const classes = new Set()
  const el = {
    id,
    tagName: String(tag || '').toUpperCase(),
    events: {},
    textContent: '',
    _innerHTML: '',
    value: '',
    checked: false,
    disabled: false,
    hidden: false,
    files: null,
    src: '',
    dataset: {},
    style: {},
    offsetHeight: 120,
    classList: {
      add(...names) { for (const name of names) classes.add(name) },
      remove(...names) { for (const name of names) classes.delete(name) },
      toggle(name, force) {
        const want = force === undefined ? !classes.has(name) : Boolean(force)
        if (want) classes.add(name)
        else classes.delete(name)
        return want
      },
      contains(name) { return classes.has(name) },
    },
    setAttribute(name, value) { this[`attr:${name}`] = String(value) },
    getAttribute(name) { return this[`attr:${name}`] ?? null },
    removeAttribute(name) { delete this[`attr:${name}`] },
    addEventListener(name, cb) { (this.events[name] ||= []).push(cb) },
    removeEventListener() {},
    querySelector() { return null },
    querySelectorAll() { return [] },
    closest() { return null },
    appendChild() {},
    append() {},
    focus() {},
    click() { if (typeof this.onclick === 'function') return this.onclick() },
    getBoundingClientRect() { return { top: 0, left: 0, width: 120, height: 40, bottom: 40, right: 120 } },
  }
  Object.defineProperty(el, 'innerHTML', {
    get() { return this._innerHTML },
    set(value) { this._innerHTML = String(value) },
  })
  return el
}

export function loadConsoleApp({ route, csrf = 'test-csrf', spaceId = 'space-local', storage = null }) {
  const appSource = fs.readFileSync(path.join(staticDir, 'app.js'), 'utf8')
  const guideSource = fs.readFileSync(path.join(staticDir, 'guide.js'), 'utf8')
  const marker = '  if (document.readyState === "loading") {'
  if (!appSource.includes(marker)) throw new Error('app.js init marker not found')
  const hook =
    '\n  window.__TL_TEST__ = { state, bootConsole, loadMe, submitCreateAlbum, ' +
    'retryPendingDirect, retryPendingPhoto, ackPending, readbackPending, ' +
    'loadAccessStatus, confirmAuthorization, checkAuthorization, loadSessions, ' +
    'mutateBinding, refreshAllData, renderLegacyModal, renderAll, switchNav, bindStaticEvents, ' +
    'renderSettings, renderStudio, renderSystem, ensureSystemLoaded, loadSettingsData, ' +
    'loadRefPackStatus, startRefPackDownload, importRefPackFile, readTzPreference, writeTzPreference, ' +
    'detectBrowserTimezone, isValidIanaTimezone, dateStringInTimeZone, albumDay, ' +
    'loadAlbumDetail, loadPolicy, updateHeader, setOnline, saveApiKey, clearApiKey, testApiKey, ' +
    'openCreateAlbumModal, renderCreateModal, resolveNewAlbumTimezone, saveStudioOutputToAlbum, formatPhotoCardSummary, extractStudioSemanticTags, testGenerationInterface, exitTour, ' +
    'initSidebar, applySidebarState, toggleSidebar, ' +
    'pollRefPackStatus, stopRefPackPolling, searchAlbumPhotos, copyAlbumId, openLegacyPreview, cancelLegacyPreview, ' +
    'applyLegacyImport, cleanSessionPreview, renderTour, openLightbox, renderAlbums, mergeAlbumPhotos, deleteLightboxPhoto, ' +
    'silentRefreshActiveView, stopAutoRefreshPolling, syncAutoRefreshPolling, canSilentRefreshSafely, handleForegroundRefresh, openModal, closeModal, ' +
    'apiJSON, showToast, abortAllReadRequests, setSharingEnabled, applyPolicyDetail, makeError, fetchLegacyPreview };\n'
  const instrumented = appSource.replace(marker, hook + marker)

  const nodes = new Map()
  const meta = { 'tokilife-manage-csrf': csrf, 'tokilife-manage-space': spaceId }
  const docListeners = {}
  const document = {
    readyState: 'loading',
    visibilityState: 'visible',
    activeElement: null,
    documentElement: { dataset: {}, style: {} },
    body: makeElement('body'),
    head: { append() {} },
    addEventListener(name, cb) { (docListeners[name] ||= []).push(cb) },
    removeEventListener(name, cb) { docListeners[name] = (docListeners[name] || []).filter((item) => item !== cb) },
    dispatchEvent(name) { for (const cb of (docListeners[name] || [])) cb({ type: name }) },
    getElementById(id) {
      if (!nodes.has(id)) nodes.set(id, makeElement(id))
      return nodes.get(id)
    },
    querySelector(selector) {
      const match = String(selector).match(/meta\[name="([^"]+)"\]/)
      if (match) {
        return {
          content: meta[match[1]] ?? '',
          getAttribute: (name) => (name === 'content' ? (meta[match[1]] ?? '') : null),
        }
      }
      return null
    },
    querySelectorAll() { return [] },
    createElement(tag) { return makeElement('', tag || '') },
  }
  const listeners = { keydown: [], resize: [], scroll: [] }
  // In-memory localStorage (optional seed) so timezone preference tests can cover
  // valid / invalid / auto-removal paths. Pass { storage: "unavailable" } to simulate
  // a browser where localStorage throws.
  const store = new Map(Object.entries(storage && typeof storage === "object" ? storage : {}))
  const localStorage = storage === "unavailable"
    ? {
        getItem() { throw new Error("storage unavailable") },
        setItem() { throw new Error("storage unavailable") },
        removeItem() { throw new Error("storage unavailable") },
      }
    : {
        getItem(key) { return store.has(key) ? store.get(key) : null },
        setItem(key, value) { store.set(String(key), String(value)) },
        removeItem(key) { store.delete(key) },
        dump() { return Object.fromEntries(store.entries()) },
      }
  const window = {
    crypto: webcrypto,
    localStorage,
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    setInterval,
    clearInterval,
    scrollY: 0,
    scrollTo(_x, y) { this.scrollY = Number(y) || 0 },
    requestAnimationFrame: (fn) => setTimeout(fn, 0),
    innerWidth: 1280,
    innerHeight: 800,
    addEventListener(name, cb) { (listeners[name] ||= []).push(cb) },
    removeEventListener(name, cb) { listeners[name] = (listeners[name] || []).filter((item) => item !== cb) },
    dispatchEvent(name) { for (const cb of (listeners[name] || [])) cb({ type: name }) },
    TokiLifeGuide: null,
  }
  const context = vm.createContext({
    window,
    document,
    console,
    fetch: (url, opts) => route(url, opts),
    FormData,
    File,
    Blob: globalThis.Blob,
    Headers: globalThis.Headers,
    Request: globalThis.Request,
    Response: globalThis.Response,
    URL,
    URLSearchParams,
    crypto: webcrypto,
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    Uint8Array,
    ArrayBuffer,
    TextEncoder,
    TextDecoder,
    AbortController: globalThis.AbortController,
    AbortSignal: globalThis.AbortSignal,
    DOMException: globalThis.DOMException,
    Event: globalThis.Event,
  })
  vm.runInContext(guideSource, context)
  window.TokiLifeGuide = context.TokiLifeGuide
  vm.runInContext(instrumented, context)
  const app = window.__TL_TEST__
  if (!app) throw new Error('console app test hook was not installed')
  // Mirrors init(): static buttons (modal cancel/ok/close, guide, tour) are bound before boot.
  app.bindStaticEvents()
  return { app, nodes, listeners, window, context, document, staticDir }
}

export function jsonResponse(status, data, headers = {}) {
  return new Response(JSON.stringify(data), { status, headers })
}