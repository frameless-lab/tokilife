import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { createHash } from 'node:crypto'
import fs from 'node:fs'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { fileURLToPath } from 'node:url'
import zlib from 'node:zlib'

import { mountFeiyuPlugin } from '../index.js'
import { AlbumSearchRefStore, mapSearchDataToTool } from '../src/album-search.js'
import {
  attachHarnessToMock,
  attachSessionHarness,
  createHarnessConfig,
  createHostMock,
  harnessCallModelTool,
  harnessFireTurnStopping,
  harnessRunPreStep,
} from './session-harness.js'
import {
  ALBUM_SHARE_PARAM_KEYS,
  ShareLedger,
  buildOutcomeEvidence,
  executeAlbumShare,
  outcomeKeyFor,
  sessionRefFor,
  validateAlbumShareArgs,
} from '../src/album-share.js'

test('album_share whitelist accepts only candidate_ref and optional resend_of', () => {
  assert.deepEqual([...ALBUM_SHARE_PARAM_KEYS].sort(), ['candidate_ref', 'resend_of'])
  const ok1 = validateAlbumShareArgs({ candidate_ref: 'p1' })
  assert.equal(ok1.ok, true)
  assert.deepEqual(ok1.args, { candidate_ref: 'p1' })
  const ok2 = validateAlbumShareArgs({ candidate_ref: 'p1', resend_of: 'd2' })
  assert.equal(ok2.ok, true)
  assert.deepEqual(ok2.args, { candidate_ref: 'p1', resend_of: 'd2' })
  for (const bad of [
    null, undefined, [], 'p1', 42,
    {}, { candidate_ref: '' }, { candidate_ref: '   ' }, { candidate_ref: 42 },
    { candidate_ref: 'p1', album_id: 'a1' }, { candidate_ref: 'p1', session_ref: 's1' },
    { candidate_ref: 'p1', owner_id: 'o1' }, { candidate_ref: 'p1', token: 'x' },
    { candidate_ref: 'p1', resend_of: null }, { candidate_ref: 'p1', resend_of: '' },
    { candidate_ref: 'p1', resend_of: 3 }, { candidate_ref: 'p1', status: 'confirmed' },
    { candidate_ref: 'p\u0000x' }, { candidate_ref: 'p1', resend_of: 'd\u0000x' },
  ]) {
    const res = validateAlbumShareArgs(bad)
    assert.equal(res.ok, false, `expected rejection for ${JSON.stringify(bad)}`)
    assert.equal(res.payload.ok, false)
    assert.equal(res.payload.error.code, 'invalid_argument')
    assert.equal(res.payload.error.next_action, 'clarify')
  }
})

test('album_share session refs are deterministic and isolated per trusted session', () => {
  const a = sessionRefFor('agent-1\u001fsess-a')
  const b = sessionRefFor('agent-1\u001fsess-b')
  assert.ok(a && b && a !== b)
  assert.equal(a, sessionRefFor('agent-1\u001fsess-a'))
  assert.equal(sessionRefFor(''), '')
  assert.equal(sessionRefFor(null), '')
  // Chained candidate refs remain per session and expire after TTL.
  let nowMs = 1000
  const refs = new AlbumSearchRefStore({ now: () => nowMs, ttlMs: 500 })
  const c1 = refs.candidateRefFor('sess-a', 'a1', 'v1', 'p1', { kind: 'daily', characterId: 'c1' })
  const c1Again = refs.candidateRefFor('sess-a', 'a1', 'v1', 'p1', { history: 'unshared' })
  assert.equal(c1, c1Again)
  assert.equal(refs.lookupCandidate('sess-b', c1), null)
  const c1Entry = refs.lookupCandidate('sess-a', c1)
  assert.equal(c1Entry.kind, 'daily')
  assert.equal(c1Entry.characterId, 'c1')
  nowMs += 501
  assert.equal(refs.lookupCandidate('sess-a', c1), null)
})

test('ShareLedger persists atomic entries across instances and looks up delivery ids', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-share-ledger-'))
  try {
    const file = path.join(dir, 'state', 'share-ledger.json')
    const l1 = new ShareLedger({ path: file, now: () => 1000 })
    l1.set('op-1', { deliveryId: 'd-1', stage: 'media_ready', sessionRef: 's1' })
    l1.set('op-1', { stage: 'handoff_done', outcomeReported: false })
    l1.set('op-2', { deliveryId: 'd-2', stage: 'reserved' })
    const parsed = JSON.parse(fs.readFileSync(file, 'utf8'))
    assert.equal(parsed.version, 1)
    assert.equal(parsed.entries.length, 2)

    const l2 = new ShareLedger({ path: file })
    const e1 = l2.get('op-1')
    assert.equal(e1.deliveryId, 'd-1')
    assert.equal(e1.stage, 'handoff_done')
    assert.equal(e1.sessionRef, 's1')
    assert.equal(l2.get('op-1').outcomeReported, false)
    assert.equal(l2.findByDeliveryId('d-2').opKey, 'op-2')
    assert.equal(l2.findByDeliveryId('missing'), null)
    assert.equal(l2.all().length, 2)
    l2.delete('op-2')
    assert.equal(l2.get('op-2'), null)
    assert.equal(new ShareLedger({ path: file }).all().length, 1)
  } finally {
    fs.rmSync(dir, { recursive: true, force: true })
  }
})

test('ShareLedger atomically claims handoff by delivery_id across live instances', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-share-ledger-claim-'))
  try {
    const file = path.join(dir, 'state', 'share-ledger.json')
    const a = new ShareLedger({ path: file })
    const b = new ShareLedger({ path: file })
    assert.deepEqual(b.all(), [])
    a.set('op-a', { deliveryId: 'd-1', stage: 'media_ready', outcomeReported: false })
    // Instance B was loaded while the ledger was empty; it must refresh from disk.
    assert.equal(b.get('op-a').deliveryId, 'd-1')
    const first = a.claimForHandoff('op-a', 'd-1', { stage: 'handoff_claimed' })
    assert.ok(first)
    assert.equal(first.stage, 'handoff_claimed')
    assert.equal(b.claimForHandoff('op-a', 'd-1', { stage: 'handoff_claimed' }), null)
    assert.equal(b.claimStage('op-a', ['media_ready', 'reserved'], { stage: 'handoff_releasing' }), null)
    a.set('op-other', { deliveryId: 'd-1', stage: 'media_ready', outcomeReported: false })
    assert.equal(b.claimForHandoff('op-other', 'd-1', { stage: 'handoff_claimed' }), null)
  } finally {
    fs.rmSync(dir, { recursive: true, force: true })
  }
})

test('album_share fails closed on missing session, bad refs, cross-session or bad resend without network', async () => {
  let fetches = 0
  const noFetch = async () => { fetches += 1; throw new Error('must not fetch') }
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-share-unit-'))
  const ledger = new ShareLedger({ path: path.join(dir, 'ledger.json') })
  try {
    const refs = new AlbumSearchRefStore({ now: () => 5000, ttlMs: 1000 })
    const cand = refs.candidateRefFor('sess-a', 'a1', 'v1', 'p1', { kind: 'daily', characterId: 'c1' })
    const baseOpts = {
      token: 'host-token',
      baseUrl: 'http://127.0.0.1:1',
      fetchImpl: noFetch,
      refs,
      ledger,
      sessionKey: 'sess-a',
      turn: 1,
      shareMediaDir: path.join(dir, 'media'),
    }
    const missingSession = await executeAlbumShare({ ...baseOpts, sessionKey: '', args: { candidate_ref: cand } })
    assert.equal(missingSession.ok, false)
    assert.equal(missingSession.error.code, 'authentication_required')
    const missingToken = await executeAlbumShare({ ...baseOpts, token: '', args: { candidate_ref: cand } })
    assert.equal(missingToken.ok, false)
    assert.equal(missingToken.error.code, 'authentication_required')
    const remote = await executeAlbumShare({ ...baseOpts, mediaMode: 'remote_ephemeral_url', args: { candidate_ref: cand } })
    assert.equal(remote.ok, false)
    assert.equal(remote.error.code, 'service_unavailable')
    const badArgs = await executeAlbumShare({ ...baseOpts, args: { candidate_ref: cand, album_id: 'a1' } })
    assert.equal(badArgs.ok, false)
    assert.equal(badArgs.error.code, 'invalid_argument')
    const unknownRef = await executeAlbumShare({ ...baseOpts, args: { candidate_ref: 'p-missing' } })
    assert.equal(unknownRef.ok, false)
    assert.equal(unknownRef.error.code, 'stale_candidate')
    const crossSessionCandidate = await executeAlbumShare({
      ...baseOpts, sessionKey: 'sess-b', args: { candidate_ref: cand },
    })
    assert.equal(crossSessionCandidate.ok, false)
    assert.equal(crossSessionCandidate.error.code, 'stale_candidate')
    // Original recall candidate cannot omit resend_of and masquerade as new.
    const recallCand = refs.candidateRefFor('sess-a', 'a1', 'v2', 'p2', {
      kind: 'recall', history: 'shared', deliveryId: 'd-orig', characterId: 'c1',
    })
    const missingResend = await executeAlbumShare({ ...baseOpts, args: { candidate_ref: recallCand } })
    assert.equal(missingResend.ok, false)
    assert.equal(missingResend.error.code, 'stale_candidate')
    // resend_of must resolve in the same session, match the candidate version
    // and not be explicitly denied.
    const deliveryRefOtherVersion = refs.deliveryRefFor('sess-a', 'a1', 'd-other', {
      versionId: 'v-other', canResend: true,
    })
    const mismatch = await executeAlbumShare({
      ...baseOpts, args: { candidate_ref: recallCand, resend_of: deliveryRefOtherVersion },
    })
    assert.equal(mismatch.ok, false)
    assert.equal(mismatch.error.code, 'stale_candidate')
    const deliveryRefDenied = refs.deliveryRefFor('sess-a', 'a1', 'd-denied', {
      versionId: 'v2', canResend: false,
    })
    const denied = await executeAlbumShare({
      ...baseOpts, args: { candidate_ref: recallCand, resend_of: deliveryRefDenied },
    })
    assert.equal(denied.ok, false)
    assert.equal(denied.error.code, 'resend_denied')
    const crossSessionDelivery = await executeAlbumShare({
      ...baseOpts, sessionKey: 'sess-b', args: { candidate_ref: recallCand, resend_of: deliveryRefDenied },
    })
    assert.equal(crossSessionDelivery.ok, false)
    assert.equal(crossSessionDelivery.error.code, 'stale_candidate')
    assert.equal(fetches, 0)
  } finally {
    fs.rmSync(dir, { recursive: true, force: true })
  }
})

