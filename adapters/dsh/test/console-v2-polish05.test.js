import assert from 'node:assert/strict'
import test from 'node:test'
import { readFileSync } from 'node:fs'
import { loadConsoleApp, makeElement } from './ux01-console-harness.js'

const read = name => readFileSync(new URL('../../../internal/manage/webui/static/' + name, import.meta.url), 'utf8')
const css = read('styles.css')
const html = read('index.html')
const setup = () => loadConsoleApp({ route: () => assert.fail('unexpected request') })

test('033 sidebar and native keyboard-accessible breadcrumb both leave detail', () => {
  const { app, nodes, document } = setup()
  const nav = makeElement()
  nav.dataset.nav = 'albums'
  document.querySelectorAll = sel => sel === '.nav-item[data-nav]' ? [nav] : []
  app.bindStaticEvents()
  app.state.loading = false
  for (const button of [nav, nodes.get('crumbCurrent')]) {
    app.state.albumDetailOpen = true
    app.updateHeader()
    assert.equal(nodes.get('crumbCurrent').textContent, '← 角色管理')
    button.click()
    assert.equal(app.state.albumDetailOpen, false)
    assert.equal(nodes.get('crumbCurrent').textContent, '角色管理')
    assert.equal(nodes.get('crumbTrail').textContent, '')
  }
  assert.match(html, /<button [^>]*id="crumbCurrent" type="button"/)
  assert.match(css, /\.crumb-btn:focus-visible/)
})

test('034 tall and wide photos use contain and zoom exits one layer at a time', () => {
  const { app, nodes, listeners } = setup()
  const dialog = nodes.get('photoZoom')
  dialog.showModal = () => { dialog.open = true }
  dialog.close = () => { dialog.open = false; dialog.onclose() }
  let restored = 0
  nodes.get('photoZoomBtn').focus = () => restored++
  for (const [width, height] of [[300, 2400], [2400, 300]]) {
    const photoUrl = 'blob:test-' + width
    app.openLightbox({ albumId: 'a', photos: [{ version_id: 'v', photoUrl, width, height }] }, 'v')
    nodes.get('photoZoomBtn').click()
    assert.equal(dialog.open, true)
    assert.equal(nodes.get('photoZoomImg').src, photoUrl)
    if (width > height) dialog.click()
    else listeners.keydown[0]({ key: 'Escape', preventDefault() {} })
    assert.equal(dialog.open, false)
    assert.equal(nodes.get('lightboxModal').classList.contains('hidden'), false)
  }
  assert.equal(restored, 2)
  assert.match(css, /#lightboxImg\s*\{[^}]*max-height: 68vh;[^}]*object-fit: contain/)
  assert.match(css, /#photoZoomImg\s*\{[^}]*object-fit: contain/)
})

test('035 neutral pill and centered narrow views', () => {
  const active = css.match(/\.nav-item\.active\s*\{([^}]+)\}/)[1]
  assert.match(active, /border-radius: 999px/)
  assert.doesNotMatch(active, /inset|border-left/)
  assert.match(css, /\.view\[data-view="access"\],\s*\.view\[data-view="settings"\],\s*\.view\[data-view="system"\] \{ margin-inline: auto;/)
})

test('036 truncated image fragments disappear and usage values occupy a separate row', () => {
  const { app } = setup()
  for (const fragment of ['![ 照片](C:/Users/foo/bar', '![ 照片]([图片]', '[图](file:///tmp/x', '![图](https://example.org/a)']) {
    assert.equal(app.cleanSessionPreview('看 ' + fragment), '看 [图片]')
  }
  assert.match(css, /\.metric-box \{[^}]*display: grid;[^}]*gap: 6px/)
})

test('037 step 5 ends on the collapsed completion indicator', () => {
  const { app, nodes, window } = setup()
  window.requestAnimationFrame = () => {}
  app.state.tourActive = true
  app.state.tourIndex = 4
  app.renderTour()
  assert.equal(nodes.get('tourStepTag').textContent, '5/5')
  assert.match(nodes.get('tourTitle').textContent, /4 步上手进度/)
  assert.match(nodes.get('tourTip').textContent, /4\/4.*✓/)
})

test('039 file replacement, removal and cancel stay local and reset preview', () => {
  const requests = []
  const { app, nodes } = loadConsoleApp({ route: (...args) => requests.push(args) })
  const input = nodes.get('importPhotoInput')
  const card = nodes.get('importPreviewBox')
  const zone = nodes.get('importDropzone')
  const select = () => input.onchange({ target: { files: [new File(['a'], 'a.png', { type: 'image/png' })] } })
  select()
  assert.ok(zone.classList.contains('hidden'))
  assert.ok(!card.classList.contains('hidden'))
  let opened = 0
  input.click = () => opened++
  nodes.get('importReplaceBtn').click()
  assert.equal(opened, 1)
  card.ondrop({ preventDefault() {}, dataTransfer: { files: [new File(['bb'], 'b.png', { type: 'image/png' })] } })
  assert.match(nodes.get('importPreviewMeta').textContent, /b\.png.*2/)
  for (const id of ['importRemoveBtn', 'importPhotoCancelBtn', 'importPhotoCloseBtn']) {
    nodes.get(id).click()
    assert.equal(app.state.importDraft.file, null)
    assert.equal(app.state.importDraft.previewUrl, '')
    assert.ok(!zone.classList.contains('hidden'))
    assert.ok(card.classList.contains('hidden'))
    if (id !== 'importPhotoCloseBtn') select()
  }
  assert.deepEqual(requests, [])
})
