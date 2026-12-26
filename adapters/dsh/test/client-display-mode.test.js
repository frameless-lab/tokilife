import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import vm from 'node:vm'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const CLIENT_JS_PATH = path.resolve(__dirname, '..', 'client.js')

class FakeStyle {
  constructor() {
    this.map = new Map()
  }
  setProperty(name, value) {
    this.map.set(name, value)
  }
  removeProperty(name) {
    this.map.delete(name)
  }
  get display() {
    return this.map.get('display') || ''
  }
  set display(val) {
    if (!val) this.map.delete('display')
    else this.map.set('display', val)
  }
}

class FakeElement {
  constructor(tagName, attrs = {}, text = '') {
    this.nodeType = 1
    this.tagName = String(tagName).toUpperCase()
    this.attrs = new Map(Object.entries(attrs))
    this.children = []
    this.parentElement = null
    this.style = new FakeStyle()
    this.hidden = false
    this._text = text
  }

  append(...nodes) {
    for (const n of nodes) {
      n.parentElement = this
      this.children.push(n)
    }
    return this
  }

  get textContent() {
    if (this.children.length === 0) return this._text
    return [this._text, ...this.children.map(c => c.textContent)].filter(Boolean).join(' ')
  }

  get nextElementSibling() {
    if (!this.parentElement) return null
    const siblings = this.parentElement.children
    const idx = siblings.indexOf(this)
    return idx >= 0 && idx + 1 < siblings.length ? siblings[idx + 1] : null
  }

  getAttribute(name) {
    return this.attrs.has(name) ? String(this.attrs.get(name)) : null
  }

  setAttribute(name, value) {
    this.attrs.set(name, String(value))
  }

  removeAttribute(name) {
    this.attrs.delete(name)
  }

  contains(target) {
    let cur = target
    while (cur) {
      if (cur === this) return true
      cur = cur.parentElement
    }
    return false
  }

  matches(selectorList) {
    const selectors = selectorList.split(',').map(s => s.trim()).filter(Boolean)
    return selectors.some(sel => this._matchesSingle(sel))
  }