test('share intent and media failures log only the branch, error class and errno', async () => {
  const refs = new AlbumSearchRefStore()
  const candidate_ref = refs.candidateRefFor('sess', 'a', 'v', 'p', { kind: 'daily', characterId: 'c' })
  const warnings = []
  const options = {
    args: { candidate_ref }, token: 'secret', baseUrl: 'http://localhost', refs,
    turn: 1, sessionKey: 'sess', logWarn: msg => warnings.push(msg),
    fetchImpl: async url => {
      if (url.endsWith('/media')) return new Response('private bytes', { headers: { 'Content-Type': 'image/png' } })
      return Response.json({ data: { characters: [{ album_id: 'a', character_id: 'c' }], delivery_id: 'd' } })
    },
    ledger: { get: () => null, set() {
      throw Object.assign(new Error('/private/path secret'), { code: 'EACCES', name: 'secret' })
    } },
  }
  const expected = { ok: false, error: { code: 'service_unavailable', retryable: false, next_action: 'continue_chat' } }
  assert.deepEqual(await executeAlbumShare(options), expected)
  options.ledger.set = () => {}
  options.shareMediaDir = fileURLToPath(import.meta.url) // A regular file cannot be a media directory.
  assert.deepEqual(await executeAlbumShare(options), expected)
  assert.equal(warnings.length, 2)
  assert.equal(warnings[0], 'share_ledger_intent_failed Error EACCES')
  assert.match(warnings[1], /^share_media_save_failed Error (EEXIST|ENOTDIR|EPERM|EACCES)$/u)
})

test('outcome evidence builders keep exact session/attachment fields and stable keys', () => {
  const ev = buildOutcomeEvidence({
    sessionRef: 's1', attachmentSha256: 'AB'.repeat(32), versionId: 'v1', messageRef: 'm1',
  })
  assert.deepEqual(ev, {
    session_ref: 's1', attachment_sha256: 'ab'.repeat(32), version_id: 'v1', message_ref: 'm1',
  })
  assert.deepEqual(buildOutcomeEvidence({ reason: 'attachment_rejected' }), { reason: 'attachment_rejected' })
  const k1 = outcomeKeyFor('d1', 'handed_off', ev)
  assert.equal(k1, outcomeKeyFor('d1', 'handed_off', { ...ev }))
  assert.notEqual(k1, outcomeKeyFor('d1', 'confirmed', ev))
  assert.notEqual(k1, outcomeKeyFor('d2', 'handed_off', ev))
})

test('album_search recall mapping propagates delivery metadata and can_resend', () => {
  const refs = new AlbumSearchRefStore({ now: () => 1000, ttlMs: 5000 })
  const mapped = mapSearchDataToTool({
    match: 'exact',
    items: [{
      delivery_id: 'dlv-internal', status: 'confirmed', originality: 'original', can_resend: true,
      photo: { photo_id: 'p2', version_id: 'v2', visual_summary: '旧照', matched: [], history: 'shared' },
    }],
    shareability: { state: 'allowed', reasons: [] },
  }, { sessionKey: 'sess', albumId: 'a1', refs, kind: 'recall', characterId: 'c1' })
  assert.equal(mapped.ok, true)
  const item = mapped.data.items[0]
  assert.ok(item.candidate_ref && item.delivery_ref)
  assert.equal(item.can_resend, true)
  const candidate = refs.lookupCandidate('sess', item.candidate_ref)
  assert.equal(candidate.deliveryId, 'dlv-internal')
  assert.equal(candidate.history, 'shared')
  const delivery = refs.lookupDelivery('sess', item.delivery_ref)
  assert.equal(delivery.deliveryId, 'dlv-internal')
  assert.equal(delivery.versionId, 'v2')
  assert.equal(delivery.canResend, true)
  assert.equal(JSON.stringify(mapped).includes('dlv-internal'), false)
  assert.equal(JSON.stringify(mapped).includes('v2'), false)
})

function crc32(buf) {
  let crc = 0xffffffff
  for (const byte of buf) {
    crc ^= byte
    for (let i = 0; i < 8; i++) crc = (crc >>> 1) ^ (0xedb88320 & -(crc & 1))
  }
  return (crc ^ 0xffffffff) >>> 0
}

function pngChunk(type, data) {
  const len = Buffer.alloc(4)
  len.writeUInt32BE(data.length, 0)
  const body = Buffer.concat([Buffer.from(type, 'ascii'), data])
  const crc = Buffer.alloc(4)
  crc.writeUInt32BE(crc32(body), 0)
  return Buffer.concat([len, body, crc])
}

function makePNG(r, g, b) {
  const w = 6
  const h = 6
  const raw = Buffer.alloc(h * (1 + w * 3))
  let offset = 0
  for (let y = 0; y < h; y++) {
    raw[offset++] = 0
    for (let x = 0; x < w; x++) {
      raw[offset++] = r
      raw[offset++] = g
      raw[offset++] = b
    }
  }
  const ihdr = Buffer.alloc(13)
  ihdr.writeUInt32BE(w, 0)
  ihdr.writeUInt32BE(h, 4)
  ihdr[8] = 8
  ihdr[9] = 2
  return Buffer.concat([
    Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    pngChunk('IHDR', ihdr),
    pngChunk('IDAT', zlib.deflateSync(raw)),
    pngChunk('IEND', Buffer.alloc(0)),
  ])
}

function freePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer()
    srv.once('error', reject)
    srv.listen(0, '127.0.0.1', () => {
      const port = srv.address().port
      srv.close(() => resolve(port))
    })
  })
}

function sha256(buf) {
  return createHash('sha256').update(buf).digest('hex')
}

class MockShareSession {
  constructor(id) {
    this.id = id
    this.events = []
    this.hideReadback = false
  }

  get seq() {
    return this.events.length
  }

  eventAt(seq) {
    const event = this.events[seq]
    if (!this.hideReadback) return event
    if (event && event.type === 'assistant/message' && event.data?.step > 1) {
      return {
        ...event,
        data: { ...event.data, message: { ...event.data.message, id: '' } },
      }
    }
    return event
  }

  append(type, data, opts = {}) {
    const record = {
      seq: this.events.length,
      type,
      data,
      ...(opts.surfaceOp !== undefined ? { surfaceOp: opts.surfaceOp } : {}),
    }
    this.events.push(record)
    return record
  }

  seedAssistant(turn, text = '好的') {
    this.append('turn/start', { turn })
    this.append('step/start', { turn, step: 1 })
    this.append('assistant/message', {
      turn,
      step: 1,
      message: {
        id: `assistant-${turn}`,
        role: 'assistant',
        content: [{ type: 'text', text }],
        source: { kind: 'model', provider: 'test', model: 'test' },
      },
      stream: [],
    }, { surfaceOp: 'append' })
    this.append('step/end', { turn, step: 1 })
  }

  photoSteps(turn) {
    return this.events.filter(event => {
      if (event.type !== 'assistant/message') return false
      if (turn != null && event.data?.turn !== turn) return false
      const content = event.data?.message?.content
      return Array.isArray(content) && content.some(block =>
        block && block.type === 'text' && typeof block.text === 'string' && block.text.includes('!['))
    })
  }

  balanced() {
    let open = null
    for (const event of this.events) {
      if (event.type === 'step/start') {
        if (open !== null) return false
        open = `${event.data.turn}:${event.data.step}`
      } else if (event.type === 'step/end') {
        if (open !== `${event.data.turn}:${event.data.step}`) return false
        open = null
      }
    }
    return open === null
  }
}

function createMockCtx(logs) {
  return createHostMock(logs)
}

function mountSharePlugin({ baseUrl, hostToken, shareStatePath, baseDeps, config = {} }) {
  const logs = []
  const mock = createMockCtx(logs)
  const bindingCfg = createHarnessConfig(shareStatePath)
  const mounted = mountFeiyuPlugin(mock.ctx, {
    role: 'host',
    coreBaseUrl: baseUrl,
    v2HostToken: hostToken,
    injectContext: false,
    autoStartCore: false,
    shareStatePath,
    sessionBindingsPath: bindingCfg.sessionBindingsPath,
    ...config,
  }, baseDeps)
  const harness = attachSessionHarness({
    mock, mounted, baseUrl, hostToken, fetchImpl: fetch,
  })
  attachHarnessToMock(mock, harness)
  return { ...mock, mounted }
}

async function fireTurnStopping(mock, agent, turn) {
  return harnessFireTurnStopping(mock, agent, turn)
}

async function callModelTool(specs, name, args, agent, turn) {
  return harnessCallModelTool(specs, name, args, agent, turn)
}

