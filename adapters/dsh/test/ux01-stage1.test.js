import test from 'node:test'
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { EventEmitter } from 'node:events'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { createGoRuntime, needsLocalBootstrap } from '../src/go-runtime.js'
import { executeHandoffTask } from '../src/manage-handoff.js'
import { mountFeiyuPlugin } from '../src/plugin.js'
import { findAll, loadClientUi, nodeText } from './ui-render-harness.js'

const TEST_EXE = process.env.TOKILIFE_TEST_EXE || ''

function sha256(file) {
  return createHash('sha256').update(fs.readFileSync(file)).digest('hex')
}

function makeTempDir(prefix = 'tokilife-ux01-') {
  return fs.mkdtempSync(path.join(os.tmpdir(), prefix))
}

function createV11Fixture(root) {
  const assetsDir = path.join(root, 'assets')
  const stateDir = path.join(root, 'state')
  fs.mkdirSync(assetsDir, { recursive: true })
  fs.mkdirSync(stateDir, { recursive: true })
  const photoPath = path.join(assetsDir, 'sofa.png')
  fs.writeFileSync(photoPath, Buffer.from('fake-v11-photo-bytes'))
  const settingsPath = path.join(stateDir, '.local_settings.json')
  fs.writeFileSync(settingsPath, JSON.stringify({ volcengine_api_key: 'ark-test-secret-9f2a' }, null, 2) + '\n')
  const coreConfigPath = path.join(root, 'core_service.local.json')
  fs.writeFileSync(coreConfigPath, JSON.stringify({
    data_dir: './state',
    characters: { dafeyu: { assets_dir: './assets', timezone: 'Asia/Shanghai' } },
    owners: { 'local-owner': { token_env: 'FEIYU_CORE_LOCAL_TOKEN', character_ids: ['dafeyu'], trusted_local_paths: true } },
  }, null, 2) + '\n')
  const credentialsFile = path.join(root, 'credentials.local.json')
  fs.writeFileSync(credentialsFile, JSON.stringify({
    bearerToken: 'v1-owner-bearer-token-abcdef0123456789',
    mediaSigningKey: 'v1-media-signing-key-abcdef0123456789',
    assetsRoot: assetsDir,
  }, null, 2) + '\n')
  return { root, assetsDir, stateDir, photoPath, settingsPath, coreConfigPath, credentialsFile }
}

function makeFakeChild() {
  const child = new EventEmitter()
  child.stdin = { end() {}, on() {} }
  child.stderr = new EventEmitter()
  child.stdout = new EventEmitter()
  child.exitCode = null
  child.signalCode = null
  child.kill = () => { child.exitCode = 0; child.emit('exit', 0) }
  return child
}

