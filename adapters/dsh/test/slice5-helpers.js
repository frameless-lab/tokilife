// V1.2 slice 5 acceptance helpers: real DSH adapter + real Core in isolated
// temp dirs. These helpers are only imported by slice5-acceptance.test.js and
// never touch the user's active Core data dir or DSH profile.

import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { createHash } from 'node:crypto'
import fs from 'node:fs'
import http from 'node:http'
import net from 'node:net'
import path from 'node:path'
import zlib from 'node:zlib'
import { setTimeout as delay } from 'node:timers/promises'

import { mountFeiyuPlugin } from '../index.js'
import {
  attachHarnessToMock,
  attachSessionHarness,
  createHarnessConfig,
  createHostMock,
  harnessCallModelTool,
  harnessFireTurnStopping,
  harnessRunPreStep,
} from './session-harness.js'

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

export function makePNG(r, g, b) {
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

export function sha256(buf) {
  return createHash('sha256').update(buf).digest('hex')
}

export function freePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer()
    srv.once('error', reject)
    srv.listen(0, '127.0.0.1', () => {
      const port = srv.address().port
      srv.close(() => resolve(port))
    })
  })
}

export async function waitFor(fn, { timeoutMs = 8000, intervalMs = 60, label = 'condition' } = {}) {
  const deadline = Date.now() + timeoutMs
  let lastError
  while (Date.now() < deadline) {
    try {
      const value = await fn()
      if (value) return value
    } catch (err) {
      lastError = err
    }
    await delay(intervalMs)
  }
  throw new Error(`timed out waiting for ${label}${lastError ? `: ${lastError.message}` : ''}`)
}

