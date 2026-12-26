// V12-POLISH-03: Scene filter alignment to taxonomy.go (no custom input),
// character card interaction/layout polish, and header/sidebar IA tweaks.
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import { jsonResponse, loadConsoleApp } from './ux01-console-harness.js'

const repoRoot = path.resolve(import.meta.dirname, '../../..')
const staticDir = path.join(repoRoot, 'internal', 'manage', 'webui', 'static')

function readStatic(name) {
  return fs.readFileSync(path.join(staticDir, name), 'utf8')
}

function makeBaseRoute({
  chars,
  dailyItems = [],
  tryOnItems = [],
  authzMap = {},
  legacyPlans = [],
  boundSessionCount = 0,
  apiKeyConfigured = true,
  searchHook = null,
  failMe = false,
} = {}) {
  const defaultChars = chars || [
    { character_id: 'c1', display_name: '大肥鱼', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
  ]
  return async (url, opts = {}) => {
    const u = String(url)
    const method = (opts.method || 'GET').toUpperCase()
    if (u === '/manage/api/me') {
      if (failMe) throw new TypeError('Failed to fetch')
      return jsonResponse(200, {
        ok: true,
        space_id: 'space_default',
        pending: null,
        bindings: { count: boundSessionCount },
        characters: defaultChars,
      })
    }
    if (u.startsWith('/manage/api/legacy-album/probe')) {
      return jsonResponse(200, { ok: true, available: legacyPlans.length > 0, has_importable: legacyPlans.length > 0, plans: legacyPlans })
    }
    if (u === '/manage/api/settings') {
      return jsonResponse(200, {
        ok: true,
        api_key: { configured: apiKeyConfigured, source: apiKeyConfigured ? 'file' : 'none', masked: apiKeyConfigured ? 'sk-***' : '' },
        reference_pack: { ready: false, missing_dirs: [] },
        directories: {},
      })
    }
    if (u.startsWith('/manage/api/authorization/status')) {
      const m = u.match(/album_id=([^&]+)/)
      const aid = m ? decodeURIComponent(m[1]) : 'a1'
      const entry = authzMap[aid] || { granted: true, scopes: ['read', 'deliver'] }
      return jsonResponse(200, {
        ok: true,
        album_id: aid,
        host_state: 'bound',
        action: 'already_granted',
        can_confirm: false,
        target: { album_id: aid, granted: entry.granted, scopes: entry.scopes, is_default: true },
        binding: { binding_id: 'b' + '5'.repeat(32), space_id: 'space_default', status: 'active', revision: 1, grants: entry.granted ? [{ album_id: aid, scopes: entry.scopes, is_default: true }] : [] },
      })
    }
    if (u.includes('/photos/search') && method === 'POST') {
      const body = opts.body ? JSON.parse(opts.body) : {}
      if (searchHook) {
        const res = searchHook(body, u)
        if (res) return res
      }
      const purpose = body.purpose || body.must?.purpose
      const items = purpose === 'try_on' ? tryOnItems : dailyItems
      return jsonResponse(200, { data: { items, next_cursor: '', visible_count: items.length, match: 'exact' } })
    }
    if (u.startsWith('/manage/api/characters/') && u.includes('/album') && method === 'GET') {
      const m = u.match(/\/characters\/([^/]+)\/album/)
      const cid = m ? m[1] : 'c1'
      const ch = defaultChars.find((c) => c.character_id === cid) || defaultChars[0]
      const entry = authzMap[ch.album_id] || { granted: true, scopes: ['read', 'deliver'] }
      const sharingOn = Boolean(entry.granted && Array.isArray(entry.scopes) && entry.scopes.includes('deliver'))
      return jsonResponse(200, {
        data: {
          character_id: ch.character_id,
          album_id: ch.album_id,
          mode: ch.mode || 'standalone',
          timezone: 'Asia/Shanghai',
          revision: 1,
          configured: { sharing: { enabled: sharingOn, daily_limit: 12, daily_window_minutes: 60 }, generation: { agent_enabled: false } },
          effective: {},
          presets: [],
        },
      }, { ETag: '"1"' })
    }
    if (u.includes('/usage')) {
      return jsonResponse(200, { data: { day: '2026-12-21', sharing: { used: 0 }, generation: { used: 0, units_used: 0 } } })
    }
    return jsonResponse(200, { ok: true, data: {} })
  }
}

test('V12-027: album filter removes custom scene input, aligns taxonomy.go, and appends extra album scene_tags', async () => {
  const taxonomySrc = fs.readFileSync(path.join(repoRoot, 'internal', 'taxonomy', 'taxonomy.go'), 'utf8')
  const match = taxonomySrc.match(/var CanonicalSceneTags = \[\]string\{([\s\S]*?)\}/)
  assert.ok(match, 'CanonicalSceneTags must exist in taxonomy.go')
  const canonical = [...match[1].matchAll(/"([^"]+)"/g)].map((m) => m[1]).filter((t) => t !== 'default')

  const dailyItems = [
    { photo_id: 'p1', version_id: 'v1', purpose: 'daily', availability: 'current', visual_summary: '阳台喝咖啡', scene_tag: 'balcony', view: 'selfie', history: 'unshared', revision: 1 },
    { photo_id: 'p2', version_id: 'v2', purpose: 'daily', availability: 'current', visual_summary: '飘窗看书', scene_tag: 'window_sill', view: 'selfie', history: 'unshared', revision: 1 },
    { photo_id: 'p3', version_id: 'v3', purpose: 'daily', availability: 'current', visual_summary: '默认场景', scene_tag: 'default', view: 'selfie', history: 'unshared', revision: 1 },
  ]
  const { app, nodes } = loadConsoleApp({ route: makeBaseRoute({ dailyItems }) })
  await app.bootConsole()
  app.state.selectedAlbumId = 'a1'
  app.state.albumDetailOpen = true
  app.state.detailTab = 'album'
  app.renderAlbums()

  const html = nodes.get('view-albums').innerHTML
  assert.ok(!html.includes('id="albumSceneInput"'), 'custom scene input must not exist')
  assert.ok(!html.includes('placeholder="自定义场景"'), 'custom scene placeholder must not exist')
  for (const fake of ['living_room', 'bedroom', 'outdoor']) {
    assert.ok(!html.includes(`value="${fake}"`), `fictional option ${fake} must be removed`)
  }
  for (const tag of canonical) {
    assert.ok(html.includes(`value="${tag}"`), `canonical tag ${tag} from taxonomy.go must appear in select`)
  }
  assert.ok(html.includes('value="window_sill"'), 'non-default extra scene_tag from loaded photos must be appended')
  assert.ok(!html.includes('value="default"'), 'default tag must not be appended as an extra scene option')
})

test('V12-028: character card whole-card click/keyboard, badges outside cover, no timezone, dashed create card, clean import button', async () => {
  const dailyItems = [
    { photo_id: 'p1', version_id: 'v1', purpose: 'daily', availability: 'current', visual_summary: '沙发自拍', scene_tag: 'sofa', view: 'selfie', history: 'unshared', revision: 1 },
    { photo_id: 'p2', version_id: 'v2', purpose: 'daily', availability: 'current', visual_summary: '书桌自拍', scene_tag: 'desk', view: 'selfie', history: 'shared', revision: 1 },
  ]
  const tryOnItems = [
    { photo_id: 't1', version_id: 'tv1', purpose: 'try_on', availability: 'current', visual_summary: '针织开衫试穿', scene_tag: 'mirror', view: 'mirror', history: 'unshared', revision: 1 },
  ]
  const chars = [
    { character_id: 'c1', display_name: '关闭权限角色', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
    { character_id: 'c2', display_name: '仅查看角色', album_id: 'a2', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
    { character_id: 'c3', display_name: '可分享角色', album_id: 'a3', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
    { character_id: 'c4', display_name: '可补图角色', album_id: 'a4', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
  ]
  const authzMap = {
    a1: { granted: false, scopes: [] },
    a2: { granted: true, scopes: ['read'] },
    a3: { granted: true, scopes: ['read', 'deliver'] },
    a4: { granted: true, scopes: ['read', 'deliver', 'request_image'] },
  }
  const legacyPlans = [{ source_character: 'legacy1', display_name: '旧角色' }]
  const { app, nodes } = loadConsoleApp({ route: makeBaseRoute({ chars, dailyItems, tryOnItems, authzMap, legacyPlans }) })
  await app.bootConsole()
  app.renderAlbums()

  const html = nodes.get('view-albums').innerHTML
  assert.ok(!html.includes('album-cover-badges'), 'permission badge must be moved out of cover overlay')
  assert.ok(!html.includes('Asia/Shanghai'), 'timezone must not be shown on character card')
  assert.ok(!html.includes('共 4 个角色'), 'duplicate character count subtitle must be removed')
  assert.ok(!html.includes('import-entry-badge'), 'numeric badge on import button must be removed')
  assert.ok(!html.includes('>导入角色</button>'), 'V12-041-A: old 导入角色 button is temporarily hidden until 041-C/D')

  for (const label of ['仅保存', '仅查看相册', '查看并分享照片', '查看、分享与按需补拍']) {
    assert.ok(html.includes(label), `compact permission label ${label} must exist`)
  }
  assert.ok(html.includes('日常 2 · 试穿 1'), 'card footer must show daily/try-on counts')
  assert.ok(html.includes('id="gridCreateAlbumCard"'), 'dashed create album card must exist')
  assert.ok(html.includes('album-card-new'), 'dashed create card class must exist')

  // Verify keyboard accessibility & whole-card click wiring in markup & source
  assert.ok(html.includes('data-open-album="a1" tabindex="0" role="button"'), 'album card must be keyboard focusable role=button')
  assert.ok(html.includes('aria-label="进入 关闭权限角色 的相册"'), 'album card must have descriptive aria-label')
  const appSrc = readStatic('app.js')
  assert.ok(appSrc.includes('e.target.closest("button, a, input, select")'), 'whole-card click must ignore nested interactive controls')
  assert.ok(appSrc.includes('e.key === "Enter" || e.key === " "'), 'album card must respond to Enter and Space')
})

test('V12-029: rename to 相册策略, compact 4/4 guide pill, high-contrast theme button, reconnect click', async () => {
  const html = readStatic('index.html')
  const css = readStatic('styles.css')
  assert.ok(html.includes('相册策略'), 'sidebar nav must use 相册策略')
  assert.ok(!html.includes('设置与用量'), 'index.html must not keep old label 设置与用量')
  assert.ok(html.includes('data-nav="settings"') && html.includes('data-nav="system"'), 'settings and system remain separate')

  // High-contrast neutral active theme button (no blue accent)
  assert.ok(css.includes('.theme-btn[aria-pressed="true"]'), 'theme active rule must exist')
  assert.ok(css.includes('background: var(--primary);') && css.includes('color: var(--ink);'), 'active theme button must use high-contrast neutral inverted colors')

  // 4/4 all-done compact pill & click to reopen
  const dailyItems = [{ photo_id: 'p1', version_id: 'v1', purpose: 'daily', availability: 'current', visual_summary: '测试', scene_tag: 'sofa', view: 'selfie', history: 'unshared', revision: 1 }]
  const { app, nodes } = loadConsoleApp({ route: makeBaseRoute({ dailyItems, boundSessionCount: 1, apiKeyConfigured: true }) })
  await app.bootConsole()

  const toggle = nodes.get('guideToggleBtn')
  assert.equal(app.state.guide.allDone, true)
  assert.equal(toggle.classList.contains('is-all-done-compact'), true, '4/4 collapsed guide must use compact class')
  assert.equal(toggle.title, '4 步上手已完成，点击可重看')
  toggle.onclick()
  assert.equal(toggle.classList.contains('is-all-done-compact'), false, 'clicking compact guide pill must expand it')
  assert.equal(nodes.get('onboardingShell').hidden, false)

  // Settings view title renamed
  app.switchNav('settings')
  assert.ok(nodes.get('view-settings').innerHTML.includes('<h1>相册策略</h1>'))

  // Disconnected status pill triggers reconnect
  let meCalls = 0
  const offlineApp = loadConsoleApp({
    route: async (url, opts) => {
      if (String(url) === '/manage/api/me') {
        meCalls++
        if (meCalls === 1) throw new TypeError('Failed to fetch')
        return jsonResponse(200, { ok: true, space_id: 'space_default', pending: null, characters: [] })
      }
      return makeBaseRoute()(url, opts)
    },
  })
  await offlineApp.app.bootConsole()
  assert.equal(offlineApp.app.state.online, false)
  assert.ok(offlineApp.nodes.get('authStatusBtn').title.includes('点击重新连接'))
  await offlineApp.nodes.get('authStatusBtn').onclick()
  assert.equal(offlineApp.app.state.online, true)
  assert.ok(meCalls >= 2)
})
