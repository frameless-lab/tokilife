import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { EventEmitter, once } from 'node:events'
import fs from 'node:fs'
import http from 'node:http'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'

import { mountFeiyuPlugin } from '../index.js'
import { createGoRuntime } from '../src/go-runtime.js'
import { buildCompactNoProxy } from '../src/local-fetch.js'

const SRC_DIR = path.dirname(fileURLToPath(new URL('../src/local-fetch.js', import.meta.url)))

function makeJsonResponse(data, status = 200) {
  return new Response(JSON.stringify(data), {
    status,
    headers: { 'content-type': 'application/json; charset=utf-8' },
  })
}

function makeFakeRes() {
  const state = { statusCode: 0, headers: {}, body: '' }
  return {
    state,
    writeHead(code, headers) {
      state.statusCode = code
      Object.assign(state.headers, headers || {})
    },
    end(chunk) {
      if (chunk !== undefined && chunk !== null) {
        state.body += Buffer.isBuffer(chunk) ? chunk.toString('utf8') : String(chunk)
      }
    },
  }
}

function makeFakeReq({ method = 'POST', url = '/', headers = {}, body } = {}) {
  const payload = body === undefined ? null : Buffer.from(JSON.stringify(body), 'utf8')
  return {
    method,
    url,
    headers,
    async *[Symbol.asyncIterator]() {
      if (payload) yield payload
    },
  }
}

