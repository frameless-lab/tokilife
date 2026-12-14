/**
 * Automated offline verification & v1-r2 loopback HTTP Mock integration tests
 * for @local/dsh-feiyu-virtual-life.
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
  CoreHttpClient,
  DEFAULT_CORE_BASE_URL,
  DeliveryPhase,
  DeliveryStatus,
  MockCoreClient,
  formatMarkdownImage,
  mountFeiyuPlugin,
  resolveRenderableMedia,
  resolveSignedMediaUrl,
  sanitizeAssistantImageMarkdown,
  sanitizeMessagesForModel,
  shouldAutoFallbackPhoto,
  validateLocalMediaPath,
  validateMediaUrl,
} from '../index.js'
import { resolvePluginConfig } from '../src/plugin.js'

/**
 * Minimal high-fidelity DSH Session harness enforcing real DSH append invariants.
 */
class MockDshSession {
  constructor(id = 'sess-poc-01') {
    this.id = id
    /** @type {Array<{ seq: number, time: number, type: string, data: any, surfaceOp?: any }>} */
    this.events = []
    this.failNextAssistantAppend = false
    this.failNextStepEndAfterAssistant = false
    this._armedStepEndFail = false
  }

  get seq() {
    return this.events.length
  }

  eventAt(seq) {
    return this.events[seq]
  }

  append(type, data, opts = {}) {
    if (type === 'step/end' && this._armedStepEndFail) {
      this._armedStepEndFail = false
      throw new Error('simulated step/end failure after assistant commit')
    }

    if (type === 'assistant/message') {
      if (this.failNextAssistantAppend) {
        this.failNextAssistantAppend = false
        throw new Error('simulated session append failure')
      }
      assert.equal(typeof data?.turn, 'number')
      assert.ok(Number.isSafeInteger(data.turn) && data.turn >= 0)
      assert.equal(typeof data?.step, 'number')
      assert.ok(Number.isSafeInteger(data.step) && data.step >= 0)
      assert.ok(Array.isArray(data?.stream), 'assistant/message requires stream array')
      const msg = data?.message
      assert.ok(msg && typeof msg.id === 'string' && msg.id.length > 0, 'message.id required')
      assert.equal(msg.role, 'assistant')
      assert.ok(Array.isArray(msg.content), 'message.content array required')
      assert.equal(msg.source?.kind, 'model', 'assistant/message requires source.kind === model')
      assert.ok(typeof msg.source?.provider === 'string' && msg.source.provider.length > 0)
      assert.ok(typeof msg.source?.model === 'string' && msg.source.model.length > 0)
      assert.equal(opts?.surfaceOp, 'append', 'assistant/message must use surfaceOp: append')
      for (const block of msg.content) {
        assert.notEqual(block.type, 'image', 'assistant/message must not contain structured image block')
      }
      if (this.failNextStepEndAfterAssistant) {
        this.failNextStepEndAfterAssistant = false
        this._armedStepEndFail = true
      }
    }

    const record = {
      seq: this.events.length,
      time: Date.now(),
      type,
      data,
      ...(opts?.surfaceOp !== undefined ? { surfaceOp: opts.surfaceOp } : {}),
    }
    this.events.push(record)
    return record
  }

  assertBalancedSteps() {
    let openStep = null
    for (const ev of this.events) {
      if (ev.type === 'step/start') {
        assert.equal(openStep, null, `nested step/start without step/end at seq ${ev.seq}`)
        openStep = `${ev.data.turn}:${ev.data.step}`
      } else if (ev.type === 'step/end') {
        assert.equal(openStep, `${ev.data.turn}:${ev.data.step}`, `mismatched step/end at seq ${ev.seq}`)
        openStep = null
      }
    }
    assert.equal(openStep, null, `unclosed step ${openStep}`)
  }

  projectAssistantBubbles() {
    const bubbles = new Map()
    for (const ev of this.events) {
      if (ev.type === 'assistant/message' && ev.surfaceOp === 'append') {
        const key = `${ev.data.turn}:${ev.data.step}`
        bubbles.set(key, ev.data.message.content.map(b => b.text).join(''))
      }
    }
    return bubbles
  }

  serializeForDeepSeek() {
    const wire = []
    for (const ev of this.events) {
      if (ev.type === 'user/message') {
        const prev = wire.at(-1)
        if (prev?.role === 'user') prev.content.push(...ev.data.content)
        else wire.push({ role: 'user', content: [...ev.data.content] })
      } else if (ev.type === 'assistant/message') {
        const prev = wire.at(-1)
        if (prev?.role === 'assistant') prev.content.push(...ev.data.message.content)
        else wire.push({ role: 'assistant', content: [...ev.data.message.content] })
      }
    }
    return wire
  }
}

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

function makeUserMsg(text, kind = 'user') {
  return {
    id: `u-${Math.random().toString(36).slice(2, 8)}`,
    role: 'user',
    content: [{ type: 'text', text }],
    source: { kind },
  }
}

function commitLlmReply(session, { turn, step, text, provider = 'deepseek-official', model = 'deepseek-chat' }) {
  session.append('step/start', { turn, step })
  session.append(
    'assistant/message',
    {
      turn,
      step,
      message: {
        id: `a-${turn}-${step}`,
        role: 'assistant',
        content: [{ type: 'text', text }],
        source: { kind: 'model', provider, model },
      },
      stream: [],
    },
    { surfaceOp: 'append' },
  )
  session.append('step/end', { turn, step })
}

/**
 * Start a strict v1-r2 compliant loopback HTTP server for end-to-end CoreHttpClient + plugin tests.
 */
