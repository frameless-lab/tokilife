import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { EventEmitter, once } from 'node:events'
import fs from 'node:fs'
import net from 'node:net'
import vm from 'node:vm'
import path from 'node:path'
import test from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { mountFeiyuPlugin } from '../index.js'
import { firstRunConfig, localEndpoint } from '../src/go-runtime.js'

function mount(config, deps) {
  const routes = new Map()
  const ctx = {
    on() {},
    webServer: { register(route) { routes.set(route.path, route) } },
  }
  const plugin = mountFeiyuPlugin(ctx, { role: 'host', ...config }, deps)
  async function ensure(service = 'core') {
    let data
    await routes.get('/api/tokilife/' + service + '/ensure').handler(
      { method: 'POST', headers: {} }, { end(body) { data = JSON.parse(body) } }, { principal: { kind: 'owner' } },
    )
    return data
  }
  return { ...plugin, ensure }
}

const fixture = {
  tokilifePath: process.execPath, coreConfigPath: import.meta.filename,
  coreBaseUrl: 'http://127.0.0.1:18066', studioUrl: 'http://127.0.0.1:18065',
}

test('only a local Host with startup enabled launches a service', async () => {
  const attempts = []
  for (const options of [{ role: 'preset' }, { autoStartCore: false }, { coreBaseUrl: 'http://example.org' }]) {
    const plugin = mount({ ...fixture, ...options }, {
      fetchImpl: async () => { attempts.push('probe'); throw new Error() },
      spawnImpl: () => attempts.push('spawn'),
    })
    await delay(5)
    plugin.cleanup()
  }
  assert.deepEqual(attempts, [])
  for (const url of ['https://localhost', 'http://localhost:7866/proxy', 'http://localhost@example.org']) {
    assert.equal(localEndpoint(url), null)
  }
})

test('host reuses existing Studio and starts Core only, even with concurrent ensure', async () => {
  let child, launches = 0, stopped = 0
  const plugin = mount(fixture, {
    corePollIntervalMs: 5,
    fetchImpl: async url => {
      if (url.startsWith(fixture.coreBaseUrl) && !child) throw new Error('offline')
      return { ok: true, status: 200 }
    },
    spawnImpl(exe, args) {
      launches++
      assert.equal(exe, fixture.tokilifePath)
      assert.equal(args[0], 'core')
      assert.ok(args.includes('18066') && !args.includes('18065'))
      child = new EventEmitter()
      child.kill = () => { stopped++ }
      return child
    },
  })
  const [a, b] = await Promise.all([plugin.ensure(), plugin.ensure('studio')])
  assert.ok(a.started && a.coreManaged && b.ok && !b.started)
  assert.equal(launches, 1)
  plugin.cleanup()
  plugin.cleanup()
  assert.equal(stopped, 1)
})

test('401 never spawns a competing writer, and unmount cancels late startup', async () => {
  let launches = 0
  const spawnImpl = () => { launches++; throw new Error('unexpected spawn') }
  const existing = mount(fixture, { spawnImpl, fetchImpl: async () => ({ status: 401, ok: false }) })
  const result = await existing.ensure()
  assert.equal(result.coreAuth, 'unauthorized')
  assert.equal(result.coreManaged, false)
  existing.cleanup()
  const late = mount(fixture, { spawnImpl, fetchImpl: async () => { await delay(5); throw new Error() } })
  const pending = late.ensure()
  late.cleanup()
  assert.equal((await pending).ok, false)
  assert.equal(launches, 0)
})

