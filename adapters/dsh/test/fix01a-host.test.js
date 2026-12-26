import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'

import { mountFeiyuPlugin, /* exported symbols checked below */ } from '../index.js'
import * as indexExports from '../index.js'
import { SessionBindingStore } from '../src/session-bindings.js'
import { assertValidDshToolGuidance } from './session-harness.js'

const SESSION_A = 'session-aaaaaa111111'
const SESSION_B = 'session-bbbbbb222222'
const SESSION_C = 'session-cccccc333333'
const ALBUM_A = 'album-aaaaaaaa'
const ALBUM_B = 'album-bbbbbbbb'

function createHostFixture(t, { mount = mountFeiyuPlugin, withAgents = [SESSION_A, SESSION_B] } = {}) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-fix01a-host-'))
  fs.mkdirSync(path.join(root, 'assets'), { recursive: true })
  fs.writeFileSync(path.join(root, 'local-settings.json'), JSON.stringify({}))

  const state = {
    root,
    meStatus: 200,
    sessionsFail: false,
    beforeMe: null,
    searchRequests: [],
    characters: [
      { character_id: 'char-a', album_id: ALBUM_A, display_name: '小蓝', scopes: ['read', 'deliver', 'request_image'], album_revision: 1 },
      { character_id: 'char-b', album_id: ALBUM_B, display_name: '小白', scopes: ['read', 'deliver', 'request_image'], album_revision: 1 },
    ],
    albumNames: { [ALBUM_A]: '日常相册', [ALBUM_B]: '旅行相册' },
    sessions: [
      {
        id: SESSION_A, title: '和时眠猫聊天', workspace: '工作区A', cwd: '/work/a',
        updatedAt: 300, blank: false,
      },
      {
        id: SESSION_B, title: '和时眠猫聊天', workspace: '工作区B', cwd: '/work/b',
        updatedAt: 200, blank: false,
      },
      { id: 'session-hidden-blank', title: '空白会话', workspace: '工作区A', cwd: '/work/a', updatedAt: 400, blank: true },
      { id: 'session-hidden-parent', title: '子会话', workspace: '工作区A', cwd: '/work/a', updatedAt: 350, parentSessionId: SESSION_A },
      { id: 'session-hidden-side', title: '旁支', workspace: '工作区A', cwd: '/work/a', updatedAt: 340, origin: 'side' },
      { id: SESSION_C, title: '离线旧会话', workspace: '工作区A', cwd: '/work/a', updatedAt: 100 },
    ],
  }

  const routes = new Map()
  const agents = new Map()
  const logs = []
  const listeners = new Map()
  const disposers = []
  const webServer = {
    register(route) {
      routes.set(route.path, route)
      return () => {
        if (routes.get(route.path) === route) routes.delete(route.path)
      }
    },
  }
  const ctx = {
    logger: { info() {}, warn(msg) { logs.push(String(msg)) } },
    on(event, handler) {
      const list = listeners.get(event) || []
      list.push(handler)
      listeners.set(event, list)
      return () => {
        const arr = listeners.get(event) || []
        const idx = arr.indexOf(handler)
        if (idx >= 0) arr.splice(idx, 1)
      }
    },
    effect(fn) {
      const d = fn()
      if (typeof d === 'function') disposers.push(d)
    },
    get(name) {
      if (name === 'agents') {
        return {
          get(id) { return agents.get(id) || null },
          list() { return [...agents.values()] },
        }
      }
      if (name === 'workspaceRegistry') {
        return {
          list() {
            const map = new Map()
            for (const s of state.sessions) {
              if (!map.has(s.workspace)) {
                map.set(s.workspace, { id: s.workspace, path: s.cwd || '', title: s.workspace, sessionIds: [] })
              }
              map.get(s.workspace).sessionIds.push(s.id)
            }
            return [...map.values()]
          },
        }
      }
      if (name === 'sessionController') {
        return {
          async list() {
            if (state.sessionsFail) throw new Error('sessions unavailable')
            return state.sessions.map(s => ({
              sessionId: s.id,
              updatedAt: s.updatedAt,
              blank: Boolean(s.blank),
              cwd: s.cwd || '',
              origin: s.origin || '',
              parentSessionId: s.parentSessionId,
              agentAvailable: agents.has(s.id),
              running: false,
              projections: { values: { title: s.title } },
            }))
          },
        }
      }
      if (name === 'webServer') return webServer
      return undefined
    },
    webServer,
  }

  function makeAgent(sessionId, { badRegister = false, toolsGet } = {}) {
    const tools = new Map()
    const registerCalls = []
    const toolRegistry = {
      register(spec) {
        if (badRegister) throw new Error('模拟工具注册失败')
        assertValidDshToolGuidance(spec)
        tools.set(spec.name, spec)
        registerCalls.push(spec.name)
        return () => {
          if (tools.get(spec.name) === spec) tools.delete(spec.name)
        }
      },
    }
    if (typeof toolsGet === 'function') {
      toolRegistry.get = (name, targetAgent) => toolsGet(name, targetAgent, tools)
    }
    const agent = {
      id: `agent-${sessionId.slice(-6)}`,
      session: { id: sessionId },
      ctx: {
        tools: toolRegistry,
      },
      __tools: tools,
      __registerCalls: registerCalls,
    }
    agents.set(sessionId, agent)
    return agent
  }
  for (const sid of withAgents) makeAgent(sid)

  const jsonResponse = (data, status = 200) => new Response(JSON.stringify(data), {
    status,
    headers: { 'content-type': 'application/json; charset=utf-8' },
  })

  async function coreFetch(input, init = {}) {
    const url = new URL(String(input), 'http://core.test')
    const method = String(init.method || 'GET').toUpperCase()
    const pathname = url.pathname
    if (pathname === '/healthz') return new Response(null, { status: 200 })
    if (method === 'GET' && pathname === '/v2/me') {
      if (state.beforeMe) await state.beforeMe()
      if (state.meStatus !== 200) {
        return jsonResponse({ error: { code: state.meStatus === 401 ? 'unauthorized' : 'error' } }, state.meStatus)
      }
      return jsonResponse({
        data: {
          characters: state.characters.map(c => ({
            character_id: c.character_id,
            album_id: c.album_id,
            display_name: c.display_name,
            scopes: c.scopes,
            album_revision: c.album_revision,
          })),
        },
      })
    }
    const detail = pathname.match(/^\/v2\/characters\/([^/]+)\/album$/u)
    if (method === 'GET' && detail) {
      const cid = decodeURIComponent(detail[1])
      const ch = state.characters.find(c => c.character_id === cid)
      return jsonResponse({ data: { name: ch ? (state.albumNames[ch.album_id] || '') : '' } })
    }
    const search = pathname.match(/^\/v2\/albums\/([^/]+)\/photos\/search$/u)
    if (method === 'POST' && search) {
      const albumId = decodeURIComponent(search[1])
      state.searchRequests.push(albumId)
      return jsonResponse({
        data: {
          match: 'exact',
          items: [{
            visual_summary: `${albumId} 照片`, matched: ['测试'], history: 'unshared',
            originality: 'original', version_id: `ver-${albumId}`, photo_id: `photo-${albumId}`,
          }],
          alternatives: [],
          shareability: { state: 'allowed', reasons: [] },
        },
      })
    }
    return jsonResponse({ error: { code: 'not_found' } }, 404)
  }

  const config = {
    role: 'host',
    coreBaseUrl: 'http://127.0.0.1:1',
    studioUrl: 'http://127.0.0.1:1',
    v2HostToken: 'test-host-token',
    allowMedia: true,
    autoStartCore: false,
    shareStatePath: path.join(root, 'share-ledger.json'),
    sessionBindingsPath: path.join(root, 'session-bindings.json'),
    settingsPath: path.join(root, 'local-settings.json'),
    allowedAssetRoots: [path.join(root, 'assets')],
  }

  let plugin = null
  function mountHost(extraConfig = {}) {
    plugin = mount(ctx, { ...config, ...extraConfig }, {
      fetchImpl: coreFetch, shareHooks: {},
      startManageHandoffWorker(opts) {
        state.snapshot = opts.sessionsSnapshot
        return { enabled: true, stop() {}, done: Promise.resolve() }
      },
    })
    return plugin
  }
  mountHost()

  async function callApi(method, pathWithQuery, body) {
    const url = new URL(pathWithQuery, 'http://dsh.test')
    const route = routes.get(url.pathname)
    assert.ok(route, `route not registered: ${url.pathname}`)
    const req = {
      method,
      url: url.pathname + url.search,
      headers: new Headers({}),
      async *[Symbol.asyncIterator]() {
        if (body !== undefined) yield Buffer.from(JSON.stringify(body), 'utf8')
      },
    }
    let status = 200
    let raw = ''
    const res = {
      writeHead(code) { status = code },
      end(chunk) { if (chunk !== undefined && chunk !== null) raw += String(chunk) },
    }
    await route.handler(req, res, { principal: { kind: 'owner' } })
    return { status, raw, json: raw ? JSON.parse(raw) : null }
  }

  function emit(event, payload) {
    for (const handler of [...(listeners.get(event) || [])]) handler(payload)
  }
  async function emitAsync(event, payload) {
    for (const handler of [...(listeners.get(event) || [])]) await handler(payload)
  }
  function emitSessionEvent(sessionId, event) {
    for (const handler of [...(listeners.get('session/event') || [])]) handler({ id: sessionId }, event)
  }
  async function runPreStep(agent, { turn = 1, step = 1, messages, upstream = null } = {}) {
    const base = messages || [{
      id: `u-${turn}`, role: 'user', content: [{ type: 'text', text: '普通对话' }], source: { kind: 'user' },
    }]
    const handlers = [...(listeners.get('agent/pre-step') || [])]
    const chain = upstream ? [upstream, ...handlers] : handlers
    const payload = { agent, turn, step, signal: new AbortController().signal, messages: base }
    let idx = 0
    const next = async () => {
      if (idx < chain.length) return await chain[idx++](payload, next)
      return { kind: 'enter', messages: base }
    }
    return await next()
  }
  function addAgent(sessionId, opts) {
    const agent = makeAgent(sessionId, opts)
    emit('agent/created', { agent })
    return agent
  }

  t.after(() => {
    try { plugin?.cleanup?.() } catch {}
    try { fs.rmSync(root, { recursive: true, force: true, maxRetries: 3, retryDelay: 80 }) } catch {}
  })

  return {
    root, state, routes, agents, logs, listeners, config, coreFetch, callApi,
    mountHost, emit, emitAsync, emitSessionEvent, runPreStep, makeAgent, addAgent,
    get plugin() { return plugin },
  }
}