async function startV1R2MockServer({ validToken = 'test-secret-token', trustedLocalPaths = true, verifiedPath = null } = {}) {
  const recordedRequests = []
  const idempotency = new Map()
  const deliveries = new Map()
  let seq = 0

  const server = http.createServer(async (req, res) => {
    const chunks = []
    for await (const chunk of req) chunks.push(chunk)
    const rawBody = Buffer.concat(chunks).toString('utf8')
    const urlObj = new URL(req.url, 'http://127.0.0.1')
    recordedRequests.push({
      method: req.method,
      path: urlObj.pathname,
      search: urlObj.search,
      auth: req.headers.authorization ?? null,
      body: rawBody,
    })

    const sendJson = (status, payload, extraHeaders = {}) => {
      res.writeHead(status, { 'content-type': 'application/json', ...extraHeaders })
      res.end(JSON.stringify(payload))
    }

    // Signed media endpoint (GET, omits Authorization when signed)
    if (req.method === 'GET' && urlObj.pathname.startsWith('/v1/characters/') && urlObj.pathname.includes('/media/')) {
      const sig = urlObj.searchParams.get('sig')
      const deliveryId = urlObj.searchParams.get('delivery_id')
      const exp = Number(urlObj.searchParams.get('exp') || 0)
      if (sig !== 'valid_sig' || exp < Math.floor(Date.now() / 1000)) {
        res.writeHead(403)
        res.end('forbidden')
        return
      }
      const d = deliveries.get(deliveryId)
      if (!d || d.status === DeliveryStatus.RELEASED || d.status === DeliveryStatus.UNKNOWN) {
        res.writeHead(404)
        res.end('not found')
        return
      }
      res.writeHead(200, { 'content-type': 'image/png' })
      res.end(Buffer.from([0x89, 0x50, 0x4e, 0x47]))
      return
    }

    // All non-media endpoints require Bearer token
    if (req.headers.authorization !== `Bearer ${validToken}`) {
      return sendJson(401, { error: 'unauthorized' })
    }

    if (req.method === 'GET' && urlObj.pathname === '/healthz') {
      return sendJson(200, { ok: true })
    }

    if (req.method === 'POST' && urlObj.pathname === '/v1/life/evaluate') {
      const payload = JSON.parse(rawBody)
      // v1-r2 with the optional scene preferences.
      const allowedKeys = new Set([
        'character_id', 'request_id', 'user_text', 'allow_media', 'include_verified_local_path', 'owner_id',
        'scene_hint', 'outfit_hint', 'prefer_gif',
      ])
      for (const k of Object.keys(payload)) {
        if (!allowedKeys.has(k)) {
          return sendJson(400, { error: `unexpected_field:${k}` })
        }
      }
      if (payload.include_verified_local_path && !trustedLocalPaths) {
        return sendJson(403, { error: 'local_path_not_authorized' })
      }
      const key = `${payload.character_id}:owner_1:${payload.request_id}`
      const fp = JSON.stringify({
        user_text: payload.user_text ?? '',
        allow_media: payload.allow_media ?? true,
        include_verified_local_path: payload.include_verified_local_path ?? false,
        owner_id: payload.owner_id ?? null,
        scene_hint: payload.scene_hint ?? null,
        outfit_hint: payload.outfit_hint ?? null,
        prefer_gif: payload.prefer_gif ?? false,
      })
      if (idempotency.has(key)) {
        const hit = idempotency.get(key)
        if (hit.fp !== fp) return sendJson(409, { error: 'idempotency_conflict' })
        return sendJson(200, hit.body, { 'Idempotency-Replayed': 'true' })
      }

      let blocking = null
      for (const d of deliveries.values()) {
        if (d.character_id === payload.character_id
          && (d.status === DeliveryStatus.RESERVED || d.status === DeliveryStatus.UNKNOWN)) {
          blocking = d.delivery_id
          break
        }
      }

      const canReserve = (payload.allow_media ?? true) && !blocking
      const deliveryId = canReserve ? `dlv_${++seq}` : null
      const exp = Math.floor(Date.now() / 1000) + 120
      const itemId = canReserve ? 'home_day_sofa_01' : null

      if (deliveryId) {
        deliveries.set(deliveryId, {
          delivery_id: deliveryId,
          character_id: payload.character_id,
          request_id: payload.request_id,
          item_id: itemId,
          status: DeliveryStatus.RESERVED,
          updated_at: new Date().toISOString(),
        })
      }

      const respBody = {
        ok: true,
        room: 'home',
        time_slot: 'day',
        daily_outfit: 'casual_home',
        activity: '午后在沙发看书',
        active_event: null,
        scene_tag: 'sofa',
        item_id: itemId,
        media_type: canReserve ? 'image' : null,
        is_sticky: false,
        message: canReserve ? '已预留' : '无新预留',
        prompt_context: '[当前生活状态] 午后在客厅沙发看书。',
        should_send_image: canReserve,
        delivery_id: deliveryId,
        media_url: canReserve
          ? `/v1/characters/${encodeURIComponent(payload.character_id)}/owners/owner_1/media/${itemId}?delivery_id=${deliveryId}&exp=${exp}&sig=valid_sig`
          : null,
        verified_local_path: canReserve && payload.include_verified_local_path ? verifiedPath : null,
        blocking_delivery_id: blocking,
      }
      idempotency.set(key, { fp, body: respBody })
      return sendJson(200, respBody, { 'Idempotency-Replayed': 'false' })
    }

    const delivMatch = /^\/v1\/deliveries\/([^/]+)(?:\/(confirm|release|unknown))?$/u.exec(urlObj.pathname)
    if (delivMatch) {
      const deliveryId = decodeURIComponent(delivMatch[1])
      const action = delivMatch[2]
      const rec = deliveries.get(deliveryId)
      if (!rec) return sendJson(404, { error: 'delivery_not_found' })

      if (req.method === 'GET' && !action) {
        return sendJson(200, rec)
      }
      if (req.method === 'POST' && action) {
        // Strict v1-r2 check: confirm / release / unknown MUST have NO request body!
        if (rawBody.length > 0) {
          return sendJson(400, { error: 'unexpected_request_body' })
        }
        const target = action === 'confirm'
          ? DeliveryStatus.CONFIRMED
          : action === 'release' ? DeliveryStatus.RELEASED : DeliveryStatus.UNKNOWN
        if (rec.status === target) return sendJson(200, rec)
        if (rec.status === DeliveryStatus.CONFIRMED || rec.status === DeliveryStatus.RELEASED) {
          return sendJson(409, { error: 'terminal_conflict' })
        }
        rec.status = target
        rec.updated_at = new Date().toISOString()
        return sendJson(200, rec)
      }
    }

    return sendJson(404, { error: 'not_found' })
  })

  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const addr = server.address()
  const baseUrl = `http://127.0.0.1:${addr.port}`

  return {
    baseUrl,
    recordedRequests,
    deliveries,
    close: () => new Promise(resolve => server.close(resolve)),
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

test('1. Loopback HTTP Mock (v1-r2): same_machine_local end-to-end with Bearer auth, empty-body confirm, and DeepSeek next-turn merge', async () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'feiyu-v1r2-local-'))
  const imgPath = path.join(tmpDir, 'sofa.png')
  fs.writeFileSync(imgPath, Buffer.from([0x89, 0x50, 0x4e, 0x47]))

  const srv = await startV1R2MockServer({ trustedLocalPaths: true, verifiedPath: imgPath })
  try {
    const client = new CoreHttpClient({ baseUrl: srv.baseUrl, authToken: 'test-secret-token' })
    const health = await client.healthz()
    assert.equal(health.ok, true)

    const ctx = new MockCordisContext()
    const session = new MockDshSession('sess-http-local')
    const agent = { id: session.id, session }
    const mounted = mountFeiyuPlugin(ctx, {
      coreBaseUrl: srv.baseUrl,
      authToken: 'test-secret-token',
      characterId: 'feiyu',
      mediaMode: 'same_machine_local',
      allowedAssetRoots: [tmpDir],
    }, { coreClient: client })

    session.append('turn/start', { turn: 1 })
    const decision = await ctx.runPreStep({
      agent,
      turn: 1,
      step: 1,
      messages: [makeUserMsg('发张自拍')],
      signal: new AbortController().signal,
      modelSelection: { provider: 'deepseek-official', model: 'deepseek-chat' },
    })
    assert.equal(decision.messages.length, 2)
    for (const m of decision.messages) session.append('user/message', m, { surfaceOp: 'append' })

    commitLlmReply(session, { turn: 1, step: 1, text: '刚拍好啦！' })
    await ctx.runTurnStopping({ agent, turn: 1, signal: new AbortController().signal })
    session.append('turn/end', { turn: 1, reason: { kind: 'completed' } })

    // Verify exact Markdown local path persisted (survives Core stop & 120s URL expiry)
    session.assertBalancedSteps()
    const bubbles = session.projectAssistantBubbles()
    assert.equal(bubbles.size, 2)
    assert.equal(bubbles.get('1:1'), '刚拍好啦！')
    assert.match(bubbles.get('1:2'), /^!\[\u2063\u2060\u2063午后在沙发看书\]\(.*sofa\.png\)$/)

    // Verify confirm POST had empty body and transitioned delivery to CONFIRMED
    const confirmReq = srv.recordedRequests.find(r => r.path.endsWith('/confirm'))
    assert.ok(confirmReq)
    assert.equal(confirmReq.body, '')
    assert.equal(mounted.tracker.get(session.id, 1).phase, DeliveryPhase.CONFIRMED)
    assert.equal(srv.deliveries.get('dlv_1').status, DeliveryStatus.CONFIRMED)

    // Next-turn DeepSeek wire format merges consecutive assistant messages cleanly
    session.append('turn/start', { turn: 2 })
    session.append('user/message', makeUserMsg('好看！'), { surfaceOp: 'append' })
    const wire = session.serializeForDeepSeek()
    assert.deepEqual(wire.map(m => m.role), ['user', 'assistant', 'user'])
  } finally {
    await srv.close()
    fs.rmSync(tmpDir, { recursive: true, force: true })
  }
})

