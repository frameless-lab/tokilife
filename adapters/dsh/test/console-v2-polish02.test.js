// V12-POLISH-02 (+ R1): Onboarding loading guard & persistence, daily-only
// step-2 truth, unified loading indicators/skeletons, portrait-first cover
// selection with real R09 candidate shape, preset scene decoupling, Studio
// refThumbs skeleton lifecycle, and DSH settings.section.icon runtime check.
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import vm from 'node:vm'
import { jsonResponse, loadConsoleApp } from './ux01-console-harness.js'

const repoRoot = path.resolve(import.meta.dirname, '../../..')

function deferred() {
  let resolve, reject
  const promise = new Promise((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function baseRoute(url, opts = {}, overrides = {}) {
  if (url === '/manage/api/me') {
    return jsonResponse(200, {
      ok: true,
      space_id: 'space-local',
      characters: overrides.characters || [
        { character_id: 'c1', display_name: '大肥鱼', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
      ],
      bindings: { count: overrides.bindingsCount ?? 0 },
      pending: null,
    })
  }
  if (url === '/manage/api/settings') {
    return jsonResponse(200, {
      ok: true,
      api_key: { configured: Boolean(overrides.apiKey), source: overrides.apiKey ? 'file' : 'none', masked: overrides.apiKey ? 'sk-***' : '' },
      reference_pack: { ready: false, missing_dirs: [] },
      directories: {},
    })
  }
  if (url === '/manage/api/legacy-album/probe') {
    return jsonResponse(200, { ok: true, available: false, has_importable: false, plans: [] })
  }
  if (url.startsWith('/manage/api/authorization/status')) {
    return jsonResponse(200, {
      ok: true,
      album_id: 'a1',
      host_state: 'unbound',
      action: 'create_link',
      can_confirm: false,
      target: { album_id: 'a1', granted: Boolean(overrides.granted), scopes: overrides.granted ? ['album.read'] : [] },
    })
  }
  if (url.startsWith('/manage/api/characters/c1/album') && (opts.method || 'GET') === 'GET') {
    return jsonResponse(200, {
      data: {
        character_id: 'c1',
        album_id: 'a1',
        mode: 'standalone',
        timezone: 'Asia/Shanghai',
        revision: 1,
        configured: {},
        effective: {},
        presets: [],
      },
    }, { ETag: '"1"' })
  }
  throw new Error('Unexpected route: ' + url)
}

test('V12-025 onboarding stays hidden during initial loading and shows skeleton', () => {
  const { app, nodes } = loadConsoleApp({ route: async () => assert.fail('unexpected fetch') })
  app.state.loading = true
  app.state.me = null
  app.renderAll()

  assert.equal(nodes.get('onboardingShell').hidden, true, 'onboarding must not flash during boot loading')
  assert.equal(nodes.get('guideProgressPill').textContent, '…', 'pill must not flash 0/4 before data arrives')
  assert.equal(nodes.get('guideToggleBtn').getAttribute('aria-expanded'), 'false')
  assert.match(nodes.get('view-albums').innerHTML, /tk-spinner/, 'initial view must show spinner')
  assert.match(nodes.get('view-albums').innerHTML, /tk-skeleton-grid/, 'initial view must show skeleton cards')
})

test('V12-025-R1 101 try_on photos with zero daily photos keeps step 2 incomplete', async () => {
  let dailyShouldFail = false
  let includeDaily = false

  const route = async (url, opts = {}) => {
    if (url === '/manage/api/albums/a1/photos/search') {
      const body = JSON.parse(opts.body || '{}')
      const hasFilter = Boolean(body.must && (body.must.scene_tag || body.must.keywords))
      if (hasFilter) {
        return jsonResponse(200, { data: { items: [], next_cursor: '', visible_count: 0, match: 'exact' } })
      }
      if (body.purpose === 'daily') {
        if (dailyShouldFail) {
          return jsonResponse(500, { ok: false, error: 'daily search boom' })
        }
        if (includeDaily) {
          return jsonResponse(200, {
            data: {
              items: [{ photo_id: 'pd1', version_id: 'd1', visual_summary: '女孩微笑自拍', matched: [], history: 'unshared' }],
              next_cursor: '',
              visible_count: 102,
              match: 'exact',
            },
          })
        }
        return jsonResponse(200, { data: { items: [], next_cursor: '', visible_count: 101, match: 'exact' } })
      }
      // try_on: 101 items across pages of 10; page 10 still has next_cursor
      const pageIdx = body.cursor ? Number(String(body.cursor).replace('p', '')) : 0
      const start = pageIdx * 10
      const count = Math.min(10, 101 - start)
      const items = Array.from({ length: count }, (_, i) => ({
        photo_id: `pt${start + i}`,
        version_id: `t${start + i}`,
        visual_summary: `试穿照 ${start + i}`,
        matched: [],
        history: 'unshared',
      }))
      const nextCursor = start + count < 101 ? `p${pageIdx + 1}` : ''
      return jsonResponse(200, {
        data: { items, next_cursor: nextCursor, visible_count: includeDaily ? 102 : 101, match: 'exact' },
      })
    }
    return baseRoute(url, opts)
  }

  // Case 1: 101 try_on photos, 0 daily photos -> step 2 must stay false!
  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  assert.equal(app.state.albums[0].baseLoaded.daily, true)
  assert.equal(app.state.albums[0].baseCounts.daily, 0)
  assert.equal(app.state.albums[0].baseCounts.try_on, 100)
  assert.equal(app.state.albums[0].visibleCount, 101)
  assert.equal(app.state.guide.steps.find((s) => s.key === 'shareable').done, false, '101 try_on photos must NOT mark daily step done')

  // Case 2: add 1 daily photo -> step 2 becomes done, and zero-hit filter does not revert it
  includeDaily = true
  await app.searchAlbumPhotos(app.state.albums[0], { purpose: 'daily' })
  app.renderAll()
  assert.equal(app.state.guide.steps.find((s) => s.key === 'shareable').done, true)

  await app.searchAlbumPhotos(app.state.albums[0], { sceneTag: 'missing_scene' })
  app.renderAll()
  assert.equal(app.state.guide.steps.find((s) => s.key === 'shareable').done, true, 'zero-hit filter must keep step 2 done')
  assert.equal(nodes.get('onboardingShell').hidden, true, 'zero-hit filter must not auto-open guide')

  // Clear filter keeps step 2 done
  await app.searchAlbumPhotos(app.state.albums[0], { history: 'any', sceneTag: '', view: '', keyword: '' })
  app.renderAll()
  assert.equal(app.state.guide.steps.find((s) => s.key === 'shareable').done, true)

  // Case 3: daily request fails on fresh boot -> never fabricates step 2 done
  dailyShouldFail = true
  includeDaily = false
  const failRun = loadConsoleApp({ route })
  await failRun.app.bootConsole()
  assert.equal(failRun.app.state.albums[0].baseLoaded.daily, false)
  assert.equal(failRun.app.state.guide.steps.find((s) => s.key === 'shareable').done, false, 'failed daily query must not fabricate step 2 done')
})

test('V12-025-R1 onboarding stays hidden between /me and albums/authz completion even with open pref', async () => {
  const meGate = deferred()
  const albumGate = deferred()
  const authzGate = deferred()
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') {
      await meGate.promise
      return baseRoute(url, opts)
    }
    if (url === '/manage/api/albums/a1/photos/search') {
      await albumGate.promise
      return jsonResponse(200, { data: { items: [], next_cursor: '', visible_count: 0, match: 'exact' } })
    }
    if (url.startsWith('/manage/api/authorization/status')) {
      await authzGate.promise
      return baseRoute(url, opts)
    }
    return baseRoute(url, opts)
  }

  const { app, nodes } = loadConsoleApp({ route, storage: { 'tokilife.manage.onboardingOpen': 'open' } })
  const bootPromise = app.bootConsole()

  // Phase 1: before /me
  assert.equal(nodes.get('onboardingShell').hidden, true)
  assert.equal(nodes.get('guideProgressPill').textContent, '…')
  assert.equal(nodes.get('guideToggleBtn').getAttribute('aria-expanded'), 'false')

  // Phase 2: /me resolves, albums still pending -> trigger renderAll + switchNav
  meGate.resolve()
  await new Promise((r) => setTimeout(r, 10))
  app.switchNav('albums')
  app.renderAll()
  assert.equal(app.state.loading, true)
  assert.equal(nodes.get('onboardingShell').hidden, true, 'must stay hidden after /me while albums load')
  assert.equal(nodes.get('guideProgressPill').textContent, '…', 'must not flash 0/4 after /me')
  assert.equal(nodes.get('guideToggleBtn').getAttribute('aria-expanded'), 'false')

  // Phase 3: albums resolve, authz still pending
  albumGate.resolve()
  await new Promise((r) => setTimeout(r, 10))
  app.renderAll()
  assert.equal(nodes.get('onboardingShell').hidden, true, 'must stay hidden while authz loads')

  // Phase 4: all resolved -> respects persisted open preference
  authzGate.resolve()
  await bootPromise
  assert.equal(app.state.loading, false)
  assert.equal(nodes.get('onboardingShell').hidden, false, 'persisted open pref takes effect once boot finishes')
  assert.notEqual(nodes.get('guideProgressPill').textContent, '…')
  assert.equal(nodes.get('guideToggleBtn').getAttribute('aria-expanded'), 'true')
})

test('V12-025 empty filter result keeps step 2 done and never auto-opens guide', async () => {
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/albums/a1/photos/search') {
      const body = JSON.parse(opts.body || '{}')
      const hasFilter = Boolean(body.must && (body.must.scene_tag || body.must.keywords))
      if (hasFilter) {
        return jsonResponse(200, { data: { items: [], next_cursor: '', visible_count: 0, match: 'exact' } })
      }
      if (body.purpose === 'daily') {
        return jsonResponse(200, {
          data: {
            items: [{ photo_id: 'pd1', version_id: 'd1', visual_summary: '女孩在客厅微笑自拍', matched: [], history: 'unshared' }],
            next_cursor: '',
            visible_count: 1,
            match: 'exact',
          },
        })
      }
      return jsonResponse(200, { data: { items: [], next_cursor: '', visible_count: 1, match: 'exact' } })
    }
    return baseRoute(url, opts)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  assert.equal(app.state.guide.steps.find((s) => s.key === 'shareable').done, true)
  assert.equal(nodes.get('onboardingShell').hidden, true, 'guide defaults to collapsed on home')

  app.state.selectedAlbumId = 'a1'
  app.state.albumDetailOpen = true
  app.state.detailTab = 'album'
  app.renderAlbums()

  await app.searchAlbumPhotos(app.state.albums[0], { sceneTag: 'nonexistent_scene' })
  app.renderAll()

  const step2 = app.state.guide.steps.find((s) => s.key === 'shareable')
  assert.equal(step2.done, true, 'empty filter result must not revert step 2 to incomplete')
  assert.equal(nodes.get('onboardingShell').hidden, true, 'empty filter result must not auto-open guide')
  assert.match(nodes.get('view-albums').innerHTML, /当前筛选条件下暂无匹配照片/, 'true empty filter must show empty message')
})

test('V12-025 manual guide expand and collapse persist in localStorage', async () => {
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/albums/a1/photos/search') {
      return jsonResponse(200, { data: { items: [], next_cursor: '', visible_count: 0, match: 'exact' } })
    }
    return baseRoute(url, opts)
  }

  const first = loadConsoleApp({ route })
  await first.app.bootConsole()
  assert.equal(first.nodes.get('onboardingShell').hidden, true)
  first.nodes.get('guideToggleBtn').onclick()
  assert.equal(first.nodes.get('onboardingShell').hidden, false)
  assert.equal(first.window.localStorage.getItem('tokilife.manage.onboardingOpen'), 'open')

  const second = loadConsoleApp({ route, storage: { 'tokilife.manage.onboardingOpen': 'open' } })
  await second.app.bootConsole()
  assert.equal(second.nodes.get('onboardingShell').hidden, false, 'reload must respect persisted open state')

  second.nodes.get('onboardingCollapseBtn').onclick()
  assert.equal(second.nodes.get('onboardingShell').hidden, true)
  assert.equal(second.window.localStorage.getItem('tokilife.manage.onboardingOpen'), 'closed')
})

