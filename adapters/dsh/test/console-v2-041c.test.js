import test from 'node:test'
import assert from 'node:assert/strict'
import { loadConsoleApp, jsonResponse } from './ux01-console-harness.js'

function baseRoute(url, options, onPreview, onDelete) {
  if (url === '/manage/api/me') {
    return jsonResponse(200, {
      ok: true,
      pending: null,
      characters: [{ character_id: 'ch_1', display_name: '林晚', album_id: 'alb_1', space_id: 'local-space' }],
      albums: [{ album_id: 'alb_1', character_id: 'ch_1', mode: 'standalone', timezone: 'Asia/Shanghai' }],
      bindings: [],
    })
  }
  if (url === '/manage/api/settings') {
    return jsonResponse(200, {
      ok: true,
      api_key: { configured: false, masked: '', source: 'none' },
      directories: {},
      reference_pack: { ready: false, path: '', missing_dirs: [] },
    })
  }
  if (url === '/manage/api/legacy-album/status') {
    return jsonResponse(200, { ok: true, status: 'none', roles: [] })
  }
  if (url === '/manage/api/character-packs/preview') {
    return onPreview(url, options)
  }
  if (url.startsWith('/manage/api/character-packs/previews/') && options && options.method === 'DELETE') {
    return onDelete(url, options)
  }
  if (url.startsWith('/manage/api/albums/')) {
    if (url.includes('/photos/search')) {
      return jsonResponse(200, { ok: true, items: [], next_cursor: '' })
    }
    return jsonResponse(200, {
      ok: true,
      album_id: 'alb_1',
      character_id: 'ch_1',
      mode: 'standalone',
      timezone: 'Asia/Shanghai',
      configured: { sharing: { enabled: false }, generation: { agent_enabled: false } },
      usage: { generation_count: 0, estimated_units: 0, share_windows: {} },
    })
  }
  if (url.startsWith('/manage/api/authorization/status')) {
    return jsonResponse(200, { ok: true, granted: false, scopes: [] })
  }
  if (url.startsWith('/manage/studio-api/')) {
    return jsonResponse(200, { ok: true, status: 'idle', references_ready: false })
  }
  return jsonResponse(200, { ok: true })
}

test('V12-041-C: home renders new pack import button while keeping old openImportRoleBtn hidden', async () => {
  const { app, nodes } = loadConsoleApp({
    route: (url, opts) => baseRoute(url, opts, () => jsonResponse(200, {}), () => jsonResponse(200, { ok: true })),
  })
  await app.bootConsole()
  const html = nodes.get('view-albums').innerHTML
  assert.match(html, /id="openImportPackBtn"/)
  assert.match(html, /导入角色包/)
  assert.ok(!html.includes('id="openImportRoleBtn"'), 'old openImportRoleBtn must remain hidden for 041-A')
})

