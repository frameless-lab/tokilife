import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'

import { mountFeiyuPlugin } from '../src/plugin.js'
import { AlbumSearchRefStore, executeAlbumSearch } from '../src/album-search.js'
import { mapRequestError } from '../src/album-request.js'
import { createHostMock, createHarnessConfig, attachSessionHarness, attachHarnessToMock, assertValidDshToolGuidance, DSH_SECTION_ORDERS } from './session-harness.js'
import { loadConsoleApp, jsonResponse } from './ux01-console-harness.js'

test('W3-F Part 1: all 3 album tools carry explicit anti-local-disk-search boundary in description and guidance', async () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-w3f-tools-'))
  try {
    const mock = createHostMock()
    const shareStatePath = path.join(dir, 'share.json')
    const { sessionBindingsPath } = createHarnessConfig(shareStatePath)
    const fakeFetch = async () => new Response(JSON.stringify({
      data: { characters: [{ character_id: 'c-w3f', album_id: 'alb-w3f', scopes: ['read', 'deliver', 'generate'] }] },
    }), { status: 200 })
    const mounted = mountFeiyuPlugin(mock.ctx, {
      role: 'host',
      coreBaseUrl: 'http://127.0.0.1:7866',
      v2HostToken: 'tok-w3f',
      sessionBindingsPath,
      shareStatePath,
      autoStartCore: false,
      autoBootstrapLocal: false,
    }, {
      coreClient: { close() {} },
      fetchImpl: fakeFetch,
      startManageHandoffWorker: () => ({ enabled: false, stop() {}, done: Promise.resolve() }),
    })
    const harness = attachSessionHarness({
      mock,
      mounted,
      baseUrl: 'http://127.0.0.1:7866',
      hostToken: 'tok-w3f',
      fetchImpl: fakeFetch,
    })
    attachHarnessToMock(mock, harness)

    const agent = { id: 'agent-w3f', session: { id: 'sess-w3f' } }
    for (const toolName of ['album_search', 'album_share', 'album_request_image']) {
      const tool = await harness.ensureTool(agent, toolName, { character_id: 'c-w3f' })
      assert.ok(tool, `${toolName} must be mounted`)
      assert.match(tool.description, /严禁.*本地文件搜索/u, `${toolName}.description must forbid local file search`)
      assert.match(tool.description, /glob|磁盘/u, `${toolName}.description must forbid glob/disk scanning`)
      assert.equal(typeof tool.guidance, 'object', `${toolName} must expose ToolGuidance object`)
      assert.notEqual(tool.guidance, null, `${toolName}.guidance must not be null`)
      const resolved = assertValidDshToolGuidance(tool)
      assert.ok(resolved, `${toolName}.guidance must resolve to a valid prompt section`)
      assert.equal(Number.isFinite(resolved.order), true, `${toolName}.guidance.order must map to a finite number`)
      assert.equal(resolved.order, DSH_SECTION_ORDERS[tool.guidance.order])
      assert.equal(typeof tool.guidance.text, 'string', `${toolName}.guidance.text must be a string`)
      assert.match(tool.guidance.text, /严禁.*本地文件搜索/u, `${toolName}.guidance.text must forbid local file search`)
      assert.match(tool.guidance.text, /最多执行\s*1\s*次无过滤宽查/u, `${toolName}.guidance.text must cap unfiltered fallback to 1`)
      assert.match(tool.guidance.text, /retryable: false.*停止调用任何相册工具.*不得重试下单.*不得猜测角色 ID.*如实回复/u)
      assert.equal(typeof tool.guidance.retirement, 'string', `${toolName}.guidance.retirement must be a non-empty string`)
      assert.ok(tool.guidance.retirement.trim().length > 0)
    }

    const searchTool = await harness.ensureTool(agent, 'album_search', { character_id: 'c-w3f' })
    assert.match(searchTool.description, /最多执行\s*1\s*次无过滤宽查/u)
    assert.match(searchTool.description, /严禁死循环反复重试/u)

    mounted.cleanup()
  } finally {
    fs.rmSync(dir, { recursive: true, force: true })
  }
})

