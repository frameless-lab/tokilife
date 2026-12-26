// UX-02: lightweight sidebar session badge backed by an in-memory binding mark
// feed, plus a single shared client-side subscription across all session rows.
import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'

import { mountFeiyuPlugin } from '../index.js'
import { allNodes, findAll, loadClientUi } from './ui-render-harness.js'

const BOUND_PREFIXED = 'session-aaaa1111'
const BOUND_PLAIN = 'plain-bbbb2222'
const BOUND_ADDED = 'session-cccc3333'
const UNBOUND = 'session-dddd4444'
const MARK_LABEL = '已接入 TokiLife 相册'

function jsonResponse(data, status = 200) {
  return new Response(JSON.stringify(data), {
    status,
    headers: { 'content-type': 'application/json; charset=utf-8' },
  })
}

function createResponseRecorder() {
  const state = { statusCode: 0, body: '' }
  return {
    state,
    writeHead(code) { state.statusCode = code },
    end(chunk) {
      if (chunk !== undefined && chunk !== null) state.body += Buffer.isBuffer(chunk) ? chunk.toString('utf8') : String(chunk)
    },
  }
}

function createBackendFixture(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'tokilife-ux02-host-'))
  const bindingsPath = path.join(root, 'session-bindings.json')
  fs.writeFileSync(bindingsPath, JSON.stringify({
    version: 1,
    bindings: {
      [BOUND_PREFIXED]: {
        bindingId: 'bind-aaaa1111',
        sessionId: BOUND_PREFIXED,
        albumId: 'album-secret-a',
        characterId: 'char-a',
        characterName: '小蓝',
        albumName: '私密相册A',
        boundAt: 1000,
        updatedAt: 1000,
        revision: 1,
      },
      [BOUND_PLAIN]: {
        bindingId: 'bind-bbbb2222',
        sessionId: BOUND_PLAIN,
        albumId: 'album-secret-b',
        characterId: 'char-b',
        characterName: '小白',
        albumName: '私密相册B',
        boundAt: 2000,
        updatedAt: 2000,
        revision: 1,
      },
    },
  }, null, 2))

  const routes = new Map()
  const counters = { sessionList: 0, sessionQueryList: 0, readTitles: 0 }
  const disposers = []
  const webServer = {
    register(spec) {
      routes.set(spec.path, spec)
      return () => {
        if (routes.get(spec.path) === spec) routes.delete(spec.path)
      }
    },
  }
  const ctx = {
    logger: { info() {}, warn() {} },
    on() { return () => {} },
    effect(fn) {
      const dispose = fn()
      if (typeof dispose === 'function') disposers.push(dispose)
    },
    get(name) {
      if (name === 'agents') return { get() { return null }, list() { return [] } }
      if (name === 'workspaceRegistry') return { list() { return [] } }
      if (name === 'sessionController') {
        return {
          async list() {
            counters.sessionList += 1
            return []
          },
        }
      }
      if (name === 'sessionQuery') {
        return {
          async listSessions() {
            counters.sessionQueryList += 1
            return []
          },
          async readTitleSnapshots() {
            counters.readTitles += 1
            return []
          },
        }
      }
      if (name === 'webServer') return webServer
      return undefined
    },
    webServer,
  }

  const host = mountFeiyuPlugin(ctx, {
    role: 'host',
    coreBaseUrl: 'http://127.0.0.1:1',
    studioUrl: 'http://127.0.0.1:1',
    v2HostToken: 'test-host-token',
    allowMedia: true,
    autoStartCore: false,
    shareStatePath: path.join(root, 'share-ledger.json'),
    sessionBindingsPath: bindingsPath,
    settingsPath: path.join(root, 'local-settings.json'),
    allowedAssetRoots: [path.join(root, 'assets')],
  }, { fetchImpl: async () => jsonResponse({ ok: false }, 404) })

  // Only count scans caused by the route under test.
  counters.sessionList = 0
  counters.sessionQueryList = 0
  counters.readTitles = 0

  t.after(() => {
    try { host?.cleanup?.() } catch {}
    for (const dispose of disposers) { try { dispose() } catch {} }
    try { fs.rmSync(root, { recursive: true, force: true }) } catch {}
  })

  async function call(method) {
    const route = routes.get('/api/tokilife/binding-marks')
    assert.ok(route, 'binding-marks route must be registered')
    const res = createResponseRecorder()
    await route.handler({ method, url: '/api/tokilife/binding-marks', headers: {} }, res)
    return {
      status: res.state.statusCode,
      raw: res.state.body,
      json: res.state.body ? JSON.parse(res.state.body) : null,
    }
  }

  return { host, routes, counters, call }
}