test('V12-041-C: preview modal shows untargeted null state, camera_id warning, policy block, re-preview on target switch, and cancel cleanup', async () => {
  let previewCalls = 0
  const deletedUrls = []
  const { app, nodes } = loadConsoleApp({
    route: (url, opts) => baseRoute(
      url,
      opts,
      () => {
        previewCalls += 1
        if (previewCalls === 1) {
          return jsonResponse(200, {
            ok: true,
            preview_id: 'a'.repeat(32),
            pack_sha256: 'b'.repeat(64),
            display_name: '林晚',
            cover_preview_url: '/manage/api/character-packs/previews/' + 'a'.repeat(32) + '/cover',
            daily_count: 3,
            try_on_count: 2,
            total_count: 5,
            target_album_id: null,
            append_allowed: null,
            append_blocked_reason: null,
            duplicate_count: null,
            conflict_count: null,
            warnings: [{
              code: 'camera_id_not_writable',
              count: 1,
              message: '角色包中有 1 张成片包含机位关联（camera_id），V1.2 导入时无法写回该关联，仅保留现行 R07 支持的成片字段。',
            }],
            expires_at: '2026-12-22T12:00:00Z',
          })
        }
        return jsonResponse(200, {
          ok: true,
          preview_id: 'c'.repeat(32),
          pack_sha256: 'b'.repeat(64),
          display_name: '林晚',
          cover_preview_url: '/manage/api/character-packs/previews/' + 'c'.repeat(32) + '/cover',
          daily_count: 3,
          try_on_count: 2,
          total_count: 5,
          target_album_id: 'alb_1',
          append_allowed: false,
          append_blocked_reason: 'sharing_enabled',
          duplicate_count: 1,
          conflict_count: 2,
          warnings: [],
          expires_at: '2026-12-22T12:05:00Z',
        })
      },
      (delUrl) => {
        deletedUrls.push(delUrl)
        return jsonResponse(200, { ok: true })
      },
    ),
  })

  await app.bootConsole()
  const openBtn = nodes.get('openImportPackBtn')
  assert.ok(openBtn && typeof openBtn.onclick === 'function')
  openBtn.onclick()

  assert.ok(!nodes.get('importPackModal').classList.contains('hidden'), 'modal should open')
  assert.equal(nodes.get('importPackConfirmBtn').disabled, true, 'confirm import must remain disabled until 041-D')

  // Upload zip file (untargeted)
  await nodes.get('importPackFileInput').onchange({ target: { files: [new Blob(['PK'], { type: 'application/zip' })] } })
  assert.equal(previewCalls, 1)
  assert.equal(nodes.get('importPackDisplayName').textContent, '林晚')
  assert.match(nodes.get('importPackStats').innerHTML, /未选定目标/)
  assert.match(nodes.get('importPackWarnings').innerHTML, /camera_id/)
  assert.equal(nodes.get('importPackModeAppend').disabled, true)

  // Switch target album -> fast-path JSON with source_preview_id (no file re-upload, no DELETE beforehand)
  await nodes.get('importPackTargetSelect').onchange({ target: { value: 'alb_1' } })
  await Promise.resolve()
  assert.equal(previewCalls, 2)
  assert.equal(deletedUrls.length, 0)
  assert.match(nodes.get('importPackStats').innerHTML, /重复 <strong>1<\/strong>/)
  assert.match(nodes.get('importPackStats').innerHTML, /冲突 <strong>2<\/strong>/)
  assert.ok(nodes.get('importPackBlocked').innerHTML.includes('当前暂不可追加'))
  assert.ok(nodes.get('importPackBlocked').innerHTML.includes('当前相册的「允许在聊天中分享照片」开关处于开启状态（即使未绑定聊天会话也会阻止追加）。请先在「相册策略」中关闭该开关，或直接导入为新角色。'))
  assert.ok(!nodes.get('importPackBlockedActions').classList.contains('hidden'))
  assert.match(nodes.get('importPackBlockedActions').innerHTML, /去相册策略关闭分享/)
  assert.equal(nodes.get('importPackModeAppend').disabled, true)
  // Expiry must be formatted into local human-readable timestamp rather than raw UTC ISO string.
  const expiryText = nodes.get('importPackExpiry').textContent || ''
  assert.match(expiryText, /预览暂存有效期至：\d{4}-\d{2}-\d{2} \d{2}:\d{2}/)
  assert.ok(!expiryText.includes('T12:05:00Z'), 'expiry must not expose raw UTC ISO string')

  // Cancel cleans up current preview
  await nodes.get('importPackCancelBtn').onclick()
  assert.equal(deletedUrls[0], '/manage/api/character-packs/previews/' + 'c'.repeat(32))
  assert.ok(nodes.get('importPackModal').classList.contains('hidden'))
})

test('V12-041-C: displays sanitized errors for 413 and 422 without leaking local paths', async () => {
  for (const [status, code, pattern] of [
    [413, 'payload_too_large', /超出大小|数量|像素/],
    [422, 'invalid_pack', /格式校验未通过/],
    [422, 'unsupported_profile', /标准角色包/],
  ]) {
    const { app, nodes } = loadConsoleApp({
      route: (url, opts) => baseRoute(
        url,
        opts,
        () => jsonResponse(status, { error: { code, reason: 'C:\\secret\\path\\stack' } }),
        () => jsonResponse(200, { ok: true }),
      ),
    })
    await app.bootConsole()
    nodes.get('openImportPackBtn').onclick()
    await nodes.get('importPackFileInput').onchange({ target: { files: [new Blob(['PK'], { type: 'application/zip' })] } })
    const errText = nodes.get('importPackError').textContent || ''
    assert.match(errText, pattern)
    assert.ok(!errText.includes('C:\\secret'), 'must not leak local path')
    assert.equal(nodes.get('importPackConfirmBtn').disabled, true)
  }
})