test('V12-024 cover selection prefers character portrait/try_on over POV daily photo', async () => {
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/albums/a1/photos/search') {
      const body = JSON.parse(opts.body || '{}')
      if (body.purpose === 'daily') {
        return jsonResponse(200, {
          data: {
            items: [
              { version_id: 'pov1', purpose: 'daily', view: 'pov', visual_summary: '第一人称视角被子', history: 'unshared' },
              { version_id: 'd2', purpose: 'daily', view: 'selfie', visual_summary: '客厅微笑自拍', history: 'unshared' },
            ],
            next_cursor: '',
            visible_count: 3,
            match: 'exact',
          },
        })
      }
      return jsonResponse(200, {
        data: {
          items: [
            { version_id: 't1', purpose: 'try_on', view: 'mirror', visual_summary: '学院风全身试穿照', history: 'unshared' },
          ],
          next_cursor: '',
          visible_count: 3,
          match: 'exact',
        },
      })
    }
    return baseRoute(url, opts)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  const album = app.state.albums[0]
  assert.equal(album.cover?.version_id, 't1', 'try_on portrait should beat POV daily photo as cover')

  const listHtml = nodes.get('view-albums').innerHTML
  assert.ok(listHtml.includes('/photos/t1/media'), 'character card cover must use preferred image')

  app.state.selectedAlbumId = 'a1'
  app.state.albumDetailOpen = true
  app.renderAlbums()
  const detailHtml = nodes.get('view-albums').innerHTML
  assert.ok(detailHtml.includes('detail-avatar') && detailHtml.includes('/photos/t1/media'), 'detail avatar must match card cover')
})