export class MockShareSession {
  constructor(id) {
    this.id = id
    this.events = []
    this.hideReadback = false
    this.rejectNextAssistantAppend = null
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
    if (type === 'assistant/message' && this.rejectNextAssistantAppend) {
      const message = this.rejectNextAssistantAppend
      this.rejectNextAssistantAppend = null
      throw new Error(message)
    }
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

export function createMockCtx(logs) {
  return createHostMock(logs)
}

export function mountSharePlugin({ baseUrl, hostToken, shareStatePath, baseDeps, config = {} }) {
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

export async function fireTurnStopping(mock, agent, turn) {
  return harnessFireTurnStopping(mock, agent, turn)
}

export async function callModelTool(specs, name, args, agent, turn) {
  return harnessCallModelTool(specs, name, args, agent, turn)
}

export async function runPreStep(plugin, agent, turn, text) {
  return harnessRunPreStep(plugin, agent, turn, text)
}

// Starts a local fake image-generation provider. Sync responses return one
// valid PNG payload (base64) so the real Core generation engine can complete a
// task without any external network or paid API.
export async function startFakeImageProvider({ rgb = [77, 140, 200] } = {}) {
  const state = {
    submits: 0,
    polls: 0,
    submitKeys: [],
    lastPayload: null,
    failNextSubmit: false,
    // When hold=true, submit returns an accepted job id and poll keeps
    // returning running until complete=true. Exercises real in-flight states.
    hold: false,
    complete: false,
    jobs: new Map(),
  }
  const image = makePNG(rgb[0], rgb[1], rgb[2])
  const b64 = image.toString('base64')
  const server = http.createServer((req, res) => {
    const chunks = []
    req.on('data', chunk => chunks.push(chunk))
    req.on('end', () => {
      if (req.method === 'POST') {
        state.submits += 1
        let parsed = null
        try { parsed = JSON.parse(Buffer.concat(chunks).toString('utf8')) } catch {}
        state.lastPayload = parsed
        const idemKey = String(req.headers['idempotency-key'] || parsed?.idempotency_key || '').trim()
        if (idemKey) state.submitKeys.push(idemKey)
        if (state.failNextSubmit) {
          state.failNextSubmit = false
          res.writeHead(503, { 'Content-Type': 'application/json' })
          res.end(JSON.stringify({ error: { code: 'provider_unavailable' } }))
          return
        }
        if (state.hold && !state.complete) {
          const jobId = `job-${state.submits}`
          const key = idemKey
          state.jobs.set(jobId, key)
          res.writeHead(200, { 'Content-Type': 'application/json' })
          res.end(JSON.stringify({ status: 'accepted', job_id: jobId, ...(key ? { idempotency_key: key } : {}) }))
          return
        }
        res.writeHead(200, { 'Content-Type': 'application/json' })
        const body = { data: [{ b64_json: b64 }] }
        if (parsed?.idempotency_key) body.idempotency_key = parsed.idempotency_key
        res.end(JSON.stringify(body))
        return
      }
      state.polls += 1
      const urlPath = new URL(req.url || '/', 'http://127.0.0.1').pathname
      const jobId = decodeURIComponent(urlPath.split('/').filter(Boolean).pop() || '')
      const key = String(req.headers['idempotency-key'] || state.jobs.get(jobId) || '')
      res.writeHead(200, { 'Content-Type': 'application/json' })
      if (state.hold && !state.complete) {
        res.end(JSON.stringify({ status: 'running', job_id: jobId, ...(key ? { idempotency_key: key } : {}) }))
        return
      }
      res.end(JSON.stringify({
        status: 'succeeded', job_id: jobId,
        ...(key ? { idempotency_key: key } : {}),
        data: [{ b64_json: b64 }],
      }))
    })
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const port = server.address().port
  return {
    url: `http://127.0.0.1:${port}/generate`,
    state,
    close: () => new Promise(resolve => server.close(() => resolve())),
  }
}

// Spawns the built Core binary in a fresh temp dir, waits for readiness and
// guarantees cleanup. Callers provide the config object and child env.
export async function startCoreProcess({ exe, t, name, root, config, env, readyToken }) {
  const cfgPath = path.join(root, 'core_service.json')
  fs.writeFileSync(cfgPath, JSON.stringify(config))
  const port = await freePort()
  const baseUrl = `http://127.0.0.1:${port}`
  const child = spawn(exe, ['core', '--config', cfgPath, '--host', '127.0.0.1', '--port', String(port), '--watch-stdin'], {
    cwd: root, env, stdio: ['pipe', 'ignore', 'pipe'], windowsHide: true,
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
  for (let i = 0; i < 120; i++) {
    if (child.exitCode != null) break
    try {
      const res = await fetch(`${baseUrl}/v2/me`, { headers: { Authorization: `Bearer ${readyToken}` } })
      await res.arrayBuffer()
      if (res.status === 200) { ready = true; break }
    } catch {}
    await delay(100)
  }
  assert.equal(ready, true, `Core ${name} did not become ready: ${stderr}`)
  const mgrJson = async (method, route, key, body, extra = {}) => {
    const headers = { Authorization: `Bearer ${readyToken}` }
    if (body !== undefined) headers['Content-Type'] = 'application/json'
    if (key) headers['Idempotency-Key'] = key
    Object.assign(headers, extra)
    const res = await fetch(baseUrl + route, {
      method, headers, ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
    })
    const text = await res.text()
    return { status: res.status, json: text ? JSON.parse(text) : null, headers: res.headers }
  }
  return { root, cfgPath, port, baseUrl, child, mgrJson }
}

export async function albumUpload(baseUrl, token, key, albumId, fields, bytes, filename = 'photo.png') {
  const form = new FormData()
  for (const [k, v] of Object.entries(fields)) form.append(k, String(v))
  form.append('file', new Blob([bytes], { type: 'image/png' }), filename)
  const res = await fetch(`${baseUrl}/v2/albums/${albumId}/photo-versions`, {
    method: 'POST',
    headers: { Authorization: `Bearer ${token}`, 'Idempotency-Key': key },
    body: form,
  })
  const text = await res.text()
  let json = null
  try { json = text ? JSON.parse(text) : null } catch {}
  return { status: res.status, json, text }
}