  _matchesSingle(sel) {
    if (sel.startsWith('[') && sel.endsWith(']')) {
      const inner = sel.slice(1, -1)
      const eq = inner.indexOf('=')
      if (eq < 0) return this.attrs.has(inner)
      const key = inner.slice(0, eq).trim()
      const val = inner.slice(eq + 1).trim().replace(/^["']|["']$/g, '')
      return this.getAttribute(key) === val
    }
    return this.tagName === sel.toUpperCase()
  }

  closest(selectorList) {
    let cur = this
    while (cur) {
      if (cur.matches(selectorList)) return cur
      cur = cur.parentElement
    }
    return null
  }

  querySelectorAll(selectorList) {
    const out = []
    const walk = (node) => {
      for (const child of node.children) {
        if (child.matches(selectorList)) out.push(child)
        walk(child)
      }
    }
    walk(this)
    return out
  }

  querySelector(selectorList) {
    return this.querySelectorAll(selectorList)[0] || null
  }
}

function el(tag, attrs, text, ...children) {
  const node = new FakeElement(tag, attrs || {}, text || '')
  if (children.length) node.append(...children)
  return node
}

function isHidden(node) {
  let cur = node
  while (cur) {
    if (cur.getAttribute('data-tokilife-chat-hidden') === '1' && cur.style.display === 'none') {
      return true
    }
    cur = cur.parentElement
  }
  return false
}

async function loadClientModule(body, initialMode = 'immersive') {
  const storage = new Map([['tokilife.chatDisplayMode', initialMode]])
  let loadedSpec = null
  const sandbox = {
    window: {
      __ModuleLoader__: {
        load(spec) {
          loadedSpec = spec
        },
      },
      localStorage: {
        getItem(k) { return storage.has(k) ? storage.get(k) : null },
        setItem(k, v) { storage.set(k, String(v)) },
      },
      requestAnimationFrame(fn) { fn(); return 1 },
      cancelAnimationFrame() {},
      matchMedia() { return { matches: true, addEventListener() {}, removeEventListener() {} } },
    },
    document: {
      documentElement: el('html'),
      body,
      addEventListener() {},
      removeEventListener() {},
    },
    setInterval: () => 1, clearInterval() {},
    fetch: async () => ({ ok: true, json: async () => ({ ok: true, sessionIds: ['bound'] }) }),
    setTimeout,
    clearTimeout,
    MutationObserver: class {
      observe() {}
      disconnect() {}
    },
  }
  const code = fs.readFileSync(CLIENT_JS_PATH, 'utf8')
  vm.runInNewContext(code, sandbox, { filename: CLIENT_JS_PATH })
  assert.ok(loadedSpec && typeof loadedSpec.factory === 'function', 'client module should register via __ModuleLoader__')

  const mod = loadedSpec.factory((name) => {
    if (name === 'react') {
      return {
        createElement() { return null },
        useState(v) { return [typeof v === 'function' ? v() : v, () => {}] },
        useEffect() {},
      }
    }
    throw new Error('unexpected require: ' + name)
  })

  let cleanup = null
  let sessionId = 'bound'
  let notify
  const selection = { getSnapshot: () => ({sessionId}), subscribe(fn) { notify = fn } }
  mod.apply({
    effect(fn) {
      cleanup = fn()
    },
    get(key) {
      if (key === "uiWorkspace") return { selection }
      return null
    },
  })
  await new Promise(resolve => setImmediate(resolve))
  return { storage, cleanup, switchTo(id) { sessionId = id; notify() } }
}

function buildDetailedDshChatDom() {
  const body = el('body')

  // Detailed view: 已注入上下文 -> 上下文注入 · feiyu-virtual-life
  const ctxInnerHeader = el('div', {}, '',
    el('span', {}, '^'),
    el('span', {}, '上下文注入'),
    el('span', {}, '·'),
    el('span', {}, 'feiyu-virtual-life'),
  )
  const ctxInnerBody = el('div', {}, '【当前虚拟生活状态】时段：深夜居家时段')
  const ctxInnerBlock = el('div', {}, '', ctxInnerHeader, ctxInnerBody)
  const ctxOuterBlock = el('div', {}, '',
    el('div', {}, '', el('button', {}, '已注入上下文')),
    ctxInnerBlock,
  )

  // Detailed view: 已重试模型请求 (1/5) 1s
  const retryBlock = el('div', {}, '',
    el('div', {}, '', el('button', {}, '已重试模型请求 (1/5) 1s')),
    el('div', {}, '重试延迟：517 毫秒 失败原因：DeepSeek Messages transport failed'),
  )

  // Detailed view: 已完成分析 -> 思考 -> Playful...
  const thinkingBody = el('div', {}, 'Playful, slightly reluctant but obedient. Short, natural.')
  const thinkingBlock = el('div', {}, '',
    el('div', {}, '', el('span', {}, '^'), el('span', {}, '思考')),
    thinkingBody,
  )
  const analysisBlock = el('div', {}, '',
    el('div', {}, '', el('button', {}, '已完成分析')),
    thinkingBlock,
  )

  // Assistant prose + TokiLife photo + preview fallback
  const fallbackP = el('p', {}, '', el('em', {}, '图片无法预览 · 路径不可达'))
  const proseP = el('p', {}, '知道啦知道啦，这就放……晚安，做个好梦呀🌙')
  const photoImg = el('img', { src: 'http://127.0.0.1:7866/v1/media/abcdef0123456789abcdef0123456789', alt: '\u2063\u2060\u2063靠床头看手机' })
  const photoP = el('p', {}, '', photoImg)
  const actionBar = el('div', {}, '01:51')

  const messageBubble = el('div', {}, '',
    ctxOuterBlock,
    retryBlock,
    analysisBlock,
    fallbackP,
    proseP,
    photoP,
    actionBar,
  )
  body.append(messageBubble)

  return {
    body,
    ctxOuterBlock,
    ctxInnerBlock,
    retryBlock,
    analysisBlock,
    thinkingBlock,
    thinkingBody,
    fallbackP,
    proseP,
    photoP,
  }
}

test('client.js immersive mode hides detailed DSH trace blocks (已注入上下文 / 已重试模型请求 / 已完成分析 / 思考) while keeping prose and photos', async () => {
  const dom = buildDetailedDshChatDom()
  const { cleanup } = await loadClientModule(dom.body, 'immersive')
  try {
    assert.equal(isHidden(dom.ctxOuterBlock), true, '已注入上下文 should be hidden in immersive mode')
    assert.equal(isHidden(dom.ctxInnerBlock), true, '上下文注入 · feiyu-virtual-life should be hidden in immersive mode')
    assert.equal(isHidden(dom.retryBlock), true, '已重试模型请求 should be hidden in immersive mode')
    assert.equal(isHidden(dom.analysisBlock), true, '已完成分析 should be hidden in immersive mode')
    assert.equal(isHidden(dom.thinkingBlock), true, '思考 should be hidden in immersive mode')
    assert.equal(isHidden(dom.fallbackP), true, '图片无法预览 fallback should be hidden in immersive mode')

    assert.equal(isHidden(dom.proseP), false, 'assistant prose must stay visible')
    assert.equal(isHidden(dom.photoP), false, 'TokiLife photo must stay visible')
  } finally {
    cleanup?.()
  }
})

test('client.js inner_voice mode hides technical blocks (已注入上下文 / 已重试模型请求) but preserves 已完成分析 & 思考', async () => {
  const dom = buildDetailedDshChatDom()
  const { cleanup } = await loadClientModule(dom.body, 'inner_voice')
  try {
    assert.equal(isHidden(dom.ctxOuterBlock), true, '已注入上下文 should be hidden in inner_voice mode')
    assert.equal(isHidden(dom.retryBlock), true, '已重试模型请求 should be hidden in inner_voice mode')
    assert.equal(isHidden(dom.fallbackP), true, '图片无法预览 should be hidden in inner_voice mode')

    assert.equal(isHidden(dom.analysisBlock), false, '已完成分析 should remain visible in inner_voice mode')
    assert.equal(isHidden(dom.thinkingBlock), false, '思考 should remain visible in inner_voice mode')
    assert.equal(isHidden(dom.thinkingBody), false, 'thinking content should remain visible in inner_voice mode')
    assert.equal(isHidden(dom.proseP), false, 'assistant prose must stay visible')
    assert.equal(isHidden(dom.photoP), false, 'TokiLife photo must stay visible')
  } finally {
    cleanup?.()
  }
})

test('client.js debug mode keeps all trace blocks visible and cleanup restores hidden nodes', async () => {
  const dom = buildDetailedDshChatDom()
  const { cleanup } = await loadClientModule(dom.body, 'debug')
  try {
    assert.equal(isHidden(dom.ctxOuterBlock), false)
    assert.equal(isHidden(dom.retryBlock), false)
    assert.equal(isHidden(dom.analysisBlock), false)
    assert.equal(isHidden(dom.thinkingBlock), false)
    assert.equal(isHidden(dom.fallbackP), false)
    assert.equal(isHidden(dom.proseP), false)
  } finally {
    cleanup?.()
  }
})

test('client.js hides standalone non-button 思考 and multi-span 上下文注入 · feiyu-virtual-life blocks', async () => {
  const body = el('body')
  const standaloneCtx = el('div', {}, '',
    el('div', {}, '', el('svg'), el('span', {}, '上下文注入'), el('span', {}, '·'), el('span', {}, 'feiyu-virtual-life')),
    el('div', {}, '【当前虚拟生活状态】时段：深夜居家时段'),
  )
  const standaloneThinking = el('div', {}, '',
    el('div', {}, '', el('svg'), el('span', {}, '思考')),
    el('div', {}, 'Playful, slightly reluctant but obedient.'),
  )
  const prose = el('p', {}, '晚安呀🌙')
  body.append(el('div', {}, '', standaloneCtx, standaloneThinking, prose))

  const { cleanup } = await loadClientModule(body, 'immersive')
  try {
    assert.equal(isHidden(standaloneCtx), true, 'standalone 上下文注入 block should be hidden')
    assert.equal(isHidden(standaloneThinking), true, 'standalone 思考 block should be hidden')
    assert.equal(isHidden(prose), false, 'prose must stay visible')
  } finally {
    cleanup?.()
  }
})

test('client.js does not hide adjacent assistant prose when a trace trigger is collapsed (aria-expanded=false)', async () => {
  const body = el('body')
  const collapsedBtn = el('button', { 'aria-expanded': 'false' }, '已完成分析')
  const proseDiv = el('div', {}, '晚安呀，早点睡～')
  const container = el('div', {}, '', collapsedBtn, proseDiv)
  body.append(container)

  const { cleanup } = await loadClientModule(body, 'immersive')
  try {
    assert.equal(isHidden(collapsedBtn), true, 'collapsed trace trigger itself should be hidden')
    assert.equal(isHidden(proseDiv), false, 'adjacent assistant prose must NOT be hidden')
  } finally {
    cleanup?.()
  }
})

test('client.js hides non-italic 图片无法预览 fallback captions in immersive mode while keeping prose and photos', async () => {
  const body = el('body')
  const plainP = el('p', {}, '图片无法预览 · 白天全身镜试穿展示，深色开衫米白裙。')
  const spanWrap = el('p', {}, '', el('span', { className: 'italic' }, '图片无法预览 · 白天全身镜试穿展示，春日约会风。'))
  const prose = el('p', {}, '这套挺温柔的。')
  const photo = el('img', { src: 'http://127.0.0.1:7866/v1/media/abc' })
  body.append(el('div', {}, '', prose, plainP, spanWrap, photo))

  const { cleanup } = await loadClientModule(body, 'immersive')
  try {
    assert.equal(isHidden(plainP), true, 'plain <p> preview fallback should be hidden')
    assert.equal(isHidden(spanWrap), true, '<p><span> preview fallback should be hidden')
    assert.equal(isHidden(prose), false, 'prose must stay visible')
    assert.equal(isHidden(photo), false, 'photo must stay visible')
  } finally {
    cleanup?.()
  }
})

test('display modes restore ordinary sessions on selection changes', async () => {
  for (const mode of ['immersive','inner_voice','debug']) {
    const dom = buildDetailedDshChatDom()
    const client = await loadClientModule(dom.body, mode)
    client.switchTo('ordinary')
    assert.equal(isHidden(dom.thinkingBlock), false)
    assert.equal(isHidden(dom.ctxOuterBlock), false)
    client.switchTo('bound')
    assert.equal(isHidden(dom.thinkingBlock), mode === 'immersive')
    client.cleanup()
    assert.equal(isHidden(dom.thinkingBlock), false)
  }
})
