// FIX-01C stage 3 + UX-01 Stage 3: manage console authorization & session
// binding UI tests against the real embedded app.js (single-page shell).
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import vm from 'node:vm'
import { jsonResponse, loadConsoleApp, makeElement } from './ux01-console-harness.js'

const repoRoot = path.resolve(import.meta.dirname, '../../..')
const staticDir = path.join(repoRoot, 'internal/manage/webui/static')
const consoleSource = ['index.html', 'app.js', 'theme.js', 'guide.js']
  .map((name) => fs.readFileSync(path.join(staticDir, name), 'utf8'))
  .join('\n')

function albumStub(url, opts = {}) {
  if (url === '/manage/api/settings') {
    return jsonResponse(200, {
      ok: true, api_key: { configured: false, source: 'none', masked: '' },
      reference_pack: { ready: false, missing_dirs: [] }, directories: {},
    })
  }
  if (url === '/manage/api/legacy-album/probe') {
    return jsonResponse(200, { ok: true, has_importable: false, plans: [] })
  }
  const albumGet = url.match(/^\/manage\/api\/characters\/([^/]+)\/album(\?|$)/)
  if (albumGet && (opts.method || 'GET') === 'GET') {
    const cid = decodeURIComponent(albumGet[1])
    return jsonResponse(200, {
      data: {
        character_id: cid, album_id: cid === 'c1' ? 'a1' : 'a2', mode: 'standalone',
        timezone: 'Asia/Shanghai', revision: 1, configured: {}, effective: {}, presets: [],
      },
    }, { ETag: '"1"' })
  }
  if (/^\/manage\/api\/albums\/[^/]+\/photos\/search$/.test(url) && opts.method === 'POST') {
    return jsonResponse(200, { data: { match: 'exact', items: [], visible_count: 0, next_cursor: '' } })
  }
  return null
}

async function waitUntil(cond, message = 'condition not met', timeoutMs = 1500) {
  const start = Date.now()
  while (!cond()) {
    if (Date.now() - start > timeoutMs) throw new Error('waitUntil timeout: ' + message)
    await new Promise((resolve) => setTimeout(resolve, 5))
  }
}

async function selectRead(app, nodes) {
  const view = nodes.get('view-access')
  const radio = { value: 'read', checked: true }
  const original = view.querySelectorAll
  view.querySelectorAll = selector => selector.includes('accessTier') ? [radio] : []
  app.switchNav('access')
  await waitUntil(() => !app.state.access.loading)
  assert.equal(app.state.access.tier, 'none')
  assert.ok(view.innerHTML.includes('id="accessConfirmBtn" type="button" disabled'))
  radio.onchange()
  await waitUntil(() => !app.state.access.loading)
  assert.equal(app.state.access.tier, 'read')
  view.querySelectorAll = original
}

function baseStatus(overrides = {}) {
  return {
    ok: true,
    instance_id: 'dsh-test-instance-1',
    instance_label: '隔离 DSH',
    core_base_url: 'http://127.0.0.1:18991',
    space_id: 'space-local',
    scope: 'read',
    read_only: true,
    albums: [
      { album_id: 'a1', character_id: 'c1', display_name: '角色一' },
      { album_id: 'a2', character_id: 'c2', display_name: '角色二' },
    ],
    album_id: '',
    host_state: 'unbound',
    action: '',
    can_confirm: false,
    message: '',
    ...overrides,
  }
}

