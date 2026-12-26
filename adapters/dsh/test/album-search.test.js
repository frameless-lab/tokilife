import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { createHash } from 'node:crypto'
import fs from 'node:fs'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import zlib from 'node:zlib'

import { mountFeiyuPlugin } from '../index.js'
import {
  attachHarnessToMock,
  attachSessionHarness,
  createHostMock,
} from './session-harness.js'
import {
  AlbumSearchRefStore,
  buildSearchRequest,
  executeAlbumSearch,
  mapSearchDataToTool,
  resolveTrustedSessionKey,
  selectAuthorizedAlbum,
  validateAlbumSearchArgs,
} from '../src/album-search.js'

test('album_search session key requires a trusted session id and isolates chat sessions', async () => {
  const a1 = resolveTrustedSessionKey({ agent: { id: 'agent-shared', session: { id: 'sess-1' } } })
  const a2 = resolveTrustedSessionKey({ agent: { id: 'agent-shared', session: { id: 'sess-2' } } })
  const a1Again = resolveTrustedSessionKey({ agent: { id: 'agent-shared', session: { id: 'sess-1' } } })
  assert.ok(a1 && a2)
  assert.notEqual(a1, a2)
  assert.equal(a1, a1Again)
  assert.equal(resolveTrustedSessionKey({ agent: { id: 'agent-shared' } }), '')
  assert.equal(resolveTrustedSessionKey({}), '')
  assert.equal(resolveTrustedSessionKey(null), '')
  let fetches = 0
  const missing = await executeAlbumSearch({
    args: { scene: '卧室' },
    token: 'host-token',
    baseUrl: 'http://127.0.0.1:1',
    sessionKey: '',
    refs: new AlbumSearchRefStore(),
    fetchImpl: async () => { fetches++; throw new Error('must not fetch') },
  })
  assert.equal(missing.ok, false)
  assert.equal(missing.error.code, 'authentication_required')
  assert.equal(JSON.stringify(missing).includes('candidate_ref'), false)
  assert.equal(fetches, 0)
})

test('album_search whitelist rejects extra or mistyped model parameters', () => {
  for (const limit of [1, 3, 10]) assert.equal(validateAlbumSearchArgs({ scene: '卧室', limit }).ok, true)
  for (const bad of [
    [], null, 'x',
    { album_id: 'a1' }, { owner_id: 'o1' }, { token: 'x' },
    { scene: '' }, { scene: '   ' }, { scene: 42 },
    { mode: 'share' }, { mask: 'x' },
    { keywords: '对镜' }, { keywords: ['对镜', 1] }, { keywords: [''] },
    { limit: 0 }, { limit: 11 }, { limit: 1.5 }, { limit: '3' }, { limit: true },
  ]) {
    const res = validateAlbumSearchArgs(bad)
    if (bad === null) continue
    assert.equal(res.ok, false, `expected rejection for ${JSON.stringify(bad)}`)
    assert.equal(res.payload.ok, false)
    assert.equal(res.payload.error.code, 'invalid_argument')
    assert.equal(res.payload.error.next_action, 'clarify')
  }
})

test('album_search maps flat terms to R09 structured conditions without dropping unknown values', () => {
  const daily = buildSearchRequest(validateAlbumSearchArgs({ scene: '卧室', keywords: ['对镜'], limit: 1 }).args)
  assert.deepEqual(daily, {
    ok: true,
    body: { purpose: 'daily', limit: 1, must: { scene_tag: 'bed', view: 'mirror' } },
  })
  const tryOn = buildSearchRequest(validateAlbumSearchArgs({ mode: 'try_on', outfit: 'coat', time_slot: '傍晚' }).args)
  assert.deepEqual(tryOn, {
    ok: true,
    body: { purpose: 'try_on', limit: 3, must: { outfit_id: 'coat', time_slot: 'evening' } },
  })
  const recallLatest = buildSearchRequest(validateAlbumSearchArgs({ mode: 'recall' }).args)
  assert.deepEqual(recallLatest, { ok: true, body: { recall: { latest: true }, limit: 3 } })
  const recallClues = buildSearchRequest(validateAlbumSearchArgs({ mode: 'recall', scene: '厨房', keywords: ['切水果'] }).args)
  assert.deepEqual(recallClues, {
    ok: true,
    body: { recall: { clues: { scene_tag: 'kitchen', keywords: ['切水果'] } }, limit: 3 },
  })
  const unresolved = buildSearchRequest(validateAlbumSearchArgs({ scene: '外星球' }).args)
  assert.equal(unresolved.ok, false)
  assert.equal(unresolved.payload.error.code, 'invalid_argument')
  const conflict = buildSearchRequest(validateAlbumSearchArgs({ scene: '镜子', keywords: ['自拍'] }).args)
  assert.equal(conflict.ok, false)
  assert.equal(conflict.payload.error.next_action, 'clarify')
})

