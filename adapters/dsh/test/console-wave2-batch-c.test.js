import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { loadConsoleApp, jsonResponse } from './ux01-console-harness.js'

const staticFile = (name) =>
  readFileSync(new URL('../../../internal/manage/webui/static/' + name, import.meta.url), 'utf8')

function deferred() {
  let resolve, reject
  const promise = new Promise((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function abortError() {
  const err = new Error('The operation was aborted')
  err.name = 'AbortError'
  return err
}

test('P1-03 frontend maps manage_csrf_rejected and manage_origin_rejected to clear Chinese copy', () => {
  const { app } = loadConsoleApp({ route: () => jsonResponse(200, {}) })
  const csrfErr = app.makeError(403, { error: { code: 'manage_csrf_rejected' } })
  assert.match(csrfErr.message, /刷新/)
  const originErr = app.makeError(403, { error: { code: 'manage_origin_rejected' } })
  assert.match(originErr.message, /来源/)
})

test('P1-05 fetchLegacyPreview forwards AbortSignal, aborts in-flight scan, and ignores AbortError without offline flip or toast', async () => {
  let capturedSignal = null
  const pending = deferred()
  const { app, document } = loadConsoleApp({
    route(url, opts) {
      if (url.includes('/legacy-album/preview')) {
        capturedSignal = opts.signal || null
        if (capturedSignal) {
          capturedSignal.addEventListener('abort', () => pending.reject(abortError()), { once: true })
        }
        return pending.promise
      }
      return jsonResponse(200, { data: {} })
    },
  })
  app.setOnline(true, '')
  app.state.legacy.modalOpen = true
  const toast = document.getElementById('toast')
  toast.hidden = true
  toast.textContent = ''

  const task = app.fetchLegacyPreview('feiyu')
  assert.ok(capturedSignal, 'expected AbortSignal to be passed to fetch')
  assert.equal(capturedSignal.aborted, false)

  app.cancelLegacyPreview()
  assert.equal(capturedSignal.aborted, true)
  await task

  assert.equal(app.state.online, true, 'AbortError must not flip online indicator to offline')
  assert.equal(app.state.legacy.error, '', 'AbortError must not populate legacy error state')
  assert.equal(toast.textContent, '', 'AbortError must not trigger error toast')
})

test('P1-05 non-idempotent write requests never receive AbortSignal and survive view switch / pagehide cleanup', async () => {
  const seen = []
  const writeDeferred = deferred()
  const readDeferred = deferred()
  const { app, listeners } = loadConsoleApp({
    route(url, opts) {
      seen.push({ url, method: opts.method, signal: opts.signal || null })
      if (url.includes('/sessions/snapshot')) {
        if (opts.signal) {
          opts.signal.addEventListener('abort', () => readDeferred.reject(abortError()), { once: true })
        }
        return readDeferred.promise
      }
      if (url.includes('/sessions/bindings')) {
        return writeDeferred.promise
      }
      return jsonResponse(200, { data: {} })
    },
  })
  app.setOnline(true, '')
  app.state.activeNav = 'access'

  const manualAc = new AbortController()
  const writePromise = app.apiJSON('/sessions/bindings', {
    method: 'POST',
    body: { action: 'bind', session_id: 's1', album_id: 'a1' },
    signal: manualAc.signal,
  })
  const readPromise = app.loadSessions(5)

  const writeCall = seen.find((r) => r.url.includes('/sessions/bindings'))
  const readCall = seen.find((r) => r.url.includes('/sessions/snapshot'))
  assert.ok(writeCall, 'expected write call')
  assert.equal(writeCall.signal, null, 'non-idempotent write must not forward AbortSignal')
  assert.ok(readCall && readCall.signal, 'idempotent read must forward AbortSignal')

  // Switching away from access or firing pagehide aborts the read without touching the write.
  app.switchNav('albums')
  for (const cb of listeners.pagehide || []) cb()
  assert.equal(readCall.signal.aborted, true)
  await readPromise
  assert.equal(app.state.online, true)
  assert.equal(app.state.sessions.error, '')

  // Write request still resolves cleanly.
  writeDeferred.resolve(jsonResponse(200, { ok: true }))
  const res = await writePromise
  assert.equal(res.data.ok, true)
})

test('P1-06 loadAlbumDetail drops stale slow response and does not roll back newer ETag after write', async () => {
  const slowGet = deferred()
  const { app } = loadConsoleApp({
    route(url) {
      if (url.endsWith('/me')) {
        return jsonResponse(200, {
          characters: [{ character_id: 'c1', display_name: '林晚', album_id: 'a1', revision: 1, album_revision: 2 }],
          pending: null,
        })
      }
      if (url.includes('/characters/c1/album?day=')) {
        return slowGet.promise
      }
      return jsonResponse(200, { data: {} })
    },
  })
  await app.loadMe()
  const album = app.state.albums[0]

  // Start slow GET (older generation) that will return stale ETag "2".
  const slowRead = app.loadAlbumDetail(album, '2026-12-25')

  // Before slow GET finishes, a policy write applies newer detail with ETag "3".
  const newerDetail = { album_id: 'a1', character_id: 'c1', configured: { sharing: { enabled: true } } }
  app.applyPolicyDetail(album, newerDetail, '"3"', [])
  assert.equal(album.etag, '"3"')

  // Now the slow GET resolves with stale ETag "2" and sharing=false.
  slowGet.resolve(
    jsonResponse(
      200,
      { data: { album_id: 'a1', character_id: 'c1', configured: { sharing: { enabled: false } } } },
      { ETag: '"2"' }
    )
  )
  await slowRead

  assert.equal(album.etag, '"3"', 'stale GET must not roll back newer ETag')
  assert.equal(album.detail.configured.sharing.enabled, true, 'stale GET must not overwrite newer detail')
})

test('P1-06 loadSessions drops out-of-order slow snapshot response', async () => {
  const firstReq = deferred()
  const secondReq = deferred()
  let call = 0
  const { app } = loadConsoleApp({
    route(url) {
      if (url.includes('/sessions/snapshot')) {
        call++
        return call === 1 ? firstReq.promise : secondReq.promise
      }
      return jsonResponse(200, { data: {} })
    },
  })
  app.state.activeNav = 'access'

  const p1 = app.loadSessions(5)
  const p2 = app.loadSessions(20)

  // Second request (limit=20) resolves first.
  secondReq.resolve(jsonResponse(200, { sessions: [{ id: 's-new' }], limit: 20 }))
  await p2
  assert.equal(app.state.sessions.data.limit, 20)
  assert.equal(app.state.sessions.data.sessions[0].id, 's-new')

  // First request (limit=5) resolves late; must be ignored.
  firstReq.resolve(jsonResponse(200, { sessions: [{ id: 's-old' }], limit: 5 }))
  await p1
  assert.equal(app.state.sessions.data.limit, 20, 'late older snapshot must not overwrite newer data')
  assert.equal(app.state.sessions.data.sessions[0].id, 's-new')
})

test('P1-06 home album card footStats keeps unfiltered baseCounts after detail keyword search returns 0', async () => {
  const { app, nodes } = loadConsoleApp({
    route(url, opts) {
      if (url.endsWith('/me')) {
        return jsonResponse(200, {
          characters: [{ character_id: 'c1', display_name: '林晚', album_id: 'a1', revision: 1, album_revision: 1 }],
          pending: null,
        })
      }
      if (url.endsWith('/albums/a1/photos/search')) {
        const body = JSON.parse(opts.body)
        if (body.must && body.must.keywords && body.must.keywords.length > 0) {
          return jsonResponse(200, { data: { items: [], visible_count: 3, next_cursor: '' } })
        }
        if (body.purpose === 'daily') {
          return jsonResponse(200, {
            data: {
              items: [
                { photo_id: 'p1', version_id: 'v1', purpose: 'daily' },
                { photo_id: 'p2', version_id: 'v2', purpose: 'daily' },
              ],
              visible_count: 3,
              next_cursor: '',
            },
          })
        }
        return jsonResponse(200, {
          data: {
            items: [{ photo_id: 'p3', version_id: 'v3', purpose: 'try_on' }],
            visible_count: 3,
            next_cursor: '',
          },
        })
      }
      return jsonResponse(200, { data: {} })
    },
  })
  await app.loadMe()
  app.state.loading = false
  const album = app.state.albums[0]

  // Initial unfiltered load populates baseCounts: daily=2, try_on=1, visibleCount=3.
  await app.searchAlbumPhotos(album, { purpose: 'all', keyword: '' })
  assert.equal(album.baseCounts.daily, 2)
  assert.equal(album.baseCounts.try_on, 1)

  // Detail page search with unmatched keyword yields 0 filtered items.
  await app.searchAlbumPhotos(album, { purpose: 'all', keyword: 'nonexistent-keyword' })
  assert.equal(album.dailyPhotos.length, 0)
  assert.equal(album.tryOnPhotos.length, 0)

  // Returning to home card list must still display unfiltered base counts (日常 2 · 试穿 1).
  app.state.albumDetailOpen = false
  app.renderAlbums()
  const html = nodes.get('view-albums').innerHTML
  assert.match(html, /相册照片 <strong>3<\/strong>/)
  assert.match(html, /日常 2 · 试穿 1/)
})

test('P2-01 showToast styles error/warn/info/ok distinctly with accessible roles and zero --warn regression', () => {
  const { app, document, window } = loadConsoleApp({ route: () => jsonResponse(200, {}) })
  window.setTimeout = () => 1

  const toast = document.getElementById('toast')
  app.showToast('导出失败：请稍后重试', 'error')
  assert.equal(toast.classList.contains('error'), true)
  assert.equal(toast.classList.contains('ok'), false)
  assert.equal(toast.getAttribute('role'), 'alert')
  assert.equal(toast.getAttribute('aria-live'), 'assertive')

  app.showToast('正在打包导出…', 'info')
  assert.equal(toast.classList.contains('info'), true)
  assert.equal(toast.classList.contains('error'), false)
  assert.equal(toast.getAttribute('role'), 'status')

  app.showToast('已保存', 'ok')
  assert.equal(toast.classList.contains('ok'), true)
  assert.equal(toast.classList.contains('info'), false)

  const css = staticFile('styles.css')
  assert.match(css, /\.toast\.error\s*\{/)
  assert.match(css, /z-index:\s*110;/)
  assert.match(css, /overflow-wrap:\s*anywhere;/)
  for (const name of ['index.html', 'app.js', 'styles.css']) {
    assert.doesNotMatch(staticFile(name), /--warn\b|--warn-bg\b|badge warn/)
  }
})
