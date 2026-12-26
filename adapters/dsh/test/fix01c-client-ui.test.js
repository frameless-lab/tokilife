// FIX-01C / UX-01 Stage 1: slimmed browser settings panel entry button opens
// the one-time management entry URL returned by the DSH plugin route without
// triggering full session scans or rendering the retired 3-tab UI.
import assert from 'node:assert/strict'
import test from 'node:test'

import {
  clickNode, findAll, loadClientUi, nodeText,
} from './ui-render-harness.js'

const TICKET_URL = 'http://127.0.0.1:17867/manage?ticket=one-time-ticket-value'
const SECRET = 'instance-secret-must-not-appear'

function jsonResponse(data, status = 200) {
  return new Response(JSON.stringify(data), {
    status,
    headers: { 'content-type': 'application/json; charset=utf-8' },
  })
}

async function flushUntil(ui, predicate, label) {
  for (let i = 0; i < 150; i += 1) {
    await ui.renderer.flush()
    if (predicate()) return
    await new Promise(resolve => setTimeout(resolve, 10))
  }
  assert.fail('timed out waiting for ' + label)
}

function createUi(t, overrides = {}) {
  const state = Object.assign({
    entryStatus: 200,
    entryData: { ok: true, url: TICKET_URL, expires_at: '2026-12-18T12:00:00Z' },
    statusData: {
      ok: true, coreHealthy: true, coreAuth: 'ok',
      manageReady: true, hasV2Credential: true, boundSessionCount: 0,
    },
    requests: [],
  }, overrides)
  const fetchImpl = async (input, init = {}) => {
    const url = new URL(String(input), 'http://dsh.test')
    const path = url.pathname
    const method = String(init.method || 'GET').toUpperCase()
    state.requests.push({ method, path, body: init.body || '' })
    if (path === '/api/tokilife/manage/entry') {
      if (method !== 'POST') return jsonResponse({ ok: false, code: 'method_not_allowed' }, 405)
      if (state.entryStatus !== 200) return jsonResponse(state.entryData, state.entryStatus)
      return jsonResponse(state.entryData)
    }
    if (path === '/api/tokilife/probe' && method === 'POST') {
      return jsonResponse(state.statusData)
    }
    return jsonResponse({ ok: false, error: 'unexpected route ' + path }, 404)
  }
  const ui = loadClientUi({ fetchImpl, currentSessionId: '' })
  t.after(() => { try { ui.cleanup?.() } catch {} })
  return { ui, state }
}

test('FIX-01C/UX-01 client UI: single card button opens management entry URL without session scans', async (t) => {
  const { ui, state } = createUi(t)
  await flushUntil(ui, () => findAll(ui.renderer.tree, n => n.props?.['data-action'] === 'open-manage-console').length > 0, 'manage entry button')
  await ui.renderer.flush()

  assert.equal(state.requests.filter(r => r.path === '/api/tokilife/sessions').length, 0)
  assert.equal(state.requests.filter(r => r.path === '/api/tokilife/albums').length, 0)
  assert.equal(state.requests.filter(r => r.path === '/api/tokilife/session-bindings').length, 0)

  const button = findAll(ui.renderer.tree, n => n.props?.['data-action'] === 'open-manage-console')[0]
  assert.equal(button.props.disabled, false)
  assert.match(nodeText(button), /打开相册中心/)
  await clickNode(button)
  await flushUntil(ui, () => ui.opened.length === 1, 'window.open for manage entry')

  const entryCall = state.requests.find(item => item.path === '/api/tokilife/manage/entry')
  assert.ok(entryCall, 'entry button must call the DSH manage entry route')
  assert.equal(entryCall.method, 'POST')
  assert.deepEqual(ui.opened[0], {
    url: TICKET_URL, target: '_blank', features: 'noopener,noreferrer',
  })
  const text = nodeText(ui.renderer.tree)
  assert.equal(text.includes('one-time-ticket-value'), false, 'ticket must not be rendered in panel text')
  assert.equal(text.includes(SECRET), false)
})

test('FIX-01C/UX-01 client UI: entry failure displays safe alert without opening a tab', async (t) => {
  const { ui, state } = createUi(t, {
    entryStatus: 503,
    entryData: { ok: false, code: 'manage_unavailable', error: '本机管理服务暂时不可用，请稍后重试。' },
  })
  await flushUntil(ui, () => findAll(ui.renderer.tree, n => n.props?.['data-action'] === 'open-manage-console').length > 0, 'manage entry button')
  const button = findAll(ui.renderer.tree, n => n.props?.['data-action'] === 'open-manage-console')[0]
  await clickNode(button)
  await flushUntil(ui, () => findAll(ui.renderer.tree, n => n.props?.role === 'alert').length > 0, 'manage error alert')
  assert.equal(ui.opened.length, 0, 'failed entry must not open a tab')
  const alertNode = findAll(ui.renderer.tree, n => n.props?.role === 'alert')[0]
  assert.match(nodeText(alertNode), /本机管理服务暂时不可用，请稍后重试。/)
  assert.equal(nodeText(ui.renderer.tree).includes('one-time-ticket-value'), false)
})

test('FIX-01C/UX-01 client UI: single card keeps manage entry available regardless of core status or bound sessions', async (t) => {
  const offline = createUi(t, {
    statusData: {
      ok: true, coreHealthy: false, coreAuth: 'unauthorized',
      manageReady: false, hasV2Credential: false, boundSessionCount: 0,
    },
  })
  await flushUntil(offline.ui, () => nodeText(offline.ui.renderer.tree).includes('相册服务离线'), 'offline status badge')
  const text = nodeText(offline.ui.renderer.tree)
  assert.ok(text.includes('相册中心待启动'))
  assert.ok(text.includes('已接入会话 0'))
  assert.ok(!text.includes('授权失效'))
  const button = findAll(offline.ui.renderer.tree, n => n.props?.['data-action'] === 'open-manage-console')[0]
  assert.equal(button.props.disabled, false)
  await clickNode(button)
  await flushUntil(offline.ui, () => offline.ui.opened.length === 1, 'window.open while core offline')
  assert.equal(offline.ui.opened[0].url, TICKET_URL)
})
