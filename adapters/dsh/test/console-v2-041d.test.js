import test from 'node:test'
import assert from 'node:assert/strict'
import { loadConsoleApp, jsonResponse } from './ux01-console-harness.js'

function createBaseRoute({ onPreview, onImport, onDelete }) {
  return (url, options) => {
    if (url === '/manage/api/me') {
      return jsonResponse(200, {
        ok: true,
        pending: null,
        characters: [
          { character_id: 'ch_1', display_name: '林晚', album_id: 'alb_1', space_id: 'local-space' },
        ],
        albums: [
          { album_id: 'alb_1', character_id: 'ch_1', mode: 'standalone', timezone: 'Asia/Shanghai' },
        ],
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
    if (url === '/manage/api/character-packs/import') {
      return onImport(url, options)
    }
    if (url.startsWith('/manage/api/character-packs/previews/') && options && options.method === 'DELETE') {
      return onDelete ? onDelete(url, options) : jsonResponse(200, { ok: true })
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
}

function previewPayload(overrides = {}) {
  return {
    ok: true,
    preview_id: 'a'.repeat(32),
    pack_sha256: 'b'.repeat(64),
    display_name: '林晚',
    cover_preview_url: '/manage/api/character-packs/previews/' + 'a'.repeat(32) + '/cover',
    daily_count: 2,
    try_on_count: 1,
    total_count: 3,
    target_album_id: null,
    append_allowed: null,
    append_blocked_reason: null,
    duplicate_count: null,
    conflict_count: null,
    warnings: [],
    expires_at: '2026-12-22T12:00:00Z',
    ...overrides,
  }
}

test('V12-041-D: new character rename import shows success card and jumps to chat access page', async () => {
  const importPayloads = []
  const deletedUrls = []
  let createdNewChar = false
  const { app, nodes } = loadConsoleApp({
    route: (url, opts) => {
      if (url === '/manage/api/me' && createdNewChar) {
        return jsonResponse(200, {
          ok: true,
          pending: null,
          characters: [
            { character_id: 'ch_1', display_name: '林晚', album_id: 'alb_1', space_id: 'local-space' },
            { character_id: 'ch_new_1', display_name: '新林晚', album_id: 'alb_new_1', space_id: 'local-space' },
          ],
          albums: [
            { album_id: 'alb_1', character_id: 'ch_1', mode: 'standalone', timezone: 'Asia/Shanghai' },
            { album_id: 'alb_new_1', character_id: 'ch_new_1', mode: 'standalone', timezone: 'Asia/Shanghai' },
          ],
          bindings: [],
        })
      }
      return createBaseRoute({
        onPreview: () => jsonResponse(200, previewPayload()),
        onImport: (_url, importOpts) => {
          importPayloads.push(JSON.parse(importOpts.body))
          createdNewChar = true
          return jsonResponse(200, {
            ok: true,
            status: 'completed',
            mode: 'new',
            character_id: 'ch_new_1',
            album_id: 'alb_new_1',
            display_name: '新林晚',
            added: 3,
            skipped: 0,
            failed: 0,
            conflict: 0,
            resume_token: '',
            items: [
              { file: 'photos/1.png', purpose: 'daily', status: 'added' },
            ],
          })
        },
        onDelete: (delUrl) => {
          deletedUrls.push(delUrl)
          return jsonResponse(200, { ok: true })
        },
      })(url, opts)
    },
  })

  await app.bootConsole()
  nodes.get('openImportPackBtn').onclick()
  await nodes.get('importPackFileInput').onchange({
    target: { files: [new Blob(['PK'], { type: 'application/zip' })] },
  })

  assert.equal(nodes.get('importPackConfirmBtn').disabled, false)
  assert.equal(nodes.get('importPackNewNameInput').value, '林晚')
  nodes.get('importPackNewNameInput').oninput({ target: { value: '新林晚' } })

  await nodes.get('importPackConfirmBtn').onclick()
  assert.equal(importPayloads.length, 1)
  assert.equal(importPayloads[0].mode, 'new')
  assert.equal(importPayloads[0].display_name, '新林晚')
  assert.ok(importPayloads[0].idempotency_key)

  assert.ok(!nodes.get('importPackOutcome').classList.contains('hidden'))
  assert.match(nodes.get('importPackOutcomeTitle').textContent, /导入完成/)
  assert.match(nodes.get('importPackOutcomeActions').innerHTML, /前往开启聊天接入/)
  assert.equal(deletedUrls.length, 0, 'completed import already consumed server staging')

  // Background character list and modal target dropdown must refresh immediately without manual F5 or clicking go-access.
  assert.match(nodes.get('view-albums').innerHTML, /新林晚/, 'background character list must immediately include newly imported character')
  assert.match(nodes.get('importPackTargetSelect').innerHTML, /新林晚/, 'target select must immediately include newly imported character')

  // Clicking go-access jumps directly to access tab for the newly created album.
  assert.ok(nodes.get('importPackGoAccessBtn'))
  await nodes.get('importPackGoAccessBtn').onclick()
  assert.equal(app.state.activeNav, 'access')
  assert.equal(app.state.access.albumId, 'alb_new_1')
  assert.ok(nodes.get('importPackModal').classList.contains('hidden'))
})

test('V12-041-D: append mode confirmation and 409 append_blocked / 409 album_changed / 410 handling', async () => {
  let importStatus = 200
  let importBody = {
    ok: true,
    status: 'completed',
    mode: 'append',
    character_id: 'ch_1',
    album_id: 'alb_1',
    added: 1,
    skipped: 1,
    failed: 0,
    conflict: 0,
    resume_token: '',
    items: [],
  }
  let seenBody = null
  const { app, nodes } = loadConsoleApp({
    route: createBaseRoute({
      onPreview: () => jsonResponse(200, previewPayload({
        target_album_id: 'alb_1',
        append_allowed: true,
        duplicate_count: 1,
        conflict_count: 0,
      })),
      onImport: (_url, opts) => {
        seenBody = JSON.parse(opts.body)
        return jsonResponse(importStatus, importBody)
      },
    }),
  })

  await app.bootConsole()
  nodes.get('openImportPackBtn').onclick()
  nodes.get('importPackTargetSelect').onchange({ target: { value: 'alb_1' } })
  await nodes.get('importPackFileInput').onchange({
    target: { files: [new Blob(['PK'], { type: 'application/zip' })] },
  })

  assert.equal(nodes.get('importPackModeAppend').disabled, false)
  nodes.get('importPackModeAppend').onchange()

  // 1. 409 append_blocked disables append and displays exact differentiated policy message
  importStatus = 409
  importBody = { error: { code: 'append_blocked', field: 'sharing_enabled' } }
  await nodes.get('importPackConfirmBtn').onclick()
  assert.equal(seenBody.mode, 'append')
  assert.equal(seenBody.album_id, 'alb_1')
  assert.equal(nodes.get('importPackModeAppend').disabled, true)
  assert.equal(
    nodes.get('importPackError').textContent,
    '当前相册的「允许在聊天中分享照片」开关处于开启状态（即使未绑定聊天会话也会阻止追加）。请先在「相册策略」中关闭该开关，或直接导入为新角色。',
  )
  assert.ok(nodes.get('importPackBlocked').innerHTML.includes('当前暂不可追加'))
  assert.ok(nodes.get('importPackBlocked').innerHTML.includes('当前相册的「允许在聊天中分享照片」开关处于开启状态（即使未绑定聊天会话也会阻止追加）。请先在「相册策略」中关闭该开关，或直接导入为新角色。'))

  // 2. 409 album_changed clears stale preview
  importStatus = 409
  importBody = { error: { code: 'album_changed' } }
  await nodes.get('importPackConfirmBtn').onclick()
  assert.match(nodes.get('importPackError').textContent, /重新预览/)
  assert.equal(app.state.packPreview.previewId, '')

  // 3. Re-preview and test 410 preview_expired
  await nodes.get('importPackFileInput').onchange({
    target: { files: [new Blob(['PK'], { type: 'application/zip' })] },
  })
  importStatus = 410
  importBody = { error: { code: 'preview_expired' } }
  await nodes.get('importPackConfirmBtn').onclick()
  assert.match(nodes.get('importPackError').textContent, /过期/)
  assert.equal(app.state.packPreview.previewId, '')
})

test('V12-041-D: partial import renders resume button and sends matching resume_token and idempotency_key', async () => {
  const calls = []
  const { app, nodes } = loadConsoleApp({
    route: createBaseRoute({
      onPreview: () => jsonResponse(200, previewPayload()),
      onImport: (_url, opts) => {
        const body = JSON.parse(opts.body)
        calls.push(body)
        if (calls.length === 1) {
          return jsonResponse(200, {
            ok: true,
            status: 'partial',
            mode: 'new',
            character_id: 'ch_new_9',
            album_id: 'alb_new_9',
            added: 1,
            skipped: 0,
            failed: 1,
            conflict: 0,
            resume_token: 'f'.repeat(32),
            items: [
              { file: 'photos/1.png', purpose: 'daily', status: 'added' },
              { file: 'photos/2.png', purpose: 'daily', status: 'failed', reason_code: 'core_write_failed' },
            ],
          })
        }
        return jsonResponse(200, {
          ok: true,
          status: 'completed',
          mode: 'new',
          character_id: 'ch_new_9',
          album_id: 'alb_new_9',
          added: 2,
          skipped: 0,
          failed: 0,
          conflict: 0,
          resume_token: '',
          items: [
            { file: 'photos/1.png', purpose: 'daily', status: 'added' },
            { file: 'photos/2.png', purpose: 'daily', status: 'added' },
          ],
        })
      },
    }),
  })

  await app.bootConsole()
  nodes.get('openImportPackBtn').onclick()
  await nodes.get('importPackFileInput').onchange({
    target: { files: [new Blob(['PK'], { type: 'application/zip' })] },
  })
  await nodes.get('importPackConfirmBtn').onclick()

  assert.equal(calls.length, 1)
  assert.ok(nodes.get('importPackResumeBtn'), 'resume button must be shown on partial import')
  assert.equal(app.state.packPreview.previewId, 'a'.repeat(32), 'previewId must be retained for resume')

  await nodes.get('importPackResumeBtn').onclick()
  assert.equal(calls.length, 2)
  assert.equal(calls[1].idempotency_key, calls[0].idempotency_key)
  assert.equal(calls[1].resume_token, 'f'.repeat(32))
  assert.match(nodes.get('importPackOutcomeTitle').textContent, /导入完成/)
  assert.equal(app.state.packPreview.previewId, '', 'previewId cleared once completed')
})

test('V12-041-D D-B05: blank display_name disables confirm, in-flight import locks selectors, and late responses never overwrite newer preview', async () => {
  let resolveFirstImport
  let previewSeq = 0
  const { app, nodes } = loadConsoleApp({
    route: createBaseRoute({
      onPreview: () => {
        previewSeq += 1
        const id = String(previewSeq).repeat(32)
        return jsonResponse(200, previewPayload({
          preview_id: id,
          display_name: previewSeq === 1 ? '旧角色' : '新角色',
          cover_preview_url: '/manage/api/character-packs/previews/' + id + '/cover',
        }))
      },
      onImport: () => new Promise((resolve) => {
        resolveFirstImport = resolve
      }),
    }),
  })

  await app.bootConsole()
  nodes.get('openImportPackBtn').onclick()
  await nodes.get('importPackFileInput').onchange({
    target: { files: [new Blob(['PK'], { type: 'application/zip' })] },
  })

  // 1. Blank display_name disables confirm button immediately.
  nodes.get('importPackNewNameInput').oninput({ target: { value: '   ' } })
  assert.equal(nodes.get('importPackConfirmBtn').disabled, true)
  nodes.get('importPackNewNameInput').oninput({ target: { value: '旧角色' } })
  assert.equal(nodes.get('importPackConfirmBtn').disabled, false)

  // 2. While import is in flight, file/target/mode/name controls are disabled and progress bar/spinner are shown.
  const importPromise = nodes.get('importPackConfirmBtn').onclick()
  assert.equal(nodes.get('importPackFileInput').disabled, true)
  assert.equal(nodes.get('packChoose').disabled, true)
  const original = app.state.packPreview.file
  nodes.get('packPicker').ondrop({ preventDefault() {}, dataTransfer: { files: [{ name: 'blocked.zip' }] } })
  assert.equal(app.state.packPreview.file, original)
  assert.equal(nodes.get('importPackTargetSelect').disabled, true)
  assert.equal(nodes.get('importPackModeNew').disabled, true)
  assert.equal(nodes.get('importPackNewNameInput').disabled, true)
  assert.equal(nodes.get('importPackConfirmBtn').textContent, '导入中…')
  assert.ok(!nodes.get('importPackProgress').classList.contains('hidden'), 'import progress box must be visible while importing')
  assert.match(nodes.get('importPackProgressText').textContent, /正在导入 3 张照片到相册/)

  // 3. Reopening modal and loading a newer preview invalidates the late import response.
  nodes.get('openImportPackBtn').onclick()
  await nodes.get('importPackFileInput').onchange({
    target: { files: [new Blob(['PK'], { type: 'application/zip' })] },
  })
  const newerPreviewId = app.state.packPreview.previewId
  assert.equal(newerPreviewId, '2'.repeat(32))

  resolveFirstImport(jsonResponse(200, {
    ok: true,
    status: 'completed',
    mode: 'new',
    character_id: 'ch_old',
    album_id: 'alb_old',
    added: 1,
    skipped: 0,
    failed: 0,
    conflict: 0,
    resume_token: '',
    items: [],
  }))
  await importPromise

  // Late response must not wipe newer preview or overwrite display name / outcome.
  assert.equal(app.state.packPreview.previewId, newerPreviewId)
  assert.equal(app.state.packPreview.importResult, null)
  assert.equal(nodes.get('importPackDisplayName').textContent, '新角色')
})

test('V12-041-D polish: append & partial (added > 0) imports refresh background photo counts immediately and export button shows loading spinner', async () => {
  let dailyCount = 0
  let resolveExport
  const { app, nodes } = loadConsoleApp({
    route: (url, opts) => {
      if (url === '/manage/api/albums/alb_1/character-pack') {
        return new Promise((resolve) => {
          resolveExport = resolve
        })
      }
      if (url === '/manage/api/albums/alb_1/photos/search') {
        const body = opts && opts.body ? JSON.parse(opts.body) : {}
        const items = body.purpose === 'daily'
          ? Array.from({ length: dailyCount }, (_, i) => ({ photo_id: `p_${i}`, version_id: `v_${i}`, visual_summary: `图${i}` }))
          : []
        return jsonResponse(200, { data: { match: 'exact', items, visible_count: items.length, next_cursor: '' } })
      }
      return createBaseRoute({
        onPreview: () => jsonResponse(200, previewPayload({
          target_album_id: 'alb_1',
          append_allowed: true,
          duplicate_count: 0,
          conflict_count: 0,
        })),
        onImport: () => {
          dailyCount = 2
          return jsonResponse(200, {
            ok: true,
            status: 'partial',
            mode: 'append',
            character_id: 'ch_1',
            album_id: 'alb_1',
            added: 2,
            skipped: 0,
            failed: 1,
            conflict: 0,
            resume_token: 'e'.repeat(32),
            items: [
              { file: 'photos/1.png', purpose: 'daily', status: 'added' },
              { file: 'photos/2.png', purpose: 'daily', status: 'added' },
              { file: 'photos/3.png', purpose: 'daily', status: 'failed', reason_code: 'core_write_failed' },
            ],
          })
        },
      })(url, opts)
    },
  })

  await app.bootConsole()
  nodes.get('openImportPackBtn').onclick()
  assert.match(nodes.get('importPackTargetSelect').innerHTML, /林晚（0 张）/)

  nodes.get('importPackTargetSelect').onchange({ target: { value: 'alb_1' } })
  await nodes.get('importPackFileInput').onchange({
    target: { files: [new Blob(['PK'], { type: 'application/zip' })] },
  })
  nodes.get('importPackModeAppend').onchange()
  await nodes.get('importPackConfirmBtn').onclick()

  // Even on partial import (added > 0), counts in both background view and target select update immediately.
  assert.match(nodes.get('importPackTargetSelect').innerHTML, /林晚（2 张）/)
  assert.match(nodes.get('view-albums').innerHTML, /日常 2/)
  assert.ok(nodes.get('importPackProgress').classList.contains('hidden'))

  // Export button displays spinner + loading text while in flight.
  await nodes.get('importPackCancelBtn').onclick()
  app.state.selectedAlbumId = 'alb_1'
  app.state.albumDetailOpen = true
  app.renderAlbums()
  const exportPromise = nodes.get('detailExportPackBtn').onclick()
  const busyHtml = nodes.get('view-albums').innerHTML
  assert.match(busyHtml, /tk-spinner sm/)
  assert.match(busyHtml, /正在打包导出…/)
  assert.match(nodes.get('toast').textContent || '', /正在打包导出角色包/)

  resolveExport(jsonResponse(409, { error: { code: 'empty_pack' } }))
  await exportPromise
  assert.doesNotMatch(nodes.get('view-albums').innerHTML, /正在打包导出…/)
})
