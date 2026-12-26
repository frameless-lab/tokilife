// V12-CV2-S3: Chat access layout & session state semantics (V12-018),
// split free-sharing vs paid auto-generation policy cards with baseline isolation (V12-007 & V12-009).
import assert from 'node:assert/strict'
import test from 'node:test'
import { jsonResponse, loadConsoleApp } from './ux01-console-harness.js'

const CHARS = [
  { character_id: 'c1', display_name: '阿渔', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
  { character_id: 'c2', display_name: '小满', album_id: 'a2', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
]

function baseSettings(apiKeyConfigured = false) {
  return jsonResponse(200, {
    ok: true,
    api_key: { configured: apiKeyConfigured, source: apiKeyConfigured ? 'local_file' : 'none', masked: apiKeyConfigured ? 'sk-***123' : '' },
    reference_pack: { ready: false, missing_dirs: [] },
    directories: {},
  })
}

function makeAlbumDetail(albumID, charID, sharing, generation, revision = 1) {
  return {
    data: {
      character_id: charID,
      album_id: albumID,
      mode: 'standalone',
      timezone: 'Asia/Shanghai',
      revision,
      configured: {
        sharing: { ...sharing },
        generation: { ...generation },
      },
      effective: {
        sharing: { ...sharing },
        generation: { ...generation },
      },
      usage: {
        day: '2026-12-21',
        generation_count: 1,
        estimated_units: 120,
        share_windows: {
          daily: { used: 2, limit: sharing.daily_limit, window_minutes: sharing.daily_window_minutes, active_reservations: 0, effective_deliveries: 2, next_eligible_at: null },
        },
      },
      presets: [],
    },
  }
}

function stubLegacy() {
  return jsonResponse(200, { ok: true, available: false, has_importable: false, plans: [] })
}

function baseAuthStatus(albumID = 'a1', overrides = {}) {
  return {
    ok: true,
    album_id: albumID,
    host_state: 'bound',
    action: 'change_tier',
    can_confirm: true,
    requires_reconfirm: false,
    binding: { binding_id: 'b' + '1'.repeat(32), space_id: 'space-local', status: 'active', revision: 2, grants: [{ album_id: albumID, scopes: ['read', 'deliver'], is_default: true }] },
    target: { album_id: albumID, granted: true, scopes: ['read', 'deliver'], is_default: true },
    message: '',
    ...overrides,
  }
}

async function waitUntil(pred, label = 'condition', timeoutMs = 2000) {
  const start = Date.now()
  while (!pred()) {
    if (Date.now() - start > timeoutMs) throw new Error('Timed out waiting for ' + label)
    await new Promise((r) => setTimeout(r, 10))
  }
}

test('S3-01: binding status labels strictly map mounted=已连接, saved_pending=待下次对话生效, offline_waiting=离线, plus XSS escape and AstrBot pairing guide', async () => {
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: CHARS })
    if (url === '/manage/api/settings') return baseSettings(false)
    if (url === '/manage/api/legacy-album/probe') return stubLegacy()
    if (url.startsWith('/manage/api/authorization/status')) {
      const id = new URL(url, 'http://127.0.0.1').searchParams.get('album_id') || 'a1'
      return jsonResponse(200, baseAuthStatus(id))
    }
    if (url.startsWith('/manage/api/sessions/snapshot')) {
      return jsonResponse(200, {
        ok: true,
        limit: 5,
        total: 3,
        has_more: false,
        sessions: [
          { id: 's_same', short_id: 's1', title: '同册对话', workspace: 'ws1', updated_at: Date.now() - 60000, preview: '<img src=x onerror=alert(1)> 你好', online: true },
          { id: 's_other', short_id: 's2', title: '他册对话', workspace: 'ws2', updated_at: Date.now() - 120000, preview: '在吗', online: true },
          { id: 's_unbound', short_id: 's3', title: '未绑对话', workspace: 'ws3', updated_at: Date.now() - 180000, preview: '新对话', online: false },
        ],
        bindings: [
          { binding_id: 'bnd_1', session_id: 's_same', album_id: 'a1', album_name: '阿渔', session_title: '同册对话', workspace_label: 'ws1', revision: 1, status: 'mounted', online: true },
          { binding_id: 'bnd_2', session_id: 's_pending', album_id: 'a1', album_name: '阿渔', session_title: '待生效对话', workspace_label: 'ws1', revision: 1, status: 'saved_pending', online: true },
          { binding_id: 'bnd_3', session_id: 's_offline', album_id: 'a2', album_name: '小满', session_title: '离线对话', workspace_label: 'ws2', revision: 2, status: 'offline_waiting', online: false },
          { binding_id: 'bnd_4', session_id: 's_other', album_id: 'a2', album_name: '小满', session_title: '他册对话', workspace_label: 'ws2', revision: 3, status: 'mounted', online: true },
        ],
      })
    }
    if (url.match(/^\/manage\/api\/characters\/c[12]\/album/)) {
      const cid = url.includes('/c2/') ? 'c2' : 'c1'
      const aid = cid === 'c2' ? 'a2' : 'a1'
      return jsonResponse(200, makeAlbumDetail(aid, cid, { enabled: true, daily_limit: 12, daily_window_minutes: 60 }, { agent_enabled: false, preset: 'standard', max_daily_count: 5, min_interval_minutes: 60, max_daily_units: 20000 }), { ETag: '"1"' })
    }
    throw new Error('Unexpected route: ' + url)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.switchNav('access')
  await waitUntil(() => app.state.access.status && app.state.sessions.data && !app.state.sessions.loading, 'access loaded')
  const html = nodes.get('view-access').innerHTML

  assert.ok(html.includes('已连接'), 'mounted must display 已连接')
  assert.ok(html.includes('待下次对话生效'), 'saved_pending must display 待下次对话生效')
  assert.ok(html.includes('离线'), 'offline_waiting must display 离线')
  assert.ok(html.includes('已绑定 小满'), 'other-album binding must display album name')
  assert.ok(!html.includes('>未绑定</span>'), 'redundant 未绑定 badge next to bind button must be removed')
  assert.ok(html.includes('data-bind-session='), 'unbound session must still offer bind button')
  assert.ok(!html.includes('已生效'), 'must not use legacy 已生效 for mounted')

  // Preview text must be HTML-escaped
  assert.ok(!html.includes('<img src=x onerror=alert(1)>'), 'raw HTML preview must be escaped')
  assert.ok(html.includes('&lt;img src=x onerror=alert(1)&gt;'), 'escaped HTML preview must be rendered')

  // AstrBot section: copy album ID & instructions only, no fake online status or sessions
  assert.ok(html.includes('AstrBot'), 'AstrBot pairing section must exist')
  assert.ok(html.includes('id="accessCopyAlbumIdBtn"'), 'copy album ID button must exist')
  assert.ok(html.includes('a1'), 'current authorized album ID must be shown')
  assert.ok(!html.includes('AstrBot 在线'), 'must not fabricate AstrBot online state')
})