test('W3-H: bound image requests stop before HTTP on non-retryable errors, isolated by turn and session', async t => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-w3h-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  const mock = createHostMock()
  const shareStatePath = path.join(dir, 'share.json')
  const { sessionBindingsPath } = createHarnessConfig(shareStatePath)
  const baseUrl = 'http://127.0.0.1:7866'
  const calls = []
  const orders = []
  let failure = 'reference_missing'
  const fetchImpl = async (url, opts = {}) => {
    calls.push(url)
    if (url.endsWith('/v2/me')) return Response.json({ data: { characters: [
      { character_id: 'c1', album_id: 'a1', scopes: ['read', 'request_image'] },
      { character_id: 'c2', album_id: 'a2', scopes: ['read', 'request_image'] },
    ] } })
    if (url.includes('/generations?')) return Response.json({ data: { items: [] } })
    if (url.endsWith('/generations')) {
      orders.push(opts.headers['Idempotency-Key'])
      if (failure === 'busy') return Response.json({ error: { code: 'busy', retryable: true } }, { status: 503 })
      if (failure) return Response.json({ error: { code: failure, retryable: false } }, {
        status: failure === 'limit_reached' ? 429 : failure === 'unauthorized' ? 401 : 409,
      })
      return Response.json({ data: { task_id: 'accepted', state: 'queued' } }, { status: 202 })
    }
    throw new Error('unexpected route')
  }
  const mounted = mountFeiyuPlugin(mock.ctx, {
    role: 'host', coreBaseUrl: baseUrl, v2HostToken: 'test-host', sessionBindingsPath, shareStatePath,
    autoStartCore: false, autoBootstrapLocal: false,
  }, {
    coreClient: { close() {} }, fetchImpl,
    startManageHandoffWorker: () => ({ enabled: false, stop() {}, done: Promise.resolve() }),
  })
  t.after(() => mounted.cleanup())
  const harness = attachSessionHarness({ mock, mounted, baseUrl, hostToken: 'test-host', fetchImpl })
  const agent = { id: 'host', session: { id: 'one' } }
  const other = { id: 'host', session: { id: 'two' } }
  const tools = await harness.bindAgent(agent, 'a1', 'c1')
  const otherTools = await harness.bindAgent(other, 'a1', 'c1')
  const start = turn => {
    for (const fn of mock.listeners.get('session/event')) fn(agent.session, { type: 'turn/start', data: { turn } })
  }
  const args = { scene: '厨房', visual_intent: '在厨房泡咖啡' }
  const request = async (extra = {}) => JSON.parse(await tools.get('album_request_image').execute({ ...args, ...extra }, { agent }))
  start(1)
  calls.length = 0
  const [first, blocked] = await Promise.all([request(), request({ scene: '卧室' })])
  assert.equal(first.error.code, 'reference_missing')
  assert.match(first.guidance, /立即停止调用任何相册工具.*不得猜测角色 ID/u)
  assert.equal(orders.length, 1)
  assert.equal(calls.length, 3, 'only one /me, R15 lookup and R14 submission')
  assert.equal(blocked.error.code, first.error.code)
  assert.equal(blocked.error.retryable, false)
  assert.equal(blocked.error.already_failed_this_turn, true)
  assert.match(blocked.error.message, /已阻止重复调用.*立即停止调用工具.*自然语言.*检查配置/u)
  start(1)
  assert.equal((await request({ character_id: 'c2' })).error.already_failed_this_turn, true)
  assert.equal(calls.length, 3)
  failure = ''
  assert.equal(JSON.parse(await otherTools.get('album_request_image').execute(args, { agent: other })).ok, true)
  start(2)
  assert.equal((await request({ character_id: 'c1' })).ok, true)
  assert.notEqual(orders[2], orders[0], 'a rejected receipt must not be replayed after fixing configuration')
  const beforeGuess = calls.length
  for (const character_id of ['unknown', 'c2']) {
    const search = JSON.parse(await tools.get('album_search').execute({ character_id }, { agent }))
    assert.equal(search.error.code, 'forbidden')
    assert.match(search.guidance, /不得猜测角色 ID/u)
  }
  assert.equal((await request({ character_id: 'c2' })).error.code, 'forbidden')
  assert.equal((await request()).error.already_failed_this_turn, true)
  assert.equal(calls.length, beforeGuess)
  for (const [index, code] of ['unauthorized', 'limit_reached', 'other_failure'].entries()) {
    start(3 + index)
    failure = code
    const result = await request()
    assert.equal(result.error.retryable, false)
    if (code !== 'other_failure') assert.equal(result.error.code, code)
    const before = calls.length
    assert.equal((await request()).error.already_failed_this_turn, true)
    assert.equal(calls.length, before)
  }
  start(6)
  failure = 'busy'
  assert.equal((await request()).error.retryable, true)
  failure = ''
  assert.equal((await request()).ok, true)
  assert.equal(orders.at(-1), orders.at(-2))
})

