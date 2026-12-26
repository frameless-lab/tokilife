// FIX-01C phase 1 rework C03: real default startup path. The DSH plugin mounts
// with a Core config whose v2_managers entry has no token in the process
// environment; Core is started through the plugin's default launcher (host
// credentials only) and must load its own management credential from the
// sibling local file. The manage service is started by the plugin entry route
// and loads its own credential file.
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'

import { mountFeiyuPlugin } from '../index.js'
import { resolvePluginConfig } from '../src/plugin.js'
import { freePort, waitFor } from './slice5-helpers.js'

const exe = process.env.TOKILIFE_TEST_EXE || ''

const OWNER_HEADERS = { host: 'dsh.local', origin: 'http://dsh.local', 'sec-fetch-site': 'same-origin' }
const OWNER = { principal: { kind: 'owner' } }

function setCookies(res) {
  if (typeof res.headers.getSetCookie === 'function') return res.headers.getSetCookie()
  const raw = res.headers.get('set-cookie')
  return raw ? [raw] : []
}

async function callRoute(route, { method = 'POST', headers = {}, peer, body = '' } = {}) {
  const req = {
    method,
    url: route.path || '/api/tokilife/manage/entry',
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

function mountRealHostPlugin(t, rawConfig, logs = []) {
  const routes = new Map()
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
  const plugin = mountFeiyuPlugin(ctx, rawConfig, { shareHooks: {}, corePollIntervalMs: 25 })
  t.after(() => { try { plugin.cleanup() } catch {} })
  return { plugin, routes, logs }
}

async function waitHttp(url, predicate, label) {
  await waitFor(async () => {
    try {
      const res = await fetch(url)
      const ok = predicate(res)
      await res.arrayBuffer()
      return ok
    } catch { return false }
  }, { timeoutMs: 12000, intervalMs: 80, label })
}

test('FIX-01C phase 1 rework C03: default startup Core reads own manager credential, plugin never injects it, manage service restarts from original entry', {
  skip: exe ? false : 'set TOKILIFE_TEST_EXE to run against a built binary',
  timeout: 90000,
}, async (t) => {
  const repoRoot = path.resolve(import.meta.dirname, '../../..')
  const testBase = path.join(repoRoot, 'tmp', 'fix01c-stage1-rework2')
  fs.mkdirSync(testBase, { recursive: true })
  const root = fs.mkdtempSync(path.join(testBase, 'default-startup-'))
  t.after(() => { try { fs.rmSync(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {} })
  const coreDir = path.join(root, 'core')
  const workDir = path.join(root, 'work')
  fs.mkdirSync(path.join(coreDir, 'assets'), { recursive: true })
  fs.mkdirSync(path.join(coreDir, 'state', 'generated'), { recursive: true })
  fs.mkdirSync(workDir, { recursive: true })

  const corePort = await freePort()
  const studioPort = await freePort()
  const managePort = await freePort()
  const coreBaseUrl = `http://127.0.0.1:${corePort}`
  const studioUrl = `http://127.0.0.1:${studioPort}`
  const publicBaseUrl = `http://127.0.0.1:${managePort}`

  const mgrEnv = 'TEST_FIX01C_DEFAULT_MGR_TOKEN'
  const tokens = {
    owner: 'tok-fix01c-default-owner-' + randomBytes(8).toString('hex'),
    mgr: 'tok-fix01c-default-mgr-' + randomBytes(8).toString('hex'),
  }
  const prevMgrEnv = process.env[mgrEnv]
  delete process.env[mgrEnv]
  t.after(() => {
    if (prevMgrEnv === undefined) delete process.env[mgrEnv]
    else process.env[mgrEnv] = prevMgrEnv
  })
  assert.equal(process.env[mgrEnv], undefined, 'manager token env must be absent for the real default startup path')

  const coreConfigPath = path.join(coreDir, 'core_service.local.json')
  fs.writeFileSync(coreConfigPath, JSON.stringify({
    data_dir: './state',
    characters: { dafeyu: { assets_dir: './assets', timezone: 'Asia/Shanghai' } },
    owners: { 'local-owner': { token_env: 'FEIYU_CORE_LOCAL_TOKEN', character_ids: ['dafeyu'], trusted_local_paths: true } },
    v2_managers: { 'mgr-a': { token_env: mgrEnv, space_id: 'space-a' } },
  }, null, 2) + '\n')
  const credentialsFile = path.join(coreDir, 'credentials.local.json')
  fs.writeFileSync(credentialsFile, JSON.stringify({
    bearerToken: tokens.owner,
    mediaSigningKey: '5e'.repeat(32),
    assetsRoot: path.join(coreDir, 'assets'),
    generatedRoot: path.join(coreDir, 'state', 'generated'),
  }, null, 2) + '\n')
  // The only place the management bearer lives: Core and the independent manage
  // service read this local file themselves. The DSH plugin never reads it.
  const managerCredFile = path.join(coreDir, 'v2_manager.local.json')
  fs.writeFileSync(managerCredFile, JSON.stringify({
    manager_id: 'mgr-a', space_id: 'space-a', token_env: mgrEnv, token: tokens.mgr,
  }, null, 2) + '\n')

  const manageConfigPath = path.join(workDir, 'manage_service.local.json')
  const pluginInstallFile = path.join(workDir, 'manage_install.local.json')
  const init = spawnSync(exe, [
    'manage-init', '--config', manageConfigPath, '--instance-id', 'dsh-fix01c-default',
    '--label', 'FIX-01C default startup', '--core', coreBaseUrl, '--space', 'space-a',
    '--manager-credential', managerCredFile, '--plugin-install', pluginInstallFile,
    '--listen', `127.0.0.1:${managePort}`, '--public-base-url', publicBaseUrl,
  ], { cwd: workDir, encoding: 'utf8', windowsHide: true })
  assert.equal(init.status, 0, init.stderr || init.stdout)
  const pluginInstall = JSON.parse(fs.readFileSync(pluginInstallFile, 'utf8'))
  const instanceSecret = pluginInstall.instance_secret
  assert.equal(fs.readFileSync(pluginInstallFile, 'utf8').includes(tokens.mgr), false)
  assert.equal(fs.readFileSync(pluginInstallFile, 'utf8').includes(tokens.owner), false)

  const logs = []
  const rawConfig = {
    role: 'host',
    coreBaseUrl,
    studioUrl,
    tokilifePath: exe,
    credentialsFile,
    coreConfigPath,
    settingsPath: path.join(workDir, 'settings.json'),
    shareStatePath: path.join(workDir, 'share-ledger.json'),
    sessionBindingsPath: path.join(workDir, 'session-bindings.json'),
    allowedAssetRoots: [root],
    manageInstallFile: pluginInstallFile,
    manageConfigPath,
  }
  const fx = mountRealHostPlugin(t, rawConfig, logs)
  const resolved = resolvePluginConfig(rawConfig)
  assert.equal(JSON.stringify(resolved).includes(tokens.mgr), false, 'plugin config must not hold manager bearer')
  assert.equal(JSON.stringify(resolved.manage).includes(tokens.owner), false, 'manage binding must not hold host bearer')

  // Default startup: plugin's ensure route launches real Core with host
  // credentials only. Core must come up without manager token env and accept
  // its own file-loaded manager bearer.
  const ensureRoute = fx.routes.get('/api/tokilife/core/ensure')
  assert.ok(ensureRoute, 'core ensure route registered')
  const ensureRes = await callRoute(ensureRoute, {
    headers: { host: 'dsh.local' },
    peer: { principal: { kind: 'owner' } },
  })
  assert.equal(ensureRes.status, 200, ensureRes.text)
  await waitHttp(coreBaseUrl + '/healthz', res => res.status === 200 || res.status === 401, 'core healthz')

  const coreManagerMe = await fetch(coreBaseUrl + '/v2/me', {
    headers: { authorization: 'Bearer ' + tokens.mgr },
  })
  const coreManagerMeText = await coreManagerMe.text()
  assert.equal(coreManagerMe.status, 200, coreManagerMeText)
  const coreManagerMeData = JSON.parse(coreManagerMeText).data
  assert.equal(coreManagerMeData.identity.type, 'admin')
  assert.equal(coreManagerMeData.identity.manager_id, 'mgr-a')
  assert.equal(coreManagerMeData.identity.owner_id, 'space-a')
  assert.equal(coreManagerMeText.includes(tokens.owner), false)

  // V1 owner (the DSH host bearer) is not a V2 management credential.
  const coreOwnerMe = await fetch(coreBaseUrl + '/v2/me', {
    headers: { authorization: 'Bearer ' + tokens.owner },
  })
  const coreOwnerMeText = await coreOwnerMe.text()
  assert.notEqual(coreOwnerMe.status, 200, coreOwnerMeText)
  assert.equal(coreOwnerMeText.includes('"type":"admin"'), false)

  // First entry from the plugin route auto-starts the real manage service,
  // issues a ticket, redeems to a clean /manage and reads the target space.
  const entryRoute = fx.routes.get('/api/tokilife/manage/entry')
  assert.ok(entryRoute)
  const first = await callRoute(entryRoute, { headers: OWNER_HEADERS, peer: OWNER })
  assert.equal(first.status, 200, first.text)
  assert.ok(first.data.url.startsWith(publicBaseUrl + '/manage?ticket='), first.data.url)
  const ticket1 = new URL(first.data.url).searchParams.get('ticket')
  assert.ok(ticket1 && ticket1.length > 20)
  assert.equal(first.text.includes(instanceSecret), false)
  assert.equal(first.text.includes(tokens.mgr), false)
  assert.equal(first.text.includes(tokens.owner), false)

  const redeem = await fetch(first.data.url, { redirect: 'manual' })
  assert.equal(redeem.status, 303)
  assert.equal(redeem.headers.get('location'), '/manage')
  const cookies = setCookies(redeem)
  assert.equal(cookies.length, 1)
  const cookiePair = cookies[0].split(';')[0]
  await redeem.arrayBuffer()

  const pageRes = await fetch(publicBaseUrl + '/manage', { headers: { cookie: cookiePair } })
  const pageHtml = await pageRes.text()
  assert.equal(pageRes.status, 200, pageHtml)
  assert.ok(pageHtml.includes('朝夕见相册中心'))
  assert.ok(pageHtml.includes('space-a'))
  assert.equal(pageHtml.includes('ticket='), false)
  assert.equal(pageHtml.includes(ticket1), false)
  assert.equal(pageHtml.includes(instanceSecret), false)
  assert.equal(pageHtml.includes(tokens.mgr), false)
  assert.equal(pageHtml.includes(tokens.owner), false)

  const meRes = await fetch(publicBaseUrl + '/manage/api/me', { headers: { cookie: cookiePair } })
  const meText = await meRes.text()
  assert.equal(meRes.status, 200, meText)
  const me = JSON.parse(meText)
  assert.equal(me.ok, true)
  assert.equal(me.space_id, 'space-a')
  assert.equal(me.manager_id, 'mgr-a')
  assert.equal(me.identity.type, 'admin')
  assert.equal(meText.includes(tokens.mgr), false)
  assert.equal(meText.includes(tokens.owner), false)

  // Isolation at the real HTTP boundary: host bearer, manager bearer and manage
  // session cannot substitute for each other.
  const hostBearerManage = await fetch(publicBaseUrl + '/manage/api/me', {
    headers: { authorization: 'Bearer ' + tokens.owner },
  })
  assert.equal(hostBearerManage.status, 401)
  assert.equal(JSON.parse(await hostBearerManage.text()).error.code, 'manage_session_required')

  const managerBearerManage = await fetch(publicBaseUrl + '/manage/api/me', {
    headers: { authorization: 'Bearer ' + tokens.mgr },
  })
  assert.equal(managerBearerManage.status, 401)
  assert.equal(JSON.parse(await managerBearerManage.text()).error.code, 'manage_session_required')

  const cookieCore = await fetch(coreBaseUrl + '/v2/me', { headers: { cookie: cookiePair } })
  assert.equal(cookieCore.status, 401)
  assert.equal((await cookieCore.text()).includes('"type":"admin"'), false)

  // Service restart: plugin cleanup stops Core and manage; a fresh mount with
  // the same configs reopens from the original entry and reads the space again.
  fx.plugin.cleanup()
  await waitFor(async () => {
    try {
      const a = await fetch(publicBaseUrl + '/manage/healthz')
      await a.arrayBuffer()
      return false
    } catch { return true }
  }, { timeoutMs: 6000, intervalMs: 80, label: 'manage service stopped' })
  await waitFor(async () => {
    try {
      const a = await fetch(coreBaseUrl + '/healthz')
      await a.arrayBuffer()
      return false
    } catch { return true }
  }, { timeoutMs: 6000, intervalMs: 80, label: 'core stopped' })

  const logs2 = []
  const fx2 = mountRealHostPlugin(t, rawConfig, logs2)
  const ensure2 = await callRoute(fx2.routes.get('/api/tokilife/core/ensure'), {
    headers: { host: 'dsh.local' },
    peer: OWNER,
  })
  assert.equal(ensure2.status, 200, ensure2.text)
  await waitHttp(coreBaseUrl + '/healthz', res => res.status === 200 || res.status === 401, 'core healthz after restart')

  const entry2 = fx2.routes.get('/api/tokilife/manage/entry')
  const reopened = await callRoute(entry2, { headers: OWNER_HEADERS, peer: OWNER })
  assert.equal(reopened.status, 200, reopened.text)
  assert.ok(reopened.data.url.startsWith(publicBaseUrl + '/manage?ticket='), reopened.data.url)
  const staleCookie = await fetch(publicBaseUrl + '/manage/api/me', { headers: { cookie: cookiePair } })
  assert.equal(staleCookie.status, 401)
  await staleCookie.arrayBuffer()

  const redeem2 = await fetch(reopened.data.url, { redirect: 'manual' })
  assert.equal(redeem2.status, 303)
  assert.equal(redeem2.headers.get('location'), '/manage')
  const cookies2 = setCookies(redeem2)
  assert.equal(cookies2.length, 1)
  const cookiePair2 = cookies2[0].split(';')[0]
  await redeem2.arrayBuffer()
  const me2Res = await fetch(publicBaseUrl + '/manage/api/me', { headers: { cookie: cookiePair2 } })
  const me2Text = await me2Res.text()
  assert.equal(me2Res.status, 200, me2Text)
  const me2 = JSON.parse(me2Text)
  assert.equal(me2.space_id, 'space-a')
  assert.equal(me2.identity.type, 'admin')

  const allLogs = logs.concat(logs2).join('\n')
  for (const secret of [tokens.mgr, tokens.owner, instanceSecret, ticket1]) {
    assert.equal(allLogs.includes(secret), false, 'plugin logs must not leak credentials or tickets')
  }
  // Keep a small redacted evidence snapshot of the real default startup path.
  fs.writeFileSync(path.join(testBase, 'default-startup-redacted.json'), JSON.stringify({
    timestamp: new Date().toISOString(),
    managerEnvAbsentInParent: prevMgrEnv === undefined || prevMgrEnv === '',
    coreStartedByPluginEnsure: ensureRes.status === 200,
    coreAcceptedFileLoadedManagerBearer: coreManagerMe.status === 200,
    coreRejectedOwnerBearerAsV2Manager: coreOwnerMe.status,
    entry1UrlPath: new URL(first.data.url).pathname,
    redeemLocation: '/manage',
    manageMeSpaceId: me.space_id,
    hostBearerRejectedByManage: hostBearerManage.status,
    managerBearerRejectedByManage: managerBearerManage.status,
    manageCookieRejectedByCore: cookieCore.status,
    restartedFromOriginalEntry: reopened.status === 200,
    restartedManageMeSpaceId: me2.space_id,
    redaction: 'token and ticket values omitted',
  }, null, 2) + '\n')
})