test('album_share registered tool reaches real Core with handoff, receipts, resend, isolation and persistent recovery', {
  skip: !process.env.TOKILIFE_TEST_EXE,
  timeout: 120000,
}, async (t) => {
  const exe = process.env.TOKILIFE_TEST_EXE
  const repoRoot = path.resolve(import.meta.dirname, '../../..')
  const tmpRoot = path.join(repoRoot, 'tmp')
  fs.mkdirSync(tmpRoot, { recursive: true })
  const root = fs.mkdtempSync(path.join(tmpRoot, 'album-share-'))
  fs.mkdirSync(path.join(root, 'assets'), { recursive: true })
  const port = await freePort()
  const baseUrl = `http://127.0.0.1:${port}`
  const envNames = {
    sign: 'TEST_ALBUM_SHARE_SIGN_KEY', owner: 'TEST_ALBUM_SHARE_OWNER',
    mgr: 'TEST_ALBUM_SHARE_MGR', host: 'TEST_ALBUM_SHARE_HOST', subj: 'TEST_ALBUM_SHARE_SUBJ',
    hostB: 'TEST_ALBUM_SHARE_HOST_B', subjB: 'TEST_ALBUM_SHARE_SUBJ_B',
    hostRead: 'TEST_ALBUM_SHARE_HOST_READ', subjRead: 'TEST_ALBUM_SHARE_SUBJ_READ',
    hostEmpty: 'TEST_ALBUM_SHARE_HOST_EMPTY', subjEmpty: 'TEST_ALBUM_SHARE_SUBJ_EMPTY',
    hostImport: 'TEST_ALBUM_SHARE_HOST_IMPORT', subjImport: 'TEST_ALBUM_SHARE_SUBJ_IMPORT',
  }
  const tokens = {
    owner: 'tok-share-owner-unused', mgr: 'tok-share-mgr', host: 'tok-share-host',
    hostB: 'tok-share-host-b', hostRead: 'tok-share-host-read',
    hostEmpty: 'tok-share-host-empty', hostImport: 'tok-share-host-import',
  }
  const cfgPath = path.join(root, 'core_service.json')
  fs.writeFileSync(cfgPath, JSON.stringify({
    data_dir: './data',
    media_signing_key_env: envNames.sign,
    characters: { dafeyu: { assets_dir: './assets', timezone: 'Asia/Shanghai', cooldown_minutes: 0 } },
    owners: { 'owner-a': { token_env: envNames.owner, character_ids: ['dafeyu'] } },
    v2_managers: { 'mgr-a': { token_env: envNames.mgr, space_id: 'space-a' } },
    v2_hosts: {
      'host-a': { token_env: envNames.host, subject_env: envNames.subj },
      'host-b': { token_env: envNames.hostB, subject_env: envNames.subjB },
      'host-read': { token_env: envNames.hostRead, subject_env: envNames.subjRead },
      'host-empty': { token_env: envNames.hostEmpty, subject_env: envNames.subjEmpty },
      'host-import': { token_env: envNames.hostImport, subject_env: envNames.subjImport },
    },
  }))
  const childEnv = {
    ...process.env,
    ARK_API_KEY: '',
    [envNames.sign]: '2b'.repeat(32),
    [envNames.owner]: tokens.owner,
    [envNames.mgr]: tokens.mgr,
    [envNames.host]: tokens.host,
    [envNames.subj]: 'album-share-account-a',
    [envNames.hostB]: tokens.hostB,
    [envNames.subjB]: 'album-share-account-b',
    [envNames.hostRead]: tokens.hostRead,
    [envNames.subjRead]: 'album-share-account-read',
    [envNames.hostEmpty]: tokens.hostEmpty,
    [envNames.subjEmpty]: 'album-share-account-empty',
    [envNames.hostImport]: tokens.hostImport,
    [envNames.subjImport]: 'album-share-account-import',
  }
  const child = spawn(exe, ['core', '--config', cfgPath, '--host', '127.0.0.1', '--port', String(port), '--watch-stdin'], {
    cwd: root, env: childEnv, stdio: ['pipe', 'ignore', 'pipe'], windowsHide: true,
  })
  let stderr = ''
  child.stderr?.on('data', chunk => { stderr = (stderr + chunk.toString()).slice(-4000) })
  t.after(async () => {
    if (child.exitCode == null) {
      const exited = new Promise(resolve => child.once('exit', resolve))
      try { child.stdin?.end() } catch {}
      await Promise.race([exited, delay(1500)])
      if (child.exitCode == null) {
        try { child.kill('SIGKILL') } catch {}
        await Promise.race([exited, delay(1500)])
      }
    }
    await delay(100)
    try { fs.rmSync(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {}
  })
  let ready = false
  for (let i = 0; i < 100; i++) {
    if (child.exitCode != null) break
    try {
      const res = await fetch(`${baseUrl}/v2/me`, { headers: { Authorization: `Bearer ${tokens.mgr}` } })
      await res.arrayBuffer()
      if (res.status === 200) { ready = true; break }
    } catch {}
    await delay(100)
  }
  assert.equal(ready, true, `Core did not become ready: ${stderr}`)

  const mgrJson = async (method, route, key, body, extra = {}) => {
    const headers = { Authorization: `Bearer ${tokens.mgr}` }
    if (body !== undefined) headers['Content-Type'] = 'application/json'
    if (key) headers['Idempotency-Key'] = key
    Object.assign(headers, extra)
    const res = await fetch(baseUrl + route, {
      method, headers, ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
    })
    const text = await res.text()
    return { status: res.status, json: text ? JSON.parse(text) : null }
  }
  const createCharacterAlbum = async (name, dailyLimit) => {
    const c = await mgrJson('POST', '/v2/characters', `char-${dailyLimit}`, { display_name: name })
    assert.equal(c.status, 201)
    const cid = c.json.data.character_id
    const a = await mgrJson('PUT', `/v2/characters/${cid}/album`, `album-${dailyLimit}`, {
      mode: 'standalone', timezone: 'Asia/Shanghai',
      sharing: { enabled: true, daily_limit: dailyLimit, daily_window_minutes: 35, try_on_limit: 3, try_on_window_minutes: 120 },
      generation: { agent_enabled: false },
    }, { 'If-None-Match': '*' })
    assert.equal(a.status, 201)
    return { cid, albumId: a.json.data.album_id }
  }
  const { cid: cid1, albumId: album1 } = await createCharacterAlbum('小蓝', 2)
  const { cid: cid2, albumId: album2 } = await createCharacterAlbum('小白', 5)
  let uploadSeq = 0
  const uploadDaily = async (albumId, source, summary, rgb, sceneTag) => {
    const bytes = makePNG(rgb[0], rgb[1], rgb[2])
    const form = new FormData()
    form.append('source_ref', source)
    form.append('purpose', 'daily')
    form.append('sha256', sha256(bytes))
    form.append('visual_summary', summary)
    if (sceneTag) form.append('scene_tag', sceneTag)
    form.append('file', new Blob([bytes], { type: 'image/png' }), `${source}.png`)
    const res = await fetch(`${baseUrl}/v2/albums/${albumId}/photo-versions`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${tokens.mgr}`, 'Idempotency-Key': `up-${++uploadSeq}` },
      body: form,
    })
    const json = await res.json()
    assert.equal(res.status, 201, `upload ${source}: ${res.status} ${JSON.stringify(json)}`)
    return json.data
  }
  const pA = await uploadDaily(album1, 'src:A', '卧室晨光窗边', [201, 10, 10], 'bed')
  const pB = await uploadDaily(album1, 'src:B', '厨房烘焙面包', [10, 201, 10], 'kitchen')
  await uploadDaily(album1, 'src:C', '客厅阳台晚风', [10, 10, 201], 'balcony')
  const uploadTryOn = async (albumId, source, summary, outfit, rgb) => {
    const bytes = makePNG(rgb[0], rgb[1], rgb[2])
    const form = new FormData()
    form.append('source_ref', source)
    form.append('purpose', 'try_on')
    form.append('outfit_id', outfit)
    form.append('sha256', sha256(bytes))
    form.append('visual_summary', summary)
    form.append('view', 'mirror')
    form.append('file', new Blob([bytes], { type: 'image/png' }), `${source}.png`)
    const res = await fetch(`${baseUrl}/v2/albums/${albumId}/photo-versions`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${tokens.mgr}`, 'Idempotency-Key': `up-${++uploadSeq}` },
      body: form,
    })
    const json = await res.json()
    assert.equal(res.status, 201, `upload ${source}: ${res.status} ${JSON.stringify(json)}`)
    return json.data
  }
  await uploadTryOn(album1, 'src:T1', '礼服试穿对镜一号', 'dress1', [90, 90, 200])
  await uploadTryOn(album1, 'src:T2', '礼服试穿对镜二号', 'dress2', [80, 100, 210])
  await uploadTryOn(album1, 'src:T3', '礼服试穿对镜三号', 'dress3', [70, 110, 220])
  const q1 = await uploadDaily(album2, 'src:q1', '阳台晚风一号', [120, 60, 10], 'balcony')
  const q2 = await uploadDaily(album2, 'src:q2', '书桌午后二号', [10, 120, 60], 'desk')
  const q3 = await uploadDaily(album2, 'src:q3', '卧室夜灯三号', [60, 10, 120], 'bed')

  // Bind host-a to both albums. Sealed V1.2 contract: R10-R13 require
  // deliver/share scope; read-only grants may only search/read.
  const proofRes = await fetch(`${baseUrl}/v2/me/binding-proofs`, {
    method: 'POST',
    headers: { Authorization: `Bearer ${tokens.host}`, 'Content-Type': 'application/json', 'Idempotency-Key': 'share-proof' },
    body: JSON.stringify({ intent: 'link', target_space_id: 'space-a' }),
  })
  assert.equal(proofRes.status, 201)
  const proofData = (await proofRes.json()).data
  const bindRes = await fetch(`${baseUrl}/v2/me/bindings/${proofData.binding_id}`, {
    method: 'PUT',
    headers: {
      Authorization: `Bearer ${tokens.mgr}`, 'Content-Type': 'application/json',
      'Idempotency-Key': 'share-bind', 'If-None-Match': '*',
    },
    body: JSON.stringify({
      proof: proofData.proof, mode: 'link',
      grants: [
        { album_id: album1, scopes: '["read","deliver"]', is_default: true },
        { album_id: album2, scopes: '["read","deliver"]' },
      ],
    }),
  })
  assert.equal(bindRes.status, 201, await bindRes.text())
  const bindExtraHost = async ({ token, key, albums, scopes }) => {
    const proofR = await fetch(`${baseUrl}/v2/me/binding-proofs`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json', 'Idempotency-Key': `${key}-proof` },
      body: JSON.stringify({ intent: 'link', target_space_id: 'space-a' }),
    })
    const proofText = await proofR.text()
    assert.equal(proofR.status, 201, proofText)
    const proofD = JSON.parse(proofText).data
    const bindR = await fetch(`${baseUrl}/v2/me/bindings/${proofD.binding_id}`, {
      method: 'PUT',
      headers: {
        Authorization: `Bearer ${tokens.mgr}`, 'Content-Type': 'application/json',
        'Idempotency-Key': `${key}-bind`, 'If-None-Match': '*',
      },
      body: JSON.stringify({
        proof: proofD.proof, mode: 'link',
        grants: albums.map((albumId, idx) => ({
          album_id: albumId, scopes: scopes(idx), ...(idx === 0 ? { is_default: true } : {}),
        })),
      }),
    })
    const bindText = await bindR.text()
    assert.equal(bindR.status, 201, bindText)
  }

  const listDeliveries = async (albumId) => {
    const r = await mgrJson('GET', `/v2/albums/${albumId}/deliveries?state=all&limit=100`)
    assert.equal(r.status, 200, JSON.stringify(r.json))
    return r.json.data.items
  }
  const getUsage = async (cid) => {
    const r = await mgrJson('GET', `/v2/characters/${cid}/album?day=2026-12-16`)
    assert.equal(r.status, 200, JSON.stringify(r.json))
    return r.json.data.usage
  }

  const ledgerPath = path.join(root, 'host-state', 'share-ledger.json')
  const fetchLog = []
  let failNextOutcomes = false
  const fetchA = async (url, options = {}) => {
    const u = new URL(String(url))
    fetchLog.push({ method: options.method || 'GET', path: u.pathname, search: u.search })
    if (failNextOutcomes && /\/outcomes$/u.test(u.pathname)) {
      failNextOutcomes = false
      throw new Error('simulated lost outcome response')
    }
    return fetch(url, options)
  }
  const depsA = { fetchImpl: fetchA, shareHooks: {} }
  const pluginA = mountSharePlugin({
    baseUrl, hostToken: tokens.host, shareStatePath: ledgerPath, baseDeps: depsA,
  })
  await pluginA.mounted.shareRecovery
  const specsA = pluginA.specs
  // Turn 1: query → reserve → R12 media → turn-stopping handoff → R13 receipt.
  const sessionA = new MockShareSession('sess-album-share-a')
  const agentA = { id: 'agent-shared', session: sessionA }
  const searchA = await callModelTool(specsA, 'album_search', {
    character_id: cid1, scene: '卧室', keywords: ['晨光'], limit: 1,
  }, agentA, 1)
  assert.ok(agentA.__harnessTools)
  assert.deepEqual(Object.keys(agentA.__harnessTools.get('album_share').parameters).sort(), ['candidate_ref', 'resend_of'])
  assert.equal(searchA.ok, true)
  assert.equal(searchA.data.items.length, 1)
  const candA = searchA.data.items[0].candidate_ref
  assert.ok(candA)
  assert.equal(JSON.stringify(searchA).includes(pA.version_id), false)
  assert.equal(JSON.stringify(searchA).includes(pA.photo_id), false)

  const shareA = await callModelTool(specsA, 'album_share', { candidate_ref: candA }, agentA, 1)
  assert.equal(shareA.ok, true)
  assert.equal(shareA.data.status, 'reserved')
  assert.equal(shareA.data.next_action, 'continue_chat')
  assert.ok(shareA.data.delivery_ref)
  const shareAText = JSON.stringify(shareA)
  assert.equal(shareAText.includes(pA.version_id), false)
  assert.equal(shareAText.includes(album1), false)
  assert.equal(shareAText.includes(tokens.host), false)
  assert.equal(/share-media|\/tmp|\/Users|\\\\/u.test(shareAText), false)
  let deliveries = await listDeliveries(album1)
  assert.equal(deliveries.length, 1)
  assert.equal(deliveries[0].status, 'reserved')
  const d1 = deliveries[0].delivery_id
  assert.ok(fetchLog.some(entry => entry.method === 'GET' &&
    entry.path === `/v2/albums/${album1}/deliveries/${d1}/media`))
  assert.equal(fetchLog.some(entry => /\/photos\/[^/]+\/media$/u.test(entry.path)), false,
    'album_share must use R12, never R17 preview media')
  // Duplicate model call in the same turn reuses delivery_id, never reserves twice.
  const shareADup = await callModelTool(specsA, 'album_share', { candidate_ref: candA }, agentA, 1)
  assert.equal(shareADup.ok, true)
  assert.equal(shareADup.data.delivery_ref, shareA.data.delivery_ref)
  assert.equal(shareADup.data.status, 'reserved')
  assert.equal((await listDeliveries(album1)).length, 1)

  sessionA.seedAssistant(1, '好的，给你看这张。')
  await fireTurnStopping(pluginA, agentA, 1)
  assert.equal(sessionA.photoSteps(1).length, 1)
  assert.equal(sessionA.balanced(), true)
  deliveries = await listDeliveries(album1)
  assert.equal(deliveries.length, 1)
  const dA = deliveries[0]
  // DSH eventAt read-back only proves the original session took over the
  // original attachment; it is never a final-channel receipt.
  assert.equal(dA.status, 'handed_off')
  assert.equal(dA.evidence_level, 'best_effort')
  assert.ok(dA.handed_off_at)
  assert.equal(dA.confirmed_at, undefined)
  const dAHandedOffAt = dA.handed_off_at
  // Duplicate turn-stopping hook never appends or reports twice.
  await fireTurnStopping(pluginA, agentA, 1)
  assert.equal(sessionA.photoSteps(1).length, 1)
  assert.equal((await listDeliveries(album1)).length, 1)
  const usage1 = await getUsage(cid1)
  assert.equal(usage1.share_windows.daily.used, 1)
  assert.equal(usage1.share_windows.daily.effective_deliveries, 1)

  // Turn 2: original candidate cannot masquerade without resend_of; recall gives
  // a resend pair for the same session/version and does not consume new quota.
  const oldAsNew = await callModelTool(specsA, 'album_share', { candidate_ref: candA }, agentA, 2)
  assert.equal(oldAsNew.ok, false)
  assert.equal(oldAsNew.error.code, 'stale_candidate')
  assert.equal((await listDeliveries(album1)).length, 1)
  const recallA = await callModelTool(specsA, 'album_search', {
    character_id: cid1, mode: 'recall', limit: 1,
  }, agentA, 2)
  assert.equal(recallA.ok, true)
  assert.equal(recallA.data.items.length, 1)
  const recallItem = recallA.data.items[0]
  assert.equal(recallItem.originality, 'original')
  assert.equal(recallItem.can_resend, true)
  assert.ok(recallItem.candidate_ref && recallItem.delivery_ref)
  const resendA = await callModelTool(specsA, 'album_share', {
    candidate_ref: recallItem.candidate_ref, resend_of: recallItem.delivery_ref,
  }, agentA, 2)
  assert.equal(resendA.ok, true)
  assert.equal(resendA.data.status, 'reserved')
  deliveries = await listDeliveries(album1)
  assert.equal(deliveries.length, 2)
  const dResend = deliveries.find(item => item.kind === 'resend')
  assert.ok(dResend)
  assert.equal(dResend.source_delivery_id, d1)
  sessionA.seedAssistant(2, '好，再发一次上次那张。')
  await fireTurnStopping(pluginA, agentA, 2)
  assert.equal(sessionA.photoSteps(2).length, 1)
  deliveries = await listDeliveries(album1)
  assert.equal(deliveries.find(item => item.delivery_id === dResend.delivery_id).status, 'handed_off')
  assert.equal(deliveries.find(item => item.delivery_id === dResend.delivery_id).evidence_level, 'best_effort')
  assert.equal(deliveries.find(item => item.delivery_id === d1).handed_off_at, dAHandedOffAt)
  assert.equal((await getUsage(cid1)).share_windows.daily.used, 1)

  // W3-I: the same album and ledger have independent session histories.
  const sessionB = new MockShareSession('sess-album-share-b')
  const agentB = { id: 'agent-shared', session: sessionB }
  const crossOld = await callModelTool(specsA, 'album_share', { candidate_ref: candA }, agentB, 1)
  assert.equal(crossOld.error.code, 'stale_candidate')
  const recallB = await callModelTool(specsA, 'album_search', {
    character_id: cid1, mode: 'recall', limit: 1,
  }, agentB, 1)
  assert.equal(recallB.ok, true)
  assert.equal(recallB.data.items.length, 0)
  const queryX = { character_id: cid1, scene: '卧室', keywords: ['晨光'], limit: 1 }
  const again = await callModelTool(specsA, 'album_search', queryX, agentA, 3)
  assert.equal(again.data.items[0].history, 'shared')
  const searchB = await callModelTool(specsA, 'album_search', queryX, agentB, 2)
  assert.equal(searchB.data.items[0].history, 'unshared')
  const candB = searchB.data.items[0].candidate_ref
  assert.notEqual(candB, candA)
  const shareB = await callModelTool(specsA, 'album_share', { candidate_ref: candB }, agentB, 2)
  assert.equal(shareB.data.status, 'reserved')
  sessionB.seedAssistant(2, '这张晨光照给你。')
  await fireTurnStopping(pluginA, agentB, 2)
  assert.equal(sessionB.photoSteps(2).length, 1)
  const facts = (await listDeliveries(album1)).filter(d => d.kind === 'daily')
  assert.equal(facts.length, 2)
  assert.ok(facts.every(d => d.status === 'handed_off' && d.version_id === pA.version_id))
  assert.notEqual(facts[0].delivery_id, facts[1].delivery_id)
  const usage3 = await getUsage(cid1)
  assert.equal(usage3.share_windows.daily.used, 2)
  assert.equal(usage3.share_windows.daily.effective_deliveries, 2)
  const searchC = await callModelTool(specsA, 'album_search', {
    character_id: cid1, scene: '阳台', keywords: ['晚风'], limit: 1,
  }, agentA, 4)
  assert.equal(searchC.ok, true)
  const shareC = await callModelTool(specsA, 'album_share', {
    candidate_ref: searchC.data.items[0].candidate_ref,
  }, agentA, 4)
  assert.equal(shareC.ok, false)
  assert.equal(shareC.error.code, 'share_limit')
  assert.equal(shareC.error.next_action, 'continue_chat')
  assert.ok(shareC.error.retry_at)
  assert.match(shareC.guidance, /绝不要向用户说出「分享额度」「限额」「分享次数」「系统限制」或精确恢复时间点/u)
  assert.match(shareC.guidance, /保持角色自然说话，顺势聊点别的或口头描述/u)
  assert.match(shareC.guidance, /不要自动重发/u)
  const shareDesc = specsA.get('album_share').description
  assert.match(shareDesc, /遇到分享频率限制或冷却时/u)
  assert.match(shareDesc, /绝不要说出「分享额度」「限额」「分享次数」「系统限制」或精确恢复时间点/u)
  assert.match(shareDesc, /不要自动重发/u)
  assert.equal((await listDeliveries(album1)).length, 3)
  assert.equal(sessionA.photoSteps(4).length, 0)

  // Host-injected-only fields are rejected; missing trusted session never fetches.
  const badArgs = await callModelTool(specsA, 'album_share', {
    candidate_ref: candA, album_id: album1,
  }, agentA, 5)
  assert.equal(badArgs.ok, false)
  assert.equal(badArgs.error.code, 'invalid_argument')
  const fetchCountBefore = fetchLog.length
  const missingSession = JSON.parse(await specsA.get('album_share').execute(
    { candidate_ref: candA }, { agent: { id: 'agent-shared' }, turn: 5, signal: new AbortController().signal },
  ))
  assert.equal(missingSession.ok, false)
  // FIX-01A host guard rejects the exec before any Core fetch.
  assert.equal(missingSession.error.code, 'forbidden')
  assert.equal(fetchLog.length, fetchCountBefore)

  // Host rechecks pause and context revision before submitting the append.
  const sessionF = new MockShareSession('sess-album-share-f')
  const agentF = { id: 'agent-shared', session: sessionF }
  const searchT1 = await callModelTool(specsA, 'album_search', {
    character_id: cid1, mode: 'try_on', keywords: ['礼服'], limit: 1,
  }, agentF, 1)
  assert.equal(searchT1.ok, true)
  assert.equal(searchT1.data.items.length, 1)
  const shareT1 = await callModelTool(specsA, 'album_share', {
    candidate_ref: searchT1.data.items[0].candidate_ref,
  }, agentF, 1)
  assert.equal(shareT1.ok, true)
  assert.equal(shareT1.data.status, 'reserved')
  const deliverAlbum1BeforePause = await listDeliveries(album1)
  const pausedDelivery = deliverAlbum1BeforePause.find(item => item.kind === 'try_on')
  assert.ok(pausedDelivery)
  sessionF.seedAssistant(1, '试穿照来了。')
  const pauseRes = await mgrJson('PUT', `/v2/characters/${cid1}/album`, 'pause-album1', {
    sharing: { enabled: false, daily_limit: 2, daily_window_minutes: 35, try_on_limit: 3, try_on_window_minutes: 120 },
    generation: { agent_enabled: false },
  }, { 'If-Match': '"1"' })
  assert.equal(pauseRes.status, 200, JSON.stringify(pauseRes.json))
  await fireTurnStopping(pluginA, agentF, 1)
  assert.equal(sessionF.photoSteps(1).length, 0)
  const pausedAfter = (await listDeliveries(album1)).find(item => item.delivery_id === pausedDelivery.delivery_id)
  assert.equal(pausedAfter.status, 'released')
  assert.equal(pausedAfter.reason, 'sharing_paused')
  assert.equal((await getUsage(cid1)).share_windows.try_on.used, 0)
  const resumeRes = await mgrJson('PUT', `/v2/characters/${cid1}/album`, 'resume-album1', {
    sharing: { enabled: true, daily_limit: 2, daily_window_minutes: 35, try_on_limit: 3, try_on_window_minutes: 120 },
    generation: { agent_enabled: false },
  }, { 'If-Match': '"2"' })
  assert.equal(resumeRes.status, 200, JSON.stringify(resumeRes.json))

  const sessionG = new MockShareSession('sess-album-share-g')
  const agentG = { id: 'agent-shared', session: sessionG }
  const searchT2 = await callModelTool(specsA, 'album_search', {
    character_id: cid1, mode: 'try_on', keywords: ['二号'], limit: 2,
  }, agentG, 1)
  assert.equal(searchT2.ok, true)
  const secondTry = searchT2.data.items.find(item => item.visual_summary.includes('二号'))
  assert.ok(secondTry)
  const shareT2 = await callModelTool(specsA, 'album_share', {
    candidate_ref: secondTry.candidate_ref,
  }, agentG, 1)
  assert.equal(shareT2.ok, true)
  const contextDelivery = (await listDeliveries(album1)).find(item => item.status === 'reserved' && item.kind === 'try_on')
  assert.ok(contextDelivery)
  sessionG.seedAssistant(1, '第二张试穿。')
  const contextChangeRes = await mgrJson('PUT', `/v2/characters/${cid1}/album`, 'context-album1', {
    sharing: { enabled: true, daily_limit: 2, daily_window_minutes: 36, try_on_limit: 3, try_on_window_minutes: 120 },
    generation: { agent_enabled: false },
  }, { 'If-Match': '"3"' })
  assert.equal(contextChangeRes.status, 200, JSON.stringify(contextChangeRes.json))
  await fireTurnStopping(pluginA, agentG, 1)
  assert.equal(sessionG.photoSteps(1).length, 0)
  const contextAfter = (await listDeliveries(album1)).find(item => item.delivery_id === contextDelivery.delivery_id)
  assert.equal(contextAfter.status, 'released')
  assert.equal(contextAfter.reason, 'context_changed')

  const sessionH = new MockShareSession('sess-album-share-h')
  const agentH = { id: 'agent-shared', session: sessionH }
  const searchT3 = await callModelTool(specsA, 'album_search', {
    character_id: cid1, mode: 'try_on', keywords: ['三号'], limit: 5,
  }, agentH, 1)
  assert.equal(searchT3.ok, true)
  const thirdTry = searchT3.data.items.find(item => item.visual_summary.includes('三号'))
  assert.ok(thirdTry)
  const shareT3 = await callModelTool(specsA, 'album_share', {
    candidate_ref: thirdTry.candidate_ref,
  }, agentH, 1)
  assert.equal(shareT3.ok, true)
  const expiredDelivery = (await listDeliveries(album1)).find(item =>
    item.status === 'reserved' && item.kind === 'try_on')
  assert.ok(expiredDelivery)
  const expiredLedgerEntry = pluginA.mounted.shareLedger.all().find(entry =>
    entry.deliveryId === expiredDelivery.delivery_id)
  assert.ok(expiredLedgerEntry)
  pluginA.mounted.shareLedger.set(expiredLedgerEntry.opKey, { leaseExpiresMs: Date.now() - 1000 })
  sessionH.seedAssistant(1, '第三张试穿。')
  await fireTurnStopping(pluginA, agentH, 1)
  assert.equal(sessionH.photoSteps(1).length, 0)
  const expiredAfter = (await listDeliveries(album1)).find(item =>
    item.delivery_id === expiredDelivery.delivery_id)
  assert.equal(expiredAfter.status, 'released')
  assert.equal(expiredAfter.reason, 'lease_expired')

  // Real DSH host without read-back can only prove hand-off (best_effort).
  const sessionC = new MockShareSession('sess-album-share-c')
  sessionC.hideReadback = true
  const agentC = { id: 'agent-shared', session: sessionC }
  const searchC2 = await callModelTool(specsA, 'album_search', {
    character_id: cid2, scene: '阳台', keywords: ['一号'], limit: 1,
  }, agentC, 1)
  assert.equal(searchC2.ok, true)
  const shareC2 = await callModelTool(specsA, 'album_share', {
    candidate_ref: searchC2.data.items[0].candidate_ref,
  }, agentC, 1)
  assert.equal(shareC2.ok, true)
  sessionC.seedAssistant(1, '阳台照片来了。')
  await fireTurnStopping(pluginA, agentC, 1)
  assert.equal(sessionC.photoSteps(1).length, 1)
  let album2Deliveries = await listDeliveries(album2)
  assert.equal(album2Deliveries.length, 1)
  assert.equal(album2Deliveries[0].status, 'handed_off')
  assert.equal(album2Deliveries[0].evidence_level, 'best_effort')
  assert.ok(album2Deliveries[0].handed_off_at)
  assert.equal(album2Deliveries[0].confirmed_at, undefined)

  // Process interruption after the durable claim barrier: no append, restart
  // reports unknown instead of retrying the send.
  const sessionD = new MockShareSession('sess-album-share-d')
  const agentD = { id: 'agent-shared', session: sessionD }
  const searchD = await callModelTool(specsA, 'album_search', {
    character_id: cid2, scene: '书桌', keywords: ['二号'], limit: 1,
  }, agentD, 1)
  const shareD = await callModelTool(specsA, 'album_share', {
    candidate_ref: searchD.data.items[0].candidate_ref,
  }, agentD, 1)
  assert.equal(shareD.ok, true)
  album2Deliveries = await listDeliveries(album2)
  assert.equal(album2Deliveries.length, 2)
  const dCrashClaim = album2Deliveries.find(item => item.version_id === q2.version_id)
  assert.ok(dCrashClaim)
  sessionD.seedAssistant(1, '好的。')
  depsA.shareHooks.afterClaim = async () => { throw new Error('simulated crash after claim') }
  await fireTurnStopping(pluginA, agentD, 1)
  depsA.shareHooks.afterClaim = null
  assert.equal(sessionD.photoSteps(1).length, 0)
  assert.equal((await listDeliveries(album2)).find(item => item.delivery_id === dCrashClaim.delivery_id).status, 'reserved')
  const ledgerAfterCrash = JSON.parse(fs.readFileSync(ledgerPath, 'utf8'))
  const claimedEntry = ledgerAfterCrash.entries.find(entry => entry.deliveryId === dCrashClaim.delivery_id)
  assert.equal(claimedEntry.stage, 'handoff_claimed')
  assert.equal(claimedEntry.outcomeReported, false)
  pluginA.mounted.cleanup()

  // Restart: claimed entry becomes unknown; then a completed handoff whose R13
  // receipt was lost is re-reported on the next restart without appending again.
  let failOutcomesOnce = false
  const fetchB = async (url, options = {}) => {
    const u = new URL(String(url))
    if (failOutcomesOnce && /\/outcomes$/u.test(u.pathname)) {
      failOutcomesOnce = false
      throw new Error('simulated lost receipt')
    }
    return fetch(url, options)
  }
  const depsB = { fetchImpl: fetchB, shareHooks: {} }
  const pluginB = mountSharePlugin({
    baseUrl, hostToken: tokens.host, shareStatePath: ledgerPath, baseDeps: depsB,
  })
  await pluginB.mounted.shareRecovery
  assert.equal(
    (await listDeliveries(album2)).find(item => item.delivery_id === dCrashClaim.delivery_id).status,
    'unknown',
  )
  assert.equal(sessionD.photoSteps(1).length, 0)
  const sessionE = new MockShareSession('sess-album-share-e')
  const agentE = { id: 'agent-shared', session: sessionE }
  const searchE = await callModelTool(pluginB.specs, 'album_search', {
    character_id: cid2, scene: '卧室', keywords: ['三号'], limit: 1,
  }, agentE, 1)
  const shareE = await callModelTool(pluginB.specs, 'album_share', {
    candidate_ref: searchE.data.items[0].candidate_ref,
  }, agentE, 1)
  assert.equal(shareE.ok, true)
  album2Deliveries = await listDeliveries(album2)
  assert.equal(album2Deliveries.length, 3)
  const dLost = album2Deliveries.find(item => item.version_id === q3.version_id)
  assert.ok(dLost)
  sessionE.seedAssistant(1, '好。')
  failOutcomesOnce = true
  await fireTurnStopping(pluginB, agentE, 1)
  assert.equal(failOutcomesOnce, false, 'expected the outcome POST to fail once')
  assert.equal(sessionE.photoSteps(1).length, 1)
  assert.equal(
    (await listDeliveries(album2)).find(item => item.delivery_id === dLost.delivery_id).status,
    'reserved',
  )
  const ledgerAfterLost = JSON.parse(fs.readFileSync(ledgerPath, 'utf8'))
  const lostEntry = ledgerAfterLost.entries.find(entry => entry.deliveryId === dLost.delivery_id)
  assert.equal(lostEntry.stage, 'handoff_done')
  assert.equal(lostEntry.outcomeReported, false)
  pluginB.mounted.cleanup()

  const pluginC = mountSharePlugin({
    baseUrl, hostToken: tokens.host, shareStatePath: ledgerPath,
    baseDeps: { fetchImpl: fetch, shareHooks: {} },
  })
  await pluginC.mounted.shareRecovery
  album2Deliveries = await listDeliveries(album2)
  const dLostAfter = album2Deliveries.find(item => item.delivery_id === dLost.delivery_id)
  // Restart re-reports the recorded hand-off, never upgrading it to channel.
  assert.equal(dLostAfter.status, 'handed_off')
  assert.equal(dLostAfter.evidence_level, 'best_effort')
  assert.ok(dLostAfter.handed_off_at)
  assert.equal(dLostAfter.confirmed_at, undefined)
  assert.equal(sessionE.photoSteps(1).length, 1)
  const dCrashAfter = album2Deliveries.find(item => item.delivery_id === dCrashClaim.delivery_id)
  assert.equal(dCrashAfter.status, 'unknown')
  assert.equal(sessionD.photoSteps(1).length, 0)
  const recoveryAgain = await pluginC.mounted.recoverShares()
  assert.equal(recoveryAgain.reported, 0)
  assert.equal((await listDeliveries(album2)).length, 3)
  assert.equal(sessionA.photoSteps(1).length, 1)
  assert.equal(sessionA.photoSteps(2).length, 1)
  assert.equal(sessionB.photoSteps(2).length, 1)
  const finalLedger = JSON.parse(fs.readFileSync(ledgerPath, 'utf8'))
  for (const entry of finalLedger.entries.filter(item => item.deliveryId)) {
    assert.equal(entry.outcomeReported, true, `unreported ledger entry ${entry.deliveryId} stage=${entry.stage}`)
  }
  pluginC.mounted.cleanup()
  assert.ok(fs.existsSync(ledgerPath))

  // === Batch B regression scenarios ======================================
  const mkBatchAlbum = async (name, dailyLimit, photos) => {
    const created = await createCharacterAlbum(name, dailyLimit)
    const uploaded = []
    for (let i = 0; i < photos.length; i++) {
      const p = photos[i]
      uploaded.push(await uploadDaily(
        created.albumId, p.source, p.summary,
        [40 + ((uploadSeq * 17) % 180), 60 + ((uploadSeq * 31) % 150), 90 + ((uploadSeq * 13) % 120)],
        p.scene || 'bed',
      ))
    }
    return { ...created, photos: uploaded }
  }
  const b1 = await mkBatchAlbum('批B1', 6, [
    { source: 'b1:a', summary: '青柠跨会话一', scene: 'bed' },
    { source: 'b1:b', summary: '青柠跨会话二', scene: 'bed' },
  ])
  const b2 = await mkBatchAlbum('批B2', 7, [
    { source: 'b2:a', summary: '异常中断一', scene: 'kitchen' },
    { source: 'b2:b', summary: '异常中断二', scene: 'bed' },
    { source: 'b2:c', summary: '会话销毁一', scene: 'sofa' },
  ])
  const b3 = await mkBatchAlbum('批B3', 8, [
    { source: 'b3:a', summary: '重启引用一', scene: 'balcony' },
    { source: 'b3:b', summary: '重启引用二', scene: 'desk' },
  ])
  const b4 = await mkBatchAlbum('批B4', 9, [
    { source: 'b4:a', summary: '拒图一', scene: 'bed' },
    { source: 'b4:b', summary: '拒图二', scene: 'bed' },
    { source: 'b4:c', summary: '拒图三', scene: 'bed' },
  ])
  const b5 = await mkBatchAlbum('批B5', 10, [
    { source: 'b5:a', summary: '撤图一', scene: 'bed' },
    { source: 'b5:b', summary: '中止二', scene: 'kitchen' },
    { source: 'b5:c', summary: '租约三', scene: 'balcony' },
  ])
  const b6 = await mkBatchAlbum('批B6', 11, [
    { source: 'b6:a', summary: '文字一', scene: 'desk' },
  ])
  const b7 = await mkBatchAlbum('批B7', 12, [
    { source: 'b7:a', summary: '防重一', scene: 'bed' },
  ])
  const b8 = await mkBatchAlbum('批B8', 13, [
    { source: 'b8:a', summary: '权限一', scene: 'bed' },
  ])
  await bindExtraHost({
    token: tokens.hostB, key: 'host-b-batch',
    albums: [b1, b2, b3, b4, b5, b6, b7].map(item => item.albumId),
    scopes: () => '["read","deliver"]',
  })
  await bindExtraHost({
    token: tokens.hostRead, key: 'host-read-scope',
    albums: [b8.albumId], scopes: () => '["read"]',
  })
  await bindExtraHost({
    token: tokens.hostEmpty, key: 'host-empty-scope',
    albums: [b8.albumId], scopes: () => '[]',
  })
  await bindExtraHost({
    token: tokens.hostImport, key: 'host-import-scope',
    albums: [b8.albumId], scopes: () => '["import"]',
  })

  const runPreStep = async (plugin, agent, turn, text) => {
    return harnessRunPreStep(plugin, agent, turn, text)
  }
  const emitAgentEvent = async (plugin, event, payload) => {
    for (const handler of [...(plugin.listeners.get(event) || [])]) await handler(payload)
  }
  const runTurnStoppingWithSignal = async (plugin, agent, turn, signal) => {
    for (const handler of [...(plugin.listeners.get('agent/turn-stopping') || [])]) {
      await handler({ agent, turn, signal })
    }
  }
  const searchKeyword = (specs, cid, keyword) =>
    callModelTool(specs, 'album_search', { character_id: cid, keywords: [keyword], limit: 1 }, { id: 'unused' }, 0)

  // B1.1 same agent id across two sessions with two pending share plans.
  {
    const lPath = path.join(root, 'batch-b1-ledger.json')
    const plugin = mountSharePlugin({
      baseUrl, hostToken: tokens.hostB, shareStatePath: lPath,
      baseDeps: { fetchImpl: fetch, shareHooks: {} },
    })
    await plugin.mounted.shareRecovery
    const s1 = new MockShareSession('sess-b1-one')
    const s2 = new MockShareSession('sess-b1-two')
    const a1 = { id: 'agent-b1-shared', session: s1 }
    const a2 = { id: 'agent-b1-shared', session: s2 }
    const sr1 = await callModelTool(plugin.specs, 'album_search', {
      character_id: b1.cid, keywords: ['青柠跨会话一'], limit: 1,
    }, a1, 1)
    const sr2 = await callModelTool(plugin.specs, 'album_search', {
      character_id: b1.cid, keywords: ['青柠跨会话二'], limit: 1,
    }, a2, 1)
    assert.equal(sr1.ok, true)
    assert.equal(sr2.ok, true)
    const sh1 = await callModelTool(plugin.specs, 'album_share', { candidate_ref: sr1.data.items[0].candidate_ref }, a1, 1)
    const sh2 = await callModelTool(plugin.specs, 'album_share', { candidate_ref: sr2.data.items[0].candidate_ref }, a2, 1)
    assert.equal(sh1.ok, true)
    assert.equal(sh2.ok, true)
    assert.equal((await listDeliveries(b1.albumId)).length, 2)
    s1.seedAssistant(1, '给你的第一张。')
    s2.seedAssistant(1, '给你的第二张。')
    await fireTurnStopping(plugin, a1, 1)
    await fireTurnStopping(plugin, a2, 1)
    assert.equal(s1.photoSteps(1).length, 1)
    assert.equal(s2.photoSteps(1).length, 1)
    const ds = await listDeliveries(b1.albumId)
    assert.equal(ds.length, 2)
    assert.ok(ds.every(item => item.status === 'handed_off' && item.evidence_level === 'best_effort'))
    // No-session call remains unauthenticated and never fetches.
    const noSession = JSON.parse(await plugin.specs.get('album_share').execute(
      { candidate_ref: sr1.data.items[0].candidate_ref },
      { agent: { id: 'agent-b1-shared' }, turn: 2, signal: new AbortController().signal },
    ))
    assert.equal(noSession.ok, false)
    // FIX-01A: the host mount guard rejects any exec that is not the bound
    // Agent/session before session-auth work runs.
    assert.equal(noSession.error.code, 'forbidden')
    plugin.mounted.cleanup()
  }

  // B1.2 error/disposed interrupts release pending V2 reservations and never leak to a new session.
  {
    const lPath = path.join(root, 'batch-b2-ledger.json')
    const plugin = mountSharePlugin({
      baseUrl, hostToken: tokens.hostB, shareStatePath: lPath,
      baseDeps: { fetchImpl: fetch, shareHooks: {} },
    })
    await plugin.mounted.shareRecovery
    const sErr = new MockShareSession('sess-b2-err')
    const aErr = { id: 'agent-b2-shared', session: sErr }
    const srErr = await callModelTool(plugin.specs, 'album_search', {
      character_id: b2.cid, keywords: ['异常中断一'], limit: 1,
    }, aErr, 1)
    const shErr = await callModelTool(plugin.specs, 'album_share', {
      candidate_ref: srErr.data.items[0].candidate_ref,
    }, aErr, 1)
    assert.equal(shErr.ok, true)
    assert.equal((await listDeliveries(b2.albumId))[0].status, 'reserved')
    await emitAgentEvent(plugin, 'agent/error', { agent: aErr, turn: 1 })
    assert.equal((await listDeliveries(b2.albumId))[0].status, 'released')
    const sNew = new MockShareSession('sess-b2-new')
    const aNew = { id: 'agent-b2-shared', session: sNew }
    const srNew = await callModelTool(plugin.specs, 'album_search', {
      character_id: b2.cid, keywords: ['异常中断二'], limit: 1,
    }, aNew, 1)
    const shNew = await callModelTool(plugin.specs, 'album_share', {
      candidate_ref: srNew.data.items[0].candidate_ref,
    }, aNew, 1)
    assert.equal(shNew.ok, true)
    sNew.seedAssistant(1, '新会话正常回复。')
    await fireTurnStopping(plugin, aNew, 1)
    assert.equal(sErr.photoSteps(1).length, 0)
    assert.equal(sNew.photoSteps(1).length, 1)
    const afterExt = await listDeliveries(b2.albumId)
    assert.equal(afterExt.find(item => item.version_id === b2.photos[1].version_id).status, 'handed_off')
    // agent/disposed also releases its reserved V2 plan.
    const sDisp = new MockShareSession('sess-b2-disposed')
    const aDisp = { id: 'agent-b2-shared', session: sDisp }
    const srDisp = await callModelTool(plugin.specs, 'album_search', {
      character_id: b2.cid, keywords: ['会话销毁一'], limit: 1,
    }, aDisp, 1)
    const shDisp = await callModelTool(plugin.specs, 'album_share', {
      candidate_ref: srDisp.data.items[0].candidate_ref,
    }, aDisp, 1)
    assert.equal(shDisp.ok, true)
    await emitAgentEvent(plugin, 'agent/disposed', { agent: aDisp })
    const dispDelivery = (await listDeliveries(b2.albumId)).find(item =>
      item.version_id === b2.photos[2].version_id)
    assert.equal(dispDelivery.status, 'released')
    assert.equal(sDisp.photoSteps(1).length, 0)
    plugin.mounted.cleanup()
  }

  // B1.3 restart short refs never silently point at another photo.
  {
    const lPath = path.join(root, 'batch-b3-ledger.json')
    const pluginR1 = mountSharePlugin({
      baseUrl, hostToken: tokens.hostB, shareStatePath: lPath,
      baseDeps: { fetchImpl: fetch, shareHooks: {} },
    })
    await pluginR1.mounted.shareRecovery
    const sessR = new MockShareSession('sess-b3-restart')
    const agentR = { id: 'agent-b3-shared', session: sessR }
    const srOld = await callModelTool(pluginR1.specs, 'album_search', {
      character_id: b3.cid, keywords: ['重启引用一'], limit: 1,
    }, agentR, 1)
    assert.equal(srOld.ok, true)
    const oldRef = srOld.data.items[0].candidate_ref
    pluginR1.mounted.cleanup()
    const pluginR2 = mountSharePlugin({
      baseUrl, hostToken: tokens.hostB, shareStatePath: lPath,
      baseDeps: { fetchImpl: fetch, shareHooks: {} },
    })
    await pluginR2.mounted.shareRecovery
    const srNew = await callModelTool(pluginR2.specs, 'album_search', {
      character_id: b3.cid, keywords: ['重启引用二'], limit: 1,
    }, agentR, 1)
    assert.equal(srNew.ok, true)
    const newRef = srNew.data.items[0].candidate_ref
    assert.notEqual(newRef, oldRef)
    const oldShare = await callModelTool(pluginR2.specs, 'album_share', {
      candidate_ref: oldRef,
    }, agentR, 1)
    assert.equal(oldShare.ok, false)
    assert.equal(oldShare.error.code, 'stale_candidate')
    assert.equal((await listDeliveries(b3.albumId)).length, 0)
    pluginR2.mounted.cleanup()
  }

  // B2.1/2/3 allowMedia=false, prompt_hint_only, and explicit user decline / resend intent.
  {
    const pNoMedia = mountSharePlugin({
      baseUrl, hostToken: tokens.hostB, shareStatePath: path.join(root, 'batch-b4-nomedia.json'),
      baseDeps: { fetchImpl: fetch, shareHooks: {} },
      config: { allowMedia: false },
    })
    await pNoMedia.mounted.shareRecovery
    const sessNM = new MockShareSession('sess-b4-nomedia')
    const agentNM = { id: 'agent-b4-nomedia', session: sessNM }
    const srNM = await callModelTool(pNoMedia.specs, 'album_search', {
      character_id: b4.cid, keywords: ['拒图一'], limit: 1,
    }, agentNM, 1)
    assert.equal(srNM.ok, true)
    const shNM = await callModelTool(pNoMedia.specs, 'album_share', {
      candidate_ref: srNM.data.items[0].candidate_ref,
    }, agentNM, 1)
    assert.equal(shNM.ok, false)
    assert.equal(shNM.error.code, 'forbidden')
    sessNM.seedAssistant(1, '只看文字。')
    await fireTurnStopping(pNoMedia, agentNM, 1)
    assert.equal(sessNM.photoSteps(1).length, 0)
    assert.equal((await listDeliveries(b4.albumId)).length, 0)
    pNoMedia.mounted.cleanup()

    const pHint = mountSharePlugin({
      baseUrl, hostToken: tokens.hostB, shareStatePath: path.join(root, 'batch-b4-hint.json'),
      baseDeps: { fetchImpl: fetch, shareHooks: {} },
      config: { appendMode: 'prompt_hint_only' },
    })
    await pHint.mounted.shareRecovery
    const sessHint = new MockShareSession('sess-b4-hint')
    const agentHint = { id: 'agent-b4-hint', session: sessHint }
    const srHint = await callModelTool(pHint.specs, 'album_search', {
      character_id: b4.cid, keywords: ['拒图二'], limit: 1,
    }, agentHint, 1)
    assert.equal(srHint.ok, true)
    const shHint = await callModelTool(pHint.specs, 'album_share', {
      candidate_ref: srHint.data.items[0].candidate_ref,
    }, agentHint, 1)
    assert.equal(shHint.ok, false)
    assert.equal(shHint.error.code, 'forbidden')
    sessHint.seedAssistant(1, '仅提示模式。')
    await fireTurnStopping(pHint, agentHint, 1)
    assert.equal(sessHint.photoSteps(1).length, 0)
    assert.equal((await listDeliveries(b4.albumId)).length, 0)
    pHint.mounted.cleanup()

    const pIntent = mountSharePlugin({
      baseUrl, hostToken: tokens.hostB, shareStatePath: path.join(root, 'batch-b4-intent.json'),
      baseDeps: { fetchImpl: fetch, shareHooks: {} },
    })
    await pIntent.mounted.shareRecovery
    const sessI = new MockShareSession('sess-b4-intent')
    const agentI = { id: 'agent-b4-intent', session: sessI }
    await pIntent.harness.bindAgent(agentI, b4.albumId, b4.cid)
    await runPreStep(pIntent, agentI, 1, '发张照片给我')
    const srI1 = await callModelTool(pIntent.specs, 'album_search', {
      character_id: b4.cid, keywords: ['拒图三'], limit: 1,
    }, agentI, 1)
    const share = agentI.__harnessTools.get('album_share')
    const withoutTurn = async agent => JSON.parse(await share.execute({
      candidate_ref: srI1.data.items[0].candidate_ref,
    }, { agent }))
    assert.equal((await withoutTurn({ ...agentI, session: new MockShareSession('other') })).error.code, 'forbidden')
    assert.equal((await withoutTurn({ ...agentI })).error.code, 'forbidden')
    agentI.turn = 2
    assert.equal((await withoutTurn(agentI)).error.code, 'service_unavailable')
    delete agentI.turn
    const shI1 = await withoutTurn(agentI)
    assert.equal(shI1.ok, true)
    sessI.seedAssistant(1, '第一张。')
    await fireTurnStopping(pIntent, agentI, 1)
    agentI.turn = 1
    assert.deepEqual((await withoutTurn(agentI)).error, {
      code: 'service_unavailable', retryable: false, next_action: 'continue_chat',
    })
    assert.match(pIntent.logs.at(-1), /: share_turn_missing$/u)
    delete agentI.turn
    const dc1 = await listDeliveries(b4.albumId)
    assert.equal(dc1.length, 1)
    assert.equal(dc1[0].status, 'handed_off')
    assert.equal(dc1[0].evidence_level, 'best_effort')

    await runPreStep(pIntent, agentI, 2, '只聊文字，不要再发图')
    const recallDecline = await callModelTool(pIntent.specs, 'album_search', {
      character_id: b4.cid, mode: 'recall', limit: 1,
    }, agentI, 2)
    assert.equal(recallDecline.ok, true)
    const deniedResend = await callModelTool(pIntent.specs, 'album_share', {
      candidate_ref: recallDecline.data.items[0].candidate_ref,
      resend_of: recallDecline.data.items[0].delivery_ref,
    }, agentI, 2)
    assert.equal(deniedResend.ok, false)
    assert.equal(deniedResend.error.code, 'resend_denied')
    sessI.seedAssistant(2, '好，只聊文字。')
    await fireTurnStopping(pIntent, agentI, 2)
    assert.equal(sessI.photoSteps(2).length, 0)
    assert.equal((await listDeliveries(b4.albumId)).length, 1)

    await runPreStep(pIntent, agentI, 3, '把刚才那张重发一下')
    const recallAllow = await callModelTool(pIntent.specs, 'album_search', {
      character_id: b4.cid, mode: 'recall', limit: 1,
    }, agentI, 3)
    const allowedResend = await callModelTool(pIntent.specs, 'album_share', {
      candidate_ref: recallAllow.data.items[0].candidate_ref,
      resend_of: recallAllow.data.items[0].delivery_ref,
    }, agentI, 3)
    assert.equal(allowedResend.ok, true)
    assert.equal(allowedResend.data.status, 'reserved')
    sessI.seedAssistant(3, '好，重发。')
    await fireTurnStopping(pIntent, agentI, 3)
    assert.equal(sessI.photoSteps(3).length, 1)
    const dc3 = await listDeliveries(b4.albumId)
    assert.equal(dc3.length, 2)
    assert.ok(dc3.some(item => item.kind === 'resend' && item.status === 'handed_off'))
    pIntent.mounted.cleanup()
  }

  // B2.4 R08 revoke after R12 blocks handoff; B2.5 cancellation/lease rechecked after async R04.
  {
    const pRevoke = mountSharePlugin({
      baseUrl, hostToken: tokens.hostB, shareStatePath: path.join(root, 'batch-b5-revoke.json'),
      baseDeps: { fetchImpl: fetch, shareHooks: {} },
    })
    await pRevoke.mounted.shareRecovery
    const sessRev = new MockShareSession('sess-b5-revoke')
    const agentRev = { id: 'agent-b5-revoke', session: sessRev }
    const srRev = await callModelTool(pRevoke.specs, 'album_search', {
      character_id: b5.cid, keywords: ['撤图一'], limit: 1,
    }, agentRev, 1)
    const shRev = await callModelTool(pRevoke.specs, 'album_share', {
      candidate_ref: srRev.data.items[0].candidate_ref,
    }, agentRev, 1)
    assert.equal(shRev.ok, true)
    const revDel = (await listDeliveries(b5.albumId)).find(item => item.status === 'reserved')
    assert.ok(revDel)
    const revInfo = await mgrJson('POST', `/v2/albums/${b5.albumId}/photos/search`, null, {
      version_id: b5.photos[0].version_id,
    })
    assert.equal(revInfo.status, 200)
    const revNum = revInfo.json.data.items[0].revision ?? 1
    const revokeRes = await mgrJson('DELETE',
      `/v2/albums/${b5.albumId}/photos/${b5.photos[0].version_id}`,
      'batch-b-r08-revoke', undefined, { 'If-Match': `"${revNum}"` })
    assert.equal(revokeRes.status, 200, JSON.stringify(revokeRes.json))
    sessRev.seedAssistant(1, '撤图前已经准备。')
    await fireTurnStopping(pRevoke, agentRev, 1)
    assert.equal(sessRev.photoSteps(1).length, 0)
    const revAfter = (await listDeliveries(b5.albumId)).find(item => item.delivery_id === revDel.delivery_id)
    assert.equal(revAfter.status, 'released')
    assert.equal(revAfter.reason, 'attachment_rejected')
    pRevoke.mounted.cleanup()

    // Cancel during async R04: release reservation and never append.
    let armed = false
    let startedResolve = null
    let gateResolve = null
    let gate = Promise.resolve()
    let started = Promise.resolve()
    const fetchSlow = async (url, options = {}) => {
      const u = new URL(String(url))
      if (armed && (options.method || 'GET') === 'GET' && /^\/v2\/characters\/[^/]+\/album$/u.test(u.pathname)) {
        armed = false
        startedResolve?.()
        await gate
      }
      return fetch(url, options)
    }
    const pAbort = mountSharePlugin({
      baseUrl, hostToken: tokens.hostB, shareStatePath: path.join(root, 'batch-b5-abort.json'),
      baseDeps: { fetchImpl: fetchSlow, shareHooks: {} },
    })
    await pAbort.mounted.shareRecovery
    const sessAb = new MockShareSession('sess-b5-abort')
    const agentAb = { id: 'agent-b5-abort', session: sessAb }
    const srAb = await callModelTool(pAbort.specs, 'album_search', {
      character_id: b5.cid, keywords: ['中止二'], limit: 1,
    }, agentAb, 1)
    const shAb = await callModelTool(pAbort.specs, 'album_share', {
      candidate_ref: srAb.data.items[0].candidate_ref,
    }, agentAb, 1)
    assert.equal(shAb.ok, true)
    sessAb.seedAssistant(1, '中止测试。')
    started = new Promise(resolve => { startedResolve = resolve })
    gate = new Promise(resolve => { gateResolve = resolve })
    armed = true
    const abortCtrl = new AbortController()
    const abortTurn = runTurnStoppingWithSignal(pAbort, agentAb, 1, abortCtrl.signal)
    await started
    abortCtrl.abort()
    gateResolve()
    await abortTurn
    assert.equal(sessAb.photoSteps(1).length, 0)
    const abDel = (await listDeliveries(b5.albumId)).find(item =>
      item.version_id === b5.photos[1].version_id)
    assert.equal(abDel.status, 'released')
    pAbort.mounted.cleanup()

    // Lease expiry during async R04: recheck clock after await and release.
    armed = false
    const pLease = mountSharePlugin({
      baseUrl, hostToken: tokens.hostB, shareStatePath: path.join(root, 'batch-b5-lease.json'),
      baseDeps: { fetchImpl: fetchSlow, shareHooks: {} },
    })
    await pLease.mounted.shareRecovery
    const sessLe = new MockShareSession('sess-b5-lease')
    const agentLe = { id: 'agent-b5-lease', session: sessLe }
    const srLe = await callModelTool(pLease.specs, 'album_search', {
      character_id: b5.cid, keywords: ['租约三'], limit: 1,
    }, agentLe, 1)
    const shLe = await callModelTool(pLease.specs, 'album_share', {
      candidate_ref: srLe.data.items[0].candidate_ref,
    }, agentLe, 1)
    assert.equal(shLe.ok, true)
    sessLe.seedAssistant(1, '租约测试。')
    started = new Promise(resolve => { startedResolve = resolve })
    gate = new Promise(resolve => { gateResolve = resolve })
    armed = true
    const realNow = Date.now
    let clockOffset = 0
    Date.now = () => realNow() + clockOffset
    try {
      const leaseTurn = fireTurnStopping(pLease, agentLe, 1)
      await started
      clockOffset = 310000
      gateResolve()
      await leaseTurn
    } finally {
      Date.now = realNow
    }
    assert.equal(sessLe.photoSteps(1).length, 0)
    const leaseDel = (await listDeliveries(b5.albumId)).find(item =>
      item.version_id === b5.photos[2].version_id)
    assert.equal(leaseDel.status, 'released')
    assert.equal(leaseDel.reason, 'lease_expired')
    pLease.mounted.cleanup()
  }

  // B3 text-only readback must never be reported as handed_off/confirmed. It
  // proves nothing about the original attachment, so the outcome is unknown:
  // the original lease is respected and nothing is auto-resent.
  {
    const pText = mountSharePlugin({
      baseUrl, hostToken: tokens.hostB, shareStatePath: path.join(root, 'batch-b6-ledger.json'),
      baseDeps: { fetchImpl: fetch, shareHooks: {} },
    })
    await pText.mounted.shareRecovery
    const sessT = new MockShareSession('sess-b6-text')
    const agentT = { id: 'agent-b6-text', session: sessT }
    const srT = await callModelTool(pText.specs, 'album_search', {
      character_id: b6.cid, keywords: ['文字一'], limit: 1,
    }, agentT, 1)
    const shT = await callModelTool(pText.specs, 'album_share', {
      candidate_ref: srT.data.items[0].candidate_ref,
    }, agentT, 1)
    assert.equal(shT.ok, true)
    sessT.seedAssistant(1, '只有文字的持久消息。')
    const origEventAt = sessT.eventAt.bind(sessT)
    sessT.eventAt = (seq) => {
      const ev = origEventAt(seq)
      if (ev && ev.type === 'assistant/message') {
        return {
          ...ev,
          data: {
            ...ev.data,
            message: {
              ...ev.data.message,
              content: [{ type: 'text', text: '只有文字，没有图片块。' }],
            },
          },
        }
      }
      return ev
    }
    await fireTurnStopping(pText, agentT, 1)
    const textDelivery = (await listDeliveries(b6.albumId))[0]
    assert.equal(textDelivery.status, 'unknown')
    assert.equal(textDelivery.reason, 'handoff_unverified')
    assert.equal(textDelivery.evidence_level, undefined)
    assert.equal(textDelivery.confirmed_at, undefined)
    assert.notEqual(textDelivery.status, 'handed_off')
    assert.notEqual(textDelivery.status, 'confirmed')
    assert.equal(sessT.photoSteps(1).length, 1, 'never auto-resend after an unproven read-back')
    pText.mounted.cleanup()
  }

  // B4 two independent plugin instances on one ledger path never append twice.
  {
    const lPath = path.join(root, 'batch-b7-ledger.json')
    const depsX = { fetchImpl: fetch, shareHooks: {} }
    const depsY = { fetchImpl: fetch, shareHooks: {} }
    const pluginX = mountSharePlugin({
      baseUrl, hostToken: tokens.hostB, shareStatePath: lPath, baseDeps: depsX,
    })
    const pluginY = mountSharePlugin({
      baseUrl, hostToken: tokens.hostB, shareStatePath: lPath, baseDeps: depsY,
    })
    await Promise.all([pluginX.mounted.shareRecovery, pluginY.mounted.shareRecovery])
    const sessDup = new MockShareSession('sess-b7-dup')
    const agentDup = { id: 'agent-b7-shared', session: sessDup }
    const srX = await callModelTool(pluginX.specs, 'album_search', {
      character_id: b7.cid, keywords: ['防重一'], limit: 1,
    }, agentDup, 1)
    const srY = await callModelTool(pluginY.specs, 'album_search', {
      character_id: b7.cid, keywords: ['防重一'], limit: 1,
    }, agentDup, 1)
    assert.equal(srX.ok, true)
    assert.equal(srY.ok, true)
    const [shX, shY] = await Promise.all([
      callModelTool(pluginX.specs, 'album_share', { candidate_ref: srX.data.items[0].candidate_ref }, agentDup, 1),
      callModelTool(pluginY.specs, 'album_share', { candidate_ref: srY.data.items[0].candidate_ref }, agentDup, 1),
    ])
    assert.equal(shX.ok, true, JSON.stringify(shX))
    assert.equal(shY.ok, true, JSON.stringify(shY))
    assert.equal((await listDeliveries(b7.albumId)).length, 1)
    sessDup.seedAssistant(1, '跨实例只应有一张。')
    await Promise.all([
      fireTurnStopping(pluginX, agentDup, 1),
      fireTurnStopping(pluginY, agentDup, 1),
    ])
    assert.equal(sessDup.photoSteps(1).length, 1)
    const dupDeliveries = await listDeliveries(b7.albumId)
    assert.equal(dupDeliveries.length, 1)
    assert.equal(dupDeliveries[0].status, 'handed_off')
    assert.equal(dupDeliveries[0].evidence_level, 'best_effort')
    pluginX.mounted.cleanup()
    pluginY.mounted.cleanup()
  }

  // B5 sealed scope contract: read-only / empty / import-only grants get 403 and no delivery.
  {
    const pRead = mountSharePlugin({
      baseUrl, hostToken: tokens.hostRead, shareStatePath: path.join(root, 'batch-b8-read.json'),
      baseDeps: { fetchImpl: fetch, shareHooks: {} },
    })
    await pRead.mounted.shareRecovery
    const sessScope = new MockShareSession('sess-b8-scope')
    const agentScopeObj = { id: 'agent-b8-scope', session: sessScope }
    const srRead = await callModelTool(pRead.specs, 'album_search', {
      character_id: b8.cid, keywords: ['权限一'], limit: 1,
    }, agentScopeObj, 1)
    assert.equal(srRead.ok, true)
    const shRead = await callModelTool(pRead.specs, 'album_share', {
      candidate_ref: srRead.data.items[0].candidate_ref,
    }, agentScopeObj, 1)
    assert.equal(shRead.ok, false)
    assert.equal(shRead.error.code, 'forbidden')
    assert.equal((await listDeliveries(b8.albumId)).length, 0)
    pRead.mounted.cleanup()

    for (const [label, token] of [['empty', tokens.hostEmpty], ['import', tokens.hostImport]]) {
      const refs = new AlbumSearchRefStore()
      const sk = `scope-agent-${label}\u001fsess-${label}`
      const ref = refs.candidateRefFor(sk, b8.albumId, b8.photos[0].version_id, b8.photos[0].photo_id, {
        kind: 'daily', characterId: b8.cid,
      })
      assert.ok(ref)
      const res = await executeAlbumShare({
        args: { candidate_ref: ref },
        token,
        baseUrl,
        fetchImpl: fetch,
        sessionKey: sk,
        refs,
        ledger: new ShareLedger({ path: path.join(root, `batch-b8-${label}.json`) }),
        turn: 1,
        now: () => Date.now(),
        shareMediaDir: path.join(root, 'batch-b8-media'),
        timeoutMs: 5000,
      })
      assert.equal(res.ok, false, label)
      assert.equal(res.error.code, 'forbidden', label)
    }
    assert.equal((await listDeliveries(b8.albumId)).length, 0)
  }
})
