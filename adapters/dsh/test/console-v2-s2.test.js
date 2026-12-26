// V12-CV2-S2: Character management, minimal album creation recovery,
// legacy import preview, dual-purpose R09 pagination & filtering tests.
import assert from 'node:assert/strict'
import test from 'node:test'
import { jsonResponse, loadConsoleApp } from './ux01-console-harness.js'

function stubBase(url, opts = {}) {
  if (url === '/manage/api/settings') {
    return jsonResponse(200, {
      ok: true,
      api_key: { configured: false, source: 'none', masked: '' },
      reference_pack: { ready: false, missing_dirs: [] },
      directories: {},
    })
  }
  if (url === '/manage/api/legacy-album/probe') {
    return jsonResponse(200, { ok: true, available: false, has_importable: false, plans: [] })
  }
  if (url.startsWith('/manage/api/authorization/status')) {
    const parsed = new URL(url, 'http://127.0.0.1')
    const albumID = parsed.searchParams.get('album_id') || ''
    return jsonResponse(200, {
      ok: true,
      album_id: albumID,
      host_state: 'unbound',
      action: 'create_link',
      can_confirm: false,
      target: { album_id: albumID, granted: false, scopes: [] },
    })
  }
  const albumGet = url.match(/^\/manage\/api\/characters\/([^/]+)\/album(\?|$)/)
  if (albumGet && (opts.method || 'GET') === 'GET') {
    const cid = decodeURIComponent(albumGet[1])
    return jsonResponse(200, {
      data: {
        character_id: cid,
        album_id: 'alb_' + cid,
        mode: 'standalone',
        timezone: 'Asia/Shanghai',
        revision: 1,
        configured: {},
        effective: {},
        presets: [],
      },
    }, { ETag: '"1"' })
  }
  return null
}