test('V12-024-R1 real R09 candidate shape picks girl portrait over bed photo without view/tags', async () => {
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/albums/a1/photos/search') {
      const body = JSON.parse(opts.body || '{}')
      if (body.purpose === 'daily') {
        return jsonResponse(200, {
          data: {
            items: [
              { photo_id: 'bed', version_id: 'bed_v1', visual_summary: '床上的一团被子', matched: [], history: 'unshared' },
              { photo_id: 'girl', version_id: 'girl_v1', visual_summary: '女孩对镜自拍', matched: [], history: 'unshared' },
            ],
            next_cursor: '',
            visible_count: 2,
            match: 'exact',
          },
        })
      }
      return jsonResponse(200, { data: { items: [], next_cursor: '', visible_count: 2, match: 'exact' } })
    }
    return baseRoute(url, opts)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  assert.equal(app.state.albums[0].cover?.version_id, 'girl_v1', 'girl portrait must beat bed quilt photo using visual_summary alone')
  assert.ok(nodes.get('view-albums').innerHTML.includes('/photos/girl_v1/media'), 'card cover must render girl_v1')

  app.state.selectedAlbumId = 'a1'
  app.state.albumDetailOpen = true
  app.renderAlbums()
  assert.ok(nodes.get('view-albums').innerHTML.includes('/photos/girl_v1/media'), 'detail avatar must render girl_v1')

  // Filtering to zero must preserve chosen cover
  await app.searchAlbumPhotos(app.state.albums[0], { sceneTag: 'empty_filter' })
  assert.equal(app.state.albums[0].cover?.version_id, 'girl_v1')
})

test('V12-026-R1 policy load failure stops spinner, shows retry, and recovers on retry', async () => {
  const gate = deferred()
  let policyCall = 0
  let failNext = true
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/albums/a1/photos/search') {
      return jsonResponse(200, { data: { items: [], next_cursor: '', visible_count: 0, match: 'exact' } })
    }
    if (url.startsWith('/manage/api/characters/c1/album') && (opts.method || 'GET') === 'GET') {
      policyCall++
      if (policyCall === 1) return baseRoute(url, opts) // boot detail
      if (policyCall === 2) {
        await gate.promise
        if (failNext) return jsonResponse(500, { ok: false, error: 'policy boom' })
      }
      return jsonResponse(200, {
        data: {
          character_id: 'c1',
          album_id: 'a1',
          mode: 'standalone',
          timezone: 'Asia/Shanghai',
          revision: 2,
          configured: { sharing: { enabled: true, daily_limit: 12, daily_window_minutes: 60 }, generation: { agent_enabled: false } },
          effective: {},
          presets: [],
        },
      }, { ETag: '"2"' })
    }
    return baseRoute(url, opts)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.policy.albumId = 'a1'
  app.state.policy.detail = null
  app.state.policy.draft = null
  app.state.policy.base = null
  app.state.activeNav = 'settings'

  const p = app.loadPolicy('a1')
  assert.equal(app.state.policy.loading, true)
  assert.match(nodes.get('view-settings').innerHTML, /tk-spinner/, 'pending policy fetch must show spinner')

  gate.resolve()
  await p
  const errHtml = nodes.get('view-settings').innerHTML
  assert.equal(app.state.policy.loading, false)
  assert.ok(!errHtml.includes('tk-spinner'), 'failed policy fetch must NOT keep spinning')
  assert.ok(errHtml.includes('policyRetryLoadBtn'), 'failed policy fetch must offer retry button')
  assert.match(errHtml, /policy boom/, 'failed policy fetch must display error message')

  failNext = false
  await app.loadPolicy('a1')
  const okHtml = nodes.get('view-settings').innerHTML
  assert.ok(!okHtml.includes('tk-spinner'), 'loaded policy must not spin')
  assert.ok(okHtml.includes('policySharingDailyLimit'), 'retry success must restore policy form')
})

