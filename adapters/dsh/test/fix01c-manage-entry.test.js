// FIX-01C phase 1: DSH plugin manage entry route.
// The DSH instance authenticates to the local management service with the
// installation-bound HMAC identity. These tests use a stub management HTTP
// server, so they prove plugin route behavior (owner policy, same-origin,
// installation binding, signing, startup assembly) but not real DSH peers.
import assert from 'node:assert/strict'
import { EventEmitter, once } from 'node:events'
import { createHash, createHmac } from 'node:crypto'
import fs from 'node:fs'
import http from 'node:http'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'

import { mountFeiyuPlugin } from '../index.js'
import { resolvePluginConfig } from '../src/plugin.js'

const INSTANCE_ID = 'dsh-instance-test-1'
const INSTANCE_SECRET = 'i'.repeat(48)
const SPACE_ID = 'space-a'
const CORE = 'http://127.0.0.1:17866'
const STUDIO = 'http://127.0.0.1:17865'
const HOST_TOKEN = 'host-token-secret-value'

function sendJson(res, status, data) {
  res.writeHead(status, { 'content-type': 'application/json' })
  res.end(JSON.stringify(data))
}

async function startStubManage(t, { secret = INSTANCE_SECRET, instanceId = INSTANCE_ID } = {}) {
  const state = { mode: 'ok', requests: [], tickets: 0, lastTicket: '' }
  const server = http.createServer(async (req, res) => {
    const chunks = []
    for await (const chunk of req) chunks.push(chunk)
    const body = Buffer.concat(chunks).toString('utf8')
    const url = new URL(req.url, 'http://127.0.0.1')
    if (req.method === 'GET' && url.pathname === '/manage/healthz') {
      sendJson(res, 200, { ok: true })
      return
    }
    if (req.method !== 'POST' || url.pathname !== '/internal/manage/entry-ticket') {
      sendJson(res, 404, { error: { code: 'not_found' } })
      return
    }
    const headers = {
      instance: String(req.headers['x-tokilife-instance'] || ''),
      timestamp: String(req.headers['x-tokilife-timestamp'] || ''),
      nonce: String(req.headers['x-tokilife-nonce'] || ''),
      signature: String(req.headers['x-tokilife-signature'] || ''),
      authorization: String(req.headers.authorization || ''),
      cookie: String(req.headers.cookie || ''),
      contentType: String(req.headers['content-type'] || ''),
    }
    const digest = createHash('sha256').update(body).digest('hex')
    const canonical = ['POST', url.pathname, headers.timestamp, headers.nonce, digest].join('\n')
    const expected = createHmac('sha256', secret).update(canonical).digest('hex')
    const valid = headers.instance === instanceId && headers.signature === expected && headers.timestamp !== ''
    state.requests.push({ headers, body, valid })
    if (!valid) {
      sendJson(res, 401, { error: { code: 'manage_instance_unauthorized' } })
      return
    }
    if (state.mode === 'forbidden') {
      sendJson(res, 403, { error: { code: 'manage_forbidden' } })
      return
    }
    if (state.mode === 'fail') {
      sendJson(res, 500, { error: { code: 'internal_error' } })
      return
    }
    const port = server.address().port
    if (state.mode === 'bad_url') {
      sendJson(res, 201, {
        ticket: 't', entry_url: 'http://127.0.0.1:9/manage?ticket=t', expires_at: '2026-12-18T12:00:00Z',
      })
      return
    }
    state.tickets += 1
    const ticket = `ticket-${state.tickets}-${'t'.repeat(24)}`
    state.lastTicket = ticket
    sendJson(res, 201, {
      ticket,
      entry_url: `http://127.0.0.1:${port}/manage?ticket=${ticket}`,
      expires_at: '2026-12-18T12:00:00Z',
    })
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  t.after(() => new Promise(resolve => server.close(resolve)))
  return { state, url: `http://127.0.0.1:${server.address().port}`, port: server.address().port }
}

function mountPlugin(t, {
  manageUrl, coreBaseUrl = CORE, manageInstall, manageConfigPath = '',
  deps = {}, extra = {}, writeInstall = true,
} = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-fix01c-entry-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  let installFile = ''
  if (writeInstall) {
    installFile = path.join(dir, 'manage_install.local.json')
    fs.writeFileSync(installFile, JSON.stringify(manageInstall || {
      instance_id: INSTANCE_ID,
      instance_secret: INSTANCE_SECRET,
      core_base_url: CORE,
      space_id: SPACE_ID,
      service_url: manageUrl,
    }))
  }
  const routes = new Map()
  const logs = []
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
    on() { return () => {} },
    effect(fn) {
      const dispose = fn()
      if (typeof dispose === 'function') disposers.push(dispose)
    },
    get(name) { return name === 'webServer' ? webServer : undefined },
    webServer,
  }
  const config = {
    role: 'host',
    coreBaseUrl,
    studioUrl: STUDIO,
    v2HostToken: HOST_TOKEN,
    autoStartCore: false,
    settingsPath: path.join(dir, 'settings.json'),
    shareStatePath: path.join(dir, 'share.json'),
    sessionBindingsPath: path.join(dir, 'bindings.json'),
    allowedAssetRoots: [dir],
    ...(installFile ? { manageInstallFile: installFile } : {}),
    ...(manageConfigPath ? { manageConfigPath } : {}),
    ...extra,
  }
  const plugin = mountFeiyuPlugin(ctx, config, { shareHooks: {}, ...deps })
  t.after(() => { try { plugin.cleanup() } catch {} })
  return { plugin, routes, logs, dir, config, installFile }
}

async function callRoute(route, { method = 'POST', headers = {}, peer, body = '' } = {}) {
  const req = {
    method,
    url: '/api/tokilife/manage/entry',
    headers,
    async *[Symbol.asyncIterator]() {
      if (body) yield Buffer.from(body)
    },
  }
  let status = 200
  let text = ''
  const res = {
    writeHead(code) { status = code },
    setHeader() {},
    end(chunk) {
      if (chunk !== undefined && chunk !== null) text += Buffer.isBuffer(chunk) ? chunk.toString('utf8') : String(chunk)
    },
  }
  await route.handler(req, res, peer)
  let data = null
  try { data = JSON.parse(text) } catch {}
  return { status, data, text }
}

const OWNER = { principal: { kind: 'owner' } }
const REMOTE_OWNER = { principal: { kind: 'owner', login: 'remote-owner' }, remote: true }
const SAME_ORIGIN_HEADERS = {
  host: 'dsh.local', origin: 'http://dsh.local', 'sec-fetch-site': 'same-origin',
}

test('C01 plugin entry route: owner accepted, signed ticket requested, host token not used', async (t) => {
  const stub = await startStubManage(t)
  const fx = mountPlugin(t, { manageUrl: stub.url })
  const route = fx.routes.get('/api/tokilife/manage/entry')
  assert.ok(route, 'manage entry route must be registered')
  assert.equal(route.auth, 'required')

  const first = await callRoute(route, { headers: SAME_ORIGIN_HEADERS, peer: OWNER })
  assert.equal(first.status, 200, first.text)
  assert.equal(first.data.ok, true)
  assert.match(first.data.url, new RegExp('^' + stub.url.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '/manage\\?ticket='))
  assert.equal(first.data.expires_at, '2026-12-18T12:00:00Z')
  assert.equal(stub.state.requests.length, 1)
  const sent = stub.state.requests[0]
  assert.equal(sent.valid, true, 'plugin must sign the exact canonical request')
  assert.deepEqual(JSON.parse(sent.body), { core_base_url: CORE, space_id: SPACE_ID })
  assert.equal(sent.headers.contentType, 'application/json')
  assert.equal(sent.headers.authorization, '')
  assert.equal(sent.headers.cookie, '')
  assert.equal(JSON.stringify(sent).includes(HOST_TOKEN), false, 'host token must never be sent to manage service')

  // Remote owner login yields the same verified owner principal and policy.
  const remote = await callRoute(route, { headers: SAME_ORIGIN_HEADERS, peer: REMOTE_OWNER })
  assert.equal(remote.status, 200, remote.text)
  assert.equal(stub.state.requests.length, 2)
  assert.notEqual(stub.state.requests[0].headers.nonce, stub.state.requests[1].headers.nonce)
  assert.equal(stub.state.requests[1].valid, true)

  // Response contains only the one-time entry URL, never the instance secret or host token.
  assert.equal(first.text.includes(INSTANCE_SECRET), false)
  assert.equal(first.text.includes(HOST_TOKEN), false)
  const logs = fx.logs.join('\n')
  assert.equal(logs.includes(INSTANCE_SECRET), false)
  assert.equal(logs.includes(HOST_TOKEN), false)
  assert.equal(logs.includes(stub.state.lastTicket), false)
  assert.equal(logs.includes('ticket='), false)
})

test('C01 plugin entry route: unauthenticated, non-owner, cross-origin and wrong method rejected', async (t) => {
  const stub = await startStubManage(t)
  const fx = mountPlugin(t, { manageUrl: stub.url })
  const route = fx.routes.get('/api/tokilife/manage/entry')

  const noPeer = await callRoute(route, { headers: SAME_ORIGIN_HEADERS })
  assert.equal(noPeer.status, 401)
  assert.equal(noPeer.data.code, 'owner_required')

  // A host credential or ordinary chat context is not an owner peer.
  const hostPeer = await callRoute(route, {
    headers: { ...SAME_ORIGIN_HEADERS, authorization: 'Bearer ' + HOST_TOKEN },
    peer: { principal: { kind: 'host' } },
  })
  assert.equal(hostPeer.status, 403)
  assert.equal(hostPeer.data.code, 'owner_required')

  const getMethod = await callRoute(route, { method: 'GET', headers: SAME_ORIGIN_HEADERS, peer: OWNER })
  assert.equal(getMethod.status, 405)

  const crossSite = await callRoute(route, {
    headers: { host: 'dsh.local', origin: 'http://dsh.local', 'sec-fetch-site': 'cross-site' }, peer: OWNER,
  })
  assert.equal(crossSite.status, 403)
  assert.equal(crossSite.data.code, 'cross_origin_rejected')

  const foreignOrigin = await callRoute(route, {
    headers: { host: 'dsh.local', origin: 'http://evil.example', 'sec-fetch-site': 'same-origin' }, peer: OWNER,
  })
  assert.equal(foreignOrigin.status, 403)
  assert.equal(foreignOrigin.data.code, 'cross_origin_rejected')
  assert.equal(stub.state.requests.length, 0, 'rejected callers must not reach ticket issuance')

  // Host credential or ordinary chat context cannot mint a manage session.
  const manageRes = await fetch(stub.url + '/internal/manage/entry-ticket', {
    method: 'POST',
    headers: { authorization: 'Bearer ' + HOST_TOKEN, 'content-type': 'application/json' },
    body: JSON.stringify({ core_base_url: CORE, space_id: SPACE_ID }),
  })
  assert.equal(manageRes.status, 401)
  const resolved = resolvePluginConfig(fx.config).manage
  assert.equal(resolved.instanceSecret, INSTANCE_SECRET)
  assert.equal(JSON.stringify(resolved).includes(HOST_TOKEN), false)
  assert.equal('managerToken' in resolved, false)
  assert.equal('token' in resolved, false)
})

test('C01 plugin entry route: not configured and wrong Core rejected before contacting service', async (t) => {
  const stub = await startStubManage(t)
  const unconfigured = mountPlugin(t, { manageUrl: stub.url, writeInstall: false })
  const routeUnconfigured = unconfigured.routes.get('/api/tokilife/manage/entry')
  const unconfiguredRes = await callRoute(routeUnconfigured, { headers: SAME_ORIGIN_HEADERS, peer: OWNER })
  assert.equal(unconfiguredRes.status, 503)
  assert.equal(unconfiguredRes.data.code, 'manage_not_configured')

  const mismatch = mountPlugin(t, {
    manageUrl: stub.url, coreBaseUrl: 'http://127.0.0.1:19999',
  })
  const mismatchRes = await callRoute(mismatch.routes.get('/api/tokilife/manage/entry'), {
    headers: SAME_ORIGIN_HEADERS, peer: OWNER,
  })
  assert.equal(mismatchRes.status, 403)
  assert.equal(mismatchRes.data.code, 'manage_installation_mismatch')
  assert.equal(stub.state.requests.length, 0, 'wrong Core binding must not request a ticket')

  // Explicit config override matches too, and installation-file-only fields still bind.
  const resolved = resolvePluginConfig({
    role: 'host', coreBaseUrl: CORE, manageInstallFile: mismatch.installFile,
    manageServiceUrl: stub.url, manageSpaceId: SPACE_ID, manageInstanceId: INSTANCE_ID,
    manageInstanceSecret: INSTANCE_SECRET,
  })
  assert.equal(resolved.manage.serviceUrl, stub.url)
  assert.equal(resolved.manage.coreBaseUrl, CORE)
  assert.equal(resolved.manage.spaceId, SPACE_ID)
})

test('C01 plugin entry route: revoked authorization and service failures map to safe errors', async (t) => {
  const stub = await startStubManage(t)
  const fx = mountPlugin(t, { manageUrl: stub.url })
  const route = fx.routes.get('/api/tokilife/manage/entry')

  stub.state.mode = 'forbidden'
  const revoked = await callRoute(route, { headers: SAME_ORIGIN_HEADERS, peer: OWNER })
  assert.equal(revoked.status, 403)
  assert.equal(revoked.data.code, 'manage_not_authorized')

  stub.state.mode = 'fail'
  const failed = await callRoute(route, { headers: SAME_ORIGIN_HEADERS, peer: OWNER })
  assert.equal(failed.status, 503)
  assert.equal(failed.data.code, 'manage_unavailable')

  stub.state.mode = 'bad_url'
  const badUrl = await callRoute(route, { headers: SAME_ORIGIN_HEADERS, peer: OWNER })
  assert.equal(badUrl.status, 502)
  assert.equal(badUrl.data.code, 'manage_unavailable')

  const logs = fx.logs.join('\n')
  assert.equal(logs.includes(INSTANCE_SECRET), false)
  assert.equal(logs.includes('ticket='), false)
  for (const response of [revoked, failed, badUrl]) {
    assert.equal(response.text.includes(INSTANCE_SECRET), false)
    assert.equal(response.text.includes('ticket-'), false)
  }
})

test('C01 plugin entry route: missing local manage service is started without injecting manager credentials', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-fix01c-startup-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  const baseline = await startStubManage(t)
  const manageConfigPath = path.join(dir, 'manage_service.local.json')
  fs.writeFileSync(manageConfigPath, JSON.stringify({
    listen: `127.0.0.1:${baseline.port}`,
    public_base_url: baseline.url,
    core_base_url: CORE,
    space_id: SPACE_ID,
    manager_credential_file: path.join(dir, 'v2_manager.local.json'),
    installations_file: path.join(dir, 'manage_installations.json'),
  }))
  const credentialsFile = path.join(dir, 'credentials.json')
  fs.writeFileSync(credentialsFile, JSON.stringify({ bearerToken: 'owner-bearer-value' }))
  fs.writeFileSync(path.join(dir, 'v2_manager.local.json'), JSON.stringify({
    manager_id: 'mgr-a', space_id: SPACE_ID, token_env: 'TEST_FIX01C_MANAGER_TOKEN_ENV', token: 'manager-token-value',
  }))
  const launches = []
  let spawned = false
  let child = null
  const deps = {
    corePollIntervalMs: 5,
    spawnImpl(exe, args, opts) {
      launches.push({ exe, args, env: { ...opts.env } })
      spawned = true
      child = new EventEmitter()
      child.exitCode = null
      child.signalCode = null
      child.stdin = { on() {}, end() { child.exitCode = 0; queueMicrotask(() => child.emit('exit', 0)) } }
      child.stderr = new EventEmitter()
      child.kill = () => { child.exitCode = 0; queueMicrotask(() => child.emit('exit', 0)) }
      return child
    },
  }
  const fx = mountPlugin(t, {
    manageUrl: baseline.url,
    manageConfigPath,
    extra: { tokilifePath: process.execPath, credentialsFile },
    deps: {
      ...deps,
      fetchImpl: async (input, init) => {
        const url = new URL(String(input))
        if (url.origin === baseline.url && url.pathname === '/manage/healthz' && !spawned) {
          return new Response('', { status: 503 })
        }
        return await fetch(input, init)
      },
    },
  })
  const route = fx.routes.get('/api/tokilife/manage/entry')
  const result = await callRoute(route, { headers: SAME_ORIGIN_HEADERS, peer: OWNER })
  assert.equal(result.status, 200, result.text)
  assert.equal(launches.length, 1)
  const launch = launches[0]
  assert.equal(launch.exe, process.execPath)
  assert.deepEqual(launch.args, ['manage', '--watch-stdin', '--config', manageConfigPath])
  assert.equal('FEIYU_CORE_LOCAL_TOKEN' in launch.env, false, 'manage child must not receive core owner bearer')
  assert.equal('FEIYU_CORE_MEDIA_SIGNING_KEY' in launch.env, false)
  assert.equal('TEST_FIX01C_MANAGER_TOKEN_ENV' in launch.env, false, 'manage child loads its own credential file; do not inject manager token env')
  assert.equal(Object.values(launch.env).includes('manager-token-value'), false)
  assert.equal(Object.values(launch.env).includes('owner-bearer-value'), false)
  assert.equal(fx.logs.join('\n').includes('manager-token-value'), false)
})