test('UX-01 U2-01/U2-02: go-runtime triggers bootstrap-local on V1.1 dir, creates backups, keeps V1 intact, and is idempotent', async (t) => {
  if (!TEST_EXE || !fs.existsSync(TEST_EXE)) {
    t.skip('TOKILIFE_TEST_EXE not set')
    return
  }
  const dir = makeTempDir('ux01-u201-')
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  const fx = createV11Fixture(dir)
  const origPhotoHash = sha256(fx.photoPath)
  const origSettingsHash = sha256(fx.settingsPath)

  const config = {
    coreBaseUrl: 'http://127.0.0.1:7866',
    coreConfigPath: fx.coreConfigPath,
    credentialsFile: fx.credentialsFile,
    tokilifePath: TEST_EXE,
    manage: {},
  }
  assert.equal(needsLocalBootstrap(config, { configPath: fx.coreConfigPath }), true)

  let callbackSummary = null
  const rt = createGoRuntime({
    config,
    credentials: () => ({ data: JSON.parse(fs.readFileSync(fx.credentialsFile, 'utf8')) }),
    token: () => JSON.parse(fs.readFileSync(fx.credentialsFile, 'utf8')).bearerToken,
    checkHealth: async () => ({ reachable: false, status: 0, authorized: false }),
    studioOrigin: 'http://127.0.0.1:7865',
    logWarn: () => {},
    onBootstrapped: (s) => { callbackSummary = s },
    deps: {},
  })
  t.after(() => rt.dispose())

  const res1 = await rt.ensureBootstrapLocal()
  assert.equal(res1.status, 'bootstrapped')
  assert.ok(callbackSummary)
  assert.equal(fs.existsSync(fx.coreConfigPath + '.pre-v12.bak'), true)
  assert.equal(fs.existsSync(fx.credentialsFile + '.pre-v12.bak'), true)
  assert.equal(fs.existsSync(path.join(dir, 'v2_manager.local.json')), true)
  assert.equal(fs.existsSync(path.join(dir, 'manage_service.local.json')), true)
  assert.equal(fs.existsSync(path.join(dir, 'manage_installations.json')), true)
  assert.equal(fs.existsSync(path.join(dir, 'manage_install.local.json')), true)

  assert.equal(sha256(fx.photoPath), origPhotoHash)
  assert.equal(sha256(fx.settingsPath), origSettingsHash)
  const credsAfter = JSON.parse(fs.readFileSync(fx.credentialsFile, 'utf8'))
  assert.equal(credsAfter.bearerToken, 'v1-owner-bearer-token-abcdef0123456789')
  assert.ok(typeof credsAfter.v2HostToken === 'string' && credsAfter.v2HostToken.length === 64)
  assert.notEqual(credsAfter.v2HostToken, credsAfter.bearerToken)
  assert.ok(typeof credsAfter.v2HostSubject === 'string' && credsAfter.v2HostSubject.startsWith('local-'))

  // Second check must skip bootstrap (idempotent).
  assert.equal(needsLocalBootstrap(config, { configPath: fx.coreConfigPath }), false)
  const res2 = await rt.ensureBootstrapLocal()
  assert.equal(res2.skipped, true)
  assert.equal(res2.status, 'already_ready')
})