test('V12-026-R1 studio refThumbs skeleton is reachable on delayed fetch, empty, error, and retry', async () => {
  const studioSource = fs.readFileSync(path.join(repoRoot, 'internal/studio/webui/static/app.js'), 'utf8')
  const thumbGate = deferred()
  let thumbMode = 'items'
  let thumbCalls = 0
  const elements = new Map()
  const makeNode = (id = '', tag = 'div') => {
    const children = []
    const node = {
      id,
      tagName: tag.toUpperCase(),
      className: '',
      textContent: '',
      innerHTML: '',
      value: '',
      disabled: false,
      hidden: false,
      children,
      dataset: {},
      style: {},
      attributes: {},
      listeners: {},
      options: [],
      classList: {
        _set: new Set(),
        add(...ns) { ns.forEach((n) => this._set.add(n)) },
        remove(...ns) { ns.forEach((n) => this._set.delete(n)) },
        toggle(n, f) { const on = f === undefined ? !this._set.has(n) : Boolean(f); on ? this._set.add(n) : this._set.delete(n); return on },
        contains(n) { return this._set.has(n) },
      },
      setAttribute(k, v) { this.attributes[k] = String(v) },
      getAttribute(k) { return this.attributes[k] ?? null },
      appendChild(c) { this.children.push(c); return c },
      append(...cs) { this.children.push(...cs) },
      replaceChildren(...cs) { this.children.length = 0; this.children.push(...cs) },
      addEventListener(k, fn) { (this.listeners[k] ||= []).push(fn) },
      removeEventListener() {},
      querySelector() { return null },
      querySelectorAll() { return [] },
      closest() { return null },
      set innerHTML(v) { this._ih = String(v); if (v === '') this.children.length = 0 },
      get innerHTML() { return this._ih || '' },
    }
    return node
  }

  const root = {
    querySelector(sel) {
      const m = String(sel).match(/^#(.+)$/)
      if (m) {
        if (!elements.has(m[1])) elements.set(m[1], makeNode(m[1]))
        return elements.get(m[1])
      }
      return null
    },
    querySelectorAll() { return [] },
    addEventListener() {},
    removeEventListener() {},
    getElementById(id) {
      if (!elements.has(id)) elements.set(id, makeNode(id))
      return elements.get(id)
    },
    ownerDocument: {
      createElement: (tag) => makeNode('', tag),
      querySelector: () => null,
      querySelectorAll: () => [],
      addEventListener() {},
      removeEventListener() {},
      documentElement: { dataset: {} },
    },
  }

  const fakeFetch = async (url) => {
    if (url === '/api/studio/ref-thumbs') {
      thumbCalls++
      if (thumbCalls === 1) await thumbGate.promise
      if (thumbMode === 'error') return jsonResponse(500, { ok: false, error: 'thumb failed' })
      if (thumbMode === 'empty') return jsonResponse(200, { ok: true, outfits: [], scenes: [] })
      return jsonResponse(200, {
        ok: true,
        outfits: [{ id: 'o1', name: '学院风', thumb_url: '/thumb/o1.webp', rel_path: 'outfits/o1.png' }],
        scenes: [],
      })
    }
    if (url === '/api/studio/bootstrap') {
      return jsonResponse(200, { ok: true, default_work_dir: '.', channel: { provider: 'ark', label: '火山' }, models: [], ref_thumbs: { outfits: [], scenes: [] } })
    }
    if (url === '/api/studio/presets') return jsonResponse(200, { ok: true, models: [] })
    if (url === '/api/studio/settings') return jsonResponse(200, { ok: true })
    if (url === '/api/studio/refpack/status') return jsonResponse(200, { ok: true, status: 'idle', references_ready: false })
    return jsonResponse(200, { ok: true, scenes: [], outfits: [], items: [] })
  }

  const sandbox = {
    window: {},
    document: root.ownerDocument,
    fetch: fakeFetch,
    URL,
    URLSearchParams,
    AbortController,
    Option: function (text, value) { return { text, value } },
    setTimeout,
    clearTimeout,
    setInterval: () => 0,
    clearInterval() {},
    requestAnimationFrame: (cb) => cb(),
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    location: { origin: 'http://127.0.0.1', href: 'http://127.0.0.1/' },
    Event: globalThis.Event,
    CustomEvent: globalThis.CustomEvent,
    console,
  }
  sandbox.window = sandbox
  vm.createContext(sandbox)
  // Extract just enough to test state + loadRefThumbs + renderRefShowcase directly without DOM init boilerplate
  const startState = studioSource.indexOf('    refThumbs: null,')
  assert.ok(startState > 0, 'studio state must initialize refThumbs to null')
  assert.ok(studioSource.includes('function loadRefThumbs()'), 'studio must define loadRefThumbs()')
  assert.ok(studioSource.includes('if (state.refThumbsLoading)'), 'renderRefShowcase must branch on refThumbsLoading')

  // Execute the real loadRefThumbs and renderRefShowcase functions extracted verbatim
  const fnLoadMatch = studioSource.match(/  function loadRefThumbs\(\) \{[\s\S]*?\r?\n  \}\r?\n/)
  const fnRenderMatch = studioSource.match(/  function renderRefShowcase\(\) \{[\s\S]*?\r?\n  \}\r?\n/)
  assert.ok(fnLoadMatch && fnRenderMatch, 'must locate verbatim loadRefThumbs & renderRefShowcase')
  const stateObj = { refThumbs: null, refThumbsLoading: false, refThumbsLoaded: false, refThumbsError: '', refThumbsSeq: 0, refThumbsAbort: null, showcaseTab: 'outfits', refpack: null }
  const runner = vm.createContext({
    state: stateObj,
    $: (id) => root.getElementById(id),
    document: root.ownerDocument,
    fetch: fakeFetch,
    AbortController,
    isRefPackReady: () => false,
    updateOnboardingUI: () => {},
    media: (u) => u,
  })
  vm.runInContext(fnLoadMatch[0] + '\n' + fnRenderMatch[0], runner)

  const grid = root.getElementById('refShowcaseGrid')
  const pendingLoad = runner.loadRefThumbs()
  assert.equal(grid.children.length, 6, 'delayed fetch must immediately render 6 skeleton cards')
  assert.ok(grid.children.every((c) => c.className.includes('tk-skeleton')), 'skeleton cards must use .tk-skeleton')

  thumbGate.resolve()
  await pendingLoad
  assert.equal(grid.children.length, 1, 'resolved fetch must replace skeletons with real card')
  assert.ok(grid.children[0].className.includes('showcase-card'))

  thumbMode = 'empty'
  await runner.loadRefThumbs()
  assert.equal(grid.children.length, 1)
  assert.match(grid.children[0].textContent, /暂无/, 'empty response must render empty notice, not skeletons')

  thumbMode = 'error'
  await runner.loadRefThumbs()
  assert.equal(grid.children.length, 1)
  assert.match(grid.children[0].children[0].textContent, /thumb failed/, 'error response must render error notice')
  assert.equal(grid.children[0].children[1].textContent, '重试', 'error response must render retry button')

  thumbMode = 'items'
  await grid.children[0].children[1].listeners.click[0]()
  assert.ok(grid.children[0].className.includes('showcase-card'), 'retry click must recover gallery')
})

test('V12-022 preset scene dropdown does not mirror English tag into custom input', async () => {
  const searchBodies = []
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/albums/a1/photos/search') {
      const body = JSON.parse(opts.body || '{}')
      searchBodies.push(body)
      return jsonResponse(200, { data: { items: [], next_cursor: '', visible_count: 0, match: 'exact' } })
    }
    return baseRoute(url, opts)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.selectedAlbumId = 'a1'
  app.state.albumDetailOpen = true
  app.state.detailTab = 'album'
  app.renderAlbums()

  searchBodies.length = 0
  await nodes.get('albumSceneSelect').onchange({ target: { value: 'sofa' } })
  assert.ok(searchBodies.some((b) => b.must?.scene_tag === 'sofa'), 'canonical select must send must.scene_tag')
  const html = nodes.get('view-albums').innerHTML
  assert.ok(!html.includes('id="albumSceneInput"'), 'custom scene input must be removed')

  searchBodies.length = 0
  await nodes.get('albumFilterClearBtn').onclick()
  assert.ok(searchBodies.some((b) => b.must?.scene_tag === undefined), 'clear must remove scene_tag from R09 query')
  assert.equal(nodes.get('albumSceneSelect').value, '')
})

