/**
 * Live cross-process integration verification against real Feiyu Core HTTP service.
 *
 * Usage:
 *   node adapters/dsh/test/live-core.mjs <path-to-credentials.local.json>
 *
 * Never logs or persists plaintext bearer tokens.
 */
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'

import {
  CoreHttpClient,
  DeliveryPhase,
  DeliveryStatus,
  mountFeiyuPlugin,
} from '../index.js'

class LiveDshSession {
  constructor(id) {
    this.id = id
    this.events = []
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
      assert.equal(opts?.surfaceOp, 'append')
      if (this.failNextStepEndAfterAssistant) {
        this.failNextStepEndAfterAssistant = false
        this._armedStepEndFail = true
      }
    }
    const rec = { seq: this.events.length, time: Date.now(), type, data, ...(opts?.surfaceOp ? { surfaceOp: opts.surfaceOp } : {}) }
    this.events.push(rec)
    return rec
  }

  assertBalancedSteps() {
    let open = null
    for (const ev of this.events) {
      if (ev.type === 'step/start') {
        assert.equal(open, null)
        open = `${ev.data.turn}:${ev.data.step}`
      } else if (ev.type === 'step/end') {
        assert.equal(open, `${ev.data.turn}:${ev.data.step}`)
        open = null
      }
    }
    assert.equal(open, null)
  }

  projectAssistantBubbles() {
    const map = new Map()
    for (const ev of this.events) {
      if (ev.type === 'assistant/message' && ev.surfaceOp === 'append') {
        map.set(`${ev.data.turn}:${ev.data.step}`, ev.data.message.content.map(b => b.text).join(''))
      }
    }
    return map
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

class LiveCordisContext {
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
    const d = fn()
    if (typeof d === 'function') this.cleanups.push(d)
    return d
  }

  async runPreStep(payload) {
    const fns = [...(this.listeners.get('agent/pre-step') ?? [])]
    const baseDecision = { kind: 'enter', messages: [...payload.messages] }
    let idx = 0
    const next = async () => (idx >= fns.length ? baseDecision : fns[idx++](payload, next))
    return await next()
  }

  async runTurnStopping(payload) {
    for (const fn of [...(this.listeners.get('agent/turn-stopping') ?? [])]) {
      await fn(payload)
    }
  }
}

function makeUserMsg(text) {
  return {
    id: `u-${Math.random().toString(36).slice(2, 8)}`,
    role: 'user',
    content: [{ type: 'text', text }],
    source: { kind: 'user' },
  }
}

function commitLlmReply(session, { turn, step, text }) {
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
        source: { kind: 'model', provider: 'deepseek-official', model: 'deepseek-chat' },
      },
      stream: [],
    },
    { surfaceOp: 'append' },
  )
  session.append('step/end', { turn, step })
}