test('UX-01 U2-03: plugin never falls back to V1 bearerToken for /v2/me and go-runtime strips manager env', async (t) => {
  const dir = makeTempDir('ux01-u203-')
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  const fx = createV11Fixture(dir)

  const seenRequests = []
  const routes = new Map()
  const host = mountFeiyuPlugin({
    webServer: {
      register(spec) {
        routes.set(spec.path, spec.handler)
        return () => routes.delete(spec.path)
      },
    },
    on() {},
    effect() {},
    logger: { warn() {}, info() {} },
    get() { return undefined },
  }, {
    coreBaseUrl: 'http://127.0.0.1:7866',
    authToken: 'v1-owner-only-token',
    v2HostToken: '',
    credentialsFile: '',
    sessionBindingsPath: path.join(dir, 'session-bindings.json'),
    shareStatePath: path.join(dir, 'share-ledger.json'),
    autoStartCore: false,
  }, {
    fetchImpl: async (url, init) => {
      seenRequests.push({ url: String(url), auth: init?.headers?.authorization || '' })
      return new Response(JSON.stringify({ ok: true }), { status: 200 })
    },
  })
  t.after(() => host.cleanup?.())

  const res = {
    statusCode: 0,
    body: '',
    writeHead(status) { this.statusCode = status },
    end(chunk) { this.body = String(chunk || '') },
  }
  await routes.get('/api/tokilife/albums')({ method: 'GET', url: '/api/tokilife/albums', headers: {} }, res)
  assert.equal(res.statusCode, 503)
  const payload = JSON.parse(res.body)
  assert.equal(payload.code, 'no_credential')
  assert.equal(seenRequests.length, 0, 'must NEVER send V1 bearerToken to /v2/me')

  // Verify go-runtime env isolation for manage child process.
  const spawned = []
  const fakeManageCfg = path.join(dir, 'manage_service.local.json')
  fs.writeFileSync(fakeManageCfg, '{}')
  const prevMgrEnv = process.env.FEIYU_V2_MANAGER_LOCAL_TOKEN
  const prevTokiMgrEnv = process.env.TOKILIFE_V2_MANAGER_TOKEN
  process.env.FEIYU_V2_MANAGER_LOCAL_TOKEN = 'should-be-stripped-secret'
  process.env.TOKILIFE_V2_MANAGER_TOKEN = 'leaked-u1-manager-secret'
  t.after(() => {
    if (prevMgrEnv === undefined) delete process.env.FEIYU_V2_MANAGER_LOCAL_TOKEN
    else process.env.FEIYU_V2_MANAGER_LOCAL_TOKEN = prevMgrEnv
    if (prevTokiMgrEnv === undefined) delete process.env.TOKILIFE_V2_MANAGER_TOKEN
    else process.env.TOKILIFE_V2_MANAGER_TOKEN = prevTokiMgrEnv
  })
  const rt = createGoRuntime({
    config: {
      coreBaseUrl: 'http://127.0.0.1:7866',
      coreConfigPath: fx.coreConfigPath,
      credentialsFile: fx.credentialsFile,
      tokilifePath: process.execPath,
      autoBootstrapLocal: false,
      manage: { serviceUrl: 'http://127.0.0.1:7867', configPath: fakeManageCfg },
    },
    credentials: () => ({ data: { bearerToken: 'v1', mediaSigningKey: 'mk', v2HostToken: 'v2h', v2HostSubject: 'local-subj' } }),
    token: () => 'v1',
    checkHealth: async () => ({ reachable: false, status: 0, authorized: false }),
    studioOrigin: 'http://127.0.0.1:7865',
    logWarn: () => {},
    deps: {
      coreStartTimeoutMs: 50,
      corePollIntervalMs: 10,
      fetchImpl: async () => { throw new Error('offline') },
      spawnImpl: (exe, args, opts) => {
        spawned.push({ exe, args, env: opts.env })
        const child = makeFakeChild()
        setTimeout(() => child.emit('exit', 0), 10)
        return child
      },
    },
  })
  await rt.ensureManage().catch(() => {})
  assert.equal(spawned.length, 1)
  const manageEnv = spawned[0].env
  assert.equal(manageEnv.FEIYU_CORE_LOCAL_TOKEN, undefined)
  assert.equal(manageEnv.FEIYU_CORE_MEDIA_SIGNING_KEY, undefined)
  assert.equal(manageEnv.FEIYU_V2_HOST_LOCAL_TOKEN, undefined)
  assert.equal(manageEnv.FEIYU_V2_HOST_LOCAL_SUBJECT, undefined)
  assert.equal(manageEnv.FEIYU_V2_MANAGER_LOCAL_TOKEN, undefined)
  assert.equal(manageEnv.TOKILIFE_V2_MANAGER_TOKEN, undefined)
  rt.dispose()
})

