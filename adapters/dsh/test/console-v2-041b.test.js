import test from 'node:test'
import assert from 'node:assert/strict'
import { loadConsoleApp, jsonResponse } from './ux01-console-harness.js'

function baseRoute(url, exportHandler) {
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
  if (url === '/manage/api/albums/alb_1/character-pack') {
    return exportHandler(url)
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

test('V12-041-B: detail page renders export button without profile selector and handles sanitized errors', async () => {
  let exportCalled = 0
  const { app, nodes } = loadConsoleApp({
    route: (url) =>
      baseRoute(url, () => {
        exportCalled += 1
        return jsonResponse(409, { error: { code: 'empty_pack', reason: 'album has no active photos' } })
      }),
  })
  await app.bootConsole()
  app.state.selectedAlbumId = 'alb_1'
  app.state.albumDetailOpen = true
  app.renderAlbums()

  const html = nodes.get('view-albums').innerHTML
  assert.match(html, /id="detailExportPackBtn"/)
  assert.match(html, /导出角色包/)
  assert.doesNotMatch(html, /profile=full|选择导出规格/)
  assert.match(html, /class="btn ghost" id="detailExportPackBtn"/)

  const btn = nodes.get('detailExportPackBtn')
  assert.ok(btn && typeof btn.onclick === 'function', 'detailExportPackBtn onclick must be bound')
  await btn.onclick()
  assert.equal(exportCalled, 1)
  assert.match(nodes.get('toast').textContent || '', /没有可导出/)

  for (const [code, expected] of [
    ['unsafe_media', /隐私信息/],
    ['album_changed', /发生变化/],
  ]) {
    const sub = loadConsoleApp({
      route: (url) => baseRoute(url, () => jsonResponse(code === 'unsafe_media' ? 422 : 409, { error: { code } })),
    })
    await sub.app.bootConsole()
    sub.app.state.selectedAlbumId = 'alb_1'
    sub.app.state.albumDetailOpen = true
    sub.app.renderAlbums()
    await sub.nodes.get('detailExportPackBtn').onclick()
    assert.match(sub.nodes.get('toast').textContent || '', expected)
  }
})

test('V12-041-B: clicking export downloads ZIP attachment with parsed filename and shows success toast', async () => {
  const createdUrls = []
  const revokedUrls = []
  const clickedLinks = []
  let exportCalls = 0
  const zipPayload = new Uint8Array([0x50, 0x4b, 0x03, 0x04, 0x14, 0x00])

  const { app, nodes, context, document } = loadConsoleApp({
    route: (url) =>
      baseRoute(url, () => {
        exportCalls += 1
        return new Response(zipPayload, {
          status: 200,
          headers: {
            'Content-Type': 'application/zip',
            'Cache-Control': 'private, no-store',
            'Content-Disposition': `attachment; filename="character-pack.zip"; filename*=UTF-8''%E6%9E%97%E6%99%9A-pack.zip`,
          },
        })
      }),
  })

  const origCreate = context.URL.createObjectURL
  const origRevoke = context.URL.revokeObjectURL
  const origCreateElement = document.createElement.bind(document)
  const appended = []
  const removed = []
  document.body.appendChild = (el) => { appended.push(el); return el }
  document.body.removeChild = (el) => { removed.push(el); return el }
  document.createElement = (tag) => {
    const el = origCreateElement(tag)
    if (String(tag).toLowerCase() === 'a') {
      el.click = () => clickedLinks.push({ href: el.href, download: el.download })
    }
    return el
  }
  context.URL.createObjectURL = (blob) => {
    const u = `blob:mock-pack-${createdUrls.length + 1}`
    createdUrls.push({ url: u, size: blob.size })
    return u
  }
  context.URL.revokeObjectURL = (u) => revokedUrls.push(u)

  try {
    await app.bootConsole()
    app.state.selectedAlbumId = 'alb_1'
    app.state.albumDetailOpen = true
    app.renderAlbums()
    const btn = nodes.get('detailExportPackBtn')
    await btn.onclick()

    assert.equal(exportCalls, 1)
    assert.equal(createdUrls.length, 1)
    assert.equal(createdUrls[0].size, zipPayload.byteLength)
    assert.equal(clickedLinks.length, 1)
    assert.equal(clickedLinks[0].href, 'blob:mock-pack-1')
    assert.equal(clickedLinks[0].download, '林晚-pack.zip')
    assert.equal(appended.length, 1)
    assert.equal(removed.length, 1)
    assert.match(nodes.get('toast').textContent || '', /已开始下载角色包/)
  } finally {
    context.URL.createObjectURL = origCreate
    context.URL.revokeObjectURL = origRevoke
    document.createElement = origCreateElement
  }
})