const chars = [
  { character_id: 'c1', display_name: '角色一', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai' },
  { character_id: 'c2', display_name: '角色二', album_id: 'a2', mode: 'standalone', timezone: 'Asia/Shanghai' },
]

test('stage3 page: status shows mapping/read-only, plan loads without writing, confirm sends single CSRF request and done guidance', async () => {
  const confirms = []
  const statusRequests = []
  let resolveConfirm = null
  let statusMode = 'plan'
  const doneStatus = baseStatus({
    album_id: 'a1', host_state: 'bound', action: 'already_granted', can_confirm: false,
    message: '当前相册已有权限：「仅查看相册」，会保持原样，不会重复保存。',
    binding: { binding_id: 'b' + '1'.repeat(32), space_id: 'space-local', status: 'active', revision: 1, grants: [{ album_id: 'a1', scopes: ['read'], is_default: true }] },
    target: { album_id: 'a1', granted: true, scopes: ['read'], is_default: true },
    operation: { id: 'az_1', phase: 'done', mode: 'create', in_flight: false, result_known: true, outcome: 'granted', code: 'granted', scopes: ['read'], message: '权限已保存：当前相册已开放「仅查看相册」。请回到 DSH 刷新相册，并手动选择原会话完成绑定。' },
  })
  const route = async (url, opts = {}) => {
    const stub = albumStub(url, opts)
    if (stub) return stub
    if (url === '/manage/api/me') {
      return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: chars })
    }
    if (url.startsWith('/manage/api/authorization/status')) {
      const parsed = new URL(url, 'http://127.0.0.1')
      const albumID = parsed.searchParams.get('album_id') || ''
      const tier = parsed.searchParams.get('tier') || ''
      statusRequests.push({ albumID, tier })
      if (!albumID) return jsonResponse(200, baseStatus({ message: '请选择目标相册。' }))
      if (albumID === 'a2') {
        return jsonResponse(200, baseStatus({
          album_id: 'a2', host_state: 'unbound', action: 'create_link', can_confirm: true,
          target: { album_id: 'a2', granted: false }, message: '目标册 a2 等待授权。',
        }))
      }
      if (statusMode === 'done') return jsonResponse(200, doneStatus)
      return jsonResponse(200, baseStatus({
        album_id: 'a1', host_state: 'unbound', action: 'create_link', can_confirm: true,
        planned_grants: [{ album_id: 'a1', scopes: ['read'], is_default: true }],
        target: { album_id: 'a1', granted: false },
        message: '当前还没有开启聊天权限；确认后会保存权限并开放「仅查看相册」。',
      }))
    }
    if (url.startsWith('/manage/api/sessions/snapshot?limit=')) {
      return jsonResponse(200, {
        ok: true, sessions: [{ id: 's-current', title: '当前会话', is_current: true, online: true, workspace: '/workspace/tokilife' }],
        bindings: [], total: 1, has_more: false,
      })
    }
    if (url === '/manage/api/authorization/confirm') {
      confirms.push({ body: JSON.parse(opts.body), csrf: opts.headers['X-Tokilife-CSRF'], method: opts.method })
      return new Promise((resolve) => { resolveConfirm = resolve })
    }
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  assert.equal(app.state.bootError, '')
  app.switchNav('access')
  await waitUntil(() => app.state.access.status && app.state.sessions.data && !app.state.access.loading && !app.state.sessions.loading, 'access status + sessions loaded')

  await selectRead(app, nodes)
  const view = nodes.get('view-access').innerHTML
  assert.ok(view.includes('聊天权限档位'), view)
  assert.equal(nodes.get('onboardingShell').hidden, true)
  nodes.get('guideToggleBtn').onclick()
  assert.equal(nodes.get('onboardingShell').hidden, false)
  nodes.get('onboardingCollapseBtn').onclick()
  assert.equal(nodes.get('onboardingShell').hidden, true)
  assert.match(view, /class="access-sessions">\s*<section[^]*?<h2>已绑定会话<\/h2>[^]*?<\/section>\s*<section[^]*?<h2>最近会话/)
  for (const label of ['关闭访问', '仅查看相册', '查看并分享照片', '查看、分享与按需补拍']) {
    assert.ok(view.includes(label), `view missing tier label ${label}`)
  }
  assert.ok(view.includes('确认保存权限'))
  assert.equal(view.includes('隔离 DSH'), false)
  assert.equal(view.includes('dsh-test-instance-1'), false)
  assert.equal(view.includes('http://127.0.0.1:18991'), false)
  assert.equal(view.includes('space-local'), false)
  assert.equal(view.includes('4 档白名单'), false)
  assert.equal(view.includes('read+deliver'), false)
  assert.equal(view.includes('当前还没有开启聊天权限'), true, view)
  assert.ok(view.includes('id="accessConfirmBtn"'))
  assert.equal(view.includes('id="accessConfirmBtn" type="button" disabled'), false)
  assert.equal(app.state.access.tier, 'read')
  assert.ok(statusRequests.some((r) => r.albumID === 'a1' && r.tier === 'read'))
  assert.equal(confirms.length, 0, 'loading status must never write')
  assert.equal(consoleSource.includes('proof-secret'), false)

  // Switching target album only reloads status; it never writes.
  nodes.get('accessAlbumSelect').onchange({ target: { value: 'a2' } })
  await waitUntil(() => app.state.access.status && app.state.access.status.album_id === 'a2' && !app.state.access.loading, 'a2 status')
  assert.ok(nodes.get('view-access').innerHTML.includes('目标册 a2 等待授权'))
  assert.equal(confirms.length, 0)
  nodes.get('accessAlbumSelect').onchange({ target: { value: 'a1' } })
  await waitUntil(() => app.state.access.status && app.state.access.status.album_id === 'a1' && !app.state.access.loading, 'a1 status')
  assert.equal(confirms.length, 0)

  await selectRead(app, nodes)
  // Opening the confirmation dialog alone must never write; canceling keeps zero writes and unchanged status.
  nodes.get('accessConfirmBtn').onclick()
  assert.equal(nodes.get('accessConfirmModal').classList.contains('hidden'), false, 'confirm click must open confirmation dialog first')
  assert.equal(confirms.length, 0, 'opening confirm dialog must not write')
  const confirmText = nodes.get('accessConfirmBody').textContent
  assert.ok(confirmText.includes('目标相册：角色一') && confirmText.includes('聊天权限：仅查看相册'), confirmText)
  assert.ok(confirmText.includes('点击确认后立即生效') && confirmText.includes('不会改动当前权限'), confirmText)
  assert.equal(confirmText.includes('space-local'), false)
  assert.equal(confirmText.includes('http://127.0.0.1:18991'), false)
  assert.equal(confirmText.includes('只授予 read'), false)
  nodes.get('accessConfirmCancelBtn').onclick()
  assert.equal(nodes.get('accessConfirmModal').classList.contains('hidden'), true)
  assert.equal(confirms.length, 0, 'cancel must not send any authorization write')
  assert.equal(app.state.access.status.album_id, 'a1')
  assert.equal(app.state.access.status.action, 'create_link')
  assert.equal(Boolean(app.state.access.status.target && app.state.access.status.target.granted), false, 'cancel keeps album unauthorized')
  assert.ok(app.state.access.message.includes('取消'), app.state.access.message)
  assert.ok(nodes.get('view-access').innerHTML.includes('取消'))

  // Reopen then confirm: explicit confirm:true + tier, submitted once with CSRF; repeated click while busy ignored.
  nodes.get('accessConfirmBtn').onclick()
  assert.equal(nodes.get('accessConfirmModal').classList.contains('hidden'), false)
  assert.equal(confirms.length, 0)
  nodes.get('accessConfirmOkBtn').onclick()
  assert.equal(app.state.access.busy, true)
  await nodes.get('accessConfirmOkBtn').onclick()
  await waitUntil(() => confirms.length === 1, 'confirm request sent')
  assert.equal(confirms.length, 1)
  assert.deepEqual(confirms[0].body, { album_id: 'a1', confirm: true, tier: 'read' })
  assert.equal(confirms[0].csrf, 'test-csrf')
  assert.equal(confirms[0].method, 'POST')
  assert.ok(nodes.get('view-access').innerHTML.includes('正在提交'))

  statusMode = 'done'
  resolveConfirm(jsonResponse(200, {
    ok: true,
    operation: { id: 'az_1', phase: 'done', mode: 'create', in_flight: false, result_known: true, outcome: 'granted', code: 'granted', scopes: ['read'], grants: [{ album_id: 'a1', scopes: ['read'], is_default: true }], message: '权限已保存：当前相册已开放「仅查看相册」。请回到 DSH 刷新相册，并手动选择原会话完成绑定。' },
  }))
  await waitUntil(() => !app.state.access.busy && app.state.access.status && app.state.access.status.target && app.state.access.status.target.granted === true && !app.state.access.loading, 'done status')
  assert.equal(confirms.length, 1)
  const doneView = nodes.get('view-access').innerHTML
  assert.ok(doneView.includes('权限已保存') && doneView.includes('仅查看相册'), doneView)
  assert.ok(doneView.includes('原会话'), doneView)
  assert.ok(doneView.includes('当前权限：<strong>仅查看相册</strong>'), doneView)
  assert.equal(doneView.includes('scopes：'), false)
  assert.equal(doneView.includes('绑定 revision'), false)
  assert.ok(doneView.includes('id="accessConfirmBtn" type="button" disabled'), 'already granted state must disable confirm')
  await app.confirmAuthorization()
  assert.equal(confirms.length, 1, 'disabled state must not submit another confirm')
  assert.ok(app.state.access.message.includes('不能保存权限修改'), app.state.access.message)
})