test('album_search resolves only authorized albums and never enumerates other characters', () => {
  const me = {
    characters: [
      { character_id: 'c1', album_id: 'a1', scopes: '["read"]' },
      { character_id: 'c2', album_id: 'a2', scopes: '["import"]' },
      { character_id: 'c3', album_id: 'a3', scopes: '["read"]' },
    ],
  }
  const ambiguous = selectAuthorizedAlbum(me, '', '')
  assert.equal(ambiguous.ok, false)
  assert.equal(ambiguous.payload.error.code, 'character_required')
  assert.equal(JSON.stringify(ambiguous).includes('c1'), false)
  assert.equal(JSON.stringify(ambiguous).includes('a1'), false)
  const chosen = selectAuthorizedAlbum(me, 'c3', '')
  assert.equal(chosen.ok, true)
  assert.equal(chosen.albumId, 'a3')
  const hidden = selectAuthorizedAlbum(me, 'c2', '')
  assert.equal(hidden.ok, false)
  assert.equal(hidden.payload.error.code, 'forbidden')
  const empty = selectAuthorizedAlbum({ characters: [] }, '', '')
  assert.equal(empty.ok, false)
  assert.equal(empty.payload.error.code, 'forbidden')
  const configured = selectAuthorizedAlbum(me, '', 'a3')
  assert.equal(configured.ok, true)
  assert.equal(configured.albumId, 'a3')
  const missingConfigured = selectAuthorizedAlbum(me, '', 'a-missing')
  assert.equal(missingConfigured.ok, false)
})

