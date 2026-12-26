// FIX-01C phase 2: real Core + real manage service create-character/album/photo workflow.
// Exercises the fixed management endpoints through a valid management session, with a
// forwarding proxy that injects upstream response loss after real Core commits to prove
// idempotent recovery against one real character/album/photo/version.
import assert from 'node:assert/strict'
import { spawn, spawnSync } from 'node:child_process'
import { createHash, createHmac, randomBytes } from 'node:crypto'
import { once } from 'node:events'
import fs from 'node:fs'
import http from 'node:http'
import { createRequire } from 'node:module'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'

import { freePort, startCoreProcess, waitFor } from './slice5-helpers.js'

const require = createRequire(import.meta.url)
const { DatabaseSync } = require('node:sqlite')
const exe = process.env.TOKILIFE_TEST_EXE || ''

function setCookies(res) {
  if (typeof res.headers.getSetCookie === 'function') return res.headers.getSetCookie()
  const raw = res.headers.get('set-cookie')
  return raw ? [raw] : []
}

function signTicketRequest(secret, instanceId, body) {
  const ts = String(Math.floor(Date.now() / 1000))
  const nonce = randomBytes(16).toString('hex')
  const digest = createHash('sha256').update(body).digest('hex')
  const canonical = ['POST', '/internal/manage/entry-ticket', ts, nonce, digest].join('\n')
  const signature = createHmac('sha256', secret).update(canonical).digest('hex')
  return {
    'content-type': 'application/json',
    'x-tokilife-instance': instanceId,
    'x-tokilife-timestamp': ts,
    'x-tokilife-nonce': nonce,
    'x-tokilife-signature': signature,
  }
}

async function startManageProcess(t, { configPath, publicBaseUrl, managerEnvName, managerToken }) {
  const child = spawn(exe, ['manage', '--config', configPath, '--watch-stdin'], {
    cwd: os.tmpdir(),
    env: { ...process.env, ...(managerEnvName ? { [managerEnvName]: managerToken } : {}) },
    stdio: ['pipe', 'pipe', 'pipe'], windowsHide: true,
  })
  let output = ''
  child.stdout.on('data', chunk => { output = (output + chunk.toString()).slice(-100000) })
  child.stderr.on('data', chunk => { output = (output + chunk.toString()).slice(-100000) })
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
  return { child, stop, getOutput: () => output }
}

async function setupInstall({ exePath, workDir, coreBaseUrl, spaceId, managerCredFile, instanceId, env }) {
  const managePort = await freePort()
  const publicBaseUrl = `http://127.0.0.1:${managePort}`
  const configPath = path.join(workDir, 'manage_service.local.json')
  const installFile = path.join(workDir, 'manage_install.local.json')
  const init = spawnSync(exePath, [
    'manage-init', '--config', configPath, '--instance-id', instanceId,
    '--label', instanceId, '--core', coreBaseUrl, '--space', spaceId,
    '--manager-credential', managerCredFile, '--plugin-install', installFile,
    '--listen', `127.0.0.1:${managePort}`, '--public-base-url', publicBaseUrl,
  ], { cwd: workDir, encoding: 'utf8', windowsHide: true, env })
  assert.equal(init.status, 0, init.stderr || init.stdout)
  const install = JSON.parse(fs.readFileSync(installFile, 'utf8'))
  return { managePort, publicBaseUrl, configPath, installFile, install }
}

async function redeemViaSignedTicket(install, coreBaseUrl, spaceId) {
  const body = JSON.stringify({ core_base_url: coreBaseUrl, space_id: spaceId })
  const ticketRes = await fetch(install.service_url + '/internal/manage/entry-ticket', {
    method: 'POST', headers: signTicketRequest(install.instance_secret, install.instance_id, body), body,
  })
  const ticketText = await ticketRes.text()
  assert.equal(ticketRes.status, 201, ticketText)
  const entryUrl = JSON.parse(ticketText).entry_url
  const redeem = await fetch(entryUrl, { redirect: 'manual' })
  const redeemText = await redeem.text()
  assert.equal(redeem.status, 303, redeemText)
  assert.equal(redeem.headers.get('location'), '/manage')
  const cookies = setCookies(redeem)
  assert.equal(cookies.length, 1, 'same-space redemption must establish one session cookie')
  return cookies[0].split(';')[0]
}

function extractCsrf(html) {
  const match = html.match(/<meta name="tokilife-manage-csrf" content="([^"]+)">/)
  assert.ok(match, 'manage page must contain the CSRF meta tag')
  return match[1]
}

function manageHeaders(publicBaseUrl, cookie, csrf, extra = {}) {
  const headers = { cookie, origin: publicBaseUrl, 'sec-fetch-site': 'same-origin', 'x-tokilife-csrf': csrf }
  return Object.assign(headers, extra)
}

async function jsonCall(url, { method = 'GET', cookie, csrf, body, headers = {}, publicBaseUrl } = {}) {
  const h = { ...headers }
  if (cookie) h.cookie = cookie
  if (csrf) {
    h.origin = publicBaseUrl
    h['sec-fetch-site'] = 'same-origin'
    h['x-tokilife-csrf'] = csrf
  }
  const res = await fetch(url, { method, headers: h, ...(body !== undefined ? { body } : {}) })
  const text = await res.text()
  let json = null
  try { json = text ? JSON.parse(text) : null } catch {}
  return { res, text, json }
}

function buildMultipart(fields, fileName, fileBytes, boundary) {
  const parts = []
  for (const [name, value] of Object.entries(fields)) {
    parts.push(Buffer.from(`--${boundary}\r\nContent-Disposition: form-data; name="${name}"\r\n\r\n${value}\r\n`))
  }
  parts.push(Buffer.from(
    `--${boundary}\r\nContent-Disposition: form-data; name="file"; filename="${fileName}"\r\n` +
    'Content-Type: application/octet-stream\r\n\r\n',
  ))
  parts.push(Buffer.from(fileBytes))
  parts.push(Buffer.from(`\r\n--${boundary}--\r\n`))
  return {
    body: Buffer.concat(parts),
    contentType: `multipart/form-data; boundary=${boundary}`,
  }
}