test('S3-02: host authorization confirmation clearly states album-wide scope; rebind and unbind require confirmation and prevent double submit', async () => {
  const bindingCalls = []
  let resolveBinding
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: CHARS })
    if (url === '/manage/api/settings') return baseSettings(false)
    if (url === '/manage/api/legacy-album/probe') return stubLegacy()
    if (url.startsWith('/manage/api/authorization/status')) {
      return jsonResponse(200, baseAuthStatus('a1'))
    }
    if (url.startsWith('/manage/api/sessions/snapshot')) {
      return jsonResponse(200, {
        ok: true,
        limit: 5,
        total: 1,
        has_more: false,
        sessions: [
          { id: 's_other', short_id: 's2', title: '他册对话', workspace: 'ws2', updated_at: Date.now(), online: true },
        ],
        bindings: [
          { binding_id: 'bnd_other', session_id: 's_other', album_id: 'a2', album_name: '小满', session_title: '他册对话', workspace_label: 'ws2', revision: 4, status: 'mounted', online: true },
        ],
      })
    }
    if (url === '/manage/api/sessions/bindings' && opts.method === 'POST') {
      bindingCalls.push(JSON.parse(opts.body))
      return new Promise((res) => { resolveBinding = res })
    }
    if (url.match(/^\/manage\/api\/characters\/c[12]\/album/)) {
      const cid = url.includes('/c2/') ? 'c2' : 'c1'
      const aid = cid === 'c2' ? 'a2' : 'a1'
      return jsonResponse(200, makeAlbumDetail(aid, cid, { enabled: true, daily_limit: 12, daily_window_minutes: 60 }, { agent_enabled: false, preset: 'standard', max_daily_count: 5, min_interval_minutes: 60, max_daily_units: 20000 }), { ETag: '"1"' })
    }
    throw new Error('Unexpected route: ' + url)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.switchNav('access')
  const view = nodes.get('view-access')
  const rebindBtn = { dataset: { rebindSession: 's_other', rebindBinding: 'bnd_other', rebindRev: '4', rebindFrom: 'a2' }, onclick: null }
  const unbindBtn = { dataset: { unbindId: 'bnd_other', unbindRev: '4', unbindSession: 's_other' }, onclick: null }
  view.querySelectorAll = (sel) => {
    if (sel === '[data-rebind-session]') return [rebindBtn]
    if (sel === '[data-unbind-id]') return [unbindBtn]
    return []
  }
  await waitUntil(() => app.state.access.status && app.state.sessions.data && !app.state.sessions.loading, 'access loaded')

  // Host auth confirm states whole-album scope (not per-session)
  nodes.get('accessConfirmBtn').onclick()
  assert.equal(nodes.get('accessConfirmModal').classList.contains('hidden'), false)
  const authBody = nodes.get('accessConfirmBody').textContent
  assert.ok(authBody.includes('整体') && authBody.includes('而非单个会话'), 'host auth confirm must clarify album-wide scope: ' + authBody)
  nodes.get('accessConfirmCancelBtn').onclick()
  assert.equal(nodes.get('accessConfirmModal').classList.contains('hidden'), true)

  // Rebind requires confirmation; cancel produces zero writes
  assert.equal(typeof rebindBtn.onclick, 'function')
  rebindBtn.onclick()
  assert.equal(nodes.get('accessConfirmModal').classList.contains('hidden'), false, 'rebind must open confirm modal')
  assert.equal(bindingCalls.length, 0, 'opening rebind confirm must not write')
  nodes.get('accessConfirmCancelBtn').onclick()
  assert.equal(bindingCalls.length, 0, 'canceling rebind must not write')

  // Confirm rebind submits once and locks double click
  rebindBtn.onclick()
  nodes.get('accessConfirmOkBtn').onclick()
  nodes.get('accessConfirmOkBtn').onclick()
  await waitUntil(() => bindingCalls.length === 1, 'rebind sent once')
  assert.equal(bindingCalls.length, 1)
  assert.equal(bindingCalls[0].action, 'rebind')
  assert.equal(bindingCalls[0].session_id, 's_other')
  assert.equal(bindingCalls[0].from_album_id, 'a2')
  assert.equal(bindingCalls[0].album_id, 'a1')
  resolveBinding(jsonResponse(200, { ok: true, action: 'rebind', bindings: [] }))
  await waitUntil(() => !app.state.sessions.busy, 'rebind done')

  // Unbind requires confirmation; cancel produces zero writes
  unbindBtn.onclick()
  assert.equal(nodes.get('accessConfirmModal').classList.contains('hidden'), false, 'unbind must open confirm modal')
  assert.equal(bindingCalls.length, 1, 'opening unbind confirm must not write')
  nodes.get('accessConfirmCancelBtn').onclick()
  assert.equal(bindingCalls.length, 1, 'canceling unbind must not write')
})

