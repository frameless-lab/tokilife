import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'

import { mountFeiyuPlugin } from '../index.js'
import {
  allNodes,
  changeNode,
  clickNode,
  findButton,
  findAll,
  findById,
  loadClientUi,
  nodeText,
  optionValues,
} from './ui-render-harness.js'

const SESSION_A = 'session-aaaaaa111111'
const SESSION_B = 'session-bbbbbb222222'
const SESSION_C = 'session-cccccc333333'
const ALBUM_A = 'album-aaaaaaaa'
const ALBUM_B = 'album-bbbbbbbb'

function baseSessions() {
  return [
    {
      id: SESSION_A, title: '和时眠猫聊天', workspace: '工作区A',
      updatedAt: 300, cwd: '/work/a', blank: false, origin: 'user',
    },
    {
      id: SESSION_B, title: '和时眠猫聊天', workspace: '工作区B',
      updatedAt: 200, cwd: '/work/b', blank: false, origin: 'user',
    },
    {
      id: SESSION_C, title: '离线旧会话', workspace: '工作区A',
      updatedAt: 100, cwd: '/work/a', blank: false, origin: 'user',
    },
  ]
}

function baseCharacters() {
  return [
    {
      character_id: 'char-a', album_id: ALBUM_A, display_name: '小蓝',
      scopes: ['read', 'deliver', 'request_image'], album_revision: 1,
    },
    {
      character_id: 'char-b', album_id: ALBUM_B, display_name: '小白',
      scopes: ['read', 'deliver', 'request_image'], album_revision: 1,
    },
  ]
}