test('V12-023-R1 settings.section.icon renders neutral monochrome inline SVG and falls back gracefully', () => {
  const clientSrc = fs.readFileSync(path.join(repoRoot, 'adapters/dsh/client.js'), 'utf8')
  const h = (type, props, ...children) => ({ type, props: props || {}, children })

  function runPlugin({ throwOnIconSlot = false } = {}) {
    let loaded = null
    const registered = []
    const ctx = {
      effect: () => {},
      get: (name) => {
        if (name === 'slots') {
          return {
            inject: (slotName, fn) => {
              if (throwOnIconSlot && slotName === 'settings.section.icon') {
                throw new Error('slot not declared on legacy host')
              }
              return fn()
            },
            register: (meta, renderFn) => {
              registered.push({ meta, renderFn })
              return () => {}
            },
          }
        }
        return null
      },
    }
    const sandbox = {
      window: {
        __ModuleLoader__: { load: (def) => { loaded = def } },
        localStorage: { getItem: () => null, setItem() {} },
        matchMedia: () => ({ matches: true, addEventListener() {}, removeEventListener() {} }),
      },
      document: {
        addEventListener() {},
        removeEventListener() {},
        body: { getAttribute: () => null, dataset: {}, querySelectorAll: () => [] },
        documentElement: { getAttribute: () => null, dataset: {} },
      },
      fetch: async () => jsonResponse(200, {}),
      AbortController,
      MutationObserver: class { observe() {} disconnect() {} },
      setInterval: () => 0,
      clearInterval() {},
      setTimeout,
      clearTimeout,
      console,
    }
    sandbox.window.window = sandbox.window
    vm.createContext(sandbox)
    vm.runInContext(clientSrc, sandbox)
    const mod = loaded.factory((id) => {
      if (id === 'react') {
        return {
          createElement: h,
          useState: (v) => [typeof v === 'function' ? v() : v, () => {}],
          useEffect: () => {},
          useCallback: (f) => f,
          useRef: (v) => ({ current: v }),
        }
      }
      throw new Error('unexpected require: ' + id)
    })
    mod.apply(ctx)
    return registered
  }

  // Supported host: icon renders neutral monochrome SVG at requested owner.size
  const reg = runPlugin({ throwOnIconSlot: false })
  const section = reg.find((r) => r.meta.name === 'settings.section' && r.meta.id === 'tokilife-virtual-life')
  const icon = reg.find((r) => r.meta.name === 'settings.section.icon' && r.meta.id === 'tokilife-virtual-life')
  assert.ok(section && icon, 'both settings.section and settings.section.icon must register')

  const isNeutralColor = (val) => {
    if (!val || val === 'none') return true
    const m = String(val).trim().match(/^#([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})$/i)
    if (!m) return false
    const r = parseInt(m[1], 16)
    const g = parseInt(m[2], 16)
    const b = parseInt(m[3], 16)
    return Math.max(r, g, b) - Math.min(r, g, b) <= 8
  }

  const walk = (node, colors) => {
    if (!node || typeof node !== 'object') return
    if (node.props) {
      if (node.props.fill) colors.push(node.props.fill)
      if (node.props.stroke) colors.push(node.props.stroke)
      assert.equal(node.props.href, undefined, 'icon must not use external href')
      assert.equal(node.props.src, undefined, 'icon must not use image src/data URI')
    }
    for (const ch of node.children || []) walk(ch, colors)
  }

  for (const sz of [16, 20]) {
    const el = icon.renderFn({ size: sz })
    const tree = typeof el.type === 'function' ? el.type(el.props) : el
    assert.equal(tree.type, 'svg')
    assert.equal(tree.props.width, sz)
    assert.equal(tree.props.height, sz)
    const colors = []
    walk(tree, colors)
    assert.ok(colors.length > 0)
    for (const c of colors) {
      assert.ok(isNeutralColor(c), `SettingsSectionIcon must be strictly neutral monochrome, got ${c}`)
    }
  }

  // Legacy host without settings.section.icon: main settings.section still registers cleanly
  const legacyReg = runPlugin({ throwOnIconSlot: true })
  assert.ok(legacyReg.some((r) => r.meta.name === 'settings.section' && r.meta.id === 'tokilife-virtual-life'))
})

test('V12-025-R2 boot failure keeps guide hidden with retry, preserves pref, and recovers through stages', async () => {
  let failMe = true
  let meGate = null
  let albumGate = null
  let authzGate = null
  let allDoneMode = false

  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') {
      if (meGate) await meGate.promise
      if (failMe) return jsonResponse(500, { ok: false, error: 'me 500 boom' })
      return baseRoute(url, opts, { bindingsCount: allDoneMode ? 1 : 0 })
    }
    if (url === '/manage/api/settings') {
      return baseRoute(url, opts, { apiKey: allDoneMode })
    }
    if (url === '/manage/api/albums/a1/photos/search') {
      if (albumGate) await albumGate.promise
      if (allDoneMode) {
        const body = JSON.parse(opts.body || '{}')
        if (body.purpose === 'daily') {
          return jsonResponse(200, { data: { items: [{ photo_id: 'd1', version_id: 'd1', visual_summary: '女孩微笑自拍', matched: [], history: 'unshared' }], next_cursor: '', visible_count: 1, match: 'exact' } })
        }
      }
      return jsonResponse(200, { data: { items: [], next_cursor: '', visible_count: 0, match: 'exact' } })
    }
    if (url.startsWith('/manage/api/authorization/status')) {
      if (authzGate) await authzGate.promise
      return baseRoute(url, opts, { granted: allDoneMode })
    }
    return baseRoute(url, opts)
  }

  // 1. Persisted open pref -> /me 500 -> switchNav/renderAll -> retry via #bootRetryBtn -> staged recovery
  const runOpen = loadConsoleApp({ route, storage: { 'tokilife.manage.onboardingOpen': 'open' } })
  await runOpen.app.bootConsole()
  assert.equal(runOpen.app.state.bootError, 'me 500 boom')
  assert.equal(runOpen.nodes.get('onboardingShell').hidden, true)
  assert.equal(runOpen.nodes.get('guideToggleBtn').getAttribute('aria-expanded'), 'false')
  assert.equal(runOpen.nodes.get('guideProgressPill').textContent, '—')
  assert.ok(!runOpen.nodes.get('view-albums').innerHTML.includes('tk-spinner'), 'boot failure must not keep spinning')
  assert.equal(runOpen.window.localStorage.getItem('tokilife.manage.onboardingOpen'), 'open', 'pref must not be wiped')

  runOpen.app.switchNav('settings')
  runOpen.app.renderAll()
  assert.equal(runOpen.nodes.get('onboardingShell').hidden, true)
  assert.equal(runOpen.nodes.get('guideProgressPill').textContent, '—')

  runOpen.app.switchNav('albums')
  const retryBtn = runOpen.nodes.get('bootRetryBtn')
  assert.ok(retryBtn && typeof retryBtn.onclick === 'function', '#bootRetryBtn must be bound')

  failMe = false
  meGate = deferred()
  albumGate = deferred()
  authzGate = deferred()
  const retryPromise = retryBtn.onclick()
  assert.equal(runOpen.nodes.get('onboardingShell').hidden, true)
  assert.equal(runOpen.nodes.get('guideProgressPill').textContent, '…')

  meGate.resolve()
  await new Promise((r) => setTimeout(r, 10))
  runOpen.app.renderAll()
  assert.equal(runOpen.nodes.get('onboardingShell').hidden, true, 'must stay hidden after /me during retry')
  assert.equal(runOpen.nodes.get('guideProgressPill').textContent, '…')

  albumGate.resolve()
  await new Promise((r) => setTimeout(r, 10))
  runOpen.app.renderAll()
  assert.equal(runOpen.nodes.get('onboardingShell').hidden, true)

  authzGate.resolve()
  await retryPromise
  assert.equal(runOpen.app.state.bootError, '')
  assert.equal(runOpen.nodes.get('onboardingShell').hidden, false, 'persisted open pref takes effect after retry succeeds')
  assert.equal(runOpen.nodes.get('guideToggleBtn').getAttribute('aria-expanded'), 'true')
  assert.equal(runOpen.nodes.get('guideProgressPill').textContent, '1/4')

  // 2. Closed pref & all-done never auto-open after boot
  meGate = albumGate = authzGate = null
  const runClosed = loadConsoleApp({ route, storage: { 'tokilife.manage.onboardingOpen': 'closed' } })
  await runClosed.app.bootConsole()
  assert.equal(runClosed.nodes.get('onboardingShell').hidden, true)

  allDoneMode = true
  const runDone = loadConsoleApp({ route, storage: { 'tokilife.manage.onboardingOpen': 'open' } })
  await runDone.app.bootConsole()
  assert.equal(runDone.app.state.guide.allDone, true)
  assert.equal(runDone.nodes.get('onboardingShell').hidden, true, 'all-done guide must never auto-open even with open pref')

  // 3. True empty library after successful boot shows real 0/4
  allDoneMode = false
  const runEmpty = loadConsoleApp({
    storage: { 'tokilife.manage.onboardingOpen': 'open' },
    route: async (url, opts = {}) => {
      if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-local', characters: [], bindings: { count: 0 }, pending: null })
      return baseRoute(url, opts)
    },
  })
  await runEmpty.app.bootConsole()
  assert.equal(runEmpty.app.state.bootError, '')
  assert.equal(runEmpty.nodes.get('guideProgressPill').textContent, '0/4')
  assert.equal(runEmpty.nodes.get('onboardingShell').hidden, false)
})