function createHostHarness(t, { config = {}, deps = {} } = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-wave2-a-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true, maxRetries: 3, retryDelay: 50 }))
  const routes = new Map()
  const listeners = new Map()
  const agents = new Map()
  const logs = []
  const webServer = {
    register(spec) {
      routes.set(spec.path, spec)
      return () => {
        if (routes.get(spec.path) === spec) routes.delete(spec.path)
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
    effect() {},
    get(name) {
      if (name === 'webServer') return webServer
      if (name === 'agents') {
        return {
          get(id) { return agents.get(id) || null },
          list() { return [...agents.values()] },
        }
      }
      if (name === 'sessionController') {
        return {
          async list() {
            return [...agents.keys()].map(id => ({
              sessionId: id,
              updatedAt: Date.now(),
              blank: false,
              cwd: dir,
              agentAvailable: true,
              running: false,
              projections: { values: { title: '测试会话' } },
            }))
          },
        }
      }
      return undefined
    },
    webServer,
  }
  const makeAgent = (sessionId) => {
    const tools = new Map()
    const agent = {
      id: `agent-${sessionId}`,
      session: { id: sessionId },
      ctx: {
        tools: {
          register(spec) {
            tools.set(spec.name, spec)
            return () => {
              if (tools.get(spec.name) === spec) tools.delete(spec.name)
            }
          },
        },
      },
      __tools: tools,
    }
    agents.set(sessionId, agent)
    return agent
  }
  const baseConfig = {
    role: 'host',
    coreBaseUrl: 'http://127.0.0.1:17866',
    studioUrl: 'http://127.0.0.1:17865',
    v2HostToken: 'tok-wave2-host',
    autoStartCore: false,
    allowMedia: true,
    settingsPath: path.join(dir, 'local-settings.json'),
    shareStatePath: path.join(dir, 'share-ledger.json'),
    sessionBindingsPath: path.join(dir, 'session-bindings.json'),
    allowedAssetRoots: [dir],
    ...config,
  }
  const plugin = mountFeiyuPlugin(ctx, baseConfig, { shareHooks: {}, ...deps })
  t.after(() => { try { plugin.cleanup() } catch {} })
  return {
    dir,
    routes,
    logs,
    agents,
    plugin,
    makeAgent,
    emit(event, ...args) {
      for (const h of [...(listeners.get(event) || [])]) h(...args)
    },
    async emitAsync(event, ...args) {
      for (const h of [...(listeners.get(event) || [])]) await h(...args)
    },
  }
}

test('P0-02: stopOwned waits for owned child process exit before resolving', async () => {
  const logs = []
  let childExited = false
  let stdinEnded = false
  let spawnCount = 0

  const makeDelayedChild = () => {
    const child = new EventEmitter()
    child.exitCode = null
    child.signalCode = null
    child.stderr = new EventEmitter()
    child.stdin = Object.assign(new EventEmitter(), {
      end() {
        stdinEnded = true
        setTimeout(() => {
          child.exitCode = 0
          childExited = true
          child.emit('exit', 0)
          child.emit('close', 0)
        }, 220)
      },
    })
    child.kill = () => {
      child.signalCode = 'SIGTERM'
      childExited = true
      child.emit('exit', null, 'SIGTERM')
      child.emit('close', null, 'SIGTERM')
    }
    return child
  }

  let coreReachable = false
  const runtime = createGoRuntime({
    config: {
      coreBaseUrl: 'http://127.0.0.1:18766',
      tokilifePath: process.execPath,
      coreConfigPath: fileURLToPath(import.meta.url),
    },
    credentials: () => ({ data: {} }),
    token: () => 'tok',
    checkHealth: async () => ({ reachable: coreReachable, status: coreReachable ? 200 : 0, authorized: coreReachable }),
    studioOrigin: 'http://127.0.0.1:18765',
    logWarn: (msg) => logs.push(msg),
    deps: {
      corePollIntervalMs: 10,
      coreStartTimeoutMs: 1000,
      stopOwnedPollMs: 20,
      stopOwnedTimeoutMs: 2000,
      fetchImpl: async () => ({ ok: true, status: 200, body: { cancel: async () => {} } }),
      spawnImpl: () => {
        spawnCount += 1
        coreReachable = true
        return makeDelayedChild()
      },
    },
  })

  const started = await runtime.ensureCore()
  assert.equal(started.started, true)
  assert.equal(spawnCount, 1)
  assert.equal(runtime.owns('core'), true)

  const t0 = Date.now()
  await runtime.stopOwned()
  const elapsed = Date.now() - t0

  assert.equal(stdinEnded, true, 'stopOwned must close child stdin for graceful shutdown')
  assert.equal(childExited, true, 'stopOwned must not resolve before child exits')
  assert.ok(elapsed >= 180, `stopOwned resolved too early (${elapsed}ms); expected >= 180ms`)
  assert.equal(runtime.owns('core'), false)
  assert.equal(logs.length, 0, `unexpected warn logs on clean stopOwned: ${JSON.stringify(logs)}`)
  runtime.dispose()
})

test('P0-03: forbidden during active turn never unmounts tools mid-turn, and expired auth reprobes & recovers on new turn', async (t) => {
  const SESSION_ID = 'session-wave2-p003'
  const ALBUM_ID = 'album-wave2-p003'
  let authorized = true
  let searchForbidden = true
  let meCalls = 0

  const fetchImpl = async (input) => {
    const url = new URL(String(input), 'http://127.0.0.1:17866')
    if (url.pathname === '/v2/me') {
      meCalls += 1
      if (!authorized) {
        return makeJsonResponse({ error: { code: 'binding_required' } }, 403)
      }
      return makeJsonResponse({
        data: {
          characters: [{
            character_id: 'char-1',
            album_id: ALBUM_ID,
            display_name: '小测试',
            scopes: ['read', 'deliver', 'request_image'],
          }],
        },
      }, 200)
    }
    if (url.pathname === `/v2/albums/${ALBUM_ID}/photos/search`) {
      if (searchForbidden) {
        return makeJsonResponse({ error: { code: 'forbidden' } }, 403)
      }
      return makeJsonResponse({
        data: { match: 'none', items: [], alternatives: [], shareability: { state: 'allowed', reasons: [] } },
      }, 200)
    }
    if (url.pathname === `/v2/albums/${ALBUM_ID}/generations`) {
      return makeJsonResponse({ error: { code: 'forbidden' } }, 403)
    }
    return makeJsonResponse({ error: { code: 'not_found' } }, 404)
  }

  const fx = createHostHarness(t, {
    deps: { fetchImpl, authReprobeCooldownMs: 0 },
  })
  const agent = fx.makeAgent(SESSION_ID)
  fx.plugin.bindingStore.add({
    sessionId: SESSION_ID,
    albumId: ALBUM_ID,
    characterId: 'char-1',
    characterName: '小测试',
    albumName: '测试相册',
  })
  fx.plugin.ensureSessionMounted(SESSION_ID)
  assert.equal(agent.__tools.size, 3, 'all 3 album tools should be mounted initially')

  // Simulate active turn 1 where Core revokes permission mid-turn.
  authorized = false
  searchForbidden = true
  await fx.emitAsync('agent/pre-step', {
    agent,
    turn: 1,
    step: 1,
    messages: [{ role: 'user', content: '发张照片看看' }],
  }, async () => ({ kind: 'continue', messages: [{ role: 'user', content: '发张照片看看' }] }))

  const searchResRaw = await agent.__tools.get('album_search').execute({ mode: 'daily' }, { agent, turn: 1 })
  const searchRes = JSON.parse(searchResRaw)
  assert.equal(searchRes.ok, false)
  assert.equal(searchRes.error.code, 'forbidden')

  // Yield macrotask to ensure no background refreshAuthStates unmounted tools mid-turn.
  await new Promise(r => setTimeout(r, 30))
  assert.equal(agent.__tools.has('album_request_image'), true, 'tools must stay registered during active turn')

  // Subsequent tool call in the same active turn succeeds in executing and returns structured forbidden.
  const reqResRaw = await agent.__tools.get('album_request_image').execute(
    { purpose: 'daily', scene: '卧室', visual_intent: '在卧室看书' },
    { agent, turn: 1 },
  )
  const reqRes = JSON.parse(reqResRaw)
  assert.equal(reqRes.ok, false)
  assert.equal(reqRes.error.code, 'forbidden')

  // Once the turn stops, deferred auth refresh runs and unmounts expired tools.
  await fx.emitAsync('agent/turn-stopping', { agent, turn: 1 })
  await new Promise(r => setTimeout(r, 30))
  assert.equal(agent.__tools.size, 0, 'tools should unmount after turn stops when auth is expired')

  // Now user re-grants permission in console (no handoff event sent to DSH).
  authorized = true
  searchForbidden = false
  const meCallsBefore = meCalls

  // Starting a new turn reprobes /v2/me and restores tools without getting permanently stuck.
  fx.emit('session/event', { id: SESSION_ID }, { type: 'turn/start' })
  await fx.emitAsync('agent/pre-step', {
    agent,
    turn: 2,
    step: 1,
    messages: [{ role: 'user', content: '再找找照片' }],
  }, async () => ({ kind: 'continue', messages: [{ role: 'user', content: '再找找照片' }] }))

  assert.ok(meCalls > meCallsBefore, 'new turn must reprobe /v2/me when previously expired')
  assert.equal(agent.__tools.size, 3, 'tools must recover and remount after permission is restored')
})

test('P1-01: localFetch bypasses NODE_USE_ENV_PROXY=1 + broken HTTP_PROXY for loopback, and buildCompactNoProxy has no spaces', async (t) => {
  // Verify compact NO_PROXY helper.
  const compact = buildCompactNoProxy({ NO_PROXY: 'foo.local, 127.0.0.1 , bar.local', no_proxy: 'baz.local' })
  assert.equal(/\s/.test(compact), false, `NO_PROXY must not contain whitespace: ${compact}`)
  assert.ok(compact.includes('localhost'))
  assert.ok(compact.includes('127.0.0.1'))
  assert.ok(compact.includes('::1'))

  // Start a real local loopback target server.
  const targetServer = http.createServer((req, res) => {
    res.writeHead(200, { 'content-type': 'application/json' })
    res.end(JSON.stringify({ ok: true, path: req.url, method: req.method }))
  })
  targetServer.listen(0, '127.0.0.1')
  await once(targetServer, 'listening')
  t.after(() => new Promise(r => targetServer.close(r)))
  const targetPort = targetServer.address().port

  // Start a trap HTTP proxy that records every hijacked request and returns 502.
  let proxyHits = 0
  const proxyServer = http.createServer((req, res) => {
    proxyHits += 1
    res.writeHead(502, { 'content-type': 'text/plain' })
    res.end('hijacked by proxy')
  })
  proxyServer.listen(0, '127.0.0.1')
  await once(proxyServer, 'listening')
  t.after(() => new Promise(r => proxyServer.close(r)))
  const proxyPort = proxyServer.address().port

  const localFetchUrl = pathToFileURL(path.join(SRC_DIR, 'local-fetch.js')).href
  const script = `
    import { localFetch } from ${JSON.stringify(localFetchUrl)};
    const target = ${JSON.stringify(`http://127.0.0.1:${targetPort}/healthz`)};
    const r = await localFetch(target, { method: 'GET', redirect: 'error' });
    const data = await r.json();
    console.log(JSON.stringify({ status: r.status, data }));
  `

  const env = {
    ...process.env,
    NODE_USE_ENV_PROXY: '1',
    HTTP_PROXY: `http://127.0.0.1:${proxyPort}`,
    HTTPS_PROXY: `http://127.0.0.1:${proxyPort}`,
    http_proxy: `http://127.0.0.1:${proxyPort}`,
    https_proxy: `http://127.0.0.1:${proxyPort}`,
  }
  delete env.NO_PROXY
  delete env.no_proxy

  const child = spawn(process.execPath, ['--input-type=module', '-e', script], {
    env,
    stdio: ['ignore', 'pipe', 'pipe'],
  })
  let stdout = ''
  let stderr = ''
  child.stdout.on('data', d => { stdout += d.toString() })
  child.stderr.on('data', d => { stderr += d.toString() })
  const [code] = await once(child, 'exit')
  assert.equal(code, 0, `child failed (code=${code}): ${stderr}`)
  const parsed = JSON.parse(stdout.trim())
  assert.equal(parsed.status, 200)
  assert.equal(parsed.data.ok, true)
  assert.equal(parsed.data.path, '/healthz')
  assert.equal(proxyHits, 0, 'localFetch must bypass HTTP_PROXY for 127.0.0.1')
})

