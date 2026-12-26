// FIX-01A rework 2 evidence for UI1 empty-album guidance and real Core flows.
//
// Current repository reality (verified by source search, not assumed): there is
// no ordinary-user V2 management page in DSH or Studio. Core exposes only the
// management HTTP API (R02/R03/R07/R06) protected by v2_managers credentials,
// plus `tokilife legacy-album` for importing legacy V1 albums (which creates no
// host grant). These tests therefore exercise that external manager API to
// model the existing authorized admin flow and separately prove what the DSH
// panel can honestly do: explain the gap, list granted albums, bind sessions
// and call tools under read-only vs full grants. They do not pretend the
// panel itself reaches the management flow.
import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'

import { mountFeiyuPlugin } from '../index.js'
import {
  changeNode,
  clickNode,
  findAll,
  findById,
  findButton,
  loadClientUi,
  nodeText,
  optionValues,
} from './ui-render-harness.js'
import {
  albumUpload,
  makePNG,
  sha256,
  startCoreProcess,
  waitFor,
} from './slice5-helpers.js'

const exe = process.env.TOKILIFE_TEST_EXE || ''
const SESSION_FLOW = 'session-flow111111'

function delay(ms) {
  return new Promise(resolve => setTimeout(resolve, ms))
}

function createUiFixture(t, { root, baseUrl, tokens }) {
  const state = {
    sessions: [{
      id: SESSION_FLOW, title: '和时眠猫聊天', workspace: '工作区A',
      updatedAt: 100, cwd: root, blank: false, origin: 'user',
    }],
    fetchLog: [],
  }
  const routes = new Map()
  const agents = new Map()
  const listeners = new Map()
  const disposers = []
  const logs = []
  const webServer = {
    register(route) {
      routes.set(route.path, route)
      return () => {
        if (routes.get(route.path) === route) routes.delete(route.path)
      }
    },
  }
  const ctx = {
    logger: { info() {}, warn(msg) { logs.push(String(msg)) } },
    on(event, handler) {
      const list = listeners.get(event) || []
      list.push(handler)
      listeners.set(event, list)
      return () => {
        const arr = listeners.get(event) || []
        const idx = arr.indexOf(handler)
        if (idx >= 0) arr.splice(idx, 1)
      }
    },
    effect(fn) {
      const d = fn()
      if (typeof d === 'function') disposers.push(d)
    },
    get(name) {
      if (name === 'agents') {
        return { get(id) { return agents.get(id) || null }, list() { return [...agents.values()] } }
      }
      if (name === 'workspaceRegistry') {
        return {
          list() {
            return [{
              id: '工作区A', path: root, title: '工作区A',
              sessionIds: [SESSION_FLOW],
            }]
          },
        }
      }
      if (name === 'sessionController') {
        return {
          async list() {
            return state.sessions.map(s => ({
              sessionId: s.id, updatedAt: s.updatedAt, blank: Boolean(s.blank),
              cwd: s.cwd, origin: s.origin, agentAvailable: agents.has(s.id),
              running: false, projections: { values: { title: s.title } },
            }))
          },
        }
      }
      if (name === 'webServer') return webServer
      return undefined
    },
    webServer,
  }
  const tools = new Map()
  const agent = {
    id: 'agent-flow',
    session: { id: SESSION_FLOW },
    ctx: {
      tools: {
        register(spec) {
          tools.set(spec.name, spec)
          return () => {
            if (tools.get(spec.name) === spec) tools.delete(spec.name)
          }
        },
      },
    },
  }
  agents.set(SESSION_FLOW, agent)

  const jsonResponse = (data, status = 200) => new Response(JSON.stringify(data), {
    status, headers: { 'content-type': 'application/json; charset=utf-8' },
  })

  const plugin = mountFeiyuPlugin(ctx, {
    role: 'host',
    coreBaseUrl: baseUrl,
    studioUrl: 'http://127.0.0.1:1',
    authToken: tokens.owner,
    v2HostToken: tokens.host,
    allowMedia: true,
    autoStartCore: false,
    injectContext: false,
    shareStatePath: path.join(root, 'host-share-ledger.json'),
    sessionBindingsPath: path.join(root, 'host-session-bindings.json'),
    settingsPath: path.join(root, 'host-local-settings.json'),
    allowedAssetRoots: [path.join(root, 'assets')],
  }, { fetchImpl: fetch, shareHooks: {} })

  async function uiFetch(input, init = {}) {
    const url = new URL(String(input), 'http://dsh.test')
    const method = String(init.method || 'GET').toUpperCase()
    const pathname = url.pathname
    state.fetchLog.push({ method, pathname, search: url.search, url: String(input) })
    if (!pathname.startsWith('/api/tokilife/')) {
      return jsonResponse({ ok: false, error: 'not found' }, 404)
    }
    const route = routes.get(pathname)
    if (!route) return jsonResponse({ ok: false, error: 'route not found' }, 404)
    const req = {
      method,
      url: pathname + url.search,
      headers: new Headers(init.headers || {}),
      async *[Symbol.asyncIterator]() {
        if (init.body) yield Buffer.from(String(init.body), 'utf8')
      },
    }
    let status = 200
    let body = ''
    const res = {
      writeHead(code) { status = code },
      end(chunk) {
        if (chunk !== undefined && chunk !== null) body += Buffer.isBuffer(chunk) ? chunk.toString('utf8') : String(chunk)
      },
    }
    await route.handler(req, res, { principal: { kind: 'owner' } })
    return new Response(body, { status, headers: { 'content-type': 'application/json; charset=utf-8' } })
  }

  function emitSessionEvent(sessionId, event) {
    for (const handler of [...(listeners.get('session/event') || [])]) handler({ id: sessionId }, event)
  }

  t.after(() => {
    try { plugin?.cleanup?.() } catch {}
  })

  return {
    state, routes, agents, logs, plugin, agent, tools, uiFetch, emitSessionEvent,
  }
}