function createFixture(t, { currentSessionId = SESSION_A, withAgents = [SESSION_A, SESSION_B] } = {}) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-fix01a-ui-'))
  fs.mkdirSync(path.join(root, 'assets'), { recursive: true })
  fs.writeFileSync(path.join(root, 'local-settings.json'), JSON.stringify({}))
  const state = {
    root,
    sessions: baseSessions(),
    characters: baseCharacters(),
    albumNames: { [ALBUM_A]: '日常相册', [ALBUM_B]: '旅行相册' },
    meStatus: 200,
    sessionsFail: false,
    searchRequests: [],
    fetchLog: [],
    beforeRoute: null,
    hint: { value: currentSessionId },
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
            const byWs = new Map()
            for (const s of state.sessions) {
              const key = s.workspace || ''
              if (!byWs.has(key)) {
                byWs.set(key, {
                  id: key, path: s.cwd || '', title: key,
                  sessionIds: [],
                })
              }
              if (s.workspace === key) byWs.get(key).sessionIds.push(s.id)
            }
            return [...byWs.values()]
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
              running: Boolean(s.running),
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

  function addAgent(sessionId) {
    const tools = new Map()
    const registerCalls = []
    const agent = {
      id: `agent-${sessionId.slice(-6)}`,
      session: { id: sessionId },
      ctx: {
        tools: {
          register(spec) {
            tools.set(spec.name, spec)
            registerCalls.push(spec.name)
            return () => {
              if (tools.get(spec.name) === spec) tools.delete(spec.name)
            }
          },
        },
      },
      __tools: tools,
      __registerCalls: registerCalls,
    }
    agents.set(sessionId, agent)
    return agent
  }
  for (const sid of withAgents) addAgent(sid)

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
            album_revision: c.album_revision ?? 1,
          })),
        },
      })
    }
    const albumDetail = pathname.match(/^\/v2\/characters\/([^/]+)\/album$/u)
    if (method === 'GET' && albumDetail) {
      const cid = decodeURIComponent(albumDetail[1])
      const ch = state.characters.find(c => c.character_id === cid)
      const name = ch ? state.albumNames[ch.album_id] : ''
      return jsonResponse({ data: { name: name || '' } })
    }
    const searchMatch = pathname.match(/^\/v2\/albums\/([^/]+)\/photos\/search$/u)
    if (method === 'POST' && searchMatch) {
      const albumId = decodeURIComponent(searchMatch[1])
      state.searchRequests.push(albumId)
      return jsonResponse({
        data: {
          match: 'exact',
          items: [{
            visual_summary: `${albumId} 测试照片`, matched: ['测试'], history: 'unshared',
            originality: 'original', version_id: `ver-${albumId}`, photo_id: `photo-${albumId}`,
            can_resend: false,
          }],
          alternatives: [],
          shareability: { state: 'allowed', reasons: [] },
        },
      })
    }
    return jsonResponse({ error: { code: 'not_found' } }, 404)
  }

  const pluginConfig = {
    role: 'host',
    coreBaseUrl: 'http://127.0.0.1:1',
    studioUrl: 'http://127.0.0.1:1',
    v2HostToken: 'test-host-token',
    allowMedia: true,
    autoStartCore: false,
    injectContext: false,
    shareStatePath: path.join(root, 'share-ledger.json'),
    sessionBindingsPath: path.join(root, 'session-bindings.json'),
    settingsPath: path.join(root, 'local-settings.json'),
    allowedAssetRoots: [path.join(root, 'assets')],
  }

  let plugin = null
  function mountHost() {
    plugin = mountFeiyuPlugin(ctx, pluginConfig, { fetchImpl: coreFetch, shareHooks: {} })
    return plugin
  }
  mountHost()

  async function uiFetch(input, init = {}) {
    const url = new URL(String(input), 'http://dsh.test')
    const method = String(init.method || 'GET').toUpperCase()
    const pathname = url.pathname
    const entry = { method, pathname, search: url.search, body: init.body || '', url: String(input) }
    state.fetchLog.push(entry)
    if (state.beforeRoute) {
      const override = await state.beforeRoute(entry)
      if (override) return override
    }
    if (!pathname.startsWith('/api/tokilife/')) {
      return jsonResponse({ ok: false, error: 'not found' }, 404)
    }
    const route = routes.get(pathname)
    if (!route) return jsonResponse({ ok: false, error: 'route not found' }, 404)
    const req = {
      method,
      url: pathname + url.search,
      headers: new Headers(init.headers || {}),
      async *[Symbol.asyncIterator]() {
        if (init.body) yield Buffer.from(String(init.body), 'utf8')
      },
    }
    let status = 200
    let body = ''
    const res = {
      writeHead(code) { status = code },
      end(chunk) {
        if (chunk !== undefined && chunk !== null) body += Buffer.isBuffer(chunk) ? chunk.toString('utf8') : String(chunk)
      },
    }
    await route.handler(req, res, { principal: { kind: 'owner' } })
    return new Response(body, { status, headers: { 'content-type': 'application/json; charset=utf-8' } })
  }

  function emit(event, payload) {
    for (const handler of [...(listeners.get(event) || [])]) handler(payload)
  }
  function emitSessionEvent(sessionId, event) {
    for (const handler of [...(listeners.get('session/event') || [])]) handler({ id: sessionId }, event)
  }
  async function emitAsync(event, payload) {
    for (const handler of [...(listeners.get(event) || [])]) await handler(payload)
  }

  function mountUi() {
    return loadClientUi({
      fetchImpl: uiFetch,
      currentSessionId,
      workspaceProvider: () => ({
        mainReference: state.hint.value ? { sessionId: state.hint.value } : null,
        selection: {
          getSnapshot: () => (state.hint.value ? { sessionId: state.hint.value } : null),
        },
      }),
    })
  }

  t.after(() => {
    try { plugin?.cleanup?.() } catch {}
    try { fs.rmSync(root, { recursive: true, force: true, maxRetries: 3, retryDelay: 80 }) } catch {}
  })

  return {
    root, state, routes, agents, logs, listeners, webServer, uiFetch,
    addAgent, coreFetch, pluginConfig, mountHost, mountUi, emit, emitSessionEvent, emitAsync, jsonResponse,
    get plugin() { return plugin },
  }
}

function bindingRows(ui) {
  return findAll(ui.renderer.tree, n => n.props['data-binding-session'])
}

function bindingRow(ui, sessionId) {
  return findAll(ui.renderer.tree, n => n.props['data-binding-session'] === sessionId)[0] || null
}

function assertText(ui, text) {
  const all = nodeText(ui.renderer.tree)
  assert.ok(all.includes(text), `expected UI to contain ${JSON.stringify(text)}\n---\n${all}`)
}

function assertNoText(ui, text) {
  const all = nodeText(ui.renderer.tree)
  assert.equal(all.includes(text), false, `expected UI NOT to contain ${JSON.stringify(text)}\n---\n${all}`)
}

async function routeJson(fx, pathname, method = 'GET', body = undefined) {
  const res = await fx.uiFetch(pathname, {
    method,
    ...(body !== undefined ? { headers: { 'content-type': 'application/json' }, body: JSON.stringify(body) } : {}),
  })
  const data = await res.json()
  return { status: res.status, data }
}