function deferred() {
  let resolve, reject
  const promise = new Promise((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

test('S2-01: same-name characters stay distinct, albumless chars show continue-album (not empty library), upstream read state preserved', async () => {
  const chars = [
    { character_id: 'c_same_1', display_name: '阿渔', album_id: 'alb_1', mode: 'upstream', timezone: 'Asia/Shanghai', album_revision: 2 },
    { character_id: 'c_same_2', display_name: '阿渔', album_id: '', mode: '', timezone: '' },
    { character_id: 'c_no_alb', display_name: '小满', album_id: '', mode: '', timezone: '' },
  ]
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url.endsWith('/photos/search')) return jsonResponse(200, { data: { match: 'exact', items: [], visible_count: 0, next_cursor: '' } })
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  const html = nodes.get('view-albums').innerHTML
  assert.ok(html.includes('data-open-album="alb_1"'), 'built album card uses album_id')
  assert.ok(html.includes('data-continue-character="c_same_2"'), 'same-name albumless char stays separate card')
  assert.ok(html.includes('data-continue-character="c_no_alb"'), 'second albumless char card rendered')
  assert.ok(html.includes('继续建册'), 'albumless char card offers continue album action')
  assert.ok(html.includes('同步已有角色') || html.includes('upstream'), 'upstream mode read state preserved')
  assert.ok(!html.includes('id="legacyAlbumBanner"'), 'home page must not show persistent legacy banner')
})

test('S2-01: albumless-only state is distinct from empty library', async () => {
  const chars = [{ character_id: 'c_only', display_name: '只有档案', album_id: '' }]
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  const html = nodes.get('view-albums').innerHTML
  assert.ok(!html.includes('还没有任何角色相册') || html.includes('继续建册'), 'albumless-only must show continue-album entry')
  assert.ok(html.includes('data-continue-character="c_only"'))
})

test('S2-02: R02 succeeds then R03 fails -> retry preserves character_id, original idempotency key & original timezone body (no duplicate R02)', async () => {
  const chars = []
  const charPosts = []
  const albumPuts = []
  let failPutOnce = true
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url === '/manage/api/characters' && opts.method === 'POST') {
      charPosts.push({ key: opts.headers['Idempotency-Key'], body: JSON.parse(opts.body) })
      const ch = { character_id: 'c_new_1', display_name: '星澜', album_id: '' }
      chars.push(ch)
      return jsonResponse(201, { data: ch })
    }
    if (url === '/manage/api/characters/c_new_1/album' && opts.method === 'PUT') {
      albumPuts.push({ key: opts.headers['Idempotency-Key'], body: JSON.parse(opts.body), raw: opts.body })
      if (failPutOnce) {
        failPutOnce = false
        return jsonResponse(503, { error: { code: 'core_management_unavailable', retryable: true } })
      }
      chars[0].album_id = 'alb_new_1'
      chars[0].mode = 'standalone'
      chars[0].timezone = 'Asia/Shanghai'
      return jsonResponse(201, { data: { character_id: 'c_new_1', album_id: 'alb_new_1', mode: 'standalone', timezone: 'Asia/Shanghai', revision: 1 } })
    }
    if (url.endsWith('/photos/search')) return jsonResponse(200, { data: { match: 'exact', items: [], visible_count: 0, next_cursor: '' } })
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.system.tzSessionOverride = { mode: 'manual', timezone: 'Asia/Shanghai' }
  app.openCreateAlbumModal()
  app.state.create.name = '星澜'

  // First submit: R02 succeeds, R03 fails.
  await app.submitCreateAlbum()
  assert.equal(charPosts.length, 1, 'R02 called once')
  assert.equal(albumPuts.length, 1, 'R03 attempted once')
  assert.equal(app.state.create.existing, 'c_new_1', 'must remember created character_id after R02 succeeds')
  assert.ok(app.state.create.error, 'R03 failure surfaced')

  // Simulate user changing timezone preference before retrying R03.
  app.state.system.tzSessionOverride = { mode: 'manual', timezone: 'Europe/Berlin' }
  await app.submitCreateAlbum()
  assert.equal(charPosts.length, 1, 'retry must NOT send duplicate R02')
  assert.equal(albumPuts.length, 2, 'retry sends R03')
  assert.equal(albumPuts[1].key, albumPuts[0].key, 'retry must reuse original R03 Idempotency-Key')
  assert.deepEqual(albumPuts[1].body, albumPuts[0].body, 'retry must reuse original R03 body despite timezone change')
  assert.equal(albumPuts[1].body.timezone, 'Asia/Shanghai')
  assert.equal(albumPuts[1].body.mode, 'standalone')
})

test('S2-03: dual-purpose R09 pagination merges daily (31) + try_on (6), deduplicates version_id, isolates partial failure', async () => {
  const chars = [{ character_id: 'c1', display_name: '阿渔', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai' }]
  const dailyAll = Array.from({ length: 31 }, (_, i) => ({ photo_id: 'pd_' + i, version_id: 'vd_' + i, visual_summary: '日常' + i, history: i % 2 === 0 ? 'shared' : 'unshared', revision: 1 }))
  const tryOnAll = Array.from({ length: 6 }, (_, i) => ({ photo_id: 'pt_' + i, version_id: i === 0 ? 'vd_0' : 'vt_' + i, visual_summary: '试穿' + i, history: 'unshared', revision: 1 }))
  let failTryOn = false
  const reqs = []
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url === '/manage/api/albums/a1/photos/search' && opts.method === 'POST') {
      const body = JSON.parse(opts.body)
      reqs.push(body)
      assert.ok(body.limit >= 1 && body.limit <= 10, 'R09 limit must be <= 10')
      if (body.purpose === 'try_on' && failTryOn) {
        return jsonResponse(503, { error: { code: 'core_management_unavailable' } })
      }
      const src = body.purpose === 'try_on' ? tryOnAll : dailyAll
      const start = Number(body.cursor || 0)
      const end = Math.min(start + body.limit, src.length)
      return jsonResponse(200, {
        data: {
          match: 'exact',
          items: src.slice(start, end),
          visible_count: 37,
          next_cursor: end < src.length ? String(end) : '',
        },
      })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app } = loadConsoleApp({ route })
  await app.bootConsole()
  const alb = app.state.albums[0]
  assert.ok(reqs.some((r) => r.purpose === 'daily'), 'queries daily')
  assert.ok(reqs.some((r) => r.purpose === 'try_on'), 'queries try_on')
  // 31 daily + 6 try_on with 1 duplicate version_id (vd_0) => 36 unique merged
  assert.equal(alb.photos.length, 36, 'all view merges daily+try_on deduplicated by version_id')
  assert.equal(alb.dailyPhotos.length, 31)
  assert.equal(alb.tryOnPhotos.length, 6)

  // Single-lane failure retains the healthy lane and records error on the failed lane.
  failTryOn = true
  await app.searchAlbumPhotos(alb, { purpose: 'all' })
  assert.equal(alb.dailyPhotos.length, 31, 'daily lane preserved on try_on failure')
  assert.ok(alb.tryOnError, 'try_on lane error recorded')
})

test('S2-04: server-side history, scene_tag, view, keywords filters and stale response isolation', async () => {
  const chars = [{ character_id: 'c1', display_name: '阿渔', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai' }]
  const seen = []
  let slowFirst = deferred()
  let slowArmed = false
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url === '/manage/api/albums/a1/photos/search' && opts.method === 'POST') {
      const body = JSON.parse(opts.body)
      seen.push(body)
      if (slowArmed && body.history === 'shared') {
        slowArmed = false
        return slowFirst.promise
      }
      const id = body.must?.scene_tag === 'kitchen' ? 'v_kitchen' : 'v_default'
      return jsonResponse(200, {
        data: { match: 'exact', items: [{ photo_id: 'p1', version_id: id, visual_summary: id, history: body.history || 'unshared', revision: 1 }], visible_count: 20, next_cursor: '' },
      })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app } = loadConsoleApp({ route })
  await app.bootConsole()
  const alb = app.state.albums[0]
  await app.searchAlbumPhotos(alb, { purpose: 'daily', history: 'unshared', sceneTag: 'kitchen', view: 'selfie', keyword: '早安 咖啡' })
  const last = seen.at(-1)
  assert.equal(last.history, 'unshared')
  assert.equal(last.must.scene_tag, 'kitchen')
  assert.equal(last.must.view, 'selfie')
  assert.deepEqual(last.must.keywords, ['早安', '咖啡'])

  // Stale response isolation: slow 'shared' query resolves AFTER newer 'unshared' query.
  slowArmed = true
  const pSlow = app.searchAlbumPhotos(alb, { purpose: 'daily', history: 'shared', sceneTag: '' })
  const pFast = app.searchAlbumPhotos(alb, { purpose: 'daily', history: 'unshared', sceneTag: 'kitchen' })
  await pFast
  slowFirst.resolve(jsonResponse(200, {
    data: { match: 'exact', items: [{ photo_id: 'p_stale', version_id: 'v_stale', visual_summary: 'stale', history: 'shared', revision: 1 }], visible_count: 20, next_cursor: '' },
  }))
  await pSlow
  assert.equal(alb.dailyPhotos[0].version_id, 'v_kitchen', 'late stale response must not overwrite newer filter result')
})

test('S2-05: legacy import modal shows real counts without fake incremental claims and blocks apply when blockers/state_error exist', async () => {
  const probe = {
    ok: true,
    available: true,
    has_importable: true,
    characters: ['old_a'],
    plans: [{ source_character: 'old_a', display_name: '旧角色A', entry_count: 10, daily_ready: 5, try_on_ready: 2, pending: 1, excluded: 1, rejected: 0, conflict: 1 }],
  }
  let applyCalls = 0
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: [] })
    if (url === '/manage/api/legacy-album/probe') return jsonResponse(200, probe)
    if (url === '/manage/api/legacy-album/apply') {
      applyCalls++
      return jsonResponse(200, { ok: true, result: { complete: true, created: 1 } })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  // V12-041-A: home page hides persistent banner and temporarily hides old import role button.
  const home = nodes.get('view-albums').innerHTML
  assert.ok(!home.includes('id="legacyAlbumBanner"'), 'no persistent legacy banner')
  assert.ok(!home.includes('id="openImportRoleBtn"'), 'old import role button hidden until 041-C/D')

  app.state.legacy.preview = {
    selected_character: 'old_a',
    plan: probe.plans[0],
    target: { album_id: 'alb_x', blockers: ['active_grant_exists:secret'] },
    state_error: 'state_corrupt',
    can_apply: false,
    notes: ['原图不会被改动'],
  }
  app.renderLegacyModal()
  const html = nodes.get('legacyImportBody').innerHTML
  assert.ok(html.includes('10'), 'shows entry_count')
  assert.ok(html.includes('5'), 'shows daily_ready')
  assert.ok(html.includes('2'), 'shows try_on_ready')
  assert.ok(!/可新增\s*\d+/.test(html), 'must not fabricate incremental new-photo count')
  assert.equal(nodes.get('legacyImportConfirmBtn').disabled, true, 'confirm disabled when blocked or state_error')
  assert.equal(applyCalls, 0, 'preview never triggers apply')
})

test('S2-05: cancelling legacy preview ignores late response', async () => {
  const probe = {
    ok: true,
    available: true,
    has_importable: true,
    characters: ['old_a'],
    plans: [{ source_character: 'old_a', display_name: '旧角色A', entry_count: 3, daily_ready: 3, try_on_ready: 0, pending: 0, excluded: 0, rejected: 0, conflict: 0 }],
  }
  const late = deferred()
  const route = async (url) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: [] })
    if (url === '/manage/api/legacy-album/probe') return jsonResponse(200, probe)
    if (url.startsWith('/manage/api/legacy-album/preview')) return late.promise
    const stub = stubBase(url)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.legacy.probe = probe
  const p = app.openLegacyPreview()
  app.cancelLegacyPreview()
  late.resolve(jsonResponse(200, { ok: true, preview: { selected_character: 'old_a', can_apply: true, plan: probe.plans[0], target: { blockers: [] }, notes: [] } }))
  await p
  assert.equal(app.state.legacy.preview, null, 'late preview after cancel must not populate state')
  assert.equal(nodes.get('legacyImportConfirmBtn').disabled, true)
})