test('S3-03 & S3-04: split cards isolate drafts and R03 PUT baselines in both directions', async () => {
  let rev = 1
  let serverSharing = { enabled: true, daily_limit: 12, daily_window_minutes: 60 }
  let serverGen = { agent_enabled: false, preset: 'conservative', max_daily_count: 2, min_interval_minutes: 120, max_daily_units: 10000 }
  const writes = []

  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: CHARS })
    if (url === '/manage/api/settings') return baseSettings(false)
    if (url === '/manage/api/legacy-album/probe') return stubLegacy()
    if (url.startsWith('/manage/api/authorization/status')) return jsonResponse(200, baseAuthStatus('a1'))
    if (url.startsWith('/manage/api/characters/c1/album')) {
      if (opts.method === 'PUT') {
        const body = JSON.parse(opts.body)
        writes.push({ ifMatch: opts.headers['If-Match'], body })
        if (body.sharing) serverSharing = { ...serverSharing, ...body.sharing }
        if (body.generation) serverGen = { ...serverGen, ...body.generation }
        rev++
      }
      return jsonResponse(200, makeAlbumDetail('a1', 'c1', serverSharing, serverGen, rev), { ETag: `"${rev}"` })
    }
    throw new Error('Unexpected route: ' + url)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.switchNav('settings')
  await waitUntil(() => app.state.policy.draft && !app.state.policy.loading, 'policy loaded')

  const html = nodes.get('view-settings').innerHTML
  assert.ok(html.includes('id="sharingPolicyCard"'), 'free sharing card must exist')
  assert.ok(html.includes('id="generationPolicyCard"'), 'paid generation card must exist')
  assert.ok(html.includes('id="sharingSaveBtn"'), 'independent sharing save button must exist')
  assert.ok(html.includes('id="policySaveBtn"'), 'independent generation save button must exist')

  // Wheel prevented on BOTH sharing and generation numeric inputs
  for (const id of ['policySharingDailyLimit', 'policySharingWindowMinutes', 'policyMaxDailyCount', 'policyMinInterval', 'policyMaxDailyUnits']) {
    const input = nodes.get(id)
    let blurred = false
    let prevented = false
    input.blur = () => { blurred = true }
    input.onwheel({ preventDefault: () => { prevented = true } })
    assert.ok(blurred && prevented, `wheel must preventDefault and blur on ${id}`)
  }

  // Edit BOTH cards simultaneously
  nodes.get('policySharingDailyLimit').value = '20'
  nodes.get('policySharingDailyLimit').oninput()
  nodes.get('policyMaxDailyCount').value = '8'
  nodes.get('policyMaxDailyCount').oninput()
  assert.equal(writes.length, 0, 'editing drafts must not write')

  // Save ONLY Card 1 (free sharing): must NOT send generation draft, and must NOT trigger billing confirm
  nodes.get('sharingSaveBtn').onclick()
  assert.equal(app.state.policy.confirm, null, 'saving free sharing must not open billing confirm')
  await waitUntil(() => !app.state.policy.saving && writes.length === 1, 'sharing save done')
  assert.equal(writes[0].ifMatch, '"1"')
  assert.deepEqual(writes[0].body, { sharing: { enabled: true, daily_limit: 20, daily_window_minutes: 60 } })
  assert.equal(writes[0].body.generation, undefined, 'saving Card 1 must never send Card 2 draft')
  // Card 2 unsaved draft MUST be preserved!
  assert.equal(app.state.policy.draft.max_daily_count, 8, 'saving Card 1 must preserve Card 2 unsaved draft')
  assert.equal(app.state.policy.base.sharing_daily_limit, 20)
  assert.equal(app.state.policy.base.max_daily_count, 2)

  // Now edit Card 1 again (unsaved!) and save ONLY Card 2 (paid generation)
  nodes.get('policySharingDailyLimit').value = '35'
  nodes.get('policySharingDailyLimit').oninput()
  nodes.get('policySaveBtn').onclick()
  // Raising max_daily_count from 2 to 8 MUST open billing confirmation!
  assert.equal(nodes.get('confirmSettingsModal').classList.contains('hidden'), false, 'raising paid quota must require billing confirm')
  assert.equal(writes.length, 1, 'before confirming billing, zero write')
  nodes.get('confirmSettingsConfirmBtn').onclick()
  await waitUntil(() => !app.state.policy.saving && writes.length === 2, 'generation save done')
  assert.equal(writes[1].ifMatch, '"2"')
  // Card 2 PUT MUST use committed server baseline for sharing (20, NOT unsaved 35)
  assert.deepEqual(writes[1].body.sharing, { enabled: true, daily_limit: 20, daily_window_minutes: 60 })
  assert.equal(writes[1].body.generation.max_daily_count, 8)
  assert.equal(writes[1].body.confirm_billing, true)
  // Card 1 unsaved draft (35) MUST be preserved!
  assert.equal(app.state.policy.draft.sharing_daily_limit, 35, 'saving Card 2 must preserve Card 1 unsaved draft')
  assert.equal(app.state.policy.base.sharing_daily_limit, 20)
  assert.equal(app.state.policy.base.max_daily_count, 8)
})

