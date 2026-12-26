// Minimal React-hooks renderer + client.js loader for deterministic, DOM-less
// UI tests. It exercises the real browser module (Panel, tabs, dialogs, fetch
// calls) without launching DSH or a browser.
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import vm from 'node:vm'

const CLIENT_JS = path.resolve(import.meta.dirname, '..', 'client.js')

function fakeDomNode() {
  return {
    nodeType: 1,
    style: { display: '', setProperty() {}, removeProperty() {} },
    classList: { add() {}, remove() {}, contains() { return false } },
    children: [],
    querySelectorAll() { return [] },
    querySelector() { return null },
    matches() { return false },
    getAttribute() { return null },
    setAttribute() {},
    removeAttribute() {},
    append() {},
    addEventListener() {},
    removeEventListener() {},
  }
}

function normalizeChildren(children) {
  const out = []
  const push = (c) => {
    if (Array.isArray(c)) {
      for (const item of c) push(item)
    } else if (c !== null && c !== undefined && c !== false && c !== true) {
      out.push(c)
    }
  }
  push(children)
  return out
}

export function createUiRenderer(rootComponent) {
  const instances = new Map()
  let dirty = true
  let scheduled = false
  let active = null
  let tree = null
  let touched = new Map()

  function instanceFor(compPath) {
    let inst = instances.get(compPath)
    if (!inst) {
      inst = { hooks: [], cleanups: [], pendingEffects: [] }
      instances.set(compPath, inst)
    }
    touched.set(compPath, inst)
    return inst
  }

  function depsChanged(prev, next) {
    if (!prev || !next) return true
    if (prev.length !== next.length) return true
    for (let i = 0; i < prev.length; i++) {
      if (!Object.is(prev[i], next[i])) return true
    }
    return false
  }

  function schedule() {
    dirty = true
    if (scheduled) return
    scheduled = true
    queueMicrotask(() => {
      scheduled = false
      if (dirty) render()
    })
  }

  const hooks = {
    createElement(type, props, ...children) {
      const merged = { ...(props || {}) }
      if (children.length === 1) merged.children = children[0]
      else if (children.length > 1) merged.children = children
      return { __vnode: true, type, props: merged, key: merged.key }
    },
    useState(initial) {
      const inst = active
      const idx = inst.hookIndex++
      if (idx >= inst.hooks.length) {
        inst.hooks.push({ kind: 'state', value: typeof initial === 'function' ? initial() : initial })
      }
      const slot = inst.hooks[idx]
      const setState = (next) => {
        const value = typeof next === 'function' ? next(slot.value) : next
        if (Object.is(value, slot.value)) return
        slot.value = value
        schedule()
      }
      return [slot.value, setState]
    },
    useCallback(fn, deps) {
      const inst = active
      const idx = inst.hookIndex++
      const prev = inst.hooks[idx]
      if (prev && prev.kind === 'callback' && !depsChanged(prev.deps, deps)) return prev.value
      inst.hooks[idx] = { kind: 'callback', value: fn, deps }
      return fn
    },
    useMemo(factory, deps) {
      const inst = active
      const idx = inst.hookIndex++
      const prev = inst.hooks[idx]
      if (prev && prev.kind === 'memo' && !depsChanged(prev.deps, deps)) return prev.value
      const value = factory()
      inst.hooks[idx] = { kind: 'memo', value, deps }
      return value
    },
    useEffect(fn, deps) {
      const inst = active
      const idx = inst.hookIndex++
      const prev = inst.hooks[idx]
      if (prev && prev.kind === 'effect' && !depsChanged(prev.deps, deps)) return
      inst.hooks[idx] = { kind: 'effect', deps }
      inst.pendingEffects.push({ idx, fn })
    },
    useRef(initial) {
      const inst = active
      const idx = inst.hookIndex++
      if (idx >= inst.hooks.length) inst.hooks.push({ kind: 'ref', current: initial })
      return inst.hooks[idx]
    },
  }

  function runComponent(fn, props, compPath) {
    const inst = instanceFor(compPath)
    inst.hookIndex = 0
    inst.pendingEffects = []
    const prevActive = active
    active = inst
    let out
    try {
      out = fn(props)
    } finally {
      active = prevActive
    }
    return out
  }

  function expand(node, nodePath) {
    if (node === null || node === undefined || node === false || node === true) return null
    if (typeof node === 'string' || typeof node === 'number') {
      return { type: '#text', props: {}, text: String(node), children: [] }
    }
    if (Array.isArray(node)) {
      const list = []
      node.forEach((child, idx) => {
        const childPath = `${nodePath}#${child?.key !== undefined ? 'k' + child.key : idx}`
        const expanded = expand(child, childPath)
        if (Array.isArray(expanded)) list.push(...expanded)
        else if (expanded) list.push(expanded)
      })
      return list
    }
    if (!node.__vnode) {
      return { type: '#text', props: {}, text: String(node), children: [] }
    }
    const { type, props } = node
    if (typeof type === 'function') {
      const compPath = `${nodePath}>${type.name || 'anon'}`
      const out = runComponent(type, props, compPath)
      return expand(out, `${nodePath}:out`)
    }
    const childNodes = normalizeChildren(props?.children)
    const children = []
    childNodes.forEach((child, idx) => {
      const childPath = `${nodePath}.${child?.key !== undefined ? 'k' + child.key : idx}`
      const expanded = expand(child, childPath)
      if (Array.isArray(expanded)) children.push(...expanded)
      else if (expanded) children.push(expanded)
    })
    return { type, props: props || {}, children }
  }

  function runEffects() {
    for (const inst of touched.values()) {
      for (const effect of inst.pendingEffects) {
        const idx = effect.idx
        if (inst.cleanups[idx]) {
          try { inst.cleanups[idx]() } catch {}
          inst.cleanups[idx] = null
        }
        try {
          const cleanup = effect.fn()
          if (typeof cleanup === 'function') inst.cleanups[idx] = cleanup
        } catch {
          // Effects in the UI module are resilient; surface via assertions instead.
        }
      }
      inst.pendingEffects = []
    }
    // Unmounted components: run effect cleanups and drop their state.
    for (const [compPath, inst] of [...instances.entries()]) {
      if (touched.has(compPath)) continue
      for (const cleanup of inst.cleanups) {
        try { if (typeof cleanup === 'function') cleanup() } catch {}
      }
      instances.delete(compPath)
    }
  }

  function render() {
    dirty = false
    touched = new Map()
    const out = runComponent(rootComponent, {}, 'root')
    const expanded = expand(out, 'root')
    tree = expanded || { type: 'div', props: {}, children: [] }
    runEffects()
    return tree
  }

  async function flush(cycles = 12) {
    for (let i = 0; i < cycles; i++) {
      if (dirty || tree === null) render()
      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 0))
      if (dirty) render()
    }
    if (dirty || tree === null) render()
    return tree
  }

  return {
    hooks,
    render,
    flush,
    get tree() { return tree },
  }
}