test('2. Loopback HTTP Mock (v1-r2): remote_ephemeral_url resolves relative signed URL, probes via GET without Auth header, and confirms', async () => {
  const srv = await startV1R2MockServer({ trustedLocalPaths: false, verifiedPath: null })
  try {
    const client = new CoreHttpClient({ baseUrl: srv.baseUrl, authToken: 'test-secret-token' })
    const ctx = new MockCordisContext()
    const session = new MockDshSession('sess-http-remote')
    const agent = { id: session.id, session }

    mountFeiyuPlugin(ctx, {
      coreBaseUrl: srv.baseUrl,
      authToken: 'test-secret-token',
      characterId: 'demo',
      mediaMode: 'remote_ephemeral_url',
      probeMediaUrlBeforeAppend: true,
    }, { coreClient: client })

    session.append('turn/start', { turn: 1 })
    await ctx.runPreStep({
      agent, turn: 1, step: 1, messages: [makeUserMsg('在干嘛')], signal: new AbortController().signal,
    })
    commitLlmReply(session, { turn: 1, step: 1, text: '在沙发摸鱼～' })
    await ctx.runTurnStopping({ agent, turn: 1, signal: new AbortController().signal })

    // Verify media probe used GET without Authorization header
    const mediaReq = srv.recordedRequests.find(r => r.path.includes('/media/'))
    assert.ok(mediaReq)
    assert.equal(mediaReq.method, 'GET')
    assert.equal(mediaReq.auth, null)

    const bubbles = session.projectAssistantBubbles()
    assert.equal(bubbles.size, 2)
    assert.ok(bubbles.get('1:2').startsWith(`![午后在沙发看书](${srv.baseUrl}/v1/characters/demo/owners/owner_1/media/home_day_sofa_01?`))
    assert.equal(srv.deliveries.get('dlv_1').status, DeliveryStatus.CONFIRMED)
  } finally {
    await srv.close()
  }
})

test('3. v1-r2 strict persistence rule: same_machine_local NEVER silently persists expiring signed media_url when verified_local_path is missing/invalid; calls body-less /release', async () => {
  const srv = await startV1R2MockServer({ trustedLocalPaths: true, verifiedPath: null })
  try {
    const client = new CoreHttpClient({ baseUrl: srv.baseUrl, authToken: 'test-secret-token' })
    const ctx = new MockCordisContext()
    const session = new MockDshSession('sess-no-leak-url')
    const agent = { id: session.id, session }

    const mounted = mountFeiyuPlugin(ctx, {
      coreBaseUrl: srv.baseUrl,
      authToken: 'test-secret-token',
      characterId: 'demo',
      mediaMode: 'same_machine_local',
      allowedAssetRoots: [os.tmpdir()],
    }, { coreClient: client })

    session.append('turn/start', { turn: 1 })
    await ctx.runPreStep({
      agent, turn: 1, step: 1, messages: [makeUserMsg('看看你')], signal: new AbortController().signal,
    })
    commitLlmReply(session, { turn: 1, step: 1, text: '今天在家里休息～' })
    await ctx.runTurnStopping({ agent, turn: 1, signal: new AbortController().signal })

    assert.equal(session.projectAssistantBubbles().size, 1, 'must NOT write expiring signed URL into persistent history')
    assert.equal(mounted.tracker.get(session.id, 1).phase, DeliveryPhase.RELEASED)
    const releaseReq = srv.recordedRequests.find(r => r.path.endsWith('/release'))
    assert.ok(releaseReq)
    assert.equal(releaseReq.body, '')
    assert.equal(srv.deliveries.get('dlv_1').status, DeliveryStatus.RELEASED)
  } finally {
    await srv.close()
  }
})

test('4. v1-r2 Idempotency-Replayed: true NEVER authorizes re-sending media; blocking_delivery_id blocks new reservation cleanly', async () => {
  const srv = await startV1R2MockServer({ trustedLocalPaths: false })
  try {
    const client = new CoreHttpClient({ baseUrl: srv.baseUrl, authToken: 'test-secret-token' })

    // Prime request_id directly on Core so the plugin receives `Idempotency-Replayed: true`
    const first = await client.evaluate({
      characterId: 'demo',
      requestId: 'dsh:sess-replay:turn:1',
      userText: '发张自拍',
      allowMedia: true,
      includeVerifiedLocalPath: false,
    })
    assert.equal(first.replayed, false)
    assert.equal(first.deliveryId, 'dlv_1')

    const ctx = new MockCordisContext()
    const session = new MockDshSession('sess-replay')
    const agent = { id: session.id, session }
    mountFeiyuPlugin(ctx, {
      coreBaseUrl: srv.baseUrl,
      authToken: 'test-secret-token',
      characterId: 'demo',
      mediaMode: 'remote_ephemeral_url',
    }, { coreClient: client })

    session.append('turn/start', { turn: 1 })
    await ctx.runPreStep({
      agent, turn: 1, step: 1, messages: [makeUserMsg('发张自拍')], signal: new AbortController().signal,
    })
    commitLlmReply(session, { turn: 1, step: 1, text: '刚才发过啦' })
    await ctx.runTurnStopping({ agent, turn: 1, signal: new AbortController().signal })

    // Replayed response must NOT append image or confirm delivery
    assert.equal(session.projectAssistantBubbles().size, 1)
    assert.equal(srv.deliveries.get('dlv_1').status, DeliveryStatus.RESERVED)
    assert.ok(srv.recordedRequests.some(r => r.method === 'GET' && r.path === '/v1/deliveries/dlv_1'))

    // Turn 2 while dlv_1 is still RESERVED -> Core returns blocking_delivery_id: 'dlv_1'
    session.append('turn/start', { turn: 2 })
    await ctx.runPreStep({
      agent, turn: 2, step: 1, messages: [makeUserMsg('再来一张')], signal: new AbortController().signal,
    })
    commitLlmReply(session, { turn: 2, step: 1, text: '等一下哦' })
    await ctx.runTurnStopping({ agent, turn: 2, signal: new AbortController().signal })
    assert.equal(session.projectAssistantBubbles().size, 2)
  } finally {
    await srv.close()
  }
})