test('stage3 page: already granted higher permission displays actual scopes; other-space stop disables confirm', async () => {
  const confirms = []
  let status = baseStatus()
  const route = async (url, opts = {}) => {
    const stub = albumStub(url, opts)
    if (stub) return stub
    if (url === '/manage/api/me') {
      return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: chars })
    }
    if (url.startsWith('/manage/api/authorization/status')) {
      return jsonResponse(200, status)
    }
    if (url.startsWith('/manage/api/sessions/snapshot?limit=')) {
      return jsonResponse(200, { ok: true, sessions: [], bindings: [{ session_id: "s1", status: "mount_failed", mount_error: "挂载 <失败>" }], total: 0, has_more: false })
    }
    if (url === '/manage/api/authorization/confirm') {
      confirms.push(JSON.parse(opts.body))
      return jsonResponse(200, { ok: true, already_granted: true, wrote: false })
    }
    throw new Error('Unexpected route: ' + url)
  }
  status = baseStatus({
    album_id: 'a1', host_state: 'bound', action: 'already_granted', can_confirm: false,
    binding: { binding_id: 'b' + '2'.repeat(32), space_id: 'space-local', status: 'active', revision: 4, grants: [{ album_id: 'a1', scopes: ['read', 'deliver'], is_default: true }] },
    target: { album_id: 'a1', granted: true, scopes: ['read', 'deliver'], higher: true, is_default: true },
    message: '当前相册已有权限：「查看并分享照片」，会保持原样，不会重复保存。',
  })
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.switchNav('access')
  await waitUntil(() => app.state.access.status && app.state.access.status.album_id === 'a1' && !app.state.access.loading && app.state.sessions.data, 'access loaded')

  const view = nodes.get('view-access').innerHTML
  assert.match(view, /name="accessTier" value="read_deliver" checked/)
  assert.ok(view.includes('挂载 &lt;失败&gt;'), view)
  assert.ok(view.includes('当前权限：<strong>查看并分享照片</strong>'), view)
  assert.ok(view.includes('当前相册已有权限：「查看并分享照片」'), view)
  assert.equal(view.includes('scopes：'), false)
  assert.equal(view.includes('绑定 revision'), false)
  assert.equal(view.includes('binding '), false)
  assert.equal(view.includes('read,share'), false)
  assert.equal(view.includes('already_granted'), false)
  assert.equal(app.state.access.status.action, 'already_granted')
  assert.equal(view.includes('需要重新确认'), false)
  assert.ok(view.includes('id="accessConfirmBtn" type="button" disabled'))
  assert.deepEqual(JSON.parse(JSON.stringify(app.state.authzCache.a1)), { granted: true, scopes: ['read', 'deliver'] })
  await app.confirmAuthorization()
  assert.ok(app.state.access.message.includes('不能保存权限修改'), app.state.access.message)
  assert.equal(confirms.length, 0)

  status = baseStatus({
    album_id: 'a1', host_state: 'bound', action: 'stop_other_space', can_confirm: false,
    binding: { binding_id: 'b' + '3'.repeat(32), space_id: 'space-other', status: 'active', revision: 1 },
    message: '这个 DSH 已经接入了另一个相册中心，已停止操作，原有权限保持不变。',
  })
  await nodes.get('accessRefreshBtn').onclick()
  await waitUntil(() => app.state.access.status && app.state.access.status.action === 'stop_other_space' && !app.state.access.loading, 'other-space status')
  const otherView = nodes.get('view-access').innerHTML
  assert.ok(otherView.includes('另一个相册中心'), otherView)
  assert.equal(otherView.includes('其他空间'), false)
  assert.equal(otherView.includes('stop_other_space'), false)
  assert.equal(app.state.access.status.action, 'stop_other_space')
  assert.ok(otherView.includes('id="accessConfirmBtn" type="button" disabled'))
  assert.equal(otherView.includes('grants'), false)
  await app.confirmAuthorization()
  assert.equal(confirms.length, 0)
  assert.ok(app.state.access.message.includes('不能保存权限修改'), app.state.access.message)
})