test('S3-05: 412 conflict refreshes ETag while preserving both drafts, and switching albums never leaks drafts', async () => {
  let rev = 1
  let conflictNext = true
  const writes = []
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: CHARS })
    if (url === '/manage/api/settings') return baseSettings(true)
    if (url === '/manage/api/legacy-album/probe') return stubLegacy()
    if (url.startsWith('/manage/api/authorization/status')) return jsonResponse(200, baseAuthStatus('a1'))
    if (url.startsWith('/manage/api/characters/c1/album')) {
      if (opts.method === 'PUT') {
        writes.push({ ifMatch: opts.headers['If-Match'], body: JSON.parse(opts.body) })
        if (conflictNext) {
          conflictNext = false
          rev = 9
          return jsonResponse(412, { error: { code: 'revision_conflict', message: 'ETag mismatch' } })
        }
      }
      return jsonResponse(200, makeAlbumDetail('a1', 'c1', { enabled: true, daily_limit: 12, daily_window_minutes: 60 }, { agent_enabled: false, preset: 'conservative', max_daily_count: 2, min_interval_minutes: 120, max_daily_units: 10000 }, rev), { ETag: `"${rev}"` })
    }
    if (url.startsWith('/manage/api/characters/c2/album')) {
      return jsonResponse(200, makeAlbumDetail('a2', 'c2', { enabled: true, daily_limit: 6, daily_window_minutes: 30 }, { agent_enabled: false, preset: 'standard', max_daily_count: 4, min_interval_minutes: 60, max_daily_units: 20000 }, 3), { ETag: '"3"' })
    }
    throw new Error('Unexpected route: ' + url)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.switchNav('settings')
  await waitUntil(() => app.state.policy.draft && !app.state.policy.loading, 'c1 policy loaded')

  nodes.get('policySharingDailyLimit').value = '27'
  nodes.get('policySharingDailyLimit').oninput()
  nodes.get('policyMaxDailyCount').value = '9'
  nodes.get('policyMaxDailyCount').oninput()

  nodes.get('sharingSaveBtn').onclick()
  await waitUntil(() => !app.state.policy.saving, '412 handled')
  assert.equal(app.state.policy.etag, '"9"', '412 must refresh ETag')
  assert.equal(app.state.policy.draft.sharing_daily_limit, 27, '412 must preserve sharing draft')
  assert.equal(app.state.policy.draft.max_daily_count, 9, '412 must preserve generation draft')
  assert.match(app.state.policy.message, /版本已变化|冲突/)

  // Switching album must NOT leak a1 drafts into a2
  nodes.get('policyAlbumSelect').onchange({ target: { value: 'a2' } })
  await waitUntil(() => app.state.policy.albumId === 'a2' && app.state.policy.draft && !app.state.policy.loading, 'a2 policy loaded')
  assert.equal(app.state.policy.draft.sharing_daily_limit, 6, 'a2 must load its own sharing limit')
  assert.equal(app.state.policy.draft.max_daily_count, 4, 'a2 must load its own generation count')
})

test('R1-01: 412 conflict merges only actually edited fields; unedited fields follow new server baseline in both directions', async () => {
  let rev = 1
  let serverSharing = { enabled: true, daily_limit: 12, daily_window_minutes: 60 }
  let serverGen = { agent_enabled: false, preset: 'conservative', max_daily_count: 2, min_interval_minutes: 120, max_daily_units: 10000 }
  let conflictNext = true
  const writes = []

  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: CHARS })
    if (url === '/manage/api/settings') return baseSettings(true)
    if (url === '/manage/api/legacy-album/probe') return stubLegacy()
    if (url.startsWith('/manage/api/authorization/status')) return jsonResponse(200, baseAuthStatus('a1'))
    if (url.startsWith('/manage/api/characters/c1/album')) {
      if (opts.method === 'PUT') {
        const body = JSON.parse(opts.body)
        writes.push({ ifMatch: opts.headers['If-Match'], body })
        if (conflictNext) {
          conflictNext = false
          rev = 5
          // Simulate external update changing unedited generation limit 2 -> 6 and sharing window 60 -> 90
          serverGen = { ...serverGen, max_daily_count: 6 }
          serverSharing = { ...serverSharing, daily_window_minutes: 90 }
          return jsonResponse(412, { error: { code: 'revision_conflict', message: 'ETag mismatch' } })
        }
        if (body.sharing) serverSharing = { ...serverSharing, ...body.sharing }
        if (body.generation) serverGen = { ...serverGen, ...body.generation }
        rev++
      }
      return jsonResponse(200, makeAlbumDetail('a1', 'c1', serverSharing, serverGen, rev), { ETag: `"${rev}"` })
    }
    throw new Error('Unexpected route: ' + url)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.switchNav('settings')
  await waitUntil(() => app.state.policy.draft && !app.state.policy.loading, 'policy loaded')

  // Only edit sharing_daily_limit -> 25
  nodes.get('policySharingDailyLimit').value = '25'
  nodes.get('policySharingDailyLimit').oninput()
  nodes.get('sharingSaveBtn').onclick()
  await waitUntil(() => !app.state.policy.saving && writes.length === 1, '412 handled')

  assert.equal(writes.length, 1, 'conflict must not auto-resubmit')
  assert.equal(app.state.policy.etag, '"5"')
  // Edited field kept (25); unedited sharing_daily_window_minutes follows new server (90)
  assert.equal(app.state.policy.draft.sharing_daily_limit, 25)
  assert.equal(app.state.policy.draft.sharing_daily_window_minutes, 90)
  // Unedited generation field MUST follow new baseline (6) and stay clean (disabled save)
  assert.equal(app.state.policy.draft.max_daily_count, 6)
  assert.equal(app.state.policy.base.max_daily_count, 6)
  assert.match(nodes.get('view-settings').innerHTML, /id="policySaveBtn" type="button" disabled/)

  // Re-save sharing uses new ETag "5" and keeps new window 90 (not old 60)
  nodes.get('sharingSaveBtn').onclick()
  await waitUntil(() => !app.state.policy.saving && writes.length === 2, 'resave done')
  assert.equal(writes[1].ifMatch, '"5"')
  assert.equal(writes[1].body.sharing.daily_limit, 25)
  assert.equal(writes[1].body.sharing.daily_window_minutes, 90)
})