function bindingBasis(fx, sessionId) {
  const binding = fx.plugin.bindingStore.get(sessionId)
  assert.ok(binding, `missing binding for ${sessionId}`)
  return { binding_id: binding.bindingId, binding_revision: binding.revision }
}

async function bindViaApi(fx, sessionId, albumId) {
  const res = await fx.callApi('POST', '/api/tokilife/session-bindings', { session_id: sessionId, album_id: albumId })
  assert.equal(res.status, 201, JSON.stringify(res.json))
  return res.json
}

test('FIX-01A C1 same preset A/B: only the bound session declares and uses album tools; unbound session is untouched', async (t) => {
  const fx = createHostFixture(t)
  const agentA = fx.agents.get(SESSION_A)
  const agentB = fx.agents.get(SESSION_B)
  assert.equal(agentA.__tools.size, 0)
  assert.equal(agentB.__tools.size, 0)

  // List sessions: current pinned, blank/parent/side filtered, same-name
  // sessions keep distinct workspace + short id and full id as value.
  const listed = await fx.callApi('GET', `/api/tokilife/sessions?current_session_id=${SESSION_A}`)
  assert.equal(listed.status, 200)
  assert.equal(listed.json.ok, true)
  assert.equal(listed.json.current_session_known, true)
  assert.deepEqual(listed.json.sessions.map(s => s.id), [SESSION_A, SESSION_B, SESSION_C])
  assert.equal(listed.json.sessions[0].is_current, true)
  assert.equal(listed.json.sessions[0].short_id, '111111')
  assert.equal(listed.json.sessions[0].workspace, '工作区A')
  assert.equal(listed.json.sessions[1].title, '和时眠猫聊天')
  assert.equal(listed.json.sessions[1].is_current, false)

  // Authorized albums only, with character + album names.
  const albums = await fx.callApi('GET', '/api/tokilife/albums')
  assert.equal(albums.status, 200)
  assert.deepEqual(albums.json.albums.map(a => [a.album_id, a.character_name, a.album_name]), [
    [ALBUM_A, '小蓝', '日常相册'],
    [ALBUM_B, '小白', '旅行相册'],
  ])

  // Initially only A is bound. Saving returns saved_pending and does not mount.
  const saved = await bindViaApi(fx, SESSION_A, ALBUM_A)
  assert.equal(saved.binding.status, 'saved_pending')
  assert.deepEqual((await fx.callApi('GET', '/api/tokilife/binding-marks')).json.sessionIds, [SESSION_A])
  assert.equal(agentA.__tools.size, 0)
  assert.equal(agentB.__tools.size, 0)

  // Before pre-step/tool capture the session turn-start event mounts tools on A.
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 1 } })
  assert.deepEqual([...agentA.__tools.keys()].sort(), ['album_request_image', 'album_search', 'album_share'])
  assert.equal(agentB.__tools.size, 0)

  // Model declaration/tool invocation for A reaches only its bound album.
  const decisionA = await fx.runPreStep(agentA, { turn: 1 })
  assert.equal(decisionA.kind, 'enter')
  assert.equal(agentA.__tools.size, 3)
  const searchA = JSON.parse(await agentA.__tools.get('album_search').execute(
    { character_id: 'char-a', keywords: ['测试'], limit: 1 },
    { agent: agentA, turn: 1, signal: new AbortController().signal },
  ))
  assert.equal(searchA.ok, true)
  assert.equal(fx.state.searchRequests.at(-1), ALBUM_A)

  // Unbound B has no tools, no injected context and no automatic photo.
  const originalMessages = [{
    id: 'u-b', role: 'user', content: [{ type: 'text', text: '普通聊天' }], source: { kind: 'user' },
  }]
  const decisionB = await fx.runPreStep(agentB, { turn: 1, messages: originalMessages })
  assert.deepEqual(decisionB.messages, originalMessages)
  assert.equal(JSON.stringify(decisionB).includes('TokiLife'), false)
  let appendCalls = 0
  const fakeSessionB = {
    id: SESSION_B,
    seq: 0,
    events: [],
    append() { appendCalls += 1; throw new Error('unbound session must never be appended') },
    eventAt() { return null },
  }
  await fx.emitAsync('agent/turn-stopping', { agent: { ...agentB, session: fakeSessionB }, turn: 1, signal: new AbortController().signal })
  assert.equal(appendCalls, 0)
  assert.equal(agentB.__tools.size, 0)

  // Bind B to a different album; B gets its own tools and searches album B,
  // while A remains on album A with one tool set each.
  const savedB = await bindViaApi(fx, SESSION_B, ALBUM_B)
  assert.equal(savedB.binding.status, 'saved_pending')
  fx.emitSessionEvent(SESSION_B, { type: 'turn/start', data: { turn: 1 } })
  assert.equal(agentB.__tools.size, 3)
  assert.equal(agentA.__tools.size, 3)
  const searchB = JSON.parse(await agentB.__tools.get('album_search').execute(
    { character_id: 'char-b', keywords: ['测试'], limit: 1 },
    { agent: agentB, turn: 1, signal: new AbortController().signal },
  ))
  assert.equal(searchB.ok, true)
  assert.equal(fx.state.searchRequests.at(-1), ALBUM_B)
  // Same preset/config, one listener set, no legacy render tool anywhere.
  for (const agent of [agentA, agentB]) {
    assert.equal(agent.__tools.has('tokilife_render_scene'), false)
    assert.deepEqual([...agent.__tools.keys()].sort(), ['album_request_image', 'album_search', 'album_share'])
  }
  const listedAfter = await fx.callApi('GET', '/api/tokilife/session-bindings')
  assert.equal(listedAfter.json.bindings.length, 2)
  assert.ok(listedAfter.json.bindings.every(b => b.status === 'mounted'))
})

