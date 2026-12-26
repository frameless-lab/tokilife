// UX-02B: real DSH sessionController.list() returns { items } summaries whose
// projections carry the auto-generated title and sessionListMetadata. The
// bounded snapshot must use those summaries, sort by real activity before
// truncating, and only then read missing titles / last-message previews for the
// already truncated rows (never a full-disk scan).
import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'

import { mountFeiyuPlugin } from '../index.js'

const SID_GREETING = 'session-00000000-0000-4000-8000-000000000001'
const SID_BLANK = 'session-00000000-0000-4000-8000-000000000002'
const SID_RESEARCH = 'session-00000000-0000-4000-8000-000000000003'
const SID_CHECKIN = 'session-00000000-0000-4000-8000-000000000004'
const SID_SUBAGENT = 'session-subagent-0001'
const SID_SIDE = 'session-side-0002'

function makeTempDir(prefix) {
  return fs.mkdtempSync(path.join(os.tmpdir(), prefix))
}

function createFixture(t, { summaries, eventsById, titlesById = {} } = {}) {
  const dir = makeTempDir('tokilife-ux02b-')
  const bindingsPath = path.join(dir, 'session-bindings.json')
  fs.writeFileSync(bindingsPath, JSON.stringify({
    version: 1,
    bindings: {
      [SID_GREETING]: {
        bindingId: 'binding-ux02b',
        sessionId: SID_GREETING,
        albumId: 'alb-live',
        characterId: 'dafeiyu',
        characterName: '大肥鱼',
        albumName: '日常相册',
        sessionTitle: '',
        workspaceLabel: '',
        boundAt: 1000,
        updatedAt: 1000,
        revision: 1,
      },
    },
  }, null, 2))

  const counters = { controllerList: 0, queryList: 0, observe: [], titleBatches: [] }
  const routes = new Map()
  const disposers = []
  const ctx = {
    logger: { info() {}, warn() {} },
    on() { return () => {} },
    effect(fn) {
      const dispose = fn()
      if (typeof dispose === 'function') disposers.push(dispose)
    },
    get(name) {
      if (name === 'agents') return { get() { return null }, list() { return [] } }
      if (name === 'workspaceRegistry') {
        return {
          list() {
            return [
              { id: 'ws-alpha', title: 'TestGarden', path: '/fixtures/TestGarden', sessionIds: [SID_GREETING] },
              { id: 'ws-beta', title: 'TestOrbit', path: '/fixtures/TestOrbit', sessionIds: [] },
            ]
          },
        }
      }
      if (name === 'sessionController') {
        return {
          async list() {
            counters.controllerList += 1
            return { items: summaries }
          },
        }
      }
      if (name === 'sessionQuery') {
        return {
          async listSessions() {
            counters.queryList += 1
            return []
          },
          async readTitleSnapshots(ids) {
            counters.titleBatches.push([...ids])
            return ids.map((id) => {
              if (titlesById[id]) return { status: 'fulfilled', value: { title: titlesById[id] } }
              return { status: 'rejected', reason: new Error('no title event') }
            })
          },
          async observeSession(id, options) {
            counters.observe.push({ id, options })
            return {
              events: eventsById[id] || [],
              [Symbol.dispose]() {},
            }
          },
        }
      }
      if (name === 'webServer') {
        return {
          register(spec) {
            routes.set(spec.path, spec)
            return () => { routes.delete(spec.path) }
          },
        }
      }
      return undefined
    },
  }

  ctx.webServer = ctx.get('webServer')
  const host = mountFeiyuPlugin(ctx, {
    coreBaseUrl: 'http://127.0.0.1:1',
    v2HostToken: 'test-host-token',
    sessionBindingsPath: bindingsPath,
    shareStatePath: path.join(dir, 'share-ledger.json'),
    autoStartCore: false,
  }, { fetchImpl: async () => new Response(JSON.stringify({ ok: false }), { status: 404 }) })

  t.after(() => {
    try { host?.cleanup?.() } catch {}
    for (const dispose of disposers) { try { dispose() } catch {} }
    try { fs.rmSync(dir, { recursive: true, force: true }) } catch {}
  })
  return { host, counters, routes }
}