test('5. v1-r2 /unknown endpoint: uncertain append outcome calls body-less POST /v1/deliveries/{id}/unknown and never retries', async () => {
  const srv = await startV1R2MockServer({ trustedLocalPaths: false })
  try {
    const client = new CoreHttpClient({ baseUrl: srv.baseUrl, authToken: 'test-secret-token' })
    const ctx = new MockCordisContext()
    const session = new MockDshSession('sess-unknown')
    const agent = { id: session.id, session }

    const mounted = mountFeiyuPlugin(ctx, {
      coreBaseUrl: srv.baseUrl,
      authToken: 'test-secret-token',
      characterId: 'demo',
      mediaMode: 'remote_ephemeral_url',
    }, { coreClient: client })

    session.append('turn/start', { turn: 1 })
    await ctx.runPreStep({
      agent, turn: 1, step: 1, messages: [makeUserMsg('看看你')], signal: new AbortController().signal,
    })
    commitLlmReply(session, { turn: 1, step: 1, text: '来啦' })

    // Simulate assistant/message succeeding, then step/end failing -> outcome is uncertain!
    session.failNextStepEndAfterAssistant = true
    await ctx.runTurnStopping({ agent, turn: 1, signal: new AbortController().signal })

    const unknownReq = srv.recordedRequests.find(r => r.path.endsWith('/unknown'))
    assert.ok(unknownReq)
    assert.equal(unknownReq.body, '')
    assert.equal(srv.deliveries.get('dlv_1').status, DeliveryStatus.UNKNOWN)
    assert.equal(mounted.tracker.get(session.id, 1).phase, DeliveryPhase.UNCERTAIN)

    // Calling turn-stopping again must NOT retry append
    await ctx.runTurnStopping({ agent, turn: 1, signal: new AbortController().signal })
    assert.equal(srv.recordedRequests.filter(r => r.path.endsWith('/unknown')).length, 1)
  } finally {
    await srv.close()
  }
})

test('HTTP evaluate forwards hints and omits unspecified preferences', async () => {
  const srv = await startV1R2MockServer({ trustedLocalPaths: false })
  try {
    const client = new CoreHttpClient({ baseUrl: srv.baseUrl, authToken: 'test-secret-token' })
    const args = { characterId: 'feiyu', userText: '看看你', allowMedia: false }
    const hints = { scene_hint: 'desk', outfit_hint: 'blue', occasion: 'outing', prefer_gif: true }
    await client.evaluate({ ...args, requestId: 'old' })
    await client.evaluate({ ...args, requestId: 'new', ...hints })
    const [old, current] = srv.recordedRequests.map(r => JSON.parse(r.body))
    for (const [key, value] of Object.entries(hints)) {
      assert.equal(Object.hasOwn(old, key), false)
      assert.equal(current[key], value)
    }
  } finally {
    await srv.close()
  }
})

async function renderTurn(options = {}) {
  const ctx = new MockCordisContext()
  let tool
  ctx.tools = { register(spec) { tool = spec; return () => {} } }
  const core = new MockCoreClient(options)
  const session = new MockDshSession('sess-render')
  const agent = { id: session.id, session }
  const { tracker } = mountFeiyuPlugin(
    ctx,
    { mediaMode: 'remote_ephemeral_url', ...(options.mount || {}) },
    { coreClient: core },
  )
  const signal = new AbortController().signal
  const injectContext = options.mount?.injectContext !== false
  session.append('turn/start', { turn: 1 })
  const decision = await ctx.runPreStep({ agent, turn: 1, step: 1, messages: [makeUserMsg('看看你')], signal })
  assert.equal(tool.name, 'tokilife_render_scene')
  // Tool mode still injects the life state, through a context-only probe that must
  // not reserve a delivery; `injectContext: false` (compat mode) skips it entirely.
  const probeCalls = core.calls.filter(c => c.method === 'evaluate')
  if (injectContext) {
    assert.equal(probeCalls.length, 1)
    assert.match(String(probeCalls[0].args.requestId), /:ctx$/)
    assert.equal(probeCalls[0].args.allowMedia, false)
    assert.equal(decision.messages.length, 2)
  } else {
    assert.equal(probeCalls.length, 0)
    assert.equal(decision.messages.length, 1)
  }
  const invoke = (args = {}) => tool.execute(args, { agent, signal })
  const calls = method => core.calls.filter(c => c.method === method)
  async function finish(images, text = '刚坐下呢') {
    commitLlmReply(session, { turn: 1, step: 1, text })
    await ctx.runTurnStopping({ agent, turn: 1, signal })
    await ctx.runTurnStopping({ agent, turn: 1, signal })
    assert.equal(calls('evaluate').length, (injectContext ? 1 : 0) + 1)
    assert.equal(session.projectAssistantBubbles().size, 1 + images)
    assert.equal(calls('confirmDelivery').length, images)
    session.assertBalancedSteps()
  }
  return { invoke, finish, calls, entry: tracker.get(session.id, 1), core, session, ctx, agent, signal }
}

test('host_file filters only the model’s album image before streaming and saving a reserved photo reply', async t => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-go-stream-'))
  t.after(() => fs.rmSync(root, { recursive: true, force: true }))
  const file = path.join(root, 'actual.png')
  fs.writeFileSync(file, Buffer.from([0x89, 0x50, 0x4e, 0x47]))
  const { invoke, finish, session, ctx, signal } = await renderTurn({
    mount: { mediaMode: 'host_file', allowedAssetRoots: [root], injectContext: false },
    evaluateHandler: () => ({ ok: true, should_send_image: true, delivery_id: 'dlv_stream', verified_local_path: file }),
  })
  const target = path.join(root, 'invented.png').replaceAll('\\', '/')
  const image = `![\u2063\u2060\u2063坏图](<${target}>)`
  const markdownCode = `示例：\`${image}\`\n\`\`\`md\n${image}\n\`\`\``
  const otherImage = '![其他插件的图片](https://example.test/other.png)'
  const after = `\n${otherImage}\n${markdownCode}`
  const text = '给你看看。\n' + image + after
  const reason = { type: 'reasoning-delta', index: 1, text: 'reasoning' }
  const chunks = [
    { type: 'text-delta', index: 0, text: '给你看看。\n!' },
    { type: 'text-delta', index: 0, text: image.slice(1, -1) },
    reason,
    { type: 'text-delta', index: 0, text: ')' + after },
    { type: 'block-end', index: 0, block: { type: 'text', text } },
    { type: 'finish', reason: 'stop' },
  ]
  async function* source() { yield* chunks }
  const [filter] = ctx.listeners.get('llm/stream')
  const request = { sessionId: session.id, signal }
  const pending = filter(request, source)
  assert.deepEqual(await Array.fromAsync(pending), chunks)
  await invoke()
  assert.deepEqual(await Array.fromAsync(filter({ ...request, sessionId: 'unrelated' }, source)), chunks)
  assert.deepEqual(await Array.fromAsync(filter({ ...request, purpose: 'title' }, source)), chunks)
  const result = await Array.fromAsync(filter(request, source))
  assert.equal(result[0].text, '给你看看。\n')
  assert.ok(result.includes(reason))
  const expected = '给你看看。\n' + after
  assert.equal(result.filter(chunk => chunk.type === 'text-delta').map(chunk => chunk.text).join(''), expected)
  assert.equal(result.find(chunk => chunk.type === 'block-end').block.text, expected)
  await finish(1, expected)
  assert.match(session.projectAssistantBubbles().get('1:2'), /actual\.png/u)
})

