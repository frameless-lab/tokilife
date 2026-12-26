// V12-CV2-S1: 控制台 V2 骨架（S1-A）、双主题视觉（S1-B）、系统设置四卡（S1-C）。
// Exercises the real embedded static shell + app.js in the shared Node VM harness.
import assert from 'node:assert/strict'
import { File } from 'node:buffer'
import { createHash } from 'node:crypto'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import { jsonResponse, loadConsoleApp, makeElement } from './ux01-console-harness.js'

const repoRoot = path.resolve(import.meta.dirname, '../../..')
const staticDir = path.join(repoRoot, 'internal/manage/webui/static')
const read = (name) => fs.readFileSync(path.join(staticDir, name), 'utf8')

const chars = [
  { character_id: 'c1', display_name: '阿渔', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai' },
  { character_id: 'c2', display_name: '小满', album_id: 'a2', mode: 'standalone', timezone: 'America/Los_Angeles' },
]

async function waitUntil(cond, message = 'condition not met', timeoutMs = 1500) {
  const start = Date.now()
  while (!cond()) {
    if (Date.now() - start > timeoutMs) throw new Error('waitUntil timeout: ' + message)
    await new Promise((resolve) => setTimeout(resolve, 5))
  }
}

function makeBackend(overrides = {}) {
  const calls = []
  const state = {
    chars,
    settings: {
      ok: true,
      api_key: { configured: false, source: 'none', masked: '' },
      reference_pack: { ready: false, path: '', missing_dirs: [] },
      directories: {},
    },
    refpack: { ok: true, status: 'idle', references_ready: false, downloaded_bytes: 0, total_bytes: 0, progress: 0, target_dir: '/data/references' },
    downloadResponse: null,
    importResponse: null,
    ...overrides,
  }
  const route = async (url, opts = {}) => {
    const method = opts.method || 'GET'
    calls.push({ url, method, opts })
    if (typeof state.custom === 'function') {
      const hit = await state.custom(url, opts, state)
      if (hit) return hit
    }
    if (url === '/manage/api/me') {
      return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: state.chars })
    }
    if (url === '/manage/api/settings' && method === 'GET') {
      return jsonResponse(200, state.settings)
    }
    if (url === '/manage/api/legacy-album/probe') {
      return jsonResponse(200, { ok: true, has_importable: false, plans: [] })
    }
    if (url.startsWith('/manage/api/authorization/status')) {
      return jsonResponse(200, {
        ok: true, instance_id: 'harness', space_id: 'space-local', scope: 'read', read_only: true,
        albums: [], album_id: '', host_state: 'unbound', action: '', can_confirm: false, message: '',
      })
    }
    if (/^\/manage\/api\/albums\/[^/]+\/photos\/search$/.test(url) && method === 'POST') {
      return jsonResponse(200, { ok: true, data: { match: 'exact', items: [], visible_count: 0, next_cursor: '' } })
    }
    if (url === '/manage/studio-api/api/studio/refpack/status') {
      const payload = typeof state.refpack === 'function' ? state.refpack() : state.refpack
      return jsonResponse(200, payload)
    }
    if (url === '/manage/studio-api/api/studio/refpack/download' && method === 'POST') {
      return jsonResponse(200, typeof state.downloadResponse === 'function' ? state.downloadResponse() : (state.downloadResponse || { ok: false, error: 'no download response' }))
    }
    if (url === '/manage/studio-api/api/studio/refpack/import' && method === 'POST') {
      return jsonResponse(200, typeof state.importResponse === 'function' ? state.importResponse() : (state.importResponse || { ok: false, error: 'no import response' }))
    }
    const albumGet = url.match(/^\/manage\/api\/characters\/([^/]+)\/album(\?|$)/)
    if (albumGet && method === 'GET') {
      const cid = decodeURIComponent(albumGet[1])
      const c = (state.chars || chars).find((x) => x.character_id === cid) || {}
      const tz = state.detailTz && cid in state.detailTz ? state.detailTz[cid] : (c.timezone || 'Asia/Shanghai')
      return jsonResponse(200, {
        data: {
          character_id: cid, album_id: c.album_id || '', mode: 'standalone', timezone: tz,
          revision: 1, configured: {}, effective: {}, presets: [],
          usage: state.usage || { day: '2026-12-20', generation_count: 0, share_windows: { daily: { used: 0, limit: 3, window_minutes: 1440 } } },
        },
      }, { ETag: '"1"' })
    }
    throw new Error('Unexpected route: ' + method + ' ' + url)
  }
  return { route, calls, state }
}

// ---------------------------------------------------------------------------
// S1-A / S1-B: static shell & visual contract
// ---------------------------------------------------------------------------

test('console v2 S1-A: single header, 5 nav entries in master order, system view, no iframe', () => {
  const html = read('index.html')
  assert.equal((html.match(/<header/g) || []).length, 1, 'exactly one <header>')
  assert.equal((html.match(/id="appTop"/g) || []).length, 1)
  assert.ok(!/<iframe/i.test(html), 'no iframe')
  const order = ['albums', 'studio', 'access', 'settings', 'system'].map((nav) => html.indexOf(`data-nav="${nav}"`))
  assert.ok(order.every((idx) => idx > 0), 'all five nav entries exist')
  assert.deepEqual(order, [...order].sort((a, b) => a - b), 'nav order: 角色管理 → 生图工坊 → 聊天接入 → 相册策略 → 系统设置')
  const primaryEnd = html.indexOf('id="primaryNav"')
  const footIdx = html.indexOf('side-foot')
  assert.ok(html.indexOf('data-nav="system"') > footIdx && footIdx > primaryEnd, '系统设置 in sidebar footer, below primary nav')
  for (const label of ['角色管理', '生图工坊', '聊天接入', '相册策略', '系统设置']) {
    assert.ok(html.includes(label), `nav label ${label}`)
  }
  assert.ok(!html.includes('data-nav="albums" aria-current="page" title="角色相册"'))
  assert.ok(html.includes('id="view-system"'))
  assert.ok(html.includes('id="sidebarToggleBtn"'))
  assert.ok(html.includes('id="crumbCurrent"') && html.includes('id="crumbTrail"'))
  assert.ok(html.includes('data-tour="nav-albums"') && html.includes('data-tour="nav-settings"'))
  // Online status must not hardcode verified before any real response.
  const statusAt = html.indexOf('id="authStatusBtn"')
  const statusChunk = html.slice(statusAt, statusAt + 260)
  assert.ok(statusChunk.includes('正在检查'))
  assert.ok(!statusChunk.includes('is-verified'))
  // Static fallback is light; theme.js default when no preference is dark.
  assert.ok(/<html[^>]*data-theme="light"/.test(html))
  const themeJS = read('theme.js')
  for (const token of ['feiyu-studio-theme', 'studio-theme-change', 'data-theme-choice', '?? "dark"', 'dataset.theme']) {
    assert.ok(themeJS.includes(token), `theme.js keeps ${token}`)
  }
  // Guide step 4 now leads to system settings.
  const guideJS = read('guide.js')
  assert.ok(guideJS.includes('去系统设置'))
  assert.ok(!guideJS.includes('去设置与用量'))
})

