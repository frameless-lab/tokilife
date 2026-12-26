import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { loadConsoleApp, makeElement, jsonResponse } from './ux01-console-harness.js'

const file = name => readFileSync(new URL('../../../internal/manage/webui/static/' + name, import.meta.url), 'utf8')
const submit = nodes => nodes.get('lifeForm').onsubmit({ preventDefault() {} })
const role = (nodes, action) => {
  let stopped = false
  nodes.get('view-albums').onclick({
    target: { closest: () => ({ dataset: { roleAction: action, roleId: 'c' } }) },
    stopPropagation() { stopped = true },
  })
  assert.ok(stopped)
}
async function fixture({ failure, current, blank, warning } = {}) {
  const writes = []
  const c = { character_id: 'c', display_name: '林', revision: 7, active_grant_count: 2 }
  if (!blank) c.album_id = 'a'
  if (current) c.cover_version_id = 'v'
  const bin = {
    counts: { total: 2 }, recycle_bin_revision: 'snap',
    characters: [{ character_id: 'd', display_name: '青', delete_batch_id: 'batch' }],
    photos: [{ character_id: 'd', version_id: 'gone', album_id: 'a', character_in_recycle_bin: true, original_available: false }],
  }
  let reads = 0
  const env = loadConsoleApp({ route(url, opts) {
    if (url.endsWith('/character-packs/import')) return jsonResponse(200, { ok: true, status: 'completed', mode: 'new', added: 1, warnings: [warning] })
    if (url.endsWith('/me')) return jsonResponse(200, { characters: [c], pending: null })
    if (url.endsWith('/recycle-bin')) {
      reads++
      return jsonResponse(200, { data: bin })
    }
    if (url.endsWith('/search')) return jsonResponse(200, { data: { items: [], visible_count: 3 } })
    if (opts.method !== 'GET') {
      writes.push({ url, ...opts, body: JSON.parse(opts.body) })
      if (failure) return jsonResponse(failure[0], { error: { code: failure[1] } })
    }
    return jsonResponse(200, { data: {} })
  } })
  env.window.setTimeout = () => 0
  await env.app.loadMe()
  env.app.state.loading = false
  env.app.renderAlbums()
  return { ...env, writes, reads: () => reads }
}

test('S3 card rename trims, validates and sends only display_name with profile revision', async () => {
  const { nodes, writes, reads } = await fixture()
  const html = nodes.get('view-albums').innerHTML
  assert.match(html, /data-role-action="rename"/)
  assert.match(html, /data-role-action="delete"/)
  role(nodes, 'rename')
  nodes.get('lifeName').value = 'x'.repeat(65)
  await submit(nodes)
  assert.equal(writes.length, 0)
  nodes.get('lifeName').value = '  新名字  '
  await submit(nodes)
  const [r] = writes
  assert.equal(r.url, '/manage/api/characters/c')
  assert.equal(r.method, 'PATCH')
  assert.equal(r.headers['If-Match'], '"7"')
  assert.ok(r.headers['Idempotency-Key'])
  assert.equal(r.headers['X-Tokilife-CSRF'], 'test-csrf')
  assert.deepEqual(r.body, { display_name: '新名字' })
  assert.equal(reads(), 0)
})

test('S3 profile conflict refreshes without blind retry', async () => {
  const { nodes, writes, reads } = await fixture({ failure: [412, 'revision_conflict'] })
  role(nodes, 'rename')
  await submit(nodes)
  assert.equal(writes.length, 1)
  assert.equal(reads(), 0)
  assert.match(nodes.get('toast').textContent, /已变化/)
})

for (const current of [false, true]) test('S3 cover independent PATCH current=' + current, async () => {
  const { app, nodes, writes, reads } = await fixture({ current })
  if (current) assert.match(nodes.get('view-albums').innerHTML, /albums\/a\/photos\/v\/media/)
  const album = app.state.albums[0]
  album.photos = [{ photo_id: 'p', version_id: 'v', purpose: 'daily', photoUrl: 'test' }]
  app.openLightbox(album, 'v')
  assert.equal(nodes.get('currentCover').hidden, !current)
  await nodes.get('lightboxCover').click()
  assert.equal(writes[0].headers['If-Match'], '"7"')
  assert.deepEqual(writes[0].body, { cover: current ? null : { photo_id: 'p', version_id: 'v' } })
  assert.equal(reads(), 0)
})