test('DSH Go uses the verified host file even when Core returns both loopback URLs', async t => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-go-'))
  t.after(() => fs.rmSync(root, { recursive: true, force: true }))
  const file = path.join(root, '睡前 (1).png')
  fs.writeFileSync(file, Buffer.from([0x89, 0x50, 0x4e, 0x47]))
  const credentialsFile = path.join(root, 'credentials.json')
  fs.writeFileSync(credentialsFile, JSON.stringify({ assetsRoot: root, mediaMode: 'host_file' }))
  assert.equal(resolvePluginConfig({ credentialsFile, mediaMode: 'remote_ephemeral_url' }).mediaMode, 'remote_ephemeral_url')
  const { invoke, calls, finish, session, ctx, agent } = await renderTurn({
    mount: { mediaMode: 'same_machine_local', credentialsFile, injectContext: false },
    evaluateHandler: () => ({
      ok: true, should_send_image: true, delivery_id: 'dlv_host', activity: '晚安',
      verified_local_path: file, opaque_media_url: '/v1/media/' + 'a'.repeat(32),
      media_url: '/v1/characters/demo/owners/o1/media/sleep?sig=x',
    }),
  })
  assert.doesNotMatch(await invoke(), /\.png|http:/)
  assert.equal(calls('evaluate')[0].args.includeVerifiedLocalPath, true)
  await finish(1)
  const photo = session.projectAssistantBubbles().get('1:2')
  const target = fs.realpathSync(file).replaceAll('\\', '/')
  assert.equal(photo, `![\u2063\u2060\u2063晚安](<${target}>)`)
  const { messages } = await ctx.runPreStep({
    agent, turn: 2, step: 2, signal: new AbortController().signal,
    messages: [{ role: 'assistant', content: photo }, { role: 'assistant', content: photo.slice(0, -1) }],
  })
  assert.deepEqual(messages.map(m => m.content), ['[已附照片：晚安]', '[已附照片]'])
  assert.equal(ctx.logs.warn.length, 1)
  assert.ok(!ctx.logs.warn[0].includes(target))
  assert.equal(session.projectAssistantBubbles().get('1:2'), photo)
})

test('host_file releases a file outside the allowlist without falling back to a URL', async t => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-denied-'))
  t.after(() => fs.rmSync(root, { recursive: true, force: true }))
  const allowed = path.join(root, 'assets')
  fs.mkdirSync(allowed)
  const outside = path.join(root, 'outside.png')
  fs.writeFileSync(outside, Buffer.from([0x89, 0x50, 0x4e, 0x47]))
  const { invoke, finish, calls } = await renderTurn({
    mount: { mediaMode: 'host_file', allowedAssetRoots: [allowed], injectContext: false },
    evaluateHandler: () => ({
      ok: true, should_send_image: true, delivery_id: 'dlv_denied',
      verified_local_path: outside,
      opaque_media_url: '/v1/media/' + 'a'.repeat(32),
      media_url: '/v1/characters/demo/owners/o1/media/sleep?sig=x',
    }),
  })
  await invoke()
  await finish(0)
  assert.equal(calls('releaseDelivery').length, 1)
})

test('host_file withholds an accidental asset path from the context and tool response', async () => {
  const ctx = new MockCordisContext()
  let tool
  ctx.tools = { register(spec) { tool = spec; return () => {} } }
  const file = path.join(os.tmpdir(), 'private.png')
  const core = new MockCoreClient({ evaluateHandler: () => ({
    ok: true, prompt_context: '本次不附图 ' + file, should_send_image: false,
  }) })
  const session = new MockDshSession()
  const agent = { id: session.id, session }
  mountFeiyuPlugin(ctx, { mediaMode: 'host_file', allowedAssetRoots: [os.tmpdir()] }, { coreClient: core })
  const signal = new AbortController().signal
  const messages = [makeUserMsg('看看你')]
  const decision = await ctx.runPreStep({ agent, turn: 1, step: 1, messages, signal })
  assert.deepEqual(decision.messages, messages)
  assert.doesNotMatch(await tool.execute({}, { agent, signal }), /private\.png/)
  assert.equal(ctx.logs.warn.length, 2)
  assert.ok(!JSON.stringify(ctx.logs.warn).includes('private.png'))
})

test('render tool coalesces concurrent requests and confirms one append', async () => {
  const { invoke, finish, calls, entry, core } = await renderTurn()
  const args = { scene_hint: 'sofa', outfit_hint: 'blue', prefer_gif: true }
  const [result, retry] = await Promise.all([invoke(args), invoke()])
  assert.equal(result, retry)
  assert.match(result, /图片已排队/)
  assert.doesNotMatch(result, /https?:|deliv_/)
  assert.equal(entry.handled_by_tool, true)
  const renderCall = calls('evaluate').at(-1)
  for (const [key, value] of Object.entries(args)) assert.equal(renderCall.args[key], value)
  await finish(1)
  assert.equal([...core.deliveries.values()][0].status, DeliveryStatus.CONFIRMED)
})

test('render tool releases an undeliverable image without confirmation', async () => {
  const { invoke, finish, calls } = await renderTurn({ probeHandler: async () => false })
  await invoke()
  await finish(0)
  assert.equal(calls('releaseDelivery').length, 1)
})

test('render tool decline prevents fallback', async () => {
  const prompt = '当前场景已分享 2 张不同的照片，本次不附图。请自然婉拒，不要声称已发图。'
  const { invoke, finish } = await renderTurn({
    evaluateHandler: async () => ({ ok: true, should_send_image: false, prompt_context: prompt }),
  })
  assert.equal(await invoke(), prompt)
  await finish(0)
})

test('ordinary turn still uses fallback with tools installed', async () => {
  const { finish, entry } = await renderTurn()
  await finish(1)
  assert.equal(entry.handled_by_tool, false)
})