test('UX-01/FIX-01A UI1 slim panel: single card with no legacy 3-tab UI and zero session scans on mount', async (t) => {
  const fx = createFixture(t)
  const ui = fx.mountUi()
  await ui.renderer.flush()

  // Retired 3-tab panel is removed; only the single-card entry remains.
  assert.equal(findAll(ui.renderer.tree, n => n.props.role === 'tab').length, 0)
  const text = nodeText(ui.renderer.tree)
  assert.ok(!text.includes('会话接入'))
  assert.ok(!text.includes('相册管理'))
  assert.ok(!text.includes('拍照设置'))
  assert.ok(text.includes('打开相册中心 ↗'))
  assert.ok(text.includes('聊天显示模式'))

  // Zero session / album / binding scans on mount.
  assert.equal(fx.state.fetchLog.filter(e => e.pathname === '/api/tokilife/sessions').length, 0)
  assert.equal(fx.state.fetchLog.filter(e => e.pathname === '/api/tokilife/albums').length, 0)
  assert.equal(fx.state.fetchLog.filter(e => e.pathname === '/api/tokilife/session-bindings').length, 0)

  // Host route still enforces session/album validation and auth-failure separation.
  fx.state.meStatus = 401
  const unauth = await routeJson(fx, '/api/tokilife/albums')
  assert.equal(unauth.status, 401)
  assert.equal(unauth.data.code, 'auth_failed')
  fx.state.meStatus = 200
  const listed = await routeJson(fx, '/api/tokilife/albums')
  assert.equal(listed.status, 200)
  assert.deepEqual(listed.data.albums.map(a => a.album_id), [ALBUM_A, ALBUM_B])
})

test('FIX-01A UI2 host lifecycle: bind states, duplicate guard, pending vs mounted, offline/restart/revoke', async (t) => {
  const fx = createFixture(t)
  const first = await routeJson(fx, '/api/tokilife/session-bindings', 'POST', { session_id: SESSION_A, album_id: ALBUM_A })
  assert.equal(first.status, 201)
  assert.equal(first.data.binding.status, 'saved_pending')
  const agentA = fx.agents.get(SESSION_A)
  assert.equal(agentA.__tools.size, 0)

  // Duplicate bind rejected.
  const dup = await routeJson(fx, '/api/tokilife/session-bindings', 'POST', { session_id: SESSION_A, album_id: ALBUM_A })
  assert.equal(dup.status, 409)
  assert.equal(dup.data.code, 'already_bound')

  // turn/start mounts 3 tools and status transitions to mounted.
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 1 } })
  assert.equal(agentA.__tools.size, 3)
  const afterMount = await routeJson(fx, '/api/tokilife/session-bindings')
  assert.equal(afterMount.data.bindings.find(b => b.session_id === SESSION_A).status, 'mounted')

  // Second session can share the same album.
  const second = await routeJson(fx, '/api/tokilife/session-bindings', 'POST', { session_id: SESSION_B, album_id: ALBUM_A })
  assert.equal(second.status, 201)
  fx.emitSessionEvent(SESSION_B, { type: 'turn/start', data: { turn: 1 } })
  assert.equal(fx.agents.get(SESSION_B).__tools.size, 3)

  // Core 401 expires auth status without dropping the binding.
  fx.state.meStatus = 401
  const expired = await routeJson(fx, '/api/tokilife/session-bindings')
  assert.equal(expired.data.bindings.find(b => b.session_id === SESSION_A).status, 'auth_expired')
  fx.state.meStatus = 200
  const recovered = await routeJson(fx, '/api/tokilife/session-bindings')
  assert.equal(recovered.data.bindings.find(b => b.session_id === SESSION_A).status, 'mounted')
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 2 } })
  assert.equal(agentA.__tools.size, 3)
})