function mountUi(uiFetch) {
  return loadClientUi({
    fetchImpl: uiFetch,
    currentSessionId: SESSION_FLOW,
    workspaceProvider: () => ({
      mainReference: { sessionId: SESSION_FLOW },
      selection: { getSnapshot: () => ({ sessionId: SESSION_FLOW }) },
    }),
  })
}

function albumFetchCount(fx) {
  return fx.state.fetchLog.filter(e => e.method === 'GET' && e.pathname === '/api/tokilife/albums').length
}

async function clickRefreshAlbums(ui, fx) {
  const before = albumFetchCount(fx)
  const btn = findButton(ui.renderer.tree, '刷新相册')
  assert.ok(btn, 'expected a 刷新相册 button')
  await clickNode(btn)
  await waitFor(async () => {
    await ui.renderer.flush()
    return albumFetchCount(fx) > before
  }, { label: 'album refresh request' })
  await delay(40)
  await ui.renderer.flush()
}

async function startFlowCore(t, name) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), `tokilife-${name}-`))
  fs.mkdirSync(path.join(root, 'assets'), { recursive: true })
  t.after(() => {
    try { fs.rmSync(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {}
  })

  const envNames = {
    sign: 'TEST_FIX01A_FLOW_SIGN_KEY',
    owner: 'TEST_FIX01A_FLOW_OWNER',
    mgr: 'TEST_FIX01A_FLOW_MGR',
    host: 'TEST_FIX01A_FLOW_HOST',
    subj: 'TEST_FIX01A_FLOW_SUBJ',
  }
  const tokens = {
    owner: 'tok-fix01a-flow-owner',
    mgr: 'tok-fix01a-flow-mgr',
    host: 'tok-fix01a-flow-host',
  }
  const { baseUrl } = await startCoreProcess({
    exe, t, name, root,
    readyToken: tokens.mgr,
    config: {
      data_dir: './data',
      media_signing_key_env: envNames.sign,
      characters: { dafeyu: { assets_dir: './assets', timezone: 'Asia/Shanghai', cooldown_minutes: 0 } },
      owners: { 'owner-a': { token_env: envNames.owner, character_ids: ['dafeyu'] } },
      v2_managers: { 'mgr-a': { token_env: envNames.mgr, space_id: 'space-a' } },
      v2_hosts: { 'host-a': { token_env: envNames.host, subject_env: envNames.subj } },
    },
    env: {
      ...process.env,
      ARK_API_KEY: '',
      [envNames.sign]: '2b'.repeat(32),
      [envNames.owner]: tokens.owner,
      [envNames.mgr]: tokens.mgr,
      [envNames.host]: tokens.host,
      [envNames.subj]: 'flow-account-a',
    },
  })

  const mgrJson = async (method, route, key, body, extra = {}) => {
    const headers = { Authorization: `Bearer ${tokens.mgr}` }
    if (body !== undefined) headers['Content-Type'] = 'application/json'
    if (key) headers['Idempotency-Key'] = key
    Object.assign(headers, extra)
    const res = await fetch(baseUrl + route, {
      method, headers, ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
    })
    const text = await res.text()
    let json = null
    try { json = text ? JSON.parse(text) : null } catch {}
    return { status: res.status, json, text, headers: res.headers }
  }

  return { root, baseUrl, tokens, mgrJson }
}

async function authorizeHostWithEmptyGrants(baseUrl, tokens, { prefix }) {
  const proofRes = await fetch(`${baseUrl}/v2/me/binding-proofs`, {
    method: 'POST',
    headers: {
      Authorization: `Bearer ${tokens.host}`, 'Content-Type': 'application/json',
      'Idempotency-Key': `${prefix}-proof-empty`,
    },
    body: JSON.stringify({ intent: 'link', target_space_id: 'space-a' }),
  })
  const proofText = await proofRes.text()
  assert.equal(proofRes.status, 201, proofText)
  const proofData = JSON.parse(proofText).data
  const bindRes = await fetch(`${baseUrl}/v2/me/bindings/${proofData.binding_id}`, {
    method: 'PUT',
    headers: {
      Authorization: `Bearer ${tokens.mgr}`, 'Content-Type': 'application/json',
      'Idempotency-Key': `${prefix}-bind-empty`, 'If-None-Match': '*',
    },
    body: JSON.stringify({ proof: proofData.proof, mode: 'link', grants: [] }),
  })
  const bindText = await bindRes.text()
  assert.equal(bindRes.status, 201, bindText)
  return {
    proofData,
    bindEtag: bindRes.headers.get('etag') || '"1"',
  }
}

async function createCharacterAlbumAndPhoto(baseUrl, tokens, mgrJson, {
  prefix, characterIdKey, albumKey, photoKey, displayName, visualSummary,
}) {
  const created = await mgrJson('POST', '/v2/characters', characterIdKey, { display_name: displayName })
  assert.equal(created.status, 201, created.text)
  const characterId = created.json.data.character_id
  const albumRes = await mgrJson('PUT', `/v2/characters/${characterId}/album`, albumKey, {
    mode: 'standalone', timezone: 'Asia/Shanghai',
    sharing: { enabled: true, daily_limit: 2, daily_window_minutes: 35, try_on_limit: 3, try_on_window_minutes: 120 },
    generation: { agent_enabled: false, preset: 'conservative', max_daily_count: 2, min_interval_minutes: 120, max_daily_units: 10000 },
  }, { 'If-None-Match': '*' })
  assert.equal(albumRes.status, 201, albumRes.text)
  const albumId = albumRes.json.data.album_id

  const bytes = makePNG(180, 120, 60)
  const uploaded = await albumUpload(baseUrl, tokens.mgr, photoKey, albumId, {
    source_ref: `${prefix}:desk`,
    purpose: 'daily',
    sha256: sha256(bytes),
    visual_summary: visualSummary,
    view: 'selfie',
    scene_tag: 'desk',
    tags: JSON.stringify(['desk', 'selfie']),
  }, bytes)
  assert.equal(uploaded.status, 201, uploaded.text)
  return { characterId, albumId }
}

async function grantHost(mgrJson, bindingId, { etag, key, albumId, scopes }) {
  return await mgrJson('PUT', `/v2/me/bindings/${bindingId}`, key, {
    grants: [{
      album_id: albumId,
      scopes,
      is_default: true,
    }],
  }, { 'If-Match': etag })
}

async function bindSessionViaRoute(fx, albumId) {
  const bindRes = await fx.uiFetch('/api/tokilife/session-bindings', {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ session_id: SESSION_FLOW, album_id: albumId }),
  })
  assert.equal(bindRes.status, 201, await bindRes.clone().text())
  const bindData = await bindRes.json()
  assert.equal(bindData.binding.status, 'saved_pending')

  fx.emitSessionEvent(SESSION_FLOW, { type: 'turn/start', data: { turn: 1 } })
  await waitFor(() => fx.tools.size === 3, { label: 'three tools mounted' })
  assert.deepEqual([...fx.tools.keys()].sort(), ['album_request_image', 'album_search', 'album_share'])

  const listRes = await fx.uiFetch('/api/tokilife/session-bindings')
  assert.equal(listRes.status, 200)
  const listData = await listRes.json()
  const row = listData.bindings.find(b => b.session_id === SESSION_FLOW)
  assert.ok(row && row.status === 'mounted', JSON.stringify(listData))
}