test('6. Multi-step tool call turn, hook retry idempotency, and confirm timeout reconciliation', async () => {
  const ctx = new MockCordisContext()
  let confirmCalls = 0
  let statusCalls = 0
  const mockCore = new MockCoreClient({
    confirmHandler: async () => {
      confirmCalls += 1
      return { outcome: 'uncertain', status: null, httpStatus: 504 }
    },
    statusHandler: async () => {
      statusCalls += 1
      return { ok: true, status: DeliveryStatus.RESERVED }
    },
  })
  const session = new MockDshSession('sess-tool-retry')
  const agent = { id: session.id, session }

  const mounted = mountFeiyuPlugin(ctx, {
    coreBaseUrl: DEFAULT_CORE_BASE_URL,
    mediaMode: 'remote_ephemeral_url',
  }, { coreClient: mockCore })

  session.append('turn/start', { turn: 1 })
  await ctx.runPreStep({ agent, turn: 1, step: 1, messages: [makeUserMsg('查完发张照')], signal: new AbortController().signal })
  // Duplicate step=1 retry ignored
  await ctx.runPreStep({ agent, turn: 1, step: 1, messages: [makeUserMsg('查完发张照')], signal: new AbortController().signal })
  commitLlmReply(session, { turn: 1, step: 1, text: '先帮你查一下' })
  // Step 2 after tool call ignored
  const d2 = await ctx.runPreStep({ agent, turn: 1, step: 2, messages: [], signal: new AbortController().signal })
  assert.equal(d2.messages.length, 0)
  commitLlmReply(session, { turn: 1, step: 2, text: '查好啦！' })

  await ctx.runTurnStopping({ agent, turn: 1, signal: new AbortController().signal })
  await ctx.runTurnStopping({ agent, turn: 1, signal: new AbortController().signal })

  assert.equal(mockCore.calls.filter(c => c.method === 'evaluate').length, 1)
  assert.equal(confirmCalls, 1)
  assert.equal(statusCalls, 1)
  session.assertBalancedSteps()
  assert.equal(session.projectAssistantBubbles().size, 3)
  assert.ok(session.projectAssistantBubbles().has('1:3'))
  assert.equal(mounted.tracker.get(session.id, 1).phase, DeliveryPhase.UNCERTAIN)
})

test('7. Fault degradation & security: Core offline/timeout, traversal/extension/origin guard, and disposal cleanup', async () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'feiyu-v1r2-sec-'))
  const allowedDir = path.join(tmpDir, 'allowed')
  const outsideDir = path.join(tmpDir, 'outside')
  fs.mkdirSync(allowedDir, { recursive: true })
  fs.mkdirSync(outsideDir, { recursive: true })

  const validGif = path.join(allowedDir, 'wave.gif')
  const invalidTxt = path.join(allowedDir, 'secret.txt')
  const outsidePng = path.join(outsideDir, 'leak.png')
  fs.writeFileSync(validGif, 'GIF89a')
  fs.writeFileSync(invalidTxt, 'nope')
  fs.writeFileSync(outsidePng, 'PNG')

  try {
    assert.equal(validateMediaUrl('javascript:alert(1)', { coreBaseUrl: DEFAULT_CORE_BASE_URL }).ok, false)
    assert.equal(validateMediaUrl('http://evil.example/a.png', { coreBaseUrl: DEFAULT_CORE_BASE_URL }).ok, false)
    assert.equal(validateMediaUrl('http://127.0.0.1:7866/v1/media/1?sig=ok', { coreBaseUrl: DEFAULT_CORE_BASE_URL }).ok, true)

    assert.equal(validateLocalMediaPath(outsidePng, { allowLocalPath: true, allowedAssetRoots: [allowedDir] }).ok, false)
    assert.equal(validateLocalMediaPath(invalidTxt, { allowLocalPath: true, allowedAssetRoots: [allowedDir] }).ok, false)
    assert.equal(validateLocalMediaPath(path.join(allowedDir, '..', 'outside', 'leak.png'), {
      allowLocalPath: true,
      allowedAssetRoots: [allowedDir],
    }).ok, false)

    const okLocal = await resolveRenderableMedia(
      { verifiedLocalPath: validGif },
      { mediaMode: 'same_machine_local', allowedAssetRoots: [allowedDir] },
    )
    assert.equal(okLocal.ok, true)
    assert.match(formatMarkdownImage(okLocal.target, '挥手动图'), /^!\[挥手动图\]\(.*wave\.gif\)$/)

    // Offline Core fail-open + HTTP timeout fail-open
    const slowClient = new CoreHttpClient({
      baseUrl: DEFAULT_CORE_BASE_URL,
      evaluateTimeoutMs: 60,
      fetchImpl: (_url, opts) => new Promise((_resolve, reject) => {
        opts.signal.addEventListener('abort', () => reject(opts.signal.reason))
      }),
    })
    const timedOut = await slowClient.evaluate({ characterId: 'demo', requestId: 'r-timeout', userText: 'hi' })
    assert.equal(timedOut.httpOk, false)
    assert.equal(timedOut.reason, 'timeout')

    // Disposal releases still-pending reservation & unregisters listeners
    const ctx = new MockCordisContext()
    const mockCore = new MockCoreClient()
    const session = new MockDshSession('sess-dispose')
    const agent = { id: session.id, session }
    mountFeiyuPlugin(ctx, { mediaMode: 'remote_ephemeral_url' }, { coreClient: mockCore })

    session.append('turn/start', { turn: 1 })
    await ctx.runPreStep({ agent, turn: 1, step: 1, messages: [makeUserMsg('在吗')], signal: new AbortController().signal })
    await ctx.emit('agent/disposed', { agent })
    assert.equal(mockCore.calls.filter(c => c.method === 'releaseDelivery').length, 1)

    ctx.disposeAll()
    assert.equal(ctx.listeners.get('agent/pre-step')?.length ?? 0, 0)
    assert.equal(ctx.listeners.get('agent/turn-stopping')?.length ?? 0, 0)
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true })
  }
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
  await routes.get('/api/tokilife/toggle').handler({ method: 'POST', ...bodyStream({ allowMedia: false }) }, toggleRes)
  assert.equal(toggleRes.state.statusCode, 200)
  assert.equal(JSON.parse(toggleRes.state.body).allowMedia, false)

  const wrongMethod = makeRes()
  await routes.get('/api/tokilife/toggle').handler({ method: 'GET', ...bodyStream(undefined) }, wrongMethod)
  assert.equal(wrongMethod.state.statusCode, 405)

  ctx.disposeAll()
  assert.equal(routes.size, 0)
})

test('9. Compat mode: another life plugin owns persona/state, TokiLife renders a photo on demand', async () => {
  // The host already injects life state (dsh-dafeiyu-life and friends), so
  // `injectContext: false` must leave the turn's messages untouched while
  // `tool_only` still appends the picture the model actually asked for.
  const { invoke, finish, calls } = await renderTurn({
    mount: { injectContext: false, appendMode: 'tool_only' },
  })
  assert.equal(calls('evaluate').length, 0)
  const result = await invoke({ scene_hint: 'sofa' })
  assert.match(result, /图片已排队/)
  await finish(1)
})

test('10. `tool_only` without a render call never sends a photo', async () => {
  const ctx = new MockCordisContext()
  ctx.tools = { register(spec) { return () => spec } }
  const core = new MockCoreClient()
  const session = new MockDshSession('sess-tool-only')
  const agent = { id: session.id, session }
  mountFeiyuPlugin(
    ctx,
    { mediaMode: 'remote_ephemeral_url', appendMode: 'tool_only', injectContext: false },
    { coreClient: core },
  )
  const signal = new AbortController().signal
  session.append('turn/start', { turn: 1 })
  const decision = await ctx.runPreStep({ agent, turn: 1, step: 1, messages: [makeUserMsg('在干嘛')], signal })
  assert.equal(decision.messages.length, 1)
  commitLlmReply(session, { turn: 1, step: 1, text: '刚坐下' })
  await ctx.runTurnStopping({ agent, turn: 1, signal })

  assert.equal(core.calls.filter(c => c.method === 'evaluate').length, 0)
  assert.equal(core.calls.filter(c => c.method === 'confirmDelivery').length, 0)
  assert.equal(core.deliveries.size, 0)
  assert.equal(session.projectAssistantBubbles().size, 1)
  session.assertBalancedSteps()
})
test('wardrobe request is text only and mode reaches Core', async () => {
  const { invoke, calls, finish } = await renderTurn({
    mount: { injectContext: false, appendMode: 'tool_only' },
    evaluateHandler: async () => ({ ok: true, should_send_image: false, prompt_context: '本次不附图。可试穿：兔耳' }),
  })
  assert.match(await invoke({ mode: 'wardrobe' }), /兔耳/)
  assert.equal(calls('evaluate')[0].args.mode, 'wardrobe')
  await finish(0)
})

