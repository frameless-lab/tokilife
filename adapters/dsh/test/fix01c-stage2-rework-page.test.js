// FIX-01C phase 2 rework: console recovery tests for server-shaped pending
// operations (character restore + photo file re-selection / mismatch semantics).
// UX-01 Stage 3: runs the real embedded app.js (single shell) in a VM harness.
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import test from 'node:test'
import { File } from 'node:buffer'
import { jsonResponse, loadConsoleApp } from './ux01-console-harness.js'

function jsonStub(url) {
  if (url === '/manage/api/settings') {
    return jsonResponse(200, {
      ok: true, api_key: { configured: false, source: 'none', masked: '' },
      reference_pack: { ready: false, missing_dirs: [] }, directories: {},
    })
  }
  if (url === '/manage/api/legacy-album/probe') {
    return jsonResponse(200, { ok: true, has_importable: false, plans: [] })
  }
  return null
}

function sha256Hex(data) {
  return createHash('sha256').update(data).digest('hex')
}

test('FIX-01C phase 2 rework: page restores server pending character and retries original key/body, then clears via ack', async () => {
  const pending = {
    id: 'op_char_pending', stage: 'character', idempotency_key: 'orig-char-key',
    body: JSON.stringify({ display_name: '待核同名角色' }), result_known: false,
  }
  let pendingState = pending
  const chars = [{ character_id: 'c-existing-same-name', display_name: '待核同名角色' }]
  const charRequests = []
  const acks = []
  const route = async (url, opts = {}) => {
    const stub = jsonStub(url)
    if (stub) return stub
    switch (url) {
      case '/manage/api/me':
        return jsonResponse(200, { ok: true, space_id: 'space-a', characters: chars, pending: pendingState })
      case '/manage/api/characters': {
        charRequests.push({ key: opts.headers['Idempotency-Key'], body: opts.body, csrf: opts.headers['X-Tokilife-CSRF'] })
        pendingState = {
          ...pending, result_known: true, result: { character_id: 'c-recovered' },
        }
        chars.push({ character_id: 'c-recovered', display_name: '待核同名角色' })
        return jsonResponse(201, { data: { character_id: 'c-recovered' } }, { 'Idempotency-Replayed': 'true' })
      }
      case '/manage/api/pending/ack':
        acks.push(JSON.parse(opts.body))
        pendingState = null
        return jsonResponse(200, { ok: true, cleared: true })
      default:
        throw new Error('Unexpected route: ' + url)
    }
  }
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  assert.equal(app.state.bootError, '')
  assert.equal(app.state.pending.id, 'op_char_pending')
  const banner = nodes.get('pendingBannerHost')
  assert.equal(banner.hidden, false)
  const pendingText = banner.innerHTML
  assert.ok(pendingText.includes('有一步操作尚未确认完成（创建角色）'), pendingText)
  assert.ok(pendingText.includes('待核同名角色'), pendingText)
  assert.equal(pendingText.includes('orig-char-key'), false, 'pending banner must not expose internal idempotency key')
  assert.equal(app.state.create.existing, '__new__', 'same-name existing character must not be auto-selected')
  assert.ok(app.state.chars.some(c => c.character_id === 'c-existing-same-name'))
  assert.ok(pendingText.includes('id="pendingRetryBtn"'))
  assert.ok(pendingText.includes('id="pendingAckBtn"'))
  assert.ok(pendingText.includes('disabled title="确认结果已保存后才能清除"'), 'ack stays disabled until result is known')

  await nodes.get('pendingRetryBtn').onclick()
  assert.equal(charRequests.length, 1)
  assert.equal(charRequests[0].key, 'orig-char-key')
  assert.equal(charRequests[0].body, pending.body)
  assert.equal(charRequests[0].csrf, 'test-csrf')
  assert.deepEqual(acks.at(-1), { pending_id: 'op_char_pending', idempotency_key: 'orig-char-key' })
  assert.equal(chars.length, 2)
  assert.equal(app.state.pending, null)
  assert.equal(banner.hidden, true)
  assert.ok(app.state.chars.some(c => c.character_id === 'c-recovered'))
})