async function startCoreProxy(t, targetBaseUrl) {
  const target = new URL(targetBaseUrl)
  const plans = new Map()
  const requests = []
  const server = http.createServer(async (req, res) => {
    const chunks = []
    for await (const chunk of req) chunks.push(chunk)
    const body = Buffer.concat(chunks)
    const pathname = new URL(req.url, 'http://proxy.local').pathname
    const planKey = `${req.method} ${pathname}`
    requests.push({
      method: req.method, path: pathname, headers: { ...req.headers }, bodyLength: body.length,
    })
    const queue = plans.get(planKey)
    const mode = queue && queue.length ? queue.shift() : null
    if (mode === 'before') {
      res.writeHead(503, { 'content-type': 'application/json' })
      res.end('{"error":{"code":"injected_unavailable"}}')
      return
    }
    let upstream
    try {
      upstream = await new Promise((resolve, reject) => {
        const headers = { ...req.headers, host: target.host }
        delete headers.connection
        const preq = http.request({
          hostname: target.hostname, port: target.port, path: req.url, method: req.method, headers,
        }, pres => {
          const bodyChunks = []
          pres.on('data', c => bodyChunks.push(c))
          pres.on('end', () => resolve({
            status: pres.statusCode, headers: pres.headers, body: Buffer.concat(bodyChunks),
          }))
        })
        preq.on('error', reject)
        preq.end(body)
      })
    } catch (err) {
      res.writeHead(502, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ error: { code: 'proxy_upstream_error' } }))
      return
    }
    if (mode === 'after') {
      // Real Core has committed; the caller sees a lost response and must retry
      // with the same Idempotency-Key and original content/preconditions.
      res.writeHead(502, { 'content-type': 'application/json' })
      res.end('{"error":{"code":"injected_response_lost"}}')
      return
    }
    res.writeHead(upstream.status, upstream.headers)
    res.end(upstream.body)
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  t.after(() => new Promise(resolve => { server.closeAllConnections?.(); server.close(() => resolve()) }))
  const port = server.address().port
  return {
    baseUrl: `http://127.0.0.1:${port}`,
    requests,
    injectAfter(method, pathname) {
      const key = `${method} ${pathname}`
      if (!plans.has(key)) plans.set(key, [])
      plans.get(key).push('after')
    },
    injectBefore(method, pathname) {
      const key = `${method} ${pathname}`
      if (!plans.has(key)) plans.set(key, [])
      plans.get(key).push('before')
    },
  }
}

function tableCounts(dbPath) {
  const db = new DatabaseSync(dbPath, { readOnly: true })
  const tables = ['characters', 'bindings', 'grants', 'assets', 'deliveries', 'generations', 'operations']
  const out = {}
  for (const table of tables) {
    out[table] = Number(db.prepare(`SELECT COUNT(*) AS n FROM ${table}`).get().n)
  }
  db.close()
  return out
}

function countFiles(dir) {
  if (!fs.existsSync(dir)) return 0
  let count = 0
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const child = path.join(dir, entry.name)
    if (entry.isDirectory()) count += countFiles(child)
    else if (entry.isFile()) count += 1
  }
  return count
}

function sha256Hex(data) {
  return createHash('sha256').update(data).digest('hex')
}