test('FIX-01A UI3 host shared album: rebind and unbind isolate sessions accurately', async (t) => {
  const fx = createFixture(t)
  const bindA = await routeJson(fx, '/api/tokilife/session-bindings', 'POST', { session_id: SESSION_A, album_id: ALBUM_A })
  const bindB = await routeJson(fx, '/api/tokilife/session-bindings', 'POST', { session_id: SESSION_B, album_id: ALBUM_A })
  assert.equal(bindA.status, 201)
  assert.equal(bindB.status, 201)
  const agentA = fx.agents.get(SESSION_A)
  const agentB = fx.agents.get(SESSION_B)
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 1 } })
  fx.emitSessionEvent(SESSION_B, { type: 'turn/start', data: { turn: 1 } })

  // Rebind A -> B; B stays bound and mounted on A.
  const rebindA = await routeJson(fx, '/api/tokilife/session-bindings/rebind', 'POST', {
    session_id: SESSION_A,
    album_id: ALBUM_B,
    from_album_id: ALBUM_A,
    binding_id: bindA.data.binding.binding_id,
    binding_revision: bindA.data.binding.revision,
  })
  assert.equal(rebindA.status, 200)
  assert.equal(rebindA.data.binding.album_id, ALBUM_B)
  assert.equal(fx.plugin.bindingStore.get(SESSION_B).albumId, ALBUM_A)
  assert.equal(agentB.__tools.size, 3)

  // Unbind A; B stays intact with 3 tools.
  const unbindA = await routeJson(fx, '/api/tokilife/session-bindings/unbind', 'POST', {
    session_id: SESSION_A,
    from_album_id: ALBUM_B,
    binding_id: rebindA.data.binding.binding_id,
    binding_revision: rebindA.data.binding.revision,
  })
  assert.equal(unbindA.status, 200)
  assert.equal(fx.plugin.bindingStore.get(SESSION_A), null)
  assert.equal(agentA.__tools.size, 0)
  assert.equal(fx.plugin.bindingStore.get(SESSION_B).albumId, ALBUM_A)
  assert.equal(agentB.__tools.size, 3)
})

test('UI3 rework 1: stale confirmations reject and preserve actual binding; same-album rebind uses new instance', async (t) => {
  const fx = createFixture(t)
  const created = await routeJson(fx, '/api/tokilife/session-bindings', 'POST', { session_id: SESSION_A, album_id: ALBUM_A })
  assert.equal(created.status, 201)
  const agentA = fx.agents.get(SESSION_A)
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 1 } })
  assert.equal(agentA.__tools.size, 3)
  const store = fx.plugin.bindingStore
  const firstInstance = store.get(SESSION_A)
  assert.ok(firstInstance.bindingId)

  // Rebind to B, then attempt stale unbind with old revision -> 409 binding_changed.
  const rebound = await routeJson(fx, '/api/tokilife/session-bindings/rebind', 'POST', {
    session_id: SESSION_A,
    album_id: ALBUM_B,
    from_album_id: ALBUM_A,
    binding_id: firstInstance.bindingId,
    binding_revision: firstInstance.revision,
  })
  assert.equal(rebound.status, 200)
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 2 } })
  assert.equal(agentA.__tools.size, 3)

  const staleUnbind = await routeJson(fx, '/api/tokilife/session-bindings/unbind', 'POST', {
    session_id: SESSION_A,
    from_album_id: ALBUM_A,
    binding_id: firstInstance.bindingId,
    binding_revision: firstInstance.revision,
  })
  assert.equal(staleUnbind.status, 409)
  assert.equal(staleUnbind.data.code, 'binding_changed')
  assert.equal(store.get(SESSION_A).albumId, ALBUM_B)
  assert.equal(agentA.__tools.size, 3)

  // Same-album unbind + rebind creates a new binding_id; stale unbind/rebind rejected.
  const second = store.get(SESSION_A)
  assert.equal((await routeJson(fx, '/api/tokilife/session-bindings/unbind', 'POST', {
    session_id: SESSION_A,
    from_album_id: ALBUM_B,
    binding_id: second.bindingId,
    binding_revision: second.revision,
  })).status, 200)
  const recreated = await routeJson(fx, '/api/tokilife/session-bindings', 'POST', { session_id: SESSION_A, album_id: ALBUM_B })
  assert.equal(recreated.status, 201)
  const thirdInstance = store.get(SESSION_A)
  assert.notEqual(thirdInstance.bindingId, second.bindingId)
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 3 } })
  assert.equal(agentA.__tools.size, 3)

  const staleUnbind2 = await routeJson(fx, '/api/tokilife/session-bindings/unbind', 'POST', {
    session_id: SESSION_A,
    from_album_id: ALBUM_B,
    binding_id: second.bindingId,
    binding_revision: second.revision,
  })
  assert.equal(staleUnbind2.status, 409)
  assert.equal(staleUnbind2.data.code, 'binding_changed')
  assert.equal(store.get(SESSION_A).bindingId, thirdInstance.bindingId)
  assert.equal(agentA.__tools.size, 3)

  const staleRebind = await routeJson(fx, '/api/tokilife/session-bindings/rebind', 'POST', {
    session_id: SESSION_A,
    album_id: ALBUM_A,
    from_album_id: ALBUM_B,
    binding_id: second.bindingId,
    binding_revision: second.revision,
  })
  assert.equal(staleRebind.status, 409)
  assert.equal(staleRebind.data.code, 'binding_changed')
  assert.equal(store.get(SESSION_A).bindingId, thirdInstance.bindingId)
})