test('FIX-01A C2 lifecycle: duplicate/rebind/unbind/offline/same-id/restart/legacy preset keep one tool set', async (t) => {
  const fx = createHostFixture(t)
  const agentA = fx.agents.get(SESSION_A)
  await bindViaApi(fx, SESSION_A, ALBUM_A)
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 1 } })
  assert.equal(agentA.__tools.size, 3)
  assert.equal(agentA.__registerCalls.length, 3)

  // Duplicate save is rejected; no duplicate registration.
  const dup = await fx.callApi('POST', '/api/tokilife/session-bindings', { session_id: SESSION_A, album_id: ALBUM_A })
  assert.equal(dup.status, 409)
  assert.equal(dup.json.code, 'already_bound')
  assert.equal(agentA.__tools.size, 3)
  assert.equal(agentA.__registerCalls.length, 3)

  // Search yields an opaque candidate ref; rebind must dispose the old runtime
  // and old refs must not cross into the new album.
  const search1 = JSON.parse(await agentA.__tools.get('album_search').execute(
    { character_id: 'char-a', keywords: ['测试'], limit: 1 },
    { agent: agentA, turn: 1, signal: new AbortController().signal },
  ))
  assert.equal(search1.ok, true)
  const oldCandidate = search1.data.items[0].candidate_ref
  const oldTool = agentA.__tools.get('album_search')

  const staleFrom = await fx.callApi('POST', '/api/tokilife/session-bindings/rebind', {
    ...bindingBasis(fx, SESSION_A), session_id: SESSION_A, album_id: ALBUM_B, from_album_id: 'album-other',
  })
  assert.equal(staleFrom.status, 409)
  assert.equal(staleFrom.json.code, 'binding_changed')
  const same = await fx.callApi('POST', '/api/tokilife/session-bindings/rebind', {
    ...bindingBasis(fx, SESSION_A), session_id: SESSION_A, album_id: ALBUM_A, from_album_id: ALBUM_A,
  })
  assert.equal(same.status, 400)
  assert.equal(same.json.code, 'same_album')

  const rebound = await fx.callApi('POST', '/api/tokilife/session-bindings/rebind', {
    ...bindingBasis(fx, SESSION_A), session_id: SESSION_A, album_id: ALBUM_B, from_album_id: ALBUM_A,
  })
  assert.equal(rebound.status, 200, JSON.stringify(rebound.json))
  assert.equal(rebound.json.binding.album_id, ALBUM_B)
  assert.equal(agentA.__tools.size, 0)
  const oldToolRes = JSON.parse(await oldTool.execute(
    { character_id: 'char-a' },
    { agent: agentA, turn: 2, signal: new AbortController().signal },
  ))
  assert.equal(oldToolRes.ok, false)
  assert.equal(oldToolRes.error.code, 'forbidden')

  // New turn start mounts the new album tools; old candidate is stale.
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 2 } })
  assert.equal(agentA.__tools.size, 3)
  assert.equal(agentA.__registerCalls.filter(name => name === 'album_search').length, 2)
  const newSearch = JSON.parse(await agentA.__tools.get('album_search').execute(
    { character_id: 'char-b', keywords: ['测试'], limit: 1 },
    { agent: agentA, turn: 2, signal: new AbortController().signal },
  ))
  assert.equal(newSearch.ok, true)
  assert.equal(fx.state.searchRequests.at(-1), ALBUM_B)
  const oldRefShare = JSON.parse(await agentA.__tools.get('album_share').execute(
    { candidate_ref: oldCandidate },
    { agent: agentA, turn: 2, signal: new AbortController().signal },
  ))
  assert.equal(oldRefShare.ok, false)
  assert.equal(['stale_candidate', 'invalid_argument'].includes(oldRefShare.error.code), true)

  // Same session ID gets a new Agent instance: old tools removed, one new set.
  const agentA2 = fx.makeAgent(SESSION_A)
  await fx.emitAsync('agent/created', { agent: agentA2 })
  assert.equal(agentA.__tools.size, 0)
  assert.equal(agentA2.__tools.size, 3)
  assert.equal(agentA2.__registerCalls.length, 3)
  let status = await fx.callApi('GET', '/api/tokilife/session-bindings')
  assert.equal(status.json.bindings.find(b => b.session_id === SESSION_A).status, 'mounted')

  // Offline keeps the binding; status is offline_waiting, then a new Agent
  // restores mounted.
  fx.agents.delete(SESSION_A)
  await fx.emitAsync('agent/disposed', { agent: agentA2 })
  assert.equal(agentA2.__tools.size, 0)
  status = await fx.callApi('GET', '/api/tokilife/session-bindings')
  assert.equal(status.json.bindings.find(b => b.session_id === SESSION_A).status, 'offline_waiting')
  const agentA3 = fx.makeAgent(SESSION_A)
  await fx.emitAsync('agent/created', { agent: agentA3 })
  assert.equal(agentA3.__tools.size, 3)
  status = await fx.callApi('GET', '/api/tokilife/session-bindings')
  assert.equal(status.json.bindings.find(b => b.session_id === SESSION_A).status, 'mounted')

  // Host restart: persisted binding loads and mounts the live Agent once.
  fx.plugin.cleanup()
  assert.equal(agentA3.__tools.size, 0)
  fx.mountHost()
  assert.equal(agentA3.__tools.size, 3)
  assert.equal(agentA3.__registerCalls.length, 6)
  status = await fx.callApi('GET', '/api/tokilife/session-bindings')
  assert.equal(status.json.bindings.length, 1)
  assert.equal(status.json.bindings[0].status, 'mounted')
  // Old preset upgraded to compatibility shell is inert and does not double mount.
  const presetCtx = {
    logger: { info() {}, warn() {} },
    on() { return () => {} },
    effect() {},
  }
  const legacy = mountFeiyuPlugin(presetCtx, {
    role: 'preset', coreBaseUrl: 'http://127.0.0.1:1', v2HostToken: 'test-host-token',
    injectContext: true, characterId: 'char-a', autoStartCore: false,
    shareStatePath: path.join(fx.root, 'legacy-share.json'),
  }, { fetchImpl: fx.coreFetch })
  assert.equal(legacy.inert, true)
  assert.equal(legacy.retiredPreset, true)
  assert.equal(legacy.shareLedger, null)
  assert.equal(legacy.coreClient, null)
  assert.equal(agentA3.__tools.size, 3)
  assert.equal(JSON.stringify(legacy).includes('album_search'), false)
  legacy.cleanup()

  // Unbind removes the binding immediately; the next step has no tools and
  // the old tool reference is forbidden; persistence file is updated.
  const unbind = await fx.callApi('POST', '/api/tokilife/session-bindings/unbind', {
    ...bindingBasis(fx, SESSION_A), session_id: SESSION_A,
  })
  assert.equal(unbind.status, 200)
  assert.equal(unbind.json.removed, true)
  assert.equal(agentA3.__tools.size, 0)
  const afterUnbind = JSON.parse(await oldTool.execute(
    { character_id: 'char-b' },
    { agent: agentA3, turn: 4, signal: new AbortController().signal },
  ))
  assert.equal(afterUnbind.ok, false)
  assert.equal(afterUnbind.error.code, 'forbidden')
  status = await fx.callApi('GET', '/api/tokilife/session-bindings')
  assert.equal(status.json.bindings.length, 0)
  const persisted = JSON.parse(fs.readFileSync(path.join(fx.root, 'session-bindings.json'), 'utf8'))
  assert.equal(Object.keys(persisted.bindings || persisted).length, 0)

  // Route/state validation: bad params, unknown session, unauthorized album,
  // offline session, mount failure and auth expiry.
  assert.equal((await fx.callApi('POST', '/api/tokilife/session-bindings', {})).status, 400)
  const unknown = await fx.callApi('POST', '/api/tokilife/session-bindings', {
    session_id: 'session-does-not-exist', album_id: ALBUM_A,
  })
  assert.equal(unknown.status, 422)
  assert.equal(unknown.json.code, 'session_not_found')
  const unauthAlbum = await fx.callApi('POST', '/api/tokilife/session-bindings', {
    session_id: SESSION_C, album_id: 'album-not-granted',
  })
  assert.equal(unauthAlbum.status, 422)
  assert.equal(unauthAlbum.json.code, 'album_not_authorized')
  const offlineBind = await fx.callApi('POST', '/api/tokilife/session-bindings', {
    session_id: SESSION_C, album_id: ALBUM_A,
  })
  assert.equal(offlineBind.status, 201)
  assert.equal(offlineBind.json.binding.status, 'offline_waiting')

  // mount_failed is distinguished from saved_pending / offline_waiting.
  const badAgent = fx.makeAgent(SESSION_B, { badRegister: true })
  await bindViaApi(fx, SESSION_B, ALBUM_B)
  await fx.emitAsync('agent/created', { agent: badAgent })
  status = await fx.callApi('GET', '/api/tokilife/session-bindings')
  const failed = status.json.bindings.find(b => b.session_id === SESSION_B)
  assert.equal(failed.status, 'mount_failed')
  assert.match(failed.mount_error, /注册失败/u)
  const marks = async () => (await fx.callApi('GET', '/api/tokilife/binding-marks')).json.sessionIds
  assert.deepEqual(await marks(), [SESSION_C])
  const snapshot = await fx.state.snapshot()
  assert.equal(snapshot.bindings.find(b => b.session_id === SESSION_B).mount_error, failed.mount_error)
  // Replacing the failed Agent with a good one recovers mounted.
  const goodAgent = fx.makeAgent(SESSION_B)
  await fx.emitAsync('agent/created', { agent: goodAgent })
  assert.equal(goodAgent.__tools.size, 3)
  status = await fx.callApi('GET', '/api/tokilife/session-bindings')
  assert.equal(status.json.bindings.find(b => b.session_id === SESSION_B).status, 'mounted')

  assert.ok((await marks()).includes(SESSION_B))
  // Auth expiry unmounts tools and reports auth_expired; restoring auth
  // remounts a live bound session on refresh.
  fx.state.meStatus = 401
  const expired = await fx.callApi('GET', '/api/tokilife/albums')
  assert.equal(expired.status, 401)
  assert.equal(expired.json.code, 'auth_failed')
  status = await fx.callApi('GET', '/api/tokilife/session-bindings')
  assert.equal(goodAgent.__tools.size, 0)
  assert.equal(status.json.bindings.find(b => b.session_id === SESSION_B).status, 'auth_expired')
  assert.ok(!(await marks()).includes(SESSION_B))
  fx.state.meStatus = 200
  status = await fx.callApi('GET', '/api/tokilife/session-bindings')
  assert.equal(status.json.bindings.find(b => b.session_id === SESSION_B).status, 'mounted')
  assert.equal(goodAgent.__tools.size, 3)

  // Session list failure is a 503 error, not an empty list.
  fx.state.sessionsFail = true
  const failedSessions = await fx.callApi('GET', '/api/tokilife/sessions')
  assert.equal(failedSessions.status, 503)
  assert.equal(failedSessions.json.ok, false)
  fx.state.sessionsFail = false
  // Client binding store rejects corrupt files safely.
  const corruptPath = path.join(fx.root, 'corrupt-bindings.json')
  fs.writeFileSync(corruptPath, '{not-json', 'utf8')
  const corruptStore = new SessionBindingStore({ path: corruptPath })
  assert.equal(corruptStore.list().length, 0)
  assert.equal(corruptStore.corrupted, true)
})