test('console v2 S1-B: prototype tokens, layout sizes and per-view max widths', () => {
  const css = read('styles.css')
  const lightBlock = css.slice(css.indexOf(':root {'), css.indexOf(':root[data-theme="dark"] {'))
  const darkStart = css.indexOf(':root[data-theme="dark"] {')
  const darkBlock = css.slice(darkStart, css.indexOf('}', darkStart))
  for (const token of ['--bg: #F5F5F7', '--side: #EFEFF2', '--panel: #FFFFFF', '--soft: #EAEAEF', '--primary: #27272A', '--base: var(--bg)', '--action: var(--primary)']) {
    assert.ok(lightBlock.includes(token), `light token ${token}`)
  }
  for (const token of ['--bg: #1E1E22', '--side: #18181B', '--panel: #26262B', '--soft: #2E2E34', '--primary: #E4E4E7']) {
    assert.ok(darkBlock.includes(token), `dark token ${token}`)
  }
  assert.ok(css.includes('--side-width: 200px'))
  assert.ok(css.includes('--top-height: 48px'))
  assert.ok(css.includes('--page-pad-x: 32px'))
  assert.ok(/h1\s*\{\s*font-size:\s*20px/.test(css))
  assert.ok(/h2\s*\{\s*font-size:\s*15px/.test(css))
  assert.ok(/font:\s*13px\/1\.55/.test(css))
  assert.ok(/\.hint\s*\{\s*font-size:\s*12px/.test(css))
  assert.ok(/\.card-bd\s*\{\s*padding:\s*16px 20px/.test(css))
  assert.ok(/\.btn\s*\{[^}]*height:\s*34px/s.test(css))
  assert.ok(/\.studio-toolbar\s*\{[^}]*height:\s*44px/s.test(css))
  assert.ok(/\.view\[data-view="albums"\]\s*\{\s*max-width:\s*1280px/.test(css))
  assert.ok(/\.view\[data-view="access"\]\s*\{\s*max-width:\s*1120px/.test(css))
  assert.ok(/\.view\[data-view="settings"\],\s*\.view\[data-view="system"\]\s*\{\s*max-width:\s*920px/.test(css))
  assert.ok(/\.view\[data-view="studio"\]\s*\{\s*max-width:\s*none/.test(css))
  assert.ok(!css.includes('[data-theme] .studio'), 'no separate studio theme scope')
  // 返修 1：桌面端折叠为完全收起（不再保留 64px 图标栏），正文左距回到 32px。
  assert.ok(!css.includes('--side-rail'), 'no 64px icon rail token')
  assert.ok(/body\.side-collapsed \.side\s*\{[^}]*width:\s*0;/s.test(css), 'collapsed sidebar shrinks to 0 width')
  assert.ok(/body\.side-collapsed \.side\s*\{[^}]*visibility:\s*hidden;/s.test(css), 'collapsed sidebar fully hidden')
  assert.ok(/body\.side-collapsed \.workspace\s*\{\s*margin-left:\s*0;\s*\}/.test(css), 'collapsed workspace left margin 0')
  // 返修 1：390px 窄屏工坊工具条允许换行，不裁切、不横向滚动。
  const narrowStart = css.indexOf('@media (max-width: 640px)')
  assert.ok(narrowStart > 0, 'narrow studio toolbar media query exists')
  const narrowBlock = css.slice(narrowStart)
  assert.ok(/\.studio-toolbar\s*\{[^}]*height:\s*auto;[^}]*flex-wrap:\s*wrap;[^}]*overflow:\s*visible;/s.test(narrowBlock), 'narrow studio toolbar wraps instead of clipping')
  assert.ok(/\.studio-toolbar select\s*\{[^}]*flex:\s*1 1 100%;/s.test(narrowBlock), 'album select takes its own row on narrow screens')
  assert.ok(/\.studio-toolbar \.btn\s*\{[^}]*flex:\s*1 1 0;/s.test(narrowBlock), 'toolbar buttons share a full-width row')
})

test('console v2 S1-A: online status follows real connection results (no hardcoded online)', async () => {
  const offline = makeBackend({ custom: async () => { throw new Error('connection refused') } })
  const off = loadConsoleApp({ route: offline.route })
  await off.app.bootConsole()
  assert.equal(off.app.state.online, false)
  assert.equal(off.nodes.get('authStatusLabel').textContent, '未连接')
  assert.ok(off.nodes.get('authStatusBtn').classList.contains('is-unverified'))
  assert.ok(!off.nodes.get('authStatusBtn').classList.contains('is-verified'))

  const online = makeBackend()
  const on = loadConsoleApp({ route: online.route })
  await on.app.bootConsole()
  assert.equal(on.app.state.online, true)
  assert.equal(on.nodes.get('authStatusLabel').textContent, '已连接')
  assert.ok(on.nodes.get('authStatusBtn').classList.contains('is-verified'))
})

test('console v2 S1-A: desktop sidebar toggle collapses fully (persisted), mobile toggle uses drawer', async () => {
  const backend = makeBackend()
  const first = loadConsoleApp({ route: backend.route })
  await first.app.bootConsole()
  first.app.initSidebar()
  assert.equal(first.document.body.classList.contains('side-collapsed'), false)
  assert.equal(first.nodes.get('sidebarToggleBtn').getAttribute('aria-expanded'), 'true')
  first.app.toggleSidebar()
  assert.equal(first.document.body.classList.contains('side-collapsed'), true, 'desktop toggle adds side-collapsed')
  assert.equal(first.window.localStorage.getItem('tokilife:console-sidebar:v1'), 'collapsed')
  assert.equal(first.nodes.get('sidebarToggleBtn').getAttribute('aria-expanded'), 'false')
  // 刷新后恢复折叠；再点一次还原展开。
  const restored = loadConsoleApp({ route: backend.route, storage: { 'tokilife:console-sidebar:v1': 'collapsed' } })
  await restored.app.bootConsole()
  restored.app.initSidebar()
  assert.equal(restored.document.body.classList.contains('side-collapsed'), true, 'collapsed state restored from storage')
  assert.equal(restored.nodes.get('sidebarToggleBtn').getAttribute('aria-expanded'), 'false')
  restored.app.toggleSidebar()
  assert.equal(restored.document.body.classList.contains('side-collapsed'), false)
  assert.equal(restored.window.localStorage.getItem('tokilife:console-sidebar:v1'), 'expanded')
  // 窄屏：matchMedia 命中 ≤800px → 走 side-open 抽屉，不新增桌面折叠状态。
  const mobile = loadConsoleApp({ route: backend.route })
  mobile.window.matchMedia = (q) => ({ matches: /max-width:\s*800px/.test(q), addEventListener() {} })
  await mobile.app.bootConsole()
  mobile.app.toggleSidebar()
  assert.equal(mobile.document.body.classList.contains('side-open'), true, 'mobile opens drawer')
  assert.equal(mobile.document.body.classList.contains('side-collapsed'), false)
  mobile.app.toggleSidebar()
  assert.equal(mobile.document.body.classList.contains('side-open'), false)
  // 返修 1：侧栏完全收起后，导览对隐藏/视口外目标不再画高亮框，退化为居中展示。
  const appJS = read('app.js')
  assert.ok(/cs\.visibility !== "hidden"/.test(appJS), 'tour positioning skips visibility:hidden targets')
  assert.ok(/const inViewport = r\.right > 0/.test(appJS), 'tour positioning skips off-screen targets')
  assert.ok(/if \(visible && r\.width > 0 && r\.height > 0 && inViewport\) rect = r;/.test(appJS), 'hidden target falls back to centered tour popover')
})

test('console v2 S1-A: studio toolbar targets an explicitly selected album; no default same-name/first album; no remount', async () => {
  const backend = makeBackend()
  const { app, nodes } = loadConsoleApp({ route: backend.route })
  await app.bootConsole()
  // Canvas already mounted stub: renderStudio must not recreate it or reset it.
  const canvas = makeElement('studioCanvas')
  canvas._innerHTML = '<div class="draft-canvas">draft</div>'
  nodes.set('studioCanvas', canvas)
  app.state.studio.canvas = { refreshSettings: async () => {} }
  app.switchNav('studio')
  app.state.selectedAlbumId = ''
  app.renderStudio()
  const host = nodes.get('studioToolbarHost')
  assert.ok(host.innerHTML.includes('未选择相册'))
  assert.ok(!/value="a1"[^>]*selected/.test(host.innerHTML), 'no album is default-selected by name or order')
  assert.equal(nodes.get('studioCanvas'), canvas)
  assert.equal(nodes.get('studioCanvas').innerHTML, '<div class="draft-canvas">draft</div>')
  // Saving without an explicitly selected album is blocked (no studio PUT/POST).
  const before = backend.calls.length
  await app.saveStudioOutputToAlbum({ url: '/media/x.png', prompt: 'p' })
  assert.equal(backend.calls.length, before, 'no API call without selected album')
  assert.ok(app.state.studio.saveError.includes('选中一个角色相册'))
  // Switching pages back and forth keeps the same mounted canvas node and content.
  app.switchNav('albums')
  app.state.selectedAlbumId = 'a1'
  app.switchNav('studio')
  assert.equal(nodes.get('studioCanvas'), canvas)
  assert.equal(nodes.get('studioCanvas').innerHTML, '<div class="draft-canvas">draft</div>')
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('阿渔'))
  const appJS = read('app.js')
  assert.ok(!appJS.includes('<iframe'), 'app.js must not use an iframe for studio')
})

// ---------------------------------------------------------------------------
// S1-C 通用与时区
// ---------------------------------------------------------------------------

test('S1-C timezone: localStorage preference is per-space, validates IANA, removes on auto, reports storage failures', () => {
  const keyA = 'tokilife:album-tz:v1:space-a'
  const a = loadConsoleApp({ route: makeBackend().route, spaceId: 'space-a', storage: { [keyA]: JSON.stringify({ mode: 'manual', timezone: 'Asia/Tokyo' }) } })
  const prefA = a.app.readTzPreference()
  assert.equal(prefA.mode, 'manual')
  assert.equal(prefA.timezone, 'Asia/Tokyo')
  assert.equal(prefA.error, '')
  const b = loadConsoleApp({ route: makeBackend().route, spaceId: 'space-b', storage: { [keyA]: JSON.stringify({ mode: 'manual', timezone: 'Asia/Tokyo' }) } })
  assert.equal(b.app.readTzPreference().mode, 'auto', 'preference is isolated per space')
  assert.equal(b.window.localStorage.getItem(keyA) !== null, true)

  // write manual -> persisted; write auto -> removed; invalid rejected.
  const w = a.app.writeTzPreference('manual', 'Europe/Paris')
  assert.equal(w.ok, true)
  assert.deepEqual(JSON.parse(a.window.localStorage.getItem(keyA)), { mode: 'manual', timezone: 'Europe/Paris' })
  const auto = a.app.writeTzPreference('auto', '')
  assert.equal(auto.ok, true)
  assert.equal(a.window.localStorage.getItem(keyA), null)
  assert.equal(a.app.writeTzPreference('manual', 'Not/AZone').ok, false)
  assert.equal(a.app.readTzPreference().mode, 'auto')

  // Invalid stored value is ignored with a clear message (not silently used, not rewritten).
  const bad = loadConsoleApp({ route: makeBackend().route, spaceId: 'space-a', storage: { [keyA]: '{"mode":"manual","timezone":"Mars/Olympus"}' } })
  const badPref = bad.app.readTzPreference()
  assert.equal(badPref.mode, 'auto')
  assert.ok(badPref.error.includes('无效'))
  assert.equal(bad.window.localStorage.getItem(keyA), '{"mode":"manual","timezone":"Mars/Olympus"}')

  // Storage unavailable: explicit notice, manual choice for this time still works via draft.
  const blocked = loadConsoleApp({ route: makeBackend().route, spaceId: 'space-a', storage: 'unavailable' })
  const blockedPref = blocked.app.readTzPreference()
  assert.equal(blockedPref.unavailable, true)
  assert.ok(blockedPref.error.includes('本地存储不可用'))
  assert.equal(blocked.app.writeTzPreference('manual', 'Asia/Tokyo').ok, false)
})

test('S1-C timezone: create-album modal has NO timezone controls; submit reads the system default (auto + manual override)', async () => {
  const html = read('index.html')
  const modalHtml = html.slice(html.indexOf('id="createAlbumModal"'), html.indexOf('id="importPhotoModal"'))
  assert.ok(!/createAlbumTz/i.test(html), 'no create-modal timezone ids/names in index.html')
  assert.ok(!/createAlbumTimezone/.test(html), 'no timezone select in the create modal')
  assert.ok(!/name="createAlbumTzMode"/.test(html), 'no auto/manual timezone radios in the create modal')
  assert.ok(!/时区/.test(modalHtml), 'create-album modal contains no timezone field or hint at all')
  const appJS = read('app.js')
  assert.ok(!appJS.includes('createAlbumTzMode') && !appJS.includes('createAlbumTimezone'), 'no modal timezone bindings remain in app.js')
  assert.ok(!/create\.tz/i.test(appJS), 'create draft carries no timezone state')

  const requests = []
  const backend = makeBackend({
    custom: async (url, opts) => {
      if (url === '/manage/api/characters' && opts.method === 'POST') {
        requests.push({ kind: 'char', body: JSON.parse(opts.body) })
        return jsonResponse(200, { ok: true, data: { character_id: 'c-new' } })
      }
      if (/^\/manage\/api\/characters\/c-new\/album$/.test(url) && opts.method === 'PUT') {
        requests.push({ kind: 'album', body: JSON.parse(opts.body) })
        return jsonResponse(200, { ok: true })
      }
      return null
    },
  })
  const albumsPosted = () => requests.filter((r) => r.kind === 'album').map((r) => r.body)
  const detected = Intl.DateTimeFormat().resolvedOptions().timeZone
  assert.ok(detected, 'host Intl reports an IANA timezone')
  const keyA = 'tokilife:album-tz:v1:space-a'
  const { app, nodes, window } = loadConsoleApp({ route: backend.route, spaceId: 'space-a' })
  await app.bootConsole()

  // 1) 自动：没有保存偏好 → 新建读取本机 IANA 时区。
  app.openCreateAlbumModal()
  assert.deepEqual(Object.keys(app.state.create).sort(), ['busy', 'error', 'existing', 'mode', 'name'], 'create draft has no timezone fields')
  app.state.create.name = '自动新建'
  app.state.create.mode = 'standalone'
  await app.submitCreateAlbum()
  assert.equal(albumsPosted().length, 1)
  assert.deepEqual(requests.find((r) => r.kind === 'char').body, { display_name: '自动新建' })
  assert.deepEqual(albumsPosted()[0], { mode: 'standalone', timezone: detected, sharing: { enabled: false } })
  assert.equal(app.state.create.error, '')

  // 2) 手动覆盖：在「系统设置 → 通用与时区」保存手动偏好后，新建直接读取该系统设置。
  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)
  app.state.system.tzMode = 'manual'
  app.state.system.tzManual = 'Europe/Berlin'
  app.renderSystem()
  nodes.get('sysTzSaveBtn').onclick()
  assert.deepEqual(JSON.parse(window.localStorage.getItem(keyA)), { mode: 'manual', timezone: 'Europe/Berlin' })
  app.openCreateAlbumModal()
  app.state.create.name = '手动新建'
  await app.submitCreateAlbum()
  assert.equal(albumsPosted().length, 2)
  assert.equal(albumsPosted()[1].timezone, 'Europe/Berlin', 'manual system default overrides the detected timezone')
  assert.equal(albumsPosted()[1].mode, 'standalone')

  // 3) 系统设置切回自动（移除手动偏好）→ 新建恢复本机识别时区。
  app.state.system.tzMode = 'auto'
  app.renderSystem()
  nodes.get('sysTzSaveBtn').onclick()
  assert.equal(window.localStorage.getItem(keyA), null)
  app.openCreateAlbumModal()
  app.state.create.name = '恢复自动新建'
  await app.submitCreateAlbum()
  assert.equal(albumsPosted().length, 3)
  assert.equal(albumsPosted()[2].timezone, detected)

  // 4) 已存偏好无效：忽略并回退自动识别，不提交无效值、不改写原存储。
  const bad = loadConsoleApp({ route: backend.route, spaceId: 'space-a', storage: { [keyA]: '{"mode":"manual","timezone":"Mars/Olympus"}' } })
  await bad.app.bootConsole()
  bad.app.openCreateAlbumModal()
  bad.app.state.create.name = '无效偏好新建'
  await bad.app.submitCreateAlbum()
  assert.equal(albumsPosted().length, 4)
  assert.equal(albumsPosted()[3].timezone, detected)
  assert.equal(bad.window.localStorage.getItem(keyA), '{"mode":"manual","timezone":"Mars/Olympus"}')

  // 5) 自动识别失败且无手动偏好：阻断提交，绝不提交空时区，并提示到系统设置手动选择。
  const noDetect = loadConsoleApp({ route: backend.route, spaceId: 'space-a' })
  await noDetect.app.bootConsole()
  noDetect.app.openCreateAlbumModal()
  noDetect.app.state.create.name = '无法识别'
  const realIntl = noDetect.context.Intl
  noDetect.context.Intl = { DateTimeFormat: function () { throw new Error('Intl unavailable') } }
  try {
    await noDetect.app.submitCreateAlbum()
  } finally {
    noDetect.context.Intl = realIntl
  }
  assert.equal(albumsPosted().length, 4, 'no album PUT with empty/guessed timezone')
  assert.equal(noDetect.app.state.create.busy, false)
  assert.ok(noDetect.app.state.create.error.includes('时区'))
  assert.ok(noDetect.app.state.create.error.includes('系统设置'))
  assert.ok(!noDetect.nodes.get('createAlbumError').classList.contains('hidden'))

  // 6) 本地存储不可用：仍按自动识别的本机时区新建，不崩溃、不提交空值。
  const blocked = loadConsoleApp({ route: backend.route, spaceId: 'space-a', storage: 'unavailable' })
  await blocked.app.bootConsole()
  blocked.app.openCreateAlbumModal()
  blocked.app.state.create.name = '存储不可用新建'
  await blocked.app.submitCreateAlbum()
  assert.equal(albumsPosted().length, 5)
  assert.equal(albumsPosted()[4].timezone, detected)
})

test('S1-C R04: usage day is computed from each album timezone (formatToParts), switching albums does not carry the previous date', async () => {
  const backend = makeBackend()
  const { app, nodes } = loadConsoleApp({ route: backend.route })
  await app.bootConsole()
  const daySH = app.dateStringInTimeZone('Asia/Shanghai')
  assert.match(daySH, /^\d{4}-\d{2}-\d{2}$/)
  assert.equal(app.dateStringInTimeZone('Asia/Shanghai'), daySH)
  // Different timezones on either side of the date line can differ; the helper must keep formatToParts semantics.
  const expectedTokyo = new Intl.DateTimeFormat('en-US', { timeZone: 'Asia/Tokyo', year: 'numeric', month: '2-digit', day: '2-digit' }).formatToParts(new Date())
    .filter((p) => p.type !== 'literal').reduce((acc, p) => ({ ...acc, [p.type]: p.value }), {})
  assert.equal(app.dateStringInTimeZone('Asia/Tokyo'), `${expectedTokyo.year}-${expectedTokyo.month}-${expectedTokyo.day}`)

  const album1 = app.state.albums.find((a) => a.albumId === 'a1')
  const album2 = app.state.albums.find((a) => a.albumId === 'a2')
  const callsBefore = backend.calls.length
  await app.loadPolicy('a1')
  await waitUntil(() => !app.state.policy.loading)
  const day1 = app.state.policy.day
  assert.equal(day1, app.dateStringInTimeZone('Asia/Shanghai'))
  const req1 = backend.calls.slice(callsBefore).map((c) => c.url).find((u) => u.includes('/characters/c1/album?'))
  assert.ok(req1.includes(`day=${encodeURIComponent(day1)}`))

  await app.loadAlbumDetail(album1)
  const reqDetail1 = backend.calls.slice(callsBefore).map((c) => c.url).filter((u) => u.includes('/characters/c1/album?')).pop()
  assert.ok(reqDetail1.includes(`day=${encodeURIComponent(day1)}`))

  await app.loadPolicy('a2')
  await waitUntil(() => !app.state.policy.loading)
  const day2 = app.state.policy.day
  assert.equal(day2, app.dateStringInTimeZone('America/Los_Angeles'))
  const req2 = backend.calls.slice(callsBefore).map((c) => c.url).find((u) => u.includes('/characters/c2/album?'))
  assert.ok(req2.includes(`day=${encodeURIComponent(day2)}`), 'second album uses its own timezone date')
  if (day1 !== day2) assert.notEqual(app.state.policy.day, day1, 'previous album day is not carried over')

  // R01 detail timezone wins over the list timezone: a differing computed day triggers one re-read.
  const backend2 = makeBackend({ detailTz: { c2: 'Pacific/Kiritimati' } })
  backend2.state.chars = chars.map((c) => c.character_id === 'c2' ? { ...c, timezone: '' } : c)
  const h2 = loadConsoleApp({ route: backend2.route })
  await h2.app.bootConsole()
  const before = backend2.calls.length
  await h2.app.loadAlbumDetail(h2.app.state.albums.find((a) => a.albumId === 'a2'))
  const urls = backend2.calls.slice(before).map((c) => c.url).filter((u) => u.includes('/characters/c2/album?'))
  assert.ok(urls.length >= 1)
  const want = h2.app.dateStringInTimeZone('Pacific/Kiritimati')
  assert.ok(urls[urls.length - 1].includes(`day=${encodeURIComponent(want)}`), 're-read uses R01 detail timezone')
  assert.equal(album2.timezone, 'America/Los_Angeles')
})

// ---------------------------------------------------------------------------
// S1-C 系统设置四卡
// ---------------------------------------------------------------------------

test('S1-C system page: settings page loses Key card; system page has four cards, engine note, read-only advanced default URL, placeholder logs', async () => {
  const backend = makeBackend({
    settings: {
      ok: true,
      api_key: { configured: true, source: 'local_file', masked: 'sk-****1234' },
      reference_pack: { ready: true, path: '/data/references', missing_dirs: [] },
      directories: { data_dir: '/data', settings_file: '/data/settings.json', assets_root: '/data/assets', characters_dir: '/data/assets/characters', scenes_dir: '/data/assets/scenes', whitebox_dir: '/data/assets/whitebox', outfits_dir: '/data/assets/outfits' },
    },
    refpack: { ok: true, status: 'ready', references_ready: true, downloaded_bytes: 54, total_bytes: 54, progress: 100, target_dir: '/data/references' },
  })
  const { app, nodes } = loadConsoleApp({ route: backend.route })
  await app.bootConsole()
  app.switchNav('settings')
  await waitUntil(() => !app.state.policy.loading)
  const settingsHTML = nodes.get('view-settings').innerHTML
  assert.ok(!settingsHTML.includes('id="apiKeyInput"'), 'API key form moved out of settings')
  assert.ok(!settingsHTML.includes('id="apiKeySaveBtn"'))
  assert.ok(settingsHTML.includes('相册概览与今日用量'))

  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading, 'refpack status loaded')
  const html = nodes.get('view-system').innerHTML
  for (const heading of ['通用与时区', '生图服务', '工坊高清参考包', '外观与诊断']) {
    assert.ok(html.includes(heading), `system card ${heading}`)
  }
  assert.ok(html.includes('火山方舟（Seedream）'))
  assert.ok(html.includes('当前仅支持火山方舟；ComfyUI 与第三方生图插件将在后续版本支持'))
  assert.ok(html.includes('https://ark.cn-beijing.volces.com/api/v3/images/generations'))
  const adv = html.match(/<details class="sys-details" id="sysServiceAdvanced"[^>]*>/)
  assert.ok(adv && !adv[0].includes(' open'), 'advanced options collapsed by default')
  assert.ok(html.includes('日志文件管理功能暂未开放') && html.includes('<fieldset class="sys-log-fieldset" disabled>'))
  assert.ok(!html.includes('返回设置与用量'))
  assert.ok(html.includes('网页本地保存'))
  assert.ok(html.includes('已完整就绪 · 54 / 54'))
  assert.ok(!html.includes('首次下载'))
  assert.ok(html.includes('/data/references'))
  // 54 张原图经 SHA-256 校验才就绪：状态 ready 但 references_ready=false 不能显示就绪
  backend.state.refpack = { ok: true, status: 'ready', references_ready: false, downloaded_bytes: 54, total_bytes: 54, progress: 100, target_dir: '/data/references', outfits_imported: 18, scenes_imported: 24, whitebox_imported: 12 }
  await app.loadRefPackStatus()
  const badHTML = nodes.get('view-system').innerHTML
  assert.ok(!badHTML.includes('已完整就绪'))
  assert.ok(badHTML.includes('校验未通过'))
  assert.ok(badHTML.includes('SHA-256') || badHTML.includes('校验未通过'))
})

const headerOf = (headers, name) => {
  if (!headers) return ''
  if (typeof headers.get === 'function') return headers.get(name) || ''
  return headers[name] || ''
}

test('S1-C API key: masked/source only, key never in URL/localStorage/toast; save/test/clear do not auto-save or generate', async () => {
  const rawKey = 'sk-raw-secret-1234'
  const requests = []
  const backend = makeBackend({
    custom: async (url, opts) => {
      if (url === '/manage/api/settings/api-key' && opts.method === 'PUT') {
        requests.push({ url, method: opts.method, body: JSON.parse(opts.body), csrf: headerOf(opts.headers, 'X-Tokilife-CSRF') })
        return jsonResponse(200, { ok: true, api_key: { configured: true, source: 'local_file', masked: 'sk-****1234' } })
      }
      if (url === '/manage/api/settings/api-key' && opts.method === 'DELETE') {
        requests.push({ url, method: opts.method })
        return jsonResponse(200, { ok: true, api_key: { configured: true, source: 'env', masked: 'sk-****9999' } })
      }
      if (url === '/manage/api/settings/api-key/test' && opts.method === 'POST') {
        requests.push({ url, method: opts.method, body: JSON.parse(opts.body), csrf: headerOf(opts.headers, 'X-Tokilife-CSRF') })
        return jsonResponse(200, { ok: true, masked: 'sk-****1234', message: '探测请求成功' })
      }
      return null
    },
  })
  const { app, nodes, window } = loadConsoleApp({ route: backend.route, spaceId: 'space-a' })
  await app.bootConsole()
  let canvasRefreshed = 0
  app.state.studio.canvas = { refreshSettings: async () => { canvasRefreshed += 1 } }
  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)
  app.state.settings.keyDraft = rawKey
  await app.testApiKey()
  const testReq = requests.find((r) => r.url.endsWith('/test'))
  assert.ok(testReq && !testReq.url.includes(rawKey), 'test key not in URL')
  assert.equal(testReq.body.api_key, rawKey, 'draft key only sent in POST body')
  assert.ok(testReq.csrf, 'CSRF header on key test')
  assert.equal(requests.filter((r) => r.method === 'PUT').length, 0, 'test does not auto-save')
  assert.ok(nodes.get('view-system').innerHTML.includes('连接测试通过'))

  await app.saveApiKey()
  const putReq = requests.find((r) => r.method === 'PUT')
  assert.ok(putReq && !putReq.url.includes(rawKey), 'save key not in URL')
  assert.equal(putReq.body.api_key, rawKey)
  assert.ok(putReq.csrf, 'CSRF header on key save')
  assert.equal(putReq.body.prompt, undefined, 'no generation submitted')
  assert.ok(canvasRefreshed >= 1, 'mounted canvas refreshed after save')
  assert.ok(app.state.settings.keyMessage.includes('sk-****1234'))
  assert.ok(!app.state.settings.keyMessage.includes(rawKey))
  assert.ok(!nodes.get('toast').textContent.includes(rawKey))
  assert.equal(JSON.stringify(window.localStorage.dump()).includes(rawKey), false, 'key never written to localStorage')

  await app.clearApiKey()
  const delReq = requests.find((r) => r.method === 'DELETE')
  assert.ok(delReq)
  assert.ok(app.state.settings.keyMessage.includes('环境变量'))
  assert.ok(app.state.settings.keyMessage.includes('sk-****9999'))
  assert.equal(JSON.stringify(window.localStorage.dump()).includes(rawKey), false)
})

test('S1-C refpack: no download history shows honest idle state; zero progress download, polling completes, refresh settings + mounted canvas, no remount', async () => {
  let statusPayload = { ok: true, status: 'idle', references_ready: false, downloaded_bytes: 0, total_bytes: 0, progress: 0 }
  let postDownload = 0
  const backend = makeBackend({
    refpack: () => statusPayload,
    downloadResponse: () => {
      postDownload += 1
      statusPayload = { ok: true, status: 'downloading', references_ready: false, downloaded_bytes: 0, total_bytes: 5000, progress: 0 }
      return statusPayload
    },
  })
  const { app, nodes, window } = loadConsoleApp({ route: backend.route })
  await app.bootConsole()
  const canvas = makeElement('studioCanvas')
  canvas._innerHTML = '<div>draft</div>'
  nodes.set('studioCanvas', canvas)
  let refreshed = 0
  app.state.studio.canvas = { refreshSettings: async () => { refreshed += 1 } }
  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)
  let html = nodes.get('view-system').innerHTML
  assert.ok(html.includes('尚未下载'))
  assert.ok(!html.includes('id="refPackProgress"'), 'no progress bar without an operation')
  assert.ok(!html.includes('首次下载'))

  await app.startRefPackDownload()
  assert.equal(postDownload, 1)
  assert.ok(app.state.system.refpackPollTimer, 'polling starts only during the operation')
  html = nodes.get('view-system').innerHTML
  assert.ok(html.includes('id="refPackProgressFill" style="width:0%"'), 'real 0% progress, not fabricated')
  assert.ok(html.includes('正在下载… 0 B / 4.9 KB · 0%') || html.includes('正在下载… 0 B'))

  // Duplicate requests are prevented while busy.
  app.state.system.refpackBusy = 'download'
  await app.startRefPackDownload()
  assert.equal(postDownload, 1, 'duplicate download blocked')
  app.state.system.refpackBusy = ''

  // Completion poll: ready + references_ready=true.
  statusPayload = { ok: true, status: 'ready', references_ready: true, downloaded_bytes: 5000, total_bytes: 5000, progress: 100 }
  const settingsCallsBefore = backend.calls.filter((c) => c.url === '/manage/api/settings').length
  await app.pollRefPackStatus()
  assert.equal(app.state.system.refpackPollTimer, 0, 'polling stops once settled')
  assert.equal(app.state.system.refpack.status, 'ready')
  assert.ok(app.state.system.refpackMessage.includes('54 / 54'))
  assert.ok(backend.calls.filter((c) => c.url === '/manage/api/settings').length > settingsCallsBefore, 'settings refreshed after completion')
  assert.ok(refreshed >= 1, 'mounted canvas refreshSettings called')
  assert.equal(nodes.get('studioCanvas'), canvas)
  assert.equal(nodes.get('studioCanvas').innerHTML, '<div>draft</div>', 'studio draft not lost')
  assert.ok(nodes.get('view-system').innerHTML.includes('已完整就绪 · 54 / 54'))
})

test('S1-C refpack: failure + retry, local zip import uses server counts only, non-zip rejected, leaving page stops polling', async () => {
  let statusPayload = { ok: true, status: 'error', references_ready: false, error: 'download failed', downloaded_bytes: 0, total_bytes: 0, progress: 0 }
  let downloadPosts = 0
  const importBodies = []
  const backend = makeBackend({
    refpack: () => statusPayload,
    downloadResponse: () => {
      downloadPosts += 1
      if (downloadPosts === 1) return { ok: true, status: 'error', references_ready: false, error: '下载中断' }
      return { ok: true, status: 'ready', references_ready: true, downloaded_bytes: 10, total_bytes: 10, progress: 100 }
    },
    custom: async (url, opts) => {
      if (url === '/manage/studio-api/api/studio/refpack/import' && opts.method === 'POST') {
        importBodies.push({ body: opts.body, csrf: headerOf(opts.headers, 'X-Tokilife-CSRF') })
        if (opts.body && opts.body.__bad) return jsonResponse(400, { error: '压缩包无效' })
        return jsonResponse(200, { ok: true, status: 'ready', references_ready: true, outfits_imported: 18, scenes_imported: 24, whitebox_imported: 12 })
      }
      return null
    },
  })
  const { app, nodes } = loadConsoleApp({ route: backend.route })
  await app.bootConsole()
  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)
  let html = nodes.get('view-system').innerHTML
  assert.ok(html.includes('重试下载'))
  assert.ok(html.includes('下载中断') || html.includes('download failed'))

  // 失败 & 重试：第一次重试仍失败（错误+可重试），第二次重试成功 -> settled。
  await app.startRefPackDownload()
  assert.equal(downloadPosts, 1)
  assert.equal(app.state.system.refpack.status, 'error')
  assert.ok(app.state.system.refpackMessage.includes('下载中断'))
  assert.ok(nodes.get('view-system').innerHTML.includes('重试下载'), 'retry available after failure')
  await app.startRefPackDownload()
  assert.equal(downloadPosts, 2)
  assert.equal(app.state.system.refpack.status, 'ready')
  assert.ok(nodes.get('view-system').innerHTML.includes('已完整就绪 · 54 / 54'))

  // Non-zip rejected without request.
  const beforeImport = importBodies.length
  await app.importRefPackFile({ name: 'notes.txt', size: 10 })
  assert.equal(importBodies.length, beforeImport)
  assert.ok(app.state.system.refpackMessage.includes('.zip'))

  // Real zip import posts multipart form with field "file" + CSRF; uses server counts.
  const zip = new File([new Uint8Array([0x50, 0x4b, 0x03, 0x04])], 'references.zip', { type: 'application/zip' })
  await app.importRefPackFile(zip)
  assert.equal(importBodies.length, beforeImport + 1)
  assert.ok(importBodies[importBodies.length - 1].body instanceof FormData)
  assert.ok(importBodies[importBodies.length - 1].body.get('file'))
  assert.ok(importBodies[importBodies.length - 1].csrf)
  assert.ok(app.state.system.refpackMessage.includes('穿搭 18 套、空镜 24 张'))
  assert.ok(nodes.get('view-system').innerHTML.includes('穿搭 18 套、空镜 24 张'))

  // Leaving the system page clears any polling timer.
  app.state.system.refpackPollTimer = setInterval(() => {}, 100000)
  app.switchNav('albums')
  assert.equal(app.state.system.refpackPollTimer, 0, 'polling cleaned up on page switch')
})