test('R1-02: PUT success + GET 503 and PUT 412 + GET 503 never claim success or updated baseline, disable stale save, and retry is GET-only', async () => {
  let rev = 1
  let getStatus = 200
  let putMode = 'ok'
  const puts = []
  let gets = 0
  let serverSharing = { enabled: true, daily_limit: 12, daily_window_minutes: 60 }
  let serverGen = { agent_enabled: false, preset: 'conservative', max_daily_count: 2, min_interval_minutes: 120, max_daily_units: 10000 }

  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: CHARS })
    if (url === '/manage/api/settings') return baseSettings(true)
    if (url === '/manage/api/legacy-album/probe') return stubLegacy()
    if (url.startsWith('/manage/api/authorization/status')) return jsonResponse(200, baseAuthStatus('a1'))
    if (url.startsWith('/manage/api/characters/c1/album')) {
      if (opts.method === 'PUT') {
        puts.push({ ifMatch: opts.headers['If-Match'], body: JSON.parse(opts.body) })
        if (putMode === '412') return jsonResponse(412, { error: { code: 'revision_conflict', message: 'conflict' } })
        if (putMode === 'ok') {
          const b = JSON.parse(opts.body)
          if (b.sharing) serverSharing = { ...serverSharing, ...b.sharing }
          if (b.generation) serverGen = { ...serverGen, ...b.generation }
          rev++
          return jsonResponse(200, makeAlbumDetail('a1', 'c1', serverSharing, serverGen, rev), { ETag: `"${rev}"` })
        }
      }
      gets++
      if (getStatus !== 200) return jsonResponse(getStatus, { error: { code: 'unavailable', message: 'service unavailable' } })
      return jsonResponse(200, makeAlbumDetail('a1', 'c1', serverSharing, serverGen, rev), { ETag: `"${rev}"` })
    }
    throw new Error('Unexpected route: ' + url)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.switchNav('settings')
  await waitUntil(() => app.state.policy.draft && !app.state.policy.loading, 'policy loaded')

  // Case A: PUT 200 + GET 503
  nodes.get('policyMaxDailyCount').value = '5'
  nodes.get('policyMaxDailyCount').oninput()
  nodes.get('policySaveBtn').onclick()
  nodes.get('confirmSettingsConfirmBtn').onclick()
  getStatus = 503
  await waitUntil(() => !app.state.policy.saving && puts.length === 1, 'put ok get 503 done')
  assert.doesNotMatch(app.state.policy.message, /策略已保存/, 'must NOT claim saved when GET readback failed')
  assert.match(app.state.policy.message, /未能核实/, 'must tell user readback could not verify')
  assert.equal(app.state.policy.draft.max_daily_count, 5, 'must preserve input')
  assert.equal(app.state.policy.etag, '', 'must invalidate ETag when GET fails so stale save is disabled')

  // Reload retries GET only (no PUT)
  const putsBeforeRetry = puts.length
  const getsBeforeRetry = gets
  getStatus = 200
  nodes.get('policyReloadBtn').onclick()
  await waitUntil(() => !app.state.policy.loading && gets > getsBeforeRetry, 'reload ok')
  assert.equal(puts.length, putsBeforeRetry, 'reload must only send GET')
  assert.equal(app.state.policy.etag, '"2"')
  assert.equal(app.state.policy.base.max_daily_count, 5)
  assert.equal(app.state.policy.message, '', 'a verified reload clears the obsolete warning')

  // Case B: PUT 412 + GET 503
  putMode = '412'
  getStatus = 503
  nodes.get('policySharingDailyLimit').value = '18'
  nodes.get('policySharingDailyLimit').oninput()
  nodes.get('sharingSaveBtn').onclick()
  await waitUntil(() => !app.state.policy.saving && puts.length === 2, 'put 412 get 503 done')
  assert.doesNotMatch(app.state.policy.message, /已更新最新基线/, 'must NOT claim baseline updated when GET failed')
  assert.match(app.state.policy.message, /未能获取最新版本/, 'must report readback failure after 412')
  assert.equal(app.state.policy.etag, '', 'must disable stale save after failed 412 readback')
  assert.equal(app.state.policy.draft.sharing_daily_limit, 18, 'must keep draft')
})