test('DSH launcher holds only host credentials and never reads or injects the management bearer', async t => {
  const dir = fs.mkdtempSync(path.join(import.meta.dirname, 'runtime-manager-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  const credentialsFile = path.join(dir, 'credentials.json')
  const coreConfigPath = path.join(dir, 'core_service.local.json')
  const managerFile = path.join(dir, 'v2_manager.local.json')
  fs.writeFileSync(credentialsFile, JSON.stringify({ bearerToken: 'owner-bearer', mediaSigningKey: 'sign-key' }))
  fs.writeFileSync(coreConfigPath, JSON.stringify({ characters: {}, owners: {} }))
  fs.writeFileSync(managerFile, JSON.stringify({
    manager_id: 'local-album-manager', space_id: 'local-space',
    token_env: 'TEST_U1_MANAGER_FROM_FILE', token: 'manager-token-value',
  }))

  const launches = []
  const plugin = mount({ ...fixture, tokilifePath: process.execPath, credentialsFile, coreConfigPath }, {
    corePollIntervalMs: 5,
    fetchImpl: async url => {
      if (url.startsWith(fixture.coreBaseUrl) && launches.length === 0) throw new Error('offline')
      return { ok: true, status: 200 }
    },
    spawnImpl(exe, args, opts) {
      launches.push({ args: [...args], env: { ...opts.env } })
      const child = new EventEmitter()
      child.kill = () => {}
      return child
    },
  })
  const prevHostEnv = process.env.FEIYU_CORE_LOCAL_TOKEN
  process.env.FEIYU_CORE_LOCAL_TOKEN = 'ambient-host-token'
  let reply
  try {
    reply = await plugin.ensure()
    assert.ok(reply.started)
  } finally {
    if (prevHostEnv === undefined) delete process.env.FEIYU_CORE_LOCAL_TOKEN
    else process.env.FEIYU_CORE_LOCAL_TOKEN = prevHostEnv
  }
  plugin.cleanup()

  assert.equal(launches.length, 1)
  const coreLaunch = launches[0]
  // Core child gets the DSH host credentials only. The management bearer is
  // loaded by Core's own management auth assembly from its local credential
  // file, never by the DSH launcher.
  assert.equal(coreLaunch.env.FEIYU_CORE_LOCAL_TOKEN, 'owner-bearer')
  assert.equal(coreLaunch.env.FEIYU_CORE_MEDIA_SIGNING_KEY, 'sign-key')
  assert.equal('TEST_U1_MANAGER_FROM_FILE' in coreLaunch.env, false, 'launcher must not inject manager token env into Core')
  assert.equal(Object.values(coreLaunch.env).includes('manager-token-value'), false)
  assert.equal(coreLaunch.args.some(a => String(a).includes('manager-token-value')), false)
  assert.equal(JSON.stringify(reply).includes('manager-token-value'), false)
})

test('asynchronous spawn failure is reported without exposing credentials or crashing DSH', async () => {
  const plugin = mount({ ...fixture, authToken: 'dummy-secret' }, {
    corePollIntervalMs: 5,
    fetchImpl: async () => { throw new Error('offline') },
    spawnImpl() {
      const child = new EventEmitter()
      queueMicrotask(() => child.emit('error', Object.assign(new Error('dummy-secret'), { code: 'EACCES' })))
      return child
    },
  })
  const reply = await plugin.ensure()
  assert.equal(reply.ok, false)
  assert.equal(reply.coreManaged, false)
  assert.match(reply.error, /EACCES/)
  assert.doesNotMatch(JSON.stringify(reply), /dummy-secret/)
  plugin.cleanup()
})

async function freePort() {
  const server = net.createServer().listen(0, '127.0.0.1')
  await once(server, 'listening')
  const port = server.address().port
  await new Promise(resolve => server.close(resolve))
  return port
}

test('Go binary starts both endpoints and exits on pipe EOF, including after restart', {
  skip: !process.env.TOKILIFE_TEST_EXE, timeout: 30000,
}, async t => {
  const root = path.resolve(import.meta.dirname, '../../..')
  const tmp = path.join(root, 'tmp')
  fs.mkdirSync(tmp, { recursive: true })
  const dir = fs.mkdtempSync(path.join(tmp, 'dsh-runtime-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  const coreBaseUrl = 'http://127.0.0.1:' + await freePort()
  const studioUrl = 'http://127.0.0.1:' + await freePort()
  const credentialsFile = path.join(dir, 'credentials.json')
  const cfg = JSON.parse(fs.readFileSync(path.join(root, 'config/core_service.example.json')))
  cfg.data_dir = './state'
  cfg.characters.demo.assets_dir = path.join(root, 'assets-sample')
  fs.writeFileSync(path.join(dir, 'core_service.local.json'), JSON.stringify(cfg))
  fs.writeFileSync(credentialsFile, JSON.stringify({
    coreBaseUrl, bearerToken: randomBytes(32).toString('hex'), mediaSigningKey: randomBytes(32).toString('hex'),
  }))
  for (const close of ['cleanup', 'pipe']) {
    let child
    const plugin = mount({
      tokilifePath: path.resolve(process.env.TOKILIFE_TEST_EXE), credentialsFile, studioUrl,
      settingsPath: path.join(dir, 'settings.json'), workDir: dir, autoBootstrapLocal: false,
    }, {
      spawnImpl(exe, args, opts) {
        assert.equal(args[0], 'serve')
        delete opts.env.TOKILIFE_DATA_DIR
        child = spawn(exe, args, opts)
        return child
      },
    })
    try {
      const result = await plugin.ensure()
      assert.ok(result.started && result.coreManaged && result.coreAuth === 'ok', result.error)
      assert.ok((await fetch(studioUrl)).ok)
      const characters = await (await fetch(studioUrl + '/api/studio/characters')).json()
      assert.equal(characters.active_character_id, 'demo')
      const { bearerToken } = JSON.parse(fs.readFileSync(credentialsFile))
      const evaluation = await fetch(coreBaseUrl + '/v1/life/evaluate', {
        method: 'POST', headers: { 'content-type': 'application/json', authorization: 'Bearer ' + bearerToken },
        body: JSON.stringify({ character_id: 'active', mode: 'context', request_id: 'test-' + close, allow_media: false }),
      })
      assert.equal(evaluation.status, 200)
      const contextBody = await evaluation.json()
      assert.equal(contextBody.reason, 'life_simulation_removed')
      assert.equal(contextBody.prompt_context, '')
      assert.equal(contextBody.should_send_image, false)
      if (close === 'cleanup') await checkPaymentDialog(studioUrl, dir)
      const exited = once(child, 'exit')
      if (close === 'cleanup') plugin.cleanup()
      else child.stdin.end()
      assert.deepEqual(await exited, [0, null])
    } finally { plugin.cleanup() }
  }
})

test('first launch creates stable private credentials and a shared Studio album', async t => {
  const dir = fs.mkdtempSync(path.join(import.meta.dirname, 'first-run-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  assert.equal(firstRunConfig({ coreBaseUrl: 'https://example.org' }, dir).credentialsFile, undefined)
  assert.equal(firstRunConfig({ authToken: 'configured' }, dir).credentialsFile, undefined)
  const opts = firstRunConfig({}, dir)
  const before = fs.readFileSync(opts.credentialsFile, 'utf8')
  const { assetsRoot, bearerToken, mediaSigningKey } = JSON.parse(before)
  assert.ok(bearerToken.length === 64 && mediaSigningKey.length === 64 && mediaSigningKey !== bearerToken)
  const settings = JSON.parse(fs.readFileSync(path.join(dir, 'state', '.local_settings.json')))
  assert.equal(settings.library_paths.target_assets_dir, assetsRoot)
  const manifest = path.join(assetsRoot, 'manifest.json')
  fs.writeFileSync(manifest, '{"items":[{"id":"keep"}]}')
  firstRunConfig({}, dir)
  assert.ok(fs.readFileSync(opts.credentialsFile, 'utf8') === before)
  assert.equal(JSON.parse(fs.readFileSync(manifest)).items[0].id, 'keep')
})

test('first launch seeds packaged sample assets only into an empty gallery', t => {
  const dir = fs.mkdtempSync(path.join(import.meta.dirname, 'first-run-samples-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  const sampleDir = path.join(dir, 'sample-assets')
  fs.mkdirSync(path.join(sampleDir, 'home', 'day', 'casual'), { recursive: true })
  fs.writeFileSync(path.join(sampleDir, 'manifest.json'), JSON.stringify({
    version: '1.0',
    items: [{
      id: 'sample',
      rel_path: 'home/day/casual/desk.png',
      media_type: 'image',
      room: 'home',
      time_slot: 'day',
      outfit: 'casual',
      scene_tag: 'desk',
    }],
  }))
  fs.writeFileSync(path.join(sampleDir, 'home', 'day', 'casual', 'desk.png'), 'sample')
  fs.writeFileSync(path.join(sampleDir, '.gitkeep'), '')

  const root = path.join(dir, 'user-home')
  const opts = firstRunConfig({}, root, sampleDir)
  const { assetsRoot } = JSON.parse(fs.readFileSync(opts.credentialsFile, 'utf8'))
  const manifest = path.join(assetsRoot, 'manifest.json')
  assert.equal(JSON.parse(fs.readFileSync(manifest, 'utf8')).items[0].id, 'sample')
  assert.equal(fs.readFileSync(path.join(assetsRoot, 'home', 'day', 'casual', 'desk.png'), 'utf8'), 'sample')
  assert.equal(fs.existsSync(path.join(assetsRoot, '.gitkeep')), false)

  // An existing, non-empty gallery is never replaced by the packaged samples.
  fs.writeFileSync(manifest, '{"items":[{"id":"keep"}]}')
  fs.writeFileSync(path.join(assetsRoot, 'home', 'day', 'casual', 'desk.png'), 'user')
  firstRunConfig({}, root, sampleDir)
  assert.equal(JSON.parse(fs.readFileSync(manifest, 'utf8')).items[0].id, 'keep')
  assert.equal(fs.readFileSync(path.join(assetsRoot, 'home', 'day', 'casual', 'desk.png'), 'utf8'), 'user')

  // A previous default install may have created an empty manifest before samples were shipped.
  const upgradeRoot = path.join(dir, 'upgrade-home')
  fs.mkdirSync(path.join(upgradeRoot, 'assets'), { recursive: true })
  fs.writeFileSync(path.join(upgradeRoot, 'assets', 'manifest.json'), '{"version":"1.0","items":[]}')
  const upgraded = firstRunConfig({}, upgradeRoot, sampleDir)
  const upgradedRoot = JSON.parse(fs.readFileSync(upgraded.credentialsFile, 'utf8')).assetsRoot
  assert.equal(JSON.parse(fs.readFileSync(path.join(upgradedRoot, 'manifest.json'), 'utf8')).items[0].id, 'sample')
})

// Exercise the actual embedded payment code against the Go API. Only estimates
// are allowed here, and the dialog is cancelled before any job is submitted.
async function checkPaymentDialog(origin, dir) {
  const source = await (await fetch(origin + '/static/app.js')).text()
  const html = await (await fetch(origin)).text()
  const presets = await (await fetch(origin + '/api/presets')).json()
  const recipe = presets.presets.find(item => item.id === 'fullbody_transparent')
  const ref = path.join(dir, 'ref.png')
  // A 32 × 32 PNG keeps the payment test independent of the starter album.
  fs.writeFileSync(ref, Buffer.from('iVBORw0KGgoAAAANSUhEUgAAACAAAAAgCAIAAAD8GO2jAAAAK0lEQVR42u3NQQEAQAQAMK6RLMKofyX4bQWW1ROXXhwTCAQCgUAgEAgEWz5yBwE7SEwQywAAAABJRU5ErkJggg==', 'base64'))
  let lines
  const elements = {
    paymentDialog: {
      addEventListener(event, fn) { assert.equal(event, 'close'); this.close = fn },
      showModal() { this.close() },
    },
    paymentAmount: {}, paymentAction: {},
    paymentShots: { replaceChildren(...items) { lines = items }, classList: { toggle() {} } },
  }
  for (const id of Object.keys(elements)) assert.ok(html.includes('id="' + id + '"'))
  const ui = {
    document: { getElementById: id => elements[id], createElement: () => ({}) },
    fetch(route, options) {
      assert.equal(route, '/api/studio/estimate')
      return fetch(origin + route, options)
    },
  }
  ui.window = ui
  vm.runInNewContext(source.replace('  await init();', '  globalThis.confirmPaidJob = confirmPaidJob;'), ui)
  const result = await ui.confirmPaidJob({
    mode: 'single', preset_id: recipe.id, size: recipe.size, transparent: recipe.transparent,
    model: recipe.model, shot_id: 'shot_11', prompt: recipe.prompt_template,
    ref_images: [ref, ref], use_builtin_style_anchor: true,
  })
  assert.equal(result, null)
  assert.equal(elements.paymentAmount.textContent, '¥0.28')
  assert.match(lines[0].textContent, /shot_11[.]png/)
}