test('UX-02 host: binding-marks returns only in-memory bound session IDs with zero session scans', async (t) => {
  const fx = createBackendFixture(t)
  const route = fx.routes.get('/api/tokilife/binding-marks')
  assert.ok(route, 'binding-marks route must be registered')
  assert.equal(route.kind, 'exact')
  assert.equal(route.auth, 'required')
  assert.equal(typeof route.handler, 'function')

  const first = await fx.call('GET')
  assert.equal(first.status, 200)
  assert.deepEqual(first.json, {
    ok: true,
    sessionIds: [BOUND_PREFIXED, BOUND_PLAIN],
  })
  assert.deepEqual(Object.keys(first.json).sort(), ['ok', 'sessionIds'])
  assert.equal(first.raw.includes('album-secret'), false, 'route must not expose binding credentials or metadata')
  assert.equal(first.raw.includes('bind-'), false, 'route must not expose binding IDs')

  // Strictly zero session scans / title reads / refresh paths.
  assert.equal(fx.counters.sessionList, 0, 'sessionController.list must not be called')
  assert.equal(fx.counters.sessionQueryList, 0, 'sessionQuery.listSessions must not be called')
  assert.equal(fx.counters.readTitles, 0, 'sessionQuery.readTitleSnapshots must not be called')

  // Updates are reflected immediately from bindingStore memory, still without scanning.
  assert.ok(fx.host.bindingStore.add({ sessionId: BOUND_ADDED, albumId: 'album-secret-c' }))
  assert.ok(fx.host.bindingStore.remove(BOUND_PLAIN))
  const second = await fx.call('GET')
  assert.equal(second.status, 200)
  assert.deepEqual(second.json, { ok: true, sessionIds: [BOUND_PREFIXED, BOUND_ADDED] })
  assert.equal(fx.counters.sessionList, 0)
  assert.equal(fx.counters.sessionQueryList, 0)
  assert.equal(fx.counters.readTitles, 0)

  const wrongMethod = await fx.call('POST')
  assert.equal(wrongMethod.status, 405)
  assert.equal(wrongMethod.json.ok, false)
  assert.equal(fx.counters.sessionList, 0)
  assert.equal(fx.counters.sessionQueryList, 0)
  assert.equal(fx.counters.readTitles, 0)
})