test('stage3 page: pending operation blocks confirm, check resumes original operation, reconfirm sends new confirmed request', async () => {
  const confirms = []
  let checks = 0
  let status = baseStatus({
    album_id: 'a1', host_state: 'unbound', action: 'create_link', can_confirm: false,
    operation: { id: 'az_pending', phase: 'r06_unknown', mode: 'create', in_flight: true, result_known: false, code: 'r06_result_unknown', scopes: ['read'], message: '上次权限保存的结果还没有确认，请先重试上次操作或检查保存结果；确认前不会重复修改权限。' },
    requires_reconfirm: true,
    target: { album_id: 'a1', granted: false },
    message: '当前还没有开启聊天权限；确认后会保存权限并开放「仅查看相册」。',
  })
  const route = async (url, opts = {}) => {
    const stub = albumStub(url, opts)
    if (stub) return stub
    if (url === '/manage/api/me') {
      return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: chars.slice(0, 1) })
    }
    if (url.startsWith('/manage/api/authorization/status')) {
      return jsonResponse(200, status)
    }
    if (url.startsWith('/manage/api/sessions/snapshot?limit=')) {
      return jsonResponse(200, { ok: true, sessions: [], bindings: [], total: 0, has_more: false })
    }
    if (url === '/manage/api/authorization/check') {
      checks += 1
      assert.equal(opts.headers['X-Tokilife-CSRF'], 'test-csrf')
      status = baseStatus({
        album_id: 'a1', host_state: 'unbound', action: 'create_link', can_confirm: true, requires_reconfirm: true,
        target: { album_id: 'a1', granted: false },
        operation: { id: 'az_pending', phase: 'failed', mode: 'create', in_flight: false, result_known: true, outcome: 'failed', code: 'proof_lost', needs_reconfirm: true, scopes: ['read'], message: '上次确认已失效，没有修改任何权限，请重新确认保存权限。' },
      })
      return jsonResponse(200, { ok: true, operation: status.operation })
    }
    if (url === '/manage/api/authorization/confirm') {
      confirms.push({ body: JSON.parse(opts.body), csrf: opts.headers['X-Tokilife-CSRF'] })
      status = baseStatus({
        album_id: 'a1', host_state: 'bound', action: 'already_granted', can_confirm: false,
        target: { album_id: 'a1', granted: true, scopes: ['read'], is_default: true },
        binding: { binding_id: 'b' + '4'.repeat(32), space_id: 'space-local', status: 'active', revision: 2, grants: [{ album_id: 'a1', scopes: ['read'], is_default: true }] },
        operation: { id: 'az_new', phase: 'done', mode: 'create', in_flight: false, result_known: true, outcome: 'granted', code: 'granted', scopes: ['read'], message: '权限已保存：当前相册已开放「仅查看相册」。请回到 DSH 刷新相册，并手动选择原会话完成绑定。' },
      })
      return jsonResponse(200, { ok: true, operation: status.operation })
    }
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.switchNav('access')
  await waitUntil(() => app.state.access.status && app.state.access.status.album_id === 'a1' && app.state.sessions.data && !app.state.access.loading, 'pending status loaded')

  const view = nodes.get('view-access').innerHTML
  assert.ok(view.includes('id="accessConfirmBtn" type="button" disabled'), 'pending operation blocks confirm')
  assert.ok(view.includes('id="accessCheckBtn"'))
  assert.ok(view.includes('最近一次权限操作'), view)
  assert.ok(view.includes('正在处理中'), view)
  assert.ok(view.includes('上次权限保存的结果还没有确认'), view)
  assert.equal(view.includes('r06_unknown'), false)
  assert.equal(view.includes('r06_result_unknown'), false)
  assert.equal(view.includes('幂等键'), false)
  assert.equal(view.includes('R01'), false)
  assert.equal(view.includes('R06'), false)
  assert.ok(view.includes('需要重新确认'))
  await app.confirmAuthorization()
  assert.equal(confirms.length, 0)
  assert.ok(app.state.access.message.includes('不能保存权限修改'), app.state.access.message)

  // Check resumes the original operation (no new confirm request).
  await nodes.get('accessCheckBtn').onclick()
  await waitUntil(() => checks === 1 && app.state.access.status && app.state.access.status.operation && app.state.access.status.operation.phase === 'failed' && !app.state.access.loading && !app.state.access.busy, 'check result')
  assert.equal(checks, 1)
  assert.equal(confirms.length, 0)
  const checkedView = nodes.get('view-access').innerHTML
  assert.ok(checkedView.includes('上次确认已失效'), checkedView)
  assert.equal(checkedView.includes('proof_lost'), false)
  assert.equal(checkedView.includes('R05'), false)
  assert.equal(checkedView.includes('R06'), false)
  assert.ok(checkedView.includes('需要重新确认'))
  assert.equal(app.state.access.status.requires_reconfirm, true)

  // Reconfirm requires an explicit user click: open dialog (zero write), then confirm.
  await selectRead(app, nodes)
  assert.equal(nodes.get('view-access').innerHTML.includes('id="accessConfirmBtn" type="button" disabled'), false)
  nodes.get('accessConfirmBtn').onclick()
  assert.equal(nodes.get('accessConfirmModal').classList.contains('hidden'), false)
  assert.equal(confirms.length, 0)
  await nodes.get('accessConfirmOkBtn').onclick()
  await waitUntil(() => confirms.length === 1 && app.state.access.status && app.state.access.status.operation && app.state.access.status.operation.id === 'az_new' && !app.state.access.busy && !app.state.access.loading, 'confirmed done')
  assert.equal(confirms.length, 1)
  assert.deepEqual(confirms[0].body, { album_id: 'a1', confirm: true, tier: 'read' })
  assert.equal(confirms[0].csrf, 'test-csrf')
  assert.equal(app.state.access.status.operation.result_known, true)
  assert.equal(app.state.access.status.requires_reconfirm === true, false)
  const finalView = nodes.get('view-access').innerHTML
  assert.ok(finalView.includes('权限已保存'))
  assert.equal(finalView.includes('需要重新确认'), false)
})