test('V12-041-C B04/B05: closing modal during in-flight preview deletes late preview_id and leaves no preview state', async () => {
  let resolvePreview
  const deletedUrls = []
  const { app, nodes } = loadConsoleApp({
    route: (url, opts) => {
      if (url === '/manage/api/character-packs/preview') {
        return new Promise((resolve) => {
          resolvePreview = resolve
        })
      }
      if (url.startsWith('/manage/api/character-packs/previews/') && opts && opts.method === 'DELETE') {
        deletedUrls.push(url)
        return jsonResponse(200, { ok: true })
      }
      return baseRoute(url, opts, () => jsonResponse(200, {}), () => jsonResponse(200, { ok: true }))
    },
  })

  await app.bootConsole()
  nodes.get('openImportPackBtn').onclick()
  const uploadPromise = nodes.get('importPackFileInput').onchange({
    target: { files: [new Blob(['PK'], { type: 'application/zip' })] },
  })
  // Close modal while preview POST is still in flight.
  await nodes.get('importPackCancelBtn').onclick()
  assert.ok(nodes.get('importPackModal').classList.contains('hidden'))

  // Late response arrives with a valid preview_id.
  resolvePreview(jsonResponse(200, {
    ok: true,
    preview_id: 'd'.repeat(32),
    display_name: '迟到角色',
    cover_preview_url: '/manage/api/character-packs/previews/' + 'd'.repeat(32) + '/cover',
    daily_count: 1,
    try_on_count: 0,
    total_count: 1,
    target_album_id: null,
    append_allowed: null,
    append_blocked_reason: null,
    duplicate_count: null,
    conflict_count: null,
    warnings: [],
    expires_at: '2026-12-22T12:00:00Z',
  }))
  await uploadPromise

  assert.deepEqual(deletedUrls, ['/manage/api/character-packs/previews/' + 'd'.repeat(32)])
  assert.equal(app.state.packPreview.result, null)
  assert.equal(app.state.packPreview.previewId, '')
  assert.equal(app.state.packPreview.open, false)
})

test('V12-041-C B04/B05: rapid target switches prevent out-of-order UI overwrite and release every stale preview', async () => {
  const resolvers = []
  const deletedUrls = []
  const { app, nodes } = loadConsoleApp({
    route: (url, opts) => {
      if (url === '/manage/api/character-packs/preview') {
        return new Promise((resolve) => {
          resolvers.push(resolve)
        })
      }
      if (url.startsWith('/manage/api/character-packs/previews/') && opts && opts.method === 'DELETE') {
        deletedUrls.push(url)
        return jsonResponse(200, { ok: true })
      }
      return baseRoute(url, opts, () => jsonResponse(200, {}), () => jsonResponse(200, { ok: true }))
    },
  })

  await app.bootConsole()
  nodes.get('openImportPackBtn').onclick()
  const p1 = nodes.get('importPackFileInput').onchange({
    target: { files: [new Blob(['PK'], { type: 'application/zip' })] },
  })
  const p2 = nodes.get('importPackTargetSelect').onchange({ target: { value: 'alb_1' } })
  const p3 = nodes.get('importPackTargetSelect').onchange({ target: { value: '' } })
  assert.equal(resolvers.length, 3)

  // Resolve newest (3rd) first, then stale (1st and 2nd) afterwards.
  resolvers[2](jsonResponse(200, {
    ok: true, preview_id: '3'.repeat(32), display_name: '最新预览',
    cover_preview_url: '/manage/api/character-packs/previews/' + '3'.repeat(32) + '/cover',
    daily_count: 5, try_on_count: 1, total_count: 6,
    target_album_id: null, append_allowed: null, append_blocked_reason: null,
    duplicate_count: null, conflict_count: null, warnings: [], expires_at: '2026-12-22T12:00:00Z',
  }))
  resolvers[0](jsonResponse(200, {
    ok: true, preview_id: '1'.repeat(32), display_name: '旧预览1',
    cover_preview_url: '/manage/api/character-packs/previews/' + '1'.repeat(32) + '/cover',
    daily_count: 1, try_on_count: 0, total_count: 1,
    target_album_id: null, append_allowed: null, append_blocked_reason: null,
    duplicate_count: null, conflict_count: null, warnings: [], expires_at: '2026-12-22T12:00:00Z',
  }))
  resolvers[1](jsonResponse(200, {
    ok: true, preview_id: '2'.repeat(32), display_name: '旧预览2',
    cover_preview_url: '/manage/api/character-packs/previews/' + '2'.repeat(32) + '/cover',
    daily_count: 2, try_on_count: 0, total_count: 2,
    target_album_id: 'alb_1', append_allowed: true, append_blocked_reason: null,
    duplicate_count: 0, conflict_count: 0, warnings: [], expires_at: '2026-12-22T12:00:00Z',
  }))
  await Promise.all([p1, p2, p3])

  assert.equal(nodes.get('importPackDisplayName').textContent, '最新预览')
  assert.equal(app.state.packPreview.previewId, '3'.repeat(32))
  assert.ok(deletedUrls.includes('/manage/api/character-packs/previews/' + '1'.repeat(32)))
  assert.ok(deletedUrls.includes('/manage/api/character-packs/previews/' + '2'.repeat(32)))
  assert.ok(!deletedUrls.includes('/manage/api/character-packs/previews/' + '3'.repeat(32)))
})