test('FIX-01C phase 2: real Core create character, album and one existing photo via manage workflow', {
  skip: exe ? false : 'set TOKILIFE_TEST_EXE to run against a built binary',
  timeout: 180000,
}, async (t) => {
  const repoRoot = path.resolve(import.meta.dirname, '../../..')
  const testBase = path.join(repoRoot, 'tmp', 'fix01c-stage2')
  fs.mkdirSync(testBase, { recursive: true })
  const coreRoot = fs.mkdtempSync(path.join(testBase, 'core-workflow-'))
  fs.mkdirSync(path.join(coreRoot, 'assets'), { recursive: true })
  const workBase = fs.mkdtempSync(path.join(testBase, 'manage-workflow-'))
  t.after(() => { try { fs.rmSync(coreRoot, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {} })
  t.after(() => { try { fs.rmSync(workBase, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {} })

  const envNames = {
    sign: 'TEST_FIX01C_S2_SIGN', owner: 'TEST_FIX01C_S2_OWNER',
    mgr: 'TEST_FIX01C_S2_MGR', host: 'TEST_FIX01C_S2_HOST', subj: 'TEST_FIX01C_S2_SUBJ',
  }
  const tokens = {
    owner: 'tok-s2-owner-' + randomBytes(8).toString('hex'),
    mgr: 'tok-s2-mgr-' + randomBytes(8).toString('hex'),
    host: 'tok-s2-host-' + randomBytes(8).toString('hex'),
  }
  const core = await startCoreProcess({
    exe, t, name: 'fix01c-stage2-workflow', root: coreRoot, readyToken: tokens.mgr,
    config: {
      data_dir: './data',
      media_signing_key_env: envNames.sign,
      characters: { dafeyu: { assets_dir: './assets', timezone: 'Asia/Shanghai', cooldown_minutes: 0 } },
      owners: { 'owner-a': { token_env: envNames.owner, character_ids: ['dafeyu'] } },
      v2_managers: { 'mgr-a': { token_env: envNames.mgr, space_id: 'space-a' } },
      v2_hosts: { 'host-r01': { token_env: envNames.host, subject_env: envNames.subj } },
    },
    env: {
      ...process.env, ARK_API_KEY: '',
      [envNames.sign]: '7e'.repeat(32), [envNames.owner]: tokens.owner,
      [envNames.mgr]: tokens.mgr, [envNames.host]: tokens.host, [envNames.subj]: 'stage2-account',
    },
  })

  const proxy = await startCoreProxy(t, core.baseUrl)
  const credFile = path.join(workBase, 'v2_manager.local.json')
  fs.writeFileSync(credFile, JSON.stringify({
    manager_id: 'mgr-a', space_id: 'space-a', token_env: envNames.mgr, token: tokens.mgr,
  }))
  const env = { ...process.env, [envNames.mgr]: tokens.mgr }
  const install = await setupInstall({
    exePath: exe, workDir: workBase, coreBaseUrl: proxy.baseUrl, spaceId: 'space-a',
    managerCredFile: credFile, instanceId: 'stage2-workflow', env,
  })
  let manage = await startManageProcess(t, {
    configPath: install.configPath, publicBaseUrl: install.publicBaseUrl,
    managerEnvName: envNames.mgr, managerToken: tokens.mgr,
  })
  let cookie = await redeemViaSignedTicket(install.install, proxy.baseUrl, 'space-a')
  const pageRes = await fetch(install.publicBaseUrl + '/manage', { headers: { cookie } })
  const pageText = await pageRes.text()
  assert.equal(pageRes.status, 200, pageText)
  assert.ok(pageText.includes('space-a'))
  assert.ok(pageText.includes('data-nav="albums"'))
  assert.ok(pageText.includes('data-nav="access"'))
  assert.ok(pageText.includes('data-nav="studio"'))
  assert.ok(pageText.includes('data-nav="settings"'))
  assert.ok(pageText.includes('/manage/static/app.js'))
  assert.equal(pageText.includes('<iframe'), false, 'single-shell console must not use iframes')
  let csrf = extractCsrf(pageText)

  const dbPath = path.join(coreRoot, 'data', 'v2', 'tokilife_v2.db')
  const storageDir = path.join(coreRoot, 'data', 'storage')
  // Give the same manager credential control of a second isolated space with
  // foreign characters/albums. Direct Core R01 proves the credential covers
  // both spaces; manage R01 and every management route must stay fixed to space-a.
  const foreignNoAlbum = 'foreign-no-album-' + randomBytes(3).toString('hex')
  const foreignAlbumChar = 'foreign-album-char-' + randomBytes(3).toString('hex')
  const foreignAlbumId = 'a-foreign-' + randomBytes(4).toString('hex')
  const foreignSpace = 'space-b'
  const nowMs = Date.now()
  {
    const db = new DatabaseSync(dbPath)
    db.prepare(`INSERT INTO operations (principal_key, idempotency_key, fingerprint, action, decision, target_type, target_id, source, created_ms, updated_ms)
      VALUES (?,?,?,?,?,?,?,?,?,?)`).run(
      'manager:mgr-a', 'space.create:fix01c-rework-' + randomBytes(4).toString('hex'), 'fix01c-rework-space-b',
      'space.create', 'applied', 'space', foreignSpace, 'internal', nowMs, nowMs,
    )
    db.prepare(`INSERT INTO characters (character_id, owner_id, display_name, profile_revision, album_id, album_name, album_mode, album_timezone, album_revision, created_ms, updated_ms)
      VALUES (?,?,?,?,?,?,?,?,?,?,?)`).run(
      foreignNoAlbum, foreignSpace, '其他空间无册角色', 1, null, null, null, null, 0, nowMs, nowMs,
    )
    db.prepare(`INSERT INTO characters (character_id, owner_id, display_name, profile_revision, album_id, album_name, album_mode, album_timezone, album_revision, created_ms, updated_ms)
      VALUES (?,?,?,?,?,?,?,?,?,?,?)`).run(
      foreignAlbumChar, foreignSpace, '其他空间有册角色', 1, foreignAlbumId, '其他空间相册', 'standalone', 'Asia/Shanghai', 1, nowMs, nowMs,
    )
    db.close()
  }
  const rawCoreMeRes = await fetch(core.baseUrl + '/v2/me', { headers: { authorization: 'Bearer ' + tokens.mgr } })
  const rawCoreMeText = await rawCoreMeRes.text()
  assert.equal(rawCoreMeRes.status, 200, rawCoreMeText)
  const rawCoreMe = JSON.parse(rawCoreMeText)
  assert.deepEqual([...rawCoreMe.data.identity.space_ids].sort(), ['space-a', 'space-b'], 'manager credential must cover both spaces')
  assert.ok(rawCoreMe.data.characters.some(c => c.character_id === foreignNoAlbum), 'raw Core R01 sees foreign-space character')
  const receipt = {
    scope: 'isolated test space-a with same manager credential covering space-a and space-b',
    branchHead: '884973b71b341914a016c3cc8305834e61447e02',
    checks: { multi_space_manager_credential_used: true },
  }
  const baseCounts = tableCounts(dbPath)
  const baseFiles = countFiles(storageDir)

  async function ackPending(pendingID, key) {
    const ack = await jsonCall(install.publicBaseUrl + '/manage/api/pending/ack', {
      method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ pending_id: pendingID, idempotency_key: key }),
    })
    assert.equal(ack.res.status, 200, ack.text)
    assert.equal(ack.json.cleared, true)
    const afterAck = await jsonCall(install.publicBaseUrl + '/manage/api/me', { cookie })
    assert.equal(afterAck.res.status, 200, afterAck.text)
    assert.equal(afterAck.json.pending, null)
  }

  // ---- R02 response loss and recovery: one real character ----
  const primaryName = '阶段二主角色-' + randomBytes(3).toString('hex')
  const characterKey = 's2-char-primary-' + randomBytes(6).toString('hex')
  const charBody = JSON.stringify({ display_name: primaryName })
  proxy.injectAfter('POST', '/v2/characters')
  let out = await jsonCall(install.publicBaseUrl + '/manage/api/characters', {
    method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': characterKey }, body: charBody,
  })
  assert.equal(out.res.status, 502, out.text)
  let counts = tableCounts(dbPath)
  assert.equal(counts.characters, baseCounts.characters + 1, 'real Core committed one character before response loss')
  let meRes = await jsonCall(install.publicBaseUrl + '/manage/api/me', { cookie })
  assert.equal(meRes.res.status, 200, meRes.text)
  assert.equal(meRes.json.pending.stage, 'character')
  assert.equal(meRes.json.pending.idempotency_key, characterKey)
  assert.equal(meRes.json.pending.body, charBody)
  const r02PendingId = meRes.json.pending.id
  assert.ok(r02PendingId)
  assert.equal(meRes.text.includes(foreignNoAlbum), false, 'manage R01 /me must not expose foreign-space characters')
  assert.equal(meRes.text.includes(foreignAlbumChar), false)
  assert.equal(meRes.text.includes(foreignAlbumId), false)
  for (const secret of [tokens.mgr, tokens.host, tokens.owner, cookie]) {
    assert.equal(meRes.text.includes(secret), false, 'pending/me response must not contain credentials')
  }
  // Generic acknowledgement must be refused while the Core outcome is unknown;
  // the record, original key and original request must remain intact.
  const prematureAck = await jsonCall(install.publicBaseUrl + '/manage/api/pending/ack', {
    method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ pending_id: r02PendingId, idempotency_key: characterKey }),
  })
  assert.equal(prematureAck.res.status, 200, prematureAck.text)
  assert.equal(prematureAck.json.cleared, false, 'unknown pending must not be acknowledged')
  meRes = await jsonCall(install.publicBaseUrl + '/manage/api/me', { cookie })
  assert.equal(meRes.res.status, 200, meRes.text)
  assert.equal(meRes.json.pending.id, r02PendingId)
  assert.equal(meRes.json.pending.idempotency_key, characterKey)
  assert.equal(meRes.json.pending.body, charBody)
  assert.equal(meRes.json.pending.result_known, false)
  receipt.checks.unconfirmed_pending_ack_refused = true
  // Restart the real manage service while keeping Core and the installation
  // configuration intact; the pending record must survive on disk and be
  // recovered after re-entering from the original DSH installation.
  const pendingFile = path.join(workBase, 'manage_pending.local.json')
  const pendingDiskText = fs.readFileSync(pendingFile, 'utf8')
  for (const secret of [tokens.mgr, tokens.host, tokens.owner]) {
    assert.equal(pendingDiskText.includes(secret), false, 'persisted pending record must not contain credentials')
  }
  await manage.stop()
  manage = await startManageProcess(t, {
    configPath: install.configPath, publicBaseUrl: install.publicBaseUrl,
    managerEnvName: envNames.mgr, managerToken: tokens.mgr,
  })
  const oldSession = await jsonCall(install.publicBaseUrl + '/manage/api/me', { cookie })
  assert.equal(oldSession.res.status, 401, oldSession.text)
  // DSH re-entry / new valid management session for the same installation sees
  // the same pending operation and resumes with the original key/body.
  cookie = await redeemViaSignedTicket(install.install, proxy.baseUrl, 'space-a')
  const page2 = await fetch(install.publicBaseUrl + '/manage', { headers: { cookie } })
  const page2Text = await page2.text()
  assert.equal(page2.status, 200, page2Text)
  csrf = extractCsrf(page2Text)
  meRes = await jsonCall(install.publicBaseUrl + '/manage/api/me', { cookie })
  assert.equal(meRes.json.pending.id, r02PendingId, 'pending character must be restored after manage restart and DSH re-entry')
  receipt.checks.pending_persisted_across_manage_restart = true
  receipt.checks.pending_persisted_across_relogin_and_acked = true
  const blockedNew = await jsonCall(install.publicBaseUrl + '/manage/api/characters', {
    method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': 's2-char-other-' + randomBytes(5).toString('hex') },
    body: JSON.stringify({ display_name: '不应新建的另一个角色' }),
  })
  assert.equal(blockedNew.res.status, 409, blockedNew.text)
  assert.ok(blockedNew.text.includes('pending_operation_exists'), blockedNew.text)
  assert.equal(tableCounts(dbPath).characters, baseCounts.characters + 1, 'new key while pending unknown must not write')
  out = await jsonCall(install.publicBaseUrl + '/manage/api/characters', {
    method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': characterKey }, body: charBody,
  })
  assert.equal(out.res.status, 201, out.text)
  assert.equal(out.res.headers.get('idempotency-replayed'), 'true')
  const characterId = out.json.data.character_id
  assert.ok(characterId)
  counts = tableCounts(dbPath)
  assert.equal(counts.characters, baseCounts.characters + 1, 'R02 retry must not add a second character')
  meRes = await jsonCall(install.publicBaseUrl + '/manage/api/me', { cookie })
  assert.equal(meRes.json.pending.result_known, true)
  assert.equal(meRes.json.pending.result.character_id, characterId)
  await ackPending(r02PendingId, characterKey)
  receipt.checks.pending_persisted_across_relogin_and_acked = true
  const exactRes = await jsonCall(install.publicBaseUrl + '/manage/api/characters/' + encodeURIComponent(characterId), {
    cookie,
  })
  assert.equal(exactRes.res.status, 200, exactRes.text)
  assert.equal(exactRes.json.character.character_id, characterId)
  receipt.flow = { character_id: characterId, display_name: primaryName }
  receipt.checks.r02_response_loss_single_character = true

  // ---- R03 response loss and recovery: one real album, same character ----
  const albumKey = 's2-album-primary-' + randomBytes(6).toString('hex')
  const albumBody = JSON.stringify({ mode: 'standalone', timezone: 'Asia/Shanghai' })
  const albumPath = `/manage/api/characters/${encodeURIComponent(characterId)}/album`
  proxy.injectAfter('PUT', `/v2/characters/${characterId}/album`)
  out = await jsonCall(install.publicBaseUrl + albumPath, {
    method: 'PUT', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': albumKey }, body: albumBody,
  })
  assert.equal(out.res.status, 502, out.text)
  counts = tableCounts(dbPath)
  const albumCountAfterLoss = counts.characters
  assert.ok(albumCountAfterLoss >= baseCounts.characters + 1)
  meRes = await jsonCall(install.publicBaseUrl + '/manage/api/me', { cookie })
  assert.equal(meRes.json.pending.stage, 'album')
  assert.equal(meRes.json.pending.character_id, characterId)
  assert.equal(meRes.json.pending.idempotency_key, albumKey)
  assert.equal(meRes.json.pending.body, albumBody)
  const r03PendingId = meRes.json.pending.id
  out = await jsonCall(install.publicBaseUrl + albumPath, {
    method: 'PUT', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': albumKey }, body: albumBody,
  })
  assert.equal(out.res.status, 201, out.text)
  assert.equal(out.res.headers.get('idempotency-replayed'), 'true')
  const albumId = out.json.data.album_id
  assert.ok(albumId)
  await ackPending(r03PendingId, albumKey)
  const readbackAlbum = await jsonCall(install.publicBaseUrl + '/manage/api/characters/' + encodeURIComponent(characterId), { cookie })
  assert.equal(readbackAlbum.res.status, 200, readbackAlbum.text)
  assert.equal(readbackAlbum.json.character.album_id, albumId)
  assert.equal(readbackAlbum.json.character.mode, 'standalone')
  assert.equal(readbackAlbum.json.character.timezone, 'Asia/Shanghai')
  receipt.flow.album_id = albumId
  receipt.checks.r03_response_loss_single_album = true

  // ---- Character succeeded, album creation failed before write, then resumes with same character_id ----
  const resumeName = '续办角色-' + randomBytes(3).toString('hex')
  out = await jsonCall(install.publicBaseUrl + '/manage/api/characters', {
    method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': 's2-char-resume-' + randomBytes(6).toString('hex') },
    body: JSON.stringify({ display_name: resumeName }),
  })
  assert.equal(out.res.status, 201, out.text)
  const resumeCharId = out.json.data.character_id
  const resumeAlbumKey = 's2-album-resume-' + randomBytes(6).toString('hex')
  const resumeAlbumBody = JSON.stringify({ mode: 'upstream', timezone: 'UTC' })
  proxy.injectBefore('PUT', `/v2/characters/${resumeCharId}/album`)
  out = await jsonCall(install.publicBaseUrl + '/manage/api/characters/' + encodeURIComponent(resumeCharId) + '/album', {
    method: 'PUT', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': resumeAlbumKey }, body: resumeAlbumBody,
  })
  assert.equal(out.res.status, 503, out.text)
  meRes = await jsonCall(install.publicBaseUrl + '/manage/api/me', { cookie })
  assert.equal(meRes.json.pending.stage, 'album')
  assert.equal(meRes.json.pending.character_id, resumeCharId)
  assert.equal(meRes.json.pending.idempotency_key, resumeAlbumKey)
  assert.equal(meRes.json.pending.body, resumeAlbumBody)
  const resumePendingId = meRes.json.pending.id
  const resumeBeforeRetry = await jsonCall(install.publicBaseUrl + '/manage/api/characters/' + encodeURIComponent(resumeCharId), { cookie })
  assert.equal(resumeBeforeRetry.res.status, 200, resumeBeforeRetry.text)
  assert.equal(resumeBeforeRetry.json.character.album_id ?? null, null, 'failed album creation must leave no album')
  meRes = await jsonCall(install.publicBaseUrl + '/manage/api/me', { cookie })
  assert.equal(meRes.json.pending.id, resumePendingId, 'readback without an album must keep pending')
  const resumeBlocked = await jsonCall(install.publicBaseUrl + '/manage/api/characters/' + encodeURIComponent(resumeCharId) + '/album', {
    method: 'PUT', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': 's2-album-other-' + randomBytes(5).toString('hex') },
    body: JSON.stringify({ mode: 'standalone', timezone: 'UTC' }),
  })
  assert.equal(resumeBlocked.res.status, 409, resumeBlocked.text)
  assert.ok(resumeBlocked.text.includes('pending_operation_exists'), resumeBlocked.text)
  out = await jsonCall(install.publicBaseUrl + '/manage/api/characters/' + encodeURIComponent(resumeCharId) + '/album', {
    method: 'PUT', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': resumeAlbumKey }, body: resumeAlbumBody,
  })
  assert.equal(out.res.status, 201, out.text)
  const resumeAlbumId = out.json.data.album_id
  await ackPending(resumePendingId, resumeAlbumKey)
  const resumeAfter = await jsonCall(install.publicBaseUrl + '/manage/api/characters/' + encodeURIComponent(resumeCharId), { cookie })
  assert.equal(resumeAfter.json.character.character_id, resumeCharId)
  assert.equal(resumeAfter.json.character.album_id, resumeAlbumId)
  receipt.checks.album_failure_resumes_same_character = resumeCharId

  // ---- Same-name character must never be guessed: explicit ID readback selects exact row ----
  out = await jsonCall(install.publicBaseUrl + '/manage/api/characters', {
    method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': 's2-char-same-name-' + randomBytes(6).toString('hex') },
    body: JSON.stringify({ display_name: primaryName }),
  })
  assert.equal(out.res.status, 201, out.text)
  const sameNameId = out.json.data.character_id
  assert.notEqual(sameNameId, characterId, 'same display_name creates a distinct character_id')
  const exactSame = await jsonCall(install.publicBaseUrl + '/manage/api/characters/' + encodeURIComponent(sameNameId), { cookie })
  assert.equal(exactSame.res.status, 200, exactSame.text)
  assert.equal(exactSame.json.character.character_id, sameNameId)
  assert.equal(exactSame.json.character.album_id ?? null, null)
  const exactPrimary = await jsonCall(install.publicBaseUrl + '/manage/api/characters/' + encodeURIComponent(characterId), { cookie })
  assert.equal(exactPrimary.json.character.character_id, characterId)
  assert.equal(exactPrimary.json.character.album_id, albumId)
  const r01Names = await jsonCall(install.publicBaseUrl + '/manage/api/me', { cookie })
  const sameNameRows = r01Names.json.characters.filter(c => c.display_name === primaryName)
  assert.equal(sameNameRows.length, 2)
  assert.deepEqual(new Set(sameNameRows.map(c => c.character_id)), new Set([characterId, sameNameId]))
  receipt.checks.same_name_requires_explicit_character_id = true

  // ---- R07 multipart import through a response loss: one real photo/version/original ----
  const imagePath = path.join(repoRoot, 'internal', 'studio', 'webui', 'builtin_scenes', 'living_room_afternoon.png')
  const imageBytes = fs.readFileSync(imagePath)
  const imageSha = sha256Hex(imageBytes)
  const sourceRef = 'stage2-existing-living-room-' + randomBytes(4).toString('hex')
  const summary = '午后客厅，窗边有绿植，沙发与木桌清晰可见，桌面摆着台灯。'
  const boundary = '----fix01cStage2' + randomBytes(8).toString('hex')
  const mp = buildMultipart({ purpose: 'daily', source_ref: sourceRef, sha256: imageSha, visual_summary: summary }, 'living-room.png', imageBytes, boundary)
  const photoKey = 's2-photo-primary-' + randomBytes(6).toString('hex')
  const photoPath = `/manage/api/albums/${encodeURIComponent(albumId)}/photo-versions`
  const photoHeaders = { 'content-type': mp.contentType, 'idempotency-key': photoKey }
  proxy.injectAfter('POST', `/v2/albums/${albumId}/photo-versions`)
  out = await jsonCall(install.publicBaseUrl + photoPath, {
    method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl, headers: photoHeaders, body: mp.body,
  })
  assert.equal(out.res.status, 502, out.text)
  counts = tableCounts(dbPath)
  assert.equal(counts.assets, baseCounts.assets + 1, 'real Core committed one asset/version before response loss')
  const filesAfterLoss = countFiles(storageDir)
  assert.equal(filesAfterLoss, baseFiles + 1, 'one original file stored before response loss')
  meRes = await jsonCall(install.publicBaseUrl + '/manage/api/me', { cookie })
  assert.equal(meRes.json.pending.stage, 'photo')
  assert.equal(meRes.json.pending.album_id, albumId)
  assert.equal(meRes.json.pending.idempotency_key, photoKey)
  assert.equal(meRes.json.pending.source_ref, sourceRef)
  assert.equal(meRes.json.pending.purpose, 'daily')
  assert.equal(meRes.json.pending.sha256, imageSha)
  assert.equal(meRes.json.pending.visual_summary, summary)
  const photoPendingId = meRes.json.pending.id
  assert.equal(meRes.text.includes('\u0089PNG'), false, 'pending photo metadata must not include file bytes')
  for (const secret of [tokens.mgr, tokens.host, tokens.owner, cookie]) {
    assert.equal(meRes.text.includes(secret), false, 'pending photo response must not contain credentials')
  }
  // A similar single entry in R09 does not resolve/confirm the pending import.
  out = await jsonCall(install.publicBaseUrl + `/manage/api/albums/${encodeURIComponent(albumId)}/photos/search`, {
    method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json' }, body: JSON.stringify({ limit: 10 }),
  })
  assert.equal(out.res.status, 200, out.text)
  assert.equal(out.json.data.items.length, 1)
  assert.equal(out.json.data.items[0].visual_summary, summary)
  meRes = await jsonCall(install.publicBaseUrl + '/manage/api/me', { cookie })
  assert.equal(meRes.json.pending.id, photoPendingId, 'R09 list must not confirm a pending photo')
  // A different file digest or changed summary with the same key is rejected,
  // preserves the pending record, and never reaches Core or adds a version.
  const proxyPhotoCallsBeforeMismatch = proxy.requests.filter(r => r.method === 'POST' && r.path === `/v2/albums/${albumId}/photo-versions`).length
  const otherImageBytes = fs.readFileSync(path.join(path.dirname(imagePath), 'bedroom_cozy_night.png'))
  const otherSha = sha256Hex(otherImageBytes)
  assert.notEqual(otherSha, imageSha)
  const mismatchBoundary = '----fix01cStage2Mismatch' + randomBytes(8).toString('hex')
  const mismatchMp = buildMultipart({ purpose: 'daily', source_ref: sourceRef, sha256: otherSha, visual_summary: summary }, 'bedroom.png', otherImageBytes, mismatchBoundary)
  out = await jsonCall(install.publicBaseUrl + photoPath, {
    method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': mismatchMp.contentType, 'idempotency-key': photoKey }, body: mismatchMp.body,
  })
  assert.equal(out.res.status, 409, out.text)
  assert.ok(out.text.includes('key_conflict'), out.text)
  const changedSummaryBoundary = '----fix01cStage2Summary' + randomBytes(8).toString('hex')
  const changedSummaryMp = buildMultipart({ purpose: 'daily', source_ref: sourceRef, sha256: imageSha, visual_summary: '不同的画面描述' }, 'living-room.png', imageBytes, changedSummaryBoundary)
  out = await jsonCall(install.publicBaseUrl + photoPath, {
    method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': changedSummaryMp.contentType, 'idempotency-key': photoKey }, body: changedSummaryMp.body,
  })
  assert.equal(out.res.status, 409, out.text)
  assert.ok(out.text.includes('key_conflict'), out.text)
  assert.equal(proxy.requests.filter(r => r.method === 'POST' && r.path === `/v2/albums/${albumId}/photo-versions`).length, proxyPhotoCallsBeforeMismatch, 'mismatched photo retries must not reach Core')
  meRes = await jsonCall(install.publicBaseUrl + '/manage/api/me', { cookie })
  assert.equal(meRes.json.pending.id, photoPendingId)
  assert.equal(meRes.json.pending.sha256, imageSha)
  assert.equal(tableCounts(dbPath).assets, baseCounts.assets + 1)
  assert.equal(countFiles(storageDir), baseFiles + 1)
  // Re-select the original file (new multipart boundary, same sha/fields) and retry the original key.
  const retryBoundary = '----fix01cStage2Retry' + randomBytes(8).toString('hex')
  const retryMp = buildMultipart({ purpose: 'daily', source_ref: sourceRef, sha256: imageSha, visual_summary: summary }, 'living-room.png', imageBytes, retryBoundary)
  out = await jsonCall(install.publicBaseUrl + photoPath, {
    method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': retryMp.contentType, 'idempotency-key': photoKey }, body: retryMp.body,
  })
  assert.equal(out.res.status, 201, out.text)
  assert.equal(out.res.headers.get('idempotency-replayed'), 'true')
  const photoId = out.json.data.photo_id
  const versionId = out.json.data.version_id
  assert.ok(photoId && versionId)
  meRes = await jsonCall(install.publicBaseUrl + '/manage/api/me', { cookie })
  assert.equal(meRes.json.pending.result_known, true)
  assert.equal(meRes.json.pending.result.photo_id, photoId)
  assert.equal(meRes.json.pending.result.version_id, versionId)
  await ackPending(photoPendingId, photoKey)
  counts = tableCounts(dbPath)
  assert.equal(counts.assets, baseCounts.assets + 1, 'R07 retry must not add a second original/version')
  assert.equal(countFiles(storageDir), baseFiles + 1, 'R07 retry must not add a second stored original')
  receipt.flow.photo_id = photoId
  receipt.flow.version_id = versionId
  receipt.flow.source_ref = sourceRef
  receipt.checks.r07_response_loss_single_asset_version_original = true
  receipt.checks.pending_photo_reselect_mismatch_preserved = true

  // ---- R09 admin readback and R17 preview via manage view, no side effects ----
  const readBefore = tableCounts(dbPath)
  out = await jsonCall(install.publicBaseUrl + `/manage/api/albums/${encodeURIComponent(albumId)}/photos/search`, {
    method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json' }, body: JSON.stringify({ limit: 10 }),
  })
  assert.equal(out.res.status, 200, out.text)
  const items = out.json.data.items
  const current = items.filter(i => i.version_id === versionId && i.photo_id === photoId && i.availability === 'current')
  assert.equal(current.length, 1)
  assert.equal(current[0].visual_summary, summary)
  const previewRes = await fetch(install.publicBaseUrl + `/manage/api/albums/${encodeURIComponent(albumId)}/photos/${encodeURIComponent(versionId)}/media`, {
    headers: { cookie },
  })
  const previewBytes = Buffer.from(await previewRes.arrayBuffer())
  assert.equal(previewRes.status, 200)
  assert.equal(previewBytes.length, imageBytes.length)
  assert.ok(previewBytes.equals(imageBytes), 'R17 preview returns the imported original bytes')
  assert.equal(previewRes.headers.get('x-content-sha256'), imageSha)
  assert.equal(previewRes.headers.get('cache-control'), 'no-store')
  const readAfter = tableCounts(dbPath)
  assert.deepEqual(readAfter, readBefore, 'R09/R17 readback and preview must not write tables')
  receipt.checks.r09_readback_and_r17_preview_no_side_effects = true

  // ---- Invalid media / oversize / missing description must not create new versions ----
  const validationCases = [
    {
      name: 'invalid_media',
      fields: { purpose: 'daily', source_ref: 'stage2-invalid-media-' + randomBytes(3).toString('hex'), sha256: sha256Hex(Buffer.from('not an image')), visual_summary: '无效媒体' },
      file: Buffer.from('not an image'), want: 415, wantCode: 'unsupported_media_type',
    },
    {
      name: 'missing_visual_summary',
      fields: { purpose: 'daily', source_ref: 'stage2-missing-summary-' + randomBytes(3).toString('hex'), sha256: imageSha, visual_summary: '' },
      file: imageBytes, want: 422, wantCode: 'invalid_argument',
    },
  ]
  for (const c of validationCases) {
    const before = tableCounts(dbPath)
    const filesBefore = countFiles(storageDir)
    const b = '----fix01cStage2' + randomBytes(8).toString('hex')
    const payload = buildMultipart(c.fields, 'invalid.png', c.file, b)
    const res = await jsonCall(install.publicBaseUrl + photoPath, {
      method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
      headers: { 'content-type': payload.contentType, 'idempotency-key': 's2-validation-' + c.name + '-' + randomBytes(4).toString('hex') },
      body: payload.body,
    })
    assert.equal(res.res.status, c.want, res.text)
    assert.ok(res.text.includes(c.wantCode), res.text)
    assert.deepEqual(tableCounts(dbPath), before, `${c.name} must not write tables`)
    assert.equal(countFiles(storageDir), filesBefore, `${c.name} must not store a file`)
  }
  {
    const before = tableCounts(dbPath)
    const filesBefore = countFiles(storageDir)
    const oversize = Buffer.alloc(20 * 1024 * 1024 + 1, 0x61)
    oversize[0] = 0x89
    const b = '----fix01cStage2' + randomBytes(8).toString('hex')
    const payload = buildMultipart({
      purpose: 'daily', source_ref: 'stage2-oversize-' + randomBytes(3).toString('hex'),
      sha256: sha256Hex(oversize), visual_summary: '超限文件',
    }, 'oversize.png', oversize, b)
    const res = await jsonCall(install.publicBaseUrl + photoPath, {
      method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
      headers: { 'content-type': payload.contentType, 'idempotency-key': 's2-validation-oversize-' + randomBytes(4).toString('hex') },
      body: payload.body,
    })
    assert.equal(res.res.status, 413, res.text)
    assert.ok(res.text.includes('payload_too_large'), res.text)
    assert.deepEqual(tableCounts(dbPath), before, 'oversize must not write tables')
    assert.equal(countFiles(storageDir), filesBefore, 'oversize must not store a file')
  }
  receipt.checks.invalid_media_oversize_missing_summary_no_new_version = true

  // ---- First-create conflict: read back existing album by exact character_id, never update ----
  const preCharRes = await core.mgrJson('POST', '/v2/characters', 's2-pre-char-' + randomBytes(4).toString('hex'), { display_name: '已有册角色-' + randomBytes(3).toString('hex') })
  assert.equal(preCharRes.status, 201, JSON.stringify(preCharRes.json))
  const preCharId = preCharRes.json.data.character_id
  const preAlbumRes = await core.mgrJson('PUT', `/v2/characters/${preCharId}/album`, 's2-pre-album-' + randomBytes(4).toString('hex'), {
    mode: 'standalone', timezone: 'UTC', name: '原相册',
  }, { 'If-None-Match': '*' })
  assert.equal(preAlbumRes.status, 201, JSON.stringify(preAlbumRes.json))
  const preAlbumId = preAlbumRes.json.data.album_id
  const beforeConflict = tableCounts(dbPath)
  out = await jsonCall(install.publicBaseUrl + `/manage/api/characters/${encodeURIComponent(preCharId)}/album`, {
    method: 'PUT', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': 's2-conflict-album-' + randomBytes(5).toString('hex') },
    body: JSON.stringify({ mode: 'upstream', timezone: 'Asia/Shanghai', name: '不应更新' }),
  })
  assert.equal(out.res.status, 412, out.text)
  assert.ok(out.text.includes('album_exists'), out.text)
  const conflictReadback = await jsonCall(install.publicBaseUrl + `/manage/api/characters/${encodeURIComponent(preCharId)}`, { cookie })
  assert.equal(conflictReadback.res.status, 200, conflictReadback.text)
  assert.equal(conflictReadback.json.character.album_id, preAlbumId)
  assert.equal(conflictReadback.json.character.mode, 'standalone')
  assert.equal(conflictReadback.json.character.timezone, 'UTC')
  const dbAfterConflict = new DatabaseSync(dbPath, { readOnly: true })
  const preAlbumRow = dbAfterConflict.prepare('SELECT album_id, album_mode, album_timezone, album_name FROM characters WHERE character_id = ?').get(preCharId)
  dbAfterConflict.close()
  assert.equal(preAlbumRow.album_id, preAlbumId)
  assert.equal(preAlbumRow.album_mode, 'standalone')
  assert.equal(preAlbumRow.album_timezone, 'UTC')
  assert.equal(preAlbumRow.album_name, '原相册', 'existing album must not be updated by first-create conflict')
  assert.deepEqual(tableCounts(dbPath), beforeConflict, 'first-create conflict must not change table counts')
  receipt.checks.album_exists_readback_no_auto_update = true

  // ---- Multi-space manager credential: fixed space only; foreign/missing targets 404 with no Core call ----
  const proxyCount = (method, pathname) => proxy.requests.filter(r => r.method === method && r.path === pathname).length
  const beforeForeign = tableCounts(dbPath)
  const filesBeforeForeign = countFiles(storageDir)
  const foreignBefore = {
    r03: proxyCount('PUT', `/v2/characters/${foreignNoAlbum}/album`),
    r07: proxyCount('POST', `/v2/albums/${foreignAlbumId}/photo-versions`),
    r09: proxyCount('POST', `/v2/albums/${foreignAlbumId}/photos/search`),
    r17: proxyCount('GET', `/v2/albums/${foreignAlbumId}/photos/${versionId}/media`),
  }
  const missingCharId = 'missing-char-' + randomBytes(4).toString('hex')
  const missingAlbumId = 'a-missing-' + randomBytes(4).toString('hex')
  let foreignRes = await jsonCall(install.publicBaseUrl + `/manage/api/characters/${encodeURIComponent(foreignNoAlbum)}/album`, {
    method: 'PUT', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': 's2-foreign-album-' + randomBytes(4).toString('hex') },
    body: JSON.stringify({ mode: 'standalone', timezone: 'Asia/Shanghai' }),
  })
  assert.equal(foreignRes.res.status, 404, foreignRes.text)
  assert.ok(foreignRes.text.includes('not_found'), foreignRes.text)
  foreignRes = await jsonCall(install.publicBaseUrl + `/manage/api/characters/${encodeURIComponent(missingCharId)}/album`, {
    method: 'PUT', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': 's2-missing-album-' + randomBytes(4).toString('hex') },
    body: JSON.stringify({ mode: 'standalone', timezone: 'Asia/Shanghai' }),
  })
  assert.equal(foreignRes.res.status, 404, foreignRes.text)
  assert.equal(proxyCount('PUT', `/v2/characters/${foreignNoAlbum}/album`), foreignBefore.r03, 'foreign R03 must not reach Core')
  assert.equal(proxyCount('PUT', `/v2/characters/${missingCharId}/album`), 0, 'missing R03 must not reach Core')
  const foreignPhotoBoundary = '----fix01cStage2Foreign' + randomBytes(8).toString('hex')
  const foreignPhotoMp = buildMultipart({ purpose: 'daily', source_ref: 'foreign-photo-attempt', sha256: imageSha, visual_summary: '其他空间照片' }, 'foreign.png', imageBytes, foreignPhotoBoundary)
  foreignRes = await jsonCall(install.publicBaseUrl + `/manage/api/albums/${encodeURIComponent(foreignAlbumId)}/photo-versions`, {
    method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': foreignPhotoMp.contentType, 'idempotency-key': 's2-foreign-photo-' + randomBytes(4).toString('hex') },
    body: foreignPhotoMp.body,
  })
  assert.equal(foreignRes.res.status, 404, foreignRes.text)
  foreignRes = await jsonCall(install.publicBaseUrl + `/manage/api/albums/${encodeURIComponent(missingAlbumId)}/photo-versions`, {
    method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': foreignPhotoMp.contentType, 'idempotency-key': 's2-missing-photo-' + randomBytes(4).toString('hex') },
    body: foreignPhotoMp.body,
  })
  assert.equal(foreignRes.res.status, 404, foreignRes.text)
  assert.equal(proxyCount('POST', `/v2/albums/${foreignAlbumId}/photo-versions`), foreignBefore.r07, 'foreign R07 must not reach Core')
  assert.equal(proxyCount('POST', `/v2/albums/${missingAlbumId}/photo-versions`), 0)
  for (const album of [foreignAlbumId, missingAlbumId]) {
    const s = await jsonCall(install.publicBaseUrl + `/manage/api/albums/${encodeURIComponent(album)}/photos/search`, {
      method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
      headers: { 'content-type': 'application/json' }, body: JSON.stringify({ limit: 10 }),
    })
    assert.equal(s.res.status, 404, s.text)
    assert.equal(s.text.includes('"items"'), false, 'foreign/missing R09 must not return photo data')
    const media = await fetch(install.publicBaseUrl + `/manage/api/albums/${encodeURIComponent(album)}/photos/${encodeURIComponent(versionId)}/media`, { headers: { cookie } })
    const mediaText = await media.text()
    assert.equal(media.status, 404, mediaText)
    assert.ok((media.headers.get('content-type') || '').startsWith('application/json'), media.headers.get('content-type'))
    assert.equal(mediaText.includes('\u0089PNG'), false, 'foreign/missing R17 must not return media bytes')
  }
  assert.equal(proxyCount('POST', `/v2/albums/${foreignAlbumId}/photos/search`), foreignBefore.r09, 'foreign R09 must not reach Core')
  assert.equal(proxyCount('POST', `/v2/albums/${missingAlbumId}/photos/search`), 0)
  assert.equal(proxyCount('GET', `/v2/albums/${foreignAlbumId}/photos/${versionId}/media`), foreignBefore.r17, 'foreign R17 must not reach Core')
  assert.equal(proxyCount('GET', `/v2/albums/${missingAlbumId}/photos/${versionId}/media`), 0)
  assert.deepEqual(tableCounts(dbPath), beforeForeign, 'foreign/missing rejects must not write tables')
  assert.equal(countFiles(storageDir), filesBeforeForeign, 'foreign/missing rejects must not store files')
  meRes = await jsonCall(install.publicBaseUrl + '/manage/api/me', { cookie })
  assert.equal(meRes.json.pending, null, 'rejected foreign/missing targets must not create pending records')
  // R17 passes the fixed-space album check but still relays Core's album/version relation rejection.
  const relationRes = await fetch(install.publicBaseUrl + `/manage/api/albums/${encodeURIComponent(resumeAlbumId)}/photos/${encodeURIComponent(versionId)}/media`, { headers: { cookie } })
  const relationText = await relationRes.text()
  assert.equal(relationRes.status, 404, relationText)
  assert.ok(relationText.includes('not_found'), relationText)
  assert.equal(proxyCount('GET', `/v2/albums/${resumeAlbumId}/photos/${versionId}/media`), 1, 'same-space R17 must reach Core relation check')
  receipt.checks.multi_space_credential_rejects_foreign_and_missing_targets = true
  receipt.checks.r17_keeps_core_album_version_relation_check = true

  // ---- Host credential / ordinary chat cannot write; Agent with valid manage session can ----
  const beforeDenied = tableCounts(dbPath)
  let denied = await jsonCall(install.publicBaseUrl + '/manage/api/characters', {
    method: 'POST', publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': 's2-host-only-' + randomBytes(4).toString('hex'), authorization: 'Bearer ' + tokens.host },
    body: JSON.stringify({ display_name: '宿主直写尝试' }),
  })
  assert.equal(denied.res.status, 401, denied.text)
  denied = await jsonCall(install.publicBaseUrl + '/manage/api/characters', {
    method: 'POST', publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': 's2-chat-only-' + randomBytes(4).toString('hex') },
    body: JSON.stringify({ display_name: '普通聊天直写尝试' }),
  })
  assert.equal(denied.res.status, 401, denied.text)
  denied = await jsonCall(install.publicBaseUrl + '/manage/api/characters', {
    method: 'POST', cookie, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': 's2-no-csrf-' + randomBytes(4).toString('hex') },
    body: JSON.stringify({ display_name: '缺少防伪头尝试' }),
  })
  assert.equal(denied.res.status, 403, denied.text)
  const directHost = await fetch(core.baseUrl + '/v2/characters', {
    method: 'POST',
    headers: { authorization: 'Bearer ' + tokens.host, 'content-type': 'application/json', 'idempotency-key': 's2-host-direct-' + randomBytes(4).toString('hex') },
    body: JSON.stringify({ display_name: '宿主直连Core尝试' }),
  })
  await directHost.text()
  assert.equal(directHost.status, 403)
  assert.deepEqual(tableCounts(dbPath), beforeDenied, 'denied write paths must not change tables')
  // Agent-like caller: direct HTTP with the valid management session performs a
  // real operation (no browser required).
  const agentCharName = 'Agent代办角色-' + randomBytes(3).toString('hex')
  out = await jsonCall(install.publicBaseUrl + '/manage/api/characters', {
    method: 'POST', cookie, csrf, publicBaseUrl: install.publicBaseUrl,
    headers: { 'content-type': 'application/json', 'idempotency-key': 's2-agent-delegated-' + randomBytes(5).toString('hex') },
    body: JSON.stringify({ display_name: agentCharName }),
  })
  assert.equal(out.res.status, 201, out.text)
  receipt.agentDelegatedCharacterId = out.json.data.character_id
  receipt.checks.agent_valid_manage_session_can_write_host_and_chat_cannot = true

  // ---- Side-effect table check ----
  const finalCounts = tableCounts(dbPath)
  assert.equal(finalCounts.bindings, baseCounts.bindings, 'import/preview must not create bindings')
  assert.equal(finalCounts.grants, baseCounts.grants, 'import/preview must not create grants')
  assert.equal(finalCounts.deliveries, baseCounts.deliveries, 'import/preview must not create deliveries')
  assert.equal(finalCounts.generations, baseCounts.generations, 'import/preview must not create generation/replenish tasks')
  // The primary character's album has exactly one current asset/version.
  const dbCheck = new DatabaseSync(dbPath, { readOnly: true })
  const primaryAssets = Number(dbCheck.prepare('SELECT COUNT(*) AS n FROM assets WHERE album_id = ?').get(albumId).n)
  const primaryCurrent = Number(dbCheck.prepare("SELECT COUNT(*) AS n FROM assets WHERE album_id = ? AND availability = 'current'").get(albumId).n)
  const primaryVersion = dbCheck.prepare('SELECT photo_id, version_id, sha256, source_ref, visual_summary FROM assets WHERE album_id = ?').get(albumId)
  dbCheck.close()
  assert.equal(primaryAssets, 1)
  assert.equal(primaryCurrent, 1)
  assert.equal(primaryVersion.photo_id, photoId)
  assert.equal(primaryVersion.version_id, versionId)
  assert.equal(primaryVersion.sha256, imageSha)
  assert.equal(primaryVersion.source_ref, sourceRef)
  assert.equal(primaryVersion.visual_summary, summary)
  receipt.sideEffects = {
    bindings: finalCounts.bindings,
    grants: finalCounts.grants,
    deliveries: finalCounts.deliveries,
    generations: finalCounts.generations,
    primaryAlbumAssets: primaryAssets,
    primaryAlbumCurrent: primaryCurrent,
    storageOriginalFilesForPrimaryDelta: countFiles(storageDir) - baseFiles,
  }
  receipt.checks.no_delivery_replenish_grant_side_effects = true

  // The forwarding proxy saw only fixed Core routes, manager bearer, and no browser credentials.
  for (const r of proxy.requests) {
    assert.equal(r.headers.authorization, 'Bearer ' + tokens.mgr, `${r.method} ${r.path} auth`)
    assert.equal(r.headers.cookie, undefined, `${r.method} ${r.path} cookie`)
    assert.equal(r.headers.origin, undefined, `${r.method} ${r.path} origin`)
    assert.equal(r.headers['x-tokilife-csrf'], undefined, `${r.method} ${r.path} csrf`)
    const allowed = r.path === '/v2/me' || r.path === '/v2/characters' ||
      /^\/v2\/characters\/[^/]+\/album$/.test(r.path) ||
      /^\/v2\/albums\/[^/]+\/photo-versions$/.test(r.path) ||
      /^\/v2\/albums\/[^/]+\/photos\/search$/.test(r.path) ||
      /^\/v2\/albums\/[^/]+\/photos\/[^/]+\/media$/.test(r.path)
    assert.ok(allowed, `unexpected Core route via manage: ${r.method} ${r.path}`)
  }
  receipt.checks.core_calls_manager_only_fixed_routes = true
  // Raw credentials never appear in the manage page or captured output.
  assert.equal(pageText.includes(tokens.mgr), false)
  assert.equal(pageText.includes(tokens.host), false)
  assert.equal(pageText.includes(cookie), false)

  if (process.env.FIX01C_STAGE2_RECEIPT) {
    fs.mkdirSync(path.dirname(process.env.FIX01C_STAGE2_RECEIPT), { recursive: true })
    fs.writeFileSync(process.env.FIX01C_STAGE2_RECEIPT, JSON.stringify(receipt, null, 2))
  }
})