test('FIX-01A C3 guard: rebind/unbind during in-flight tool references never cross albums or sessions', async (t) => {
  const fx = createHostFixture(t)
  const agentA = fx.agents.get(SESSION_A)
  const agentB = fx.agents.get(SESSION_B)
  await bindViaApi(fx, SESSION_A, ALBUM_A)
  await bindViaApi(fx, SESSION_B, ALBUM_A)
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 1 } })
  fx.emitSessionEvent(SESSION_B, { type: 'turn/start', data: { turn: 1 } })
  const capturedA = new Map(agentA.__tools)
  const capturedB = agentA === agentB ? null : new Map(agentB.__tools)
  assert.equal(capturedA.size, 3)
  assert.equal(capturedB.size, 3)

  const searchA = JSON.parse(await capturedA.get('album_search').execute(
    { character_id: 'char-a', keywords: ['测试'], limit: 1 },
    { agent: agentA, turn: 1, signal: new AbortController().signal },
  ))
  assert.equal(searchA.ok, true)
  const oldCandidateA = searchA.data.items[0].candidate_ref

  // Rebind A to album B; captured old A tool is revoked immediately, and the
  // still-bound B tool remains usable on the shared old album.
  const rebound = await fx.callApi('POST', '/api/tokilife/session-bindings/rebind', {
    ...bindingBasis(fx, SESSION_A), session_id: SESSION_A, album_id: ALBUM_B, from_album_id: ALBUM_A,
  })
  assert.equal(rebound.status, 200)
  const forbiddenA = JSON.parse(await capturedA.get('album_search').execute(
    { character_id: 'char-a' },
    { agent: agentA, turn: 2, signal: new AbortController().signal },
  ))
  assert.equal(forbiddenA.ok, false)
  assert.equal(forbiddenA.error.code, 'forbidden')
  const stillB = JSON.parse(await capturedB.get('album_search').execute(
    { character_id: 'char-a', keywords: ['测试'], limit: 1 },
    { agent: agentB, turn: 2, signal: new AbortController().signal },
  ))
  assert.equal(stillB.ok, true)
  assert.equal(fx.state.searchRequests.at(-1), ALBUM_A)

  // After remount, passing the old A candidate ref into A's new album tool is
  // rejected as stale and never targets B's album or B's session.
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 2 } })
  const staleShare = JSON.parse(await agentA.__tools.get('album_share').execute(
    { candidate_ref: oldCandidateA },
    { agent: agentA, turn: 2, signal: new AbortController().signal },
  ))
  assert.equal(staleShare.ok, false)
  // Old A tool still cannot be executed by the new agent or B's agent.
  const crossAgent = JSON.parse(await capturedA.get('album_share').execute(
    { candidate_ref: oldCandidateA },
    { agent: agentB, turn: 2, signal: new AbortController().signal },
  ))
  assert.equal(crossAgent.ok, false)
  assert.equal(crossAgent.error.code, 'forbidden')

  // Unbind B: captured B tools are revoked; old session and history objects
  // are untouched and album data remains available for other sessions.
  const unbindB = await fx.callApi('POST', '/api/tokilife/session-bindings/unbind', {
    ...bindingBasis(fx, SESSION_B), session_id: SESSION_B,
  })
  assert.equal(unbindB.status, 200)
  assert.equal(agentB.__tools.size, 0)
  const afterUnbindB = JSON.parse(await capturedB.get('album_search').execute(
    { character_id: 'char-a' },
    { agent: agentB, turn: 3, signal: new AbortController().signal },
  ))
  assert.equal(afterUnbindB.ok, false)
  assert.equal(afterUnbindB.error.code, 'forbidden')
  const listed = await fx.callApi('GET', '/api/tokilife/session-bindings')
  assert.equal(listed.json.bindings.length, 1)
  assert.equal(listed.json.bindings[0].session_id, SESSION_A)
  assert.equal(listed.json.bindings[0].album_id, ALBUM_B)
})

