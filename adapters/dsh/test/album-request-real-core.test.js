import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { createHash } from 'node:crypto'
import fs from 'node:fs'
import http from 'node:http'
import net from 'node:net'
import path from 'node:path'
import test from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import zlib from 'node:zlib'

import { mountFeiyuPlugin } from '../index.js'
import { deriveRequestKey } from '../src/album-request.js'
import {
  attachHarnessToMock,
  attachSessionHarness,
  createHostMock,
} from './session-harness.js'

function pngChunk(type, data) {
  const len = Buffer.alloc(4)
  len.writeUInt32BE(data.length, 0)
  const typeBuf = Buffer.from(type, 'ascii')
  const crc = Buffer.alloc(4)
  crc.writeUInt32BE(zlib.crc32(Buffer.concat([typeBuf, data])) >>> 0, 0)
  return Buffer.concat([len, typeBuf, data, crc])
}

function makePNG(r, g, b, w = 16, h = 16) {
  const raw = Buffer.alloc((w * 3 + 1) * h)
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

// Real Core + DSH tool: accepted/joined decision contract, original-key replay,
// second-key merge and R15 recovery across host and Core restarts. The provider
// is a loopback stub with a dummy key; no paid call or real message is made.
test('album_request_image real Core returns accepted/joined and recovers via R15 after restart', {
  skip: !process.env.TOKILIFE_TEST_EXE,
  timeout: 90000,
}, async (t) => {
  const exe = process.env.TOKILIFE_TEST_EXE
  const repoRoot = path.resolve(import.meta.dirname, '../../..')
  const tmpRoot = path.join(repoRoot, 'tmp')
  fs.mkdirSync(tmpRoot, { recursive: true })
  const root = fs.mkdtempSync(path.join(tmpRoot, 'album-request-real-'))
  fs.mkdirSync(path.join(root, 'assets'), { recursive: true })

  const provider = http.createServer((req, res) => {
    if (req.headers.authorization !== 'Bearer dummy-stub-key') {
      res.writeHead(401, { 'Content-Type': 'application/json' })
      res.end('{}')
      return
    }
    res.setHeader('Content-Type', 'application/json')
    if (req.method === 'POST') {
      req.resume()
      provider.count++
      res.end(JSON.stringify({ job_id: `stub-job-${provider.count}`, status: 'running' }))
      return
    }
    const jobId = decodeURIComponent(String(req.url || '').replace(/^\//u, ''))
    res.end(JSON.stringify({ job_id: jobId, status: 'running' }))
  })
  provider.count = 0
  await new Promise(resolve => provider.listen(0, '127.0.0.1', resolve))
  const providerPort = provider.address().port
  t.after(() => new Promise(resolve => provider.close(() => resolve())))

  const port = await freePort()
  const baseUrl = `http://127.0.0.1:${port}`
  const envNames = {
    sign: 'TEST_AREAL_SIGN_KEY',
    owner: 'TEST_AREAL_OWNER',
    mgr: 'TEST_AREAL_MGR',
    host: 'TEST_AREAL_HOST',
    subj: 'TEST_AREAL_SUBJ',
    gen: 'TEST_AREAL_GEN_KEY',
  }
  const tokens = { owner: 'tok-areal-owner-unused', mgr: 'tok-areal-mgr', host: 'tok-areal-host' }
  const cfgPath = path.join(root, 'core_service.json')
  fs.writeFileSync(cfgPath, JSON.stringify({
    data_dir: './data',
    media_signing_key_env: envNames.sign,
    characters: { dafeyu: { assets_dir: './assets', timezone: 'Asia/Shanghai', cooldown_minutes: 0 } },
    owners: { 'owner-a': { token_env: envNames.owner, character_ids: ['dafeyu'] } },
    v2_managers: { 'mgr-a': { token_env: envNames.mgr, space_id: 'space-a' } },
    v2_hosts: { 'host-a': { token_env: envNames.host, subject_env: envNames.subj } },
    v2_generation: {
      stub1: {
        base_url: `http://127.0.0.1:${providerPort}`,
        model: 'stub-image-v1',
        api_key_env: envNames.gen,
        unit_price_units: 1200,
        timeout_seconds: 5,
      },
    },
  }))
  const childEnv = {
    ...process.env,
    ARK_API_KEY: '',
    [envNames.sign]: '2b'.repeat(32),
    [envNames.owner]: tokens.owner,
    [envNames.mgr]: tokens.mgr,
    [envNames.host]: tokens.host,
    [envNames.subj]: 'request-account-a',
    [envNames.gen]: 'dummy-stub-key',
  }

  let activeChild = null
  let stderr = ''
  const launchCore = async () => {
    const child = spawn(exe, ['core', '--config', cfgPath, '--host', '127.0.0.1', '--port', String(port), '--watch-stdin'], {
      cwd: tmpRoot,
      env: childEnv,
      stdio: ['pipe', 'ignore', 'pipe'],
      windowsHide: true,
    })
    child.stderr?.on('data', chunk => { stderr = (stderr + chunk.toString()).slice(-4000) })
    activeChild = child
    let ready = false
    for (let i = 0; i < 150; i++) {
      if (child.exitCode != null) break
      try {
        const res = await fetch(`${baseUrl}/v2/me`, { headers: { Authorization: `Bearer ${tokens.mgr}` } })
        await res.arrayBuffer()
        if (res.status === 200) { ready = true; break }
      } catch {}
      await delay(100)
    }
    assert.equal(ready, true, `Core did not become ready: ${stderr}`)
    return child
  }
  const stopCore = async (child) => {
    if (!child || child.exitCode != null) return
    const exited = new Promise(resolve => child.once('exit', resolve))
    try { child.stdin?.end() } catch {}
    await Promise.race([exited, delay(2000)])
    if (child.exitCode == null) {
      try { child.kill('SIGKILL') } catch {}
      await Promise.race([exited, delay(2000)])
    }
  }

  let mounted = null
  const mounts = []
  t.after(async () => {
    for (const m of mounts) { try { m?.cleanup?.() } catch {} }
    await stopCore(activeChild)
    await delay(100)
    try { fs.rmSync(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {}
  })
  await launchCore()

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
  const created = await mgrJson('POST', '/v2/characters', 'areal-char', { display_name: '小蓝' })
  assert.equal(created.status, 201)
  const cid = created.json.data.character_id
  const albumRes = await mgrJson('PUT', `/v2/characters/${cid}/album`, 'areal-album', {
    mode: 'standalone', timezone: 'Asia/Shanghai',
    sharing: { enabled: true, daily_limit: 5, daily_window_minutes: 60, try_on_limit: 5, try_on_window_minutes: 60 },
    generation: {
      agent_enabled: true, preset: 'custom', max_daily_count: 1, min_interval_minutes: 5, max_daily_units: 100000,
      provider_profile_id: 'stub1',
      consent: { accepted: true, notice_version: 'notice-v1', reference_scope: 'character,outfit,scene_camera,style_anchor' },
    },
  }, { 'If-None-Match': '*' })
  assert.equal(albumRes.status, 201, JSON.stringify(albumRes.json))
  const albumId = albumRes.json.data.album_id

  const uploadRef = async (bytes, fields, key) => {
    const sha = createHash('sha256').update(bytes).digest('hex')
    const form = new FormData()
    form.append('source_ref', fields.source_ref)
    form.append('purpose', 'reference')
    form.append('sha256', sha)
    form.append('visual_summary', fields.visual_summary)
    form.append('reference_kind', fields.reference_kind)
    if (fields.outfit_id) form.append('outfit_id', fields.outfit_id)
    if (fields.scene_id) form.append('scene_id', fields.scene_id)
    if (fields.camera_id) form.append('camera_id', fields.camera_id)
    form.append('file', new Blob([bytes], { type: 'image/png' }), 'ref.png')
    const res = await fetch(`${baseUrl}/v2/albums/${albumId}/photo-versions`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${tokens.mgr}`, 'Idempotency-Key': key },
      body: form,
    })
    const json = await res.json()
    assert.equal(res.status, 201, `reference upload failed ${res.status} ${JSON.stringify(json)}`)
  }
  await uploadRef(makePNG(30, 40, 50), { source_ref: 'req:dress01', visual_summary: '参考 dress01', reference_kind: 'outfit', outfit_id: 'dress01' }, 'areal-ref-d1')
  await uploadRef(makePNG(40, 50, 60), { source_ref: 'req:dress02', visual_summary: '参考 dress02', reference_kind: 'outfit', outfit_id: 'dress02' }, 'areal-ref-d2')
  await uploadRef(makePNG(50, 60, 70), { source_ref: 'req:kitchen-cam01', visual_summary: '参考 kitchen cam01', reference_kind: 'scene_camera', scene_id: 'kitchen', camera_id: 'cam01' }, 'areal-ref-k1')
  await uploadRef(makePNG(60, 70, 80), { source_ref: 'req:kitchen-cam02', visual_summary: '参考 kitchen cam02', reference_kind: 'scene_camera', scene_id: 'kitchen', camera_id: 'cam02' }, 'areal-ref-k2')

  const proofRes = await fetch(`${baseUrl}/v2/me/binding-proofs`, {
    method: 'POST',
    headers: { Authorization: `Bearer ${tokens.host}`, 'Content-Type': 'application/json', 'Idempotency-Key': 'areal-proof' },
    body: JSON.stringify({ intent: 'link', target_space_id: 'space-a' }),
  })
  assert.equal(proofRes.status, 201)
  const proofData = (await proofRes.json()).data
  const bindRes = await fetch(`${baseUrl}/v2/me/bindings/${proofData.binding_id}`, {
    method: 'PUT',
    headers: {
      Authorization: `Bearer ${tokens.mgr}`, 'Content-Type': 'application/json',
      'Idempotency-Key': 'areal-bind', 'If-None-Match': '*',
    },
    body: JSON.stringify({
      proof: proofData.proof, mode: 'link',
      grants: [{ album_id: albumId, scopes: '["read","request_image"]', is_default: true }],
    }),
  })
  assert.equal(bindRes.status, 201, await bindRes.text())

  const shareStatePath = path.join(root, 'dsh-share.json')
  const sessionBindingsPath = path.join(root, 'session-bindings.json')
  const mountPlugin = () => {
    const mock = createHostMock([])
    const plugin = mountFeiyuPlugin(mock.ctx, {
      role: 'host', coreBaseUrl: baseUrl, v2HostToken: tokens.host,
      shareStatePath, sessionBindingsPath,
      injectContext: false, autoStartCore: false,
    })
    const harness = attachSessionHarness({
      mock, mounted: plugin, baseUrl, hostToken: tokens.host, fetchImpl: fetch,
    })
    attachHarnessToMock(mock, harness)
    mounts.push(plugin)
    const defaultAgent = { id: 'agent-gen', session: { id: 'sess-gen' } }
    return {
      plugin,
      start(agent, turn) {
        for (const fn of mock.listeners.get('session/event')) fn(agent.session, { type: 'turn/start', data: { turn } })
      },
      call: async (args, exec) => {
        const execObj = exec || {
          agent: defaultAgent,
          signal: new AbortController().signal,
        }
        const tool = await harness.ensureTool(execObj.agent, 'album_request_image', args)
        assert.ok(tool, 'album_request_image tool must be mounted for the bound session')
        return JSON.parse(await tool.execute(args, execObj))
      },
    }
  }
  mounted = mountPlugin()
  const args = { character_id: cid, scene: '厨房', visual_intent: '在厨房煮一杯咖啡' }
  const repair = { agent: { id: 'agent-gen', session: { id: 'sess-repair' } } }
  const rejected = await mounted.call(args, repair)
  assert.equal(rejected.error.code, 'reference_missing')
  assert.equal((await mounted.call(args, repair)).error.already_failed_this_turn, true)
  assert.equal(provider.count, 0)
  await uploadRef(makePNG(20, 30, 40), { source_ref: 'studio:shot_01', visual_summary: '正脸锚图', reference_kind: 'face' }, 'areal-ref-face')
  const first = await mounted.call(args)
  assert.equal(first.ok, true, JSON.stringify(first))
  assert.equal(first.data.decision, 'accepted')
  assert.ok(['queued', 'dispatched', 'remote_running'].includes(first.data.state), JSON.stringify(first))
  assert.ok(first.data.task_ref)
  assert.equal(JSON.stringify(first).includes('task_id'), false)
  assert.equal(JSON.stringify(first).includes('stub-job'), false)

  // Server-side list (manager R15) has exactly one task; internal task id never left the host.
  const listTasks = async () => {
    const res = await fetch(`${baseUrl}/v2/albums/${albumId}/generations?limit=10`, {
      headers: { Authorization: `Bearer ${tokens.mgr}` },
    })
    const json = await res.json()
    assert.equal(res.status, 200, JSON.stringify(json))
    return json.data.items
  }
  const tasks1 = await listTasks()
  assert.equal(tasks1.length, 1)
  const taskId = tasks1[0].task_id

  // R14 remembers rejected keys even after configuration is fixed. The same
  // request next turn must be able to join the now-active gap.
  mounted.start(repair.agent, 2)
  const repaired = await mounted.call(args, repair)
  assert.equal(repaired.ok, true, JSON.stringify(repaired))
  assert.equal(repaired.data.decision, 'joined')

  // DSH retry resolves through R15 with the original accepted decision.
  const repeat = await mounted.call(args)
  assert.equal(repeat.ok, true)
  assert.equal(repeat.data.task_ref, first.data.task_ref)
  assert.equal(repeat.data.decision, 'accepted')

  // Original-key direct replay returns the same task and accepted decision.
  const payload = { purpose: 'daily', must: { scene_tag: 'kitchen' }, visual_intent: '在厨房煮一杯咖啡' }
  const sessionKey = 'agent-gen\u001fsess-gen'
  const originalKey = deriveRequestKey({ sessionKey, albumId, payload })
  const postGen = async (key) => {
    const res = await fetch(`${baseUrl}/v2/albums/${albumId}/generations`, {
      method: 'POST',
      headers: {
        Authorization: `Bearer ${tokens.host}`, 'Content-Type': 'application/json',
        'Idempotency-Key': key,
      },
      body: JSON.stringify(payload),
    })
    const json = await res.json()
    return { status: res.status, json, headers: res.headers }
  }
  const replay = await postGen(originalKey)
  assert.equal(replay.status, 202, JSON.stringify(replay.json))
  assert.equal(replay.json.data.decision, 'accepted')
  assert.equal(replay.json.data.task_id, taskId)
  assert.equal(replay.headers.get('Idempotency-Replayed'), 'true')

  // A second key on the same gap merges as joined and creates no second task.
  const secondKey = deriveRequestKey({ sessionKey: 'agent-gen\u001fsess-other', albumId, payload })
  assert.notEqual(secondKey, originalKey)
  const merged = await postGen(secondKey)
  assert.equal(merged.status, 202, JSON.stringify(merged.json))
  assert.equal(merged.json.data.decision, 'joined')
  assert.equal(merged.json.data.task_id, taskId)
  const secondSession = await mounted.call(args, {
    agent: { id: 'agent-gen', session: { id: 'sess-other' } },
    signal: new AbortController().signal,
  })
  assert.equal(secondSession.ok, true)
  assert.equal(secondSession.data.decision, 'joined')
  // Another gap in session B still spends the same album's daily budget.
  const overBudget = await mounted.call({ ...args, scene: '卧室', visual_intent: '拍一张床边的照片' }, {
    agent: { id: 'agent-gen', session: { id: 'sess-other' } },
    signal: new AbortController().signal,
  })
  assert.equal(overBudget.error?.code, 'budget_exhausted', JSON.stringify(overBudget))
  assert.equal((await listTasks()).length, 1)

  // Restart DSH (fresh plugin over the same persisted ref state): R15 recovers the same opaque task ref.
  mounted.plugin.cleanup()
  mounted = mountPlugin()
  const afterDshRestart = await mounted.call(args)
  assert.equal(afterDshRestart.ok, true)
  assert.equal(afterDshRestart.data.task_ref, first.data.task_ref)
  assert.equal(afterDshRestart.data.decision, 'accepted')
  const recoveredRepair = await mounted.call(args, repair)
  assert.equal(recoveredRepair.data.task_ref, repaired.data.task_ref)
  assert.equal(recoveredRepair.data.decision, 'joined')
  assert.ok(['queued', 'dispatched', 'remote_running'].includes(afterDshRestart.data.state), JSON.stringify(afterDshRestart))

  // Restart Core over the same data dir/port, then recover again via R15.
  await stopCore(activeChild)
  await delay(150)
  await launchCore()
  const afterCoreRestart = await mounted.call(args)
  assert.equal(afterCoreRestart.ok, true)
  assert.equal(afterCoreRestart.data.task_ref, first.data.task_ref)
  assert.equal(afterCoreRestart.data.decision, 'accepted')
  assert.ok(['queued', 'dispatched', 'remote_running'].includes(afterCoreRestart.data.state), JSON.stringify(afterCoreRestart))
  const finalTasks = await listTasks()
  assert.equal(finalTasks.length, 1)
  assert.equal(finalTasks[0].task_id, taskId)
  assert.equal(JSON.stringify(afterCoreRestart).includes(taskId), false)
  // Exactly one provider submission was ever created for the single task.
  assert.equal(provider.count, 1)
})