// ---------------------------------------------------------------------------
// 返修 1 · 待补证：API Key 完整流程
// ---------------------------------------------------------------------------

test('S1-C rework evidence: API key lifecycle — none → unsaved draft → test fail/pass → save → readback → clear falls back to env', async () => {
  const rawKey = 'sk-rework-secret-9876'
  const log = []
  let testPass = false
  const backend = makeBackend({
    chars: [],
    settings: {
      ok: true,
      api_key: { configured: false, source: 'none', masked: '' },
      reference_pack: { ready: false, path: '', missing_dirs: [] },
      directories: {},
    },
    custom: async (url, opts) => {
      if (url === '/manage/api/settings/api-key/test' && opts.method === 'POST') {
        const body = JSON.parse(opts.body || '{}')
        log.push({ kind: 'test', url, body, csrf: headerOf(opts.headers, 'X-Tokilife-CSRF') })
        if (!testPass) return jsonResponse(200, { ok: false, message: '鉴权失败：Key 无效' })
        return jsonResponse(200, { ok: true, masked: 'sk-****9876', message: '探测请求成功' })
      }
      if (url === '/manage/api/settings/api-key' && opts.method === 'PUT') {
        const body = JSON.parse(opts.body || '{}')
        log.push({ kind: 'put', url, body, csrf: headerOf(opts.headers, 'X-Tokilife-CSRF') })
        backend.state.settings.api_key = { configured: true, source: 'local_file', masked: 'sk-****9876' }
        return jsonResponse(200, { ok: true, api_key: backend.state.settings.api_key })
      }
      if (url === '/manage/api/settings/api-key' && opts.method === 'DELETE') {
        log.push({ kind: 'delete', url })
        // 清空网页本地保存后，服务器仍有环境变量 ARK_API_KEY 生效。
        backend.state.settings.api_key = { configured: true, source: 'env', masked: 'sk-****4321' }
        return jsonResponse(200, { ok: true, api_key: backend.state.settings.api_key })
      }
      return null
    },
  })
  const { app, nodes, window } = loadConsoleApp({ route: backend.route, spaceId: 'space-a' })
  await app.bootConsole()
  assert.equal(app.state.albums.length, 0, 'no album needed to configure the service key')
  let canvasRefreshed = 0
  app.state.studio.canvas = { refreshSettings: async () => { canvasRefreshed += 1 } }
  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)
  let html = nodes.get('view-system').innerHTML

  // 1) 无 Key：未配置徽标 + 填写表单可见，无保存/测试/清空副作用。
  assert.ok(html.includes('id="apiKeyStatusBadge"'))
  assert.ok(html.includes('未配置'))
  assert.ok(html.includes('id="apiKeyInput"') && html.includes('id="apiKeySaveBtn"'))
  assert.ok(html.includes('当前仅支持火山方舟'))
  assert.equal(log.length, 0, 'opening the page never calls key APIs')

  // 2) 输入未保存：草稿只在内存，不清空、不落任何存储、不发请求。
  app.state.settings.keyDraft = rawKey
  assert.equal(log.length, 0)
  assert.equal(JSON.stringify(window.localStorage.dump()).includes(rawKey), false)
  app.renderSystem()
  assert.ok(nodes.get('view-system').innerHTML.includes('未配置'), 'draft alone does not mark the key configured')

  // 3) 模拟测试失败：只发草稿 key 到 POST body，不自动保存。
  await app.testApiKey()
  assert.equal(log.length, 1)
  assert.equal(log[0].kind, 'test')
  assert.equal(log[0].csrf, 'test-csrf')
  assert.equal(log[0].body.api_key, rawKey)
  assert.equal(log[0].url.includes(rawKey), false)
  assert.equal(log.filter((x) => x.kind === 'put').length, 0, 'failed test does not save')
  assert.ok(app.state.settings.keyMessage.includes('连接测试未通过'))
  assert.ok(app.state.settings.keyMessage.includes('鉴权失败'))
  assert.ok(app.state.settings.keyMessageKind === 'warn')
  assert.equal(app.state.settings.keyDraft, rawKey, 'draft kept for correction after failure')
  assert.equal(app.state.settings.data.api_key.configured, false)

  // 4) 模拟测试通过：仍不自动保存、不触发生图。
  testPass = true
  await app.testApiKey()
  assert.equal(log.filter((x) => x.kind === 'test').length, 2)
  assert.equal(log.filter((x) => x.kind === 'put').length, 0, 'passing test still does not save')
  assert.ok(app.state.settings.keyMessage.includes('连接测试通过'))
  assert.ok(app.state.settings.keyMessage.includes('sk-****9876'))
  assert.equal(app.state.settings.data.api_key.configured, false)
  assert.equal(app.state.settings.keyDraft, rawKey)

  // 5) 保存：PUT body 携带 key，CSRF 头存在；保存后回读脱敏/来源并刷新已挂载画布。
  await app.saveApiKey()
  const put = log.find((x) => x.kind === 'put')
  assert.ok(put)
  assert.equal(put.csrf, 'test-csrf')
  assert.deepEqual(put.body, { api_key: rawKey })
  assert.equal(put.body.prompt, undefined, 'no generation submitted')
  html = nodes.get('view-system').innerHTML
  assert.ok(html.includes('已配置 · sk-****9876'))
  assert.ok(html.includes('当前来源：网页本地保存（sk-****9876）'))
  assert.ok(html.includes('更换 Key') && html.includes('清空 Key'))
  assert.ok(!html.includes('id="apiKeyInput"'), 'form closes after save')
  assert.equal(app.state.settings.keyDraft, '', 'draft cleared after save')
  assert.ok(app.state.settings.keyMessage.includes('网页本地保存'))
  assert.ok(canvasRefreshed >= 1, 'mounted studio canvas refreshed')
  assert.ok(nodes.get('toast').textContent.includes('API Key 已保存'))
  assert.equal(JSON.stringify(window.localStorage.dump()).includes(rawKey), false, 'raw key never persisted in browser storage')
  assert.ok(backend.calls.every((c) => !c.url.includes(rawKey)), 'raw key never in any request URL')
  assert.equal(log.some((x) => /generations|photo-versions|auto/i.test(x.url || '')), false, 'key actions never generate images')

  // 6) 切页回读：离开再回来（并强制重新 GET /settings）仍显示脱敏与来源。
  app.switchNav('albums')
  app.state.settings.data = null
  app.switchNav('system')
  await waitUntil(() => app.state.settings.data && !app.state.settings.loading)
  await waitUntil(() => !app.state.system.statusLoading)
  html = nodes.get('view-system').innerHTML
  assert.ok(html.includes('已配置 · sk-****9876'))
  assert.ok(html.includes('当前来源：网页本地保存（sk-****9876）'))
  assert.ok(html.includes('更换 Key'))
  assert.ok(!html.includes(rawKey))

  // 7) 清空：DELETE 后回读服务器回退的环境变量 Key，并明确提示来源变化。
  const beforeClearRefresh = canvasRefreshed
  await app.clearApiKey()
  assert.equal(log.filter((x) => x.kind === 'delete').length, 1)
  html = nodes.get('view-system').innerHTML
  assert.ok(html.includes('已配置 · sk-****4321'))
  assert.ok(html.includes('当前来源：系统环境变量（sk-****4321）'))
  assert.ok(html.includes('清空网页保存后会回退使用环境变量'))
  assert.ok(app.state.settings.keyMessage.includes('网页保存的 Key 已清空'))
  assert.ok(app.state.settings.keyMessage.includes('系统环境变量'))
  assert.ok(app.state.settings.keyMessage.includes('sk-****4321'))
  assert.ok(canvasRefreshed > beforeClearRefresh, 'canvas refreshed after clear')
  assert.ok(nodes.get('toast').textContent.includes('API Key 设置已更新'))
  assert.equal(JSON.stringify(window.localStorage.dump()).includes(rawKey), false)
  assert.ok(!nodes.get('view-system').innerHTML.includes(rawKey))
  assert.ok(!nodes.get('toast').textContent.includes(rawKey))
})