test('named try-on is confirmed once and never sets scene mode', async () => {
  const { invoke, calls, finish } = await renderTurn({
    mount: { injectContext: false, appendMode: 'tool_only' },
    evaluateHandler: async () => ({
      ok: true, mode: 'try_on', should_send_image: true, outfit_id: '17_bunny',
      delivery_id: 'fit1', item_id: 'mirror', media_type: 'image', media_url: '/mirror.png',
      remaining: 1, fatigue_level: 2, prompt_context: '对镜试穿兔耳装。',
    }),
  })
  const result = await invoke({ mode: 'try_on', outfit_hint: '兔耳', scene_hint: 'mirror' })
  assert.match(result, /兔耳装/)
  assert.doesNotMatch(result, /17_bunny|剩余|疲劳/)
  assert.equal(calls('evaluate').at(-1).args.mode, 'try_on')
  assert.equal(calls('evaluate').at(-1).args.outfit_hint, '兔耳')
  await finish(1)
})

test('legacy wardrobe errors stay out of the roleplay', async () => {
  const { invoke, finish } = await renderTurn({
    mount: { injectContext: false, appendMode: 'tool_only' },
    evaluateHandler: async () => ({
      ok: true, mode: 'wear', should_send_image: false, reason: 'outfit_unavailable',
      prompt_context: '本次不附图。outfit_unavailable',
    }),
  })
  const result = await invoke({ mode: 'wear', outfit_hint: '这套' })
  assert.doesNotMatch(result, /outfit_unavailable/)
  assert.match(result, /不承诺/)
  await finish(0)
})

test('try-on refusal keeps the retry timer private', async () => {
  const { invoke, finish } = await renderTurn({
    mount: { injectContext: false, appendMode: 'tool_only' },
    evaluateHandler: async () => ({
      ok: true, mode: 'try_on', should_send_image: false, limit_reached: true,
      retry_after_seconds: 3600, prompt_context: '本次不附图。自然婉拒。',
    }),
  })
  assert.equal(await invoke({ mode: 'try_on' }), '本次不附图。自然婉拒。')
  await finish(0)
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
  await routes.get('/api/tokilife/core/ensure').handler({ method: 'POST' }, res)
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
    '![\u2063\u2060\u2063她在书桌旁借着台灯翻看绿皮书。](T:/Fixtures/tokilife/assets/home/evening/12_home_casual/reading_main.png)',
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
        text: '![她在书桌旁借着台灯翻看绿皮书。](T:/Fixtures/assets/reading_main.png)',
      }),
    ]),
  })
  const input = Object.freeze([userMsg, assistantMsg])
  const output = sanitizeMessagesForModel(input)

  assert.notEqual(output, input)
  assert.equal(output[0], userMsg)
  assert.equal(output[0].content[0].text, '![用户贴图](E:/user/pic.png)')
  assert.equal(output[1].content[0].text, '[已附照片：她在书桌旁借着台灯翻看绿皮书。]')
  assert.equal(assistantMsg.content[0].text, '![她在书桌旁借着台灯翻看绿皮书。](T:/Fixtures/assets/reading_main.png)')
})

test('15. agent/pre-step strips prior assistant image paths on step 1, step 2, and injectContext=false', async () => {
  const ctx = new MockCordisContext()
  const mounted = mountFeiyuPlugin(
    ctx,
    { role: 'preset', injectContext: false, allowMedia: false },
    { coreClient: new MockCoreClient() },
  )

  const priorAssistant = Object.freeze({
    id: 'a-prev',
    role: 'assistant',
    content: Object.freeze([
      Object.freeze({
        type: 'text',
        text: '![她在书桌旁借着台灯翻看绿皮书。](T:/Fixtures/tokilife/assets/home/evening/12_home_casual/reading_main.png)',
      }),
    ]),
  })
  const currentUser = Object.freeze({
    id: 'u-now',
    role: 'user',
    content: Object.freeze([Object.freeze({ type: 'text', text: '晚饭想吃啥' })]),
  })
  const session = new MockDshSession('sess-sanitize-01')
  const agent = { id: session.id, session }

  const preStepListeners = ctx.listeners.get('agent/pre-step') || []
  assert.equal(preStepListeners.length, 1)

  const resStep1 = await preStepListeners[0](
    { agent, turn: 1, step: 1, messages: [priorAssistant, currentUser] },
    async () => ({ kind: 'continue', messages: [priorAssistant, currentUser] }),
  )
  assert.equal(resStep1.messages[0].content[0].text, '[已附照片：她在书桌旁借着台灯翻看绿皮书。]')
  assert.equal(resStep1.messages[1].content[0].text, '晚饭想吃啥')

  // Step 2 (e.g. post-tool synthesis) must also receive sanitized history.
  const resStep2 = await preStepListeners[0](
    { agent, turn: 1, step: 2, messages: [priorAssistant, currentUser] },
    async () => ({ kind: 'continue', messages: [priorAssistant, currentUser] }),
  )
  assert.equal(resStep2.messages[0].content[0].text, '[已附照片：她在书桌旁借着台灯翻看绿皮书。]')
  // Persisted/original message object remains intact for UI rendering.
  assert.ok(priorAssistant.content[0].text.includes('reading_main.png'))

  mounted.cleanup()
})

test('16. toolMode synthetic_step keeps casual chat text-only while preserving explicit fallback', async () => {
  assert.equal(shouldAutoFallbackPhoto('我们点外卖吧，你想吃啥'), false)
  assert.equal(shouldAutoFallbackPhoto('今天天气真冷啊'), false)
  assert.equal(shouldAutoFallbackPhoto('别发图了，先聊点外卖'), false)
  assert.equal(shouldAutoFallbackPhoto('别重发刚才那张'), false)
  assert.equal(shouldAutoFallbackPhoto('不想看窗外，继续聊天吧'), false)
  assert.equal(shouldAutoFallbackPhoto('窗外天气怎么样？'), false)
  assert.equal(shouldAutoFallbackPhoto('刚才那张原图，再发一次给我。'), true)
  assert.equal(shouldAutoFallbackPhoto('重发刚才那张照片。'), true)
  assert.equal(shouldAutoFallbackPhoto('那你现在在干嘛呀'), true)
  assert.equal(shouldAutoFallbackPhoto('看看你'), true)
  assert.equal(shouldAutoFallbackPhoto('换套衣服给我看看'), true)

  // Casual chat without calling tokilife_render_scene stays text-only (no fallback image).
  const ctx = new MockCordisContext()
  ctx.tools = { register() { return () => {} } }
  const core = new MockCoreClient()
  const session = new MockDshSession('sess-casual-chat')
  const agent = { id: session.id, session }
  mountFeiyuPlugin(ctx, { mediaMode: 'remote_ephemeral_url', appendMode: 'synthetic_step' }, { coreClient: core })

  const signal = new AbortController().signal
  session.append('turn/start', { turn: 1 })
  await ctx.runPreStep({ agent, turn: 1, step: 1, messages: [makeUserMsg('我们点外卖吧，你想吃热面还是粥')], signal })
  commitLlmReply(session, { turn: 1, step: 1, text: '我想吃一碗带汤的热面。' })
  await ctx.runTurnStopping({ agent, turn: 1, signal })

  // Only the context probe ran; no media evaluation or photo append happened.
  assert.equal(core.calls.filter(c => c.method === 'evaluate').length, 1)
  assert.equal(core.calls.filter(c => c.method === 'confirmDelivery').length, 0)
  assert.equal(session.projectAssistantBubbles().size, 1)
})