test('S2-06: copy album id never leaks value in toast, and detail actions preselect target without auto-grant', async () => {
  const chars = [{ character_id: 'c1', display_name: '阿渔', album_id: 'alb_secret_99', mode: 'standalone', timezone: 'Asia/Shanghai' }]
  const writes = []
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url.endsWith('/photos/search')) return jsonResponse(200, { data: { match: 'exact', items: [], visible_count: 0, next_cursor: '' } })
    if (url.includes('/authorization/confirm') || (opts.method === 'PUT' && url.includes('/album'))) {
      writes.push(url)
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes, context } = loadConsoleApp({ route })
  await app.bootConsole()
  let copied = ''
  context.navigator = { clipboard: { writeText: async (txt) => { copied = txt } } }
  await app.copyAlbumId(app.state.albums[0])
  assert.equal(copied, 'alb_secret_99')
  assert.ok(!nodes.get('toast').textContent.includes('alb_secret_99'), 'toast must not leak album_id value')

  // Failure path reports error honestly.
  context.navigator = { clipboard: { writeText: async () => { throw new Error('denied') } } }
  await app.copyAlbumId(app.state.albums[0])
  assert.ok(nodes.get('toast').textContent.includes('无法复制'), 'clipboard failure reported honestly')

  // Navigating to access preselects album with zero writes.
  app.state.selectedAlbumId = 'alb_secret_99'
  app.state.albumDetailOpen = true
  app.renderAll()
  nodes.get('detailGoAccessBtn').onclick()
  assert.equal(app.state.access.albumId, 'alb_secret_99')
  assert.equal(writes.length, 0, 'detail jump must not auto-authorize or write')
})

// ---------------------------------------------------------------------------
// V12-CV2-S2 返修 1 回归测试（R1-01 ~ R1-04）
// ---------------------------------------------------------------------------

test('R1-01: legacy import success invalidates preview and prevents duplicate apply via click or direct call', async () => {
  const probe = {
    ok: true,
    available: true,
    has_importable: true,
    characters: ['old_a'],
    plans: [{ source_character: 'old_a', display_name: '旧角色A', entry_count: 2, daily_ready: 1, try_on_ready: 1, pending: 0, excluded: 0, rejected: 0, conflict: 0 }],
  }
  const previewPayload = {
    selected_character: 'old_a',
    can_apply: true,
    state_error: '',
    plan: probe.plans[0],
    target: { blockers: [] },
    notes: ['原图不会被改动'],
  }
  let applyCalls = 0
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: [] })
    if (url === '/manage/api/legacy-album/probe') return jsonResponse(200, probe)
    if (url.startsWith('/manage/api/legacy-album/preview')) return jsonResponse(200, { ok: true, preview: previewPayload })
    if (url === '/manage/api/legacy-album/apply' && opts.method === 'POST') {
      applyCalls++
      return jsonResponse(200, { ok: true, result: { complete: true, created: 2, reused: 0, replayed: 0, skipped: 0, failed: 0, conflict: 0, pending: 0 } })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.legacy.probe = probe
  app.bindStaticEvents()
  await app.openLegacyPreview()
  assert.equal(nodes.get('legacyImportConfirmBtn').disabled, false, 'confirm enabled for valid preview')

  await nodes.get('legacyImportConfirmBtn').click()
  assert.equal(applyCalls, 1, 'first apply sends exactly 1 POST')
  assert.ok(nodes.get('legacyImportBody').innerHTML.includes('全部完成'), 'result preserved in modal')
  assert.equal(nodes.get('legacyImportConfirmBtn').disabled, true, 'confirm button must be disabled after success')

  // Repeated render must NOT re-enable the consumed preview.
  app.renderLegacyModal()
  assert.equal(nodes.get('legacyImportConfirmBtn').disabled, true, 're-render must not re-enable consumed preview')

  // Repeated click and direct call must NOT trigger a second POST.
  await nodes.get('legacyImportConfirmBtn').click()
  await app.applyLegacyImport()
  assert.equal(applyCalls, 1, 'apply POST count must remain 1 after repeated click/call')

  // Re-previewing explicitly re-enables confirm for a fresh preview.
  await app.openLegacyPreview()
  assert.equal(nodes.get('legacyImportConfirmBtn').disabled, false, 'fresh preview re-enables confirm')
})