function baseSummaries() {
  return [
    {
      sessionId: SID_GREETING,
      updatedAt: 5000,
      blank: false,
      cwd: '/fixtures/TestGarden',
      agentAvailable: true,
      running: false,
      projections: { values: { title: '样本甲', sessionListMetadata: { blank: false, lastPromptAt: 4900 } } },
    },
    {
      // Newest updatedAt overall, but blank sessions are not sidebar rows.
      sessionId: SID_BLANK,
      updatedAt: 9999,
      blank: true,
      cwd: '/fixtures/TestOrbit',
      projections: { values: { title: null, sessionListMetadata: { blank: true, lastPromptAt: 0 } } },
    },
    {
      sessionId: SID_RESEARCH,
      updatedAt: 4000,
      blank: false,
      cwd: '/fixtures/TestOrbit',
      projections: { values: { title: '样本乙投影' } },
    },
    {
      // Cold projection-cache miss: no projections hints; title must come from
      // the bounded readTitleSnapshots fallback after truncation.
      sessionId: SID_CHECKIN,
      updatedAt: 3000,
      blank: false,
      cwd: '/fixtures/TestOrbit',
    },
    {
      sessionId: SID_SUBAGENT,
      updatedAt: 8000,
      blank: false,
      origin: 'subagent',
      parentSessionId: SID_GREETING,
      cwd: '/fixtures/TestGarden',
      projections: { values: { title: '子代理任务' } },
    },
    {
      sessionId: SID_SIDE,
      updatedAt: 7000,
      blank: false,
      origin: 'side',
      cwd: '/fixtures/TestGarden',
      projections: { values: { title: '侧边对话' } },
    },
  ]
}

function baseEvents() {
  return {
    [SID_GREETING]: [
      { type: 'user/message', seq: 1, data: { content: [{ type: 'text', text: '测试输入甲' }], source: { kind: 'user' } } },
      {
        type: 'assistant/message',
        seq: 2,
        data: {
          message: {
            role: 'assistant',
            content: [
              { type: 'reasoning', text: '内部思考不应出现在预览里' },
              { type: 'text', text: '合成样本甲第一行\n\n合成样本甲第二行用于核验换行折叠和摘要截断' },
            ],
          },
        },
      },
    ],
    [SID_RESEARCH]: [
      { type: 'user/message', seq: 1, data: { content: [{ type: 'text', text: '测试输入乙' }], source: { kind: 'user' } } },
      {
        type: 'user/message',
        seq: 2,
        data: {
          content: [{ type: 'text', text: '<system-reminder>time context only</system-reminder>' }],
          source: { kind: 'time-context' },
        },
      },
      {
        type: 'assistant/message',
        seq: 3,
        data: {
          message: {
            role: 'assistant',
            content: [{ type: 'text', text: '测试\u0000样本乙\u0007带有控制字符而且特别长的最终回复内容用来验证截断' }],
          },
        },
      },
    ],
    [SID_CHECKIN]: [
      {
        type: 'user/message',
        seq: 1,
        data: {
          content: [{ type: 'text', text: '合成样本丙用于测试只有用户消息时超过二十二个字的预览截断' }],
          source: { kind: 'user' },
        },
      },
    ],
  }
}

