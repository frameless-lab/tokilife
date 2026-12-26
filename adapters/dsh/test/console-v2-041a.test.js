import test from 'node:test'
import assert from 'node:assert/strict'
import { loadConsoleApp, jsonResponse } from './ux01-console-harness.js'

function baseRoute(url, legacyStatusResponse) {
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
    return jsonResponse(200, legacyStatusResponse)
  }
  if (url === '/manage/api/legacy-album/probe') {
    throw new Error('console boot must NOT call legacy-album/probe')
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

test('V12-041-A: home hides old import button and calls read-only status, normal state shows zero banner/card', async () => {
  for (const status of ['idle', 'running', 'none', 'completed']) {
    const called = []
    const { app, nodes } = loadConsoleApp({
      route: (url) => {
        called.push(url)
        return baseRoute(url, {
          ok: true,
          status,
          completed: status === 'none' || status === 'completed',
          completed_at: '',
          updated_at: '',
          reason_code: '',
          retryable: false,
          roles: [],
        })
      },
    })
    await app.bootConsole()
    assert.ok(called.includes('/manage/api/legacy-album/status'), `must call status API for ${status}`)
    assert.ok(!called.includes('/manage/api/legacy-album/probe'), `must not call probe for ${status}`)

    const homeHTML = nodes.get('view-albums').innerHTML
    assert.ok(!homeHTML.includes('id="openImportRoleBtn"'), `old import button must be hidden for ${status}`)
    assert.ok(!homeHTML.includes('id="legacyAlbumBanner"'), `legacy banner must not appear for ${status}`)

    app.renderSystem()
    const sysHTML = nodes.get('view-system').innerHTML
    assert.ok(!sysHTML.includes('id="sysCardLegacyUpgrade"'), `system card must stay hidden for normal state ${status}`)
  }
})

test('V12-041-A: abnormal states show sanitized card only in System Settings', async () => {
  for (const [status, reasonCode] of [
    ['partial', 'content_conflict'],
    ['blocked', 'sharing_enabled'],
    ['failed', 'core_unavailable'],
  ]) {
    const { app, nodes } = loadConsoleApp({
      route: (url) => baseRoute(url, {
        ok: true,
        status,
        completed: false,
        completed_at: '',
        updated_at: '2026-12-22T05:00:00Z',
        reason_code: reasonCode,
        retryable: status === 'failed',
        roles: [{
          display_name: '林晚',
          scanned: 37,
          previously_verified: 36,
          added: 0,
          pending: 1,
          reason_code: reasonCode,
          retryable: status === 'failed',
        }],
      }),
    })
    await app.bootConsole()
    const homeHTML = nodes.get('view-albums').innerHTML
    assert.ok(!homeHTML.includes('id="legacyAlbumBanner"'), `home must not show banner for ${status}`)
    assert.ok(!homeHTML.includes('id="openImportRoleBtn"'), `home must keep old button hidden for ${status}`)

    app.renderSystem()
    const sysHTML = nodes.get('view-system').innerHTML
    assert.ok(sysHTML.includes('id="sysCardLegacyUpgrade"'), `system settings must show card for ${status}`)
    assert.ok(sysHTML.includes('林晚'), `system settings must show role display_name for ${status}`)
    assert.ok(sysHTML.includes('扫描 37'), `system settings must show role counts for ${status}`)
    assert.ok(!sysHTML.includes('C:\\'), 'must never leak local paths')
  }
})