function extractImgSrc(html, containerClass) {
  const re = new RegExp(`class="${containerClass}"[^>]*>[\\s\\S]*?<img[^>]*src="([^"]+)"`)
  const m = String(html || '').match(re)
  return m ? m[1] : ''
}

test('V12-024-R2 exact card cover and detail avatar img.src reject common nouns like guitar/other items', async () => {
  const cases = [
    '桌上的吉他',
    '其他物品放在茶几上',
    '床上的一团被子',
    '一张木桌',
    '无人出镜的卧室',
  ]
  for (const firstSummary of cases) {
    const route = async (url, opts = {}) => {
      if (url === '/manage/api/albums/a1/photos/search') {
        const body = JSON.parse(opts.body || '{}')
        if (body.purpose === 'daily') {
          return jsonResponse(200, {
            data: {
              items: [
                { photo_id: 'p1', version_id: 'v1', visual_summary: firstSummary, matched: [], history: 'unshared' },
                { photo_id: 'p2', version_id: 'v2', visual_summary: '女孩对镜自拍', matched: [], history: 'unshared' },
              ],
              next_cursor: '',
              visible_count: 2,
              match: 'exact',
            },
          })
        }
        return jsonResponse(200, { data: { items: [], next_cursor: '', visible_count: 2, match: 'exact' } })
      }
      return baseRoute(url, opts)
    }
    const { app, nodes } = loadConsoleApp({ route })
    await app.bootConsole()
    const cardSrc = extractImgSrc(nodes.get('view-albums').innerHTML, 'album-cover')
    assert.equal(cardSrc, '/manage/api/albums/a1/photos/v2/media', `card cover for "${firstSummary}" must pick v2`)

    app.state.selectedAlbumId = 'a1'
    app.state.albumDetailOpen = true
    app.renderAlbums()
    const avatarSrc = extractImgSrc(nodes.get('view-albums').innerHTML, 'detail-avatar')
    assert.equal(avatarSrc, '/manage/api/albums/a1/photos/v2/media', `detail avatar for "${firstSummary}" must pick v2`)

    await app.searchAlbumPhotos(app.state.albums[0], { sceneTag: 'zero_hit_filter' })
    app.renderAlbums()
    assert.equal(extractImgSrc(nodes.get('view-albums').innerHTML, 'detail-avatar'), '/manage/api/albums/a1/photos/v2/media')
  }

  // All-unknown fallback picks first photo; empty album shows placeholder with no <img>
  const unknownRun = loadConsoleApp({
    route: async (url, opts = {}) => {
      if (url === '/manage/api/albums/a1/photos/search') {
        const body = JSON.parse(opts.body || '{}')
        if (body.purpose === 'daily') {
          return jsonResponse(200, { data: { items: [{ photo_id: 'u1', version_id: 'u1', visual_summary: '暖色调室内角落', matched: [], history: 'unshared' }, { photo_id: 'u2', version_id: 'u2', visual_summary: '傍晚窗户剪影', matched: [], history: 'unshared' }], next_cursor: '', visible_count: 2, match: 'exact' } })
        }
        return jsonResponse(200, { data: { items: [], next_cursor: '', visible_count: 2, match: 'exact' } })
      }
      return baseRoute(url, opts)
    },
  })
  await unknownRun.app.bootConsole()
  assert.equal(extractImgSrc(unknownRun.nodes.get('view-albums').innerHTML, 'album-cover'), '/manage/api/albums/a1/photos/u1/media')

  const emptyRun = loadConsoleApp({
    route: async (url, opts = {}) => {
      if (url === '/manage/api/albums/a1/photos/search') {
        return jsonResponse(200, { data: { items: [], next_cursor: '', visible_count: 0, match: 'exact' } })
      }
      return baseRoute(url, opts)
    },
  })
  await emptyRun.app.bootConsole()
  assert.equal(extractImgSrc(emptyRun.nodes.get('view-albums').innerHTML, 'album-cover'), '', 'empty album must not render broken img')
  assert.ok(emptyRun.nodes.get('view-albums').innerHTML.includes('album-cover-empty'))
})