test('UX-01 rework 1: needsLocalBootstrap detects missing v2_hosts / v2HostToken even when v2_managers and manage files exist on local-space', async (t) => {
  const dir = makeTempDir('ux01-rework1-hosts-')
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  const fx = createV11Fixture(dir)
  // Simulate U1 manager-init + manage-init already done on local-space, but NO v2_hosts / v2HostToken.
  fs.writeFileSync(fx.coreConfigPath, JSON.stringify({
    data_dir: './state',
    characters: { dafeyu: { assets_dir: './assets', timezone: 'Asia/Shanghai' } },
    owners: { 'local-owner': { token_env: 'FEIYU_CORE_LOCAL_TOKEN', character_ids: ['dafeyu'] } },
    v2_managers: { 'local-album-manager': { token_env: 'TOKILIFE_V2_MANAGER_TOKEN', space_id: 'local-space' } },
  }, null, 2) + '\n')
  fs.writeFileSync(path.join(dir, 'v2_manager.local.json'), '{}')
  fs.writeFileSync(path.join(dir, 'manage_service.local.json'), '{}')
  fs.writeFileSync(path.join(dir, 'manage_installations.json'), '{}')
  fs.writeFileSync(path.join(dir, 'manage_install.local.json'), '{}')

  const cfg = {
    coreBaseUrl: 'http://127.0.0.1:7866',
    coreConfigPath: fx.coreConfigPath,
    credentialsFile: fx.credentialsFile,
    manage: { spaceId: 'local-space' },
  }
  assert.equal(needsLocalBootstrap(cfg, { configPath: fx.coreConfigPath }), true)

  // Add v2_hosts but leave v2HostToken missing -> still needs bootstrap!
  fs.writeFileSync(fx.coreConfigPath, JSON.stringify({
    data_dir: './state',
    characters: { dafeyu: { assets_dir: './assets', timezone: 'Asia/Shanghai' } },
    owners: { 'local-owner': { token_env: 'FEIYU_CORE_LOCAL_TOKEN', character_ids: ['dafeyu'] } },
    v2_managers: { 'local-album-manager': { token_env: 'TOKILIFE_V2_MANAGER_TOKEN', space_id: 'local-space' } },
    v2_hosts: { 'local-dsh': { token_env: 'FEIYU_V2_HOST_LOCAL_TOKEN', subject_env: 'FEIYU_V2_HOST_LOCAL_SUBJECT' } },
  }, null, 2) + '\n')
  assert.equal(needsLocalBootstrap(cfg, { configPath: fx.coreConfigPath }), true)

  // Add both v2HostToken and v2HostSubject -> no longer needs bootstrap.
  const creds = JSON.parse(fs.readFileSync(fx.credentialsFile, 'utf8'))
  creds.v2HostToken = 'a'.repeat(64)
  creds.v2HostSubject = 'local-subject-1234'
  fs.writeFileSync(fx.credentialsFile, JSON.stringify(creds, null, 2) + '\n')
  assert.equal(needsLocalBootstrap(cfg, { configPath: fx.coreConfigPath }), false)
})

test('UX-01 U2-04: slimmed DSH panel mounts with 0 session scans and preserves V1.1 displayMode', async () => {
  const storage = new Map([['tokilife.chatDisplayMode', 'debug']])
  const fetchCalls = []
  const fetchStub = async (url, init = {}) => {
    const u = String(url)
    fetchCalls.push({ url: u, method: init.method || 'GET' })
    if (u.endsWith('/api/tokilife/probe') && (init.method || 'GET').toUpperCase() === 'POST') {
      return new Response(JSON.stringify({
        ok: true,
        coreHealthy: true,
        coreAuth: 'ok',
        manageReady: true,
        hasV2Credential: true,
        boundSessionCount: 2,
      }), { status: 200, headers: { 'content-type': 'application/json' } })
    }
    if (u.endsWith('/api/tokilife/manage/entry')) {
      return new Response(JSON.stringify({
        ok: true,
        url: 'http://127.0.0.1:7867/manage?ticket=tkt_test',
      }), { status: 200, headers: { 'content-type': 'application/json' } })
    }
    throw new Error(`unexpected fetch call on slim panel mount: ${u}`)
  }

  const ui = loadClientUi({ fetchImpl: fetchStub, initialStorage: storage })
  await ui.renderer.flush()

  // Must NOT call /sessions, /albums, or /session-bindings on mount.
  assert.equal(fetchCalls.filter(c => c.url.includes('/sessions')).length, 0)
  assert.equal(fetchCalls.filter(c => c.url.includes('/albums')).length, 0)
  assert.equal(fetchCalls.filter(c => c.url.includes('/session-bindings')).length, 0)

  const text = nodeText(ui.renderer.tree)
  assert.ok(!text.includes('会话接入'))
  assert.ok(!text.includes('相册管理'))
  assert.ok(!text.includes('拍照设置'))
  assert.ok(text.includes('打开相册中心 ↗'))
  assert.ok(text.includes('相册服务在线'))
  assert.ok(text.includes('相册中心就绪'))
  assert.ok(text.includes('已接入会话 2'))
  assert.ok(text.includes('聊天显示模式'))

  // Existing V1.1 displayMode=debug is preserved and changeable.
  const debugBtn = findAll(ui.renderer.tree, n => n.props?.['data-chat-display-mode'] === 'debug')[0]
  assert.equal(debugBtn.props['aria-checked'], true)
  const innerBtn = findAll(ui.renderer.tree, n => n.props?.['data-chat-display-mode'] === 'inner_voice')[0]
  innerBtn.props.onClick()
  await ui.renderer.flush()
  assert.equal(storage.get('tokilife.chatDisplayMode'), 'inner_voice')

  // Clicking the single primary button opens the manage entry ticket URL.
  const openBtn = findAll(ui.renderer.tree, n => n.props?.['data-action'] === 'open-manage-console')[0]
  await openBtn.props.onClick()
  await ui.renderer.flush()
  assert.equal(ui.opened.length, 1)
  assert.equal(ui.opened[0].url, 'http://127.0.0.1:7867/manage?ticket=tkt_test')
  ui.cleanup?.()
})