test('W3-G: DSH tool registration mock rejects invalid guidance shapes (string, missing/numeric/unknown order, invalid text/retirement)', () => {
  const invalidCases = [
    { label: 'plain string guidance', spec: { name: 'album_search', guidance: 'plain string' }, match: /order must be a finite number/u },
    { label: 'missing order', spec: { name: 'album_search', guidance: { text: 'rule' } }, match: /order must be a finite number/u },
    { label: 'raw numeric order (not PromptSectionOrderName)', spec: { name: 'album_search', guidance: { order: 3100, text: 'rule' } }, match: /order must be a finite number/u },
    { label: 'unknown order name', spec: { name: 'album_search', guidance: { order: 'UNKNOWN_SECTION', text: 'rule' } }, match: /order must be a finite number/u },
    { label: 'non-finite NaN order', spec: { name: 'album_search', guidance: { order: Number.NaN, text: 'rule' } }, match: /order must be a finite number/u },
    { label: 'missing text', spec: { name: 'album_search', guidance: { order: 'MCP_SERVERS' } }, match: /text must be a string or function/u },
    { label: 'whitespace retirement', spec: { name: 'album_search', guidance: { order: 'MCP_SERVERS', text: 'rule', retirement: '   ' } }, match: /retirement.*nonempty/u },
  ]
  for (const tc of invalidCases) {
    assert.throws(() => assertValidDshToolGuidance(tc.spec), tc.match, `expected rejection for ${tc.label}`)
  }
  const valid = assertValidDshToolGuidance({
    name: 'album_search',
    guidance: { section: 'tool:tokilife_album', order: 'MCP_SERVERS', text: 'valid rule', retirement: 'retired' },
  })
  assert.deepEqual(valid, { section: 'tool:tokilife_album', order: DSH_SECTION_ORDERS.MCP_SERVERS })
  assert.equal(assertValidDshToolGuidance({ name: 'plain_tool' }), null)
})

test('W3-F Part 1: album_search filtered zero-hit returns explicit anti-escalation hint without breaking fields', async () => {
  const refs = new AlbumSearchRefStore()
  const makeFetch = (items) => async (url) => {
    const u = String(url)
    if (u.endsWith('/v2/me')) {
      return new Response(JSON.stringify({
        data: { characters: [{ character_id: 'c1', album_id: 'alb1', scopes: ['read', 'deliver'] }] },
      }), { status: 200 })
    }
    return new Response(JSON.stringify({
      data: {
        match: items.length > 0 ? 'exact' : 'none',
        items,
        missing: items.length > 0 ? [] : ['keyword:不存在的画面'],
        alternatives: [],
        shareability: { state: 'allowed', reasons: [] },
      },
    }), { status: 200 })
  }

  const zeroHit = await executeAlbumSearch({
    args: { keywords: ['不存在的画面'] },
    token: 'tok-test',
    baseUrl: 'http://127.0.0.1:7866',
    fetchImpl: makeFetch([]),
    sessionKey: 'sess-zero',
    refs,
  })
  assert.equal(zeroHit.ok, true)
  assert.equal(zeroHit.data.match, 'none')
  assert.deepEqual(zeroHit.data.items, [])
  assert.deepEqual(zeroHit.data.missing, ['keyword:不存在的画面'])
  assert.deepEqual(zeroHit.data.alternatives, [])
  assert.equal(zeroHit.data.shareability.state, 'allowed')
  assert.match(zeroHit.data.next_step_hint, /无过滤调用一次\s*album_search/u)
  assert.match(zeroHit.data.next_step_hint, /严禁使用文件搜索工具扫描本地磁盘/u)
  assert.match(zeroHit.data.next_step_hint, /generate_image/u)
  assert.match(zeroHit.data.boundary_note, /严禁调用本地文件搜索/u)
  assert.match(zeroHit.data.boundary_note, /generate_image/u)
  assert.doesNotMatch(JSON.stringify(zeroHit), /已发送|发图|附图|补图|生成|马上发/u)

  const hit = await executeAlbumSearch({
    args: { keywords: ['热饮'] },
    token: 'tok-test',
    baseUrl: 'http://127.0.0.1:7866',
    fetchImpl: makeFetch([{
      photo_id: 'p1', version_id: 'v1', visual_summary: '傍晚 · 客厅沙发 · 第一人称随手拍',
      matched: ['热饮'], history: 'unshared',
    }]),
    sessionKey: 'sess-hit',
    refs,
  })
  assert.equal(hit.ok, true)
  assert.equal(hit.data.items.length, 1)
  assert.equal(hit.data.next_step_hint, undefined)
  assert.equal(hit.data.boundary_note, undefined)
})