test('UX-01 Stage 3 rework 1 (U2-10): ready user sees 已就绪 4/4 on first boot without opening access tab', async () => {
  const statusRequests = []
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') {
      return jsonResponse(200, {
        ok: true, space_id: 'space-local', pending: null,
        bindings: { count: 1 },
        characters: [{ character_id: 'c1', display_name: '角色一', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai' }],
      })
    }
    if (url === '/manage/api/settings') {
      return jsonResponse(200, {
        ok: true, api_key: { configured: true, source: 'file', masked: 'sk-****1234' },
        reference_pack: { ready: true, missing_dirs: [] }, directories: {},
      })
    }
    if (url.startsWith('/manage/api/authorization/status')) {
      const parsed = new URL(url, 'http://127.0.0.1')
      const albumID = parsed.searchParams.get('album_id') || ''
      const tier = parsed.searchParams.get('tier') || ''
      statusRequests.push({ albumID, tier })
      return jsonResponse(200, baseStatus({
        albums: [{ album_id: 'a1', character_id: 'c1', display_name: '角色一' }],
        album_id: albumID, host_state: 'bound', action: 'already_granted', can_confirm: false,
        target: { album_id: 'a1', granted: true, scopes: ['read'], is_default: true },
        binding: { binding_id: 'b' + '5'.repeat(32), space_id: 'space-local', status: 'active', revision: 3, grants: [{ album_id: 'a1', scopes: ['read'], is_default: true }] },
        message: '目标册已有权限：实际权限为 read；保留原状态，不会重复写入。',
      }))
    }
    if (url === '/manage/api/albums/a1/photos/search' && opts.method === 'POST') {
      return jsonResponse(200, {
        data: {
          match: 'exact',
          items: [{ photo_id: 'p-ready', version_id: 'v-ready', availability: 'current', history: 'unshared', revision: 1, visual_summary: '已就绪照片' }],
          visible_count: 1, next_cursor: '',
        },
      })
    }
    const stub = albumStub(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  assert.equal(app.state.bootError, '')
  assert.equal(app.state.activeNav, 'albums', 'first boot must stay on the default albums tab')
  assert.ok(statusRequests.some((r) => r.albumID === 'a1' && r.tier === 'read'), 'boot must load authorization status for albums')
  assert.equal(app.state.authzCache.a1 && app.state.authzCache.a1.granted, true)
  assert.equal(nodes.get('guideProgressPill').textContent, '已就绪 4/4')
  assert.equal(nodes.get('guideProgressPill').classList.contains('is-done'), true)
  assert.equal(app.state.guide.doneCount, 4)
  assert.equal(app.state.guide.allDone, true)
  const shell = nodes.get('onboardingShell')
  const toggle = nodes.get('guideToggleBtn')
  assert.equal(shell.hidden, true)
  toggle.onclick()
  app.renderAll()
  assert.equal(shell.hidden, false)
  nodes.get('onboardingCollapseBtn').onclick()
  assert.equal(shell.hidden, true)
})
test('UX-03C legacy notices use full rows and blockers never expose internal IDs', () => {
  const { app, nodes } = loadConsoleApp({ route: async () => assert.fail('unexpected request') })
  app.state.legacy.preview = {
    target: { blockers: ['active_grant_exists:private-id', 'future_code:private-id'] },
    notes: ['原始照片不会被改动'],
    can_apply: false,
  }
  app.renderLegacyModal()
  const html = nodes.get('legacyImportBody').innerHTML
  assert.match(html, /class="legacy-notes"><li>原始照片不会被改动/)
  assert.match(html, /「聊天接入」临时关闭访问/)
  assert.doesNotMatch(html, /active_grant_exists|future_code|private-id|dsh-steps-list/)
  assert.equal(nodes.get('legacyImportConfirmBtn').disabled, true)
})

test('UX-03D album totals and R09 pagination across 37 and 107 daily photos', async () => {
  const requests = []
  const route = async (url, opts) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: chars })
    if (url.startsWith('/manage/api/authorization/status')) return jsonResponse(200, baseStatus())
    if (url.endsWith('/photos/search')) {
      const body = JSON.parse(opts.body)
      requests.push(body)
      const total = url.includes('/a1/') ? 37 : 107
      const count = body.must ? 0 : total
      const start = Number(body.cursor || 0)
      const end = Math.min(start + body.limit, count)
      const items = Array.from({ length: end - start }, (_, i) => ({ version_id: 'v' + (start + i) }))
      return jsonResponse(200, { data: {
        items, visible_count: total, next_cursor: end < count ? String(end) : '',
      } })
    }
    return albumStub(url, opts)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  const view = nodes.get('view-albums')
  assert.match(view.innerHTML, /相册照片 <strong>37<\/strong>/)
  assert.match(view.innerHTML, /相册照片 <strong>107<\/strong>/)
  assert.doesNotMatch(view.innerHTML, /搜索命中/)
  const ids = () => [...view.innerHTML.matchAll(/data-version-id="([^"]+)"/g)].map(m => m[1])
  app.state.albumDetailOpen = true
  app.state.selectedAlbumId = 'a1'
  app.renderAll()
  assert.equal(ids().length, 37)
  assert.doesNotMatch(view.innerHTML, /albumLoadMoreBtn/)
  app.state.selectedAlbumId = 'a2'
  app.renderAll()
  assert.equal(ids().length, 100)
  assert.match(view.innerHTML, /加载更多/)
  await nodes.get('albumLoadMoreBtn').onclick()
  assert.deepEqual(ids(), Array.from({ length: 107 }, (_, i) => 'v' + i))
  assert.doesNotMatch(view.innerHTML, /albumLoadMoreBtn/)
  nodes.get('albumSearchInput').value = '不存在'
  await nodes.get('albumSearchBtn').onclick()
  assert.match(view.innerHTML, /未找到包含/)
  assert.equal(requests.at(-1).cursor, undefined)
  assert.ok(requests.every(r => r.limit === 10))
  nodes.get('crumbCurrent').onclick()
  assert.match(view.innerHTML, /相册照片 <strong>107<\/strong>/)
})