async function main() {
  const credPath = process.argv[2]
  if (!credPath) {
    console.error('Usage: node live-core.mjs <credentials.local.json>')
    process.exit(2)
  }
  const creds = JSON.parse(fs.readFileSync(credPath, 'utf8'))
  const baseUrl = creds.coreBaseUrl || 'http://127.0.0.1:7866'
  const characterId = creds.characterId || 'demo'
  const assetsRoot = creds.assetsRoot
  const token = creds.bearerToken

  assert.ok(token, 'bearerToken missing')
  assert.ok(assetsRoot, 'assetsRoot missing')

  const runId = `live-${Date.now()}`
  const evidence = {
    checked_at: new Date().toISOString(),
    coreBaseUrl: baseUrl,
    characterId,
    runId,
    cases: {},
  }

  // 1. Healthz (unauthenticated 401 vs authenticated 200)
  const unauthClient = new CoreHttpClient({ baseUrl, authToken: '' })
  const unauthHealth = await unauthClient.healthz()
  assert.equal(unauthHealth.ok, false)
  assert.equal(unauthHealth.status, 401)

  const client = new CoreHttpClient({ baseUrl, authToken: token, evaluateTimeoutMs: 5000, deliveryTimeoutMs: 5000, mediaProbeTimeoutMs: 5000 })
  const authHealth = await client.healthz()
  assert.equal(authHealth.ok, true)
  assert.equal(authHealth.status, 200)
  evidence.cases.healthz = { unauth_status: unauthHealth.status, auth_status: authHealth.status }

  // 2. Case A: same_machine_local (corelivepng) -> verified_local_path -> confirm -> CONFIRMED
  {
    const ctx = new LiveCordisContext()
    const session = new LiveDshSession(`${runId}-local`)
    const agent = { id: session.id, session }
    const mounted = mountFeiyuPlugin(ctx, {
      coreBaseUrl: baseUrl,
      authToken: token,
      characterId,
      mediaMode: 'same_machine_local',
      allowedAssetRoots: [assetsRoot],
      evaluateTimeoutMs: 5000,
      deliveryTimeoutMs: 5000,
    }, { coreClient: client })

    session.append('turn/start', { turn: 1 })
    const d1 = await ctx.runPreStep({
      agent,
      turn: 1,
      step: 1,
      messages: [makeUserMsg('发张自拍 corelivepng')],
      signal: new AbortController().signal,
      modelSelection: { provider: 'deepseek-official', model: 'deepseek-chat' },
    })
    assert.equal(d1.messages.length, 2, 'should inject prompt_context')
    for (const m of d1.messages) session.append('user/message', m, { surfaceOp: 'append' })

    commitLlmReply(session, { turn: 1, step: 1, text: '刚拍好一张！' })
    await ctx.runTurnStopping({ agent, turn: 1, signal: new AbortController().signal })
    session.append('turn/end', { turn: 1, reason: { kind: 'completed' } })

    session.assertBalancedSteps()
    const entry = mounted.tracker.get(session.id, 1)
    assert.equal(entry.phase, DeliveryPhase.CONFIRMED)
    assert.equal(entry.renderedMode, 'local_path')
    assert.ok(entry.deliveryId)

    const status = await client.getDeliveryStatus({ deliveryId: entry.deliveryId })
    assert.equal(status.ok, true)
    assert.equal(status.status, DeliveryStatus.CONFIRMED)

    const bubbles = session.projectAssistantBubbles()
    assert.equal(bubbles.size, 2)
    assert.match(bubbles.get('1:2'), /^!\[.*\]\(.*\.png\)$/i)

    // Verify next-turn DeepSeek alternation
    session.append('turn/start', { turn: 2 })
    session.append('user/message', makeUserMsg('好看！'), { surfaceOp: 'append' })
    const wire = session.serializeForDeepSeek()
    assert.deepEqual(wire.map(m => m.role), ['user', 'assistant', 'user'])

    evidence.cases.same_machine_local_png = {
      delivery_id: entry.deliveryId,
      status: status.status,
      rendered_mode: entry.renderedMode,
      local_file_exists: fs.existsSync(entry.verifiedLocalPath),
      next_turn_wire_roles: wire.map(m => m.role),
    }
  }

  // 3. Case B: remote_ephemeral_url (corelivegif) -> no auth GET media probe -> confirm -> CONFIRMED
  {
    const ctx = new LiveCordisContext()
    const session = new LiveDshSession(`${runId}-remote`)
    const agent = { id: session.id, session }
    const mounted = mountFeiyuPlugin(ctx, {
      coreBaseUrl: baseUrl,
      authToken: token,
      characterId,
      mediaMode: 'remote_ephemeral_url',
      probeMediaUrlBeforeAppend: true,
      evaluateTimeoutMs: 5000,
      deliveryTimeoutMs: 5000,
      mediaProbeTimeoutMs: 5000,
    }, { coreClient: client })

    session.append('turn/start', { turn: 1 })
    const d1 = await ctx.runPreStep({
      agent,
      turn: 1,
      step: 1,
      messages: [makeUserMsg('发个动图 corelivegif')],
      signal: new AbortController().signal,
      modelSelection: { provider: 'deepseek-official', model: 'deepseek-chat' },
    })
    assert.equal(d1.messages.length, 2)

    const entryBefore = mounted.tracker.get(session.id, 1)
    assert.equal(entryBefore.verifiedLocalPath, null, 'remote_ephemeral_url must not request verified_local_path')
    assert.ok(entryBefore.mediaUrl?.startsWith(`${baseUrl}/v1/characters/`))

    commitLlmReply(session, { turn: 1, step: 1, text: '动起来给你看！' })
    await ctx.runTurnStopping({ agent, turn: 1, signal: new AbortController().signal })

    const entryAfter = mounted.tracker.get(session.id, 1)
    assert.equal(entryAfter.phase, DeliveryPhase.CONFIRMED)
    assert.equal(entryAfter.renderedMode, 'media_url')

    const status = await client.getDeliveryStatus({ deliveryId: entryAfter.deliveryId })
    assert.equal(status.status, DeliveryStatus.CONFIRMED)

    // Also verify direct GET without Authorization header returns 200 image/gif
    const rawMediaRes = await fetch(entryBefore.mediaUrl)
    assert.equal(rawMediaRes.status, 200)
    assert.equal(rawMediaRes.headers.get('content-type')?.toLowerCase(), 'image/gif')
    await rawMediaRes.body?.cancel?.().catch(() => {})

    evidence.cases.remote_ephemeral_gif = {
      delivery_id: entryAfter.deliveryId,
      status: status.status,
      rendered_mode: entryAfter.renderedMode,
      head_or_get_without_auth_status: rawMediaRes.status,
      content_type: rawMediaRes.headers.get('content-type'),
    }
  }

  // 4. Case C: Idempotency-Replayed: true + blocking_delivery_id + release -> RELEASED
  {
    const reqId = `${runId}-replay-01`
    const first = await client.evaluate({
      characterId,
      requestId: reqId,
      userText: '发张自拍 corelivepng',
      allowMedia: true,
      includeVerifiedLocalPath: false,
    })
    assert.equal(first.httpOk, true)
    assert.equal(first.replayed, false)
    assert.equal(first.shouldSendImage, true)
    assert.ok(first.deliveryId)

    // Replay same request_id
    const replay = await client.evaluate({
      characterId,
      requestId: reqId,
      userText: '发张自拍 corelivepng',
      allowMedia: true,
      includeVerifiedLocalPath: false,
    })
    assert.equal(replay.replayed, true)
    assert.equal(replay.deliveryId, first.deliveryId)

    // Different request_id while RESERVED -> blocked by blocking_delivery_id
    const blocked = await client.evaluate({
      characterId,
      requestId: `${runId}-blocked-01`,
      userText: '再发一张 corelivepng',
      allowMedia: true,
      includeVerifiedLocalPath: false,
    })
    assert.equal(blocked.shouldSendImage, false)
    assert.equal(blocked.blockingDeliveryId, first.deliveryId)

    // Release RESERVED -> RELEASED
    const rel = await client.releaseDelivery({ deliveryId: first.deliveryId })
    assert.equal(rel.outcome, 'ok')
    assert.equal(rel.status, DeliveryStatus.RELEASED)

    evidence.cases.idempotency_and_release = {
      delivery_id: first.deliveryId,
      replayed_header_seen: replay.replayed,
      blocking_delivery_id_seen: blocked.blockingDeliveryId,
      released_status: rel.status,
    }
  }

  // 5. Case D: /unknown via plugin step/end failure -> UNKNOWN blocks new reserve -> reconcile to CONFIRMED
  {
    const ctx = new LiveCordisContext()
    const session = new LiveDshSession(`${runId}-unknown`)
    const agent = { id: session.id, session }
    const mounted = mountFeiyuPlugin(ctx, {
      coreBaseUrl: baseUrl,
      authToken: token,
      characterId,
      mediaMode: 'remote_ephemeral_url',
      evaluateTimeoutMs: 5000,
      deliveryTimeoutMs: 5000,
    }, { coreClient: client })

    session.append('turn/start', { turn: 1 })
    await ctx.runPreStep({
      agent,
      turn: 1,
      step: 1,
      messages: [makeUserMsg('发张自拍 corelivepng')],
      signal: new AbortController().signal,
      modelSelection: { provider: 'deepseek-official', model: 'deepseek-chat' },
    })
    commitLlmReply(session, { turn: 1, step: 1, text: '给你看！' })

    session.failNextStepEndAfterAssistant = true
    await ctx.runTurnStopping({ agent, turn: 1, signal: new AbortController().signal })

    const entry = mounted.tracker.get(session.id, 1)
    assert.equal(entry.phase, DeliveryPhase.UNCERTAIN)

    const unknownStatus = await client.getDeliveryStatus({ deliveryId: entry.deliveryId })
    assert.equal(unknownStatus.status, DeliveryStatus.UNKNOWN)

    // Verify UNKNOWN blocks new reservation
    const blockedByUnknown = await client.evaluate({
      characterId,
      requestId: `${runId}-after-unknown`,
      userText: '再发一张 corelivepng',
      allowMedia: true,
      includeVerifiedLocalPath: false,
    })
    assert.equal(blockedByUnknown.shouldSendImage, false)
    assert.equal(blockedByUnknown.blockingDeliveryId, entry.deliveryId)

    // Reconcile UNKNOWN -> CONFIRMED (since assistant/message actually committed)
    const reconciled = await client.confirmDelivery({ deliveryId: entry.deliveryId })
    assert.equal(reconciled.outcome, 'ok')
    assert.equal(reconciled.status, DeliveryStatus.CONFIRMED)

    evidence.cases.unknown_and_reconcile = {
      delivery_id: entry.deliveryId,
      unknown_status: unknownStatus.status,
      blocking_delivery_id_during_unknown: blockedByUnknown.blockingDeliveryId,
      reconciled_status: reconciled.status,
    }
  }

  console.log(JSON.stringify(evidence, null, 2))
}

main().catch((err) => {
  console.error('LIVE_INTEGRATION_FAILED:', err)
  process.exit(1)
})