test('W3-I: blurred permission drafts survive poll and foreground until saved', async () => {
  let saved = false
  let reads = 0
  const route = async (url) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: [
      { character_id: 'c_a', display_name: '阿渔', album_id: 'alb_a', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
    ] })
    if (url.startsWith('/manage/api/sessions/snapshot')) return jsonResponse(200, { sessions: [] })
    if (url.startsWith('/manage/api/authorization/status')) {
      reads++
      return jsonResponse(200, { target: { granted: true, scopes: saved ? ['read', 'deliver', 'request_image'] : ['read', 'deliver'] },
        can_confirm: !saved, host_state: 'bound' })
    }
    if (url === '/manage/api/authorization/confirm') {
      saved = true
      return jsonResponse(200, { operation: { outcome: 'granted' } })
    }
    return stubBase(url) || jsonResponse(200, { data: { items: [] } })
  }
  const { app, document, window } = loadConsoleApp({ route })
  app.bindStaticEvents()
  await app.bootConsole()
  const panel = document.getElementById('view-access')
  const input = { tagName: 'INPUT', value: 'read_deliver_request_image', checked: true }
  panel.querySelectorAll = selector => selector.includes('accessTier') ? [input] : []
  app.switchNav('access')
  await app.loadAccessStatus()
  assert.equal(app.state.access.tier, 'read_deliver', JSON.stringify(app.state.access))
  const pending = app.silentRefreshActiveView('poll', { force: true })
  document.activeElement = input
  input.onchange()
  document.activeElement = null
  await pending
  await new Promise(resolve => setImmediate(resolve))
  const before = reads
  window.dispatchEvent('focus')
  document.dispatchEvent('visibilitychange')
  assert.equal(await app.silentRefreshActiveView('poll', { force: true }), false)
  assert.equal(await app.silentRefreshActiveView('foreground', { force: true }), false)
  assert.equal(reads, before)
  assert.equal(app.state.access.tier, input.value)
  assert.match(panel.innerHTML, /value="read_deliver_request_image" checked/)
  await app.confirmAuthorization()
  assert.equal(saved, true)
  assert.equal(await app.silentRefreshActiveView('poll', { force: true }), true)
  assert.ok(reads > before)
  assert.equal(app.state.access.tier, input.value)
  app.abortAllReadRequests()
})

test('W3-I: policy checkboxes and system inputs stay dirty after blur and release on reset or save', async () => {
  const { app, document, window } = loadConsoleApp({ route: async url => stubBase(url) || jsonResponse(200, {}) })
  app.bindStaticEvents()
  const el = id => document.getElementById(id)
  const album = { characterId: 'c_a', albumId: 'alb_a', characterName: '小蓝' }
  Object.assign(app.state, { activeNav: 'settings', loading: false, me: {}, albums: [album], selectedAlbumId: album.albumId })
  app.state.policy.albumId = album.albumId
  app.applyPolicyDetail(album, { album_id: album.albumId, configured: {
    sharing: { enabled: true }, generation: { agent_enabled: false },
  } }, '"1"')
  app.renderSettings()
  el('policyAgentEnabled').onchange({ target: { checked: true } })
  document.activeElement = null
  window.dispatchEvent('focus')
  document.dispatchEvent('visibilitychange')
  assert.equal(app.canSilentRefreshSafely(), false)
  assert.equal(app.state.policy.draft.agent_enabled, true)
  el('policyResetBtn').onclick()
  assert.equal(app.canSilentRefreshSafely(), true)

  app.state.activeNav = 'system'
  app.state.system.loaded = true
  app.state.system.tzMode = 'manual'
  app.renderSystem()
  el('sysTzManualSelect').onchange({ target: { value: 'Asia/Shanghai' } })
  assert.equal(app.canSilentRefreshSafely(), false)
  el('sysTzSaveBtn').onclick()
  assert.equal(app.canSilentRefreshSafely(), true)
  el('genModelInput').oninput({ target: { value: 'draft-model' } })
  await app.loadSettingsData()
  app.renderSystem()
  assert.equal(app.state.settings.genModelDraft, 'draft-model')
  assert.equal(app.canSilentRefreshSafely(), false)
  app.abortAllReadRequests()
})