async function callMountedTool(fx, name, args, turn = 1) {
  const tool = fx.tools.get(name)
  assert.ok(tool, `missing mounted tool ${name}`)
  return JSON.parse(await tool.execute(args, {
    agent: fx.agent, turn, signal: new AbortController().signal,
  }))
}

async function assertEmptyAuthorizedAlbums(fx, ui) {
  const res = await fx.uiFetch('/api/tokilife/albums')
  assert.equal(res.status, 200)
  const data = await res.json()
  assert.deepEqual(data.albums, [])
  const text = nodeText(ui.renderer.tree)
  assert.ok(text.includes('打开相册中心 ↗'), text)
  assert.equal(text.includes('会话接入'), false, text)
  assert.equal(text.includes('相册管理'), false, text)
  assert.equal(text.includes('拍照设置'), false, text)
}

test('FIX-01A rework 1 UI1 + rework 2: slim card, external manager API, full grants list via host route', {
  skip: exe ? false : 'set TOKILIFE_TEST_EXE to run against a built Core binary',
}, async (t) => {
  const { root, baseUrl, tokens, mgrJson } = await startFlowCore(t, 'fix01a-empty-flow')
  const { proofData, bindEtag } = await authorizeHostWithEmptyGrants(baseUrl, tokens, { prefix: 'flow' })

  const meEmptyRes = await fetch(`${baseUrl}/v2/me`, {
    headers: { Authorization: `Bearer ${tokens.host}` },
  })
  const meEmptyText = await meEmptyRes.text()
  assert.equal(meEmptyRes.status, 200, meEmptyText)
  assert.deepEqual(JSON.parse(meEmptyText).data.characters, [])

  const fx = createUiFixture(t, { root, baseUrl, tokens })
  const ui = mountUi(fx.uiFetch)
  await ui.renderer.flush()
  await assertEmptyAuthorizedAlbums(fx, ui)

  // Existing external manager flow, modelled via real Core management API:
  // R02 create character, R03 create album, R07 import a photo.
  const { characterId, albumId } = await createCharacterAlbumAndPhoto(baseUrl, tokens, mgrJson, {
    prefix: 'flow', characterIdKey: 'flow-char1', albumKey: 'flow-album1',
    photoKey: 'flow-photo1', displayName: '小蓝', visualSummary: '书桌前的日常照片',
  })

  // Album exists in Core, but without a grant it must not appear in host route.
  await assertEmptyAuthorizedAlbums(fx, ui)

  // R06 full grant (existing positive path): read + deliver + request_image.
  const authRes = await grantHost(mgrJson, proofData.binding_id, {
    etag: bindEtag, key: 'flow-grant-full', albumId,
    scopes: '["read","deliver","request_image"]',
  })
  assert.equal(authRes.status, 200, authRes.text)

  const meGrantedRes = await fetch(`${baseUrl}/v2/me`, {
    headers: { Authorization: `Bearer ${tokens.host}` },
  })
  const meGrantedText = await meGrantedRes.text()
  assert.equal(meGrantedRes.status, 200, meGrantedText)
  const grantedCharacter = JSON.parse(meGrantedText).data.characters
    .find(c => c.character_id === characterId)
  assert.ok(grantedCharacter, meGrantedText)
  assert.equal(grantedCharacter.album_id, albumId)

  // Host route now lists the newly authorized album.
  const albumsRes = await fx.uiFetch('/api/tokilife/albums')
  assert.equal(albumsRes.status, 200)
  const albumsData = await albumsRes.json()
  assert.equal(albumsData.albums.length, 1)
  assert.equal(albumsData.albums[0].album_id, albumId)
  assert.ok(albumsData.albums[0].character_name.includes('小蓝'))

  await bindSessionViaRoute(fx, albumId)

  const result = await callMountedTool(fx, 'album_search', {
    character_id: characterId,
    scene: '书桌',
    keywords: ['书桌'],
    limit: 1,
  })
  assert.equal(result.ok, true, JSON.stringify(result))
  assert.equal(result.data.items.length, 1, JSON.stringify(result))
  assert.ok(result.data.items[0].visual_summary.includes('书桌'), JSON.stringify(result))
})

