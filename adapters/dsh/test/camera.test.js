import assert from 'node:assert/strict'
import fs from 'node:fs'
import test from 'node:test'
import vm from 'node:vm'
import { hasPhotoPlaceholder } from '../src/plugin.js'

// Exercise the browser bundle without a DSH installation or network.
function browser(fetch) {
  let api
  const source = fs.readFileSync(new URL('../client.js', import.meta.url), 'utf8')
    .replace('function PluginCamera(', 'capture({ imageGen, onPhotoLoad, onPhotoError, guardDomImages }); function PluginCamera(')
  vm.runInNewContext(source, {
    window: { __ModuleLoader__: { load: mod => mod.factory(() => ({})) } },
    document: { baseURI: 'https://example.org/' },
    capture: value => { api = value }, URL, AbortSignal, TextEncoder, btoa, fetch,
    FileReader: class {
      readAsDataURL(file) { this.result = 'data:,' + file.payload; this.onload() }
    },
  })
  return api
}

test('only a loaded TokiLife image suppresses the preceding italic fallback', () => {
  const session = { seq: 1, eventAt: () => ({ type: 'assistant/message', data: {
    turn: 1, message: { content: [{ type: 'text', text: '![读书](bad)' }] },
  } }) }
  assert.equal(hasPhotoPlaceholder(session, 1), true)
  assert.equal(hasPhotoPlaceholder(session, 2), false)
  const hint = { textContent: '图片无法预览 · 读书', matches: () => true, closest: () => null, querySelector: () => null }
  const target = { tagName: 'IMG', naturalWidth: 300, alt: '读书', previousElementSibling: hint }
  const { onPhotoLoad } = browser()
  onPhotoLoad({ target })
  assert.equal(hint.hidden, undefined)
  target.alt = '\u2063\u2060\u2063读书'
  onPhotoLoad({ target })
  assert.equal(hint.hidden, true)
})

test('workbench preserves reference order, edit model and channel, then downloads attachment', async () => {
  const calls = []
  const { imageGen } = browser(async (url, options) => {
    calls.push([url, options])
    if (url.includes('/image?ref=')) return { ok: true, blob: async () => ({ type: 'image/png', payload: 'photo' }) }
    return { ok: true, json: async () => options.method === 'POST' ? { attachment: { id: '1' } } : { providers: [
      { configured: false }, { configured: true, supportsEditing: true, defaultRatio: '3:4', defaultQuality: 'high',
        provider: 'openai-compat', channel: 'demo', model: 'base', editModel: 'edit' },
    ] } }
  })
  const profiles = await imageGen.profiles()
  assert.equal(profiles.length, 1)
  assert.equal(await imageGen.shoot(profiles[0], 'test', ['person', 'scene'].map(payload => ({ type: 'image/png', payload }))), 'photo')
  const body = JSON.parse(calls[1][1].body)
  assert.deepEqual(body.references.map(x => x.data), ['person', 'scene'])
  assert.deepEqual([body.count, body.channel, body.model], [1, 'demo', 'edit'])
  assert.equal(calls.length, 3)
})

test('provider failure never automatically retries or falls back to another provider', async () => {
  let requests = 0
  const { imageGen } = browser(async () => {
    requests++
    return { ok: true, json: async () => ({ error: 'timeout' }) }
  })
  await assert.rejects(imageGen.shoot({}, 'test', []), /no_result/)
  assert.equal(requests, 1)
})

test('render guard suppresses unmarked model-written TokiLife/local images but keeps authentic photos', () => {
  const { onPhotoLoad, onPhotoError, guardDomImages } = browser()
  const makeImg = (alt, src) => ({
    tagName: 'IMG',
    alt,
    src,
    naturalWidth: 300,
    style: {},
    getAttribute: k => (k === 'src' ? src : ''),
    closest: () => null,
  })
  const fakeLocal = makeImg('睡衣', 'dsh-app://app/api/file?path=E%3A%2FAI%2Ftokilife-local-sandbox%2Fassets%2Ftry_on%2F16.png')
  const fakeOpaque = makeImg('阳台', 'http://127.0.0.1:7866/v1/media/0123456789abcdef0123456789abcdef')
  const authentic = makeImg('\u2063\u2060\u2063阳台', 'http://127.0.0.1:7866/v1/media/0123456789abcdef0123456789abcdef')
  const external = makeImg('diagram', 'https://example.com/diagram.png')

  guardDomImages({ querySelectorAll: () => [fakeLocal, fakeOpaque, authentic, external] })
  assert.equal(fakeLocal.hidden, true)
  assert.equal(fakeOpaque.hidden, true)
  assert.equal(authentic.hidden, undefined)
  assert.equal(external.hidden, undefined)

  const errImg = makeImg('假图', 'dsh-app://app/api/file?path=E%3A%2Fassets%2Ffake.png')
  onPhotoError({ target: errImg })
  assert.equal(errImg.hidden, true)

  const dupImg = makeImg('重复图', 'http://127.0.0.1:7866/v1/media/fedcba9876543210fedcba9876543210')
  onPhotoLoad({ target: dupImg })
  assert.equal(dupImg.hidden, true)
})