test('FIX-01A C4 coexistence and no injection: upstream persona/history untouched, no auto photo, no legacy preset behavior', async (t) => {
  const fx = createHostFixture(t)
  assert.equal('shouldAutoFallbackPhoto' in indexExports, false)
  assert.equal(typeof mountFeiyuPlugin, 'function')
  // Compatibility shell files contain no persona/time injection or old tool.
  const cordis = fs.readFileSync(path.resolve(import.meta.dirname, '..', 'cordis.patch.yml'), 'utf8')
  assert.match(cordis, /feiyu-virtual-life-host/u)
  assert.match(cordis, /name: 'TokiLife 旧会话兼容'/u)
  assert.match(cordis, /plugins: \[\]/u)
  assert.equal(cordis.includes('tokilife_render_scene'), false)
  const presetBlock = cordis.slice(cordis.indexOf('- id: preset-feiyu-life-poc'))
  assert.match(presetBlock, /plugins: \[\]/u)
  assert.equal(presetBlock.includes('@local/dsh-feiyu-virtual-life'), false)
  const indexSrc = fs.readFileSync(path.resolve(import.meta.dirname, '..', 'index.js'), 'utf8')
  assert.equal(indexSrc.includes('shouldAutoFallbackPhoto'), false)
  const legacyCtxHandlers = []
  const legacy = mountFeiyuPlugin({
    logger: { info() {}, warn() {} },
    on(event, handler) { legacyCtxHandlers.push([event, handler]); return () => {} },
    effect() {},
  }, {
    role: 'preset', coreBaseUrl: 'http://127.0.0.1:1', v2HostToken: 'x',
    injectContext: true, autoStartCore: false, shareStatePath: path.join(fx.root, 'legacy.json'),
  }, { fetchImpl: fx.coreFetch })
  assert.equal(legacy.retiredPreset, true)
  assert.equal(legacy.inert, true)
  assert.equal(legacyCtxHandlers.length, 0)

  const agentA = fx.agents.get(SESSION_A)
  await bindViaApi(fx, SESSION_A, ALBUM_A)
  const upstream = async (_payload, next) => {
    const decision = await next()
    return { kind: 'enter', messages: decision.messages }
  }
  // Upstream persona/time message from another plugin is preserved verbatim.
  const upstreamMessages = [
    { role: 'system', content: [{ type: 'text', text: '上游人格：大肥鱼；作息：晚上活跃；历史：记得用户。' }], source: { kind: 'plugin' } },
    { id: 'u-1', role: 'user', content: [{ type: 'text', text: '今天聊聊天' }], source: { kind: 'user' } },
  ]
  // Unbound session: handler does not touch decision/messages.
  const beforeUnbound = await fx.runPreStep(fx.agents.get(SESSION_B), { messages: upstreamMessages, upstream })
  assert.deepEqual(beforeUnbound.messages, upstreamMessages)
  assert.equal(JSON.stringify(beforeUnbound).includes('【当前虚拟生活状态】'), false)

  // Bound session: tools mount on turn start but pre-step preserves upstream
  // persona and history; no TokiLife persona/time/life text is injected.
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 1 } })
  assert.equal(agentA.__tools.size, 3)
  const beforeBound = await fx.runPreStep(agentA, { messages: upstreamMessages, upstream })
  assert.deepEqual(beforeBound.messages, upstreamMessages)
  assert.equal(beforeBound.messages[0].content[0].text, upstreamMessages[0].content[0].text)
  assert.equal(JSON.stringify(beforeBound).includes('【当前虚拟生活状态】'), false)
  assert.equal(JSON.stringify(beforeBound).includes('time_slot'), false)

  // Explicit request paths remain the only route to pictures: turn-stopping
  // with no album_share plan performs no append/auto-image.
  let appendCalls = 0
  const plainSession = {
    id: SESSION_A,
    seq: 0,
    events: [],
    append() { appendCalls += 1; throw new Error('no automatic photo append') },
    eventAt() { return null },
  }
  await fx.emitAsync('agent/turn-stopping', {
    agent: { ...agentA, session: plainSession }, turn: 1, signal: new AbortController().signal,
  })
  assert.equal(appendCalls, 0)
  // Tools exposed are exactly the three v2 album tools; request_image is
  // available as an explicit tool call, not an implicit turn-stopping effect.
  assert.deepEqual([...agentA.__tools.keys()].sort(), ['album_request_image', 'album_search', 'album_share'])
  for (const name of ['album_search', 'album_share', 'album_request_image']) {
    assert.ok(agentA.__tools.get(name), `${name} must be declared for bound session`)
  }
})

