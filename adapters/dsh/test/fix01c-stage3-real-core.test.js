// FIX-01C stage 3 real-Core integration: real built Go Core + real local manage
// service + DSH plugin adapter mounted with the real handoff worker (test
// webServer fixture). Proves the server-to-server poll/result channel, R05/R06
// create and If-Match update against the real Core contract.
import assert from 'node:assert/strict'
import { spawn, spawnSync } from 'node:child_process'
import { createHash, createHmac, randomBytes } from 'node:crypto'
import { once } from 'node:events'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import zlib from 'node:zlib'

import { mountFeiyuPlugin } from '../index.js'
import { AlbumSearchRefStore, executeAlbumSearch } from '../src/album-search.js'
import { freePort, startCoreProcess, waitFor } from './slice5-helpers.js'

const exe = process.env.TOKILIFE_TEST_EXE || ''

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

function mountHostPlugin(t, { coreBaseUrl, workDir, hostToken, manageInstallFile, manageConfigPath }) {
  const routes = new Map()
  const logs = []
  const disposers = []
  const webServer = {
    register(route) {
      routes.set(route.path, route)
      return () => { if (routes.get(route.path) === route) routes.delete(route.path) }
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
    role: 'host', coreBaseUrl, studioUrl: 'http://127.0.0.1:1', tokilifePath: exe,
    autoStartCore: false, credentialsFile,
    settingsPath: path.join(workDir, 'settings.json'),
    shareStatePath: path.join(workDir, 'share-ledger.json'),
    sessionBindingsPath: path.join(workDir, 'session-bindings.json'),
    allowedAssetRoots: [workDir], manageInstallFile, manageConfigPath,
  }
  const plugin = mountFeiyuPlugin(ctx, rawConfig, { shareHooks: {}, corePollIntervalMs: 25, manageHandoffPollWaitMs: 200 })
  t.after(() => { try { plugin.cleanup() } catch {} })
  return { plugin, routes, logs, rawConfig }
}

function setCookies(res) {
  if (typeof res.headers.getSetCookie === 'function') return res.headers.getSetCookie()
  const raw = res.headers.get('set-cookie')
  return raw ? [raw] : []
}

function signTicketRequest(secret, body) {
  const ts = String(Math.floor(Date.now() / 1000))
  const nonce = randomBytes(16).toString('hex')
  const digest = createHash('sha256').update(body).digest('hex')
  const headers = {
    'content-type': 'application/json',
    'x-tokilife-instance': 'dsh-fix01c-s3',
    'x-tokilife-timestamp': ts,
    'x-tokilife-nonce': nonce,
    'x-tokilife-signature': createHmac('sha256', secret).update(['POST', '/internal/manage/entry-ticket', ts, nonce, digest].join('\n')).digest('hex'),
  }
  return headers
}

async function startManageProcess(t, { configPath, publicBaseUrl }) {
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

async function manageSession(publicBaseUrl, coreBaseUrl, instanceSecret) {
  const body = JSON.stringify({ core_base_url: coreBaseUrl, space_id: 'space-a' })
  const ticketRes = await fetch(publicBaseUrl + '/internal/manage/entry-ticket', {
    method: 'POST', headers: signTicketRequest(instanceSecret, body), body,
  })
  const ticketText = await ticketRes.text()
  assert.equal(ticketRes.status, 201, ticketText)
  const entryUrl = JSON.parse(ticketText).entry_url
  const redeem = await fetch(entryUrl, { redirect: 'manual' })
  assert.equal(redeem.status, 303)
  const setCookie = setCookies(redeem)[0]
  assert.ok(setCookie, 'expected manage session cookie')
  await redeem.arrayBuffer()
  const cookie = setCookie.split(';')[0]
  const pageRes = await fetch(publicBaseUrl + '/manage', { headers: { cookie } })
  const pageHtml = await pageRes.text()
  assert.equal(pageRes.status, 200, pageHtml)
  const csrfMatch = pageHtml.match(/<meta name="tokilife-manage-csrf" content="([^"]+)">/)
  assert.ok(csrfMatch)
  return { cookie, csrf: csrfMatch[1], pageHtml }
}

test('FIX-01C stage 3 real Core E2E: unbound -> confirm read-only link -> If-Match update preserves grants', {
  skip: exe ? false : 'set TOKILIFE_TEST_EXE to run against a built binary',
  timeout: 90000,
}, async (t) => {
  const repoRoot = path.resolve(import.meta.dirname, '../../..')
  const testBase = path.join(repoRoot, 'tmp', 'fix01c-stage3-real')
  fs.mkdirSync(testBase, { recursive: true })
  const coreRoot = fs.mkdtempSync(path.join(testBase, 'core-'))
  fs.mkdirSync(path.join(coreRoot, 'assets'), { recursive: true })
  const workDir = fs.mkdtempSync(path.join(testBase, 'work-'))
  t.after(() => { try { fs.rmSync(coreRoot, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {} })
  t.after(() => { try { fs.rmSync(workDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {} })

  const envNames = {
    sign: 'TEST_S3_SIGN_KEY', owner: 'TEST_S3_OWNER_TOKEN',
    mgr: 'TEST_S3_MGR_TOKEN', host: 'TEST_S3_HOST_TOKEN', hostB: 'TEST_S3_HOST_B_TOKEN', subj: 'TEST_S3_SUBJ',
  }
  const tokens = {
    owner: 'tok-s3-owner-' + randomBytes(8).toString('hex'),
    mgr: 'tok-s3-mgr-' + randomBytes(8).toString('hex'),
    host: 'tok-s3-host-' + randomBytes(8).toString('hex'),
    hostB: 'tok-s3-host-b-' + randomBytes(8).toString('hex'),
  }
  const core = await startCoreProcess({
    exe, t, name: 'fix01c-stage3-e2e', root: coreRoot, readyToken: tokens.mgr,
    config: {
      data_dir: './data',
      media_signing_key_env: envNames.sign,
      characters: { dafeyu: { assets_dir: './assets', timezone: 'Asia/Shanghai', cooldown_minutes: 0 } },
      owners: { 'owner-a': { token_env: envNames.owner, character_ids: ['dafeyu'] } },
      v2_managers: { 'mgr-a': { token_env: envNames.mgr, space_id: 'space-a' } },
      v2_hosts: {
        'host-fix01c': { token_env: envNames.host, subject_env: envNames.subj },
        'host-unbound': { token_env: envNames.hostB, subject_env: envNames.subj },
      },
    },
    env: {
      ...process.env, ARK_API_KEY: '',
      [envNames.sign]: '4d'.repeat(32), [envNames.owner]: tokens.owner,
      [envNames.mgr]: tokens.mgr, [envNames.host]: tokens.host,
      [envNames.hostB]: tokens.hostB, [envNames.subj]: 'fix01c-account',
    },
  })

  const managePort = await freePort()
  const publicBaseUrl = `http://127.0.0.1:${managePort}`
  const managerCredFile = path.join(workDir, 'v2_manager.local.json')
  fs.writeFileSync(managerCredFile, JSON.stringify({
    manager_id: 'mgr-a', space_id: 'space-a', token_env: envNames.mgr, token: tokens.mgr,
  }))
  const manageConfigPath = path.join(workDir, 'manage_service.local.json')
  const pluginInstallFile = path.join(workDir, 'manage_install.local.json')
  const init = spawnSync(exe, [
    'manage-init', '--config', manageConfigPath, '--instance-id', 'dsh-fix01c-s3',
    '--label', 'FIX-01C Stage3', '--core', core.baseUrl, '--space', 'space-a',
    '--manager-credential', managerCredFile, '--plugin-install', pluginInstallFile,
    '--listen', `127.0.0.1:${managePort}`, '--public-base-url', publicBaseUrl,
  ], { cwd: workDir, encoding: 'utf8', windowsHide: true })
  assert.equal(init.status, 0, init.stderr || init.stdout)
  const pluginInstall = JSON.parse(fs.readFileSync(pluginInstallFile, 'utf8'))
  const instanceSecret = pluginInstall.instance_secret

  const manage = await startManageProcess(t, { configPath: manageConfigPath, publicBaseUrl })
  const fx = mountHostPlugin(t, {
    coreBaseUrl: core.baseUrl, workDir, hostToken: tokens.host,
    manageInstallFile: pluginInstallFile, manageConfigPath,
  })
  const { cookie, csrf, pageHtml } = await manageSession(publicBaseUrl, core.baseUrl, instanceSecret)
  for (const secret of [tokens.mgr, tokens.host, tokens.owner, instanceSecret]) {
    assert.equal(pageHtml.includes(secret), false, 'manage page must not leak credentials')
  }
  assert.ok(pageHtml.includes('data-nav="access"'))
  assert.ok(pageHtml.includes('聊天接入'))
  assert.ok(pageHtml.includes('data-nav="studio"'))
  assert.ok(pageHtml.includes('data-nav="settings"'))
  // V12-CV2-S1: console V2 shell adds the footer 系统设置 page (view-system).
  assert.ok(pageHtml.includes('data-nav="albums"'))
  assert.ok(pageHtml.includes('角色管理'))
  assert.ok(pageHtml.includes('data-nav="system"'))
  assert.ok(pageHtml.includes('系统设置'))
  assert.ok(pageHtml.includes('id="view-system"'))
  assert.ok(pageHtml.includes('id="sidebarToggleBtn"'))
  assert.ok(pageHtml.includes('id="crumbCurrent"'))
  assert.equal(pageHtml.includes('<iframe'), false)
  assert.equal((pageHtml.match(/<header/g) || []).length, 1)

  const jsonCall = async (url, { method = 'GET', headers = {}, body } = {}) => {
    const res = await fetch(url, { method, headers, ...(body !== undefined ? { body } : {}) })
    const text = await res.text()
    let json = null
    try { json = JSON.parse(text) } catch {}
    return { res, text, json }
  }
  const writeHeaders = (extra = {}) => ({
    cookie, 'content-type': 'application/json', origin: publicBaseUrl,
    'sec-fetch-site': 'same-origin', 'x-tokilife-csrf': csrf, ...extra,
  })

  // Create character + album via real Core R02/R03 through manage API.
  const charRes = await jsonCall(publicBaseUrl + '/manage/api/characters', {
    method: 'POST', headers: writeHeaders({ 'idempotency-key': 's3-char-1-' + randomBytes(4).toString('hex') }),
    body: JSON.stringify({ display_name: '阶段三角色一' }),
  })
  assert.equal(charRes.res.status, 201, charRes.text)
  const char1 = charRes.json.data.character_id
  const albumRes1 = await jsonCall(publicBaseUrl + '/manage/api/characters/' + encodeURIComponent(char1) + '/album', {
    method: 'PUT', headers: writeHeaders({ 'idempotency-key': 's3-album-1-' + randomBytes(4).toString('hex') }),
    body: JSON.stringify({ mode: 'standalone', timezone: 'Asia/Shanghai' }),
  })
  assert.equal(albumRes1.res.status, 201, albumRes1.text)
  const album1 = albumRes1.json.data.album_id
  const charRes2 = await jsonCall(publicBaseUrl + '/manage/api/characters', {
    method: 'POST', headers: writeHeaders({ 'idempotency-key': 's3-char-2-' + randomBytes(4).toString('hex') }),
    body: JSON.stringify({ display_name: '阶段三角色二' }),
  })
  assert.equal(charRes2.res.status, 201, charRes2.text)
  const char2 = charRes2.json.data.character_id
  const albumRes2 = await jsonCall(publicBaseUrl + '/manage/api/characters/' + encodeURIComponent(char2) + '/album', {
    method: 'PUT', headers: writeHeaders({ 'idempotency-key': 's3-album-2-' + randomBytes(4).toString('hex') }),
    body: JSON.stringify({ mode: 'standalone', timezone: 'Asia/Shanghai' }),
  })
  assert.equal(albumRes2.res.status, 201, albumRes2.text)
  const album2 = albumRes2.json.data.album_id

  // R07 import of a daily-life photo into album1, recording the receipt.
  const photoBytes = makePNG(120, 150, 90)
  const sha = createHash('sha256').update(photoBytes).digest('hex')
  const form = new FormData()
  form.append('purpose', 'daily')
  form.append('source_ref', 'stage3:living-room:' + randomBytes(4).toString('hex'))
  form.append('sha256', sha)
  form.append('visual_summary', '午后客厅窗边的绿植和木桌')
  form.append('file', new Blob([photoBytes], { type: 'image/png' }), 'living-room.png')
  const importRes = await fetch(publicBaseUrl + '/manage/api/albums/' + encodeURIComponent(album1) + '/photo-versions', {
    method: 'POST', headers: {
      cookie, origin: publicBaseUrl, 'sec-fetch-site': 'same-origin', 'x-tokilife-csrf': csrf,
      'idempotency-key': 's3-photo-1-' + randomBytes(4).toString('hex'),
    }, body: form,
  })
  const importText = await importRes.text()
  assert.equal(importRes.status, 201, importText)
  const importData = JSON.parse(importText).data
  assert.ok(importData.photo_id && importData.version_id, importText)
  const r07 = { photo_id: importData.photo_id, version_id: importData.version_id, album_id: album1 }

  const statusUrl = (albumId) => publicBaseUrl + '/manage/api/authorization/status' + (albumId ? '?album_id=' + encodeURIComponent(albumId) : '')
  // Before confirmation: target not confirmable without selection; no binding written.
  const statusCall = (albumId) => jsonCall(statusUrl(albumId), { headers: { cookie } })
  let st = await statusCall('')
  assert.equal(st.res.status, 200, st.text)
  assert.equal(st.json.host_state, 'unbound')
  assert.equal(st.json.action || '', '')
  assert.equal(st.json.can_confirm, false)
  assert.equal(st.json.space_id, 'space-a')
  assert.equal(st.json.scope, 'read')
  assert.equal(st.json.instance_id, 'dsh-fix01c-s3')
  st = await statusCall(album1)
  assert.equal(st.res.status, 200, st.text)
  assert.equal(st.json.host_state, 'unbound')
  assert.equal(st.json.action, 'create_link')
  assert.equal(st.json.can_confirm, true)
  assert.deepEqual(st.json.planned_grants, [{ album_id: album1, scopes: ['read'], is_default: true }])
  const preR01 = await jsonCall(core.baseUrl + '/v2/me', { headers: { authorization: 'Bearer ' + tokens.mgr } })
  assert.equal(preR01.json.data.bindings.length, 0, 'no binding before confirmation')

  // confirm:false rejected; malformed album rejected; still no binding.
  let cf = await jsonCall(publicBaseUrl + '/manage/api/authorization/confirm', {
    method: 'POST', headers: writeHeaders(), body: JSON.stringify({ album_id: album1, confirm: false }),
  })
  assert.equal(cf.res.status, 422, cf.text)
  cf = await jsonCall(publicBaseUrl + '/manage/api/authorization/confirm', {
    method: 'POST', headers: writeHeaders(), body: JSON.stringify({ album_id: 'a-not-in-space', confirm: true }),
  })
  assert.equal(cf.res.status, 404, cf.text)
  const preR01b = await jsonCall(core.baseUrl + '/v2/me', { headers: { authorization: 'Bearer ' + tokens.mgr } })
  assert.equal(preR01b.json.data.bindings.length, 0)

  // Confirm read-only link against real Core through the real plugin worker.
  cf = await jsonCall(publicBaseUrl + '/manage/api/authorization/confirm', {
    method: 'POST', headers: writeHeaders(), body: JSON.stringify({ album_id: album1, confirm: true }),
  })
  assert.equal(cf.res.status, 200, cf.text)
  assert.equal(cf.json.operation.phase, 'done', cf.text)
  assert.equal(cf.json.operation.outcome, 'granted')
  assert.equal(cf.json.operation.result_known, true)
  assert.equal(cf.json.operation.scopes.length, 1)
  assert.equal(cf.json.operation.scopes[0], 'read')
  for (const secret of [tokens.mgr, tokens.host, tokens.owner, instanceSecret, 'manage-authz-proof-', 'manage-authz-r06-']) {
    assert.equal(cf.text.includes(secret), false, 'confirm response must not include credentials or internal keys')
  }
  const r01After = await jsonCall(core.baseUrl + '/v2/me', { headers: { authorization: 'Bearer ' + tokens.mgr } })
  assert.equal(r01After.res.status, 200, r01After.text)
  assert.equal(r01After.json.data.bindings.length, 1)
  const binding1 = r01After.json.data.bindings[0]
  assert.equal(binding1.space_id, 'space-a')
  assert.equal(binding1.status, 'active')
  assert.equal(binding1.revision, 1)
  assert.equal(binding1.grants.length, 1)
  assert.equal(binding1.grants[0].album_id, album1)
  assert.equal(binding1.grants[0].scopes, '["read"]')
  assert.equal(binding1.grants[0].is_default, true)
  assert.equal(r01After.text.includes(tokens.mgr), false)

  // Host R01 now authorizes only the target album read (mount side).
  const hostMe = await jsonCall(core.baseUrl + '/v2/me', { headers: { authorization: 'Bearer ' + tokens.host } })
  assert.equal(hostMe.res.status, 200, hostMe.text)
  assert.equal(hostMe.json.data.identity.type, 'host')
  assert.equal(hostMe.json.data.identity.binding_id, binding1.binding_id)
  assert.deepEqual(hostMe.json.data.identity.album_ids, [album1])
  const hostChar = hostMe.json.data.characters.find(c => c.album_id === album1)
  assert.ok(hostChar)
  assert.equal(hostChar.scopes, '["read"]')

  // Plugin-side album_search against real Core R09 after authorization:
  // natural query -> candidate_ref, host-side mapping -> R07 version_id.
  const refs = new AlbumSearchRefStore({ statePath: path.join(workDir, 'album-refs.json') })
  const searchSession = 's3-real-session-a'
  const search = await executeAlbumSearch({
    args: { keywords: ['窗边', '绿植'], limit: 3 },
    token: tokens.host, baseUrl: core.baseUrl, sessionKey: searchSession, refs,
  })
  assert.equal(search.ok, true, JSON.stringify(search))
  assert.ok(search.data.items.length >= 1, JSON.stringify(search))
  const hit = search.data.items[0]
  assert.ok(hit.candidate_ref, JSON.stringify(hit))
  assert.equal(JSON.stringify(search).includes(r07.version_id), false, 'tool output must not expose Core version_id')
  assert.equal(JSON.stringify(search).includes(r07.photo_id), false, 'tool output must not expose Core photo_id')
  const mapped = refs.lookupCandidate(searchSession, hit.candidate_ref)
  assert.ok(mapped, 'host must map candidate_ref to local candidate record')
  assert.equal(mapped.versionId, r07.version_id)
  assert.equal(mapped.photoId, r07.photo_id)
  const searchEvidence = {
    candidate_ref: hit.candidate_ref,
    mapped_version_id: mapped.versionId,
    r07_version_id: r07.version_id,
    mapped_photo_id: mapped.photoId,
    matches: mapped.versionId === r07.version_id && mapped.photoId === r07.photo_id,
    mode: 'plugin executeAlbumSearch against real Core R09 (not real DSH model)',
  }
  // An unbound host session gets forbidden and no candidate_ref/album details.
  const denied = await executeAlbumSearch({
    args: { keywords: ['窗边'] },
    token: tokens.hostB, baseUrl: core.baseUrl, sessionKey: 's3-real-session-unbound', refs,
  })
  assert.equal(denied.ok, false)
  assert.equal(denied.error.code, 'forbidden')
  assert.equal(JSON.stringify(denied).includes(hit.candidate_ref), false)
  assert.equal(JSON.stringify(denied).includes(album1), false)
  assert.equal(JSON.stringify(denied).includes(r07.version_id), false)

  // Already granted shows actual read, no confirm.
  st = await statusCall(album1)
  assert.equal(st.json.action, 'already_granted')
  assert.equal(st.json.can_confirm, false)
  assert.equal(st.json.target.granted, true)
  assert.equal(st.json.target.higher || false, false)
  assert.deepEqual(st.json.target.scopes, ['read'])

  // Update flow: second album on same binding via If-Match full grant set.
  st = await statusCall(album2)
  assert.equal(st.res.status, 200, st.text)
  assert.equal(st.json.action, 'update_grants')
  assert.equal(st.json.can_confirm, true)
  assert.equal(st.json.binding.revision, 1)
  assert.equal(st.json.planned_grants.length, 2)
  cf = await jsonCall(publicBaseUrl + '/manage/api/authorization/confirm', {
    method: 'POST', headers: writeHeaders(), body: JSON.stringify({ album_id: album2, confirm: true }),
  })
  assert.equal(cf.res.status, 200, cf.text)
  assert.equal(cf.json.operation.phase, 'done', cf.text)
  assert.equal(cf.json.operation.mode, 'update')
  assert.equal(cf.json.operation.revision, 2)
  const r01Update = await jsonCall(core.baseUrl + '/v2/me', { headers: { authorization: 'Bearer ' + tokens.mgr } })
  const binding2 = r01Update.json.data.bindings[0]
  assert.equal(binding2.revision, 2)
  const live = binding2.grants.filter(g => !g.revoked_at)
  assert.equal(live.length, 2)
  const byAlbum = Object.fromEntries(live.map(g => [g.album_id, g]))
  assert.equal(byAlbum[album1].scopes, '["read"]')
  assert.equal(byAlbum[album2].scopes, '["read"]')
  assert.equal(live.filter(g => g.is_default).length, 1)
  assert.equal(byAlbum[album1].is_default, true, 'existing default preserved')
  assert.equal(byAlbum[album2].is_default || false, false)

  const hostMe2 = await jsonCall(core.baseUrl + '/v2/me', { headers: { authorization: 'Bearer ' + tokens.host } })
  assert.equal(hostMe2.res.status, 200)
  assert.deepEqual([...hostMe2.json.data.identity.album_ids].sort(), [album1, album2].sort())

  // Evidence redaction: store and logs must not contain proof or credentials.
  const storePath = path.join(workDir, 'manage_authorization.local.json')
  if (fs.existsSync(storePath)) {
    const storeText = fs.readFileSync(storePath, 'utf8')
    for (const secret of [tokens.mgr, tokens.host, tokens.owner, instanceSecret]) {
      assert.equal(storeText.includes(secret), false)
    }
  }
  const logs = manage.getLogs()
  for (const secret of [tokens.mgr, tokens.host, tokens.owner, instanceSecret]) {
    assert.equal(logs.includes(secret), false, 'manage logs must not leak credentials')
  }
  for (const msg of fx.logs) {
    for (const secret of [tokens.mgr, tokens.host, tokens.owner, instanceSecret]) {
      assert.equal(msg.includes(secret), false)
    }
  }
  // Keep a small redacted evidence summary for handoff (no secrets/proofs).
  const evidenceDir = path.join(repoRoot, 'tmp', 'fix01c-stage3-evidence')
  fs.mkdirSync(evidenceDir, { recursive: true })
  fs.writeFileSync(path.join(evidenceDir, 'real-core-e2e-redacted.json'), JSON.stringify({
    core: 'real built tokilife core', manage: 'real built tokilife manage',
    plugin: 'real DSH plugin handoff worker (test webServer fixture, not real DSH host)',
    r07: r07,
    r06_create: { binding_id: binding1.binding_id, revision: binding1.revision, owner_id: binding1.space_id, grants: binding1.grants.map(g => ({ album_id: g.album_id, scopes: g.scopes, is_default: g.is_default })) },
    r06_update: { revision: binding2.revision, grants: live.map(g => ({ album_id: g.album_id, scopes: g.scopes, is_default: g.is_default })) },
    host_r01_album_ids: hostMe2.json.data.identity.album_ids,
    album_search: searchEvidence,
    unbound_host_session_forbidden: true,
    real_dsh_host: 'not run (pending evidence)',
  }, null, 2) + '\n')
})