test('P1-02: recoverShares waits for ensureCore + bootstrap-local token readiness instead of racing early', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-wave2-p102-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true, maxRetries: 3, retryDelay: 50 }))

  const credsFile = path.join(dir, 'credentials.local.json')
  const coreCfgFile = path.join(dir, 'core_service.local.json')
  const shareStatePath = path.join(dir, 'share-ledger.json')

  // Initial credentials have V1 token only; v2HostToken will be written during startup.
  fs.writeFileSync(credsFile, JSON.stringify({ bearerToken: 'v1-tok', mediaSigningKey: 'sig-key' }))
  fs.writeFileSync(coreCfgFile, JSON.stringify({
    data_dir: './state',
    characters: { dafeyu: { assets_dir: './assets', timezone: 'Asia/Shanghai' } },
    owners: { 'local-owner': { token_env: 'FEIYU_CORE_LOCAL_TOKEN', character_ids: ['dafeyu'] } },
  }))
  // Pre-seed a crashed handed_off delivery waiting for crash recovery.
  fs.writeFileSync(shareStatePath, JSON.stringify({
    version: 1,
    entries: [{
      opKey: 'op-crash-1',
      albumId: 'album-1',
      deliveryId: 'dlv-crash-1',
      stage: 'handoff_done',
      outcomeStatus: 'handed_off',
      outcomeReported: false,
      outcomeEvidence: { channel: 'dsh', message_seq: 42 },
      observedAtMs: Date.now() - 1000,
      updatedAt: Date.now() - 1000,
    }],
  }))

  let coreStarted = false
  const outcomeCalls = []
  const fetchImpl = async (input, init = {}) => {
    const url = new URL(String(input), 'http://127.0.0.1:17866')
    if (url.pathname === '/healthz') {
      if (!coreStarted) throw new Error('ECONNREFUSED')
      return makeJsonResponse({ ok: true }, 200)
    }
    if (url.pathname === '/api/settings') {
      return makeJsonResponse({ ok: true }, 200)
    }
    if (url.pathname === '/v2/albums/album-1/deliveries/dlv-crash-1/outcomes') {
      assert.equal(coreStarted, true, 'recoverShares must not race before Core is started')
      outcomeCalls.push({
        auth: init.headers?.authorization || init.headers?.Authorization || '',
        body: init.body ? JSON.parse(init.body) : null,
      })
      return makeJsonResponse({ data: { delivery_id: 'dlv-crash-1', status: 'handed_off' } }, 200)
    }
    return makeJsonResponse({ ok: true }, 200)
  }

  const spawnImpl = () => {
    const child = new EventEmitter()
    child.exitCode = null
    child.signalCode = null
    child.stderr = new EventEmitter()
    child.stdin = Object.assign(new EventEmitter(), {
      end() {
        child.exitCode = 0
        child.emit('exit', 0)
      },
    })
    child.kill = () => {
      child.signalCode = 'SIGTERM'
      child.emit('exit', null, 'SIGTERM')
    }
    setTimeout(() => {
      // Simulate v2HostToken becoming available on disk as Core starts.
      fs.writeFileSync(credsFile, JSON.stringify({
        bearerToken: 'v1-tok',
        mediaSigningKey: 'sig-key',
        v2HostToken: 'v2-bootstrapped-token',
        v2HostSubject: 'dsh-local',
      }))
      coreStarted = true
    }, 60)
    return child
  }

  const fx = createHostHarness(t, {
    config: {
      coreBaseUrl: 'http://127.0.0.1:17866',
      studioUrl: 'http://127.0.0.1:17865',
      v2HostToken: '',
      credentialsFile: credsFile,
      coreConfigPath: coreCfgFile,
      tokilifePath: process.execPath,
      autoStartCore: true,
      autoBootstrapLocal: false,
      shareStatePath,
    },
    deps: {
      fetchImpl,
      spawnImpl,
      corePollIntervalMs: 20,
      coreStartTimeoutMs: 2000,
    },
  })

  const recovery = await fx.plugin.shareRecovery
  assert.equal(outcomeCalls.length, 1, 'recoverShares should report pending outcome once Core and v2HostToken are ready')
  assert.equal(outcomeCalls[0].auth, 'Bearer v2-bootstrapped-token')
  assert.equal(recovery.reported, 1)
})