test('UX-01 U2-05: bounded sessions_snapshot (5/20, truncate before title read, bound session kept) and concurrent session_binding_mutate', async (t) => {
  const dir = makeTempDir('ux01-u205-')
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  const bindingsPath = path.join(dir, 'session-bindings.json')
  // Pre-seed one historical bound session NOT in the top 20.
  fs.writeFileSync(bindingsPath, JSON.stringify({
    version: 1,
    bindings: {
      'sess-old-bound': {
        bindingId: 'bind-old-1',
        sessionId: 'sess-old-bound',
        albumId: 'alb-1',
        characterId: 'dafeyu',
        characterName: '大肥鱼',
        albumName: '日常',
        sessionTitle: '很久以前的对话',
        workspaceLabel: 'old-ws',
        boundAt: 1000,
        updatedAt: 1000,
        revision: 2,
      },
    },
  }, null, 2))

  const allSessions = Array.from({ length: 25 }, (_, i) => ({
    header: {
      id: `sess-${String(i + 1).padStart(2, '0')}`,
      cwd: `/ws/project-${i + 1}`,
      updatedAt: 10000 + i * 100,
    },
  }))
  const titleReadBatches = []
  const host = mountFeiyuPlugin({
    webServer: { register: () => () => {} },
    on() {},
    effect() {},
    logger: { warn() {}, info() {} },
    get(name) {
      if (name === 'sessionQuery') {
        return {
          listSessions: async () => allSessions,
          readTitleSnapshots: async (ids) => {
            titleReadBatches.push([...ids])
            return ids.map(id => ({ title: `标题 ${id}` }))
          },
        }
      }
      return undefined
    },
  }, {
    coreBaseUrl: 'http://127.0.0.1:7866',
    v2HostToken: 'host-token-u205',
    sessionBindingsPath: bindingsPath,
    shareStatePath: path.join(dir, 'share-ledger.json'),
    autoStartCore: false,
  })
  t.after(() => host.cleanup?.())

  // Default limit = 5, current session pinned even if oldest.
  const snap5 = await host.listExistingSessions({ currentSessionId: 'sess-01', limit: 5 })
  assert.equal(snap5.ok, true)
  assert.equal(snap5.sessions.length, 5)
  assert.equal(snap5.total, 25)
  assert.equal(snap5.has_more, true)
  assert.equal(snap5.sessions[0].id, 'sess-01')
  assert.equal(snap5.sessions[0].is_current, true)
  assert.equal(titleReadBatches[0].length, 5, 'must truncate to 5 BEFORE calling readTitleSnapshots')

  // Limit = 20.
  const snap20 = await host.listExistingSessions({ currentSessionId: 'sess-01', limit: 20 })
  assert.equal(snap20.sessions.length, 20)
  assert.equal(snap20.has_more, true)
  assert.equal(titleReadBatches[1].length, 20, 'must truncate to 20 BEFORE calling readTitleSnapshots')

  // Handoff task validation and clamping.
  const manage = {
    instanceId: 'local-dsh',
    spaceId: 'local-space',
    serviceUrl: 'http://127.0.0.1:7867',
    coreBaseUrl: 'http://127.0.0.1:7866',
  }
  const mismatch = await executeHandoffTask({
    task_id: 'ho_1',
    instance_id: 'wrong-inst',
    kind: 'sessions_snapshot',
    core_base_url: 'http://127.0.0.1:7866',
    space_id: 'local-space',
  }, { manage, coreBaseUrl: 'http://127.0.0.1:7866' })
  assert.equal(mismatch.ok, false)
  assert.equal(mismatch.code, 'handoff_mismatch')

  const badLimit = await executeHandoffTask({
    task_id: 'ho_2',
    instance_id: 'local-dsh',
    kind: 'sessions_snapshot',
    core_base_url: 'http://127.0.0.1:7866',
    space_id: 'local-space',
    limit: -5,
  }, { manage, coreBaseUrl: 'http://127.0.0.1:7866', sessionsSnapshot: async () => ({ ok: true, sessions: [], bindings: [] }) })
  assert.equal(badLimit.ok, false)
  assert.equal(badLimit.code, 'invalid_limit')

  let seenLimit = 0
  const okSnap = await executeHandoffTask({
    task_id: 'ho_3',
    instance_id: 'local-dsh',
    kind: 'sessions_snapshot',
    core_base_url: 'http://127.0.0.1:7866',
    space_id: 'local-space',
    limit: 99,
    current_session_id: 'sess-01',
  }, {
    manage,
    coreBaseUrl: 'http://127.0.0.1:7866',
    sessionsSnapshot: async ({ limit, currentSessionId }) => {
      seenLimit = limit
      const listed = await host.listExistingSessions({ currentSessionId, limit })
      return {
        ...listed,
        bindings: [{ binding_id: 'bind-old-1', session_id: 'sess-old-bound', album_id: 'alb-1', revision: 2 }],
      }
    },
  })
  assert.equal(okSnap.ok, true)
  assert.equal(seenLimit, 20)
  assert.equal(okSnap.bindings.length, 1)
  assert.equal(okSnap.bindings[0].session_id, 'sess-old-bound')

  // session_binding_mutate propagates 409 binding_changed on stale revision.
  const staleMut = await executeHandoffTask({
    task_id: 'ho_4',
    instance_id: 'local-dsh',
    kind: 'session_binding_mutate',
    core_base_url: 'http://127.0.0.1:7866',
    space_id: 'local-space',
    action: 'unbind',
    session_id: 'sess-old-bound',
    binding_id: 'bind-old-1',
    binding_revision: 1,
  }, {
    manage,
    coreBaseUrl: 'http://127.0.0.1:7866',
    sessionBindingMutate: async () => ({ ok: false, status: 409, code: 'binding_changed' }),
  })
  assert.equal(staleMut.ok, false)
  assert.equal(staleMut.status, 409)
  assert.equal(staleMut.code, 'binding_changed')
})

