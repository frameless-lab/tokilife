// Studio-S2 P2-6: Embedded studio target character selector offers "+ 新建角色…"
// (even when empty), restores prior selection when picked, opens create modal,
// selects the newly created album upon completion, stays on studio view, and
// preserves mounted #studioCanvas draft state.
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
    return jsonResponse(200, {
      ok: true,
      album_id: parsed.searchParams.get('album_id') || '',
      host_state: 'unbound',
      action: 'create_link',
      can_confirm: false,
      target: { album_id: parsed.searchParams.get('album_id') || '', granted: false, scopes: [] },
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

test('Studio-S2 P2-6: selecting __create_new__ in #studioAlbumSelect restores prior value, creates album, selects it, and stays in studio preserving #studioCanvas', async () => {
  const chars = [
    { character_id: 'c_old', display_name: '阿渔', album_id: 'alb_old', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
  ]
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url === '/manage/api/characters' && opts.method === 'POST') {
      const body = JSON.parse(opts.body)
      const ch = { character_id: 'c_new', display_name: body.display_name, album_id: '' }
      chars.push(ch)
      return jsonResponse(201, { data: ch })
    }
    if (url === '/manage/api/characters/c_new/album' && opts.method === 'PUT') {
      const created = chars.find((c) => c.character_id === 'c_new')
      created.album_id = 'alb_new'
      created.mode = 'standalone'
      created.timezone = 'Asia/Shanghai'
      created.album_revision = 1
      return jsonResponse(201, { data: { character_id: 'c_new', album_id: 'alb_new', mode: 'standalone', timezone: 'Asia/Shanghai', revision: 1 } })
    }
    if (url.endsWith('/photos/search')) return jsonResponse(200, { data: { match: 'exact', items: [], visible_count: 0, next_cursor: '' } })
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.system.tzSessionOverride = { mode: 'manual', timezone: 'Asia/Shanghai' }
  app.state.activeNav = 'studio'
  app.state.selectedAlbumId = 'alb_old'
  app.renderStudio()

  // Simulate mounted studio canvas draft marker that must survive toolbar re-render & modal flow.
  const canvas = nodes.get('studioCanvas')
  canvas.dataset.draftMarker = 'keep-my-draft'

  const toolbarHtml = nodes.get('studioToolbarHost').innerHTML
  assert.ok(toolbarHtml.includes('value="__create_new__"'), '#studioAlbumSelect must include __create_new__ option')
  assert.ok(toolbarHtml.includes('+ 新建角色'), '#studioAlbumSelect must label create option clearly')

  const sel = nodes.get('studioAlbumSelect')
  sel.value = '__create_new__'
  sel.onchange({ target: sel })

  assert.equal(sel.value, 'alb_old', 'selecting __create_new__ must immediately restore prior selectedAlbumId')
  assert.equal(app.state.selectedAlbumId, 'alb_old', 'state.selectedAlbumId must not become __create_new__')
  assert.equal(nodes.get('createAlbumModal').classList.contains('hidden'), false, 'selecting __create_new__ must open createAlbumModal')

  app.state.create.name = '星澜'
  await app.submitCreateAlbum()

  assert.equal(app.state.activeNav, 'studio', 'creating character from studio must stay on studio view')
  assert.equal(app.state.selectedAlbumId, 'alb_new', 'newly created character album must become selected')
  assert.equal(nodes.get('studioCanvas'), canvas, '#studioCanvas element must not be replaced')
  assert.equal(nodes.get('studioCanvas').dataset.draftMarker, 'keep-my-draft', '#studioCanvas draft must stay alive')
  assert.ok(nodes.get('studioToolbarHost').innerHTML.includes('星澜'), 'studio toolbar must reflect newly created character')
})

test('Studio-S2 P2-6: empty albums state keeps #studioAlbumSelect enabled so + 新建角色… is directly actionable', async () => {
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: [] })
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.activeNav = 'studio'
  app.renderStudio()

  const html = nodes.get('studioToolbarHost').innerHTML
  assert.ok(html.includes('id="studioAlbumSelect"'), 'select must render')
  assert.ok(!html.includes('id="studioAlbumSelect" aria-label="选择保存成片的角色相册" disabled'), 'empty state must not disable #studioAlbumSelect')
  assert.ok(html.includes('value="__create_new__"'), 'empty state must expose __create_new__ option')
})