// ---------------------------------------------------------------------------
// 返修 1 · 待补证：高清参考包完整流程
// ---------------------------------------------------------------------------

test('S1-C rework evidence: refpack lifecycle — missing files, same-count wrong files, zero progress, full 54 ready, local zip import', async () => {
  let statusPayload = { ok: true, status: 'idle', references_ready: false, downloaded_bytes: 0, total_bytes: 0, progress: 0, target_dir: '/data/references' }
  let downloadPosts = 0
  let importPayload = null
  const importCalls = []
  const backend = makeBackend({
    refpack: () => statusPayload,
    downloadResponse: () => {
      downloadPosts += 1
      if (downloadPosts === 1) {
        statusPayload = { ok: true, status: 'downloading', references_ready: false, downloaded_bytes: 0, total_bytes: 6000, progress: 0, target_dir: '/data/references' }
      } else {
        statusPayload = { ok: true, status: 'downloading', references_ready: false, downloaded_bytes: 3000, total_bytes: 6000, progress: 50, target_dir: '/data/references' }
      }
      return statusPayload
    },
    custom: async (url, opts) => {
      if (url === '/manage/studio-api/api/studio/refpack/import' && opts.method === 'POST') {
        importCalls.push({ body: opts.body, csrf: headerOf(opts.headers, 'X-Tokilife-CSRF') })
        return jsonResponse(200, importPayload)
      }
      return null
    },
  })
  const { app, nodes } = loadConsoleApp({ route: backend.route })
  await app.bootConsole()
  const canvas = makeElement('studioCanvas')
  canvas._innerHTML = '<div class="draft">保留的画布草稿</div>'
  nodes.set('studioCanvas', canvas)
  let canvasRefreshed = 0
  app.state.studio.canvas = { refreshSettings: async () => { canvasRefreshed += 1 } }
  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)
  let html = nodes.get('view-system').innerHTML

  // 1) 无下载历史：如实显示尚未下载，不显示进度条或“首次下载”话术。
  assert.ok(html.includes('尚未下载'))
  assert.ok(html.includes('未安装'))
  assert.ok(!html.includes('id="refPackProgress"'))
  assert.ok(!html.includes('首次下载'))
  assert.ok(html.includes('开始下载'))

  // 2) 零进度下载：真实 0% / 0 B，不虚报进度。
  await app.startRefPackDownload()
  assert.equal(downloadPosts, 1)
  html = nodes.get('view-system').innerHTML
  assert.ok(html.includes('id="refPackProgressFill" style="width:0%"'))
  assert.ok(html.includes('0 B'))
  assert.ok(html.includes('· 0%'))

  // 3) 缺文件：状态 ready 但 references_ready=false（缺部分原图）→ 校验未通过，不就绪。
  statusPayload = { ok: true, status: 'ready', references_ready: false, downloaded_bytes: 5000, total_bytes: 6000, progress: 100, target_dir: '/data/references', missing_files: ['outfits/01.png'] }
  await app.pollRefPackStatus()
  assert.equal(app.state.system.refpackPollTimer, 0)
  assert.equal(app.state.system.refpackBusy, '')
  html = nodes.get('view-system').innerHTML
  assert.ok(!html.includes('已完整就绪'))
  assert.ok(html.includes('校验未通过'))
  assert.ok(html.includes('id="refPackIncompleteText"'))
  assert.ok(!html.includes('id="refPackProgress"'), 'no fake progress once settled')

  // 4) 同数错图：文件数量/字节数都齐（54/54）但 SHA-256 未通过 → 依然不就绪。
  statusPayload = { ok: true, status: 'ready', references_ready: false, downloaded_bytes: 6000, total_bytes: 6000, progress: 100, target_dir: '/data/references' }
  await app.loadRefPackStatus()
  await waitUntil(() => !app.state.system.statusLoading)
  html = nodes.get('view-system').innerHTML
  assert.ok(!html.includes('已完整就绪'))
  assert.ok(html.includes('校验未通过'))
  assert.ok(!html.includes('54 / 54'), 'same file count is never shown as ready')

  // 5) 重新下载：真实进度 50%，轮询到完整 54 张就绪 → 刷新设置与画布但不丢草稿。
  await app.startRefPackDownload()
  assert.equal(downloadPosts, 2)
  html = nodes.get('view-system').innerHTML
  assert.ok(html.includes('id="refPackProgressFill" style="width:50%"'))
  assert.ok(html.includes('· 50%'))
  const settingsCallsBefore = backend.calls.filter((c) => c.url === '/manage/api/settings').length
  statusPayload = { ok: true, status: 'ready', references_ready: true, downloaded_bytes: 6000, total_bytes: 6000, progress: 100, outfits_imported: 18, scenes_imported: 24, whitebox_imported: 12, target_dir: '/data/references' }
  await app.pollRefPackStatus()
  assert.equal(app.state.system.refpackPollTimer, 0)
  assert.equal(app.state.system.refpackBusy, '')
  html = nodes.get('view-system').innerHTML
  assert.ok(html.includes('已完整就绪 · 54 / 54'))
  assert.ok(html.includes('id="refPackReadyText"'))
  assert.ok(!html.includes('首次下载'))
  assert.ok(html.includes('重新下载并校验'))
  assert.ok(backend.calls.filter((c) => c.url === '/manage/api/settings').length > settingsCallsBefore, 'settings re-read after ready')
  assert.ok(canvasRefreshed >= 1, 'mounted canvas refreshSettings called')
  assert.equal(nodes.get('studioCanvas'), canvas)
  assert.equal(nodes.get('studioCanvas').innerHTML, '<div class="draft">保留的画布草稿</div>', 'studio draft not lost')

  // 6) 本地 .zip 导入：multipart 字段 file + CSRF，只显示服务器返回的数量；错包（references_ready=false）不就绪。
  const zip = new File([new Uint8Array([0x50, 0x4b, 0x03, 0x04])], 'references.zip', { type: 'application/zip' })
  importPayload = { ok: true, status: 'ready', references_ready: true, outfits_imported: 18, scenes_imported: 24, whitebox_imported: 12, target_dir: '/data/references' }
  await app.importRefPackFile(zip)
  assert.equal(importCalls.length, 1)
  assert.ok(importCalls[0].body instanceof FormData)
  const sent = importCalls[0].body.get('file')
  assert.ok(sent && sent.name === 'references.zip', 'zip sent as multipart field file')
  assert.equal(importCalls[0].csrf, 'test-csrf')
  assert.ok(app.state.system.refpackMessage.includes('本地资源包导入完成'))
  assert.ok(app.state.system.refpackMessage.includes('穿搭 18 套、空镜 24 张'))
  html = nodes.get('view-system').innerHTML
  assert.ok(html.includes('已完整就绪 · 54 / 54'))
  assert.equal(nodes.get('studioCanvas'), canvas, 'import does not remount canvas')
  assert.equal(nodes.get('studioCanvas').innerHTML, '<div class="draft">保留的画布草稿</div>')

  // 错包/不完整包：服务器返回 references_ready=false → 提示校验未通过，不显示就绪。
  importPayload = { ok: true, status: 'ready', references_ready: false, outfits_imported: 17, scenes_imported: 24, whitebox_imported: 12, target_dir: '/data/references' }
  await app.importRefPackFile(zip)
  assert.equal(importCalls.length, 2)
  assert.ok(app.state.system.refpackMessage.includes('校验未通过'))
  html = nodes.get('view-system').innerHTML
  assert.ok(!html.includes('已完整就绪'))
  assert.ok(html.includes('校验未通过'))
})