test('P1-07: sensitive write routes reject missing/non-owner peer and cross-origin requests, allow owner + same-origin', async (t) => {
  const SESSION_ID = 'session-p107'
  const ALBUM_ID = 'album-p107'
  const fetchImpl = async (input) => {
    const url = new URL(String(input), 'http://127.0.0.1:17866')
    if (url.pathname === '/healthz') return makeJsonResponse({ ok: true }, 200)
    if (url.pathname === '/v2/me') {
      return makeJsonResponse({
        data: {
          characters: [{
            character_id: 'char-p107',
            album_id: ALBUM_ID,
            display_name: '测试角色',
            scopes: ['read', 'deliver'],
          }],
        },
      }, 200)
    }
    if (url.pathname === '/v1/replenish/config') return makeJsonResponse({ ok: true, config: { enabled: false } }, 200)
    if (url.pathname === '/v1/replenish/status') return makeJsonResponse({ ok: true, has_api_key: false, api_key_masked: '' }, 200)
    if (url.pathname.endsWith('/album')) return makeJsonResponse({ data: { name: '测试相册' } }, 200)
    return makeJsonResponse({ ok: false }, 404)
  }

  const fx = createHostHarness(t, { deps: { fetchImpl } })
  fx.makeAgent(SESSION_ID)

  const ownerPeer = { principal: { kind: 'owner' } }
  const guestPeer = { principal: { kind: 'guest' } }
  const sameOriginHeaders = {
    host: '127.0.0.1:3000',
    origin: 'http://127.0.0.1:3000',
    'sec-fetch-site': 'same-origin',
    'content-type': 'application/json',
  }
  const crossOriginHeaders = {
    host: '127.0.0.1:3000',
    origin: 'https://evil.example',
    'sec-fetch-site': 'cross-site',
    'content-type': 'application/json',
  }

  // GET /api/tokilife/replenish must require owner auth (no anonymous API key mask leak).
  const repGetRoute = fx.routes.get('/api/tokilife/replenish')
  assert.equal(repGetRoute.auth, 'required')
  {
    const res = makeFakeRes()
    await repGetRoute.handler(makeFakeReq({ method: 'GET', headers: sameOriginHeaders }), res, undefined)
    assert.equal(res.state.statusCode, 401)
  }
  {
    const res = makeFakeRes()
    await repGetRoute.handler(makeFakeReq({ method: 'GET', headers: sameOriginHeaders }), res, guestPeer)
    assert.equal(res.state.statusCode, 403)
  }
  {
    const res = makeFakeRes()
    await repGetRoute.handler(makeFakeReq({ method: 'GET', headers: sameOriginHeaders }), res, ownerPeer)
    assert.equal(res.state.statusCode, 200)
  }

  // Sensitive POST write routes must enforce both same-origin and owner principal.
  const writeCases = [
    { path: '/api/tokilife/toggle', body: { allowMedia: false } },
    { path: '/api/tokilife/service/restart', body: {} },
    { path: '/api/tokilife/replenish/config', body: { enabled: false } },
    { path: '/api/tokilife/session-bindings', body: { session_id: SESSION_ID, album_id: ALBUM_ID } },
  ]

  for (const tc of writeCases) {
    const route = fx.routes.get(tc.path)
    assert.ok(route, `route ${tc.path} must be registered`)

    // 1. Cross-origin rejected (403) even with owner peer.
    const rCross = makeFakeRes()
    await route.handler(makeFakeReq({ method: 'POST', headers: crossOriginHeaders, body: tc.body }), rCross, ownerPeer)
    assert.equal(rCross.state.statusCode, 403, `${tc.path} must reject cross-origin`)
    assert.equal(JSON.parse(rCross.state.body).code, 'cross_origin_rejected')

    // 2. Missing peer rejected (401).
    const rAnon = makeFakeRes()
    await route.handler(makeFakeReq({ method: 'POST', headers: sameOriginHeaders, body: tc.body }), rAnon, undefined)
    assert.equal(rAnon.state.statusCode, 401, `${tc.path} must reject missing peer`)
    assert.equal(JSON.parse(rAnon.state.body).code, 'owner_required')

    // 3. Non-owner peer rejected (403).
    const rGuest = makeFakeRes()
    await route.handler(makeFakeReq({ method: 'POST', headers: sameOriginHeaders, body: tc.body }), rGuest, guestPeer)
    assert.equal(rGuest.state.statusCode, 403, `${tc.path} must reject non-owner peer`)
    assert.equal(JSON.parse(rGuest.state.body).code, 'owner_required')
  }

  // 4. Legitimate owner + same-origin succeeds on toggle, replenish/config, service/restart, and session-bindings.
  {
    const res = makeFakeRes()
    await fx.routes.get('/api/tokilife/toggle').handler(
      makeFakeReq({ method: 'POST', headers: sameOriginHeaders, body: { allowMedia: false } }),
      res,
      ownerPeer,
    )
    assert.equal(res.state.statusCode, 200)
    assert.equal(JSON.parse(res.state.body).allowMedia, false)
  }
  {
    const res = makeFakeRes()
    await fx.routes.get('/api/tokilife/replenish/config').handler(
      makeFakeReq({ method: 'POST', headers: sameOriginHeaders, body: { enabled: false } }),
      res,
      ownerPeer,
    )
    assert.equal(res.state.statusCode, 200)
  }
  {
    const res = makeFakeRes()
    await fx.routes.get('/api/tokilife/session-bindings').handler(
      makeFakeReq({ method: 'POST', headers: sameOriginHeaders, body: { session_id: SESSION_ID, album_id: ALBUM_ID } }),
      res,
      ownerPeer,
    )
    assert.equal(res.state.statusCode, 201)
    const created = JSON.parse(res.state.body).binding

    // Unbind rejects cross-origin & non-owner, allows owner + same-origin.
    const unbindRoute = fx.routes.get('/api/tokilife/session-bindings/unbind')
    const rCross = makeFakeRes()
    await unbindRoute.handler(
      makeFakeReq({
        method: 'POST',
        headers: crossOriginHeaders,
        body: { session_id: SESSION_ID, binding_id: created.binding_id, binding_revision: created.revision },
      }),
      rCross,
      ownerPeer,
    )
    assert.equal(rCross.state.statusCode, 403)

    const rOk = makeFakeRes()
    await unbindRoute.handler(
      makeFakeReq({
        method: 'POST',
        headers: sameOriginHeaders,
        body: { session_id: SESSION_ID, binding_id: created.binding_id, binding_revision: created.revision },
      }),
      rOk,
      ownerPeer,
    )
    assert.equal(rOk.state.statusCode, 200)
  }
})