function stubBase(url) {
  if (url === '/manage/api/settings') return jsonResponse(200, { api_key: { configured: true }, generation: {} })
  if (url === '/manage/api/refpack/status') return jsonResponse(200, { references_ready: false })
  if (url === '/manage/api/legacy/status') return jsonResponse(200, { available: false })
  if (url === '/manage/api/recycle-bin') return jsonResponse(200, { data: { counts: { total: 0 }, characters: [], photos: [] } })
  if (url.startsWith('/manage/api/authorization/status')) {
    return jsonResponse(200, { target: { granted: true, scopes: ['read', 'deliver'] }, host_state: 'bound', action: 'none', can_confirm: false })
  }
  if (url.startsWith('/manage/api/albums/') && !url.includes('/photos/')) {
    return jsonResponse(200, { data: { album_id: 'alb_a', sharing_enabled: true } })
  }
  return null
}

test('W3-F Part 2: studio save extracts rich Chinese semantic tags into tags while keeping card summary concise', async () => {
  const chars = [
    { character_id: 'c_a', display_name: '阿渔', album_id: 'alb_a', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
  ]
  const captured = []
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url.includes('/api/studio/file')) {
      return new Response(new Uint8Array([137, 80, 78, 71]), { status: 200, headers: { 'Content-Type': 'image/png' } })
    }
    if (url === '/manage/api/albums/alb_a/photo-versions' && opts.method === 'POST') {
      const entries = {}
      for (const [k, v] of opts.body.entries()) {
        entries[k] = typeof v === 'string' ? v : `[File:${v.name}]`
      }
      captured.push(entries)
      return jsonResponse(201, { data: { version_id: 'v-new' } })
    }
    if (url.endsWith('/photos/search')) return jsonResponse(200, { data: { match: 'exact', items: [], visible_count: 0, next_cursor: '' } })
    const base = stubBase(url)
    if (base) return base
    throw new Error('Unexpected route: ' + url)
  }

  const { app } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.selectedAlbumId = 'alb_a'

  await app.saveStudioOutputToAlbum({
    shot_id: 'shot_04_evening_drink',
    preset_id: 'life_photo_pro',
    scene_tag: 'sofa',
    time_slot: 'evening',
    scene_name: '客厅沙发窗边',
    quick_tags: ['+ 举杯露袖口', '+ 傍晚暖光', '+ 严禁露脸与写实漂移'],
    prompt: '第一人称手持热饮杯和咖啡随手拍，茶几上搭着毛毯，穿着长裤和袜子。严格保持图1中的角色特征，Camera constraint: no face.',
    url: '/api/studio/file?p=shot_04.png',
    output_rel_path: 'shot_04.png',
  })

  assert.equal(captured.length, 1)
  const form = captured[0]
  assert.equal(form.visual_summary, '傍晚 · 客厅沙发 · 第一人称随手拍')
  assert.equal(app.formatPhotoCardSummary(form.visual_summary), '傍晚 · 客厅沙发 · 第一人称随手拍')
  const tags = JSON.parse(form.tags)
  for (const expected of ['傍晚', '客厅', '沙发', '随手拍', '热饮', '咖啡', '茶几', '毛毯', '长裤', '袜子', '窗边', '举杯']) {
    assert.ok(tags.includes(expected), `expected tag ${expected} in ${JSON.stringify(tags)}`)
  }
  const tagText = tags.join(',')
  assert.equal(tagText.includes('Camera constraint'), false)
  assert.equal(tagText.includes('图1'), false)
  assert.equal(tagText.includes('严禁露脸'), false)
  app.abortAllReadRequests()
})