// ---------------------------------------------------------------------------
// 返修 1 · 待补证：工坊上传参考图与选帧入册
// ---------------------------------------------------------------------------

test('S1-C rework evidence: studio canvas uploads a reference image and saves the selected frame to the target album without losing canvas state', async () => {
  const mediaBytes = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4])
  const expectedSha = createHash('sha256').update(mediaBytes).digest('hex')
  const uploads = []
  const photoPosts = []
  const backend = makeBackend({
    custom: async (url, opts) => {
      if (url === '/manage/studio-api/canvas/index.html') {
        return new Response('<div id="studioRoot"></div>', { status: 200, headers: { 'Content-Type': 'text/html' } })
      }
      if (url === '/manage/studio-api/api/studio/refs/upload' && opts.method === 'POST') {
        uploads.push({ body: opts.body, csrf: headerOf(opts.headers, 'X-Tokilife-CSRF') })
        return jsonResponse(200, { ok: true, files: [{ path: '/data/studio/refs/ref-1.png', name: 'ref.png', url: '/api/studio/refs/ref-1.png' }] })
      }
      if (url === '/manage/studio-api/api/studio/media/outputs/shot-2.png') {
        return new Response(mediaBytes, { status: 200, headers: { 'Content-Type': 'image/png' } })
      }
      const pv = url.match(/^\/manage\/api\/albums\/([^/]+)\/photo-versions$/)
      if (pv && opts.method === 'POST') {
        photoPosts.push({ albumId: decodeURIComponent(pv[1]), form: opts.body, csrf: headerOf(opts.headers, 'X-Tokilife-CSRF'), idem: headerOf(opts.headers, 'Idempotency-Key') })
        return jsonResponse(200, { ok: true, data: { photo_id: 'p1', version_id: 'v1' } })
      }
      return null
    },
  })
  const { app, nodes, window } = loadConsoleApp({ route: backend.route })
  await app.bootConsole()

  // 模拟真实画布宿主：挂载收到的 fetch 必须是注入的 studioFetch（前缀 + CSRF），保存回调注入 saveStudioOutputToAlbum。
  const canvasHost = makeElement('studioCanvas')
  const shadow = {
    textContent: '',
    children: [],
    dispatchEvent() {},
    replaceChildren(...children) {
      this.children = children
      const style = children[0]
      setTimeout(() => { if (style && typeof style.onload === 'function') style.onload() }, 0)
    },
  }
  canvasHost.shadowRoot = shadow
  canvasHost.attachShadow = () => shadow
  nodes.set('studioCanvas', canvasHost)

  const canvasState = { selectedFrame: '', uploadCount: 0, uploadedRefs: [], draft: '保留的画布草稿' }
  let mountedCount = 0
  let injectedFetch = null
  let injectedSave = null
  window.mountStudioCanvas = async (opts) => {
    mountedCount += 1
    injectedFetch = opts.fetch
    injectedSave = opts.saveToAlbum
    // 1) 上传参考图：与真实画布 uploadFiles 相同，走注入的 studioFetch POST multipart。
    const fd = new FormData()
    fd.append('work_dir', '/data/studio')
    fd.append('files', new File([new Uint8Array([0x89, 0x50, 0x4e, 0x47])], 'ref.png', { type: 'image/png' }))
    const upRes = await opts.fetch('/api/studio/refs/upload', { method: 'POST', body: fd })
    const upData = await upRes.json()
    if (upData.ok) canvasState.uploadedRefs.push(...upData.files)
    canvasState.uploadCount += 1
    // 2) 选中第二帧作为待保存成片（画布内部选片状态）。
    canvasState.selectedFrame = 'shot-2'
    return canvasState
  }

  app.state.selectedAlbumId = 'a1'
  app.switchNav('studio')
  await waitUntil(() => Boolean(app.state.studio.canvas), 'studio canvas mounted')
  await waitUntil(() => uploads.length === 1, 'reference upload fired')
  assert.equal(mountedCount, 1)
  assert.equal(typeof injectedFetch, 'function')
  assert.equal(typeof injectedSave, 'function')
  assert.equal(app.state.studio.canvas, canvasState)
  assert.equal(nodes.get('studioCanvas'), canvasHost)
  assert.equal(shadow.children.length, 2, 'shadow DOM (style + fragment) preserved')

  // 上传参考图证据：studio-api 前缀、multipart 字段 files + work_dir、CSRF、响应回填。
  const up = uploads[0]
  assert.equal(up.csrf, 'test-csrf')
  assert.ok(up.body instanceof FormData)
  assert.equal(up.body.get('work_dir'), '/data/studio')
  const upFile = up.body.get('files')
  assert.ok(upFile && upFile.name === 'ref.png')
  assert.equal(canvasState.uploadCount, 1)
  assert.equal(canvasState.uploadedRefs.length, 1)
  assert.equal(canvasState.uploadedRefs[0].path, '/data/studio/refs/ref-1.png')
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('阿渔'), 'toolbar targets 阿渔')
  assert.equal(app.state.studio.saveError, '')

  // 选中成片保存入目标角色相册（等同点击画布 #stageSaveAlbum）。
  const frame = { shot_id: 'shot-2', output_rel_path: 'outputs/shot-2.png', url: '/api/studio/media/outputs/shot-2.png', prompt: '海边日落' }
  await injectedSave(frame)
  assert.equal(photoPosts.length, 1)
  const post = photoPosts[0]
  assert.equal(post.albumId, 'a1', 'saved into the explicitly selected target album')
  assert.ok(post.form instanceof FormData)
  assert.ok(post.csrf, 'CSRF header on photo POST')
  assert.ok(post.idem, 'Idempotency-Key on photo POST')
  assert.equal(post.form.get('purpose'), 'daily')
  assert.equal(post.form.get('source_ref'), 'studio:shot-2')
  assert.equal(post.form.get('sha256'), expectedSha, 'sha256 computed from fetched frame bytes')
  const photoFile = post.form.get('file')
  assert.ok(photoFile && photoFile.name === 'shot-2.png')
  assert.ok(String(post.form.get('visual_summary')).includes('海边日落'))
  assert.equal(app.state.studio.savingKey, '')
  assert.equal(app.state.studio.saveError, '')
  assert.ok(nodes.get('toast').textContent.includes('成片已保存到相册「阿渔」'))
  // 保存后回读目标相册（R01 详情 + 照片搜索）而不重挂载画布、不重置画布状态。
  const urlsAfterSave = backend.calls.map((c) => c.url)
  assert.ok(urlsAfterSave.some((u) => u.includes('/manage/api/characters/c1/album?')))
  assert.ok(urlsAfterSave.some((u) => u === '/manage/api/albums/a1/photos/search'))
  assert.equal(mountedCount, 1, 'no remount after save')
  assert.equal(app.state.studio.canvas, canvasState)
  assert.equal(canvasState.selectedFrame, 'shot-2', 'selected frame / canvas draft state kept')
  assert.equal(canvasState.uploadCount, 1)
  assert.equal(canvasState.uploadedRefs.length, 1)
  assert.equal(canvasState.draft, '保留的画布草稿')
  assert.equal(nodes.get('studioCanvas'), canvasHost)
  assert.equal(shadow.children.length, 2)
  assert.equal(JSON.stringify(window.localStorage.dump()).includes('shot-2'), false)

  // 切页再回来：不重复挂载、画布状态不丢。
  app.switchNav('albums')
  app.switchNav('studio')
  await new Promise((r) => setTimeout(r, 20))
  assert.equal(mountedCount, 1, 'switching pages does not remount the canvas')
  assert.equal(app.state.studio.canvas, canvasState)
  assert.equal(canvasState.selectedFrame, 'shot-2')

  // 未显式选中相册：禁止入册且不丢画布状态（不默认套用同名/第一本）。
  app.state.selectedAlbumId = ''
  app.renderStudio()
  await injectedSave({ ...frame, shot_id: 'shot-3' })
  assert.equal(photoPosts.length, 1, 'no photo POST without an explicitly selected album')
  assert.ok(app.state.studio.saveError.includes('选中一个角色相册'))
  assert.equal(canvasState.selectedFrame, 'shot-2')
  assert.equal(canvasState.draft, '保留的画布草稿')
  assert.equal(app.state.studio.canvas, canvasState)

  // 真实工坊源码契约（只读核对，不改工坊）：上传走 /api/studio/refs/upload 的 files 字段；选帧按钮调用 saveToAlbum。
  const studioSrc = fs.readFileSync(path.join(repoRoot, 'internal/studio/webui/static/app.js'), 'utf8')
  assert.ok(studioSrc.includes('/api/studio/refs/upload'))
  assert.ok(studioSrc.includes('fd.append("files", f)'))
  assert.ok(studioSrc.includes('saveToAlbum(item)'))
})