test('R1-03: copyAlbumId reports real clipboard result, disables when unauthorized, clears feedback on album switch', async () => {
  const prevClipboard = Object.getOwnPropertyDescriptor(globalThis.navigator || {}, 'clipboard')
  let authGranted = false
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: CHARS })
    if (url === '/manage/api/settings') return baseSettings(false)
    if (url === '/manage/api/legacy-album/probe') return stubLegacy()
    if (url.startsWith('/manage/api/authorization/status')) {
      const id = new URL(url, 'http://127.0.0.1').searchParams.get('album_id') || 'a1'
      return jsonResponse(200, baseAuthStatus(id, { target: { album_id: id, granted: authGranted, scopes: authGranted ? ['read'] : [] } }))
    }
    if (url.startsWith('/manage/api/sessions/snapshot')) return jsonResponse(200, { ok: true, sessions: [], bindings: [], total: 0, has_more: false })
    if (url.match(/^\/manage\/api\/characters\/c[12]\/album/)) {
      const cid = url.includes('/c2/') ? 'c2' : 'c1'
      const aid = cid === 'c2' ? 'a2' : 'a1'
      return jsonResponse(200, makeAlbumDetail(aid, cid, { enabled: true, daily_limit: 12, daily_window_minutes: 60 }, { agent_enabled: false, preset: 'standard', max_daily_count: 5, min_interval_minutes: 60, max_daily_units: 20000 }), { ETag: '"1"' })
    }
    throw new Error('Unexpected route: ' + url)
  }

  try {
    const { app, nodes, context } = loadConsoleApp({ route })
    await app.bootConsole()
    app.switchNav('access')
    await waitUntil(() => app.state.access.status && !app.state.access.loading, 'access loaded unauthorized')

    // Unauthorized -> copy button must be disabled
    assert.match(nodes.get('view-access').innerHTML, /id="accessCopyAlbumIdBtn"[^>]*disabled/, 'copy button must be disabled when unauthorized')

    // Authorized -> clipboard API unavailable must NOT show 已复制
    authGranted = true
    await app.loadAccessStatus()
    await waitUntil(() => app.state.access.status && app.state.access.status.target.granted && !app.state.access.loading, 'authorized')
    context.navigator = {}
    await nodes.get('accessCopyAlbumIdBtn').onclick()
    assert.doesNotMatch(app.state.access.copyMessage, /已复制/, 'unavailable clipboard must NOT show 已复制')
    assert.match(app.state.access.copyMessage, /手动/, 'unavailable clipboard must prompt manual copy')

    // Clipboard reject must NOT show 已复制
    context.navigator = { clipboard: { writeText: async () => { throw new Error('denied') } } }
    await nodes.get('accessCopyAlbumIdBtn').onclick()
    assert.doesNotMatch(app.state.access.copyMessage, /已复制/, 'rejected clipboard must NOT show 已复制')
    assert.match(app.state.access.copyMessage, /手动/, 'rejected clipboard must prompt manual copy')

    // Clipboard success -> shows 已复制
    let copied = ''
    context.navigator = { clipboard: { writeText: async (text) => { copied = text } } }
    await nodes.get('accessCopyAlbumIdBtn').onclick()
    assert.equal(copied, 'a1')
    assert.match(app.state.access.copyMessage, /已复制/)

    // Switching album clears old copy feedback
    nodes.get('accessAlbumSelect').onchange({ target: { value: 'a2' } })
    assert.equal(app.state.access.copyMessage, '', 'switching album must clear copy feedback')
  } finally {
    if (prevClipboard) Object.defineProperty(globalThis.navigator, 'clipboard', prevClipboard)
  }
})

test('R1-04: access top bidirectional sharing toggle saves only sharing.enabled, prevents double submit, works without Key, preserves settings drafts', async () => {
  let rev = 1
  let serverSharing = { enabled: true, daily_limit: 12, daily_window_minutes: 60 }
  let serverGen = { agent_enabled: false, preset: 'conservative', max_daily_count: 2, min_interval_minutes: 120, max_daily_units: 10000 }
  const puts = []
  let resolvePut

  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: CHARS })
    if (url === '/manage/api/settings') return baseSettings(false)
    if (url === '/manage/api/legacy-album/probe') return stubLegacy()
    if (url.startsWith('/manage/api/authorization/status')) return jsonResponse(200, baseAuthStatus('a1'))
    if (url.startsWith('/manage/api/sessions/snapshot')) return jsonResponse(200, { ok: true, sessions: [], bindings: [], total: 0, has_more: false })
    if (url.startsWith('/manage/api/characters/c1/album')) {
      if (opts.method === 'PUT') {
        puts.push({ ifMatch: opts.headers['If-Match'], body: JSON.parse(opts.body) })
        return new Promise((res) => { resolvePut = res })
      }
      return jsonResponse(200, makeAlbumDetail('a1', 'c1', serverSharing, serverGen, rev), { ETag: `"${rev}"` })
    }
    throw new Error('Unexpected route: ' + url)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.switchNav('settings')
  await waitUntil(() => app.state.policy.draft && !app.state.policy.loading, 'settings loaded')
  // Create unsaved drafts on both frequency and generation
  nodes.get('policySharingDailyLimit').value = '30'
  nodes.get('policySharingDailyLimit').oninput()
  nodes.get('policyMaxDailyCount').value = '7'
  nodes.get('policyMaxDailyCount').oninput()

  app.switchNav('access')
  await waitUntil(() => app.state.access.status && !app.state.access.loading, 'access loaded')
  assert.ok(nodes.get('view-access').innerHTML.includes('id="accessSharingToggle"'), 'top bidirectional sharing toggle must exist')
  assert.equal(puts.length, 0, 'switching pages must not write')

  // Double toggle submits only once with { sharing: { enabled: false } }
  nodes.get('accessSharingToggle').onchange({ target: { checked: false } })
  nodes.get('accessSharingToggle').onchange({ target: { checked: false } })
  assert.equal(puts.length, 1, 'in-flight toggle must dedupe double click')
  assert.deepEqual(puts[0], { ifMatch: '"1"', body: { sharing: { enabled: false } } })

  serverSharing = { ...serverSharing, enabled: false }
  rev = 2
  resolvePut(jsonResponse(200, makeAlbumDetail('a1', 'c1', serverSharing, serverGen, rev), { ETag: '"2"' }))
  await waitUntil(() => !app.state.policy.saving, 'toggle finished')

  assert.equal(app.state.policy.etag, '"2"', 'settings etag synced')
  assert.equal(app.state.policy.base.sharing_enabled, false, 'settings base synced')
  // Unsaved frequency & generation drafts MUST survive!
  assert.equal(app.state.policy.draft.sharing_daily_limit, 30)
  assert.equal(app.state.policy.draft.max_daily_count, 7)
})