test('FIX-01A rework 2 UI1: read-only grant lists, binds and searches; share and request remain forbidden', {
  skip: exe ? false : 'set TOKILIFE_TEST_EXE to run against a built Core binary',
}, async (t) => {
  const { root, baseUrl, tokens, mgrJson } = await startFlowCore(t, 'fix01a-readonly-flow')
  const { proofData, bindEtag } = await authorizeHostWithEmptyGrants(baseUrl, tokens, { prefix: 'ro' })

  const { characterId, albumId } = await createCharacterAlbumAndPhoto(baseUrl, tokens, mgrJson, {
    prefix: 'ro', characterIdKey: 'ro-char1', albumKey: 'ro-album1',
    photoKey: 'ro-photo1', displayName: '小蓝', visualSummary: '书桌前的只读照片',
  })

  const fx = createUiFixture(t, { root, baseUrl, tokens })
  const ui = mountUi(fx.uiFetch)
  await ui.renderer.flush()
  await assertEmptyAuthorizedAlbums(fx, ui)

  // Grant only read: no deliver, no request_image.
  const authRes = await grantHost(mgrJson, proofData.binding_id, {
    etag: bindEtag, key: 'ro-grant-read', albumId, scopes: '["read"]',
  })
  assert.equal(authRes.status, 200, authRes.text)

  const meRes = await fetch(`${baseUrl}/v2/me`, {
    headers: { Authorization: `Bearer ${tokens.host}` },
  })
  const meText = await meRes.text()
  assert.equal(meRes.status, 200, meText)
  const granted = JSON.parse(meText).data.characters.find(c => c.character_id === characterId)
  assert.ok(granted, meText)
  assert.equal(granted.album_id, albumId)
  const scopes = typeof granted.scopes === 'string' ? JSON.parse(granted.scopes) : granted.scopes
  assert.deepEqual(scopes, ['read'])

  const albumsRes = await fx.uiFetch('/api/tokilife/albums')
  assert.equal(albumsRes.status, 200)
  const albumsData = await albumsRes.json()
  assert.deepEqual(albumsData.albums.map(a => a.album_id), [albumId])

  await bindSessionViaRoute(fx, albumId)

  const search = await callMountedTool(fx, 'album_search', {
    character_id: characterId,
    scene: '书桌',
    keywords: ['书桌'],
    limit: 1,
  })
  assert.equal(search.ok, true, JSON.stringify(search))
  assert.equal(search.data.items.length, 1, JSON.stringify(search))
  assert.ok(search.data.items[0].visual_summary.includes('书桌'), JSON.stringify(search))

  const share = await callMountedTool(fx, 'album_share', {
    candidate_ref: search.data.items[0].candidate_ref,
  })
  assert.equal(share.ok, false, JSON.stringify(share))
  assert.equal(share.error?.code, 'forbidden', JSON.stringify(share))

  const request = await callMountedTool(fx, 'album_request_image', {
    character_id: characterId,
    purpose: 'daily',
    scene: '书桌',
    visual_intent: '书桌前的一张日常照片',
  })
  assert.equal(request.ok, false, JSON.stringify(request))
  assert.equal(request.error?.code, 'forbidden', JSON.stringify(request))

  // Read-only grant keeps the binding mounted and usable for search.
  assert.equal(fx.tools.size, 3)
  const bindingsRes = await fx.uiFetch('/api/tokilife/session-bindings')
  const bindingsData = await bindingsRes.json()
  const stillMounted = bindingsData.bindings.find(b => b.session_id === SESSION_FLOW)
  assert.equal(stillMounted?.status, 'mounted')
})