// ---------------------------------------------------------------------------
// 返修 2 · 反例回归：时区写入失败保留会话内存选择 & 参考包就绪同步刷新工坊画廊
// ---------------------------------------------------------------------------

test('S1-C rework 2: timezone write failure keeps session choice in memory (manual + auto) instead of stale stored Europe/Berlin', async () => {
  const keyA = 'tokilife:album-tz:v1:space-a'
  const requests = []
  const backend = makeBackend({
    custom: async (url, opts) => {
      if (url === '/manage/api/characters' && opts.method === 'POST') {
        requests.push({ kind: 'char', body: JSON.parse(opts.body) })
        return jsonResponse(200, { ok: true, data: { character_id: 'c-tz-' + requests.length } })
      }
      const m = url.match(/^\/manage\/api\/characters\/([^/]+)\/album$/)
      if (m && opts.method === 'PUT') {
        requests.push({ kind: 'album', body: JSON.parse(opts.body) })
        return jsonResponse(200, { ok: true })
      }
      return null
    },
  })
  const detected = Intl.DateTimeFormat().resolvedOptions().timeZone
  const { app, nodes, window } = loadConsoleApp({
    route: backend.route,
    spaceId: 'space-a',
    storage: { [keyA]: JSON.stringify({ mode: 'manual', timezone: 'Europe/Berlin' }) },
  })
  await app.bootConsole()

  // 模拟浏览器拒绝写入/删除 localStorage，但保留旧的 Europe/Berlin。
  window.localStorage.setItem = () => { throw new Error('QuotaExceededError') }
  window.localStorage.removeItem = () => { throw new Error('SecurityError') }

  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)
  assert.equal(app.state.system.tzMode, 'manual')
  assert.equal(app.state.system.tzManual, 'Europe/Berlin')

  // 手动切换 Asia/Tokyo 并保存（写入抛错）。
  app.state.system.tzMode = 'manual'
  app.state.system.tzManual = 'Asia/Tokyo'
  app.renderSystem()
  nodes.get('sysTzSaveBtn').onclick()
  assert.ok(app.state.system.tzMessage.includes('本次手动选择仍然有效'))
  assert.deepEqual(JSON.parse(window.localStorage.getItem(keyA)), { mode: 'manual', timezone: 'Europe/Berlin' }, 'old stored value untouched after write error')

  // 立即新建角色：提交体必须优先使用内存态 Asia/Tokyo，不能回退旧的 Europe/Berlin。
  app.openCreateAlbumModal()
  app.state.create.name = '东京新建'
  await app.submitCreateAlbum()
  const albumsPosted = () => requests.filter((r) => r.kind === 'album').map((r) => r.body)
  assert.equal(albumsPosted().length, 1)
  assert.equal(albumsPosted()[0].timezone, 'Asia/Tokyo', 'session memory timezone overrides stale storage')

  // 再切回 auto 并保存（removeItem 抛错）：提交体应使用系统探测时区而非旧的 Europe/Berlin。
  app.switchNav('system')
  app.state.system.tzMode = 'auto'
  app.renderSystem()
  nodes.get('sysTzSaveBtn').onclick()
  app.openCreateAlbumModal()
  app.state.create.name = '自动新建'
  await app.submitCreateAlbum()
  assert.equal(albumsPosted().length, 2)
  assert.equal(albumsPosted()[1].timezone, detected, 'session auto override beats stale manual storage')
})

test('S1-C rework 2: refpack ready syncs system settings, studio toolbar, and mounted canvas refreshRefPack without remounting or losing draft', async () => {
  let statusPayload = { ok: true, status: 'downloading', references_ready: false, downloaded_bytes: 3000, total_bytes: 6000, progress: 50, target_dir: '/data/references' }
  let settingsReady = false
  let importPayload = null
  const backend = makeBackend({
    refpack: () => statusPayload,
    custom: async (url, opts) => {
      if (url === '/manage/api/settings' && (opts.method || 'GET') === 'GET') {
        return jsonResponse(200, {
          ok: true,
          api_key: { configured: true, source: 'file', masked: 'sk-****1234' },
          reference_pack: { ready: settingsReady, path: '/data/references', missing_dirs: settingsReady ? [] : ['outfits'] },
          directories: {},
        })
      }
      if (url === '/manage/studio-api/api/studio/refpack/import' && opts.method === 'POST') {
        return jsonResponse(200, importPayload)
      }
      return null
    },
  })
  const { app, nodes } = loadConsoleApp({ route: backend.route })
  await app.bootConsole()

  // 已挂载画布与草稿（不重挂载、不重置草稿/参考图/选中帧）。
  const canvasHost = makeElement('studioCanvas')
  canvasHost._innerHTML = '<div class="draft-canvas">shadow-draft</div>'
  nodes.set('studioCanvas', canvasHost)
  const toolbarHost = makeElement('studioToolbarHost')
  nodes.set('studioToolbarHost', toolbarHost)
  const refreshCalls = []
  const canvasInstance = {
    selectedFrame: 'shot-2',
    uploadedRefs: ['/data/studio/refs/ref-1.png'],
    draft: '保留的草稿',
    refreshSettings: async () => {},
    refreshRefPack: async (st) => { refreshCalls.push(st) },
  }
  app.state.studio.canvas = canvasInstance
  app.state.selectedAlbumId = 'a1'
  app.renderStudio()
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('高清参考包未就绪'))

  // 1) 下载完成就绪：系统设置、工坊顶条、画布 refreshRefPack 三处同步就绪。
  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)
  settingsReady = true
  statusPayload = { ok: true, status: 'ready', references_ready: true, downloaded_bytes: 6000, total_bytes: 6000, progress: 100, outfits_imported: 18, scenes_imported: 24, whitebox_imported: 12, target_dir: '/data/references' }
  await app.pollRefPackStatus()
  assert.ok(nodes.get('view-system').innerHTML.includes('已完整就绪 · 54 / 54'), 'system view shows ready')
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('高清参考包已就绪'), 'studio toolbar shows ready')
  assert.equal(refreshCalls.length, 1, 'canvas refreshRefPack called on download ready')
  assert.equal(refreshCalls[0].references_ready, true)
  assert.equal(app.state.studio.canvas, canvasInstance, 'canvas instance unchanged')
  assert.equal(nodes.get('studioCanvas'), canvasHost, 'canvas host unchanged')
  assert.equal(canvasInstance.selectedFrame, 'shot-2')
  assert.deepEqual(canvasInstance.uploadedRefs, ['/data/studio/refs/ref-1.png'])
  assert.equal(canvasInstance.draft, '保留的草稿')

  // 2) 本地 .zip 导入就绪：同样同步刷新三处并保留画布草稿。
  settingsReady = false
  app.state.system.refpack = null
  app.state.settings.data = { ...app.state.settings.data, reference_pack: { ready: false, path: '/data/references', missing_dirs: ['outfits'] } }
  app.renderStudio()
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('高清参考包未就绪'))
  const zip = new File([new Uint8Array([0x50, 0x4b, 0x03, 0x04])], 'references.zip', { type: 'application/zip' })
  settingsReady = true
  importPayload = { ok: true, status: 'ready', references_ready: true, outfits_imported: 18, scenes_imported: 24, whitebox_imported: 12, target_dir: '/data/references' }
  await app.importRefPackFile(zip)
  assert.ok(nodes.get('view-system').innerHTML.includes('已完整就绪 · 54 / 54'))
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('高清参考包已就绪'))
  assert.equal(refreshCalls.length, 2, 'canvas refreshRefPack called on local zip import')
  assert.equal(refreshCalls[1].references_ready, true)
  assert.equal(app.state.studio.canvas, canvasInstance)
  assert.equal(canvasInstance.draft, '保留的草稿')

  // 真实工坊静态源文件契约：暴露 refreshRefPack，且调用 renderRefPackStatus 刷新底图画廊与灯箱状态，不重挂载画布。
  const studioSrc = fs.readFileSync(path.join(repoRoot, 'internal/studio/webui/static/app.js'), 'utf8')
  assert.ok(studioSrc.includes('async function refreshRefPack('))
  assert.match(studioSrc, /return\s*\{[^}]*\brefreshSettings\b[^}]*\brefreshRefPack\b[^}]*\};/)
  assert.ok(/async function refreshRefPack[\s\S]{0,400}renderRefPackStatus\(data\)/.test(studioSrc))
  assert.ok(studioSrc.includes('isRefPackReady() && item.rel_path'))
  assert.ok(studioSrc.includes('/api/studio/refpack/original?path='))
})

// ---------------------------------------------------------------------------
// 返修 3 · 高清参考包跨页同步、重检失效、乱序保护与草稿保留（A–E）
// ---------------------------------------------------------------------------

