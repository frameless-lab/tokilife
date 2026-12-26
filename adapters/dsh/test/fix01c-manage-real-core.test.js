// FIX-01C phase 1 E2E: real built Go Core + real built local manage service +
// DSH plugin adapter mounted with a test webServer fixture. The plugin route is
// invoked with an owner peer shaped like DSH 0.3.0-rc.3 (peer.principal.kind),
// so this proves the Go/HTTP boundary and not the real DSH host process.
import assert from 'node:assert/strict'
import { spawn, spawnSync } from 'node:child_process'
import { createHash, createHmac, randomBytes } from 'node:crypto'
import { once } from 'node:events'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'

import { mountFeiyuPlugin } from '../index.js'
import { resolvePluginConfig } from '../src/plugin.js'
import { freePort, startCoreProcess, waitFor } from './slice5-helpers.js'

const exe = process.env.TOKILIFE_TEST_EXE || ''

function mountHostPlugin(t, { coreBaseUrl, workDir, hostToken, manageInstallFile, manageConfigPath }) {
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
  const credentialsFile = path.join(workDir, 'credentials.json')
  fs.writeFileSync(credentialsFile, JSON.stringify({ coreBaseUrl, v2HostToken: hostToken }))
  const rawConfig = {
    role: 'host',
    coreBaseUrl,
    studioUrl: 'http://127.0.0.1:1',
    tokilifePath: exe,
    autoStartCore: false,
    credentialsFile,
    settingsPath: path.join(workDir, 'settings.json'),
    shareStatePath: path.join(workDir, 'share-ledger.json'),
    sessionBindingsPath: path.join(workDir, 'session-bindings.json'),
    allowedAssetRoots: [workDir],
    manageInstallFile,
    manageConfigPath,
  }
  const plugin = mountFeiyuPlugin(ctx, rawConfig, { shareHooks: {}, corePollIntervalMs: 25 })
  t.after(() => { try { plugin.cleanup() } catch {} })
  return { plugin, routes, logs, rawConfig }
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

const OWNER_HEADERS = { host: 'dsh.local', origin: 'http://dsh.local', 'sec-fetch-site': 'same-origin' }
const OWNER = { principal: { kind: 'owner' } }
const REMOTE_OWNER = { principal: { kind: 'owner', login: 'remote-owner' }, remote: true }

function setCookies(res) {
  if (typeof res.headers.getSetCookie === 'function') return res.headers.getSetCookie()
  const raw = res.headers.get('set-cookie')
  return raw ? [raw] : []
}

function signTicketRequest(secret, body) {
  const ts = String(Math.floor(Date.now() / 1000))
  const nonce = randomBytes(16).toString('hex')
  const digest = createHash('sha256').update(body).digest('hex')
  const canonical = ['POST', '/internal/manage/entry-ticket', ts, nonce, digest].join('\n')
  const signature = createHmac('sha256', secret).update(canonical).digest('hex')
  return {
    'content-type': 'application/json',
    'x-tokilife-instance': 'dsh-fix01c-e2e',
    'x-tokilife-timestamp': ts,
    'x-tokilife-nonce': nonce,
    'x-tokilife-signature': signature,
  }
}

async function startManageProcess(t, { configPath, workDir, publicBaseUrl }) {
  const child = spawn(exe, ['manage', '--config', configPath, '--watch-stdin'], {
    cwd: os.tmpdir(), env: { ...process.env }, stdio: ['pipe', 'pipe', 'pipe'], windowsHide: true,
  })
  let stdout = ''
  let stderr = ''
  child.stdout.on('data', chunk => { stdout = (stdout + chunk.toString()).slice(-200000) })
  child.stderr.on('data', chunk => { stderr = (stderr + chunk.toString()).slice(-200000) })
  async function stop() {
    if (child.exitCode != null) return
    const exited = once(child, 'exit')
    try { child.stdin.end() } catch {}
    await Promise.race([exited, delay(2000)])
    if (child.exitCode == null) {
      try { child.kill('SIGKILL') } catch {}
      await Promise.race([exited, delay(1000)])
    }
  }
  t.after(stop)
  await waitFor(async () => {
    const res = await fetch(publicBaseUrl + '/manage/healthz')
    await res.arrayBuffer()
    return res.status === 200
  }, { timeoutMs: 10000, intervalMs: 60, label: 'manage healthz' })
  return { child, stop, getLogs: () => stdout + '\n' + stderr }
}

async function authorizeHost(coreBaseUrl, tokens) {
  const proofRes = await fetch(coreBaseUrl + '/v2/me/binding-proofs', {
    method: 'POST',
    headers: {
      Authorization: 'Bearer ' + tokens.host, 'Content-Type': 'application/json',
      'Idempotency-Key': 'fix01c-proof',
    },
    body: JSON.stringify({ intent: 'link', target_space_id: 'space-a' }),
  })
  const proofText = await proofRes.text()
  assert.equal(proofRes.status, 201, proofText)
  const proofData = JSON.parse(proofText).data
  const bindRes = await fetch(coreBaseUrl + '/v2/me/bindings/' + proofData.binding_id, {
    method: 'PUT',
    headers: {
      Authorization: 'Bearer ' + tokens.mgr, 'Content-Type': 'application/json',
      'Idempotency-Key': 'fix01c-bind', 'If-None-Match': '*',
    },
    body: JSON.stringify({ proof: proofData.proof, mode: 'link', grants: [] }),
  })
  const bindText = await bindRes.text()
  assert.equal(bindRes.status, 201, bindText)
}

test('FIX-01C phase 1 E2E: real Core + manage service owner entry, clean /manage, protected requests and isolation', {
  skip: exe ? false : 'set TOKILIFE_TEST_EXE to run against a built binaries',
  timeout: 60000,
}, async (t) => {
  const repoRoot = path.resolve(import.meta.dirname, '../../..')
  const testBase = path.join(repoRoot, 'tmp', 'fix01c-phase1')
  fs.mkdirSync(testBase, { recursive: true })
  const coreRoot = fs.mkdtempSync(path.join(testBase, 'core-'))
  fs.mkdirSync(path.join(coreRoot, 'assets'), { recursive: true })
  t.after(() => { try { fs.rmSync(coreRoot, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {} })
  const workDir = fs.mkdtempSync(path.join(testBase, 'work-'))
  t.after(() => { try { fs.rmSync(workDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {} })

  const envNames = {
    sign: 'TEST_FIX01C_SIGN_KEY', owner: 'TEST_FIX01C_OWNER_TOKEN',
    mgr: 'TEST_FIX01C_MGR_TOKEN', host: 'TEST_FIX01C_HOST_TOKEN', subj: 'TEST_FIX01C_SUBJ',
  }
  const tokens = {
    owner: 'tok-fix01c-owner-' + randomBytes(8).toString('hex'),
    mgr: 'tok-fix01c-mgr-' + randomBytes(8).toString('hex'),
    host: 'tok-fix01c-host-' + randomBytes(8).toString('hex'),
  }
  const coreEnv = {
    ...process.env,
    ARK_API_KEY: '',
    [envNames.sign]: '4d'.repeat(32),
    [envNames.owner]: tokens.owner,
    [envNames.mgr]: tokens.mgr,
    [envNames.host]: tokens.host,
    [envNames.subj]: 'fix01c-account',
  }
  const core = await startCoreProcess({
    exe, t, name: 'fix01c-manage-e2e', root: coreRoot,
    readyToken: tokens.mgr,
    config: {
      data_dir: './data',
      media_signing_key_env: envNames.sign,
      characters: { dafeyu: { assets_dir: './assets', timezone: 'Asia/Shanghai', cooldown_minutes: 0 } },
      owners: { 'owner-a': { token_env: envNames.owner, character_ids: ['dafeyu'] } },
      v2_managers: { 'mgr-a': { token_env: envNames.mgr, space_id: 'space-a' } },
      v2_hosts: { 'host-fix01c': { token_env: envNames.host, subject_env: envNames.subj } },
    },
    env: coreEnv,
  })
  await authorizeHost(core.baseUrl, tokens)

  const managePort = await freePort()
  const publicBaseUrl = `http://127.0.0.1:${managePort}`
  const managerCredFile = path.join(workDir, 'v2_manager.local.json')
  fs.writeFileSync(managerCredFile, JSON.stringify({
    manager_id: 'mgr-a', space_id: 'space-a', token_env: envNames.mgr, token: tokens.mgr,
  }))
  const manageConfigPath = path.join(workDir, 'manage_service.local.json')
  const pluginInstallFile = path.join(workDir, 'manage_install.local.json')

  const init = spawnSync(exe, [
    'manage-init', '--config', manageConfigPath, '--instance-id', 'dsh-fix01c-e2e',
    '--label', 'FIX-01C E2E', '--core', core.baseUrl, '--space', 'space-a',
    '--manager-credential', managerCredFile, '--plugin-install', pluginInstallFile,
    '--listen', `127.0.0.1:${managePort}`, '--public-base-url', publicBaseUrl,
  ], { cwd: workDir, encoding: 'utf8', windowsHide: true })
  assert.equal(init.status, 0, init.stderr || init.stdout)
  const pluginInstallText = fs.readFileSync(pluginInstallFile, 'utf8')
  const pluginInstall = JSON.parse(pluginInstallText)
  const instanceSecret = pluginInstall.instance_secret
  assert.equal(pluginInstallText.includes(tokens.mgr), false, 'plugin install file must not contain manager credential')
  assert.equal(pluginInstall.core_base_url, core.baseUrl)
  assert.equal(pluginInstall.space_id, 'space-a')
  assert.equal(pluginInstall.service_url, publicBaseUrl)
  assert.equal(pluginInstall.instance_id, 'dsh-fix01c-e2e')
  const installsFile = path.join(workDir, 'manage_installations.json')
  assert.equal(fs.existsSync(installsFile), true)

  const manage = await startManageProcess(t, { configPath: manageConfigPath, workDir, publicBaseUrl })
  const fx = mountHostPlugin(t, {
    coreBaseUrl: core.baseUrl, workDir, hostToken: tokens.host,
    manageInstallFile: pluginInstallFile, manageConfigPath,
  })
  const resolved = resolvePluginConfig(fx.rawConfig)
  assert.equal(resolved.manage.serviceUrl, publicBaseUrl)
  assert.equal(resolved.manage.instanceId, 'dsh-fix01c-e2e')
  assert.equal(resolved.manage.spaceId, 'space-a')
  assert.equal(resolved.manage.coreBaseUrl, core.baseUrl)
  assert.equal(JSON.stringify(resolved.manage).includes(tokens.mgr), false, 'plugin config must not hold manager token')
  assert.equal(JSON.stringify(resolved.manage).includes(tokens.host), false, 'plugin manage binding must not reuse host token')

  const entryRoute = fx.routes.get('/api/tokilife/manage/entry')
  assert.ok(entryRoute)
  assert.equal(entryRoute.auth, 'required')

  // C01: authorized owner enters via DSH instance identity.
  const first = await callRoute(entryRoute, { headers: OWNER_HEADERS, peer: OWNER })
  assert.equal(first.status, 200, first.text)
  assert.ok(first.data.url.startsWith(publicBaseUrl + '/manage?ticket='), first.data.url)
  assert.ok(first.data.expires_at)
  const ticket1 = new URL(first.data.url).searchParams.get('ticket')
  assert.ok(ticket1 && ticket1.length > 20)
  assert.equal(first.text.includes(instanceSecret), false)
  assert.equal(first.text.includes(tokens.mgr), false)
  assert.equal(first.text.includes(tokens.host), false)

  // C01 remote owner uses the same policy and can enter with its ticket.
  const remote = await callRoute(entryRoute, { headers: OWNER_HEADERS, peer: REMOTE_OWNER })
  assert.equal(remote.status, 200, remote.text)
  const ticket2 = new URL(remote.data.url).searchParams.get('ticket')
  const remoteRedeem = await fetch(remote.data.url, { redirect: 'manual' })
  assert.equal(remoteRedeem.status, 303)
  assert.equal(remoteRedeem.headers.get('location'), '/manage')
  assert.equal(setCookies(remoteRedeem).length, 1)
  await remoteRedeem.arrayBuffer()

  // C02: concurrent redemption of the same real ticket only succeeds once.
  const [redeem1, redeem2] = await Promise.all([
    fetch(first.data.url, { redirect: 'manual' }),
    fetch(first.data.url, { redirect: 'manual' }),
  ])
  for (const res of [redeem1, redeem2]) {
    assert.equal(res.status, 303)
    assert.equal(res.headers.get('location'), '/manage')
    await res.arrayBuffer()
  }
  const cookies1 = setCookies(redeem1)
  const cookies2 = setCookies(redeem2)
  assert.equal(cookies1.length + cookies2.length, 1, 'only one concurrent ticket redemption may issue a session')
  const setCookie = (cookies1[0] || cookies2[0])
  assert.match(setCookie, /^tokilife_manage=/)
  assert.match(setCookie, /Path=\/manage/i)
  assert.match(setCookie, /HttpOnly/i)
  assert.match(setCookie, /SameSite=Strict/i)
  assert.match(setCookie, /Max-Age=28800/i)
  const cookiePair = setCookie.split(';')[0]
  const sessionValue = cookiePair.split('=')[1]

  // C02 replay of a redeemed ticket fails without issuing a cookie and still redirects cleanly.
  const replay = await fetch(first.data.url, { redirect: 'manual' })
  assert.equal(replay.status, 303)
  assert.equal(replay.headers.get('location'), '/manage')
  assert.equal(setCookies(replay).length, 0)
  await replay.arrayBuffer()

  // C02 clean /manage page with no ticket in address or body.
  const pageRes = await fetch(publicBaseUrl + '/manage', { headers: { cookie: cookiePair } })
  const pageHtml = await pageRes.text()
  assert.equal(pageRes.status, 200, pageHtml)
  assert.equal(pageRes.headers.get('cache-control'), 'no-store')
  assert.match(pageRes.headers.get('content-security-policy') || '', /script-src 'nonce-/)
  assert.ok(pageHtml.includes('朝夕见相册中心'))
  assert.ok(pageHtml.includes('space-a'))
  assert.equal(pageHtml.includes('ticket='), false)
  assert.equal(pageHtml.includes(ticket1), false)
  assert.equal(pageHtml.includes(ticket2), false)
  assert.equal(pageHtml.includes(instanceSecret), false)
  assert.equal(pageHtml.includes(tokens.mgr), false)
  assert.equal(pageHtml.includes(tokens.host), false)
  assert.equal(pageHtml.includes(sessionValue), false)
  const csrfMatch = pageHtml.match(/<meta name="tokilife-manage-csrf" content="([^"]+)">/)
  assert.ok(csrfMatch, 'management page must expose per-session CSRF token')
  const csrf = csrfMatch[1]

  const unauthPage = await fetch(publicBaseUrl + '/manage', { redirect: 'manual' })
  const unauthHtml = await unauthPage.text()
  assert.equal(unauthPage.status, 401)
  assert.ok(unauthHtml.includes('请从 DSH 设置打开相册中心'))

  // C02/C03 protected read: management session reaches R01 /v2/me via manage server's own manager credential.
  const meRes = await fetch(publicBaseUrl + '/manage/api/me', { headers: { cookie: cookiePair } })
  const meText = await meRes.text()
  assert.equal(meRes.status, 200, meText)
  const me = JSON.parse(meText)
  assert.equal(me.ok, true)
  assert.equal(me.space_id, 'space-a')
  assert.equal(me.manager_id, 'mgr-a')
  assert.equal(me.identity.type, 'admin')
  assert.equal(Array.isArray(me.characters), true)
  assert.equal(typeof me.bindings.count, 'number')
  assert.equal(meText.includes(tokens.mgr), false)
  assert.equal(meText.includes(tokens.host), false)
  assert.equal(meText.includes(instanceSecret), false)

  // C02 protected write probe with cookie + same-origin + CSRF.
  const probeHeaders = {
    cookie: cookiePair, 'content-type': 'application/json',
    origin: publicBaseUrl, 'sec-fetch-site': 'same-origin', 'x-tokilife-csrf': csrf,
  }
  const probeRes = await fetch(publicBaseUrl + '/manage/api/session/probe', {
    method: 'POST', headers: probeHeaders, body: '{}',
  })
  const probeText = await probeRes.text()
  assert.equal(probeRes.status, 200, probeText)
  const probe = JSON.parse(probeText)
  assert.equal(probe.ok, true)
  assert.equal(probe.space_id, 'space-a')
  assert.ok(probe.write_seq >= 1)

  // C02 write protections: cross-origin, cross-site, missing/wrong CSRF, missing session.
  const noOrigin = await fetch(publicBaseUrl + '/manage/api/session/probe', {
    method: 'POST', headers: { cookie: cookiePair, 'content-type': 'application/json', 'x-tokilife-csrf': csrf }, body: '{}',
  })
  assert.equal(noOrigin.status, 403)
  assert.equal(JSON.parse(await noOrigin.text()).error.code, 'manage_origin_rejected')

  const wrongOrigin = await fetch(publicBaseUrl + '/manage/api/session/probe', {
    method: 'POST', headers: { ...probeHeaders, origin: 'http://evil.example' }, body: '{}',
  })
  assert.equal(wrongOrigin.status, 403)
  assert.equal(JSON.parse(await wrongOrigin.text()).error.code, 'manage_origin_rejected')

  const crossSite = await fetch(publicBaseUrl + '/manage/api/session/probe', {
    method: 'POST', headers: { ...probeHeaders, 'sec-fetch-site': 'cross-site' }, body: '{}',
  })
  assert.equal(crossSite.status, 403)
  assert.equal(JSON.parse(await crossSite.text()).error.code, 'manage_origin_rejected')

  const wrongCsrf = await fetch(publicBaseUrl + '/manage/api/session/probe', {
    method: 'POST', headers: { ...probeHeaders, 'x-tokilife-csrf': 'wrong' }, body: '{}',
  })
  assert.equal(wrongCsrf.status, 403)
  assert.equal(JSON.parse(await wrongCsrf.text()).error.code, 'manage_csrf_rejected')

  const noCookieRead = await fetch(publicBaseUrl + '/manage/api/me', {
    headers: { authorization: 'Bearer ' + tokens.host },
  })
  assert.equal(noCookieRead.status, 401)
  assert.equal(JSON.parse(await noCookieRead.text()).error.code, 'manage_session_required')

  const noCookieWrite = await fetch(publicBaseUrl + '/manage/api/session/probe', {
    method: 'POST',
    headers: {
      authorization: 'Bearer ' + tokens.mgr, 'content-type': 'application/json',
      origin: publicBaseUrl, 'x-tokilife-csrf': csrf,
    },
    body: '{}',
  })
  assert.equal(noCookieWrite.status, 401)
  assert.equal(JSON.parse(await noCookieWrite.text()).error.code, 'manage_session_required')

  // C03 credential isolation: host credential still works against Core R01, but
  // neither host credential nor manage cookie crosses identities.
  const hostMeRes = await fetch(core.baseUrl + '/v2/me', {
    headers: { authorization: 'Bearer ' + tokens.host },
  })
  const hostMeText = await hostMeRes.text()
  assert.equal(hostMeRes.status, 200, hostMeText)
  assert.equal(JSON.parse(hostMeText).data.identity.type, 'host')
  const cookieOnlyCore = await fetch(core.baseUrl + '/v2/me', { headers: { cookie: cookiePair } })
  assert.equal(cookieOnlyCore.status, 401)
  await cookieOnlyCore.arrayBuffer()

  const hostBearerEntry = await callRoute(entryRoute, {
    headers: { ...OWNER_HEADERS, authorization: 'Bearer ' + tokens.host },
  })
  assert.equal(hostBearerEntry.status, 401)

  // Ordinary chat-side plugin with no host credential does not gain access from a manage cookie.
  const chatWorkDir = fs.mkdtempSync(path.join(testBase, 'chat-'))
  t.after(() => { try { fs.rmSync(chatWorkDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {} })
  const chatFx = mountHostPlugin(t, {
    coreBaseUrl: core.baseUrl, workDir: chatWorkDir, hostToken: '',
    manageInstallFile: pluginInstallFile, manageConfigPath,
  })
  const albumsRoute = chatFx.routes.get('/api/tokilife/albums')
  assert.ok(albumsRoute)
  const albumsCall = await callRoute(albumsRoute, {
    method: 'GET', headers: { cookie: cookiePair, host: 'dsh.local' }, peer: OWNER,
  })
  assert.equal(albumsCall.status, 503)
  assert.equal(albumsCall.data.code, 'no_credential')
  assert.equal(albumsCall.text.includes(tokens.host), false)

  // C01 wrong Core/space and forged/unauthorized installation at the real service boundary.
  const wrongSpace = await fetch(publicBaseUrl + '/internal/manage/entry-ticket', {
    method: 'POST',
    headers: signTicketRequest(instanceSecret, JSON.stringify({ core_base_url: core.baseUrl, space_id: 'other-space' })),
    body: JSON.stringify({ core_base_url: core.baseUrl, space_id: 'other-space' }),
  })
  assert.equal(wrongSpace.status, 403)
  assert.equal(JSON.parse(await wrongSpace.text()).error.code, 'manage_forbidden')

  const wrongCoreBody = JSON.stringify({ core_base_url: 'http://127.0.0.1:19999', space_id: 'space-a' })
  const wrongCore = await fetch(publicBaseUrl + '/internal/manage/entry-ticket', {
    method: 'POST', headers: signTicketRequest(instanceSecret, wrongCoreBody), body: wrongCoreBody,
  })
  assert.equal(wrongCore.status, 403)
  assert.equal(JSON.parse(await wrongCore.text()).error.code, 'manage_forbidden')

  const unknownInstanceBody = JSON.stringify({ core_base_url: core.baseUrl, space_id: 'space-a' })
  const unknownHeaders = { ...signTicketRequest(randomBytes(32).toString('hex'), unknownInstanceBody), 'x-tokilife-instance': 'unknown-instance' }
  const unknownInstance = await fetch(publicBaseUrl + '/internal/manage/entry-ticket', {
    method: 'POST', headers: unknownHeaders, body: unknownInstanceBody,
  })
  assert.equal(unknownInstance.status, 403)
  assert.equal(JSON.parse(await unknownInstance.text()).error.code, 'manage_forbidden')

  const badSignatureHeaders = { ...signTicketRequest(instanceSecret, unknownInstanceBody), 'x-tokilife-signature': '0'.repeat(64) }
  const badSignature = await fetch(publicBaseUrl + '/internal/manage/entry-ticket', {
    method: 'POST', headers: badSignatureHeaders, body: unknownInstanceBody,
  })
  assert.equal(badSignature.status, 401)
  assert.equal(JSON.parse(await badSignature.text()).error.code, 'manage_instance_unauthorized')

  // C01 revocation immediately blocks new tickets and invalidates the existing session.
  const installData = JSON.parse(fs.readFileSync(installsFile, 'utf8'))
  installData.installations[0].revoked = true
  fs.writeFileSync(installsFile, JSON.stringify(installData, null, 2) + '\n')
  const revokedEntry = await callRoute(entryRoute, { headers: OWNER_HEADERS, peer: OWNER })
  assert.equal(revokedEntry.status, 403)
  assert.equal(revokedEntry.data.code, 'manage_not_authorized')
  const revokedMe = await fetch(publicBaseUrl + '/manage/api/me', { headers: { cookie: cookiePair } })
  assert.equal(revokedMe.status, 401)
  assert.equal(JSON.parse(await revokedMe.text()).error.code, 'manage_session_required')

  installData.installations[0].revoked = false
  fs.writeFileSync(installsFile, JSON.stringify(installData, null, 2) + '\n')

  // C02 restart: old cookie is gone; the original DSH button starts the service again and re-entry works.
  const logsBeforeRestart = manage.getLogs()
  assert.equal(logsBeforeRestart.includes(tokens.mgr), false)
  assert.equal(logsBeforeRestart.includes(tokens.host), false)
  assert.equal(logsBeforeRestart.includes(tokens.owner), false)
  assert.equal(logsBeforeRestart.includes(instanceSecret), false)
  assert.equal(logsBeforeRestart.includes(ticket1), false)
  assert.equal(logsBeforeRestart.includes(ticket2), false)
  assert.equal(logsBeforeRestart.includes(sessionValue), false)
  assert.equal(logsBeforeRestart.includes('ticket='), false)
  assert.ok(logsBeforeRestart.includes('path=/manage'), 'manage logs should record path without query')
  assert.ok(logsBeforeRestart.includes('path=/manage/api/session/probe'))

  await manage.stop()
  await waitFor(async () => {
    try {
      const res = await fetch(publicBaseUrl + '/manage/healthz')
      await res.arrayBuffer()
      return false
    } catch { return true }
  }, { timeoutMs: 5000, intervalMs: 60, label: 'old manage process exit' })

  // Fresh service cannot accept the previous process's session cookie.
  const fresh = await callRoute(entryRoute, { headers: OWNER_HEADERS, peer: OWNER })
  assert.equal(fresh.status, 200, fresh.text)
  assert.ok(fresh.data.url.startsWith(publicBaseUrl + '/manage?ticket='))
  const oldCookieAfterRestart = await fetch(publicBaseUrl + '/manage/api/me', { headers: { cookie: cookiePair } })
  assert.equal(oldCookieAfterRestart.status, 401)
  await oldCookieAfterRestart.arrayBuffer()

  const reentry = await fetch(fresh.data.url, { redirect: 'manual' })
  assert.equal(reentry.status, 303)
  assert.equal(reentry.headers.get('location'), '/manage')
  const newCookies = setCookies(reentry)
  assert.equal(newCookies.length, 1)
  const newCookiePair = newCookies[0].split(';')[0]
  await reentry.arrayBuffer()
  const newMe = await fetch(publicBaseUrl + '/manage/api/me', { headers: { cookie: newCookiePair } })
  assert.equal(newMe.status, 200)
  const newMeData = await newMe.json()
  assert.equal(newMeData.identity.type, 'admin')
  assert.equal(newMeData.space_id, 'space-a')

  // Stop plugin-managed process deterministically before temp file cleanup.
  fx.plugin.cleanup()
  await waitFor(async () => {
    try {
      const res = await fetch(publicBaseUrl + '/manage/healthz')
      await res.arrayBuffer()
      return false
    } catch { return true }
  }, { timeoutMs: 6000, intervalMs: 80, label: 'plugin-managed service exit' }).catch(() => {})
})