test('UX-02 client: registers trailing session slot and shares one binding-marks request across rows', async (t) => {
  const fetchCalls = []
  const rows = [
    { sessionId: BOUND_PREFIXED },
    { sessionId: 'aaaa1111' },
    { sessionId: BOUND_PLAIN },
    { sessionId: 'session-' + BOUND_PLAIN },
    { sessionId: UNBOUND },
    { sessionId: '' },
  ]
  const fetchImpl = async (input, init = {}) => {
    const url = new URL(String(input), 'http://dsh.test')
    const method = String(init.method || 'GET').toUpperCase()
    fetchCalls.push({ pathname: url.pathname, method, credentials: init.credentials, cache: init.cache, headers: init.headers || {} })
    if (method === 'GET' && url.pathname === '/api/tokilife/binding-marks') {
      return jsonResponse({ ok: true, sessionIds: [BOUND_PREFIXED, BOUND_PLAIN] })
    }
    throw new Error(`unexpected fetch during sidebar badge test: ${method} ${url.pathname}`)
  }

  const ui = loadClientUi({
    fetchImpl,
    renderSlot: {
      name: 'sidebar.session.row.trailing',
      id: 'tokilife.session-mark',
      getPropsList: () => rows,
    },
  })
  t.after(() => {
    try { rows.length = 0; ui.renderer.render() } catch {}
    try { ui.cleanup?.() } catch {}
  })
  await ui.renderer.flush()

  const markSlot = ui.slots.find(entry => entry.meta.name === 'sidebar.session.row.trailing')
  assert.ok(markSlot, 'sidebar.session.row.trailing slot must be registered')
  assert.equal(markSlot.meta.id, 'tokilife.session-mark')
  assert.equal(markSlot.meta.order, 51)
  assert.notEqual(markSlot.meta.id, 'dafeiyu-life.main-session-mark')
  assert.notEqual(markSlot.meta.id, 'forge-panel.row')
  assert.ok(ui.slots.some(entry => entry.meta.name === 'settings.section'), 'settings section must remain registered')

  const markFetches = fetchCalls.filter(call => call.pathname === '/api/tokilife/binding-marks')
  assert.equal(markFetches.length, 1, 'all rows must share one binding-marks request on initial load')
  assert.equal(markFetches[0].method, 'GET')
  assert.equal(markFetches[0].credentials, 'same-origin', 'binding-marks fetch must send same-origin credentials like dsh-dafeiyu-life')
  assert.equal(markFetches[0].cache, 'no-store')
  assert.equal(markFetches[0].headers.accept, 'application/json')
  assert.equal(ui.intervals.size, 1, 'one shared polling timer for all rows')
  assert.equal([...ui.intervals.values()][0].ms, 4000)

  const slotRows = allNodes(ui.renderer.tree)
    .filter(node => node.props && node.props['data-slot-row-index'] !== undefined)
  assert.equal(slotRows.length, 6)
  for (const idx of [0, 1, 2, 3]) {
    assert.equal(slotRows[idx].children.length, 1, `row ${idx} must render one badge`)
  }
  assert.equal(slotRows[4].children.length, 0, 'unbound session must render null')
  assert.equal(slotRows[5].children.length, 0, 'empty session ID must render null')

  const marks = findAll(ui.renderer.tree, node => node.props?.['data-tokilife-session-mark'] === '1')
  assert.equal(marks.length, 4, 'raw IDs, session- stripped IDs, and padded IDs must all hit')
  const renderedTree = JSON.stringify(ui.renderer.tree)
  for (const mark of marks) {
    assert.equal(mark.props.title, MARK_LABEL)
    assert.equal(mark.props['aria-label'], MARK_LABEL)
    assert.equal(mark.props.onClick, undefined, 'badge must not be clickable')
    assert.equal(mark.props.style.display, 'inline-flex')
    assert.equal(mark.props.style.width, '22px')
    assert.equal(mark.props.style.height, '22px')
    assert.equal(findAll(mark, node => node.type === 'img').length, 0, 'badge must not rely on <img src="data:...">')
    const svgs = findAll(mark, node => node.type === 'svg')
    assert.equal(svgs.length, 1, 'badge logo must be one inline React <svg> element')
    const svg = svgs[0]
    assert.equal(svg.props.viewBox, '0 0 128 128')
    assert.equal(svg.props.width, 20)
    assert.equal(svg.props.height, 20)
    assert.equal(svg.props['aria-hidden'], 'true')
    assert.equal(svg.props['data-tokilife-session-mark-icon'], '1')
    const rects = findAll(svg, node => node.type === 'rect')
    assert.equal(rects.length, 1)
    assert.equal(rects[0].props.fill, '#0d1018')
    assert.equal(rects[0].props.rx, 28)
    const paths = findAll(svg, node => node.type === 'path')
    assert.equal(paths.length, 4, 'ring, cat outline, face lines and spark must all be inline paths')
    for (const path of paths) assert.ok(typeof path.props.d === 'string' && path.props.d.length > 10)
    const circles = findAll(svg, node => node.type === 'circle')
    assert.equal(circles.length, 1)
    assert.equal(circles[0].props.fill, '#ffbc5a')
    const groups = findAll(svg, node => node.type === 'g')
    assert.equal(groups.length, 2)
    const lines = groups.find(group => group.props.fill === 'none')
    assert.ok(lines, 'icon line group must keep the icon.svg stroke palette')
    assert.equal(lines.props.stroke, '#f7f8fc')
    assert.equal(lines.props.strokeWidth, 5.2)
    assert.equal(lines.props.strokeLinecap, 'round')
    const spark = paths.find(path => path.props.fill === '#62baff')
    assert.ok(spark && spark.props.stroke === '#62baff', 'spark must keep the icon.svg blue')
  }
  assert.equal(renderedTree.includes('data:image'), false, 'sidebar badge must not use any data: image URL')
  assert.equal(renderedTree.includes('<svg xmlns'), false, 'sidebar badge must not embed raw SVG markup strings')
})

