/**
 * Automated offline verification & v1-r2 loopback HTTP Mock integration tests
 * for @local/dsh-feiyu-virtual-life.
 *
 * FIX-01A/01B note: legacy v1 evaluate/render/preset-injection/automatic-fallback tests
 * and their mock `/v1/life/evaluate` life-state response were removed together with
 * those retired entries. Replacement counterexamples live in fix01a-*.test.js
 * (session-bound tools, legacy preset inert, no automatic photo entry) and the Go
 * visual-only regression tests for BUG-01～08.
 *
 * Verifies BOTH:
 * 1. DSH app.asar runtime invariants (dsh-session, dsh-client-ui-chat, dsh-llm-deepseek)
 * 2. Exact Feiyu Core HTTP API v1 (contract revision v1-r2) wire protocol over real 127.0.0.1 HTTP.
 */
import assert from 'node:assert/strict'
import fs from 'node:fs'
import http from 'node:http'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'

import {
  CONTRACT_REVISION,
  CONTRACT_SHA256,
  CONTRACT_STATUS,
  DEFAULT_CORE_BASE_URL,
  MockCoreClient,
  mountFeiyuPlugin,
  resolveSignedMediaUrl,
  sanitizeAssistantImageMarkdown,
  sanitizeMessagesForModel,
} from '../index.js'
import { resolvePluginConfig } from '../src/plugin.js'

class MockCordisContext {
  constructor() {
    this.listeners = new Map()
    this.cleanups = []
    this.logs = { info: [], warn: [] }
    this.logger = {
      info: (m) => this.logs.info.push(m),
      warn: (m) => this.logs.warn.push(m),
    }
  }

  on(event, fn) {
    if (!this.listeners.has(event)) this.listeners.set(event, [])
    this.listeners.get(event).push(fn)
    return () => {
      const list = this.listeners.get(event)
      if (!list) return
      const idx = list.indexOf(fn)
      if (idx >= 0) list.splice(idx, 1)
    }
  }

  effect(fn) {
    const dispose = fn()
    if (typeof dispose === 'function') this.cleanups.push(dispose)
    return dispose
  }

  disposeAll() {
    while (this.cleanups.length > 0) this.cleanups.pop()()
  }

  async runPreStep(payload) {
    const fns = [...(this.listeners.get('agent/pre-step') ?? [])]
    const baseDecision = { kind: 'enter', messages: [...payload.messages] }
    let idx = 0
    const next = async () => {
      if (idx >= fns.length) return baseDecision
      return await fns[idx++](payload, next)
    }
    return await next()
  }

  async runTurnStopping(payload) {
    for (const fn of [...(this.listeners.get('agent/turn-stopping') ?? [])]) {
      await fn(payload)
    }
  }

  async emit(event, payload) {
    for (const fn of [...(this.listeners.get(event) ?? [])]) {
      await fn(payload)
    }
  }
}

test('0. Contract metadata matches frozen v1-r2 revision, default port 7866, and relative URL joining', () => {
  assert.equal(CONTRACT_STATUS, 'ALIGNED_WITH_V1_R2')
  assert.equal(CONTRACT_REVISION, 'v1-r2')
  assert.equal(CONTRACT_SHA256, 'dc91ef89d1c778551c69889a306b947bd491bffdd97ad4732935ab61b95d988b')
  assert.equal(DEFAULT_CORE_BASE_URL, 'http://127.0.0.1:7866')
  assert.equal(
    resolveSignedMediaUrl('/v1/characters/demo/owners/o1/media/item%201?sig=abc&exp=123', 'http://127.0.0.1:7866'),
    'http://127.0.0.1:7866/v1/characters/demo/owners/o1/media/item%201?sig=abc&exp=123',
  )
})