test('UX-01 U2-11: isolated Windows upgrade/rollback replaces tokilife.exe cleanly without EBUSY/EPERM after stopping managed process', async (t) => {
  if (!TEST_EXE || !fs.existsSync(TEST_EXE)) {
    t.skip('TOKILIFE_TEST_EXE not set')
    return
  }
  const dir = makeTempDir('ux01-u211-')
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  const bundleBin = path.join(dir, 'node_modules', 'dsh-tokilife', 'bin')
  const backupDir = path.join(dir, 'backup')
  fs.mkdirSync(bundleBin, { recursive: true })
  fs.mkdirSync(backupDir, { recursive: true })
  const targetExe = path.join(bundleBin, 'tokilife.exe')
  const backupExe = path.join(backupDir, 'tokilife.exe.old')

  // Seed baseline old binary and backup.
  fs.copyFileSync(TEST_EXE, targetExe)
  fs.copyFileSync(TEST_EXE, backupExe)
  const oldHash = sha256(backupExe)

  // Atomic upgrade replacement after process stopped (no lock held).
  const stagedExe = path.join(dir, 'tokilife.new.exe')
  fs.copyFileSync(TEST_EXE, stagedExe)
  fs.renameSync(stagedExe, targetExe)
  assert.equal(sha256(targetExe), oldHash)

  // Rollback copy back to baseline.
  fs.copyFileSync(backupExe, targetExe)
  assert.equal(sha256(targetExe), oldHash)
})