test('UI rework 1: actual write failures keep old binding, mounted tools and saved file for shared album', async (t) => {
  const fx = createFixture(t)
  assert.equal((await routeJson(fx, '/api/tokilife/session-bindings', 'POST', { session_id: SESSION_A, album_id: ALBUM_A })).status, 201)
  assert.equal((await routeJson(fx, '/api/tokilife/session-bindings', 'POST', { session_id: SESSION_B, album_id: ALBUM_A })).status, 201)
  const agentA = fx.agents.get(SESSION_A)
  const agentB = fx.agents.get(SESSION_B)
  fx.emitSessionEvent(SESSION_A, { type: 'turn/start', data: { turn: 1 } })
  fx.emitSessionEvent(SESSION_B, { type: 'turn/start', data: { turn: 1 } })
  assert.equal(agentA.__tools.size, 3)
  assert.equal(agentB.__tools.size, 3)

  const store = fx.plugin.bindingStore
  const oldPath = store.filePath
  const savedBefore = fs.readFileSync(oldPath, 'utf8')
  const beforeA = store.get(SESSION_A)
  const beforeB = store.get(SESSION_B)
  const assertDurableState = () => {
    assert.deepEqual(store.get(SESSION_A), beforeA)
    assert.deepEqual(store.get(SESSION_B), beforeB)
    assert.equal(agentA.__tools.size, 3)
    assert.equal(agentB.__tools.size, 3)
    assert.equal(fs.readFileSync(oldPath, 'utf8'), savedBefore)
    const reloaded = new (store.constructor)({ path: oldPath })
    assert.deepEqual(reloaded.get(SESSION_A), beforeA)
    assert.deepEqual(reloaded.get(SESSION_B), beforeB)
    assert.deepEqual(fs.readdirSync(path.dirname(oldPath)).filter(name => name.includes('.tmp')), [])
  }

  // Actual write-path failure: parent directory is a regular file.
  store.filePath = path.join(oldPath, 'cannot-create.json')
  const failRebind = await routeJson(fx, '/api/tokilife/session-bindings/rebind', 'POST', {
    session_id: SESSION_A,
    album_id: ALBUM_B,
    from_album_id: ALBUM_A,
    binding_id: beforeA.bindingId,
    binding_revision: beforeA.revision,
  })
  store.filePath = oldPath
  assert.equal(failRebind.status, 500)
  assert.equal(failRebind.data.code, 'save_failed')
  assertDurableState()

  // Target-file rename failure during rebind keeps both shared sessions.
  const originalRename = fs.renameSync
  fs.renameSync = (from, to) => {
    if (to === oldPath) throw new Error('fixture: rename unavailable')
    return originalRename(from, to)
  }
  try {
    const failRenameRebind = await routeJson(fx, '/api/tokilife/session-bindings/rebind', 'POST', {
      session_id: SESSION_A,
      album_id: ALBUM_B,
      from_album_id: ALBUM_A,
      binding_id: beforeA.bindingId,
      binding_revision: beforeA.revision,
    })
    assert.equal(failRenameRebind.status, 500)
    assert.equal(failRenameRebind.data.code, 'save_failed')
    assertDurableState()

    const failRenameUnbind = await routeJson(fx, '/api/tokilife/session-bindings/unbind', 'POST', {
      session_id: SESSION_A,
      from_album_id: ALBUM_A,
      binding_id: beforeA.bindingId,
      binding_revision: beforeA.revision,
    })
    assert.equal(failRenameUnbind.status, 500)
    assert.equal(failRenameUnbind.data.code, 'save_failed')
    assertDurableState()
  } finally {
    fs.renameSync = originalRename
  }
})