test('R1-02: R02 succeeds then R03 returns 503 -> home list updates immediately without reload and continues same character', async () => {
  const chars = [
    { character_id: 'c_existing_same', display_name: '阿渔', album_id: 'alb_existing_same', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
  ]
  const charPosts = []
  const albumPuts = []
  let failPutOnce = true
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url === '/manage/api/characters' && opts.method === 'POST') {
      charPosts.push({ key: opts.headers['Idempotency-Key'], body: JSON.parse(opts.body) })
      const ch = { character_id: 'c_new_same', display_name: '阿渔', album_id: '' }
      chars.push(ch)
      return jsonResponse(201, { data: ch })
    }
    if (url === '/manage/api/characters/c_new_same/album' && opts.method === 'PUT') {
      albumPuts.push({ key: opts.headers['Idempotency-Key'], body: JSON.parse(opts.body) })
      if (failPutOnce) {
        failPutOnce = false
        return jsonResponse(503, { error: { code: 'core_management_unavailable', retryable: true } })
      }
      const target = chars.find((c) => c.character_id === 'c_new_same')
      target.album_id = 'alb_new_same'
      target.mode = 'standalone'
      target.timezone = 'Asia/Shanghai'
      return jsonResponse(201, { data: { character_id: 'c_new_same', album_id: 'alb_new_same', mode: 'standalone', timezone: 'Asia/Shanghai', revision: 1 } })
    }
    if (url.endsWith('/photos/search')) return jsonResponse(200, { data: { match: 'exact', items: [], visible_count: 0, next_cursor: '' } })
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.bindStaticEvents()
  app.state.system.tzSessionOverride = { mode: 'manual', timezone: 'Asia/Shanghai' }
  app.openCreateAlbumModal()
  app.state.create.name = '阿渔'

  // R02 succeeds, R03 returns 503.
  await app.submitCreateAlbum()
  assert.equal(charPosts.length, 1)
  assert.equal(albumPuts.length, 1)

  // Close modal WITHOUT manually refreshing page.
  nodes.get('createAlbumCloseBtn').click()
  const homeHtml = nodes.get('view-albums').innerHTML
  assert.ok(homeHtml.includes('data-continue-character="c_new_same"'), 'albumless newly created char must appear immediately on home list')
  assert.ok(homeHtml.includes('继续建册'), 'continue-album button must appear immediately on home list')
  assert.ok(homeHtml.includes('data-open-album="alb_existing_same"'), 'existing same-name char remains separate')

  // Simulate reopening from the albumless char card after timezone preference changes.
  app.state.system.tzSessionOverride = { mode: 'manual', timezone: 'America/New_York' }
  app.openCreateAlbumModal({ characterId: 'c_new_same', displayName: '阿渔' })
  await app.submitCreateAlbum()
  assert.equal(charPosts.length, 1, 'continuing from home list must NOT repeat R02')
  assert.equal(albumPuts.length, 2, 'R03 retried once')
  assert.equal(albumPuts[1].key, albumPuts[0].key, 'R03 retry reuses original Idempotency-Key')
  assert.deepEqual(albumPuts[1].body, albumPuts[0].body, 'R03 retry reuses original request body despite timezone change')
})

test('R1-02: abnormal pending response (missing pending field) blocks subsequent writes', async () => {
  const chars = []
  let charPosts = 0
  let badMe = false
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') {
      if (badMe) return jsonResponse(200, { ok: true, space_id: 'space-a', characters: chars })
      return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    }
    if (url === '/manage/api/characters' && opts.method === 'POST') {
      charPosts++
      const ch = { character_id: 'c_p1', display_name: '测试', album_id: '' }
      chars.push(ch)
      return jsonResponse(201, { data: ch })
    }
    if (url === '/manage/api/characters/c_p1/album' && opts.method === 'PUT') {
      badMe = true
      return jsonResponse(503, { error: { code: 'core_management_unavailable', retryable: true } })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.system.tzSessionOverride = { mode: 'manual', timezone: 'Asia/Shanghai' }
  app.openCreateAlbumModal()
  app.state.create.name = '测试'
  await app.submitCreateAlbum()
  assert.equal(charPosts, 1)
  assert.equal(app.state.create.existing, 'c_p1', 'created character_id retained even if readback fails')
})