test('S1-C rework 3 A: leaving system during download and entering studio syncs ready state directly without revisiting system', async () => {
  let statusPayload = { ok: true, status: 'idle', references_ready: false, downloaded_bytes: 0, total_bytes: 6000, progress: 0, target_dir: '/data/references' }
  let settingsReady = false
  let statusGets = 0
  const backend = makeBackend({
    refpack: () => {
      statusGets += 1
      return statusPayload
    },
    downloadResponse: () => {
      statusPayload = { ok: true, status: 'downloading', references_ready: false, downloaded_bytes: 0, total_bytes: 6000, progress: 0, target_dir: '/data/references' }
      return statusPayload
    },
    custom: async (url, opts) => {
      if (url === '/manage/api/settings' && (opts.method || 'GET') === 'GET') {
        return jsonResponse(200, {
          ok: true,
          api_key: { configured: true, source: 'file', masked: 'sk-****1234' },
          reference_pack: { ready: settingsReady, path: '/data/references', missing_dirs: settingsReady ? [] : ['outfits'] },
          directories: {},
        })
      }
      return null
    },
  })
  const { app, nodes } = loadConsoleApp({ route: backend.route })
  await app.bootConsole()

  const canvasHost = makeElement('studioCanvas')
  canvasHost._innerHTML = '<div class="draft">draft</div>'
  nodes.set('studioCanvas', canvasHost)
  const toolbarHost = makeElement('studioToolbarHost')
  nodes.set('studioToolbarHost', toolbarHost)
  const refreshCalls = []
  const canvasInstance = {
    selectedFrame: 'shot-1',
    uploadedRefs: ['/data/studio/refs/a.png'],
    draft: 'keep-me',
    refreshSettings: async () => {},
    refreshRefPack: async (st) => { refreshCalls.push(st) },
  }
  app.state.studio.canvas = canvasInstance
  app.state.selectedAlbumId = 'a1'
  app.switchNav('studio')
  await waitUntil(() => !app.state.system.statusLoading)
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('高清参考包未就绪'))

  // 在系统设置启动下载（0%），随后切到角色管理（停轮询）。
  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)
  await app.startRefPackDownload()
  assert.ok(nodes.get('view-system').innerHTML.includes('· 0%'))
  app.switchNav('albums')
  assert.equal(app.state.system.refpackPollTimer, 0, 'polling stopped when leaving system')

  // 服务端已完成（settings 甚至还没变），用户直接进入工坊。
  statusPayload = { ok: true, status: 'ready', references_ready: true, downloaded_bytes: 6000, total_bytes: 6000, progress: 100, outfits_imported: 18, scenes_imported: 24, whitebox_imported: 12, target_dir: '/data/references' }
  const getsBefore = statusGets
  const refreshBefore = refreshCalls.length
  app.switchNav('studio')
  await waitUntil(() => refreshCalls.length > refreshBefore, 'studio entry must refresh canvas refpack')
  await waitUntil(() => !app.state.system.statusLoading)
  assert.equal(statusGets - getsBefore, 1, 'entering studio issues a single status re-read')
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('高清参考包已就绪'), 'toolbar updates immediately even if old settings.ready was false')
  assert.equal(refreshCalls[refreshCalls.length - 1].references_ready, true)
  assert.equal(app.state.system.refpackPollTimer, 0, 'no lingering polling in studio')
  assert.equal(app.state.studio.canvas, canvasInstance, 'canvas not remounted')
  assert.equal(canvasInstance.draft, 'keep-me')

  // 回到系统设置应直接显示 54/54。
  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)
  assert.ok(nodes.get('view-system').innerHTML.includes('已完整就绪 · 54 / 54'))
})

test('S1-C rework 3 B: re-check invalidation (idle+false and ready+false) revokes ready in system, toolbar and canvas; restoring true recovers', async () => {
  let statusPayload = { ok: true, status: 'ready', references_ready: true, downloaded_bytes: 6000, total_bytes: 6000, progress: 100, outfits_imported: 18, scenes_imported: 24, whitebox_imported: 12, target_dir: '/data/references' }
  const backend = makeBackend({
    refpack: () => statusPayload,
    custom: async (url, opts) => {
      if (url === '/manage/api/settings' && (opts.method || 'GET') === 'GET') {
        return jsonResponse(200, {
          ok: true,
          api_key: { configured: true, source: 'file', masked: 'sk-****1234' },
          reference_pack: { ready: true, path: '/data/references', missing_dirs: [] },
          directories: {},
        })
      }
      return null
    },
  })
  const { app, nodes } = loadConsoleApp({ route: backend.route })
  await app.bootConsole()

  const refreshCalls = []
  const canvasInstance = {
    draft: 'draft-b',
    refreshSettings: async () => {},
    refreshRefPack: async (st) => { refreshCalls.push(st) },
  }
  const canvasHost = makeElement('studioCanvas')
  nodes.set('studioCanvas', canvasHost)
  nodes.set('studioToolbarHost', makeElement('studioToolbarHost'))
  app.state.studio.canvas = canvasInstance
  app.state.selectedAlbumId = 'a1'

  // 初始已就绪。
  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)
  assert.ok(nodes.get('view-system').innerHTML.includes('已完整就绪 · 54 / 54'))

  // 1) 重检返回 idle + references_ready:false。
  statusPayload = { ok: true, status: 'idle', references_ready: false, downloaded_bytes: 0, total_bytes: 0, progress: 0, target_dir: '/data/references' }
  const before1 = refreshCalls.length
  await nodes.get('refPackRefreshBtn').onclick()
  await waitUntil(() => !app.state.system.statusLoading)
  assert.ok(nodes.get('view-system').innerHTML.includes('未安装'))
  assert.ok(!nodes.get('view-system').innerHTML.includes('已完整就绪'))
  assert.equal(app.state.system.refpackMessage, '', 'idle re-check must not fabricate completion message')
  assert.ok(refreshCalls.length > before1, 're-check propagates invalidation to canvas')
  assert.equal(refreshCalls[refreshCalls.length - 1].references_ready, false)
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('高清参考包未就绪'), 'toolbar revokes ready even when old settings.ready=true')

  // 2) 重检返回 ready + references_ready:false（同数错图）。
  statusPayload = { ok: true, status: 'ready', references_ready: false, downloaded_bytes: 6000, total_bytes: 6000, progress: 100, outfits_imported: 18, scenes_imported: 24, whitebox_imported: 12, target_dir: '/data/references' }
  const before2 = refreshCalls.length
  await nodes.get('refPackRefreshBtn').onclick()
  await waitUntil(() => !app.state.system.statusLoading)
  assert.ok(nodes.get('view-system').innerHTML.includes('校验未通过'))
  assert.ok(!nodes.get('view-system').innerHTML.includes('54 / 54'))
  assert.ok(refreshCalls.length > before2, 'same-count wrong-file re-check propagates to canvas')
  assert.equal(refreshCalls[refreshCalls.length - 1].references_ready, false)
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('高清参考包未就绪'))

  // 3) 恢复 references_ready:true → 重新就绪。
  statusPayload = { ok: true, status: 'ready', references_ready: true, downloaded_bytes: 6000, total_bytes: 6000, progress: 100, outfits_imported: 18, scenes_imported: 24, whitebox_imported: 12, target_dir: '/data/references' }
  const before3 = refreshCalls.length
  await nodes.get('refPackRefreshBtn').onclick()
  await waitUntil(() => !app.state.system.statusLoading)
  assert.ok(nodes.get('view-system').innerHTML.includes('已完整就绪 · 54 / 54'))
  assert.ok(refreshCalls.length > before3)
  assert.equal(refreshCalls[refreshCalls.length - 1].references_ready, true)
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('高清参考包已就绪'))
  assert.equal(app.state.studio.canvas, canvasInstance)
  assert.equal(canvasInstance.draft, 'draft-b')
})

test('S1-C rework 3 C: out-of-order responses never overwrite newer state, read errors show unverified, key refresh failure does not block pack sync', async () => {
  const pendingResolvers = []
  let failStatus = false
  let failSettings = false
  const backend = makeBackend({
    custom: async (url, opts) => {
      if (url === '/manage/studio-api/api/studio/refpack/status') {
        if (failStatus) return jsonResponse(500, { ok: false, error: 'boom status' })
        return await new Promise((resolve) => {
          pendingResolvers.push(resolve)
        })
      }
      if (url === '/manage/api/settings' && (opts.method || 'GET') === 'GET') {
        if (failSettings) return jsonResponse(500, { ok: false, error: 'boom settings' })
        return jsonResponse(200, {
          ok: true,
          api_key: { configured: true, source: 'file', masked: 'sk-****1234' },
          reference_pack: { ready: false, path: '/data/references', missing_dirs: [] },
          directories: {},
        })
      }
      return null
    },
  })
  const { app, nodes } = loadConsoleApp({ route: backend.route })
  await app.bootConsole()
  const refreshCalls = []
  nodes.set('studioCanvas', makeElement('studioCanvas'))
  nodes.set('studioToolbarHost', makeElement('studioToolbarHost'))
  app.state.studio.canvas = {
    refreshSettings: async () => { throw new Error('settings refresh failed') },
    refreshRefPack: async (st) => { refreshCalls.push(st) },
  }
  app.switchNav('system')
  await waitUntil(() => pendingResolvers.length === 1)

  // 1) 较早请求（将返回 true）晚于较新请求（返回 false）完成 → 旧 true 不得覆盖新 false。
  const pOlder = pendingResolvers[0]
  const pNewerPromise = app.loadRefPackStatus({ force: true })
  await waitUntil(() => pendingResolvers.length === 2)
  pendingResolvers[1](jsonResponse(200, { ok: true, status: 'ready', references_ready: false, downloaded_bytes: 6000, total_bytes: 6000, progress: 100 }))
  await pNewerPromise
  assert.equal(app.state.system.refpack.references_ready, false)
  pOlder(jsonResponse(200, { ok: true, status: 'ready', references_ready: true, downloaded_bytes: 6000, total_bytes: 6000, progress: 100 }))
  await new Promise((r) => setTimeout(r, 15))
  assert.equal(app.state.system.refpack.references_ready, false, 'older true must not overwrite newer false')

  // 2) 反向：较早 false 晚于较新 true 完成 → 旧 false 不得覆盖新 true（且 Key 刷新失败不阻断包同步）。
  failSettings = true
  const pOld2Promise = app.loadRefPackStatus({ force: true })
  await waitUntil(() => pendingResolvers.length === 3)
  const pNew2Promise = app.loadRefPackStatus({ force: true })
  await waitUntil(() => pendingResolvers.length === 4)
  pendingResolvers[3](jsonResponse(200, { ok: true, status: 'ready', references_ready: true, downloaded_bytes: 6000, total_bytes: 6000, progress: 100 }))
  await pNew2Promise
  assert.equal(app.state.system.refpack.references_ready, true)
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('高清参考包已就绪'), 'key refresh failure does not block pack sync')
  pendingResolvers[2](jsonResponse(200, { ok: true, status: 'idle', references_ready: false, downloaded_bytes: 0, total_bytes: 0, progress: 0 }))
  await pOld2Promise
  assert.equal(app.state.system.refpack.references_ready, true, 'older false must not overwrite newer true')

  // 3) 状态读取失败：提示状态未核实，不得沿用旧的已就绪或假报未安装；重试可恢复。
  failStatus = true
  await app.loadRefPackStatus({ force: true })
  const errHtml = nodes.get('view-system').innerHTML
  assert.ok(errHtml.includes('状态未核实'), 'system view shows unverified on status read failure')
  assert.ok(!errHtml.includes('已完整就绪 · 54 / 54'), 'must not keep claiming ready after read failure')
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('状态未核实'), 'toolbar shows unverified on read failure')

  failStatus = false
  const retryPromise = app.loadRefPackStatus({ force: true })
  await waitUntil(() => pendingResolvers.length === 5)
  pendingResolvers[4](jsonResponse(200, { ok: true, status: 'ready', references_ready: true, downloaded_bytes: 6000, total_bytes: 6000, progress: 100 }))
  await retryPromise
  assert.ok(nodes.get('view-system').innerHTML.includes('已完整就绪 · 54 / 54'))
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('高清参考包已就绪'))
})

test('S1-C rework 3 D: duplicate studio entries coalesce status read and preserve draft without lingering poll', async () => {
  let statusGets = 0
  let resolveStatus = null
  const backend = makeBackend({
    custom: async (url) => {
      if (url === '/manage/studio-api/api/studio/refpack/status') {
        statusGets += 1
        return await new Promise((resolve) => { resolveStatus = resolve })
      }
      return null
    },
  })
  const { app, nodes } = loadConsoleApp({ route: backend.route })
  await app.bootConsole()
  nodes.set('studioCanvas', makeElement('studioCanvas'))
  nodes.set('studioToolbarHost', makeElement('studioToolbarHost'))
  const canvasInstance = { draft: 'd-draft', selectedFrame: 'shot-9', refreshSettings: async () => {}, refreshRefPack: async () => {} }
  app.state.studio.canvas = canvasInstance

  // 连续切入工坊合并同轮在途状态请求，不重复发请求。
  app.switchNav('studio')
  app.switchNav('albums')
  app.switchNav('studio')
  assert.equal(statusGets, 1, 'in-flight status read is coalesced across rapid switches')
  resolveStatus(jsonResponse(200, { ok: true, status: 'downloading', references_ready: false, downloaded_bytes: 0, total_bytes: 6000, progress: 0 }))
  await waitUntil(() => !app.state.system.statusLoading)
  assert.equal(app.state.system.refpackPollTimer, 0, 'does not start polling while on studio')
  assert.equal(app.state.studio.canvas, canvasInstance)
  assert.equal(canvasInstance.selectedFrame, 'shot-9')
  assert.equal(canvasInstance.draft, 'd-draft')
})

// ---------------------------------------------------------------------------
// 返修 4 · 高清参考包异步请求生命周期（R4-01 ~ R4-03 红测）
// ---------------------------------------------------------------------------