test('S3 reload merges edits made during GET and blocks writes until it completes', async () => {
  const { app, nodes, remote } = await sharingFixture()
  const limit = () => nodes.get('policySharingDailyLimit')
  limit().value = '25'
  limit().oninput()
  let resume
  remote.delay = new Promise(resolve => { resume = resolve })
  nodes.get('policyReloadBtn').onclick()
  assert.ok(app.state.policy.loading)
  limit().value = '37'
  limit().oninput()
  assert.equal(nodes.get('sharingSaveBtn').disabled, true)
  remote.rev++
  resume()
  await waitUntil(() => !app.state.policy.loading, 'reload complete')
  assert.equal(app.state.policy.draft.sharing_daily_limit, 37)
  assert.equal(app.state.policy.base.sharing_daily_limit, 12)
  assert.equal(app.state.policy.etag, '"2"')
})

async function sharingFixture() {
  const remote = { rev: 1, gets: 0, puts: [], enabled: true }
  const harness = loadConsoleApp({ route: async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: CHARS })
    if (url === '/manage/api/settings') return baseSettings()
    if (url === '/manage/api/legacy-album/probe') return stubLegacy()
    if (url.startsWith('/manage/api/authorization/status')) return jsonResponse(200, baseAuthStatus())
    if (url.startsWith('/manage/api/sessions/snapshot')) return jsonResponse(200, { ok: true, sessions: [], bindings: [], total: 0 })
    if (!url.startsWith('/manage/api/characters/c1/album')) throw new Error(url)
    if (opts.method === 'PUT') {
      remote.puts.push(opts.headers['If-Match'])
      return jsonResponse(remote.status, { data: {} })
    }
    remote.gets++
    await remote.delay
    if (remote.fail) return jsonResponse(503, { error: { code: 'core_management_unavailable' } })
    const sharing = { enabled: remote.enabled, daily_limit: 12, daily_window_minutes: 60 }
    return jsonResponse(200, makeAlbumDetail(remote.target || 'a1', 'c1', sharing, {}, remote.rev), { ETag: '"' + remote.rev + '"' })
  } })
  await harness.app.bootConsole()
  harness.app.switchNav('settings')
  await waitUntil(() => harness.app.state.policy.draft && !harness.app.state.policy.loading, 'loaded')
  return { ...harness, remote }
}

for (const status of [412, 200]) {
  test('S3 sharing PUT ' + status + ' with failed verification locks writes until GET-only recovery', async () => {
    const { app, nodes, remote } = await sharingFixture()
    nodes.get('policySharingDailyLimit').value = '27'
    nodes.get('policySharingDailyLimit').oninput()
    app.switchNav('access')
    await waitUntil(() => app.state.access.status && !app.state.access.loading, 'access')
    remote.status = status
    remote.fail = true
    const before = remote.gets
    const toggle = () => nodes.get('accessSharingToggle').onchange({ target: { checked: false } })
    await toggle()
    assert.equal(remote.gets, before + 1)
    assert.equal(app.state.policy.etag, '')
    assert.equal(app.state.albums[0].etag, '')
    assert.equal(app.state.policy.base.sharing_enabled, true)
    assert.match(nodes.get('toast').textContent, /重新读取/)
    assert.match(nodes.get('view-access').innerHTML, /id="accessSharingToggle"[^>]*disabled/)
    await toggle()
    remote.fail = false
    remote.rev++
    remote.enabled = false
    remote.target = 'a2'
    await nodes.get('accessSharingRetryBtn').onclick()
    assert.equal(app.state.albums[0].etag, '')
    remote.target = 'a1'
    await nodes.get('accessSharingRetryBtn').onclick()
    assert.deepEqual(remote.puts, ['"1"'])
    assert.equal(remote.gets, before + 3)
    assert.equal(app.state.policy.etag, '"2"')
    assert.equal(app.state.policy.base.sharing_enabled, false)
    assert.equal(app.state.policy.draft.sharing_daily_limit, 27)
    assert.doesNotMatch(nodes.get('view-access').innerHTML, /id="accessSharingRetryBtn"/)
  })
}

test('S3 sharing restores keyboard focus after redraw and respects a later focus change', async () => {
  const { app, nodes, document, remote } = await sharingFixture()
  app.switchNav('access')
  await waitUntil(() => app.state.access.status && !app.state.access.loading, 'access')
  const toggle = nodes.get('accessSharingToggle')
  const select = nodes.get('accessAlbumSelect')
  const focused = []
  toggle.focus = () => focused.push(toggle.id)
  select.focus = () => focused.push(select.id)
  document.activeElement = toggle
  remote.status = 200
  remote.enabled = false
  remote.rev++
  await toggle.onchange({ target: { checked: false } })
  assert.deepEqual(focused, [toggle.id])
  remote.enabled = true
  remote.rev++
  const pending = toggle.onchange({ target: { checked: true } })
  document.activeElement = select
  await pending
  assert.deepEqual(focused, [toggle.id, select.id])
})