test('W3-F Part 3: console auto-refreshes binding and photo delivery state on nav/visibility/focus without disrupting modals or inputs', async () => {
  const chars = [
    { character_id: 'c_a', display_name: '阿渔', album_id: 'alb_a', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
  ]
  let sessionFetchCount = 0
  let albumSearchCount = 0
  let bindingStatus = 'pending_next_turn'
  let photoHistory = 'unshared'

  const route = async (url) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url.startsWith('/manage/api/sessions/snapshot')) {
      sessionFetchCount++
      return jsonResponse(200, {
        sessions: [{ session_id: 'sess-1', title: '日常对话', binding_state: bindingStatus, album_id: 'alb_a' }],
      })
    }
    if (url.endsWith('/photos/search')) {
      albumSearchCount++
      return jsonResponse(200, {
        data: {
          match: 'exact',
          items: [{ photo_id: 'p1', version_id: 'v1', purpose: 'daily', visual_summary: '傍晚 · 客厅沙发 · 第一人称随手拍', history: photoHistory }],
          visible_count: 1,
          next_cursor: '',
        },
      })
    }
    const base = stubBase(url)
    if (base) return base
    throw new Error('Unexpected route: ' + url)
  }

  const { app, document, window } = loadConsoleApp({ route })
  app.bindStaticEvents()
  await app.bootConsole()

  // 1. Switch to access: loads sessions snapshot.
  app.switchNav('access')
  await new Promise((r) => setTimeout(r, 20))
  assert.equal(sessionFetchCount, 1)
  assert.equal(app.state.sessions.data.sessions[0].binding_state, 'pending_next_turn')

  // 2. Backend updates binding state; switching away and back to access auto-refreshes without F5.
  bindingStatus = 'active'
  app.switchNav('settings')
  app.switchNav('access')
  await new Promise((r) => setTimeout(r, 20))
  assert.equal(sessionFetchCount, 2)
  assert.equal(app.state.sessions.data.sessions[0].binding_state, 'active')

  // 3. Non-disruptive guard: open modal or focused input blocks silent refresh.
  app.openModal('importPhotoModal')
  assert.equal(app.canSilentRefreshSafely(), false)
  const blockedByModal = await app.silentRefreshActiveView('poll', { force: true })
  assert.equal(blockedByModal, false)
  app.closeModal('importPhotoModal')

  document.activeElement = { tagName: 'INPUT' }
  assert.equal(app.canSilentRefreshSafely(), false)
  const blockedByInput = await app.silentRefreshActiveView('poll', { force: true })
  assert.equal(blockedByInput, false)
  document.activeElement = null

  // 4. Studio view is never touched by silent refresh.
  app.state.studio.canvas = { setTargetAlbum() {}, refreshSettings: async () => {} }
  app.switchNav('studio')
  assert.equal(app.canSilentRefreshSafely(), false)

  // 5. Switch to albums, backend marks photo shared; visibilitychange hidden -> visible refreshes delivery state.
  app.switchNav('albums')
  await new Promise((r) => setTimeout(r, 20))
  const searchCountBefore = albumSearchCount
  photoHistory = 'shared'

  document.visibilityState = 'hidden'
  document.dispatchEvent('visibilitychange')
  document.visibilityState = 'visible'
  // Force foreground refresh past throttle.
  const refreshed = await app.silentRefreshActiveView('foreground', { force: true })
  assert.equal(refreshed, true)
  assert.ok(albumSearchCount > searchCountBefore)
  assert.equal(app.state.albums[0].dailyPhotos[0].history, 'shared')

  // Window focus event is wired and respects throttle (immediate second call does not spam).
  const countAfterForeground = albumSearchCount
  window.dispatchEvent('focus')
  await new Promise((r) => setTimeout(r, 20))
  assert.equal(albumSearchCount, countAfterForeground, 'throttle must suppress immediate duplicate foreground refresh')

  app.abortAllReadRequests()
})