test('8. Settings webServer routes answer JSON through the host `handler` key', async () => {
  const ctx = new MockCordisContext()
  const routes = new Map()
  ctx.webServer = {
    register(spec) {
      routes.set(spec.path, spec)
      return () => routes.delete(spec.path)
    },
  }
  const core = new MockCoreClient()
  mountFeiyuPlugin(ctx, { coreBaseUrl: 'http://127.0.0.1:7866', mediaMode: 'remote_ephemeral_url' }, { coreClient: core })

  for (const p of ['/api/tokilife/status', '/api/tokilife/toggle', '/api/tokilife/probe']) {
    assert.ok(routes.has(p), p)
    // WebRoute is { kind, path, handler }; a route registered with a `handle` key
    // matches the path but never answers.
    assert.equal(typeof routes.get(p).handler, 'function', `${p} must register a handler`)
    assert.equal(routes.get(p).handle, undefined, `${p} must not use a handle key`)
  }

  const makeRes = () => {
    const state = { statusCode: 0, headers: {}, body: '' }
    return {
      state,
      writeHead(code, headers) {
        state.statusCode = code
        Object.assign(state.headers, headers || {})
      },
      end(chunk) {
        if (chunk !== undefined) state.body += String(chunk)
      },
    }
  }
  const bodyStream = (payload) => ({
    [Symbol.asyncIterator]: async function* () {
      if (payload !== undefined) yield Buffer.from(JSON.stringify(payload))
    },
  })

  const pluginImport = routes.get('/api/tokilife/gallery/plugin')
  assert.equal(pluginImport.auth, 'required')
  const denied = makeRes()
  await pluginImport.handler({ method: 'POST', headers: {
    'content-type': 'application/json', 'sec-fetch-site': 'cross-site',
  } }, denied)
  assert.equal(denied.state.statusCode, 403)

  const statusRes = makeRes()
  await routes.get('/api/tokilife/status').handler({ method: 'GET' }, statusRes)
  assert.equal(statusRes.state.statusCode, 200)
  const status = JSON.parse(statusRes.state.body)
  assert.equal(status.studioUrl, 'http://127.0.0.1:7865')
  assert.equal(status.allowMedia, true)

  const toggleRes = makeRes()
  await routes.get('/api/tokilife/toggle').handler({ method: 'POST', ...bodyStream({ allowMedia: false }) }, toggleRes, { principal: { kind: 'owner' } })
  assert.equal(toggleRes.state.statusCode, 200)
  assert.equal(JSON.parse(toggleRes.state.body).allowMedia, false)

  const wrongMethod = makeRes()
  await routes.get('/api/tokilife/toggle').handler({ method: 'GET', ...bodyStream(undefined) }, wrongMethod)
  assert.equal(wrongMethod.state.statusCode, 405)

  ctx.disposeAll()
  assert.equal(routes.size, 0)
})

test('11. Album service (Core) ensure route reuses external service without spawning', async () => {
  const ctx = new MockCordisContext()
  const routes = new Map()
  ctx.webServer = {
    register(spec) {
      routes.set(spec.path, spec)
      return () => routes.delete(spec.path)
    },
  }
  let spawnCalls = 0
  const mounted = mountFeiyuPlugin(
    ctx,
    { role: 'host', coreBaseUrl: 'http://127.0.0.1:7866', autoStartCore: false },
    {
      coreClient: new MockCoreClient(),
      fetchImpl: async () => ({ ok: true, status: 200 }),
      spawnImpl: () => {
        spawnCalls += 1
        throw new Error('must not spawn when external service is already reachable')
      },
    },
  )

  assert.ok(routes.has('/api/tokilife/core/ensure'))
  const state = { statusCode: 0, body: '' }
  const res = {
    writeHead(code) { state.statusCode = code },
    end(chunk) { state.body += String(chunk ?? '') },
  }
  await routes.get('/api/tokilife/core/ensure').handler({ method: 'POST' }, res, { principal: { kind: 'owner' } })
  assert.equal(state.statusCode, 200)
  const payload = JSON.parse(state.body)
  assert.equal(payload.ok, true)
  assert.equal(payload.started, false)
  assert.equal(payload.reused, true)
  assert.equal(payload.coreHealthy, true)
  assert.equal(spawnCalls, 0)
  mounted.cleanup()
})

test('12. Album service (Core) ensure route spawns silently once, deduplicates concurrent calls, and cleans up on dispose', async () => {
  const ctx = new MockCordisContext()
  const routes = new Map()
  ctx.webServer = {
    register(spec) {
      routes.set(spec.path, spec)
      return () => routes.delete(spec.path)
    },
  }
  let spawned = false
  let spawnCount = 0
  let spawnArgs = null
  let spawnOpts = null
  let killed = false
  const fakeChild = {
    killed: false,
    on() {},
    kill() {
      this.killed = true
      killed = true
    },
  }

  const mounted = mountFeiyuPlugin(
    ctx,
    { role: 'host', coreBaseUrl: 'http://127.0.0.1:7866', autoStartCore: false,
      tokilifePath: process.execPath, coreConfigPath: import.meta.filename },
    {
      coreClient: new MockCoreClient(),
      corePollIntervalMs: 10,
      coreStartTimeoutMs: 500,
      fetchImpl: async () => {
        if (!spawned) throw new Error('ECONNREFUSED')
        return { ok: true, status: 200 }
      },
      spawnImpl: (_exe, args, opts) => {
        spawnCount += 1
        spawned = true
        spawnArgs = args
        spawnOpts = opts
        return fakeChild
      },
    },
  )

  const callEnsure = async () => {
    const state = { statusCode: 0, body: '' }
    await routes.get('/api/tokilife/core/ensure').handler(
      { method: 'POST' },
      {
        writeHead(code) { state.statusCode = code },
        end(chunk) { state.body += String(chunk ?? '') },
      },
      { principal: { kind: 'owner' } },
    )
    return { statusCode: state.statusCode, data: JSON.parse(state.body) }
  }

  const [r1, r2] = await Promise.all([callEnsure(), callEnsure()])
  assert.equal(spawnCount, 1)
  assert.equal(r1.statusCode, 200)
  assert.equal(r2.statusCode, 200)
  assert.equal(r1.data.started, true)
  assert.equal(r1.data.coreManaged, true)
  assert.equal(spawnOpts.windowsHide, true)
  assert.deepEqual(spawnOpts.stdio, ['pipe', 'ignore', 'pipe'])
  assert.equal(spawnArgs[0], 'serve')
  assert.ok(spawnArgs.includes('7866') && spawnArgs.includes('7865') && spawnArgs.includes('--watch-stdin'))

  mounted.cleanup()
  assert.equal(killed, true)
})