for (const blank of [false, true]) test('S3 delete confirms correct mode blank=' + blank, async () => {
  const { app, nodes, writes } = await fixture({ blank })
  if (!blank) app.state.albums[0].visibleCount = 3
  role(nodes, 'delete')
  if (!blank) assert.match(nodes.get('lifeCopy').textContent, /3 张.*2 个.*解除.*关闭聊天共享与自动补图/)
  await submit(nodes)
  assert.equal(writes[0].method, 'DELETE')
  assert.equal(writes[0].body.expected_mode, blank ? 'direct_deleted' : 'moved_to_recycle_bin')
  assert.equal(writes[0].body.confirm_disconnect_bindings, true)
})

test('S3 hidden references require new confirmation instead of silently changing mode', async () => {
  const { nodes, writes } = await fixture({ blank: true, failure: [409, 'delete_mode_changed'] })
  role(nodes, 'delete')
  await submit(nodes)
  assert.equal(writes.length, 1)
  assert.equal(nodes.get('lifeSubmit').textContent, '移入回收站')
})

async function openBin(opts) {
  const env = await fixture(opts)
  const host = env.document.getElementById('view-recycle')
  const restore = makeElement()
  restore.dataset.restore = '0'
  host.querySelectorAll = s => s === '[data-restore]' ? [restore] : []
  env.app.switchNav('recycle')
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(env.nodes.get('binCount').textContent, '2')
  assert.match(host.innerHTML, /原件缺失/)
  assert.doesNotMatch(host.innerHTML, /<img/)
  return { ...env, restore }
}

test('S3 restore binds original batch and linked photo requires explicit confirmation', async () => {
  const { nodes, restore, writes } = await openBin()
  restore.click()
  assert.match(nodes.get('lifeCopy').textContent, /共享与自动补图关闭/)
  await submit(nodes)
  assert.deepEqual(writes[0].body, { delete_batch_id: 'batch' })
  nodes.get('binPhotos').click()
  restore.click()
  assert.equal(nodes.get('lifeSubmit').textContent, '连同原角色一并恢复')
  await submit(nodes)
  assert.deepEqual(writes[1].body, { restore_character: true })
  assert.match(writes[1].url, /photos\/gone\/restore$/)
})

test('S3 purge all pins snapshot, discloses retention and refreshes on conflict', async () => {
  const { nodes, writes, reads } = await openBin({ failure: [409, 'recycle_bin_changed'] })
  nodes.get('binClear').click()
  assert.match(nodes.get('lifeCopy').textContent, /无法恢复.*不会删除你硬盘上的原始图片文件/)
  await submit(nodes)
  assert.deepEqual(writes[0].body, { scope: 'all', recycle_bin_revision: 'snap' })
  assert.equal(reads(), 2)
  assert.match(nodes.get('toast').textContent, /回收站已变化/)
})

for (const [code, message] of [['cover_revision_conflict', /已保留/], ['cover_not_applied', /未能设置/]]) {
  test('S3 successful import with ' + code, async () => {
    const { app, nodes } = await fixture({ warning: code })
    Object.assign(app.state.packPreview, { open: true, displayName: '青', previewId: 'preview', result: { display_name: '青' } })
    await nodes.get('importPackConfirmBtn').click()
    assert.equal(app.state.packPreview.error, '')
    assert.match(nodes.get('importPackOutcomeTitle').textContent, /导入完成/)
    assert.equal(nodes.get('packCoverNote').hidden, false)
    assert.match(nodes.get('packCoverNote').textContent, message)
  })
}

for (const [status, code, copy] of [[409, 'original_unavailable', /原始图片/], [409, 'photo_version_conflict', /新版本/], [410, 'character_purged', /彻底删除/]]) {
  test('S3 restore error ' + code, async () => {
    const { nodes, restore } = await openBin({ failure: [status, code] })
    nodes.get('binPhotos').click()
    restore.click()
    await submit(nodes)
    assert.match(nodes.get('toast').textContent, copy)
  })
}

test('S3 pack cover warnings remain neutral and preview controls stay available', () => {
  const js = file('app.js')
  assert.match(js, /cover_revision_conflict.*cover_not_applied/)
  assert.match(js, /导入期间角色资料已更新/)
  assert.match(js, /source_preview_id/)
  assert.match(js, /id="importPackGoPolicyBtn"/)
  assert.match(file('index.html'), /class="life-note" id="packCoverNote"/)
  for (const name of ['index.html', 'app.js', 'styles.css']) assert.doesNotMatch(file(name), /--warn|badge warn/)
})