test('W3-J: forbid generic image-gen fallback and clarify single-turn vs cross-turn recovery semantics', async t => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-w3j-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  const mock = createHostMock()
  const shareStatePath = path.join(dir, 'share.json')
  const { sessionBindingsPath } = createHarnessConfig(shareStatePath)
  const baseUrl = 'http://127.0.0.1:7866'
  let httpCalls = 0
  let failure = 'reference_missing'
  const fetchImpl = async (url) => {
    httpCalls++
    if (url.endsWith('/v2/me')) {
      return Response.json({ data: { characters: [{ character_id: 'c1', album_id: 'a1', scopes: ['read', 'deliver', 'request_image'] }] } })
    }
    if (url.includes('/generations?')) return Response.json({ data: { items: [] } })
    if (url.endsWith('/generations')) {
      if (failure) return Response.json({ error: { code: failure, retryable: false } }, { status: 409 })
      return Response.json({ data: { task_id: 'task-w3j-ok', state: 'queued' } }, { status: 202 })
    }
    throw new Error(`unexpected route: ${url}`)
  }
  const mounted = mountFeiyuPlugin(mock.ctx, {
    role: 'host', coreBaseUrl: baseUrl, v2HostToken: 'tok-w3j', sessionBindingsPath, shareStatePath,
    autoStartCore: false, autoBootstrapLocal: false,
  }, {
    coreClient: { close() {} }, fetchImpl,
    startManageHandoffWorker: () => ({ enabled: false, stop() {}, done: Promise.resolve() }),
  })
  t.after(() => mounted.cleanup())
  const harness = attachSessionHarness({ mock, mounted, baseUrl, hostToken: 'tok-w3j', fetchImpl })
  const agent = { id: 'host-w3j', session: { id: 'sess-w3j' } }
  const tools = await harness.bindAgent(agent, 'a1', 'c1')

  // 1. All 3 tools and shared ALBUM_TOOL_GUIDANCE forbid generic image-gen fallback and keep W3-G shape.
  for (const name of ['album_search', 'album_share', 'album_request_image']) {
    const tool = tools.get(name)
    assert.ok(tool, `${name} must be mounted`)
    assert.match(tool.description, /generate_image/u, `${name}.description must forbid generate_image fallback`)
    assert.match(tool.description, /仅能通过\s*TokiLife\s*相册工具/u, `${name}.description must restrict role photos to TokiLife album tools`)
    const resolved = assertValidDshToolGuidance(tool)
    assert.deepEqual(resolved, { section: 'tool:tokilife_album', order: DSH_SECTION_ORDERS.MCP_SERVERS })
    assert.match(tool.guidance.text, /generate_image/u)
    assert.match(tool.guidance.text, /create_image/u)
    assert.match(tool.guidance.text, /text_to_image/u)
    assert.match(tool.guidance.text, /仅约束当前这一轮对话.*立即停止/u)
    assert.match(tool.guidance.text, /后续新一轮对话.*不要因旧聊天记录里的历史失败而直接放弃.*重新发起/u)
  }
  assert.match(tools.get('album_request_image').description, /仅约束当前这一轮对话.*后续新轮次/u)

  // 2. mapRequestError attaches non-retryable guidance only when retryable === false.
  const nonRetryable = mapRequestError(409, 'reference_missing')
  assert.equal(nonRetryable.error.retryable, false)
  assert.match(nonRetryable.error.message, /generate_image/u)
  assert.match(nonRetryable.error.message, /仅约束当前这一轮对话/u)
  assert.match(nonRetryable.error.message, /后续新一轮对话.*重新发起/u)
  const retryable = mapRequestError(503, '')
  assert.equal(retryable.error.retryable, true)
  assert.equal(retryable.error.message, undefined)

  // 3. Same-turn circuit breaker blocks with 0 extra HTTP calls; new turn/start resets and succeeds.
  const startTurn = turn => {
    for (const fn of mock.listeners.get('session/event')) fn(agent.session, { type: 'turn/start', data: { turn } })
  }
  const req = () => tools.get('album_request_image').execute({ scene: '厨房', visual_intent: '在厨房泡茶' }, { agent }).then(JSON.parse)
  startTurn(1)
  httpCalls = 0
  const first = await req()
  assert.equal(first.ok, false)
  assert.equal(first.error.code, 'reference_missing')
  assert.equal(first.error.retryable, false)
  assert.match(first.error.message, /generate_image/u)
  assert.match(first.error.message, /后续新一轮对话/u)
  assert.match(first.guidance, /generate_image/u)
  assert.match(first.guidance, /后续新一轮对话/u)
  const callsAfterFirst = httpCalls

  const blocked = await req()
  assert.equal(httpCalls, callsAfterFirst, 'same-turn circuit breaker must make 0 extra Core HTTP calls')
  assert.equal(blocked.error.already_failed_this_turn, true)
  assert.match(blocked.error.message, /generate_image/u)
  assert.match(blocked.error.message, /仅约束当前这一轮对话.*后续新轮次会自动解除/u)

  failure = ''
  startTurn(2)
  const recovered = await req()
  assert.equal(recovered.ok, true)
  assert.equal(recovered.data.state, 'queued')
  assert.match(recovered.data.guidance, /本轮必须立即停止一切工具调用/u)
  assert.match(recovered.data.guidance, /严禁调用任何终端、Shell/u)
  assert.match(recovered.data.guidance, /sleep/iu)
  assert.match(recovered.data.guidance, /album_search/u)
})