export function loadClientUi({ fetchImpl, currentSessionId = '', workspaceProvider = null, initialStorage = null, renderSlot = null }) {
  let loadedSpec = null
  const opened = []
  const storage = initialStorage instanceof Map ? initialStorage : new Map()
  const dom = fakeDomNode()
  const intervals = new Map()
  let nextIntervalId = 1
  const sandbox = {
    console,
    setTimeout,
    clearTimeout,
    setInterval(fn, ms) {
      const id = nextIntervalId++
      intervals.set(id, { fn, ms })
      return id
    },
    clearInterval(id) {
      intervals.delete(id)
    },
    queueMicrotask,
    fetch: fetchImpl,
    URL,
    URLSearchParams,
    AbortController,
    Response,
    Request,
    Headers,
    window: {
      __ModuleLoader__: {
        load(spec) { loadedSpec = spec },
      },
      localStorage: {
        getItem(key) { return storage.has(key) ? storage.get(key) : null },
        setItem(key, value) { storage.set(key, String(value)) },
      },
      matchMedia() { return { matches: true, addEventListener() {}, removeEventListener() {} } },
      requestAnimationFrame(fn) { fn(); return 1 },
      cancelAnimationFrame() {},
      open(...args) { opened.push({ url: args[0], target: args[1], features: args[2] }) },
      confirm() { return true },
      getComputedStyle() { return { backgroundColor: '#111' } },
    },
    document: {
      documentElement: dom,
      body: dom,
      baseURI: 'http://dsh.test/',
      addEventListener() {},
      removeEventListener() {},
      querySelectorAll() { return [] },
      querySelector() { return null },
    },
    MutationObserver: class {
      observe() {}
      disconnect() {}
    },
  }
  const code = fs.readFileSync(CLIENT_JS, 'utf8')
  vm.runInNewContext(code, sandbox, { filename: CLIENT_JS })
  assert.ok(loadedSpec && typeof loadedSpec.factory === 'function')

  let rootRenderFn = null
  let cleanup = null
  const slots = []
  const uiWorkspaceProvider = workspaceProvider
    ? () => workspaceProvider()
    : () => ({
        mainReference: currentSessionId ? { sessionId: currentSessionId } : null,
        selection: { getSnapshot: () => (currentSessionId ? { sessionId: currentSessionId } : null) },
      })
  let uiWorkspace = uiWorkspaceProvider()
  const hookForward = {}
  const mod = loadedSpec.factory((name) => {
    if (name === 'react') {
      return {
        createElement: (...args) => hookForward.createElement(...args),
        useState: (v) => hookForward.useState(v),
        useCallback: (fn, deps) => hookForward.useCallback(fn, deps),
        useMemo: (fn, deps) => hookForward.useMemo(fn, deps),
        useEffect: (fn, deps) => hookForward.useEffect(fn, deps),
        useRef: (v) => hookForward.useRef(v),
      }
    }
    throw new Error('unexpected require: ' + name)
  })

  const ctx = {
    effect(fn) { cleanup = fn(); return cleanup },
    get(name) {
      if (name === 'slots') {
        return {
          inject(_slotName, factory) { factory() },
          register(meta, renderFn) {
            const entry = { meta: meta || {}, renderFn, active: true }
            slots.push(entry)
            if (entry.meta.name === 'settings.section') rootRenderFn = renderFn
            if (!rootRenderFn) rootRenderFn = renderFn
            return () => { entry.active = false }
          },
        }
      }
      if (name === 'uiWorkspace') {
        uiWorkspace = uiWorkspaceProvider()
        return uiWorkspace
      }
      return null
    },
  }
  mod.apply(ctx)
  assert.equal(typeof rootRenderFn, 'function', 'settings section renderer must be registered')

  let rootComponent = () => rootRenderFn()
  if (renderSlot) {
    const reg = slots.find(entry =>
      entry.meta.name === renderSlot.name && (!renderSlot.id || entry.meta.id === renderSlot.id))
    assert.ok(reg, `slot renderer must be registered: ${renderSlot.name}${renderSlot.id ? '/' + renderSlot.id : ''}`)
    const getPropsList = typeof renderSlot.getPropsList === 'function'
      ? renderSlot.getPropsList
      : () => (Array.isArray(renderSlot.propsList) ? renderSlot.propsList : [renderSlot.props || {}])
    rootComponent = () => {
      const list = getPropsList()
      return renderer.hooks.createElement(
        'div',
        null,
        list.map((props, idx) => renderer.hooks.createElement(
          'div',
          { key: idx, 'data-slot-row-index': String(idx) },
          renderer.hooks.createElement(reg.renderFn, props || {}),
        )),
      )
    }
  }
  const renderer = createUiRenderer(rootComponent)
  Object.assign(hookForward, renderer.hooks)
  renderer.render()
  return { renderer, cleanup, storage, uiWorkspace, opened, slots, intervals }
}