test('FIX-01A rework 1: binding basis/version guards stale confirmations and async races', async (t) => {
  const fx = createHostFixture(t)
  const agentA = fx.agents.get(SESSION_A)
  await bindViaApi(fx, SESSION_A, ALBUM_A)
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 1 } })
  assert.equal(agentA.__tools.size, 3)

  const first = fx.plugin.bindingStore.get(SESSION_A)
  assert.ok(first.bindingId)
  const basis1 = { binding_id: first.bindingId, binding_revision: first.revision }

  // Missing or malformed basis is rejected; no mutation and tools survive.
  for (const pathName of ['/api/tokilife/session-bindings/rebind', '/api/tokilife/session-bindings/unbind']) {
    const missing = await fx.callApi('POST', pathName, { session_id: SESSION_A, album_id: ALBUM_B })
    assert.equal(missing.status, 400)
    assert.equal(missing.json.code, 'binding_basis_required')
    const wrongId = await fx.callApi('POST', pathName, {
      session_id: SESSION_A, album_id: ALBUM_B, binding_id: 'wrong-instance', binding_revision: 1,
    })
    assert.equal(wrongId.status, 409)
    assert.equal(wrongId.json.code, 'binding_changed')
    const wrongRev = await fx.callApi('POST', pathName, {
      session_id: SESSION_A, album_id: ALBUM_B, binding_id: first.bindingId, binding_revision: 2,
    })
    assert.equal(wrongRev.status, 409)
    assert.equal(wrongRev.json.code, 'binding_changed')
  }
  assert.equal(fx.plugin.bindingStore.get(SESSION_A).albumId, ALBUM_A)
  assert.equal(agentA.__tools.size, 3)

  // Unbind then rebind the same session to the same album: the new instance
  // has a new binding id and rejects both stale operations from the old window.
  const oldTool = agentA.__tools.get('album_search')
  const unbind = await fx.callApi('POST', '/api/tokilife/session-bindings/unbind', {
    ...basis1, session_id: SESSION_A,
  })
  assert.equal(unbind.status, 200)
  assert.equal(agentA.__tools.size, 0)
  await bindViaApi(fx, SESSION_A, ALBUM_A)
  const second = fx.plugin.bindingStore.get(SESSION_A)
  assert.notEqual(second.bindingId, first.bindingId)
  assert.equal(second.albumId, ALBUM_A)
  assert.equal(second.revision, 1)
  const staleUnbind = await fx.callApi('POST', '/api/tokilife/session-bindings/unbind', {
    ...basis1, session_id: SESSION_A,
  })
  assert.equal(staleUnbind.status, 409)
  assert.equal(staleUnbind.json.code, 'binding_changed')
  const staleRebind = await fx.callApi('POST', '/api/tokilife/session-bindings/rebind', {
    ...basis1, session_id: SESSION_A, album_id: ALBUM_B, from_album_id: ALBUM_A,
  })
  assert.equal(staleRebind.status, 409)
  assert.equal(staleRebind.json.code, 'binding_changed')
  assert.equal(fx.plugin.bindingStore.get(SESSION_A).bindingId, second.bindingId)
  assert.equal(fx.plugin.bindingStore.get(SESSION_A).albumId, ALBUM_A)
  const oldToolResult = JSON.parse(await oldTool.execute(
    { character_id: 'char-a' },
    { agent: agentA, turn: 2, signal: new AbortController().signal },
  ))
  assert.equal(oldToolResult.ok, false)
  assert.equal(oldToolResult.error.code, 'forbidden')

  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 2 } })
  assert.equal(agentA.__tools.size, 3)

  // Rebind validation pauses after A -> B starts; another window finishes
  // A -> B first. The paused request must re-check at write time and return
  // binding_changed instead of overwriting or incrementing twice.
  let hitGate = false
  let gateResolve
  const gate = new Promise(resolve => { gateResolve = resolve })
  let hitResolve
  const hit = new Promise(resolve => { hitResolve = resolve })
  fx.state.beforeMe = async () => {
    if (!hitGate) {
      hitGate = true
      hitResolve()
      await gate
    }
  }
  const currentBasis = bindingBasis(fx, SESSION_A)
  const paused = fx.callApi('POST', '/api/tokilife/session-bindings/rebind', {
    ...currentBasis, session_id: SESSION_A, album_id: ALBUM_B, from_album_id: ALBUM_A,
  })
  await hit
  const winner = await fx.callApi('POST', '/api/tokilife/session-bindings/rebind', {
    ...currentBasis, session_id: SESSION_A, album_id: ALBUM_B, from_album_id: ALBUM_A,
  })
  assert.equal(winner.status, 200, JSON.stringify(winner.json))
  gateResolve()
  const loser = await paused
  fx.state.beforeMe = null
  assert.equal(loser.status, 409)
  assert.equal(loser.json.code, 'binding_changed')
  const final = fx.plugin.bindingStore.get(SESSION_A)
  assert.equal(final.albumId, ALBUM_B)
  assert.equal(final.bindingId, second.bindingId)
  assert.notEqual(final.bindingId, first.bindingId)
  assert.equal(final.revision, 2)
})