test('13. Album service (Core) ensure route refuses auto-start for non-localhost URLs', async () => {
  const ctx = new MockCordisContext()
  const routes = new Map()
  ctx.webServer = {
    register(spec) {
      routes.set(spec.path, spec)
      return () => routes.delete(spec.path)
    },
  }
  const mounted = mountFeiyuPlugin(
    ctx,
    { role: 'host', coreBaseUrl: 'http://192.168.1.99:7866', autoStartCore: false },
    {
      coreClient: new MockCoreClient(),
      fetchImpl: async () => { throw new Error('unreachable') },
    },
  )
  const state = { statusCode: 0, body: '' }
  await routes.get('/api/tokilife/core/ensure').handler(
    { method: 'POST' },
    {
      writeHead(code) { state.statusCode = code },
      end(chunk) { state.body += String(chunk ?? '') },
    },
    { principal: { kind: 'owner' } },
  )
  assert.equal(state.statusCode, 400)
  const payload = JSON.parse(state.body)
  assert.equal(payload.ok, false)
  assert.match(payload.error, /本机 HTTP/)
  mounted.cleanup()
})

test('14. sanitizeAssistantImageMarkdown & sanitizeMessagesForModel strip image paths safely', () => {
  const raw = [
    '看书看得挺上头。',
    '![\u2063\u2060\u2063她在书桌旁借着台灯翻看绿皮书。](C:/sample-workspace/tokilife-sandbox/assets/home/evening/12_home_casual/reading_main.png)',
    '![照片](<E:/My Photos/a (1).png>)',
    '![露娜串门](http://127.0.0.1:7866/v1/characters/dafeyu/owners/local-owner/media/item1?delivery_id=d1&sig=abc)',
    '```md',
    '![示例代码](E:/demo/keep_in_code_block.png)',
    '```',
  ].join('\n')

  const cleaned = sanitizeAssistantImageMarkdown(raw)
  assert.ok(!cleaned.includes('reading_main.png'))
  assert.ok(!cleaned.includes('a (1).png'))
  assert.ok(!cleaned.includes('delivery_id=d1'))
  assert.ok(!cleaned.includes('\u2063'))
  assert.ok(cleaned.includes('[已附照片：她在书桌旁借着台灯翻看绿皮书。]'))
  assert.ok(cleaned.includes('[已附照片]'))
  assert.ok(cleaned.includes('[已附照片：露娜串门]'))
  assert.ok(cleaned.includes('![示例代码](E:/demo/keep_in_code_block.png)'))

  const userMsg = Object.freeze({
    id: 'u1',
    role: 'user',
    content: Object.freeze([Object.freeze({ type: 'text', text: '![用户贴图](E:/user/pic.png)' })]),
  })
  const assistantMsg = Object.freeze({
    id: 'a1',
    role: 'assistant',
    content: Object.freeze([
      Object.freeze({
        type: 'text',
        text: '![她在书桌旁借着台灯翻看绿皮书。](C:/sample-workspace/assets/reading_main.png)',
      }),
    ]),
  })
  const input = Object.freeze([userMsg, assistantMsg])
  const output = sanitizeMessagesForModel(input)

  assert.notEqual(output, input)
  assert.equal(output[0], userMsg)
  assert.equal(output[0].content[0].text, '![用户贴图](E:/user/pic.png)')
  assert.equal(output[1].content[0].text, '[已附照片：她在书桌旁借着台灯翻看绿皮书。]')
  assert.equal(assistantMsg.content[0].text, '![她在书桌旁借着台灯翻看绿皮书。](C:/sample-workspace/assets/reading_main.png)')
})