test('UX-02B host: { items } summaries give real titles, workspace, activity order and bounded previews', async (t) => {
  const fx = createFixture(t, {
    summaries: baseSummaries(),
    eventsById: baseEvents(),
    titlesById: { [SID_CHECKIN]: '样本丙回填' },
  })

  const snap = await fx.host.listExistingSessions({ limit: 5 })
  assert.equal(snap.ok, true)
  assert.equal(fx.counters.controllerList, 1)
  assert.equal(fx.counters.queryList, 0, 'real sessionController.list() result must not fall back to listSessions')

  // Blank, subagent and side sessions are excluded; the remaining rows are
  // sorted strictly by most recent activity (updatedAt desc).
  assert.equal(snap.total, 3)
  assert.deepEqual(snap.sessions.map(item => item.id), [SID_GREETING, SID_RESEARCH, SID_CHECKIN])
  assert.deepEqual(snap.sessions.map(item => item.updated_at), [5000, 4000, 3000])

  const [greeting, research, checkin] = snap.sessions
  assert.equal(greeting.title, '样本甲', 'projection title from DSH auto-title must win over 未命名会话')
  assert.equal(greeting.workspace, 'TestGarden')
  assert.equal(greeting.preview, '合成样本甲第一行 合成样本甲第二行用于核验换…')
  assert.equal(greeting.preview.includes('内部思考'), false, 'assistant reasoning blocks must be skipped')
  assert.equal(Array.from(greeting.preview).length <= 23, true)

  assert.equal(research.title, '样本乙投影')
  assert.equal(research.workspace, 'TestOrbit')
  assert.equal(research.preview.includes('\u0000'), false, 'control characters must be stripped from preview')
  assert.equal(research.preview.includes('\u0007'), false)
  assert.equal(research.preview.includes('system-reminder'), false, 'system-reminder/time-context user messages must be skipped')
  assert.equal(research.preview.endsWith('…'), true)
  assert.equal(Array.from(research.preview).length <= 23, true)

  assert.equal(checkin.title, '样本丙回填', 'missing projection title must be filled by bounded readTitleSnapshots')
  assert.equal(checkin.workspace, 'TestOrbit')
  assert.equal(checkin.preview.endsWith('…'), true)

  // Missing-title reads happen only for the truncated rows that need them.
  assert.deepEqual(fx.counters.titleBatches, [[SID_CHECKIN]])
  // Previews are read only for the truncated rows (no unselected session read).
  assert.deepEqual(fx.counters.observe.map(call => call.id), [SID_GREETING, SID_RESEARCH, SID_CHECKIN])
  for (const call of fx.counters.observe) {
    assert.equal(call.options.projectionMode, 'none')
  }

  // A second snapshot pins the current session first, still strictly bounded.
  fx.counters.observe.length = 0
  fx.counters.titleBatches.length = 0
  const pinned = await fx.host.listExistingSessions({ currentSessionId: SID_CHECKIN, limit: 2 })
  assert.equal(pinned.sessions.length, 2)
  assert.equal(pinned.sessions[0].id, SID_CHECKIN)
  assert.equal(pinned.sessions[0].is_current, true)
  assert.equal(pinned.sessions[1].id, SID_GREETING)
  assert.equal(pinned.total, 3)
  assert.deepEqual(fx.counters.observe.map(call => call.id), [SID_CHECKIN, SID_GREETING], 'only the 2 truncated rows are inspected')
  assert.deepEqual(fx.counters.titleBatches, [[SID_CHECKIN]], 'only the selected row missing a projection title triggers a title fallback read')
})

test('UX-02B host: session-bindings payload refreshes workspace and real title from the fixed snapshot', async (t) => {
  const fx = createFixture(t, { summaries: baseSummaries(), eventsById: baseEvents() })
  const route = fx.routes.get('/api/tokilife/session-bindings')
  assert.ok(route, 'session-bindings route must be registered')
  const state = { statusCode: 0, body: '' }
  const res = {
    writeHead(code) { state.statusCode = code },
    end(chunk) { if (chunk != null) state.body += Buffer.isBuffer(chunk) ? chunk.toString('utf8') : String(chunk) },
  }
  await route.handler({ method: 'GET', url: '/api/tokilife/session-bindings', headers: {} }, res)
  assert.equal(state.statusCode, 200)
  const payload = JSON.parse(state.body)
  assert.equal(payload.ok, true)
  assert.equal(payload.bindings.length, 1)
  assert.equal(payload.bindings[0].session_title, '样本甲')
  assert.equal(payload.bindings[0].workspace, 'TestGarden')
})