test('album_search tool output exposes objective facts and opaque refs only', () => {
  const refs = new AlbumSearchRefStore()
  const result = mapSearchDataToTool({
    match: 'exact',
    items: [
      {
        photo_id: 'p-internal', version_id: 'v-internal', visual_summary: '卧室里对镜拍的半身照',
        matched: ['bed', 'mirror'], history: 'unshared', character_note: '秘密备注',
        revision: 3, availability: 'current',
      },
    ],
    missing: [],
    alternatives: [
      {
        photo_id: 'p-alt', version_id: 'v-alt', visual_summary: '自拍', matched: ['bed'],
        history: 'unshared', differences: ['view:mirror'], character_note: '备注2', revision: 2,
      },
    ],
    shareability: { state: 'allowed', reasons: [] },
    next_cursor: 'cursor-should-not-reach-model',
  }, { sessionKey: 'sess', albumId: 'a1', refs })
  const text = JSON.stringify(result)
  assert.equal(result.ok, true)
  assert.equal(result.data.match, 'exact')
  assert.equal(result.data.items.length, 1)
  assert.equal(result.data.items[0].candidate_ref, 'p1')
  assert.deepEqual(result.data.items[0].matched, ['bed', 'mirror'])
  assert.equal(text.includes('秘密备注'), false)
  assert.equal(text.includes('p-internal'), false)
  assert.equal(text.includes('v-internal'), false)
  assert.equal(text.includes('v-alt'), false)
  assert.equal(text.includes('character_note'), false)
  assert.equal(text.includes('revision'), false)
  assert.equal(text.includes('next_cursor'), false)
  assert.equal(result.data.alternatives[0].candidate_ref, undefined)
  assert.deepEqual(result.data.alternatives[0].differences, ['view:mirror'])

  const recalled = mapSearchDataToTool({
    match: 'exact',
    items: [{
      delivery_id: 'dlv-internal', status: 'confirmed', originality: 'original',
      photo: { photo_id: 'p2', version_id: 'v2', visual_summary: '旧照', matched: [], history: 'shared' },
    }],
    shareability: { state: 'allowed', reasons: [] },
  }, { sessionKey: 'sess', albumId: 'a1', refs })
  const recalledText = JSON.stringify(recalled)
  assert.equal(recalledText.includes('dlv-internal'), false)
  assert.equal(recalledText.includes('v2'), false)
  assert.ok(recalled.data.items[0].delivery_ref)
  assert.ok(recalled.data.items[0].candidate_ref)
  // Corrupted/missing original evidence (unknown) never receives a usable ref.
  const unknownOriginal = mapSearchDataToTool({
    match: 'insufficient_evidence',
    items: [{
      delivery_id: 'dlv-unknown', status: 'confirmed', originality: 'unknown',
      photo: { photo_id: 'p3', version_id: 'v3', visual_summary: '', matched: [], history: 'shared', originality: 'unknown' },
    }],
    shareability: { state: 'allowed', reasons: [] },
  }, { sessionKey: 'sess', albumId: 'a1', refs })
  assert.equal(unknownOriginal.data.items[0].candidate_ref, undefined)
  assert.equal(unknownOriginal.data.items[0].originality, 'unknown')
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
  const w = 4
  const h = 4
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

test('album_search registered model tool reaches real Core R09 route with authorization and no side effects', {
  skip: !process.env.TOKILIFE_TEST_EXE,
  timeout: 60000,
}, async (t) => {
  const exe = process.env.TOKILIFE_TEST_EXE
  const repoRoot = path.resolve(import.meta.dirname, '../../..')
  const tmpRoot = path.join(repoRoot, 'tmp')
  fs.mkdirSync(tmpRoot, { recursive: true })
  const root = fs.mkdtempSync(path.join(tmpRoot, 'album-search-'))
  fs.mkdirSync(path.join(root, 'assets'), { recursive: true })
  const port = await freePort()
  const baseUrl = `http://127.0.0.1:${port}`
  const envNames = {
    sign: 'TEST_ALBUM_SEARCH_SIGN_KEY',
    owner: 'TEST_ALBUM_SEARCH_OWNER',
    mgr: 'TEST_ALBUM_SEARCH_MGR',
    hostA: 'TEST_ALBUM_SEARCH_HOST_A',
    hostB: 'TEST_ALBUM_SEARCH_HOST_B',
    subjA: 'TEST_ALBUM_SEARCH_SUBJ_A',
    subjB: 'TEST_ALBUM_SEARCH_SUBJ_B',
  }
  const tokens = {
    owner: 'tok-album-owner-unused',
    mgr: 'tok-album-mgr',
    hostA: 'tok-album-host-a',
    hostB: 'tok-album-host-b',
  }
  const cfgPath = path.join(root, 'core_service.json')
  fs.writeFileSync(cfgPath, JSON.stringify({
    data_dir: './data',
    media_signing_key_env: envNames.sign,
    characters: { dafeyu: { assets_dir: './assets', timezone: 'Asia/Shanghai', cooldown_minutes: 0 } },
    owners: { 'owner-a': { token_env: envNames.owner, character_ids: ['dafeyu'] } },
    v2_managers: { 'mgr-a': { token_env: envNames.mgr, space_id: 'space-a' } },
    v2_hosts: {
      'host-a': { token_env: envNames.hostA, subject_env: envNames.subjA },
      'host-b': { token_env: envNames.hostB, subject_env: envNames.subjB },
    },
  }))
  const childEnv = {
    ...process.env,
    ARK_API_KEY: '',
    [envNames.sign]: '2b'.repeat(32),
    [envNames.owner]: tokens.owner,
    [envNames.mgr]: tokens.mgr,
    [envNames.hostA]: tokens.hostA,
    [envNames.hostB]: tokens.hostB,
    [envNames.subjA]: 'album-account-a',
    [envNames.subjB]: 'album-account-b',
  }
  const child = spawn(exe, ['core', '--config', cfgPath, '--host', '127.0.0.1', '--port', String(port), '--watch-stdin'], {
    cwd: tmpRoot,
    env: childEnv,
    stdio: ['pipe', 'ignore', 'pipe'],
    windowsHide: true,
  })
  let stderr = ''
  child.stderr?.on('data', chunk => { stderr = (stderr + chunk.toString()).slice(-4000) })
  let mounted = null
  t.after(async () => {
    mounted?.cleanup?.()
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

  const managerHeaders = (key) => ({
    Authorization: `Bearer ${tokens.mgr}`,
    'Content-Type': 'application/json',
    ...(key ? { 'Idempotency-Key': key } : {}),
  })
  const mgrJson = async (method, route, key, body, extra = {}) => {
    const res = await fetch(baseUrl + route, {
      method,
      headers: { ...managerHeaders(key), ...extra },
      ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
    })
    const text = await res.text()
    return { status: res.status, json: text ? JSON.parse(text) : null }
  }
  const created1 = await mgrJson('POST', '/v2/characters', 'as-char1', { display_name: '小蓝' })
  assert.equal(created1.status, 201)
  const cid1 = created1.json.data.character_id
  const album1Res = await mgrJson('PUT', `/v2/characters/${cid1}/album`, 'as-album1', {
    mode: 'standalone', timezone: 'Asia/Shanghai',
    sharing: { enabled: true, daily_limit: 2, daily_window_minutes: 35, try_on_limit: 3, try_on_window_minutes: 120 },
    generation: { agent_enabled: false, preset: 'conservative', max_daily_count: 2, min_interval_minutes: 120, max_daily_units: 10000 },
  }, { 'If-None-Match': '*' })
  assert.equal(album1Res.status, 201)
  const album1 = album1Res.json.data.album_id
  const created2 = await mgrJson('POST', '/v2/characters', 'as-char2', { display_name: '小白' })
  assert.equal(created2.status, 201)
  const cid2 = created2.json.data.character_id
  const album2Res = await mgrJson('PUT', `/v2/characters/${cid2}/album`, 'as-album2', {
    mode: 'standalone', timezone: 'Asia/Shanghai',
    sharing: { enabled: true }, generation: { agent_enabled: false },
  }, { 'If-None-Match': '*' })
  assert.equal(album2Res.status, 201)
  const album2 = album2Res.json.data.album_id

  const upload = async (albumId, bytes, fields, key) => {
    const sha = createHash('sha256').update(bytes).digest('hex')
    const form = new FormData()
    form.append('source_ref', fields.source_ref)
    form.append('purpose', fields.purpose)
    form.append('sha256', sha)
    form.append('visual_summary', fields.visual_summary)
    if (fields.view) form.append('view', fields.view)
    if (fields.scene_tag) form.append('scene_tag', fields.scene_tag)
    if (fields.tags) form.append('tags', JSON.stringify(fields.tags))
    if (fields.character_note) form.append('character_note', fields.character_note)
    form.append('file', new Blob([bytes], { type: 'image/png' }), 'photo.png')
    const res = await fetch(`${baseUrl}/v2/albums/${albumId}/photo-versions`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${tokens.mgr}`, 'Idempotency-Key': key },
      body: form,
    })
    const json = await res.json()
    assert.equal(res.status, 201, `upload failed ${res.status} ${JSON.stringify(json)}`)
    return json.data
  }
  const mirrorData = await upload(album1, makePNG(220, 20, 20), {
    source_ref: 'node:mirror', purpose: 'daily', visual_summary: '卧室里对镜拍的半身照',
    view: 'mirror', scene_tag: 'bed', tags: ['bed', 'mirror'], character_note: '秘密备注不要泄露',
  }, 'as-up-mirror')
  await upload(album1, makePNG(20, 220, 20), {
    source_ref: 'node:selfie', purpose: 'daily', visual_summary: '卧室里自拍的笑脸',
    view: 'selfie', scene_tag: 'bed', tags: ['bed', 'selfie'],
  }, 'as-up-selfie')
  await upload(album2, makePNG(20, 20, 220), {
    source_ref: 'node:selfie2', purpose: 'daily', visual_summary: '阳台上的自拍照',
    view: 'selfie', scene_tag: 'balcony', tags: ['balcony', 'selfie'],
  }, 'as-up-selfie2')

  // Bind host-a to both albums; host-b remains unbound (unauthorized).
  const proofRes = await fetch(`${baseUrl}/v2/me/binding-proofs`, {
    method: 'POST',
    headers: { Authorization: `Bearer ${tokens.hostA}`, 'Content-Type': 'application/json', 'Idempotency-Key': 'as-proof-a' },
    body: JSON.stringify({ intent: 'link', target_space_id: 'space-a' }),
  })
  assert.equal(proofRes.status, 201)
  const proofData = (await proofRes.json()).data
  const bindRes = await fetch(`${baseUrl}/v2/me/bindings/${proofData.binding_id}`, {
    method: 'PUT',
    headers: {
      Authorization: `Bearer ${tokens.mgr}`, 'Content-Type': 'application/json',
      'Idempotency-Key': 'as-bind-a', 'If-None-Match': '*',
    },
    body: JSON.stringify({
      proof: proofData.proof, mode: 'link',
      grants: [
        { album_id: album1, scopes: '["read"]', is_default: true },
        { album_id: album2, scopes: '["read"]' },
      ],
    }),
  })
  assert.equal(bindRes.status, 201, await bindRes.text())

  const toolRequests = []
  let activeRecord = false
  const recordingFetch = async (url, options = {}) => {
    if (activeRecord) {
      const u = new URL(String(url))
      toolRequests.push({ method: options.method || 'GET', path: u.pathname, body: options.body || null })
    }
    return fetch(url, options)
  }
  const mock = createHostMock([])
  mounted = mountFeiyuPlugin(mock.ctx, {
    role: 'host', coreBaseUrl: baseUrl, v2HostToken: tokens.hostA,
    injectContext: false, autoStartCore: false,
    sessionBindingsPath: path.join(root, 'session-bindings.json'),
  }, { fetchImpl: recordingFetch })
  const harness = attachSessionHarness({
    mock, mounted, baseUrl, hostToken: tokens.hostA, fetchImpl: fetch,
  })
  attachHarnessToMock(mock, harness)
  const defaultAgent = { id: 'agent-shared', session: { id: 'sess-album-a' } }
  let activeTool = null
  const callTool = async (args, execOverride) => {
    const exec = execOverride || {
      agent: defaultAgent,
      signal: new AbortController().signal,
    }
    if (exec.agent?.session?.id) {
      activeTool = await harness.ensureTool(exec.agent, 'album_search', args)
    } else {
      activeTool = await harness.ensureTool(defaultAgent, 'album_search', args)
    }
    assert.ok(activeTool, 'album_search tool must be mounted for the bound session')
    return JSON.parse(await activeTool.execute(args, exec))
  }
  const firstExact = await callTool({ character_id: cid1, scene: '卧室', keywords: ['对镜'], limit: 1 })
  assert.equal(firstExact.ok, true)
  assert.deepEqual(Object.keys(activeTool.parameters).sort(), [
    'character_id', 'keywords', 'limit', 'mode', 'outfit', 'scene', 'time_slot',
  ])

  activeRecord = true
  const exact = await callTool({ character_id: cid1, scene: '卧室', keywords: ['对镜'], limit: 1 })
  const exactText = JSON.stringify(exact)
  assert.equal(exact.ok, true)
  assert.equal(exact.data.match, 'exact')
  assert.equal(exact.data.items.length, 1)
  assert.match(exact.data.items[0].visual_summary, /对镜/)
  assert.ok(exact.data.items[0].candidate_ref)
  assert.equal(exactText.includes(mirrorData.version_id), false)
  assert.equal(exactText.includes(mirrorData.photo_id), false)
  assert.equal(exactText.includes('秘密备注'), false)
  assert.equal(exactText.includes('character_note'), false)
  // Same chat session is stable; another session of the same agent is isolated.
  const exactSessionA = exact.data.items[0].candidate_ref
  const exactRepeat = await callTool({ character_id: cid1, scene: '卧室', keywords: ['对镜'], limit: 1 })
  assert.equal(exactRepeat.ok, true)
  assert.equal(exactRepeat.data.items[0].candidate_ref, exactSessionA)
  const exactSessionB = await callTool({ character_id: cid1, scene: '卧室', keywords: ['对镜'], limit: 1 }, {
    agent: { id: 'agent-shared', session: { id: 'sess-album-b' } },
    signal: new AbortController().signal,
  })
  assert.equal(exactSessionB.ok, true)
  assert.ok(exactSessionB.data.items[0].candidate_ref)
  assert.notEqual(exactSessionB.data.items[0].candidate_ref, exactSessionA)
  // Missing trusted session fails closed and never enters a shared default bucket.
  const missingSession = await callTool({ character_id: cid1, scene: '卧室', keywords: ['对镜'], limit: 1 }, {
    agent: { id: 'agent-shared' },
    signal: new AbortController().signal,
  })
  assert.equal(missingSession.ok, false)
  // FIX-01A host tool guard rejects unbound/mismatched exec contexts first.
  assert.equal(missingSession.error.code, 'forbidden')
  assert.equal(JSON.stringify(missingSession).includes('candidate_ref'), false)
  const exactAfterMissing = await callTool({ character_id: cid1, scene: '卧室', keywords: ['对镜'], limit: 1 })
  assert.equal(exactAfterMissing.data.items[0].candidate_ref, exactSessionA)
  // FIX-01A binds one album per session: an album-scoped call without
  // character_id resolves inside the bound album and never enumerates other
  // authorized characters/albums.
  const boundQuery = await callTool({ scene: '卧室' })
  assert.equal(boundQuery.ok, true)
  assert.equal(boundQuery.data.items.length, 2)
  assert.equal(JSON.stringify(boundQuery).includes(cid2), false)
  assert.equal(JSON.stringify(boundQuery).includes(album2), false)
  // Only a selfie in album2: a session bound to album2 asking for mirror
  // returns no match and no send promise.
  const album2Agent = { id: 'agent-shared', session: { id: 'sess-album-c' } }
  const onlySelfie = await callTool({ character_id: cid2, scene: '卧室', keywords: ['对镜'] }, {
    agent: album2Agent,
    signal: new AbortController().signal,
  })
  const onlySelfieText = JSON.stringify(onlySelfie)
  assert.equal(onlySelfie.ok, true)
  assert.equal(onlySelfie.data.match, 'none')
  assert.equal(onlySelfie.data.items.length, 0)
  assert.equal(onlySelfie.data.alternatives.length, 0)
  assert.doesNotMatch(onlySelfieText, /已发送|发图|附图|补图|生成|马上发/u)
  // Repeated read-only query stays within /v2/me and search routes only.
  await callTool({ character_id: cid1, scene: '卧室', keywords: ['对镜'] })
  await callTool({ character_id: cid1, mode: 'recall' })
  for (const req of toolRequests) {
    assert.ok(
      (req.method === 'GET' && req.path === '/v2/me') ||
      (req.method === 'POST' && /^\/v2\/albums\/[^/]+\/photos\/search$/u.test(req.path)),
      `unexpected tool request ${req.method} ${req.path}`,
    )
    assert.equal(/deliveries|generations|photo-versions|media$/u.test(req.path), false)
  }
  assert.ok(toolRequests.some(req => req.method === 'POST' && req.path.endsWith('/photos/search')))
  // Unbound host gets a generic forbidden error with no album or character details.
  const deniedCalls = []
  const denied = await executeAlbumSearch({
    args: { scene: '卧室' },
    token: tokens.hostB,
    baseUrl,
    fetchImpl: async (url, options) => {
      deniedCalls.push({ method: options?.method || 'GET', path: new URL(String(url)).pathname })
      return fetch(url, options)
    },
    sessionKey: 'sess-denied',
    refs: new AlbumSearchRefStore(),
  })
  assert.equal(denied.ok, false)
  assert.equal(denied.error.code, 'forbidden')
  const deniedText = JSON.stringify(denied)
  assert.equal(deniedText.includes(album1), false)
  assert.equal(deniedText.includes(cid1), false)
  assert.equal(deniedText.includes('对镜'), false)
  assert.equal(deniedCalls.every(req => req.method === 'GET' && req.path === '/v2/me'), true)
  activeRecord = false
  mounted.cleanup()
})

test('AlbumSearchRefStore persists sequence and never reuses a short ref after restart', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-refs-persist-'))
  try {
    const statePath = path.join(dir, 'album-refs.json')
    const first = new AlbumSearchRefStore({ statePath, now: () => 1000 })
    const refA = first.candidateRefFor('agent-1\u001fsess-1', 'album-1', 'ver-a', 'photo-a', {
      kind: 'daily', characterId: 'char-1', contextRevision: 3,
    })
    assert.equal(refA, 'p1')
    assert.equal(first.lookupCandidate('agent-1\u001fsess-1', refA).contextRevision, 3)

    // Simulate a plugin rebuild without cleanup: old ref still resolves its own
    // version and the next photo gets a different ref.
    const second = new AlbumSearchRefStore({ statePath, now: () => 1000 })
    const refB = second.candidateRefFor('agent-1\u001fsess-1', 'album-1', 'ver-b', 'photo-b', {
      kind: 'daily', characterId: 'char-1',
    })
    assert.notEqual(refB, refA)
    assert.equal(second.lookupCandidate('agent-1\u001fsess-1', refA).versionId, 'ver-a')
    assert.equal(second.lookupCandidate('agent-1\u001fsess-1', refB).versionId, 'ver-b')

    // Cleanup clears entries but preserves the monotonic sequence, so old p1
    // cannot resolve to any newly allocated photo after the next restart.
    second.clear()
    const third = new AlbumSearchRefStore({ statePath, now: () => 2000 })
    const refC = third.candidateRefFor('agent-1\u001fsess-1', 'album-1', 'ver-c', 'photo-c', {
      kind: 'daily', characterId: 'char-1',
    })
    assert.notEqual(refC, refA)
    assert.notEqual(refC, refB)
    assert.equal(third.lookupCandidate('agent-1\u001fsess-1', refA), null)
    assert.equal(third.lookupCandidate('agent-1\u001fsess-1', refC).versionId, 'ver-c')
  } finally {
    fs.rmSync(dir, { recursive: true, force: true })
  }
})