test('FIX-01A rework 1: failed disk writes preserve saved file, bindings, tools and other shared session', async (t) => {
  const fx = createHostFixture(t)
  const agentA = fx.agents.get(SESSION_A)
  const agentB = fx.agents.get(SESSION_B)
  await bindViaApi(fx, SESSION_A, ALBUM_A)
  await bindViaApi(fx, SESSION_B, ALBUM_A)
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 1 } })
  fx.emitSessionEvent(SESSION_B, { type: 'turn/start', data: { turn: 1 } })
  assert.equal(agentA.__tools.size, 3)
  assert.equal(agentB.__tools.size, 3)

  const store = fx.plugin.bindingStore
  const oldPath = store.filePath
  const savedBefore = fs.readFileSync(oldPath, 'utf8')
  const beforeA = store.get(SESSION_A)
  const beforeB = store.get(SESSION_B)
  const assertSavedIntact = () => {
    assert.equal(fs.readFileSync(oldPath, 'utf8'), savedBefore)
    const reloaded = new SessionBindingStore({ path: oldPath })
    assert.deepEqual(reloaded.get(SESSION_A), beforeA)
    assert.deepEqual(reloaded.get(SESSION_B), beforeB)
    const leftovers = fs.readdirSync(path.dirname(oldPath)).filter(name => name.includes('.tmp'))
    assert.deepEqual(leftovers, [])
  }
  const withRenameFailure = async (fn) => {
    const original = fs.renameSync
    fs.renameSync = (from, to) => {
      if (to === oldPath) throw new Error('fixture: rename unavailable')
      return original(from, to)
    }
    try {
      return await fn()
    } finally {
      fs.renameSync = original
    }
  }

  // Bind a third session to the shared album while the replace fails: map and
  // saved file keep only the two original bindings.
  const bindFail = await withRenameFailure(() => fx.callApi('POST', '/api/tokilife/session-bindings', {
    session_id: SESSION_C, album_id: ALBUM_A,
  }))
  assert.equal(bindFail.status, 500)
  assert.equal(bindFail.json.code, 'save_failed')
  assert.equal(store.get(SESSION_C), null)
  assertSavedIntact()

  // Rebind failure: old binding, old tools and other shared session stay valid.
  const rebindFail = await withRenameFailure(() => fx.callApi('POST', '/api/tokilife/session-bindings/rebind', {
    ...bindingBasis(fx, SESSION_A), session_id: SESSION_A, album_id: ALBUM_B, from_album_id: ALBUM_A,
  }))
  assert.equal(rebindFail.status, 500)
  assert.equal(rebindFail.json.code, 'save_failed')
  assert.deepEqual(store.get(SESSION_A), beforeA)
  assert.equal(agentA.__tools.size, 3)
  assert.equal(agentB.__tools.size, 3)
  let listed = await fx.callApi('GET', '/api/tokilife/session-bindings')
  assert.equal(listed.json.bindings.find(b => b.session_id === SESSION_A).status, 'mounted')
  assert.equal(listed.json.bindings.find(b => b.session_id === SESSION_B).status, 'mounted')
  assertSavedIntact()

  // Unbind failure: binding, mounted tools and saved file survive.
  const unbindFail = await withRenameFailure(() => fx.callApi('POST', '/api/tokilife/session-bindings/unbind', {
    ...bindingBasis(fx, SESSION_A), session_id: SESSION_A,
  }))
  assert.equal(unbindFail.status, 500)
  assert.equal(unbindFail.json.code, 'save_failed')
  assert.deepEqual(store.get(SESSION_A), beforeA)
  assert.equal(agentA.__tools.size, 3)
  assert.equal(agentB.__tools.size, 3)
  listed = await fx.callApi('GET', '/api/tokilife/session-bindings')
  assert.equal(listed.json.bindings.find(b => b.session_id === SESSION_A).status, 'mounted')
  assertSavedIntact()

  // Actual write-path failure (parent path is a file) also keeps old mapping,
  // registration and status; restore path before reloading.
  store.filePath = path.join(oldPath, 'cannot-create.json')
  const writeFail = await fx.callApi('POST', '/api/tokilife/session-bindings/rebind', {
    ...bindingBasis(fx, SESSION_A), session_id: SESSION_A, album_id: ALBUM_B, from_album_id: ALBUM_A,
  })
  store.filePath = oldPath
  assert.equal(writeFail.status, 500)
  assert.equal(writeFail.json.code, 'save_failed')
  assert.deepEqual(store.get(SESSION_A), beforeA)
  assert.equal(agentA.__tools.size, 3)
  assert.equal(agentB.__tools.size, 3)
  listed = await fx.callApi('GET', '/api/tokilife/session-bindings')
  assert.equal(listed.json.bindings.find(b => b.session_id === SESSION_A).status, 'mounted')
  assertSavedIntact()

  // Existing v1 binding files without bindingId still load with a stable
  // legacy instance id and remain usable after upgrade.
  const legacyPath = path.join(fx.root, 'legacy-bindings.json')
  fs.writeFileSync(legacyPath, JSON.stringify({
    version: 1,
    bindings: {
      [SESSION_C]: {
        sessionId: SESSION_C, albumId: ALBUM_A, characterId: 'char-a', characterName: '小蓝',
        albumName: '日常相册', sessionTitle: '旧会话', workspaceLabel: '工作区A',
        boundAt: 1, updatedAt: 1, revision: 1,
      },
    },
  }), 'utf8')
  const legacyStore = new SessionBindingStore({ path: legacyPath })
  const legacy = legacyStore.get(SESSION_C)
  assert.match(legacy.bindingId, /^legacy-[0-9a-f]{32}$/u)
  assert.equal(new SessionBindingStore({ path: legacyPath }).get(SESSION_C).bindingId, legacy.bindingId)
})
test('UX-03D Desktop compiles all runtime tools with the host ValueSchema subset', async t => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'ux03b-'))
  t.after(() => fs.rmSync(root, { recursive: true, force: true }))
  const pkg = path.join(root, 'app.asar/dsh/node_modules/@deepseek-ai/dsh-tools')
  fs.mkdirSync(pkg, { recursive: true })
  fs.writeFileSync(path.join(pkg, 'index.js'), 'exports.defineTool = spec => ({ ...spec, compiled: true })')
  const previous = process.resourcesPath
  process.resourcesPath = root
  let mount
  try {
    mount = (await import('../src/plugin.js?desktop')).mountFeiyuPlugin
  } finally {
    if (previous === undefined) delete process.resourcesPath
    else process.resourcesPath = previous
  }
  const fx = createHostFixture(t, { mount })
  await bindViaApi(fx, SESSION_A, ALBUM_A)
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 1 } })
  const tools = fx.agents.get(SESSION_A).__tools
  assert.equal(tools.size, 3)
  function check(schema) {
    for (const key of Object.keys(schema)) {
      assert.ok(['type', 'enum', 'const', 'items', 'properties', 'additionalProperties', 'description'].includes(key), key)
    }
    for (const prop of Object.values(schema.properties || {})) check(prop)
    if (schema.items) check(schema.items)
    if (schema.type === 'object' || 'additionalProperties' in schema) {
      assert.equal(typeof schema.additionalProperties, 'boolean')
    }
  }
  for (const spec of tools.values()) {
    assert.equal(spec.compiled, true)
    for (const field of Object.values(spec.parameters)) check(field)
    assert.equal(spec.output.schema.type, 'object')
    assert.equal(spec.output.schema.additionalProperties, false)
    check(spec.output.schema)
    const result = await spec.execute({}, {})
    assert.equal(JSON.parse(spec.output.render({}, result)[0].text).ok, false)
  }
})