test('UX-02 client: polls only with active subscribers, dedupes in-flight refreshes, and cleans up on unmount', async (t) => {
  const rows = []
  const signals = []
  let fetchCount = 0
  let pendingResolve = null
  const fetchImpl = async (input, init = {}) => {
    const url = new URL(String(input), 'http://dsh.test')
    if (url.pathname !== '/api/tokilife/binding-marks') {
      throw new Error(`unexpected fetch: ${url.pathname}`)
    }
    fetchCount += 1
    if (init.signal) signals.push(init.signal)
    if (fetchCount === 1) {
      return jsonResponse({ ok: true, sessionIds: [BOUND_PREFIXED] })
    }
    return new Promise((resolve, reject) => {
      pendingResolve = resolve
      if (init.signal) {
        init.signal.addEventListener('abort', () => {
          const err = new Error('aborted')
          err.name = 'AbortError'
          reject(err)
        }, { once: true })
      }
    })
  }

  const ui = loadClientUi({
    fetchImpl,
    renderSlot: {
      name: 'sidebar.session.row.trailing',
      id: 'tokilife.session-mark',
      getPropsList: () => rows,
    },
  })
  t.after(() => {
    try { rows.length = 0; ui.renderer.render() } catch {}
    try { ui.cleanup?.() } catch {}
  })
  await ui.renderer.flush()
  assert.equal(fetchCount, 0, 'must not fetch before any session row subscribes')
  assert.equal(ui.intervals.size, 0, 'must not start polling before any session row subscribes')

  rows.push({ sessionId: BOUND_PREFIXED })
  ui.renderer.render()
  await ui.renderer.flush()
  assert.equal(fetchCount, 1, 'first active subscriber fetches once')
  assert.equal(ui.intervals.size, 1, 'polling starts when first subscriber appears')
  assert.equal(findAll(ui.renderer.tree, node => node.props?.['data-tokilife-session-mark'] === '1').length, 1)

  const timer = [...ui.intervals.values()][0]
  timer.fn()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(fetchCount, 2, 'poll tick fetches refreshed marks')
  timer.fn()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(fetchCount, 2, 'in-flight poll request must be deduped')

  rows.length = 0
  ui.renderer.render()
  assert.equal(ui.intervals.size, 0, 'unmounting all rows clears polling timer')
  assert.equal(signals.length, 2)
  assert.equal(signals[1].aborted, true, 'unmounting all rows aborts the in-flight request')
  assert.ok(pendingResolve, 'second request was pending before abort')
})