test('R1-03: daily/try_on switching keeps all count accurate, re-queries stale lane on filter switch, and preserves filter bar for empty category', async () => {
  const chars = [{ character_id: 'c1', display_name: '阿渔', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai' }]
  const dailyData = [{ photo_id: 'pd1', version_id: 'vd1', visual_summary: '早安咖啡', history: 'unshared', scene_tag: 'kitchen', view: 'selfie', revision: 1 }]
  const tryOnData = [{ photo_id: 'pt1', version_id: 'vt1', visual_summary: '白色连衣裙试穿', history: 'shared', scene_tag: 'bedroom', view: 'mirror', revision: 1 }]
  const searchReqs = []
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url === '/manage/api/albums/a1/photos/search' && opts.method === 'POST') {
      const body = JSON.parse(opts.body)
      searchReqs.push(body)
      const src = body.purpose === 'try_on' ? tryOnData : dailyData
      const kw = body.must?.keywords?.join(' ') || ''
      const scene = body.must?.scene_tag || ''
      const view = body.must?.view || ''
      const hist = body.history || 'any'
      const filtered = src.filter((item) => {
        if (hist !== 'any' && item.history !== hist) return false
        if (scene && item.scene_tag !== scene) return false
        if (view && item.view !== view) return false
        if (kw && !item.visual_summary.includes(kw)) return false
        return true
      })
      return jsonResponse(200, { data: { match: 'exact', items: filtered, visible_count: filtered.length, next_cursor: '' } })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.selectedAlbumId = 'a1'
  app.state.albumDetailOpen = true
  app.renderAlbums()
  const alb = app.state.albums[0]

  // A: daily=1, try_on=1 -> select daily -> "全部" count must stay 2 (not 1).
  assert.ok(nodes.get('view-albums').innerHTML.includes('全部 (2)'), 'initial all tab shows 2')
  alb.activePurpose = 'daily'
  app.mergeAlbumPhotos(alb)
  app.renderAlbums()
  assert.ok(nodes.get('view-albums').innerHTML.includes('全部 (2)'), 'all tab must remain 2 when daily is selected')
  assert.ok(nodes.get('view-albums').innerHTML.includes('日常 (1)'))
  assert.ok(nodes.get('view-albums').innerHTML.includes('试穿 (1)'))

  // B: search no-match keyword in daily, then switch to all -> must NOT leak stale try_on photo.
  searchReqs.length = 0
  await app.searchAlbumPhotos(alb, { purpose: 'daily', keyword: '不存在的关键词' })
  assert.equal(alb.dailyPhotos.length, 0)
  // Stale try_on must be excluded immediately for the new keyword query.
  assert.equal(alb.tryOnPhotos.length, 0, 'stale try_on photos must not mix into new keyword query')
  assert.equal(alb.allMergedPhotos ? alb.allMergedPhotos.length : alb.photos.length, 0)
  await app.searchAlbumPhotos(alb, { purpose: 'all', keyword: '不存在的关键词', onlyStale: true })
  assert.ok(searchReqs.some((r) => r.purpose === 'try_on' && r.must?.keywords?.[0] === '不存在的关键词'), 'switching to all re-queries try_on with latest keyword')
  assert.equal(alb.photos.length, 0, 'old try_on photo must not reappear under unmatched keyword')
})

test('R1-03C: album with only daily photos switching to try_on keeps filter bar and does not show empty-album hero', async () => {
  const chars = [{ character_id: 'c1', display_name: '阿渔', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai' }]
  const dailyData = [{ photo_id: 'pd1', version_id: 'vd1', visual_summary: '日常照', history: 'unshared', revision: 1 }]
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url === '/manage/api/albums/a1/photos/search' && opts.method === 'POST') {
      const body = JSON.parse(opts.body)
      const items = body.purpose === 'daily' ? dailyData : []
      return jsonResponse(200, { data: { match: 'exact', items, visible_count: 1, next_cursor: '' } })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.selectedAlbumId = 'a1'
  app.state.albumDetailOpen = true
  const alb = app.state.albums[0]
  alb.activePurpose = 'try_on'
  app.mergeAlbumPhotos(alb)
  app.renderAlbums()
  const html = nodes.get('view-albums').innerHTML
  assert.ok(html.includes('filter-bar'), 'filter bar must stay visible when only try_on category is empty')
  assert.ok(html.includes('data-purpose="daily"'), 'daily tab must remain clickable to switch back')
  assert.ok(!html.includes('相册已建立，还没有照片'), 'must not misreport whole album as empty')
})

test('R1-03: album switching keeps photos and query state isolated per album', async () => {
  const chars = [
    { character_id: 'c1', display_name: '阿渔', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai' },
    { character_id: 'c2', display_name: '小满', album_id: 'a2', mode: 'standalone', timezone: 'Asia/Shanghai' },
  ]
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url === '/manage/api/albums/a1/photos/search' && opts.method === 'POST') {
      const body = JSON.parse(opts.body)
      const items = body.purpose === 'daily' ? [{ photo_id: 'p1', version_id: 'va1_d', visual_summary: '阿渔日常', history: 'unshared', revision: 1 }] : []
      return jsonResponse(200, { data: { match: 'exact', items, visible_count: 1, next_cursor: '' } })
    }
    if (url === '/manage/api/albums/a2/photos/search' && opts.method === 'POST') {
      const body = JSON.parse(opts.body)
      const items = body.purpose === 'try_on' ? [{ photo_id: 'p2', version_id: 'va2_t', visual_summary: '小满试穿', history: 'shared', revision: 1 }] : []
      return jsonResponse(200, { data: { match: 'exact', items, visible_count: 1, next_cursor: '' } })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app } = loadConsoleApp({ route })
  await app.bootConsole()
  const a1 = app.state.albums.find((a) => a.albumId === 'a1')
  const a2 = app.state.albums.find((a) => a.albumId === 'a2')
  await app.searchAlbumPhotos(a1, { purpose: 'daily', keyword: '阿渔' })
  assert.equal(a1.dailyPhotos[0].version_id, 'va1_d')
  assert.equal(a2.tryOnPhotos[0].version_id, 'va2_t')
  assert.equal(a2.searchedKeyword, '', 'searching a1 must not pollute a2 query state')

  // Opening lightbox on a1 for a2's version_id must NOT cross albums.
  app.openLightbox(a1, 'va2_t')
  assert.notEqual(app.state.lightbox.item?.version_id, 'va2_t', 'lightbox must not look up photos across albums')
})

test('R1-04: try_on photo opens lightbox even when daily filter is active, and displays try_on badge', async () => {
  const chars = [{ character_id: 'c1', display_name: '阿渔', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai' }]
  const dailyData = [{ photo_id: 'pd1', version_id: 'vd1', visual_summary: '早安日常', history: 'unshared', revision: 1 }]
  const tryOnData = [{ photo_id: 'pt1', version_id: 'vt1', visual_summary: '蓝色毛衣试穿', history: 'shared', revision: 2 }]
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url === '/manage/api/albums/a1/photos/search' && opts.method === 'POST') {
      const body = JSON.parse(opts.body)
      const items = body.purpose === 'try_on' ? tryOnData : dailyData
      return jsonResponse(200, { data: { match: 'exact', items, visible_count: 2, next_cursor: '' } })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  const alb = app.state.albums[0]

  // B: from all view, clicking try_on photo shows "试穿照片" badge.
  app.openLightbox(alb, 'vt1')
  assert.equal(app.state.lightbox.item.version_id, 'vt1')
  assert.equal(nodes.get('lightboxBadge').textContent, '试穿照片', 'try_on lightbox must show 试穿照片 badge')
  assert.ok(nodes.get('lightboxMeta').textContent.includes('已发送'), 'lightbox preserves send status')

  // Daily photo still shows "日常照片".
  app.openLightbox(alb, 'vd1')
  assert.equal(nodes.get('lightboxBadge').textContent, '日常照片', 'daily lightbox must show 日常照片 badge')

  // A: select daily in album tab, then switch to outfit tab and open try_on photo.
  alb.activePurpose = 'daily'
  app.state.detailTab = 'outfit'
  app.mergeAlbumPhotos(alb)
  app.openLightbox(alb, 'vt1')
  assert.equal(app.state.lightbox.item.version_id, 'vt1', 'lightbox must open try_on photo even when daily purpose is active')
  assert.equal(nodes.get('lightboxBadge').textContent, '试穿照片')
  assert.equal(nodes.get('lightboxModal').classList.contains('hidden'), false, 'lightbox modal must be open')
})

// ---------------------------------------------------------------------------
// V12-CV2-S2 返修 2 回归测试（R2-01 & R2-02）

async function pendingPhotoDelete(visibleCount = 2) {
  const response = deferred()
  let deletes = 0
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') {
      if (deletes) return jsonResponse(503, { error: { code: 'core_management_unavailable' } })
      return jsonResponse(200, { ok: true, pending: null, characters: [
        { character_id: 'c1', display_name: '测试角色', album_id: 'a1', mode: 'standalone' },
      ] })
    }
    if (url === '/manage/api/albums/a1/photos/search') {
      const purpose = JSON.parse(opts.body).purpose
      return jsonResponse(200, { data: { visible_count: visibleCount, items: [
        { version_id: purpose, photo_id: 'p-' + purpose, revision: 1, purpose },
      ] } })
    }
    if (url === '/manage/api/albums/a1/photos/try_on' && opts.method === 'DELETE') {
      deletes++
      return response.promise
    }
    return stubBase(url, opts)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.bindStaticEvents()
  const album = app.state.albums[0]
  app.state.albumDetailOpen = true
  app.openLightbox(album, 'try_on')
  const pending = app.deleteLightboxPhoto()
  nodes.get('lightboxCloseBtn').onclick()
  return { app, nodes, album, pending, response, count: () => deletes }
}

test('R2-01: reopening a pending photo cannot submit another delete and failure unlocks retry', async () => {
  const { app, nodes, album, pending, response, count } = await pendingPhotoDelete()
  app.openLightbox(album, 'try_on')
  const disabled = nodes.get('lightboxDeleteBtn').disabled
  const duplicate = app.deleteLightboxPhoto()
  response.resolve(jsonResponse(503, { error: { code: 'core_management_unavailable' } }))
  await Promise.all([pending, duplicate])
  assert.equal(count(), 1)
  assert.equal(disabled, true)
  assert.equal(nodes.get('lightboxDeleteBtn').disabled, false)
  assert.equal(album.visibleCount, 2)
  await app.deleteLightboxPhoto()
  assert.equal(count(), 2)
})

test('R2-01: late delete success leaves another lightbox open', async () => {
  const { app, nodes, album, pending, response } = await pendingPhotoDelete()
  app.openLightbox(album, 'daily')
  response.resolve(jsonResponse(200, { ok: true }))
  await pending
  assert.equal(nodes.get('lightboxModal').classList.contains('hidden'), false)
  assert.equal(app.state.lightbox.item.version_id, 'daily')
  assert.equal(nodes.get('lightboxDeleteBtn').disabled, false)
})

test('R2-01: successful delete with failed /me refresh keeps total consistent across merges', async () => {
  const { app, nodes, album, pending, response } = await pendingPhotoDelete()
  app.openLightbox(album, 'try_on')
  response.resolve(jsonResponse(200, { ok: true }))
  await pending
  assert.equal(nodes.get('lightboxModal').classList.contains('hidden'), true)
  app.mergeAlbumPhotos(album)
  assert.equal(album.visibleCount, 1)
  assert.equal(album.dailyPhotos.length, 1)
  assert.equal(album.tryOnPhotos.length, 0)
})
// ---------------------------------------------------------------------------

test('R2-01: deleting try_on photo from outfit tab while daily filter is active removes card and updates counts to 1/1/0', async () => {
  const chars = [{ character_id: 'c1', display_name: '阿渔', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai' }]
  const dailyItems = [{ photo_id: 'pd1', version_id: 'vd1', visual_summary: '早安日常', history: 'unshared', revision: 1 }]
  let tryOnItems = [{ photo_id: 'pt1', version_id: 'vt1', visual_summary: '蓝色毛衣试穿', history: 'shared', revision: 2 }]
  let deleteCalls = 0
  const searchReqs = []
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url === '/manage/api/albums/a1/photos/search' && opts.method === 'POST') {
      const body = JSON.parse(opts.body)
      searchReqs.push(body)
      const items = body.purpose === 'try_on' ? tryOnItems.slice() : dailyItems.slice()
      return jsonResponse(200, { data: { match: 'exact', items, visible_count: dailyItems.length + tryOnItems.length, next_cursor: '' } })
    }
    if (url === '/manage/api/albums/a1/photos/vt1' && opts.method === 'DELETE') {
      deleteCalls++
      tryOnItems = []
      return jsonResponse(200, { ok: true })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.bindStaticEvents()
  const alb = app.state.albums[0]
  app.state.selectedAlbumId = 'a1'
  app.state.albumDetailOpen = true

  // 1. Select daily in album tab.
  alb.activePurpose = 'daily'
  app.state.photoPurpose = 'daily'
  app.mergeAlbumPhotos(alb)

  // 2. Switch to outfit tab, open try_on lightbox, and confirm delete.
  app.state.detailTab = 'outfit'
  app.renderAlbums()
  app.openLightbox(alb, 'vt1')
  assert.equal(nodes.get('lightboxBadge').textContent, '试穿照片')

  await nodes.get('lightboxDeleteBtn').click()
  assert.equal(deleteCalls, 1, 'DELETE must be sent exactly once')
  assert.equal(nodes.get('lightboxModal').classList.contains('hidden'), true, 'lightbox closes after delete')

  // 3. Outfit tab immediately removes deleted try_on card.
  const outfitHtml = nodes.get('view-albums').innerHTML
  assert.ok(!outfitHtml.includes('data-version-id="vt1"'), 'deleted try_on card must disappear from outfit tab')
  assert.ok(outfitHtml.includes('当前角色还没有专属试穿照'), 'outfit tab shows empty state after deleting last try_on photo')

  // 4. Cannot reopen deleted photo from stale list.
  app.openLightbox(alb, 'vt1')
  assert.equal(nodes.get('lightboxModal').classList.contains('hidden'), true, 'deleted photo must not reopen in lightbox')

  // 5. Switch back to album tab "all": counts must be 全部 (1), 日常 (1), 试穿 (0).
  app.state.detailTab = 'album'
  alb.activePurpose = 'all'
  app.mergeAlbumPhotos(alb)
  app.renderAlbums()
  const albumHtml = nodes.get('view-albums').innerHTML
  assert.ok(albumHtml.includes('全部 (1)'), 'all tab must show 1 after deleting try_on')
  assert.ok(albumHtml.includes('日常 (1)'), 'daily tab must stay 1')
  assert.ok(albumHtml.includes('试穿 (0)'), 'try_on tab must show 0')
})

test('R2-01: failed refresh preserves the count of visible photos outside the loaded subset', async () => {
  const { app, album, pending, response } = await pendingPhotoDelete(12)
  response.resolve(jsonResponse(200, { ok: true }))
  await pending
  app.mergeAlbumPhotos(album)
  assert.equal(album.visibleCount, 11)
  assert.equal(album.lanes.daily.visibleCount, 11)
  assert.equal(album.lanes.try_on.visibleCount, 11)
})

test('R2-01: late pre-delete search response does not resurrect deleted photo; delete failure keeps photo; post-delete refresh failure does not re-enable delete', async () => {
  const chars = [{ character_id: 'c1', display_name: '阿渔', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai' }]
  const dailyItems = [{ photo_id: 'pd1', version_id: 'vd1', visual_summary: '早安日常', history: 'unshared', revision: 1 }]
  let tryOnItems = [{ photo_id: 'pt1', version_id: 'vt1', visual_summary: '蓝色毛衣试穿', history: 'shared', revision: 2 }]
  let failDelete = true
  let failRefreshTryOn = false
  let holdNextTryOn = null
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url === '/manage/api/albums/a1/photos/search' && opts.method === 'POST') {
      const body = JSON.parse(opts.body)
      if (body.purpose === 'try_on' && holdNextTryOn) {
        const d = holdNextTryOn
        holdNextTryOn = null
        return d.promise
      }
      if (body.purpose === 'try_on' && failRefreshTryOn) {
        failRefreshTryOn = false
        return jsonResponse(503, { error: { code: 'core_management_unavailable' } })
      }
      const items = body.purpose === 'try_on' ? tryOnItems.slice() : dailyItems.slice()
      return jsonResponse(200, { data: { match: 'exact', items, visible_count: dailyItems.length + tryOnItems.length, next_cursor: '' } })
    }
    if (url === '/manage/api/albums/a1/photos/vt1' && opts.method === 'DELETE') {
      if (failDelete) {
        failDelete = false
        return jsonResponse(503, { error: { code: 'core_management_unavailable', retryable: true } })
      }
      tryOnItems = []
      return jsonResponse(200, { ok: true })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.bindStaticEvents()
  const alb = app.state.albums[0]
  app.state.selectedAlbumId = 'a1'
  app.state.albumDetailOpen = true

  // Delete failure preserves original photo and re-enables retry.
  app.openLightbox(alb, 'vt1')
  await app.deleteLightboxPhoto()
  assert.equal(alb.tryOnPhotos.length, 1, 'failed delete preserves try_on photo')
  assert.equal(nodes.get('lightboxDeleteBtn').disabled, false, 'failed delete re-enables delete button')

  // Start a slow pre-delete try_on search.
  const staleResp = deferred()
  holdNextTryOn = staleResp
  const pStale = app.searchAlbumPhotos(alb, { purpose: 'try_on' })

  // Now delete succeeds while refresh for try_on returns 503.
  failRefreshTryOn = true
  await app.deleteLightboxPhoto()
  assert.equal(nodes.get('lightboxModal').classList.contains('hidden'), true, 'lightbox closes once DELETE succeeds')
  assert.equal(app.state.lightbox.item, null, 'lightbox clears deleted item')

  // Resolve the slow pre-delete try_on search with the deleted photo.
  staleResp.resolve(jsonResponse(200, {
    data: { match: 'exact', items: [{ photo_id: 'pt1', version_id: 'vt1', visual_summary: '旧试穿', history: 'shared', revision: 2 }], visible_count: 2, next_cursor: '' },
  }))
  await pStale
  assert.ok(!alb.tryOnPhotos.some((p) => p.version_id === 'vt1'), 'late pre-delete response must not resurrect deleted photo')
  assert.ok(!(alb.outfitLane && alb.outfitLane.items.some((p) => p.version_id === 'vt1')), 'outfit lane must not resurrect deleted photo')
})

test('R2-02: unmatched keyword search in daily does not pollute outfit tab and album tab preserves its search', async () => {
  const chars = [{ character_id: 'c1', display_name: '阿渔', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai' }]
  const dailyData = [{ photo_id: 'pd1', version_id: 'vd1', visual_summary: '早安咖啡', history: 'unshared', revision: 1 }]
  const tryOnData = [{ photo_id: 'pt1', version_id: 'vt1', visual_summary: '白色连衣裙试穿', history: 'shared', revision: 1 }]
  const searchReqs = []
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url === '/manage/api/albums/a1/photos/search' && opts.method === 'POST') {
      const body = JSON.parse(opts.body)
      searchReqs.push(body)
      const src = body.purpose === 'try_on' ? tryOnData : dailyData
      const kw = body.must?.keywords?.join(' ') || ''
      const filtered = kw ? src.filter((item) => item.visual_summary.includes(kw)) : src
      return jsonResponse(200, { data: { match: 'exact', items: filtered, visible_count: filtered.length, next_cursor: '' } })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  const alb = app.state.albums[0]
  app.state.selectedAlbumId = 'a1'
  app.state.albumDetailOpen = true

  // 1. Select daily and search an unmatched keyword.
  await app.searchAlbumPhotos(alb, { purpose: 'daily', keyword: '不存在的关键词' })
  app.state.searchKeyword = '不存在的关键词'
  assert.equal(alb.dailyPhotos.length, 0)

  // 2. Switch directly to outfit tab WITHOUT clicking "全部".
  app.state.detailTab = 'outfit'
  app.renderAlbums()
  const outfitHtml = nodes.get('view-albums').innerHTML
  assert.ok(outfitHtml.includes('data-version-id="vt1"'), 'outfit tab must still show unfiltered try_on photo')
  assert.ok(!outfitHtml.includes('当前角色还没有专属试穿照'), 'outfit tab must not misreport empty after daily keyword search')

  // 3. Clicking the try_on photo opens lightbox with correct badge.
  app.openLightbox(alb, 'vt1')
  assert.equal(nodes.get('lightboxBadge').textContent, '试穿照片')
  assert.equal(nodes.get('lightboxModal').classList.contains('hidden'), false)

  // 4. Returning to album tab preserves daily purpose, keyword and zero-match state.
  app.state.detailTab = 'album'
  app.renderAlbums()
  assert.equal(alb.activePurpose, 'daily')
  assert.equal(alb.searchedKeyword, '不存在的关键词')
  assert.equal(alb.dailyPhotos.length, 0)
  assert.ok(nodes.get('view-albums').innerHTML.includes('不存在的关键词'))
})

test('R2-02: outfit tab fetches unfiltered try_on if cache is missing/stale and shows error retry state', async () => {
  const chars = [{ character_id: 'c1', display_name: '阿渔', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai' }]
  let failOutfit = true
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url === '/manage/api/albums/a1/photos/search' && opts.method === 'POST') {
      const body = JSON.parse(opts.body)
      if (body.purpose === 'try_on') {
        if (body.must?.keywords?.length) {
          return jsonResponse(200, { data: { match: 'exact', items: [], visible_count: 0, next_cursor: '' } })
        }
        if (failOutfit) {
          failOutfit = false
          return jsonResponse(503, { error: { code: 'core_management_unavailable' } })
        }
        return jsonResponse(200, { data: { match: 'exact', items: [{ photo_id: 'pt1', version_id: 'vt1', visual_summary: '未筛选试穿', history: 'unshared', revision: 1 }], visible_count: 1, next_cursor: '' } })
      }
      return jsonResponse(200, { data: { match: 'exact', items: [], visible_count: 0, next_cursor: '' } })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  const alb = app.state.albums[0]
  app.state.selectedAlbumId = 'a1'
  app.state.albumDetailOpen = true

  // Outfit tab failed initially -> error callout shown with retry button (not empty state).
  app.state.detailTab = 'outfit'
  app.renderAlbums()
  const errHtml = nodes.get('view-albums').innerHTML
  assert.ok(errHtml.includes('试穿照查询失败'), 'outfit tab must surface query error')
  assert.ok(!errHtml.includes('当前角色还没有专属试穿照'), 'outfit error must not look like confirmed empty')

  // Retry succeeds and loads unfiltered try_on photo.
  await nodes.get('retryTryOnLaneBtn').onclick()
  const okHtml = nodes.get('view-albums').innerHTML
  assert.ok(okHtml.includes('data-version-id="vt1"'), 'retry loads unfiltered try_on photo')
})

test('V12-022: album filter bar uses Chinese placeholder (no internal scene_tag) and preserves R09 must.scene_tag query & clear', async () => {
  const chars = [{ character_id: 'c1', display_name: '阿渔', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai' }]
  const searchBodies = []
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url === '/manage/api/albums/a1/photos/search' && opts.method === 'POST') {
      const body = JSON.parse(opts.body)
      searchBodies.push(body)
      return jsonResponse(200, {
        data: {
          match: 'exact',
          items: [{ photo_id: 'p1', version_id: 'v1', visual_summary: '窗台看雨', history: 'unshared', revision: 1 }],
          visible_count: 1,
          next_cursor: '',
        },
      })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.selectedAlbumId = 'a1'
  app.state.albumDetailOpen = true
  app.state.detailTab = 'album'
  app.renderAlbums()

  const html = nodes.get('view-albums').innerHTML
  assert.ok(!html.includes('id="albumSceneInput"'), 'custom scene input must be removed')
  assert.ok(!html.includes('placeholder="自定义场景"'), 'custom scene placeholder must be removed')
  assert.ok(!html.includes('精确 scene_tag'), 'must not expose internal scene_tag field name')
  for (const fake of ['value="living_room"', 'value="bedroom"', 'value="outdoor"']) {
    assert.ok(!html.includes(fake), `fictional scene option ${fake} must be removed`)
  }
  for (const tag of ['sofa', 'bed', 'desk', 'balcony', 'kitchen', 'mirror', 'gaming', 'chores']) {
    assert.ok(html.includes(`value="${tag}"`), `canonical scene option ${tag} must exist`)
  }

  // Selecting canonical scene passes must.scene_tag to R09.
  searchBodies.length = 0
  await nodes.get('albumSceneSelect').onchange({ target: { value: 'sofa' } })
  assert.ok(searchBodies.length >= 1, 'scene search must invoke R09')
  assert.equal(searchBodies[0].must?.scene_tag, 'sofa')

  // Clicking clear resets scene_tag and removes it from subsequent R09 queries.
  searchBodies.length = 0
  await nodes.get('albumFilterClearBtn').onclick()
  assert.ok(searchBodies.length >= 1, 'clear must invoke R09')
  assert.equal(searchBodies[0].must?.scene_tag, undefined)
})