test('UX-03E-1B paused album: quick enable and settings toggle without a key or billing prompt', async () => {
  let enabled = false
  let revision = 1
  const writes = []
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: chars })
    if (url.startsWith('/manage/api/authorization/status')) return jsonResponse(200, baseStatus())
    if (url.startsWith('/manage/api/sessions/snapshot')) return jsonResponse(200, { ok: true, sessions: [] })
    if (url.startsWith('/manage/api/characters/c1/album')) {
      if (opts.method === 'PUT') {
        const body = JSON.parse(opts.body)
        writes.push([opts.headers['If-Match'], body])
        enabled = body.sharing.enabled
        revision++
      }
      return jsonResponse(200, { data: {
        album_id: 'a1', character_id: 'c1', revision,
        configured: { sharing: { enabled }, generation: { agent_enabled: false } },
      } }, { ETag: '"' + revision + '"' })
    }
    return albumStub(url, opts)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.switchNav('access')
  const access = nodes.get('view-access')
  assert.match(access.innerHTML, /该相册已手动暂停分享/)
  assert.match(access.innerHTML, /id="accessSharingToggle"/)
  await nodes.get('accessSharingToggle').onchange({ target: { checked: true } })
  assert.doesNotMatch(access.innerHTML, /该相册已手动暂停分享/)
  app.switchNav('settings')
  await waitUntil(() => app.state.policy.draft && !app.state.policy.loading)
  assert.match(nodes.get('view-settings').innerHTML, /允许在聊天中分享照片/)
  assert.equal(app.state.policy.draft.sharing_enabled, true)
  for (const checked of [false, true]) {
    nodes.get('policySharingEnabled').onchange({ target: { checked } })
    nodes.get('sharingSaveBtn').onclick()
    assert.equal(app.state.policy.confirm, null)
    await waitUntil(() => !app.state.policy.saving)
    assert.equal(enabled, checked)
    app.switchNav('access')
    assert.equal(access.innerHTML.includes('该相册已手动暂停分享'), !checked)
    app.switchNav('settings')
  }
  assert.deepEqual(writes, [true, false, true].map((enabled, i) =>
    ['"' + (i + 1) + '"', { sharing: { enabled } }]))
})