export function nodeText(node) {
  if (!node) return ''
  if (node.type === '#text') return node.text
  return (node.children || []).map(nodeText).join('')
}

export function allNodes(node) {
  const out = []
  const walk = (n) => {
    if (!n) return
    out.push(n)
    for (const c of n.children || []) walk(c)
  }
  walk(node)
  return out
}

export function findById(root, id) {
  return allNodes(root).find(n => n.props && n.props.id === id) || null
}

export function findAll(root, predicate) {
  return allNodes(root).filter(n => n.props && predicate(n))
}

export function findButton(root, labelPart) {
  return allNodes(root).find(n =>
    n.type === 'button' && nodeText(n).includes(labelPart)) || null
}

export function clickNode(node) {
  assert.ok(node, 'click target must exist')
  assert.equal(typeof node.props.onClick, 'function', `node ${node.type}#${node.props.id || ''} has no onClick`)
  return node.props.onClick({
    target: node,
    currentTarget: node,
    preventDefault() {},
    stopPropagation() {},
  })
}

export function changeNode(node, value) {
  assert.ok(node, 'change target must exist')
  assert.equal(typeof node.props.onChange, 'function', 'node has no onChange')
  return node.props.onChange({ target: { value }, currentTarget: { value } })
}

export function optionValues(selectNode) {
  return allNodes(selectNode)
    .filter(n => n.type === 'option')
    .map(n => ({ value: String(n.props.value ?? ''), text: nodeText(n) }))
}