// Studio-S4 Manage Console tests:
// 1. Target album change bridge calls canvas.setTargetAlbum on #studioAlbumSelect change,
//    submitCreateAlbum, and external album switch followed by switchNav('studio').
// 2. saveStudioOutputToAlbum sends concise Chinese visual_summary (no shot_id / boilerplate)
//    while preserving the 5-field multipart whitelist.
// 3. renderAlbumDetail preserves concise descriptions and strips legacy boilerplate prefixes
//    from historical studio cards without mutating stored data.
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
  if (url === '/manage/api/studio/refpack/status') {
    return jsonResponse(200, { status: 'idle', references_ready: false })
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

test('Studio-S4 P1: Manage notifies canvas.setTargetAlbum on #studioAlbumSelect switch, submitCreateAlbum, and returning to studio after external switch', async () => {
  const chars = [
    { character_id: 'c_a', display_name: '阿渔', album_id: 'alb_a', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
    { character_id: 'c_b', display_name: '小满', album_id: 'alb_b', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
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
  app.state.selectedAlbumId = 'alb_a'

  const targetCalls = []
  app.state.studio.canvas = {
    refreshSettings: async () => {},
    setTargetAlbum: (albumId, label) => { targetCalls.push({ albumId, label }) },
  }
  app.state.studio.boundAlbumId = 'alb_a'
  app.renderStudio()

  // 1. Switch #studioAlbumSelect from alb_a -> alb_b
  const sel = nodes.get('studioAlbumSelect')
  sel.value = 'alb_b'
  sel.onchange({ target: sel })
  assert.deepEqual(targetCalls, [{ albumId: 'alb_b', label: '小满' }])

  // Switching to same album must not re-fire
  sel.value = 'alb_b'
  sel.onchange({ target: sel })
  assert.equal(targetCalls.length, 1)

  // 2. Create a new character from studio -> automatically selects alb_new and notifies canvas
  app.state.create.name = '星澜'
  await app.submitCreateAlbum()
  assert.equal(app.state.selectedAlbumId, 'alb_new')
  assert.deepEqual(targetCalls[1], { albumId: 'alb_new', label: '星澜' })

  // 3. Switch away from studio, change selectedAlbumId externally, then switchNav('studio')
  app.switchNav('albums')
  app.state.selectedAlbumId = 'alb_a'
  assert.equal(targetCalls.length, 2, 'must not notify before returning to studio')

  app.switchNav('studio')
  assert.deepEqual(targetCalls[2], { albumId: 'alb_a', label: '阿渔' })
})

test('Studio-S4 P2: saveStudioOutputToAlbum sends concise Chinese visual_summary and typed Studio references', async () => {
  const chars = [
    { character_id: 'c_a', display_name: '阿渔', album_id: 'alb_a', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
  ]
  const capturedForms = []
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url.includes('/api/studio/file')) {
      return new Response(new Uint8Array([137, 80, 78, 71]), { status: 200, headers: { 'Content-Type': 'image/png' } })
    }
    if (url === '/manage/api/albums/alb_a/photo-versions' && opts.method === 'POST') {
      const entries = {}
      const keys = []
      for (const [k, v] of opts.body.entries()) {
        keys.push(k)
        entries[k] = typeof v === 'string' ? v : `[File:${v.name}]`
      }
      capturedForms.push({ keys: keys.sort(), entries })
      return jsonResponse(201, { data: { version_id: 'v1' } })
    }
    if (url.endsWith('/photos/search')) return jsonResponse(200, { data: { match: 'exact', items: [], visible_count: 0, next_cursor: '' } })
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }

  const { app } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.selectedAlbumId = 'alb_a'

  await app.saveStudioOutputToAlbum({
    shot_id: 'shot_03_20261226',
    preset_id: 'life_photo',
    scene_tag: 'sofa',
    time_slot: 'late_night',
    prompt: '严格保持图1中的角色面部特征。Camera constraint: first-person selfie in sofa.',
    url: '/api/studio/file?p=shot_03.png',
    output_rel_path: 'shot_03.png',
  })

  await app.saveStudioOutputToAlbum({
    shot_id: 'shot_04_pov',
    preset_id: 'life_photo_pro',
    scene_tag: 'desk',
    time_slot: 'evening',
    prompt: '以图1衣袖为参考，严禁出现角色脸部',
    url: '/api/studio/file?p=shot_04.png',
    output_rel_path: 'shot_04.png',
  })

  await app.saveStudioOutputToAlbum({
    shot_id: 'shot_02_body',
    preset_id: 'fullbody_transparent',
    scene_tag: 'fullbody_transparent',
    prompt: '纯透明背景（RGBA），边缘干净无白边',
    url: '/api/studio/file?p=shot_02.png',
    output_rel_path: 'shot_02.png',
  })

  await app.saveStudioOutputToAlbum({
    shot_id: 'shot_99_fallback',
    prompt: 'Camera constraint: long raw prompt',
    url: '/api/studio/file?p=shot_99.png',
    output_rel_path: 'shot_99.png',
  })

  for (const preset_id of ['life_photo', 'life_photo_pro']) {
    await app.saveStudioOutputToAlbum({
      preset_id, shot_mode:'fixed_plate', scene_tag:'sofa', time_slot:'late_night',
      prompt:'第一人称自拍 POV', url:'/api/studio/file?p=fixed.png', output_rel_path:'fixed.png',
    })
  }
  await app.saveStudioOutputToAlbum({
    shot_id: 'shot_01_face', preset_id: 'face_anchor', scene_tag: 'portrait_anchor',
    url: '/api/studio/file?p=shot_01.png', output_rel_path: 'shot_01.png',
  })
  assert.equal(capturedForms.length, 7)
  for (const form of capturedForms.slice(4, 6)) assert.equal(form.entries.visual_summary,'深夜 · 客厅沙发 · 生活照')
  const allowedKeys = new Set(['file', 'purpose', 'reference_kind', 'sha256', 'source_ref', 'tags', 'visual_summary'])
  for (const form of capturedForms) {
    for (const k of form.keys) assert.ok(allowedKeys.has(k), `unexpected multipart key: ${k}`)
    assert.equal(form.entries.visual_summary.includes('生图工坊成片'), false)
    assert.equal(form.entries.visual_summary.includes('shot_'), false)
    assert.equal(form.entries.visual_summary.includes('Camera constraint'), false)
    assert.equal(form.entries.visual_summary.includes('图1'), false)
  }
  assert.deepEqual(capturedForms[0].keys, ['file', 'purpose', 'sha256', 'source_ref', 'tags', 'visual_summary'])
  assert.deepEqual(capturedForms[1].keys, ['file', 'purpose', 'sha256', 'source_ref', 'tags', 'visual_summary'])
  assert.deepEqual(capturedForms[2].keys, ['file', 'purpose', 'reference_kind', 'sha256', 'source_ref', 'visual_summary'])
  assert.deepEqual(capturedForms[6].keys, capturedForms[2].keys)
  assert.equal(capturedForms[6].entries.purpose, 'reference')
  assert.equal(capturedForms[6].entries.visual_summary, '正脸锚图')
  assert.equal(capturedForms[6].entries.reference_kind, 'face')
  assert.equal(capturedForms[2].entries.reference_kind, 'character_art')
  assert.deepEqual(capturedForms[3].keys, ['file', 'purpose', 'sha256', 'source_ref', 'visual_summary'])
  assert.equal(capturedForms[0].entries.visual_summary, '深夜 · 客厅沙发 · 第一人称自拍')
  assert.equal(capturedForms[0].entries.purpose, 'daily')
  assert.equal(capturedForms[1].entries.visual_summary, '傍晚 · 书桌 · 第一人称随手拍')
  assert.equal(capturedForms[1].entries.purpose, 'daily')
  assert.equal(capturedForms[2].entries.visual_summary, '全身透明立绘')
  assert.equal(capturedForms[2].entries.purpose, 'reference')
  assert.equal(capturedForms[3].entries.visual_summary, '工坊日常照片')
  assert.equal(capturedForms[3].entries.purpose, 'daily')
})

test('Studio-S4 summaries preserve user text, handle invalid values and prioritize negative camera clues',()=>{
  const {app:{formatPhotoCardSummary:format}}=loadConsoleApp({route:stubBase})
  for(const value of [null,undefined,' ',0,[],Object.create(null),{toString(){throw Error('unexpected conversion')}}])
    assert.equal(format(value),'（无描述）')
  for(const value of ['窗边的 RGBA 色卡','阳台…','阳台的参考图1','阳台的透明背景，没有白边','第三人称姊妹图，主体看着自拍照片'])
    assert.equal(format(value),value)
  for(const clue of ['第三人称固定机位，不露脸','第三人称姊妹图，主体看着自拍照片','非第一人称自拍','固定机位 POV','不是第一人称，不露脸'])
    assert.equal(format('生图工坊成片 shot_03：深夜阳台，'+clue),'深夜 · 阳台 · 生活照')
  // W3-E: shot_08 fixed_plate / 保持原机位 / 同一机位 with 自然第一人称随手拍 must resolve to 生活照.
  for(const clue of [
    'Camera constraint (fixed_plate)，自然第一人称随手拍',
    '保持原机位，自然第一人称随手拍',
    '同一机位，自然第一人称随手拍',
  ]) {
    assert.equal(format('生图工坊成片 shot_08：深夜客厅沙发，'+clue), '深夜 · 客厅沙发 · 生活照')
  }
})

test('generation test confirms exact changed origin only when reusing a stored key',async()=>{
  const calls=[], prompts=[]
  const {app,window}=loadConsoleApp({route:async(url,opts)=>{
    if(url.endsWith('/generation/test')){
      calls.push(JSON.parse(opts.body))
      return jsonResponse(200,{ok:true})
    }
    return stubBase(url,opts)
  }})
  const st=app.state.settings
  st.data={api_key:{configured:true},generation:{base_url:'https://example.org/saved'}}
  st.genBaseUrlDraft='https://example.net:8443/path'
  window.confirm=msg=>{prompts.push(msg);return false}
  await app.testGenerationInterface()
  assert.match(prompts[0],/https:\/\/example\.net:8443/)
  assert.equal(calls.length,0)
  assert.ok(!st.genTestBusy)
  window.confirm=msg=>{prompts.push(msg);return true}
  st.keyDraft='****1234'
  await app.testGenerationInterface()
  assert.equal(calls[0].confirm_saved_key_origin,'https://example.net:8443')
  st.keyDraft='fresh-input'
  await app.testGenerationInterface()
  assert.equal(calls[1].api_key,'fresh-input')
  st.keyDraft=''
  st.genBaseUrlDraft='https://EXAMPLE.org:443/other'
  await app.testGenerationInterface()
  assert.equal(calls[2].confirm_saved_key_origin,undefined)
  assert.equal(prompts.length,2)
})

test('Studio-S4 P2: renderAlbumDetail displays concise summaries as-is and collapses legacy studio prompt prefixes', async () => {
  const chars = [
    { character_id: 'c_a', display_name: '阿渔', album_id: 'alb_a', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
  ]
  const legacyRaw = '生图工坊成片 shot_01_20261225：严格保持图1中的角色面部特征，深夜柔和暖黄台灯光照，在客厅沙发手持手机自拍，Camera constraint: no watermark'
  const historical = [
    ['深夜第三人称姊妹图，随手拍，露袖口', '深夜 · 生活照'],
    ['傍晚，严格保持图1中的角色全身立绘特征，换一个角度拍摄', '傍晚 · 生活照'],
    ['清晨第一人称', '清晨 · 第一人称随手拍'],
    ['午后 pov', '午后 · 第一人称随手拍'],
    ['白天不露脸', '日间 · 第一人称随手拍'],
  ]
  const legacyNoClue = '生图工坊成片 shot_99：Camera constraint keep identity consistency no watermark'
  const cleanSummary = '傍晚 · 书桌 · 第一人称随手拍'

  const items = [
    { version_id: 'v_new', purpose: 'daily', visual_summary: cleanSummary, photoUrl: '/p/new.png', history: null },
    { version_id: 'v_old', purpose: 'daily', visual_summary: legacyRaw, photoUrl: '/p/old.png', history: null },
    ...historical.map(([prompt], i) => ({
      version_id: 'v_hist_' + i, purpose: 'daily', visual_summary: '生图工坊成片 shot_4_' + i + '：' + prompt,
      photoUrl: '/p/hist' + i + '.png', history: null,
    })),
    { version_id: 'v_raw', purpose: 'daily', visual_summary: legacyNoClue, photoUrl: '/p/raw.png', history: null },
  ]
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url.endsWith('/photos/search')) {
      const parsed = new URL(url, 'http://127.0.0.1')
      const purpose = parsed.searchParams.get('purpose')
      if (purpose === 'try_on') return jsonResponse(200, { data: { match: 'exact', items: [], visible_count: 0, next_cursor: '' } })
      return jsonResponse(200, { data: { match: 'exact', items, visible_count: items.length, next_cursor: '' } })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.activeNav = 'albums'
  app.state.selectedAlbumId = 'alb_a'
  app.state.albumDetailOpen = true

  const album = app.state.albums[0]
  await app.searchAlbumPhotos(album, { keyword: '' })
  app.renderAlbums()
  const html = nodes.get('view-albums').innerHTML

  for (const [, expected] of historical) assert.ok(html.includes(expected), expected)
  assert.ok(!html.includes("深夜 · 第一人称随手拍"))
  assert.ok(html.includes(cleanSummary), 'clean summary must display verbatim')
  assert.ok(html.includes('深夜 · 客厅沙发 · 第一人称自拍'), 'legacy studio boilerplate must collapse into concise Chinese summary')
  assert.ok(html.includes('工坊制作照片'), 'legacy boilerplate without room/stage clues must fall back gracefully')
  assert.equal(html.includes('生图工坊成片 shot_01_20261225'), false, 'card must strip mechanical studio filename prefix')
  assert.equal(html.includes('Camera constraint'), false, 'card must strip raw English prompt instructions')

  // Underlying photo objects must not be mutated
  const storedOld = album.photos.find((p) => p.version_id === 'v_old')
  assert.equal(storedOld.visual_summary, legacyRaw)
})

test('W3-E: access view renders preset-blocked warning + empty-session hint, and album view classifies legacy daily anchors as references', async () => {
  const chars = [
    { character_id: 'c_a', display_name: '白栞', album_id: 'alb_a', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 },
  ]
  const route = async (url, opts = {}) => {
    if (url === '/manage/api/me') return jsonResponse(200, { ok: true, space_id: 'space-a', pending: null, characters: chars })
    if (url.startsWith('/manage/api/sessions')) {
      return jsonResponse(200, {
        ok: true,
        sessions: [],
        bindings: [{
          binding_id: 'b1',
          session_id: 's-chat-1',
          album_id: 'alb_a',
          character_name: '白栞',
          session_title: '纯聊会话',
          revision: 1,
          status: 'tools_blocked_by_preset',
          mount_error: '当前会话处于纯聊天（Chat）预设，工具白名单已拦截相册工具；请切换到标准（Standard）模式会话，或在预设中放行相册工具。',
        }],
        total: 0,
        has_more: false,
      })
    }
    if (url.endsWith('/photos/search')) {
      const body = opts.body ? JSON.parse(opts.body) : {}
      if (body.projection === 'album_references') {
        return jsonResponse(200, {
          data: {
            projection: 'album_references',
            items: [
              { version_id: 'v_legacy_face', purpose: 'daily', visual_summary: '正脸锚图', history: 'unshared' },
              { version_id: 'v_legacy_body', purpose: 'daily', visual_summary: '全身透明立绘', history: 'unshared' },
            ],
            next_cursor: '',
          },
        })
      }
      if (body.purpose === 'daily') {
        return jsonResponse(200, {
          data: {
            match: 'exact',
            items: [
              { version_id: 'v_daily_ok', purpose: 'daily', visual_summary: '午后 · 书桌 · 第一人称自拍', history: 'unshared' },
              // Defense-in-depth: even if a legacy anchor appeared in daily payload, frontend filters it out.
              { version_id: 'v_legacy_face', purpose: 'daily', visual_summary: '正脸锚图', history: 'unshared' },
            ],
            visible_count: 1,
            next_cursor: '',
          },
        })
      }
      return jsonResponse(200, { data: { match: 'exact', items: [], visible_count: 0, next_cursor: '' } })
    }
    const stub = stubBase(url, opts)
    if (stub) return stub
    throw new Error('Unexpected route: ' + url)
  }

  const { app, nodes } = loadConsoleApp({ route })
  await app.bootConsole()
  app.state.selectedAlbumId = 'alb_a'

  // 1. Access view shows preset-blocked badge + Chinese notice + empty-session hint.
  app.switchNav('access')
  for (let i = 0; i < 20 && (!app.state.sessions.data || app.state.sessions.loading); i++) {
    await new Promise((r) => setTimeout(r, 10))
  }
  const accessHtml = nodes.get('view-access').innerHTML
  assert.ok(accessHtml.includes('预设已拦截工具'), 'must render preset-blocked badge label')
  assert.ok(accessHtml.includes('纯聊天（Chat）预设'), 'must render preset-blocked Chinese guidance')
  assert.ok(accessHtml.includes('空白新会话需先发送一条消息，才会出现在可绑定列表中'), 'must render empty-session hint')
  assert.equal(accessHtml.includes('badge warn'), false, 'must not regress to badge warn')

  // 2. Album view isolates legacy daily anchors into reference tab with 角色参考图 badges.
  app.state.activeNav = 'albums'
  app.state.albumDetailOpen = true
  const album = app.state.albums[0]
  await app.searchAlbumPhotos(album, { keyword: '' })
  assert.equal(album.dailyPhotos.length, 1)
  assert.equal(album.dailyPhotos[0].version_id, 'v_daily_ok')
  assert.equal(album.referencePhotos.length, 2)
  album.activePurpose = 'reference'
  app.renderAlbums()
  const albumsHtml = nodes.get('view-albums').innerHTML
  assert.ok(albumsHtml.includes('角色参考图 · 正脸'), 'legacy face anchor must show 角色参考图 · 正脸 badge')
  assert.ok(albumsHtml.includes('角色参考图 · 立绘'), 'legacy fullbody anchor must show 角色参考图 · 立绘 badge')
})