test('W3-E: mountRuntime detects preset-blocked tools via tools.get() and reports tools_blocked_by_preset instead of mounted', async t => {
  const fx = createHostFixture(t, { withAgents: [] })
  const marks = async () => (await fx.callApi('GET', '/api/tokilife/binding-marks')).json.sessionIds

  // 1. DSH chat preset whitelist (allow: [web_search, web_fetch]) silently filters all 3 album tools.
  const chatAgent = fx.makeAgent(SESSION_A, {
    toolsGet: () => undefined,
  })
  await bindViaApi(fx, SESSION_A, ALBUM_A)
  await fx.emitAsync('agent/created', { agent: chatAgent })
  let res = await fx.callApi('GET', '/api/tokilife/session-bindings')
  const blocked = res.json.bindings.find(b => b.session_id === SESSION_A)
  assert.equal(blocked.status, 'tools_blocked_by_preset')
  assert.notEqual(blocked.status, 'mounted')
  assert.match(blocked.mount_error, /纯聊天（Chat）预设/u)
  assert.match(blocked.mount_error, /标准（Standard）模式/u)
  assert.equal(chatAgent.__tools.size, 0, 'blocked mount must unregister all tools cleanly')
  assert.equal((await marks()).includes(SESSION_A), false, 'blocked session must not display active sidebar mark')

  // 2. Partial block (only 2 of 3 tools visible) still fails closed and cleans up.
  const partialAgent = fx.makeAgent(SESSION_B, {
    toolsGet: (name, _agent, map) => (name === 'album_request_image' ? undefined : map.get(name)),
  })
  await bindViaApi(fx, SESSION_B, ALBUM_B)
  await fx.emitAsync('agent/created', { agent: partialAgent })
  res = await fx.callApi('GET', '/api/tokilife/session-bindings')
  const partial = res.json.bindings.find(b => b.session_id === SESSION_B)
  assert.equal(partial.status, 'tools_blocked_by_preset')
  assert.equal(partialAgent.__tools.size, 0)

  // 3. Standard preset where tools.get(name, agent) returns each registered tool mounts normally.
  const stdAgent = fx.makeAgent(SESSION_A, {
    toolsGet: (name, targetAgent, map) => {
      assert.equal(targetAgent, stdAgent)
      return map.get(name)
    },
  })
  await fx.emitAsync('agent/created', { agent: stdAgent })
  res = await fx.callApi('GET', '/api/tokilife/session-bindings')
  const okBinding = res.json.bindings.find(b => b.session_id === SESSION_A)
  assert.equal(okBinding.status, 'mounted')
  assert.equal(okBinding.mount_error, '')
  assert.equal(stdAgent.__tools.size, 3)
  assert.equal((await marks()).includes(SESSION_A), true)
})