test('FIX-01C phase 2 rework 2: same-name explicit creates get distinct keys; missing pending field blocks submit until reload recovers', async () => {
  const chars = []
  const keys = []
  const idempotency = new Map()
  const acks = []
  let pendingState = null
  let meMode = 'normal'
  const route = async (url, opts = {}) => {
    const stub = jsonStub(url)
    if (stub) return stub
    if (url === '/manage/api/me') {
      if (meMode === 'missing') return jsonResponse(200, { ok: true, space_id: 'space-a', characters: chars })
      if (meMode === 'unavailable') {
        return jsonResponse(503, { error: { code: 'pending_store_unavailable', retryable: true } })
      }
      return jsonResponse(200, { ok: true, space_id: 'space-a', characters: chars, pending: pendingState })
    }
    if (url === '/manage/api/characters' && opts.method === 'POST') {
      const key = opts.headers['Idempotency-Key']
      const body = JSON.parse(opts.body)
      keys.push({ key, body: opts.body })
      let id = idempotency.get(key)
      if (!id) {
        id = 'role-' + (chars.length + 1)
        idempotency.set(key, id)
        chars.push({ character_id: id, display_name: body.display_name })
      }
      pendingState = {
        id: 'op_' + id, stage: 'character', idempotency_key: key, body: opts.body,
        result_known: true, result: { character_id: id },
      }
      return jsonResponse(201, { data: { character_id: id } })
    }
    if (url === '/manage/api/pending/ack') {
      const ack = JSON.parse(opts.body)
      assert.equal(ack.idempotency_key, pendingState.idempotency_key)
      pendingState = null
      acks.push(ack)
      return jsonResponse(200, { ok: true, cleared: true })
    }
    const albumPut = url.match(/^\/manage\/api\/characters\/([^/]+)\/album$/)
    if (albumPut && opts.method === 'PUT') {
      const cid = decodeURIComponent(albumPut[1])
      const ch = chars.find(c => c.character_id === cid)
      if (ch) ch.album_id = 'alb-' + cid
      return jsonResponse(201, { data: { character_id: cid, album_id: 'alb-' + cid, revision: 1 } })
    }
    const albumGet = url.match(/^\/manage\/api\/characters\/([^/]+)\/album\?/)
    if (albumGet && opts.method === 'GET') {
      const cid = decodeURIComponent(albumGet[1])
      return jsonResponse(200, {
        data: {
          character_id: cid, album_id: 'alb-' + cid, name: '同名角色', mode: 'standalone',
          timezone: 'Asia/Shanghai', revision: 1, configured: {}, effective: {}, presets: [],
        },
      }, { ETag: '"1"' })
    }
    if (/^\/manage\/api\/albums\/[^/]+\/photos\/search$/.test(url) && opts.method === 'POST') {
      return jsonResponse(200, { data: { match: 'exact', items: [], visible_count: 0, next_cursor: '' } })
    }
    throw new Error('Unexpected route: ' + url)
  }

  const first = loadConsoleApp({ route })
  await first.app.bootConsole()
  assert.equal(first.app.state.bootError, '')
  first.app.state.create = {
    existing: '__new__', name: '同名角色', mode: 'standalone', timezone: 'Asia/Shanghai', busy: false, error: '',
  }
  await first.app.submitCreateAlbum()
  assert.equal(first.app.state.create.error, '')
  assert.equal(chars.length, 1)
  assert.equal(keys.length, 1)
  assert.equal(acks.length, 1)

  // A second deliberate create with the same name is a new operation with a new key.
  first.app.state.create = {
    existing: '__new__', name: '同名角色', mode: 'standalone', timezone: 'Asia/Shanghai', busy: false, error: '',
  }
  await first.app.submitCreateAlbum()
  assert.equal(first.app.state.create.error, '')
  assert.equal(chars.length, 2)
  assert.equal(keys.length, 2)
  assert.notEqual(keys[0].key, keys[1].key)
  assert.equal(acks.length, 2)

  // A missing pending field is an unusable response: show a reload prompt and
  // stop submitting, never deriving an idempotency key from the form content.
  meMode = 'missing'
  const missing = loadConsoleApp({ route })
  await missing.app.bootConsole()
  assert.ok(missing.app.state.bootError.includes('本地相册服务响应不完整'), missing.app.state.bootError)
  assert.ok(missing.nodes.get('view-albums').innerHTML.includes('载入失败'))
  assert.ok(missing.nodes.get('view-albums').innerHTML.includes('bootRetryBtn'))
  missing.app.state.create = {
    existing: '__new__', name: '同名角色', mode: 'standalone', timezone: 'Asia/Shanghai', busy: false, error: '',
  }
  await missing.app.submitCreateAlbum()
  assert.ok(missing.app.state.create.error.includes('载入失败'), missing.app.state.create.error)
  assert.equal(keys.length, 2, 'missing pending response must not submit a new operation')
  assert.equal(chars.length, 2)

  // Read failure is also retryable and blocks submission until a good reload.
  meMode = 'unavailable'
  const unavailable = loadConsoleApp({ route })
  await unavailable.app.bootConsole()
  assert.ok(unavailable.app.state.bootError.includes('读取未确认操作的状态失败'), unavailable.app.state.bootError)
  unavailable.app.state.create = {
    existing: '__new__', name: '同名角色', mode: 'standalone', timezone: 'Asia/Shanghai', busy: false, error: '',
  }
  await unavailable.app.submitCreateAlbum()
  assert.equal(keys.length, 2)

  meMode = 'normal'
  await unavailable.nodes.get('bootRetryBtn').onclick()
  assert.equal(unavailable.app.state.bootError, '')
  assert.equal(unavailable.app.state.loading, false)
  unavailable.app.state.create = {
    existing: '__new__', name: '同名角色', mode: 'standalone', timezone: 'Asia/Shanghai', busy: false, error: '',
  }
  await unavailable.app.submitCreateAlbum()
  assert.equal(unavailable.app.state.create.error, '')
  assert.equal(chars.length, 3)
  assert.equal(keys.length, 3)
  assert.equal(new Set(keys.map(item => item.key)).size, 3, 'every explicit create must use an independent key')
})