test('UX-03E-4 settings exposes free sharing-frequency presets and custom bounds without key or billing confirmation', async () => {
  let revision = 1
  const writes = []
  let conflict = false
  let sharing = { enabled: true, daily_limit: 12, daily_window_minutes: 60 }
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: chars })
    if (url.startsWith('/manage/api/authorization/status')) return jsonResponse(200, baseStatus())
    if (url.startsWith('/manage/api/sessions/snapshot')) return jsonResponse(200, { ok: true, sessions: [] })
    if (url.startsWith('/manage/api/characters/c1/album')) {
      if (opts.method === 'PUT') {
        const body = JSON.parse(opts.body)
        writes.push([opts.headers['If-Match'], body])
        if (conflict) return jsonResponse(409, { error: { code: 'revision_conflict', message: 'changed' } })
        sharing = { ...sharing, ...body.sharing }
        revision++
      }
      return jsonResponse(200, { data: {
        character_id: 'c1', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai', revision,
        configured: {
          sharing: { ...sharing },
          generation: { agent_enabled: false, preset: 'conservative', max_daily_count: 2, min_interval_minutes: 120, max_daily_units: 10000 },
        },
        effective: { sharing: { ...sharing } },
        usage: {
          day: '2026-12-20', generation_count: 0, estimated_units: 0,
          share_windows: { daily: { used: 3, limit: sharing.daily_limit, window_minutes: sharing.daily_window_minutes, active_reservations: 0, effective_deliveries: 3, next_eligible_at: null } },
        },
        presets: [],
      } }, { ETag: '"' + revision + '"' })
    }
    return albumStub(url, opts)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.switchNav('settings')
  const view = nodes.get('view-settings')
  const presetButtons = ['gentle', 'natural', 'enthusiastic'].map((key) => ({ dataset: { sharingPreset: key }, onclick: null }))
  view.querySelectorAll = (selector) => selector === '[data-sharing-preset]' ? presetButtons : []
  await waitUntil(() => app.state.policy.draft && !app.state.policy.loading)
  const html = view.innerHTML
  assert.match(html, /聊天分享频率/)
  assert.match(html, /<span class="badge ok">免费<\/span>/)
  assert.match(html, /当前窗口已用 3 \/ 12 张（每 60 分钟）/)
  assert.match(html, /克制 5 张\/60 分钟/)
  assert.match(html, /自然 12 张\/60 分钟/)
  assert.match(html, /热情 30 张\/60 分钟/)
  assert.match(html, /class="quick-chip active" data-sharing-preset="natural"/)
  assert.match(html, /自动补图（付费）/)
  assert.equal(typeof presetButtons[0].onclick, 'function')

  // Preset click stays free: no ARK key, no billing confirmation, R03 If-Match body carries the new window.
  presetButtons[0].onclick()
  assert.equal(app.state.policy.draft.sharing_daily_limit, 5)
  assert.equal(app.state.policy.draft.sharing_daily_window_minutes, 60)
  assert.match(view.innerHTML, /class="quick-chip active" data-sharing-preset="gentle"/)
  assert.equal(writes.length, 0)
  assert.match(view.innerHTML, /id="sharingSaveBtn"/)
  nodes.get('sharingSaveBtn').onclick()
  assert.equal(app.state.policy.confirm, null)
  await waitUntil(() => !app.state.policy.saving)
  assert.equal(app.state.policy.message, '')
  assert.equal(nodes.get('toast').textContent, '策略已保存。')
  assert.deepEqual(writes, [['"1"', { sharing: { enabled: true, daily_limit: 5, daily_window_minutes: 60 } }]])
  assert.match(view.innerHTML, /当前窗口已用 3 \/ 5 张/)

  for (const id of ['policySharingDailyLimit', 'policySharingWindowMinutes']) {
    const input = nodes.get(id)
    let blurred = false
    input.blur = () => { blurred = true }
    input.onwheel()
    assert.ok(blurred)
  }
  // Custom limit/window through the editable inputs.
  nodes.get('policySharingDailyLimit').value = '20'
  nodes.get('policySharingDailyLimit').oninput()
  nodes.get('policySharingWindowMinutes').value = '120'
  nodes.get('policySharingWindowMinutes').oninput()
  nodes.get('sharingSaveBtn').onclick()
  await waitUntil(() => !app.state.policy.saving)
  assert.deepEqual(writes[1], ['"2"', { sharing: { enabled: true, daily_limit: 20, daily_window_minutes: 120 } }])

  conflict = true
  nodes.get('policySharingDailyLimit').value = '17'
  nodes.get('policySharingDailyLimit').oninput()
  assert.equal(writes.length, 2)
  nodes.get('sharingSaveBtn').onclick()
  await waitUntil(() => !app.state.policy.saving)
  assert.equal(app.state.policy.draft.sharing_daily_limit, 17)
  assert.match(app.state.policy.message, /保存失败/)
  // Over-hard-ceiling input is stopped locally before calling the API.
  const sent = writes.length
  nodes.get('policySharingDailyLimit').value = '101'
  nodes.get('policySharingDailyLimit').oninput()
  nodes.get('sharingSaveBtn').onclick()
  assert.equal(writes.length, sent)
  assert.equal(app.state.policy.confirm, null)
  assert.match(app.state.policy.message, /窗口上限需为 1–100 的整数/)
})