test('V12-041-C polish: target select hides 32-char hex album_id, differentiates blocked reasons, and reports XHR upload progress', async () => {
  const hexAlb1 = 'a' + '1'.repeat(31)
  const hexAlb2 = 'a' + '2'.repeat(31)
  const hexAlb3 = 'a' + '3'.repeat(31)
  let previewReason = 'sharing_enabled'
  const progressSnapshots = []
  let activeXhr = null

  const { app, nodes, context } = loadConsoleApp({
    route: (url, opts) => {
      if (url === '/manage/api/me') {
        return jsonResponse(200, {
          ok: true,
          pending: null,
          characters: [
            { character_id: 'ch_1', display_name: 'dafeyu', album_id: hexAlb1, space_id: 'local-space' },
            { character_id: 'ch_2', display_name: '林晚', album_id: hexAlb2, space_id: 'local-space' },
            { character_id: 'ch_3', display_name: '林晚', album_id: hexAlb3, space_id: 'local-space' },
          ],
          albums: [],
          bindings: [],
        })
      }
      if (url.includes('/photos/search')) {
        const isFirst = url.includes(hexAlb1)
        const body = opts && opts.body ? JSON.parse(opts.body) : {}
        const items = isFirst && body.purpose === 'daily'
          ? [{ photo_id: 'p1', version_id: 'v1', visual_summary: '测试' }]
          : []
        return jsonResponse(200, { data: { match: 'exact', items, visible_count: items.length, next_cursor: '' } })
      }
      return baseRoute(
        url,
        opts,
        () => jsonResponse(200, {
          ok: true,
          preview_id: 'e'.repeat(32),
          display_name: 'dafeyu',
          cover_preview_url: '/manage/api/character-packs/previews/' + 'e'.repeat(32) + '/cover',
          daily_count: 1,
          try_on_count: 0,
          total_count: 1,
          target_album_id: hexAlb1,
          append_allowed: false,
          append_blocked_reason: previewReason,
          duplicate_count: 0,
          conflict_count: 0,
          warnings: [],
          expires_at: '2026-12-22T15:21:26Z',
        }),
        () => jsonResponse(200, { ok: true }),
      )
    },
  })

  await app.bootConsole()
  nodes.get('openImportPackBtn').onclick()

  // 1. Target select shows display name + photo count; duplicate names append short tail only; never exposes 32-char hex.
  const selectHtml = nodes.get('importPackTargetSelect').innerHTML
  assert.match(selectHtml, />dafeyu（1 张）</)
  assert.match(selectHtml, />林晚（0 张 · #2222）</)
  assert.match(selectHtml, />林晚（0 张 · #3333）</)
  assert.ok(!selectHtml.includes(`>${hexAlb1}<`), 'option label must not expose raw 32-char hex album_id')
  assert.ok(!selectHtml.includes(`（${hexAlb1}）`), 'option label must not include raw 32-char hex album_id')

  // 2. Differentiated append_blocked_reason messages for all three causes.
  const expectedByReason = [
    ['sharing_enabled', '当前相册的「允许在聊天中分享照片」开关处于开启状态（即使未绑定聊天会话也会阻止追加）。请先在「相册策略」中关闭该开关，或直接导入为新角色。'],
    ['generation_enabled', '当前相册已开启「自动补图」，请先在「相册策略」中关闭自动补图，或直接导入为新角色。'],
    ['both_enabled', '当前相册已开启「允许在聊天中分享照片」和「自动补图」，请先在「相册策略」中关闭这两项，或直接导入为新角色。'],
  ]
  nodes.get('importPackTargetSelect').onchange({ target: { value: hexAlb1 } })
  for (const [reason, expectedMsg] of expectedByReason) {
    previewReason = reason
    await nodes.get('importPackFileInput').onchange({ target: { files: [new Blob(['PK'], { type: 'application/zip' })] } })
    assert.ok(nodes.get('importPackBlocked').innerHTML.includes(expectedMsg), `blocked notice must contain expected message for ${reason}`)
    assert.ok(nodes.get('importPackBlocked').innerHTML.includes('notice-title'))
  }

  // 3. XHR upload progress transitions: uploading XX% -> validating -> hidden on completion.
  class FakeXHR {
    constructor() {
      this.upload = {}
      this.headers = {}
      this.status = 200
      this.responseText = ''
    }
    open(method, url) {
      this.method = method
      this.url = url
    }
    setRequestHeader(k, v) {
      this.headers[k] = v
    }
    send() {
      activeXhr = this
    }
  }
  context.XMLHttpRequest = FakeXHR
  const uploadPromise = nodes.get('importPackFileInput').onchange({
    target: { files: [new Blob(['PK'], { type: 'application/zip' })] },
  })
  await new Promise((r) => setTimeout(r, 0))
  assert.ok(activeXhr, 'should use XMLHttpRequest when available')
  assert.ok(!nodes.get('importPackProgress').classList.contains('hidden'))
  activeXhr.upload.onprogress({ lengthComputable: true, loaded: 45, total: 100 })
  progressSnapshots.push(nodes.get('importPackProgressText').textContent)
  assert.equal(nodes.get('importPackProgressBar').style.width, '45%')

  activeXhr.upload.onload()
  progressSnapshots.push(nodes.get('importPackProgressText').textContent)
  assert.ok(nodes.get('importPackProgressBar').classList.contains('is-indeterminate'))

  activeXhr.status = 200
  activeXhr.responseText = JSON.stringify({
    ok: true,
    preview_id: 'f'.repeat(32),
    display_name: 'dafeyu',
    cover_preview_url: '/manage/api/character-packs/previews/' + 'f'.repeat(32) + '/cover',
    daily_count: 2,
    try_on_count: 0,
    total_count: 2,
    target_album_id: hexAlb1,
    append_allowed: true,
    append_blocked_reason: null,
    duplicate_count: 0,
    conflict_count: 0,
    warnings: [],
    expires_at: '2026-12-22T15:21:26Z',
  })
  activeXhr.onload()
  await uploadPromise

  assert.equal(progressSnapshots[0], '正在上传角色包 45%')
  assert.equal(progressSnapshots[1], '上传完成，正在做安全校验与图片解码…')
  assert.ok(nodes.get('importPackProgress').classList.contains('hidden'), 'progress must hide after preview completes')
})

test('V12-041-C fast-switch: uses source_preview_id JSON without re-upload, falls back on 410, jumps to policy, and aligns home badge', async () => {
  const requests = []
  let switchMode = 'blocked'
  let previewSeq = 0
  const photos = [
    { index: 0, purpose: 'daily', visual_summary: '日常照', status: null },
    { index: 1, purpose: 'try_on', visual_summary: '试穿照', status: null },
  ]
  const { app, nodes, listeners } = loadConsoleApp({
    route: (url, opts) => {
      if (url === '/manage/api/character-packs/preview') {
        const isJson = opts && opts.headers && String(opts.headers['Content-Type'] || '').includes('application/json')
        requests.push({ isJson, body: opts ? opts.body : null })
        if (isJson && switchMode === 'expired') {
          switchMode = 'ok'
          return jsonResponse(410, { error: { code: 'preview_expired' } })
        }
        previewSeq += 1
        const pid = String(previewSeq).repeat(32)
        if (isJson) {
          const parsed = JSON.parse(opts.body)
          return jsonResponse(200, {
            ok: true,
            preview_id: pid,
            photos: photos.map((p, i) => ({ ...p, status: i ? 'conflict' : 'duplicate' })),
            display_name: '林晚',
            cover_preview_url: `/manage/api/character-packs/previews/${pid}/cover`,
            daily_count: 1,
            try_on_count: 0,
            total_count: 1,
            target_album_id: parsed.album_id || null,
            append_allowed: parsed.album_id ? (switchMode !== 'blocked') : null,
            append_blocked_reason: parsed.album_id && switchMode === 'blocked' ? 'sharing_enabled' : null,
            duplicate_count: parsed.album_id ? 0 : null,
            conflict_count: parsed.album_id ? 0 : null,
            warnings: [],
            expires_at: '2026-12-22T15:21:26Z',
          })
        }
        return jsonResponse(200, {
          ok: true,
          preview_id: pid,
          photos,
          display_name: '林晚',
          cover_preview_url: `/manage/api/character-packs/previews/${pid}/cover`,
          daily_count: 1,
          try_on_count: 0,
          total_count: 1,
          target_album_id: null,
          append_allowed: null,
          append_blocked_reason: null,
          duplicate_count: null,
          conflict_count: null,
          warnings: [],
          expires_at: '2026-12-22T15:21:26Z',
        })
      }
      if (url === '/manage/api/characters/ch_1/album' || url.startsWith('/manage/api/characters/ch_1/album?')) {
        return jsonResponse(200, {
          data: {
            character_id: 'ch_1',
            album_id: 'alb_1',
            revision: 1,
            configured: { sharing: { enabled: true }, generation: { agent_enabled: false } },
          },
        }, { ETag: '"1"' })
      }
      return baseRoute(url, opts, () => jsonResponse(200, {}), () => jsonResponse(200, { ok: true }))
    },
  })

  await app.bootConsole()
  // Home badge must show neutral active sharing label when configured.sharing.enabled is true even without host grant (no amber warning pill).
  const alb = app.state.albums[0]
  app.state.authzCache[alb.albumId] = { granted: false, scopes: [] }
  alb.detail = { configured: { sharing: { enabled: true }, generation: { agent_enabled: false } } }
  app.renderAlbums()
  assert.match(nodes.get('view-albums').innerHTML, /badge badge-active">查看并分享照片/)
  assert.ok(!nodes.get('view-albums').innerHTML.includes('badge warn'))

  // 1. Initial upload (multipart)
  nodes.get('openImportPackBtn').onclick()
  await nodes.get('importPackFileInput').onchange({ target: { files: [new Blob(['PK'], { type: 'application/zip' })] } })
  assert.equal(requests.length, 1)
  assert.equal(requests[0].isJson, false)

  const grid = nodes.get('packGrid')
  const filters = nodes.get('packFilters')
  assert.match(nodes.get('importPackTargetSelect').innerHTML, /value="">导入为新角色/)
  assert.equal(nodes.get('packChoose').textContent, '更换文件')
  assert.equal(nodes.get('packFileState').textContent, '✓ 已校验')
  assert.match(grid.innerHTML, /loading="lazy"/)
  assert.doesNotMatch(grid.innerHTML, /重复|冲突/)
  assert.match(filters.innerHTML, /全部 2.*日常 1.*试穿 1/)
  for (const kind of ['daily', 'try_on', 'all']) {
    filters.onclick({ target: { dataset: { kind } } })
    assert.equal(grid.innerHTML.includes('日常照'), kind !== 'try_on')
    assert.equal(grid.innerHTML.includes('试穿照'), kind !== 'daily')
  }
  let focused = false
  const button = { dataset: { index: '1' }, focus() { focused = true } }
  const dialog = nodes.get('packZoom')
  dialog.showModal = () => { dialog.open = true }
  dialog.close = () => { dialog.open = false; dialog.onclose() }
  grid.onclick({ target: { closest: () => button } })
  assert.equal(nodes.get('packCaption').textContent, '试穿照')
  assert.ok(nodes.get('packLarge').src.endsWith('/photos/1'))
  for (const handler of listeners.keydown) handler({ key: 'Escape', preventDefault() {} })
  assert.equal(dialog.open, false)
  assert.ok(focused && app.state.packPreview.open)
  grid.onclick({ target: { closest: () => button } })
  dialog.onclick({ target: dialog })
  assert.equal(dialog.open, false)

  // 2. Switch target -> JSON fast-path with source_preview_id (no file re-upload)
  const switchPromise = nodes.get('importPackTargetSelect').onchange({ target: { value: 'alb_1' } })
  assert.equal(nodes.get('importPackProgressText').textContent, '正在核对目标相册策略与重复照片…')
  await switchPromise
  assert.match(grid.innerHTML, /重复/)
  assert.match(grid.innerHTML, /冲突/)
  assert.ok(grid.innerHTML.includes('2'.repeat(32) + '/photos/1'))
  assert.equal(requests.length, 2)
  assert.equal(requests[1].isJson, true)
  const switchBody = JSON.parse(requests[1].body)
  assert.equal(switchBody.source_preview_id, '1'.repeat(32))
  assert.equal(switchBody.album_id, 'alb_1')
  assert.ok(!nodes.get('importPackBlockedActions').classList.contains('hidden'))

  // 3. Click quick jump button -> closes modal and navigates to settings for alb_1
  const goBtn = nodes.get('importPackGoPolicyBtn')
  assert.ok(goBtn, 'expected importPackGoPolicyBtn')
  await goBtn.onclick()
  assert.ok(nodes.get('importPackModal').classList.contains('hidden'))
  assert.equal(app.state.activeNav, 'settings')
  assert.equal(app.state.policy.albumId, 'alb_1')

  // 4. Re-open, upload, then simulate 410 on target switch -> falls back to multipart re-upload
  nodes.get('openImportPackBtn').onclick()
  await nodes.get('importPackFileInput').onchange({ target: { files: [new Blob(['PK'], { type: 'application/zip' })] } })
  switchMode = 'expired'
  const beforeLen = requests.length
  await nodes.get('importPackTargetSelect').onchange({ target: { value: 'alb_1' } })
  assert.equal(requests.length, beforeLen + 2)
  assert.equal(requests[beforeLen].isJson, true)
  assert.equal(requests[beforeLen + 1].isJson, false)
})

test('V12-041-UX picker accepts zip drops and opens replacement picker', async () => {
  const { app, nodes } = loadConsoleApp({
    route: (url, opts) => baseRoute(url, opts, () => jsonResponse(200, { preview_id: 'e'.repeat(32) }), () => jsonResponse(200, {})),
  })
  await app.bootConsole()
  nodes.get('openImportPackBtn').onclick()
  const picker = nodes.get('packPicker')
  assert.equal(nodes.get('packFileName').textContent, '尚未选择文件')
  assert.equal(nodes.get('packChoose').textContent, '选择文件')
  const drop = name => picker.ondrop({ preventDefault() {}, dataTransfer: { files: [Object.assign(new Blob(['PK']), { name })] } })
  await drop('wrong.txt')
  assert.equal(app.state.packPreview.file, null)
  const pending = drop('photos.ZIP')
  assert.equal(nodes.get('packFileState').textContent, '校验中…')
  await pending
  assert.equal(nodes.get('packFileName').textContent, 'photos.ZIP')
  let clicked = false
  nodes.get('importPackFileInput').click = () => { clicked = true }
  picker.onclick({ target: nodes.get('packChoose') })
  assert.ok(clicked)
})