test('FIX-01C phase 2 rework 2: pending record read failure preserves local pending and recovery restores original key', async () => {
  const chars = []
  const requests = []
  let pendingState = {
    id: 'op_readfail', stage: 'character', idempotency_key: 'orig-readfail-key',
    body: JSON.stringify({ display_name: '读取失败恢复' }), result_known: false,
  }
  let failMe = true
  const route = async (url, opts = {}) => {
    const stub = jsonStub(url)
    if (stub) return stub
    if (url === '/manage/api/me') {
      if (failMe) return jsonResponse(503, { error: { code: 'pending_store_unavailable', retryable: true } })
      return jsonResponse(200, { ok: true, space_id: 'space-a', characters: chars, pending: pendingState })
    }
    if (url === '/manage/api/characters' && opts.method === 'POST') {
      requests.push({ key: opts.headers['Idempotency-Key'], body: opts.body })
      pendingState = null
      chars.push({ character_id: 'c-readfail-recovered', display_name: '读取失败恢复' })
      return jsonResponse(201, { data: { character_id: 'c-readfail-recovered' } })
    }
    if (url === '/manage/api/pending/ack') {
      pendingState = null
      return jsonResponse(200, { ok: true, cleared: true })
    }
    throw new Error('Unexpected route: ' + url)
  }
  const failed = loadConsoleApp({ route })
  await failed.app.bootConsole()
  assert.ok(failed.app.state.bootError.includes('当前内容已为你保留'), failed.app.state.bootError)
  assert.equal(failed.nodes.get('pendingBannerHost').hidden, true)
  assert.equal(requests.length, 0)
  // 读取失败期间提交新写入会被阻止。
  failed.app.state.create = {
    existing: '__new__', name: '读取失败恢复', mode: 'standalone', timezone: 'Asia/Shanghai', busy: false, error: '',
  }
  await failed.app.submitCreateAlbum()
  assert.ok(failed.app.state.create.error.includes('载入失败'), failed.app.state.create.error)
  assert.equal(requests.length, 0)

  failMe = false
  await failed.nodes.get('bootRetryBtn').onclick()
  assert.equal(failed.app.state.bootError, '')
  assert.equal(failed.nodes.get('pendingBannerHost').hidden, false)
  assert.ok(failed.nodes.get('pendingBannerHost').innerHTML.includes('读取失败恢复'))
  await failed.nodes.get('pendingRetryBtn').onclick()
  assert.equal(requests.length, 1)
  assert.equal(requests[0].key, 'orig-readfail-key')
  assert.equal(chars.length, 1)
  assert.equal(failed.app.state.pending, null)
  assert.equal(failed.nodes.get('pendingBannerHost').hidden, true)
  assert.ok(failed.app.state.chars.some(c => c.character_id === 'c-readfail-recovered'))
})