test('UX-03E-2 only confirmed delivery grants resume sharing without generation consent', async () => {
  for (const [tier, outcome, expected] of [
    ['read_deliver', 'granted', 1], ['read_deliver_request_image', 'granted', 1],
    ['read', 'granted', 0], ['none', 'granted', 0], ['read_deliver', 'not_committed', 0],
    ['read_deliver', 'pending', 1], ['read_deliver_request_image', 'pending', 0],
  ]) {
    const writes = []
    const route = async (url, opts = {}) => {
      if (url === '/manage/api/me') return jsonResponse(200, { pending: null, characters: chars })
      if (url.startsWith('/manage/api/authorization/status')) return jsonResponse(200, baseStatus({ can_confirm: true }))
      if (url === '/manage/api/authorization/confirm') {
        assert.equal(JSON.parse(opts.body).tier, tier)
        return jsonResponse(200, { operation: { id: 'grant', album_id: 'a1', outcome, scopes: tier.split('_'), in_flight: outcome === 'pending' } })
      }
      if (url === '/manage/api/authorization/check') return jsonResponse(200, { operation: { id: 'grant', album_id: 'a1', outcome: 'granted' } })
      if (url.startsWith('/manage/api/characters/c1/album')) {
        if (opts.method === 'PUT') writes.push([opts.headers['If-Match'], JSON.parse(opts.body)])
        return jsonResponse(200, { data: { configured: { sharing: { enabled: !!writes.length } } } }, { ETag: '"7"' })
      }
      return albumStub(url, opts)
    }
    const { app } = loadConsoleApp({ route })
    await app.bootConsole()
    await app.loadAccessStatus()
    app.state.access.confirmTier = tier
    await app.confirmAuthorization()
    if (outcome === 'pending') {
      assert.equal(writes.length, 0)
      if (!expected) app.state.albums[0].etag = '"8"' // subsequent manual policy change
      await app.checkAuthorization()
    }
    assert.deepEqual(writes, expected ? [['"7"', { sharing: { enabled: true } }]] : [])
    assert.equal(app.state.policy.confirm, null)
  }
})

test('UX-03E-2 mounts the original Studio, scopes media and uploads, saves the selected frame', async () => {
  const base = '/manage/studio-api'
  const studio = path.join(repoRoot, 'internal/studio/webui/static')
  const read = name => fs.readFileSync(path.join(studio, name), 'utf8')
  const saved = []
  const requests = []
  const thumbs = n => Array.from({ length: n }, (_, i) => ({ thumb_url: '/api/thumb/' + i }))
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { pending: null, characters: chars })
    if (url === base + '/canvas/index.html') return new Response(read('index.html'))
    if (url === base + '/api/studio/bootstrap') return jsonResponse(200, {
      default_work_dir: 'work', ref_thumbs: { outfits: thumbs(18), scenes: thumbs(24) },
    })
    if (url.startsWith(base + '/api/studio/gallery?')) return jsonResponse(200, {
      items: [{ shot_id: 'shot', url: '/api/studio/file?path=shot.png' }],
    })
    if (url === base + '/api/studio/file?path=shot.png') return new Response('photo', { headers: { 'Content-Type': 'image/png' } })
    if (url.startsWith(base + '/api/')) {
      requests.push([url, opts])
      return jsonResponse(200, { ok: true, files: [] })
    }
    if (url === '/manage/api/albums/a1/photo-versions') {
      saved.push(opts.body.get('source_ref'))
      return jsonResponse(200, {})
    }
    return albumStub(url, opts)
  }
  const { app, document, context, window } = loadConsoleApp({ route })
  await app.bootConsole()
  const elements = new Map()
  function element(id) {
    const el = makeElement(id)
    el.children = []
    el.append = (...items) => el.children.push(...items)
    el.appendChild = el.append
    el.prepend = item => el.children.unshift(item)
    el.replaceChildren = (...items) => { el.children = items }
    el.querySelector = () => makeElement()
    el.add = el.append
    el.scrollTo = () => {}
    return el
  }
  const get = id => {
    if (!elements.has(id)) elements.set(id, element(id))
    return elements.get(id)
  }
  const root = element()
  root.getElementById = get
  root.dispatchEvent = e => root.events[e.type]?.forEach(fn => fn(e))
  root.replaceChildren = (style, wrapper) => {
    root.wrapper = wrapper
    style.onload?.()
  }
  document.getElementById('studioCanvas').attachShadow = () => root
  document.createElement = () => element()
  document.createElementNS = document.createElement
  const listeners = {}
  document.addEventListener = (name, fn) => { listeners[name] = fn }
  Object.assign(context, { Headers, Event, Option: function () {}, location: { href: 'http://localhost/manage' } })
  document.currentScript = { hasAttribute: name => name === 'data-canvas' }
  vm.runInContext(read('app.js'), context)
  const mount = window.mountStudioCanvas
  window.mountStudioCanvas = async opts => {
    return mount(opts).catch(err => { root.failure = err; throw err })
  }
  app.switchNav('studio')
  await waitUntil(() => !app.state.studio.loading)
  if (root.failure) throw root.failure
  assert.ok(app.state.studio.canvas)
  assert.match(root.wrapper.innerHTML, /refFileInput/)
  assert.equal(get('refShowcaseGrid').children.length, 18)
  assert.equal(get('refShowcaseGrid').children[0].children[0].children[0].src, base + '/api/thumb/0')
  get('refShowcaseGrid').children = []
  get('showcaseTabScenes').events.click[0]()
  assert.equal(get('refShowcaseGrid').children.length, 24)
  document.documentElement.dataset.theme = 'light'
  listeners['studio-theme-change']()
  assert.equal(root.wrapper.dataset.theme, 'light')
  get('refFileInput').events.change[0]({ target: { files: [new File(['data'], 'ref.png')] } })
  assert.equal(requests.at(-1)[0], base + '/api/studio/refs/upload')
  assert.equal(requests.at(-1)[1].body.get('files').name, 'ref.png')
  assert.equal(requests.at(-1)[1].headers.get('X-Tokilife-CSRF'), 'test-csrf')
  await waitUntil(() => get('galleryGrid').children.length === 1)
  await get('previewActions').children[0].events.click[0]()
  assert.deepEqual(saved, ['studio:shot'])
  assert.doesNotMatch(consoleSource, /studioSlotOptions|<iframe/)
})