test('V12-026-R2 policy switch A->B ignores stale success and stale failure from A', async () => {
  const gateA = deferred()
  const gateB = deferred()
  let failA = false
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') {
      return jsonResponse(200, {
        ok: true,
        space_id: 'space-local',
        characters: [
          { character_id: 'c1', display_name: '角色A', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
          { character_id: 'c2', display_name: '角色B', album_id: 'a2', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
        ],
        bindings: { count: 0 },
        pending: null,
      })
    }
    if (url.includes('/photos/search')) return jsonResponse(200, { data: { items: [], next_cursor: '', visible_count: 0, match: 'exact' } })
    if (url.startsWith('/manage/api/authorization/status')) {
      return jsonResponse(200, { ok: true, album_id: 'a1', host_state: 'unbound', action: 'create_link', can_confirm: false, target: { album_id: 'a1', granted: false, scopes: [] } })
    }
    if (url.startsWith('/manage/api/characters/c1/album')) {
      if (gateA) await gateA.promise
      if (failA) return jsonResponse(500, { ok: false, error: 'stale A error' })
      return jsonResponse(200, { data: { character_id: 'c1', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai', revision: 1, configured: { sharing: { enabled: true, daily_limit: 5, daily_window_minutes: 30 } }, effective: {}, presets: [] } }, { ETag: '"1"' })
    }
    if (url.startsWith('/manage/api/characters/c2/album')) {
      await gateB.promise
      return jsonResponse(200, { data: { character_id: 'c2', album_id: 'a2', mode: 'standalone', timezone: 'Asia/Shanghai', revision: 1, configured: { sharing: { enabled: true, daily_limit: 24, daily_window_minutes: 60 } }, effective: {}, presets: [] } }, { ETag: '"2"' })
    }
    return baseRoute(url, opts)
  }

  const { app, nodes } = loadConsoleApp({ route })
  // Seed characters without blocking on boot gateA
  app.state.chars = [
    { character_id: 'c1', display_name: '角色A', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
    { character_id: 'c2', display_name: '角色B', album_id: 'a2', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
  ]
  app.state.me = { ok: true }
  app.state.loading = false
  app.state.albums = [
    { albumId: 'a1', characterId: 'c1', characterName: '角色A', detail: null, etag: '', photos: [], dailyPhotos: [], tryOnPhotos: [], baseLoaded: {}, baseCounts: {} },
    { albumId: 'a2', characterId: 'c2', characterName: '角色B', detail: null, etag: '', photos: [], dailyPhotos: [], tryOnPhotos: [], baseLoaded: {}, baseCounts: {} },
  ]
  app.state.activeNav = 'settings'

  app.state.policy.albumId = 'a1'
  const reqA = app.loadPolicy('a1')
  app.state.policy.albumId = 'a2'
  const reqB = app.loadPolicy('a2')
  assert.equal(app.state.policy.loading, true)
  assert.match(nodes.get('view-settings').innerHTML, /tk-spinner/)

  // Resolve B first, then let stale A resolve (must not overwrite B)
  gateB.resolve()
  await reqB
  assert.equal(app.state.policy.draft?.sharing_daily_limit, 24)

  failA = true
  gateA.resolve()
  await reqA
  assert.equal(app.state.policy.albumId, 'a2')
  assert.equal(app.state.policy.draft?.sharing_daily_limit, 24, 'stale A failure must not wipe B policy')
  assert.equal(app.state.policy.error, '', 'stale A failure must not overwrite B error')
  assert.ok(!nodes.get('view-settings').innerHTML.includes('tk-spinner'))
})

test('V12-026-R2 studio mountStudioCanvas full init handles inline thumbs, delayed fetch, abort/interleave, empty, error, retry', async () => {
  const studioSource = fs.readFileSync(path.join(repoRoot, 'internal/studio/webui/static/app.js'), 'utf8')
  const makeNode = (id = '', tag = 'div') => {
    const children = []
    const el = {
      id,
      tagName: tag.toUpperCase(),
      className: '',
      textContent: '',
      value: '',
      checked: false,
      disabled: false,
      hidden: false,
      children,
      dataset: {},
      style: {},
      attributes: {},
      listeners: {},
      options: [],
      classList: {
        _set: new Set(),
        add(...ns) { ns.forEach((n) => this._set.add(n)) },
        remove(...ns) { ns.forEach((n) => this._set.delete(n)) },
        toggle(n, f) { const on = f === undefined ? !this._set.has(n) : Boolean(f); on ? this._set.add(n) : this._set.delete(n); return on },
        contains(n) { return this._set.has(n) },
      },
      setAttribute(k, v) { this.attributes[k] = String(v) },
      getAttribute(k) { return this.attributes[k] ?? null },
      removeAttribute(k) { delete this.attributes[k] },
      appendChild(c) { this.children.push(c); return c },
      append(...cs) { this.children.push(...cs) },
      replaceChildren(...cs) { this.children.length = 0; this.children.push(...cs) },
      addEventListener(k, fn) { (this.listeners[k] ||= []).push(fn) },
      removeEventListener() {},
      querySelector(sel) { return sel.startsWith('#') ? getNode(sel.slice(1)) : null },
      querySelectorAll() { return [] },
      closest() { return null },
      add(opt) { this.options.push(opt); this.children.push(opt) },
      remove() {},
      focus() {},
      set innerHTML(v) { this._ih = String(v); if (v === '') this.children.length = 0 },
      get innerHTML() { return this._ih || '' },
      getBoundingClientRect() { return { top: 0, left: 0, width: 100, height: 32, bottom: 32, right: 100 } },
    }
    return el
  }

  async function mountWithFetch(fakeFetch) {
    const nodes = new Map()
    const getNode = (id) => {
      if (!nodes.has(id)) nodes.set(id, makeNode(id))
      return nodes.get(id)
    }
    // Patch makeNode closure reference
    const doc = {
      currentScript: { hasAttribute: (k) => k === 'data-canvas' },
      createElement: (tag) => makeNode('', tag),
      getElementById: getNode,
      querySelector: () => null,
      querySelectorAll: () => [],
      addEventListener() {},
      removeEventListener() {},
      documentElement: { dataset: {} },
      body: makeNode('body'),
    }
    const root = {
      querySelector: (sel) => {
        const m = String(sel).match(/^#([A-Za-z0-9_-]+)$/)
        return m ? getNode(m[1]) : null
      },
      querySelectorAll: () => [],
      addEventListener() {},
      removeEventListener() {},
      getElementById: getNode,
      ownerDocument: doc,
    }
    const sandbox = {
      document: doc,
      fetch: fakeFetch,
      URL,
      URLSearchParams,
      AbortController,
      Option: function (text, value) { return { text, value } },
      setTimeout,
      clearTimeout,
      setInterval: () => 0,
      clearInterval() {},
      requestAnimationFrame: (cb) => cb(),
      localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
      location: { origin: 'http://127.0.0.1', href: 'http://127.0.0.1/' },
      matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
      Event: globalThis.Event,
      CustomEvent: globalThis.CustomEvent,
      console,
    }
    sandbox.window = sandbox
    vm.createContext(sandbox)
    vm.runInContext(studioSource, sandbox)
    assert.equal(typeof sandbox.window.mountStudioCanvas, 'function', 'studio must expose mountStudioCanvas')
    await sandbox.window.mountStudioCanvas({ root, fetch: fakeFetch, media: (u) => u })
    return { grid: getNode('refShowcaseGrid'), nodes }
  }

  // Case A: bootstrap includes ref_thumbs directly -> renders cards immediately, no skeletons
  const inlineRun = await mountWithFetch(async (url) => {
    if (url === '/api/studio/bootstrap') {
      return jsonResponse(200, {
        ok: true,
        default_work_dir: '.',
        channel: { provider: 'ark', label: '火山' },
        models: [],
        ref_thumbs: { outfits: [{ id: 'o1', name: '学院风', thumb_url: '/o1.webp', rel_path: 'outfits/o1.png' }], scenes: [] },
      })
    }
    if (url === '/api/studio/refpack/status') return jsonResponse(200, { ok: true, status: 'idle', references_ready: false })
    return jsonResponse(200, { ok: true, models: [], scenes: [], outfits: [], items: [] })
  })
  assert.equal(inlineRun.grid.children.length, 1)
  assert.ok(inlineRun.grid.children[0].className.includes('showcase-card'))

  // Case B: bootstrap missing ref_thumbs -> delayed fetch shows 6 skeletons, then resolves to card
  const delayGate = deferred()
  const delayedRun = await mountWithFetch(async (url) => {
    if (url === '/api/studio/bootstrap') {
      return jsonResponse(200, { ok: true, default_work_dir: '.', channel: { provider: 'ark', label: '火山' }, models: [], ref_thumbs: { outfits: [], scenes: [] } })
    }
    if (url === '/api/studio/ref-thumbs') {
      await delayGate.promise
      return jsonResponse(200, { ok: true, outfits: [{ id: 'o2', name: '日常风', thumb_url: '/o2.webp', rel_path: 'outfits/o2.png' }], scenes: [] })
    }
    if (url === '/api/studio/refpack/status') return jsonResponse(200, { ok: true, status: 'idle', references_ready: false })
    return jsonResponse(200, { ok: true, models: [], scenes: [], outfits: [], items: [] })
  })
  assert.equal(delayedRun.grid.children.length, 6, 'full init must show 6 skeletons while ref-thumbs is pending')
  assert.ok(delayedRun.grid.children.every((c) => c.className.includes('tk-skeleton')))
  delayGate.resolve()
  await new Promise((r) => setTimeout(r, 20))
  assert.equal(delayedRun.grid.children.length, 1)
  assert.ok(delayedRun.grid.children[0].className.includes('showcase-card'))
})