test('S1-C rework 4 R4-01: slow 950ms polling keeps max concurrency 1, accepts first terminal ready, unlocks buttons and stops polling', async () => {
  let statusGets = 0
  let inFlight = 0
  let maxInFlight = 0
  const trace = []
  const backend = makeBackend({
    downloadResponse: () => ({ ok: true, status: 'downloading', references_ready: false, downloaded_bytes: 0, total_bytes: 6000, progress: 0, target_dir: '/data/references' }),
    custom: async (url) => {
      if (url === '/manage/studio-api/api/studio/refpack/status') {
        const idx = ++statusGets
        inFlight += 1
        maxInFlight = Math.max(maxInFlight, inFlight)
        trace.push(`GET#${idx}:start(inFlight=${inFlight})`)
        if (idx === 1) {
          // 初始进入系统页的读取立即返回 idle
          inFlight -= 1
          trace.push(`GET#${idx}:done(idle)`)
          return jsonResponse(200, { ok: true, status: 'idle', references_ready: false, downloaded_bytes: 0, total_bytes: 0, progress: 0, target_dir: '/data/references' })
        }
        // 后续轮询每次延迟 950ms（慢于原 700ms interval），第 2 次返回 extracting，第 3 次返回 ready+true。
        await new Promise((r) => setTimeout(r, 950))
        inFlight -= 1
        const payload = idx === 2
          ? { ok: true, status: 'extracting', references_ready: false, downloaded_bytes: 6000, total_bytes: 6000, progress: 100, target_dir: '/data/references' }
          : { ok: true, status: 'ready', references_ready: true, downloaded_bytes: 6000, total_bytes: 6000, progress: 100, outfits_imported: 18, scenes_imported: 24, whitebox_imported: 12, target_dir: '/data/references' }
        trace.push(`GET#${idx}:done(${payload.status})`)
        return jsonResponse(200, payload)
      }
      return null
    },
  })
  const { app, nodes } = loadConsoleApp({ route: backend.route })
  await app.bootConsole()
  nodes.set('studioCanvas', makeElement('studioCanvas'))
  nodes.set('studioToolbarHost', makeElement('studioToolbarHost'))
  const refreshCalls = []
  app.state.studio.canvas = { refreshSettings: async () => {}, refreshRefPack: async (st) => { refreshCalls.push(st) } }

  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)
  await app.startRefPackDownload()
  assert.ok(app.state.system.refpackPollTimer, 'polling scheduled while downloading')

  // 最多等待 4.5s（足够完成两次 950ms 慢轮询 + 700ms 间隔）。
  await waitUntil(() => app.state.system.refpack?.references_ready === true, 'slow polling must accept terminal ready instead of discarding every response', 4500)
  const getsAtReady = statusGets
  assert.equal(maxInFlight, 1, `polling GET max concurrency must be 1, got ${maxInFlight}; trace=${trace.join(',')}`)
  assert.equal(app.state.system.refpackPollTimer, 0, 'polling stops once terminal ready arrives')
  assert.equal(app.state.system.refpackBusy, '', 'busy cleared once settled')
  assert.ok(nodes.get('view-system').innerHTML.includes('已完整就绪 · 54 / 54'))
  assert.ok(!/id="refPackDownloadBtn"[^>]*disabled/.test(nodes.get('view-system').innerHTML), 'download button unlocked')
  assert.ok(refreshCalls.some((c) => c.references_ready === true), 'canvas refreshed with ready state')

  // 终态后再推进两个轮询间隔（1.5s）确认无新轮询请求。
  await new Promise((r) => setTimeout(r, 1500))
  assert.equal(statusGets, getsAtReady, 'no extra polling requests after terminal ready')
})

test('S1-C rework 4 R4-02: import POST completing after switching to studio updates system, toolbar and canvas without revisiting; failure preserves error and retries once', async () => {
  let importPosts = 0
  let resolveImport = null
  let rejectImport = null
  let statusPayload = { ok: true, status: 'idle', references_ready: false, downloaded_bytes: 0, total_bytes: 0, progress: 0, target_dir: '/data/references' }
  const backend = makeBackend({
    refpack: () => statusPayload,
    custom: async (url, opts) => {
      if (url === '/manage/studio-api/api/studio/refpack/import' && opts.method === 'POST') {
        importPosts += 1
        return await new Promise((resolve, reject) => {
          resolveImport = resolve
          rejectImport = reject
        })
      }
      return null
    },
  })
  const { app, nodes } = loadConsoleApp({ route: backend.route })
  await app.bootConsole()
  nodes.set('studioCanvas', makeElement('studioCanvas'))
  nodes.set('studioToolbarHost', makeElement('studioToolbarHost'))
  const refreshCalls = []
  const canvasInstance = { draft: 'r4-02', selectedFrame: 'shot-2', refreshSettings: async () => {}, refreshRefPack: async (st) => { refreshCalls.push(st) } }
  app.state.studio.canvas = canvasInstance
  app.state.selectedAlbumId = 'a1'

  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)

  // 1) 发起导入 POST（挂起），在 POST 在途时切到工坊；期间 GET 若返回旧 idle + false 不得覆盖后续导入成功。
  const zip = new File([new Uint8Array([0x50, 0x4b, 0x03, 0x04])], 'references.zip', { type: 'application/zip' })
  const importPromise = app.importRefPackFile(zip)
  assert.equal(importPosts, 1)
  app.switchNav('studio')
  await waitUntil(() => !app.state.system.statusLoading)
  // 此时 POST 仍未返回：解决 POST 为成功（模拟服务器此时已完整就绪）。
  statusPayload = { ok: true, status: 'ready', references_ready: true, downloaded_bytes: 0, total_bytes: 6000, progress: 100, outfits_imported: 18, scenes_imported: 24, whitebox_imported: 12, target_dir: '/data/references' }
  resolveImport(jsonResponse(200, statusPayload))
  await importPromise

  // 无需二次导航，工具条和画廊必须自动就绪，草稿保留。
  assert.equal(app.state.system.refpack?.references_ready, true, 'import success must not be discarded by tab-switch GET')
  assert.equal(app.state.system.refpackBusy, '')
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('高清参考包已就绪'), 'toolbar updates automatically without revisiting system')
  assert.ok(refreshCalls.some((c) => c.references_ready === true), 'canvas updates automatically')
  assert.equal(app.state.studio.canvas, canvasInstance)
  assert.equal(canvasInstance.draft, 'r4-02')
  assert.equal(importPosts, 1, 'no duplicate import POST')

  // 2) 失败路径：再次发起导入，在途切页后 POST 失败 → 保留错误信息，不自动重发 POST，可手动重试。
  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)
  const importFailPromise = app.importRefPackFile(zip)
  assert.equal(importPosts, 2)
  app.switchNav('studio')
  await waitUntil(() => !app.state.system.statusLoading)
  rejectImport(new Error('network reset'))
  await importFailPromise
  assert.equal(app.state.system.refpackBusy, '', 'busy cleared after import failure')
  assert.ok(app.state.system.refpackMessage.includes('导入失败'), 'failure message preserved after tab switch')
  assert.ok(app.state.system.refpackMessage.includes('network reset'))
  assert.equal(importPosts, 2, 'must not auto-retry failed import POST')
})

test('S1-C rework 4 R4-03: download POST in flight survives rapid tab switches, force refresh and duplicate clicks', async () => {
  let downloadPosts = 0
  let resolveDownload = null
  let statusPayload = { ok: true, status: 'idle', references_ready: false, downloaded_bytes: 0, total_bytes: 0, progress: 0, target_dir: '/data/references' }
  const backend = makeBackend({
    refpack: () => statusPayload,
    downloadResponse: null,
    custom: async (url, opts) => {
      if (url === '/manage/studio-api/api/studio/refpack/download' && opts.method === 'POST') {
        downloadPosts += 1
        return await new Promise((resolve) => { resolveDownload = resolve })
      }
      return null
    },
  })
  const { app, nodes } = loadConsoleApp({ route: backend.route })
  await app.bootConsole()
  nodes.set('studioCanvas', makeElement('studioCanvas'))
  nodes.set('studioToolbarHost', makeElement('studioToolbarHost'))
  app.state.studio.canvas = { refreshSettings: async () => {}, refreshRefPack: async () => {} }

  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)
  const dlPromise = app.startRefPackDownload()
  // 重复点击被互斥忽略
  await app.startRefPackDownload()
  assert.equal(downloadPosts, 1, 'duplicate download click ignored')

  // 快速切页 + 强制刷新（GET 返回旧 idle），写操作不得丢失或被清掉忙态。
  app.switchNav('albums')
  app.switchNav('studio')
  await app.loadRefPackStatus({ force: true })
  assert.equal(app.state.system.refpackBusy, 'download', 'stale GET during POST must not clear download busy state')
  assert.equal(app.state.system.refpackPollTimer, 0, 'no background polling on non-system page')

  // POST 返回 downloading（已在非系统页）→ 不启动后台轮询，切回 system 可继续取得状态。
  statusPayload = { ok: true, status: 'downloading', references_ready: false, downloaded_bytes: 0, total_bytes: 6000, progress: 0, target_dir: '/data/references' }
  resolveDownload(jsonResponse(200, statusPayload))
  await dlPromise
  assert.equal(app.state.system.refpack?.status, 'downloading', 'download POST response must not be discarded by tab-switch GET')
  assert.equal(app.state.system.refpackPollTimer, 0, 'still no polling while on studio')
  assert.equal(downloadPosts, 1)
})
async function activePackFixture(read) {
  let posts = 0
  const backend = makeBackend({
    downloadResponse: () => {
      posts++
      return { ok: true, status: 'downloading', references_ready: false }
    },
    custom: async (url, opts) => {
      if (url !== '/manage/studio-api/api/studio/refpack/status') return null
      return posts ? read(opts) : jsonResponse(200, { ok: true, status: 'idle', references_ready: false })
    },
  })
  const harness = loadConsoleApp({ route: backend.route })
  const { app } = harness
  await app.bootConsole()
  app.switchNav('system')
  await waitUntil(() => !app.state.system.statusLoading)
  await app.startRefPackDownload()
  return { ...harness, posts: () => posts }
}

test('S1-C R4 followup: reentry shares an outstanding poll and resumes until ready', async () => {
  let reads = 0
  let release
  const { app, posts } = await activePackFixture(async () => {
    if (++reads === 1) {
      await new Promise(resolve => { release = resolve })
      return jsonResponse(200, { ok: true, status: 'extracting', references_ready: false })
    }
    return jsonResponse(200, { ok: true, status: 'ready', references_ready: true })
  })
  await waitUntil(() => release, 'first poll', 2000)
  app.switchNav('albums')
  app.switchNav('system')
  await new Promise(resolve => setImmediate(resolve))
  const concurrentReads = reads
  release()
  await waitUntil(() => app.state.system.refpack?.references_ready, 'resume polling after reentry', 2200)
  assert.equal(concurrentReads, 1)
  assert.equal(reads, 2)
  assert.equal(posts(), 1)
  assert.equal(app.state.system.refpackPollTimer, 0)
})

test('S1-C R4 followup: failed active GET enables card retry without repeating POST', async () => {
  let reads = 0
  const { app, nodes, posts } = await activePackFixture(() => ++reads === 1
    ? jsonResponse(503, { ok: false, error: 'temporary' })
    : jsonResponse(200, { ok: true, status: 'ready', references_ready: true }))
  await waitUntil(() => app.state.system.refpackError, 'poll error', 2000)
  const html = nodes.get('view-system').innerHTML
  assert.match(html, /id="refPackBadge">状态未核实/)
  assert.doesNotMatch(html, /id="refPackRefreshBtn"[^>]*disabled|id="refPackProgress"/)
  assert.match(html, /id="refPackDownloadBtn"[^>]*disabled/)
  assert.equal(app.state.system.refpackPollTimer, 0)
  await nodes.get('refPackRefreshBtn').onclick()
  assert.equal(posts(), 1)
  assert.equal(reads, 2)
  assert.equal(app.state.system.refpackBusy, '')
  assert.match(nodes.get('view-system').innerHTML, /已完整就绪/)
})

test('S1-C R4 followup: timed out GET releases retry and late result cannot roll back ready', async () => {
  let release, expire, signal
  const { app, nodes, window, context, posts } = await activePackFixture(opts => {
    if (release) return jsonResponse(200, { ok: true, status: 'ready', references_ready: true })
    signal = opts.signal
    return new Promise(resolve => { release = resolve })
  })
  context.AbortController = AbortController
  const original = window.setTimeout
  window.setTimeout = (fn, ms) => {
    if (ms === 15000) { expire = fn; return -1 }
    return original(fn, ms)
  }
  await waitUntil(() => release, 'status request pending', 2000)
  assert.equal(typeof expire, 'function')
  expire()
  await waitUntil(() => app.state.system.refpackError, 'timeout visible')
  assert.equal(signal.aborted, true)
  window.setTimeout = original
  await nodes.get('refPackRefreshBtn').onclick()
  release(jsonResponse(200, { ok: true, status: 'idle', references_ready: false }))
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(app.state.system.refpack.references_ready, true)
  assert.equal(posts(), 1)
})