test('18. sanitizeAssistantImageMarkdown handles balanced parentheses and optional titles cleanly', () => {
  const raw = [
    '看看客厅 ![客厅](E:/assets/photo (1).png) 还有嵌套 ![书桌](E:/dir (a)/shot (1) (2).webp)',
    '带双引号标题 ![阳台](https://example.com/balcony.png "傍晚阳台")',
    "带尖括号和单引号标题 ![卧室](<E:/My Photos/bed (night).jpg> '深夜台灯')",
    '普通链接保留 ![文档](https://example.com/readme.html)',
  ].join('\n')

  const cleaned = sanitizeAssistantImageMarkdown(raw)
  assert.ok(!cleaned.includes('photo (1).png'))
  assert.ok(!cleaned.includes(').png'))
  assert.ok(!cleaned.includes('.png)'))
  assert.ok(!cleaned.includes('shot (1) (2).webp'))
  assert.ok(!cleaned.includes('balcony.png'))
  assert.ok(!cleaned.includes('bed (night).jpg'))
  assert.ok(cleaned.includes('看看客厅 [已附照片：客厅] 还有嵌套 [已附照片：书桌]'))
  assert.ok(cleaned.includes('带双引号标题 [已附照片：阳台]'))
  assert.ok(cleaned.includes('带尖括号和单引号标题 [已附照片：卧室]'))
  assert.ok(cleaned.includes('普通链接保留 ![文档](https://example.com/readme.html)'))
})

test('20. resolvePluginConfig automatically includes sibling state/generated in allowedAssetRoots', () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-genroot-'))
  try {
    const assetsDir = path.join(tmpDir, 'assets')
    const genDir = path.join(tmpDir, 'state', 'generated')
    fs.mkdirSync(assetsDir, { recursive: true })
    fs.mkdirSync(genDir, { recursive: true })
    const credsPath = path.join(tmpDir, 'credentials.sandbox.json')
    fs.writeFileSync(credsPath, JSON.stringify({ assetsRoot: assetsDir, characterId: 'dafeyu' }), 'utf8')

    const cfg = resolvePluginConfig({ credentialsFile: credsPath, allowedAssetRoots: [assetsDir] })
    const normalized = cfg.allowedAssetRoots.map(r => path.resolve(r).toLowerCase())
    assert.ok(normalized.includes(path.resolve(assetsDir).toLowerCase()))
    assert.ok(normalized.includes(path.resolve(genDir).toLowerCase()))
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true })
  }
})

test('21. DSH /api/tokilife/character/active proxies active character switch to Core', async () => {
  const routes = new Map()
  const ctx = new MockCordisContext()
  ctx.webServer = {
    register(spec) {
      routes.set(spec.path, spec)
      return () => routes.delete(spec.path)
    },
  }
  const server = http.createServer((req, res) => {
    if (req.url === '/v1/characters/active' && req.method === 'POST') {
      let raw = ''
      req.on('data', c => { raw += c })
      req.on('end', () => {
        const parsed = JSON.parse(raw || '{}')
        res.writeHead(200, { 'content-type': 'application/json' })
        res.end(JSON.stringify({
          ok: true,
          active_character_id: parsed.character_id,
          characters: [{ id: parsed.character_id, name: parsed.character_id, active: true, total_assets: 0 }],
        }))
      })
      return
    }
    res.writeHead(404)
    res.end()
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const port = server.address().port
  const mounted = mountFeiyuPlugin(ctx, {
    role: 'host',
    coreBaseUrl: `http://127.0.0.1:${port}`,
    authToken: 'test-tok',
    autoStartCore: false,
  })
  try {
    const route = routes.get('/api/tokilife/character/active')
    assert.ok(route, 'expected /api/tokilife/character/active route to be registered')
    const chunks = []
    let statusCode = 0
    const fakeReq = Object.assign(
      (async function* () { yield Buffer.from(JSON.stringify({ character_id: 'oc_mint' })) })(),
      { method: 'POST', headers: { 'content-type': 'application/json' } },
    )
    const fakeRes = {
      writeHead(code) { statusCode = code },
      end(body) { chunks.push(body) },
    }
    await route.handler(fakeReq, fakeRes, { principal: { kind: 'owner' } })
    assert.equal(statusCode, 200)
    const payload = JSON.parse(chunks.join(''))
    assert.equal(payload.ok, true)
    assert.equal(payload.active_character_id, 'oc_mint')
  } finally {
    mounted.cleanup()
    await new Promise(resolve => server.close(resolve))
  }
})