test('W3-K: forbid terminal/shell wait polling in guidance, tool description, and queued payload', async t => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-w3k-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  const mock = createHostMock()
  const shareStatePath = path.join(dir, 'share.json')
  const { sessionBindingsPath } = createHarnessConfig(shareStatePath)
  const baseUrl = 'http://127.0.0.1:7866'
  const fetchImpl = async (url) => {
    if (url.endsWith('/v2/me')) {
      return Response.json({ data: { characters: [{ character_id: 'c1', album_id: 'a1', scopes: ['read', 'deliver', 'request_image'] }] } })
    }
    if (url.includes('/generations?')) return Response.json({ data: { items: [] } })
    if (url.endsWith('/generations')) {
      return Response.json({ data: { task_id: 'task-w3k-q', state: 'queued', decision: 'accepted' } }, { status: 202 })
    }
    throw new Error(`unexpected route: ${url}`)
  }
  const mounted = mountFeiyuPlugin(mock.ctx, {
    role: 'host', coreBaseUrl: baseUrl, v2HostToken: 'tok-w3k', sessionBindingsPath, shareStatePath,
    autoStartCore: false, autoBootstrapLocal: false,
  }, {
    coreClient: { close() {} }, fetchImpl,
    startManageHandoffWorker: () => ({ enabled: false, stop() {}, done: Promise.resolve() }),
  })
  t.after(() => mounted.cleanup())
  const harness = attachSessionHarness({ mock, mounted, baseUrl, hostToken: 'tok-w3k', fetchImpl })
  const agent = { id: 'host-w3k', session: { id: 'sess-w3k' } }
  const tools = await harness.bindAgent(agent, 'a1', 'c1')

  const reqTool = tools.get('album_request_image')
  assert.ok(reqTool)
  assertValidDshToolGuidance(reqTool)
  for (const text of [reqTool.guidance.text, reqTool.description]) {
    assert.match(text, /本轮必须立即停止一切工具调用/u)
    assert.match(text, /严禁调用任何终端、Shell/u)
    assert.match(text, /sleep/iu)
    assert.match(text, /album_search/u)
    // Preserve W3-J generic image-gen ban and cross-turn recovery rules.
    assert.match(text, /generate_image/u)
    assert.match(text, /后续新/u)
  }
  const queued = JSON.parse(await reqTool.execute({ scene: '书桌', visual_intent: '晚上在书桌前托腮自拍' }, { agent }))
  assert.equal(queued.ok, true)
  assert.equal(queued.data.state, 'queued')
  assert.match(queued.data.guidance, /本轮必须立即停止一切工具调用/u)
  assert.match(queued.data.guidance, /严禁调用任何终端、Shell/u)
  assert.match(queued.data.guidance, /Start-Sleep/u)
})

test('W3-K: silent refresh updates policy budget usage when clean and preserves dirty edits', async () => {
  let usedCount = 0
  let policyReads = 0
  const route = async (url) => {
    if (url === '/manage/api/me') {
      return jsonResponse(200, {
        ok: true, space_id: 'space-k', pending: null,
        characters: [{
          character_id: 'c_k', display_name: '汐雾', album_id: 'alb_k',
          mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1,
        }],
      })
    }
    if (url.startsWith('/manage/api/characters/c_k/album')) {
      policyReads++
      return new Response(JSON.stringify({
        data: {
          album_id: 'alb_k', character_id: 'c_k', timezone: 'Asia/Shanghai',
          configured: {
            sharing: { enabled: true, daily_limit: 2, daily_window_minutes: 35 },
            generation: { agent_enabled: true, preset: 'conservative', max_daily_count: 1, min_interval_minutes: 60, max_daily_units: 30 },
          },
          effective: {
            sharing: { enabled: true, daily_limit: 2, daily_window_minutes: 35 },
            generation: { agent_enabled: true, max_daily_count: 1, min_interval_minutes: 60, max_daily_units: 30 },
          },
          today: {
            generation_count: usedCount,
            generation_units: usedCount * 23,
            daily_count: usedCount,
            daily_units: usedCount * 23,
          },
        },
      }), { status: 200, headers: { 'Content-Type': 'application/json', ETag: `"etag-${usedCount}"` } })
    }
    return stubBase(url) || jsonResponse(200, { data: { items: [] } })
  }

  const { app, document } = loadConsoleApp({ route })
  app.bindStaticEvents()
  await app.bootConsole()
  app.switchNav('settings')
  await new Promise((r) => setTimeout(r, 20))
  assert.equal(app.state.policy.detail?.today?.generation_count, 0)

  // Clean state: silent refresh picks up updated 1/1 budget usage automatically.
  usedCount = 1
  const readsBefore = policyReads
  const ok = await app.silentRefreshActiveView('poll', { force: true })
  assert.equal(ok, true)
  assert.ok(policyReads > readsBefore)
  assert.equal(app.state.policy.detail?.today?.generation_count, 1)

  // Dirty state: user toggles policy checkbox without saving -> silent refresh is blocked & draft preserved.
  const el = id => document.getElementById(id)
  el('policyAgentEnabled').onchange({ target: { checked: false } })
  document.activeElement = null
  usedCount = 2
  const readsWhileDirty = policyReads
  const blocked = await app.silentRefreshActiveView('poll', { force: true })
  assert.equal(blocked, false)
  assert.equal(policyReads, readsWhileDirty)
  assert.equal(app.state.policy.draft.agent_enabled, false)
  app.abortAllReadRequests()
})