test('V12-021: access tier panel defaults collapsed with top-bar summary, toggles on click, auto-expands on pending/error/anomaly, and deduplicates already_granted hint', async () => {
  let authPayload = baseAuthStatus('a1', {
    action: 'already_granted',
    can_confirm: false,
    message: '当前相册已经拥有所选权限，无需重复保存。',
    operation: { id: 'op1', in_flight: false, result_known: true, updated_at: '2026-12-21T12:00:00Z', message: '已完成授权' },
  })
  let failAuth = false
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: CHARS })
    if (url === '/manage/api/settings') return baseSettings(false)
    if (url === '/manage/api/legacy-album/probe') return stubLegacy()
    if (url.startsWith('/manage/api/authorization/status')) {
      if (failAuth) return jsonResponse(503, { error: { code: 'host_unavailable', message: '无法连接 DSH' } })
      return jsonResponse(200, authPayload)
    }
    if (url.startsWith('/manage/api/sessions/snapshot')) {
      return jsonResponse(200, { ok: true, limit: 5, total: 0, has_more: false, sessions: [], bindings: [] })
    }
    if (url.match(/^\/manage\/api\/characters\/c[12]\/album/)) {
      const cid = url.includes('/c2/') ? 'c2' : 'c1'
      const aid = cid === 'c2' ? 'a2' : 'a1'
      return jsonResponse(200, makeAlbumDetail(aid, cid, { enabled: true, daily_limit: 12, daily_window_minutes: 60 }, { agent_enabled: false, preset: 'standard', max_daily_count: 5, min_interval_minutes: 60, max_daily_units: 20000 }), { ETag: '"1"' })
    }
    throw new Error('Unexpected route: ' + url)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.switchNav('access')
  await waitUntil(() => app.state.access.status && !app.state.access.loading, 'access loaded')

  // 1. Default collapsed with compact top-bar summary and aria-expanded="false"
  let html = nodes.get('view-access').innerHTML
  assert.ok(html.includes('id="accessCurrentTierSummary"'), 'top bar must show current tier summary')
  assert.ok(html.includes('查看并分享照片'), 'top bar must show current granted tier label')
  assert.ok(html.includes('id="accessToggleTierBtn" type="button" aria-expanded="false"'), 'toggle button must start collapsed')
  assert.ok(html.includes('id="accessAuthPanel" hidden'), 'tier panel must be hidden by default')

  // 2. Single deduplicated hint for already_granted and compact op strip
  const duplicateMatches = html.match(/无需重复保存/g) || []
  assert.equal(duplicateMatches.length, 1, 'already_granted hint must appear only once')
  assert.ok(html.includes('class="access-op-strip"'), 'last operation must use compact strip')

  // 3. Click toggle button expands, second click collapses
  nodes.get('accessToggleTierBtn').onclick()
  html = nodes.get('view-access').innerHTML
  assert.ok(html.includes('id="accessToggleTierBtn" type="button" aria-expanded="true"'), 'toggle expands panel')
  assert.ok(!html.includes('id="accessAuthPanel" hidden'), 'expanded panel removes hidden')
  nodes.get('accessToggleTierBtn').onclick()
  html = nodes.get('view-access').innerHTML
  assert.ok(html.includes('id="accessAuthPanel" hidden'), 'second click collapses panel')

  // 4. Pending operation auto-expands panel
  authPayload = baseAuthStatus('a1', {
    action: 'wait_pending',
    can_confirm: false,
    operation: { id: 'op2', in_flight: true, result_known: false, message: '等待确认' },
  })
  await nodes.get('accessRefreshBtn').onclick()
  await waitUntil(() => !app.state.access.loading, 'pending refresh done')
  html = nodes.get('view-access').innerHTML
  assert.ok(html.includes('id="accessToggleTierBtn" type="button" aria-expanded="true"'), 'pending op must auto-expand panel')
  assert.ok(!html.includes('id="accessAuthPanel" hidden'), 'pending op panel must be visible')

  // 5. Status read error auto-expands panel
  authPayload = baseAuthStatus('a1')
  await nodes.get('accessRefreshBtn').onclick()
  await waitUntil(() => !app.state.access.loading, 'recovered refresh done')
  assert.ok(nodes.get('view-access').innerHTML.includes('id="accessAuthPanel" hidden'), 'normal status returns to collapsed')

  failAuth = true
  await nodes.get('accessRefreshBtn').onclick()
  await waitUntil(() => !app.state.access.loading, 'failed refresh done')
  html = nodes.get('view-access').innerHTML
  assert.ok(html.includes('id="accessToggleTierBtn" type="button" aria-expanded="true"'), 'status error must auto-expand panel')
  assert.ok(!html.includes('id="accessAuthPanel" hidden'), 'status error panel must be visible')
})

test('POLISH-01 2.3: studio toolbar badge reflects single-image 404 partial_missing honestly', async () => {
  const route = async (url) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-local', pending: null, characters: CHARS })
    if (url === '/manage/api/settings') return jsonResponse(200, { ok: true, api_key: { configured: false, source: 'none', masked: '' }, reference_pack: { ready: true, missing_dirs: [] }, directories: {} })
    if (url === '/manage/api/legacy-album/probe') return stubLegacy()
    if (url.startsWith('/manage/api/authorization/status')) return jsonResponse(200, baseAuthStatus('a1'))
    if (url.match(/^\/manage\/api\/characters\/c[12]\/album/)) {
      const cid = url.includes('/c2/') ? 'c2' : 'c1'
      const aid = cid === 'c2' ? 'a2' : 'a1'
      return jsonResponse(200, makeAlbumDetail(aid, cid, { enabled: true, daily_limit: 12, daily_window_minutes: 60 }, { agent_enabled: false, preset: 'standard', max_daily_count: 5, min_interval_minutes: 60, max_daily_units: 20000 }), { ETag: '"1"' })
    }
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.system.refpack = { status: 'ready', references_ready: true }
  app.renderStudio()
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('高清参考包已就绪'))

  // Simulate single-image 404 fallback propagating to console state
  app.state.system.refpack = { status: 'ready', references_ready: false, partial_missing: true }
  app.renderStudio()
  const toolbarHtml = nodes.get('studioToolbarHost').innerHTML
  assert.ok(toolbarHtml.includes('高清原图缺失，已回退预览'), 'toolbar must report partial missing honestly: ' + toolbarHtml)
  assert.ok(!toolbarHtml.includes('高清参考包已就绪'), 'toolbar must not claim HD ready after 404 fallback')

  // Re-verifying / re-downloading HD pack clears partial_missing and restores ready badge
  app.state.system.refpack = { status: 'ready', references_ready: true }
  app.renderStudio()
  const recoveredHtml = nodes.get('studioToolbarHost').innerHTML
  assert.ok(recoveredHtml.includes('高清参考包已就绪'), 'toolbar must recover HD ready badge after re-verify')
  assert.ok(!recoveredHtml.includes('高清原图缺失'), 'toolbar must clear partial missing notice after re-verify')
})