test('FIX-01C phase 2 rework: restored pending photo rejects wrong digest, accepts reselected original file, retries original request', async () => {
  const originalBytes = Buffer.from('\x89PNG\r\n\x1a\noriginal-photo-bytes')
  const wrongBytes = Buffer.from('\x89PNG\r\n\x1a\nwrong-photo-bytes')
  const originalSha = sha256Hex(originalBytes)
  const originalFile = new File([originalBytes], 'living-room.png', { type: 'image/png' })
  const wrongFile = new File([wrongBytes], 'bedroom.png', { type: 'image/png' })
  assert.notEqual(sha256Hex(wrongBytes), originalSha)

  const pending = {
    id: 'op_photo_pending', stage: 'photo', idempotency_key: 'orig-photo-key',
    album_id: 'a-photo', source_ref: 'orig-source-ref', purpose: 'daily',
    sha256: originalSha, visual_summary: '客厅画面描述', file_name: 'living-room.png',
    result_known: false,
  }
  let pendingState = pending
  const photos = []
  const acks = []
  let photoCall = null
  const chars = [{ character_id: 'c-photo', display_name: '照片角色', album_id: 'a-photo', space_id: 'space-a' }]
  const route = async (url, opts = {}) => {
    const stub = jsonStub(url)
    if (stub) return stub
    if (url === '/manage/api/me') {
      return jsonResponse(200, { ok: true, space_id: 'space-a', characters: chars, pending: pendingState })
    }
    if (url.startsWith('/manage/api/characters/c-photo/album?')) {
      return jsonResponse(200, {
        data: {
          character_id: 'c-photo', album_id: 'a-photo', name: '照片角色', mode: 'standalone',
          timezone: 'Asia/Shanghai', revision: 2, configured: {}, effective: {}, presets: [],
        },
      }, { ETag: '"2"' })
    }
    if (url === '/manage/api/albums/a-photo/photo-versions') {
      const form = opts.body
      assert.ok(form instanceof FormData)
      const file = form.get('file')
      const bytes = Buffer.from(await file.arrayBuffer())
      photoCall = {
        key: opts.headers['Idempotency-Key'],
        album: url,
        purpose: form.get('purpose'),
        sourceRef: form.get('source_ref'),
        sha256: form.get('sha256'),
        summary: form.get('visual_summary'),
        fileName: file.name,
        fileSha: sha256Hex(bytes),
      }
      pendingState = {
        ...pending, result_known: true, result: { photo_id: 'p-recovered', version_id: 'v-recovered' },
      }
      photos.push({ photo_id: 'p-recovered', version_id: 'v-recovered', availability: 'current', history: 'unshared', revision: 1, visual_summary: '客厅画面描述' })
      return jsonResponse(201, { data: { photo_id: 'p-recovered', version_id: 'v-recovered' } }, { 'Idempotency-Replayed': 'true' })
    }
    if (url === '/manage/api/pending/ack') {
      acks.push(JSON.parse(opts.body))
      pendingState = null
      return jsonResponse(200, { ok: true, cleared: true })
    }
    if (url === '/manage/api/albums/a-photo/photos/search') {
      return jsonResponse(200, { data: { match: 'exact', items: photos, visible_count: photos.length, next_cursor: '' } })
    }
    if (url.startsWith('/manage/api/authorization/status')) {
      return jsonResponse(200, { ok: true, target: { album_id: 'a-photo', granted: false } })
    }
    throw new Error('Unexpected route: ' + url)
  }
  const { app, nodes, document } = loadConsoleApp({ route })
  await app.bootConsole()
  assert.equal(app.state.bootError, '')
  const summaryInput = () => document.getElementById('pendingPhotoFile')
  const retryBtn = nodes.get('pendingPhotoRetryBtn')
  const pendingText = nodes.get('pendingBannerHost').innerHTML
  assert.ok(pendingText.includes('living-room.png'), pendingText)
  assert.ok(pendingText.includes('客厅画面描述'), pendingText)
  assert.equal(pendingText.includes('orig-photo-key'), false, 'pending banner must not expose internal idempotency key')
  assert.equal(pendingText.includes('orig-source-ref'), false, 'pending banner must not expose source_ref')
  assert.equal(pendingText.includes(originalSha), false, 'pending banner must not expose file digest')
  assert.equal(retryBtn.disabled, false, 'photo retry waits for a matching file digest check on click')

  // Select a different file: no request is sent, pending stays, digest error is shown.
  summaryInput().files = [wrongFile]
  await retryBtn.onclick()
  assert.equal(photoCall, null, 'wrong file must not send a photo request')
  assert.equal(app.state.pending && app.state.pending.id, 'op_photo_pending')
  assert.equal(nodes.get('pendingBannerHost').hidden, false)
  assert.ok(nodes.get('pendingBannerHost').innerHTML.includes('与上次导入的不一致'), nodes.get('pendingBannerHost').innerHTML)

  // Select the original file: digest matches, retry sends the original request.
  summaryInput().files = [originalFile]
  await nodes.get('pendingPhotoRetryBtn').onclick()
  assert.ok(photoCall, 'photo retry request must be sent')
  assert.equal(photoCall.key, 'orig-photo-key')
  assert.equal(photoCall.purpose, 'daily')
  assert.equal(photoCall.sourceRef, 'orig-source-ref')
  assert.equal(photoCall.sha256, originalSha)
  assert.equal(photoCall.summary, '客厅画面描述')
  assert.equal(photoCall.fileSha, originalSha)
  assert.equal(photoCall.fileName, 'living-room.png')
  assert.deepEqual(acks.at(-1), { pending_id: 'op_photo_pending', idempotency_key: 'orig-photo-key' })
  assert.equal(app.state.pending, null)
  assert.equal(nodes.get('pendingBannerHost').hidden, true)
  assert.ok(app.state.albums.some(a => a.photos.some(p => p.version_id === 'v-recovered')), 'retried photo becomes visible in album list (R09)')
})