test('explicit resend and window photos resolve before the reply without double evaluation', async t => {
  const cases = [
    { text: '刚才那张原图，再发一次给我。', context: /已找到用户指定的原图/, skipTool: true },
    { text: '重发刚才那张照片。', context: /本轮没有可重发的照片/, missing: true },
    { text: '想看看你那边窗外。', scene: 'balcony', context: /窗外街景/ },
    { text: '刚才那张原图，再发一次给我。', mode: 'tool_only' },
  ]
  for (const item of cases) {
    await t.test(`${item.mode || 'synthetic_step'}: ${item.text}`, async () => {
      const ctx = new MockCordisContext()
      let tool
      ctx.tools = { register(spec) { tool = spec; return () => {} } }
      const core = new MockCoreClient({ evaluateHandler(req) {
        const hasPhoto = req.allowMedia && !item.missing
        return {
          ok: true,
          prompt_context: '她从侧窗看见窗外街景。',
          should_send_image: hasPhoto,
          delivery_id: hasPhoto ? 'deliv_original' : null,
          item_id: 'original_photo',
          media_url: hasPhoto ? '/v1/media/original_photo' : null,
        }
      } })
      const session = new MockDshSession('sess-explicit-photo')
      const agent = { id: session.id, session }
      const signal = new AbortController().signal
      const mounted = mountFeiyuPlugin(ctx, { mediaMode: 'remote_ephemeral_url', appendMode: item.mode || 'synthetic_step' }, { coreClient: core })
      session.append('turn/start', { turn: 1 })
      const decision = await ctx.runPreStep({ agent, turn: 1, step: 1, messages: [makeUserMsg(item.text)], signal })
      const call = core.calls.find(c => c.method === 'evaluate')
      if (item.mode === 'tool_only') {
        assert.equal(call.args.mode, 'context')
        assert.equal(call.args.allowMedia, false)
      } else {
        assert.equal(call.args.userText, item.text)
        assert.equal(call.args.allowMedia, true)
        assert.equal(call.args.scene_hint, item.scene)
        assert.equal(call.args.mode, item.scene ? 'scene' : undefined)
        assert.match(JSON.stringify(decision.messages.at(-1)), item.context)
        if (!item.skipTool) assert.match(await tool.execute({}, { agent, turn: 1, signal }), item.context)
      }
      commitLlmReply(session, { turn: 1, step: 1, text: '好。' })
      await ctx.runTurnStopping({ agent, turn: 1, signal })
      await ctx.runTurnStopping({ agent, turn: 1, signal })
      assert.equal(core.calls.filter(c => c.method === 'evaluate').length, 1)
      const expectedPhotos = item.missing || item.mode === 'tool_only' ? 0 : 1
      assert.equal(core.calls.filter(c => c.method === 'confirmDelivery').length, expectedPhotos)
      assert.equal(session.projectAssistantBubbles().size, 1 + expectedPhotos)
      session.assertBalancedSteps()
      mounted.cleanup()
    })
  }
})

test('17. shared trigger_cases.json aligns Node fallback triggers with Python wardrobe rules', () => {
  const fixturePath = new URL('../../../tests/fixtures/trigger_cases.json', import.meta.url)
  const cases = JSON.parse(fs.readFileSync(fixturePath, 'utf8'))
  for (const phrase of cases.fallback_should_trigger) {
    assert.equal(shouldAutoFallbackPhoto(phrase), true, `expected fallback trigger for: ${phrase}`)
  }
  for (const phrase of cases.fallback_should_not_trigger) {
    assert.equal(shouldAutoFallbackPhoto(phrase), false, `unexpected fallback trigger for: ${phrase}`)
  }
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

test('19. same_machine_local uses Core opaque_media_url with invisible marker and never leaks raw local path', async () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-opaque-'))
  const imgPath = path.join(tmpDir, '16_peach_pajama.png')
  fs.writeFileSync(imgPath, Buffer.from([0x89, 0x50, 0x4e, 0x47]))
  try {
    const ctx = new MockCordisContext()
    const opaquePath = '/v1/media/0123456789abcdef0123456789abcdef'
    const core = new MockCoreClient()
    core.evaluate = async (params) => {
      core.calls.push({ method: 'evaluate', params })
      return {
        ok: true,
        httpOk: true,
        shouldSendImage: true,
        deliveryId: 'dafeyu.opaque01',
        verifiedLocalPath: imgPath,
        opaqueMediaUrl: `http://127.0.0.1:7866${opaquePath}`,
        mediaUrl: 'http://127.0.0.1:7866/v1/characters/dafeyu/owners/local/media/item1?sig=x',
        altText: '对镜微笑',
        promptContext: '对镜微笑。',
        raw: { mode: 'try_on' },
      }
    }
    const session = new MockDshSession('sess-opaque-01')
    const agent = { id: session.id, session }
    mountFeiyuPlugin(
      ctx,
      {
        coreBaseUrl: 'http://127.0.0.1:7866',
        mediaMode: 'same_machine_local',
        allowedAssetRoots: [tmpDir],
        appendMode: 'synthetic_step',
      },
      { coreClient: core },
    )
    const signal = new AbortController().signal
    session.append('turn/start', { turn: 1 })
    await ctx.runPreStep({ agent, turn: 1, step: 1, messages: [makeUserMsg('试穿一下睡衣')], signal })
    commitLlmReply(session, { turn: 1, step: 1, text: '换好啦！' })
    await ctx.runTurnStopping({ agent, turn: 1, signal })

    const bubbles = session.projectAssistantBubbles()
    const appended = bubbles.get('1:2')
    assert.ok(appended, 'expected appended synthetic photo step')
    assert.ok(appended.includes(`http://127.0.0.1:7866${opaquePath}`))
    assert.ok(appended.includes('\u2063\u2060\u2063对镜微笑'))
    assert.ok(!appended.includes('16_peach_pajama.png'))
    assert.ok(!appended.includes(tmpDir.replace(/\\/g, '/')))
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true })
  }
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
    await route.handler(fakeReq, fakeRes)
    assert.equal(statusCode, 200)
    const payload = JSON.parse(chunks.join(''))
    assert.equal(payload.ok, true)
    assert.equal(payload.active_character_id, 'oc_mint')
  } finally {
    mounted.cleanup()
    await new Promise(resolve => server.close(resolve))
  }
})
