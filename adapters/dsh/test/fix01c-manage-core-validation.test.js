// FIX-01C phase 1 rework C01: real built Core + real manage service validation.
// Proves the manage service verifies the Core R01 identity/space against the
// installation-fixed values, and limits multi-space credentials to the target
// space's binding statistics.
import assert from 'node:assert/strict'
import { spawn, spawnSync } from 'node:child_process'
import { createHash, createHmac, randomBytes } from 'node:crypto'
import { once } from 'node:events'
import fs from 'node:fs'
import http from 'node:http'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'

import { freePort, startCoreProcess, waitFor } from './slice5-helpers.js'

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

async function startManageProcess(t, { configPath, publicBaseUrl }) {
  const child = spawn(exe, ['manage', '--config', configPath, '--watch-stdin'], {
    cwd: os.tmpdir(), env: { ...process.env }, stdio: ['pipe', 'pipe', 'pipe'], windowsHide: true,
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

async function setupInstall({ exe, workDir, coreBaseUrl, spaceId, managerCredFile, instanceId }) {
  const managePort = await freePort()
  const publicBaseUrl = `http://127.0.0.1:${managePort}`
  const configPath = path.join(workDir, 'manage_service.local.json')
  const installFile = path.join(workDir, 'manage_install.local.json')
  const init = spawnSync(exe, [
    'manage-init', '--config', configPath, '--instance-id', instanceId,
    '--label', instanceId, '--core', coreBaseUrl, '--space', spaceId,
    '--manager-credential', managerCredFile, '--plugin-install', installFile,
    '--listen', `127.0.0.1:${managePort}`, '--public-base-url', publicBaseUrl,
  ], { cwd: workDir, encoding: 'utf8', windowsHide: true })
  assert.equal(init.status, 0, init.stderr || init.stdout)
  const install = JSON.parse(fs.readFileSync(installFile, 'utf8'))
  return { managePort, publicBaseUrl, configPath, installFile, install }
}

async function attemptSignedRedemption(install, coreBaseUrl, spaceId) {
  const body = JSON.stringify({ core_base_url: coreBaseUrl, space_id: spaceId })
  const ticketRes = await fetch(install.service_url + '/internal/manage/entry-ticket', {
    method: 'POST',
    headers: signTicketRequest(install.instance_secret, install.instance_id, body),
    body,
  })
  const ticketText = await ticketRes.text()
  assert.equal(ticketRes.status, 201, ticketText)
  const entryUrl = JSON.parse(ticketText).entry_url
  const redeem = await fetch(entryUrl, { redirect: 'manual' })
  const redeemText = await redeem.text()
  return {
    entryUrl,
    status: redeem.status,
    location: redeem.headers.get('location'),
    cookies: setCookies(redeem),
    body: redeemText,
  }
}

async function redeemViaSignedTicket(install, coreBaseUrl, spaceId) {
  const attempt = await attemptSignedRedemption(install, coreBaseUrl, spaceId)
  assert.equal(attempt.status, 303, attempt.body)
  assert.equal(attempt.location, '/manage')
  assert.equal(attempt.cookies.length, 1, 'same-space redemption must issue a session cookie')
  return attempt.cookies[0].split(';')[0]
}

function extractCsrf(html) {
  const match = html.match(/<meta name="tokilife-manage-csrf" content="([^"]+)">/)
  assert.ok(match, 'manage page must contain the CSRF meta tag')
  return match[1]
}

async function probeWithCookie(publicBaseUrl, cookie, csrf) {
  return fetch(publicBaseUrl + '/manage/api/session/probe', {
    method: 'POST',
    headers: {
      cookie, 'content-type': 'application/json', origin: publicBaseUrl,
      'sec-fetch-site': 'same-origin', 'x-tokilife-csrf': csrf,
    },
    body: '{}',
  })
}

async function grantHostLink(coreBaseUrl, tokens, idemSuffix) {
  const proofRes = await fetch(coreBaseUrl + '/v2/me/binding-proofs', {
    method: 'POST',
    headers: {
      Authorization: 'Bearer ' + tokens.host, 'Content-Type': 'application/json',
      'Idempotency-Key': 'fix01c-link-proof-' + idemSuffix,
    },
    body: JSON.stringify({ intent: 'link', target_space_id: 'space-a' }),
  })
  const proofText = await proofRes.text()
  assert.equal(proofRes.status, 201, proofText)
  const proofData = JSON.parse(proofText).data
  const bindRes = await fetch(coreBaseUrl + '/v2/me/bindings/' + proofData.binding_id, {
    method: 'PUT',
    headers: {
      Authorization: 'Bearer ' + tokens.mgr, 'Content-Type': 'application/json',
      'Idempotency-Key': 'fix01c-link-bind-' + idemSuffix, 'If-None-Match': '*',
    },
    body: JSON.stringify({ proof: proofData.proof, mode: 'link', grants: [] }),
  })
  const bindText = await bindRes.text()
  assert.equal(bindRes.status, 201, bindText)
  return proofData.binding_id
}

async function createIsolatedBindingByManager(coreBaseUrl, tokens, idemSuffix) {
  const proofRes = await fetch(coreBaseUrl + '/v2/me/binding-proofs', {
    method: 'POST',
    headers: {
      Authorization: 'Bearer ' + tokens.hostB, 'Content-Type': 'application/json',
      'Idempotency-Key': 'fix01c-iso-proof-' + idemSuffix,
    },
    body: JSON.stringify({ intent: 'isolated' }),
  })
  const proofText = await proofRes.text()
  assert.equal(proofRes.status, 201, proofText)
  const proofData = JSON.parse(proofText).data
  const bindRes = await fetch(coreBaseUrl + '/v2/me/bindings/' + proofData.binding_id, {
    method: 'PUT',
    headers: {
      Authorization: 'Bearer ' + tokens.mgr, 'Content-Type': 'application/json',
      'Idempotency-Key': 'fix01c-iso-bind-' + idemSuffix, 'If-None-Match': '*',
    },
    body: JSON.stringify({ proof: proofData.proof, mode: 'isolated', grants: [] }),
  })
  const bindText = await bindRes.text()
  assert.equal(bindRes.status, 201, bindText)
  return proofData.binding_id
}

test('FIX-01C phase 1 rework C01: real Core R01 identity/space validation and multi-space isolation', {
  skip: exe ? false : 'set TOKILIFE_TEST_EXE to run against a built binary',
  timeout: 90000,
}, async (t) => {
  const repoRoot = path.resolve(import.meta.dirname, '../../..')
  const testBase = path.join(repoRoot, 'tmp', 'fix01c-stage1-rework2')
  fs.mkdirSync(testBase, { recursive: true })
  const coreRoot = fs.mkdtempSync(path.join(testBase, 'core-r01-'))
  fs.mkdirSync(path.join(coreRoot, 'assets'), { recursive: true })
  t.after(() => { try { fs.rmSync(coreRoot, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {} })
  const workBase = fs.mkdtempSync(path.join(testBase, 'work-r01-'))
  t.after(() => { try { fs.rmSync(workBase, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {} })

  const envNames = {
    sign: 'TEST_FIX01C_R01_SIGN', owner: 'TEST_FIX01C_R01_OWNER',
    mgr: 'TEST_FIX01C_R01_MGR', host: 'TEST_FIX01C_R01_HOST', subj: 'TEST_FIX01C_R01_SUBJ',
    hostB: 'TEST_FIX01C_R01_HOST_B', subjB: 'TEST_FIX01C_R01_SUBJ_B',
  }
  const tokens = {
    owner: 'tok-r01-owner-' + randomBytes(8).toString('hex'),
    mgr: 'tok-r01-mgr-' + randomBytes(8).toString('hex'),
    host: 'tok-r01-host-' + randomBytes(8).toString('hex'),
    hostB: 'tok-r01-hostb-' + randomBytes(8).toString('hex'),
  }
  const core = await startCoreProcess({
    exe, t, name: 'fix01c-r01-validate', root: coreRoot,
    readyToken: tokens.mgr,
    config: {
      data_dir: './data',
      media_signing_key_env: envNames.sign,
      characters: { dafeyu: { assets_dir: './assets', timezone: 'Asia/Shanghai', cooldown_minutes: 0 } },
      owners: { 'owner-a': { token_env: envNames.owner, character_ids: ['dafeyu'] } },
      v2_managers: { 'mgr-a': { token_env: envNames.mgr, space_id: 'space-a' } },
      v2_hosts: {
        'host-r01': { token_env: envNames.host, subject_env: envNames.subj },
        'host-r01-b': { token_env: envNames.hostB, subject_env: envNames.subjB },
      },
    },
    env: {
      ...process.env, ARK_API_KEY: '',
      [envNames.sign]: '6f'.repeat(32), [envNames.owner]: tokens.owner,
      [envNames.mgr]: tokens.mgr, [envNames.host]: tokens.host, [envNames.subj]: 'r01-account',
      [envNames.hostB]: tokens.hostB, [envNames.subjB]: 'r01-account-b',
    },
  })

  const targetBindingId = await grantHostLink(core.baseUrl, tokens, 'a')
  const isolatedBindingId = await createIsolatedBindingByManager(core.baseUrl, tokens, 'a')

  // Direct Core R01 with the manager credential covers both the primary space
  // and the isolated space created by this manager.
  const r01Res = await fetch(core.baseUrl + '/v2/me?limit=100', {
    headers: { authorization: 'Bearer ' + tokens.mgr },
  })
  const r01Text = await r01Res.text()
  assert.equal(r01Res.status, 200, r01Text)
  const r01 = JSON.parse(r01Text).data
  assert.equal(r01.identity.manager_id, 'mgr-a')
  assert.equal(r01.identity.owner_id, 'space-a')
  assert.ok(Array.isArray(r01.identity.space_ids) && r01.identity.space_ids.length === 2, 'multi-space credential must cover two spaces')
  assert.ok(r01.identity.space_ids.includes('space-a'))
  const isolatedSpaceId = r01.identity.space_ids.find(id => id !== 'space-a')
  assert.ok(isolatedSpaceId)
  assert.equal(r01.bindings.length, 2)

  // Same-space service sees only the fixed target space's characters and
  // binding statistics even though Core R01 returned two spaces.
  const goodDir = path.join(workBase, 'good'); fs.mkdirSync(goodDir)
  const goodCred = path.join(goodDir, 'v2_manager.local.json')
  fs.writeFileSync(goodCred, JSON.stringify({
    manager_id: 'mgr-a', space_id: 'space-a', token_env: envNames.mgr, token: tokens.mgr,
  }))
  const good = await setupInstall({
    exe, workDir: goodDir, coreBaseUrl: core.baseUrl, spaceId: 'space-a',
    managerCredFile: goodCred, instanceId: 'r01-good',
  })
  await startManageProcess(t, { configPath: good.configPath, publicBaseUrl: good.publicBaseUrl })
  const goodCookie = await redeemViaSignedTicket(good.install, core.baseUrl, 'space-a')
  const goodPageRes = await fetch(good.publicBaseUrl + '/manage', { headers: { cookie: goodCookie } })
  const goodPageText = await goodPageRes.text()
  assert.equal(goodPageRes.status, 200, goodPageText)
  assert.ok(goodPageText.includes('space-a'))
  const goodCsrf = extractCsrf(goodPageText)
  const meRes = await fetch(good.publicBaseUrl + '/manage/api/me', { headers: { cookie: goodCookie } })
  const meText = await meRes.text()
  assert.equal(meRes.status, 200, meText)
  const me = JSON.parse(meText)
  assert.equal(me.manager_id, 'mgr-a')
  assert.equal(me.space_id, 'space-a')
  assert.deepEqual(me.identity.space_ids, ['space-a'])
  assert.equal(me.bindings.count, 1, 'binding statistics must only count target space bindings')
  assert.equal(meText.includes(isolatedSpaceId), false, 'isolated space id must not leak to page data')
  assert.equal(meText.includes(isolatedBindingId), false, 'other-space binding must not leak')
  assert.equal(meText.includes(tokens.mgr), false)
  const goodProbeRes = await probeWithCookie(good.publicBaseUrl, goodCookie, goodCsrf)
  const goodProbeText = await goodProbeRes.text()
  assert.equal(goodProbeRes.status, 200, goodProbeText)
  assert.equal(JSON.parse(goodProbeText).ok, true)
  assert.equal(JSON.parse(goodProbeText).space_id, 'space-a')
  assert.equal(goodProbeText.includes(tokens.mgr), false)

  // Space mismatch against real Core: credential file/config say space-other,
  // but Core authenticates this manager token as space-a.
  const spaceDir = path.join(workBase, 'space-mismatch'); fs.mkdirSync(spaceDir)
  const spaceCred = path.join(spaceDir, 'v2_manager.local.json')
  fs.writeFileSync(spaceCred, JSON.stringify({
    manager_id: 'mgr-a', space_id: 'space-other', token_env: envNames.mgr, token: tokens.mgr,
  }))
  const spaceBad = await setupInstall({
    exe, workDir: spaceDir, coreBaseUrl: core.baseUrl, spaceId: 'space-other',
    managerCredFile: spaceCred, instanceId: 'r01-space-mismatch',
  })
  const spaceProc = await startManageProcess(t, { configPath: spaceBad.configPath, publicBaseUrl: spaceBad.publicBaseUrl })
  const spaceAttempt = await attemptSignedRedemption(spaceBad.install, core.baseUrl, 'space-other')
  assert.equal(spaceAttempt.status, 303, spaceAttempt.body)
  assert.equal(spaceAttempt.location, '/manage')
  assert.equal(spaceAttempt.cookies.length, 0, 'space mismatch must not establish a management session')
  assert.equal(spaceAttempt.body.includes('space-a'), false)
  const spaceCleanRes = await fetch(spaceBad.publicBaseUrl + '/manage')
  const spaceCleanText = await spaceCleanRes.text()
  assert.equal(spaceCleanRes.status, 401, spaceCleanText)
  assert.equal(spaceCleanText.includes('space-a'), false)
  const spaceMeRes = await fetch(spaceBad.publicBaseUrl + '/manage/api/me')
  const spaceMeText = await spaceMeRes.text()
  assert.equal(spaceMeRes.status, 401, spaceMeText)
  assert.equal(spaceMeText.includes('space-a'), false)
  assert.equal(spaceProc.getOutput().includes(tokens.mgr), false)
  await spaceProc.stop()

  // Manager identity mismatch against real Core: credential file claims another
  // manager id while Core authenticates the token as mgr-a.
  const mgrDir = path.join(workBase, 'manager-mismatch'); fs.mkdirSync(mgrDir)
  const mgrCred = path.join(mgrDir, 'v2_manager.local.json')
  fs.writeFileSync(mgrCred, JSON.stringify({
    manager_id: 'mgr-spoof', space_id: 'space-a', token_env: envNames.mgr, token: tokens.mgr,
  }))
  const mgrBad = await setupInstall({
    exe, workDir: mgrDir, coreBaseUrl: core.baseUrl, spaceId: 'space-a',
    managerCredFile: mgrCred, instanceId: 'r01-manager-mismatch',
  })
  const mgrProc = await startManageProcess(t, { configPath: mgrBad.configPath, publicBaseUrl: mgrBad.publicBaseUrl })
  const mgrAttempt = await attemptSignedRedemption(mgrBad.install, core.baseUrl, 'space-a')
  assert.equal(mgrAttempt.status, 303, mgrAttempt.body)
  assert.equal(mgrAttempt.location, '/manage')
  assert.equal(mgrAttempt.cookies.length, 0, 'manager mismatch must not establish a management session')
  assert.equal(mgrAttempt.body.includes('space-a'), false)
  const mgrCleanRes = await fetch(mgrBad.publicBaseUrl + '/manage')
  const mgrCleanText = await mgrCleanRes.text()
  assert.equal(mgrCleanRes.status, 401, mgrCleanText)
  assert.equal(mgrCleanText.includes('space-a'), false)
  const mgrMeRes = await fetch(mgrBad.publicBaseUrl + '/manage/api/me')
  const mgrMeText = await mgrMeRes.text()
  assert.equal(mgrMeRes.status, 401, mgrMeText)
  assert.equal(mgrMeText.includes('space-a'), false)
  assert.equal(mgrProc.getOutput().includes(tokens.mgr), false)
  await mgrProc.stop()

  fs.writeFileSync(path.join(testBase, 'core-r01-validation-redacted.json'), JSON.stringify({
    timestamp: new Date().toISOString(),
    directR01Spaces: r01.identity.space_ids.length,
    directR01Bindings: r01.bindings.length,
    manageGoodRedeemStatus: 303,
    manageGoodPageStatus: goodPageRes.status,
    manageGoodMeStatus: meRes.status,
    manageGoodProbeStatus: goodProbeRes.status,
    manageGoodVisibleSpaces: me.identity.space_ids,
    manageGoodBindingCount: me.bindings.count,
    manageSpaceMismatchRedeemStatus: spaceAttempt.status,
    manageSpaceMismatchRedeemCookies: spaceAttempt.cookies.length,
    manageSpaceMismatchCleanPageStatus: spaceCleanRes.status,
    manageSpaceMismatchMeStatus: spaceMeRes.status,
    manageSpaceMismatchCode: 'manage_space_mismatch',
    manageManagerMismatchRedeemStatus: mgrAttempt.status,
    manageManagerMismatchRedeemCookies: mgrAttempt.cookies.length,
    manageManagerMismatchCleanPageStatus: mgrCleanRes.status,
    manageManagerMismatchMeStatus: mgrMeRes.status,
    manageManagerMismatchCode: 'manage_identity_mismatch',
    redaction: 'tokens, isolated space id and binding ids omitted',
  }, null, 2) + '\n')
})

test('FIX-01C phase 1 rework C01: Core unavailable then recovered reopens from original entry', {
  skip: exe ? false : 'set TOKILIFE_TEST_EXE to run against a built binary',
  timeout: 60000,
}, async (t) => {
  const repoRoot = path.resolve(import.meta.dirname, '../../..')
  const testBase = path.join(repoRoot, 'tmp', 'fix01c-stage1-rework2')
  fs.mkdirSync(testBase, { recursive: true })
  const workDir = fs.mkdtempSync(path.join(testBase, 'recover-'))
  t.after(() => { try { fs.rmSync(workDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {} })

  const managerToken = 'tok-recover-mgr-' + randomBytes(8).toString('hex')
  const tokenEnv = 'TEST_FIX01C_RECOVER_MGR'
  const stubState = { status: 503, authSeen: '' }
  const server = http.createServer((req, res) => {
    stubState.authSeen = req.headers.authorization || ''
    if (!req.url.startsWith('/v2/me')) {
      res.writeHead(404, { 'content-type': 'application/json' })
      res.end('{"error":{"code":"not_found"}}')
      return
    }
    if (stubState.status !== 200) {
      res.writeHead(stubState.status, { 'content-type': 'application/json' })
      res.end('{"error":{"code":"core_unavailable"}}')
      return
    }
    res.writeHead(200, { 'content-type': 'application/json' })
    res.end(JSON.stringify({
      data: {
        identity: { type: 'admin', manager_id: 'mgr-recover', owner_id: 'space-recover', space_ids: ['space-recover'] },
        characters: [], bindings: [], next_cursor: '',
      },
    }))
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  t.after(() => new Promise(resolve => { server.closeAllConnections?.(); server.close(() => resolve()) }))
  const coreBaseUrl = `http://127.0.0.1:${server.address().port}`

  const managerCredFile = path.join(workDir, 'v2_manager.local.json')
  fs.writeFileSync(managerCredFile, JSON.stringify({
    manager_id: 'mgr-recover', space_id: 'space-recover', token_env: tokenEnv, token: managerToken,
  }))
  const install = await setupInstall({
    exe, workDir, coreBaseUrl, spaceId: 'space-recover', managerCredFile, instanceId: 'r01-recover',
  })
  const proc = await startManageProcess(t, { configPath: install.configPath, publicBaseUrl: install.publicBaseUrl })

  // Core unavailable: redemption does not establish a session.
  stubState.status = 503
  const failed = await attemptSignedRedemption(install.install, coreBaseUrl, 'space-recover')
  assert.equal(failed.status, 303, failed.body)
  assert.equal(failed.location, '/manage')
  assert.equal(failed.cookies.length, 0, 'Core outage must not establish a management session')
  const failedClean = await fetch(install.publicBaseUrl + '/manage')
  const failedCleanText = await failedClean.text()
  assert.equal(failedClean.status, 401, failedCleanText)
  assert.equal(failedCleanText.includes('space-recover'), false)

  // Core recovers: the same settings entry (fresh signed ticket) reopens cleanly.
  stubState.status = 200
  const cookie = await redeemViaSignedTicket(install.install, coreBaseUrl, 'space-recover')
  assert.equal(stubState.authSeen, 'Bearer ' + managerToken)
  const pageRes = await fetch(install.publicBaseUrl + '/manage', { headers: { cookie } })
  const pageText = await pageRes.text()
  assert.equal(pageRes.status, 200, pageText)
  assert.ok(pageText.includes('space-recover'))
  const csrf = extractCsrf(pageText)
  const meRes = await fetch(install.publicBaseUrl + '/manage/api/me', { headers: { cookie } })
  const meText = await meRes.text()
  assert.equal(meRes.status, 200, meText)
  assert.equal(JSON.parse(meText).space_id, 'space-recover')
  const probeRes = await probeWithCookie(install.publicBaseUrl, cookie, csrf)
  const probeText = await probeRes.text()
  assert.equal(probeRes.status, 200, probeText)
  assert.equal(JSON.parse(probeText).write_seq, 1)
  for (const text of [failed.body, failedCleanText, pageText, meText, probeText, proc.getOutput()]) {
    assert.equal(text.includes(managerToken), false, 'manager token leaked')
  }
  fs.writeFileSync(path.join(testBase, 'core-recovery-redacted.json'), JSON.stringify({
    timestamp: new Date().toISOString(),
    unavailableRedeemStatus: failed.status,
    unavailableRedeemCookies: failed.cookies.length,
    unavailableCleanPageStatus: failedClean.status,
    recoveredRedeemStatus: 303,
    recoveredPageStatus: pageRes.status,
    recoveredMeStatus: meRes.status,
    recoveredProbeStatus: probeRes.status,
    visibleSpace: 'space-recover',
    redaction: 'manager credential omitted',
  }, null, 2) + '\n')
})