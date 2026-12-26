// V1.2 slice 5 acceptance: real DSH adapter code (mountFeiyuPlugin) driven
// against a real Core binary in isolated temp dirs. Covers the five host /
// release counterexample groups for session binding and delivery. All
// evidence here is "DSH 实际适配器 + 真实 Core" (Node host fixture), not a
// real DSH desktop runtime; the handoff report records that limitation.

import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'

import { sessionRefFor } from '../src/album-share.js'
import {
  MockShareSession,
  albumUpload,
  callModelTool,
  fireTurnStopping,
  makePNG,
  mountSharePlugin,
  runPreStep,
  sha256,
  startCoreProcess,
  startFakeImageProvider,
  waitFor,
} from './slice5-helpers.js'

const repoRoot = path.resolve(import.meta.dirname, '../../..')

function tmpRootFor(name) {
  const tmpRoot = path.join(repoRoot, 'tmp')
  fs.mkdirSync(tmpRoot, { recursive: true })
  const root = fs.mkdtempSync(path.join(tmpRoot, `${name}-`))
  fs.mkdirSync(path.join(root, 'assets'), { recursive: true })
  return root
}

function baseConfig({ envNames, providerUrl }) {
  const cfg = {
    data_dir: './data',
    media_signing_key_env: envNames.sign,
    characters: {
      dafeyu: { assets_dir: './assets', timezone: 'Asia/Shanghai', cooldown_minutes: 0, photo_limit: 3 },
    },
    owners: {
      'owner-a': { token_env: envNames.owner, character_ids: ['dafeyu'] },
    },
    v2_managers: {
      'mgr-a': { token_env: envNames.mgr, space_id: 'space-a' },
    },
    v2_hosts: {
      'host-a': { token_env: envNames.host, subject_env: envNames.subj },
      'host-b': { token_env: envNames.hostB, subject_env: envNames.subjB },
    },
  }
  if (providerUrl) {
    cfg.v2_generation = {
      stubgen: {
        base_url: providerUrl,
        model: 'stub-image-v1',
        api_key_env: envNames.genKey,
        unit_price_units: 7,
        timeout_seconds: 5,
      },
    }
  }
  return cfg
}

function todayDay() {
  return new Date().toISOString().slice(0, 10)
}

async function createCharacterAlbum(mgrJson, { name, charKey, albumKey, sharing, generation }) {
  const c = await mgrJson('POST', '/v2/characters', charKey, { display_name: name })
  assert.equal(c.status, 201, JSON.stringify(c.json))
  const cid = c.json.data.character_id
  const body = {
    mode: 'standalone',
    timezone: 'Asia/Shanghai',
    sharing,
    generation,
  }
  const a = await mgrJson('PUT', `/v2/characters/${cid}/album`, albumKey, body, { 'If-None-Match': '*' })
  assert.equal(a.status, 201, JSON.stringify(a.json))
  return { cid, albumId: a.json.data.album_id, albumBody: body }
}

async function uploadDaily(baseUrl, token, key, albumId, source, summary, sceneTag, rgb) {
  const bytes = makePNG(rgb[0], rgb[1], rgb[2])
  const res = await albumUpload(baseUrl, token, key, albumId, {
    source_ref: source,
    purpose: 'daily',
    sha256: sha256(bytes),
    visual_summary: summary,
    scene_tag: sceneTag,
  }, bytes, `${source.replace(/[^a-z0-9_-]/giu, '_')}.png`)
  assert.equal(res.status, 201, `upload ${source}: ${res.status} ${res.text}`)
  return { ...res.json.data, sha256: sha256(bytes), bytes }
}

async function uploadReference(baseUrl, token, key, albumId, fields, rgb) {
  const bytes = makePNG(rgb[0], rgb[1], rgb[2])
  const res = await albumUpload(baseUrl, token, key, albumId, {
    ...fields,
    purpose: 'reference',
    sha256: sha256(bytes),
  }, bytes, `${key}.png`)
  assert.equal(res.status, 201, `upload ref ${key}: ${res.status} ${res.text}`)
  return res.json.data
}

test('slice 5 host acceptance: topic change archives only; explicit share re-queries and delivers; closed/revoked/missing/limit paths emit nothing', {
  skip: !process.env.TOKILIFE_TEST_EXE,
  timeout: 180000,
}, async (t) => {
  const exe = process.env.TOKILIFE_TEST_EXE
  const root = tmpRootFor('slice5-topic')
  const envNames = {
    sign: 'SLICE5_TOPIC_SIGN',
    owner: 'SLICE5_TOPIC_OWNER',
    mgr: 'SLICE5_TOPIC_MGR',
    host: 'SLICE5_TOPIC_HOST',
    subj: 'SLICE5_TOPIC_SUBJ',
    hostB: 'SLICE5_TOPIC_HOST_B',
    subjB: 'SLICE5_TOPIC_SUBJ_B',
    genKey: 'SLICE5_TOPIC_GEN_KEY',
  }
  const tokens = { owner: 'tok-s5-owner', mgr: 'tok-s5-mgr', host: 'tok-s5-host', hostB: 'tok-s5-host-b' }
  const provider = await startFakeImageProvider({ rgb: [77, 140, 200] })
  t.after(() => provider.close())
  const env = {
    ...process.env,
    ARK_API_KEY: '',
    [envNames.sign]: '2b'.repeat(32),
    [envNames.owner]: tokens.owner,
    [envNames.mgr]: tokens.mgr,
    [envNames.host]: tokens.host,
    [envNames.subj]: 's5-topic-account-a',
    [envNames.hostB]: tokens.hostB,
    [envNames.subjB]: 's5-topic-account-b',
    [envNames.genKey]: 's5-test-gen-key',
  }
  const core = await startCoreProcess({
    exe, t, name: 'topic', root,
    config: baseConfig({ envNames, providerUrl: provider.url }),
    env,
    readyToken: tokens.mgr,
  })
  const { baseUrl, mgrJson } = core

  const { cid, albumId, albumBody } = await createCharacterAlbum(mgrJson, {
    name: '小蓝',
    charKey: 's5-char-topic',
    albumKey: 's5-album-topic',
    sharing: { enabled: true, daily_limit: 3, daily_window_minutes: 60, try_on_limit: 2, try_on_window_minutes: 120 },
    generation: {
      agent_enabled: true, preset: 'custom',
      max_daily_count: 5, min_interval_minutes: 5, max_daily_units: 100000,
      provider_profile_id: 'stubgen',
      consent: {
        accepted: true, notice_version: 'notice-v1',
        reference_scope: 'character,outfit,scene_camera,style_anchor',
      },
    },
  })
  let albumRev = 1
  const updateAlbum = async (key, mutate) => {
    const next = structuredClone(albumBody)
    mutate(next)
    const res = await mgrJson('PUT', `/v2/characters/${cid}/album`, key, next, {
      'If-Match': `"${albumRev}"`,
    })
    assert.equal(res.status, 200, `update album ${key}: ${res.status} ${JSON.stringify(res.json)}`)
    albumRev += 1
  }

  // Approved references for the kitchen generation gap plus daily seed photos.
  await uploadReference(baseUrl, tokens.mgr, 's5-ref-face', albumId, {
    source_ref: 'ref:face-1', reference_kind: 'face', visual_summary: '角色面部参考',
  }, [30, 60, 90])
  await uploadReference(baseUrl, tokens.mgr, 's5-ref-kitchen', albumId, {
    source_ref: 'ref:kitchen-cam01', reference_kind: 'scene_camera',
    scene_id: 'kitchen', camera_id: 'cam01', visual_summary: '厨房机位参考',
  }, [90, 60, 30])
  const pBed = await uploadDaily(baseUrl, tokens.mgr, 's5-day-bed', albumId, 'src:bed1', '卧室晨光窗边', 'bed', [201, 10, 10])
  const pSofa = await uploadDaily(baseUrl, tokens.mgr, 's5-day-sofa', albumId, 'src:sofa1', '客厅沙发晚风', 'sofa', [10, 10, 201])

  // Bind host-a with read + deliver + request_image and mount the real plugin.
  const proofRes = await fetch(`${baseUrl}/v2/me/binding-proofs`, {
    method: 'POST',
    headers: {
      Authorization: `Bearer ${tokens.host}`, 'Content-Type': 'application/json',
      'Idempotency-Key': 's5-topic-proof',
    },
    body: JSON.stringify({ intent: 'link', target_space_id: 'space-a' }),
  })
  const proofText = await proofRes.text()
  assert.equal(proofRes.status, 201, proofText)
  const proofData = JSON.parse(proofText).data
  const bindRes = await fetch(`${baseUrl}/v2/me/bindings/${proofData.binding_id}`, {
    method: 'PUT',
    headers: {
      Authorization: `Bearer ${tokens.mgr}`, 'Content-Type': 'application/json',
      'Idempotency-Key': 's5-topic-bind', 'If-None-Match': '*',
    },
    body: JSON.stringify({
      proof: proofData.proof, mode: 'link',
      grants: [{ album_id: albumId, scopes: '["read","deliver","request_image"]', is_default: true }],
    }),
  })
  const bindText = await bindRes.text()
  assert.equal(bindRes.status, 201, bindText)

  const ledgerPath = path.join(root, 'host-state', 'share-ledger.json')
  const fetchLog = []
  const fetchWrapped = async (url, options = {}) => {
    const u = new URL(String(url))
    fetchLog.push({ method: options.method || 'GET', path: u.pathname, search: u.search })
    return fetch(url, options)
  }
  const plugin = mountSharePlugin({
    baseUrl, hostToken: tokens.host, shareStatePath: ledgerPath,
    baseDeps: { fetchImpl: fetchWrapped, shareHooks: {} },
  })
  await plugin.mounted.shareRecovery

  // FIX-01A: tools mount only inside a bound Agent context. Bind a probe
  // session to inspect the frozen schemas from the real plugin registration.
  const probeAgent = { id: 's5-probe-agent', session: new MockShareSession('s5-probe-session') }
  await plugin.harness.bindAgent(probeAgent, albumId, cid)
  // Three model tools with frozen flat-parameter whitelists.
  for (const toolName of ['album_search', 'album_share', 'album_request_image']) {
    assert.ok(plugin.specs.get(toolName), `${toolName} must be registered`)
  }
  assert.deepEqual(Object.keys(plugin.specs.get('album_search').parameters).sort(),
    ['character_id', 'keywords', 'limit', 'mode', 'outfit', 'scene', 'time_slot'])
  assert.deepEqual(Object.keys(plugin.specs.get('album_share').parameters).sort(),
    ['candidate_ref', 'resend_of'])
  assert.deepEqual(Object.keys(plugin.specs.get('album_request_image').parameters).sort(),
    ['character_id', 'outfit', 'purpose', 'scene', 'visual_intent'])
  // Only the three V1.2 model tools may be registered; retired tools and
  // studio/worker HTTP tools do not exist in host scope.
  const registeredToolNames = [...plugin.specs.keys()].sort()
  assert.deepEqual(registeredToolNames, ['album_request_image', 'album_search', 'album_share'])

  const listDeliveries = async () => {
    const r = await mgrJson('GET', `/v2/albums/${albumId}/deliveries?state=all&limit=100`)
    assert.equal(r.status, 200, JSON.stringify(r.json))
    return r.json.data.items
  }
  const getUsage = async () => {
    const r = await mgrJson('GET', `/v2/characters/${cid}/album?day=${todayDay()}`)
    assert.equal(r.status, 200, JSON.stringify(r.json))
    return r.json.data.usage
  }
  const genList = async () => {
    const r = await mgrJson('GET', `/v2/albums/${albumId}/generations?limit=20`)
    assert.equal(r.status, 200, JSON.stringify(r.json))
    return r.json.data.items
  }

  // --- Turn 1: unhappy work topic; explicit model request creates a paid task.
  // The fake provider is held in flight so the turn ends before the task finishes.
  provider.state.hold = true
  provider.state.complete = false
  const session = new MockShareSession('s5-topic-session')
  const agent = { id: 's5-topic-agent', session }
  await runPreStep(plugin, agent, 1, '今天工作不开心，陪我聊聊天')
  const req1 = await callModelTool(plugin.specs, 'album_request_image', {
    character_id: cid, scene: '厨房', visual_intent: '在厨房煮一杯咖啡，暖色灯光',
  }, agent, 1)
  assert.equal(req1.ok, true, JSON.stringify(req1))
  assert.equal(req1.data.decision, 'accepted')
  assert.ok(['queued', 'dispatched', 'remote_running', 'downloaded'].includes(req1.data.state),
    `held provider must leave the task unfinished, got ${req1.data.state}`)
  assert.ok(req1.data.task_ref)
  const req1Text = JSON.stringify(req1)
  for (const forbidden of [albumId, cid, 'task_id', 'provider', 'stubgen', 'disp_']) {
    assert.equal(req1Text.includes(forbidden), false, `tool result leaked ${forbidden}`)
  }
  await waitFor(async () => {
    const items = await genList()
    return items.length === 1 && ['dispatched', 'remote_running', 'downloaded'].includes(items[0].state)
  }, { label: 'generation task in flight' })
  assert.equal(provider.state.submits, 1)
  assert.equal(provider.state.submitKeys.length, 1)
  const usageTurn1 = await getUsage()
  assert.equal(usageTurn1.share_windows.daily.used, 0)
  assert.equal((await listDeliveries()).length, 0)

  // End turn 1 while the task is still unfinished: nothing is appended to chat.
  session.seedAssistant(1, '嗯，先不聊工作，我陪你待一会儿。')
  await fireTurnStopping(plugin, agent, 1)
  assert.equal(session.photoSteps(1).length, 0)
  assert.equal(session.balanced(), true)
  assert.equal((await listDeliveries()).length, 0)
  assert.notEqual((await genList())[0].state, 'completed', 'turn 1 must end before the task completes')
  assert.equal(fetchLog.some(e => e.method === 'GET' && /\/deliveries\/[^/]+\/media$/u.test(e.path)), false)

  // --- Turn 2: the topic switches completely to dinner while the task is still
  // unfinished. Only then is the provider released. Completion only archives
  // the photo into the album: zero append, zero delivery, zero share usage.
  await runPreStep(plugin, agent, 2, '算了，不说工作了，我们聊聊晚饭吃什么')
  const inFlightAtSwitch = await genList()
  assert.equal(inFlightAtSwitch.length, 1)
  assert.notEqual(inFlightAtSwitch[0].state, 'completed', 'task must still be unfinished when the topic switches')
  provider.state.complete = true
  const completed = await waitFor(async () => {
    const items = await genList()
    return items.length === 1 && items[0].state === 'completed' ? items[0] : null
  }, { label: 'generation task completed', timeoutMs: 15000 })
  assert.ok(completed.version_id)
  assert.equal(provider.state.submits, 1)
  assert.equal(provider.state.submitKeys.length, 1)
  const archived = await callModelTool(plugin.specs, 'album_search', {
    character_id: cid, scene: '厨房', limit: 3,
  }, agent, 2)
  assert.equal(archived.ok, true, JSON.stringify(archived))
  assert.equal(archived.data.items.length, 1)
  assert.ok(archived.data.items[0].visual_summary.includes('咖啡'))
  assert.equal(archived.data.items[0].history, 'unshared')
  session.seedAssistant(2, '好呀，晚上想吃点清淡的。')
  await fireTurnStopping(plugin, agent, 2)
  assert.equal(session.photoSteps(2).length, 0)
  assert.equal((await listDeliveries()).length, 0)
  assert.equal((await getUsage()).share_windows.daily.used, 0)
  assert.equal((await getUsage()).share_windows.daily.effective_deliveries, 0)
  assert.equal(provider.state.submits, 1)
  assert.equal(fetchLog.some(e => e.method === 'GET' && /\/deliveries\/[^/]+\/media$/u.test(e.path)), false)

  // --- Turn 3: follow-up question reaches R15 only; no new order, no delivery.
  await runPreStep(plugin, agent, 3, '刚才让你拍的那张咖啡照片好了吗？')
  const followup = await callModelTool(plugin.specs, 'album_request_image', {
    character_id: cid, scene: '厨房', visual_intent: '在厨房煮一杯咖啡，暖色灯光',
  }, agent, 3)
  assert.equal(followup.ok, true, JSON.stringify(followup))
  assert.equal(followup.data.decision, 'accepted')
  assert.equal(followup.data.state, 'completed')
  assert.equal(followup.data.next_action, 'search_again')
  assert.equal(provider.state.submits, 1)
  assert.equal((await genList()).length, 1)
  session.seedAssistant(3, '拍好了，在厨房呢。')
  await fireTurnStopping(plugin, agent, 3)
  assert.equal(session.photoSteps(3).length, 0)
  assert.equal((await listDeliveries()).length, 0)
  assert.equal((await getUsage()).share_windows.daily.used, 0)

  // --- Turn 4: the next explicit share re-queries, reserves, fetches and appends
  // once; the wrong-image read-back counterexample keeps R11 at unknown.
  await runPreStep(plugin, agent, 4, '发我看看刚才那张咖啡照片吧')
  const searchShare = await callModelTool(plugin.specs, 'album_search', {
    character_id: cid, scene: '厨房', keywords: ['咖啡'], limit: 3,
  }, agent, 4)
  assert.equal(searchShare.ok, true, JSON.stringify(searchShare))
  assert.equal(searchShare.data.items.length, 1)
  const candCoffee = searchShare.data.items[0].candidate_ref
  assert.ok(candCoffee)
  const share1 = await callModelTool(plugin.specs, 'album_share', { candidate_ref: candCoffee }, agent, 4)
  assert.equal(share1.ok, true, JSON.stringify(share1))
  assert.equal(share1.data.status, 'reserved')
  assert.equal(JSON.stringify(share1).includes(albumId), false)
  const afterShareDeliveries = await listDeliveries()
  assert.equal(afterShareDeliveries.length, 1)
  const d1 = afterShareDeliveries[0]
  assert.equal(d1.status, 'reserved')
  assert.equal(fetchLog.some(e => e.method === 'GET' &&
    e.path === `/v2/albums/${albumId}/deliveries/${d1.delivery_id}/media`), true)
  assert.equal(fetchLog.some(e => /\/photos\/[^/]+\/media$/u.test(e.path)), false)
  // Rework 1 counterexample: the host read-back for our appended step returns a
  // new object that keeps the same message id but replaces the content with an
  // unrelated image block. It proves neither hand-off nor channel receipt.
  const ledgerTurn4 = plugin.mounted.shareLedger.findByDeliveryId(d1.delivery_id)
  assert.ok(ledgerTurn4?.mediaPath, 'ledger must record the saved attachment path')
  const originalAttachmentSha = sha256(fs.readFileSync(ledgerTurn4.mediaPath))
  assert.equal(originalAttachmentSha, ledgerTurn4.mediaSha256)
  let wrongImageReadbacks = 0
  const originalEventAt = session.eventAt.bind(session)
  session.eventAt = (seq) => {
    const ev = originalEventAt(seq)
    if (!ev || ev.type !== 'assistant/message' || !(ev.data?.step > 1)) return ev
    wrongImageReadbacks += 1
    return {
      ...ev,
      data: {
        ...ev.data,
        message: {
          ...ev.data.message,
          content: [{ type: 'image_ref', image_ref: 'unrelated.png' }],
        },
      },
    }
  }
  session.seedAssistant(4, '好，给你看这张。')
  await fireTurnStopping(plugin, agent, 4)
  session.eventAt = originalEventAt
  assert.ok(wrongImageReadbacks > 0, 'wrong-image read-back replacement must actually happen')
  assert.equal(sha256(fs.readFileSync(ledgerTurn4.mediaPath)), ledgerTurn4.mediaSha256,
    'original attachment bytes on this machine must stay intact after the wrong-image read-back')
  assert.equal(session.photoSteps(4).length, 1)
  assert.equal(session.balanced(), true)
  const deliveriesAfter1 = await listDeliveries()
  assert.equal(deliveriesAfter1.length, 1)
  assert.equal(deliveriesAfter1[0].status, 'unknown')
  assert.notEqual(deliveriesAfter1[0].status, 'confirmed',
    'wrong-image read-back must never confirm the original attachment')
  assert.notEqual(deliveriesAfter1[0].status, 'handed_off',
    'wrong-image read-back must never prove session hand-off of the original attachment')
  assert.equal(deliveriesAfter1[0].evidence_level, undefined)
  assert.equal(deliveriesAfter1[0].confirmed_at, undefined)
  assert.equal(deliveriesAfter1[0].handed_off_at, undefined)
  assert.equal(deliveriesAfter1[0].reason, 'handoff_unverified')
  assert.equal(deliveriesAfter1[0].version_id, completed.version_id)
  const ledgerAfter1 = plugin.mounted.shareLedger.findByDeliveryId(d1.delivery_id)
  assert.equal(ledgerAfter1.stage, 'handoff_unknown')
  assert.equal(ledgerAfter1.outcomeStatus, 'unknown')
  assert.equal(ledgerAfter1.outcomeReported, true)
  assert.equal(ledgerAfter1.outcomeEvidence.reason, 'handoff_unverified')
  assert.equal(JSON.stringify(ledgerAfter1.outcomeEvidence).includes('channel'), false)
  // The reservation keeps its original lease and no automatic resend happens.
  const usageAfter1 = await getUsage()
  assert.equal(usageAfter1.share_windows.daily.used, 1)
  assert.equal(usageAfter1.share_windows.daily.effective_deliveries, 0)
  assert.equal(usageAfter1.share_windows.daily.active_reservations, 1)
  assert.equal(provider.state.submits, 1)

  // --- Missing original: R12 fails closed (410), delivery released, no append.
  await runPreStep(plugin, agent, 5, '发我看看卧室晨光那张')
  const searchBed = await callModelTool(plugin.specs, 'album_search', {
    character_id: cid, scene: '卧室', keywords: ['晨光'], limit: 1,
  }, agent, 5)
  assert.equal(searchBed.ok, true, JSON.stringify(searchBed))
  assert.equal(searchBed.data.items.length, 1)
  const candBed = searchBed.data.items[0].candidate_ref
  const bedPath = path.join(root, 'data', 'storage', 'space-a', cid, 'assets', 'daily', `${pBed.sha256}.png`)
  assert.ok(fs.existsSync(bedPath), `stored daily file missing at ${bedPath}`)
  fs.rmSync(bedPath)
  const deliveriesBeforeMissing = await listDeliveries()
  const missingShare = await callModelTool(plugin.specs, 'album_share', { candidate_ref: candBed }, agent, 5)
  assert.equal(missingShare.ok, false, JSON.stringify(missingShare))
  assert.equal(missingShare.error.code, 'media_missing', JSON.stringify(missingShare))
  assert.equal(missingShare.error.next_action, 'search_again')
  session.seedAssistant(5, '这张暂时发不出来。')
  await fireTurnStopping(plugin, agent, 5)
  assert.equal(session.photoSteps(5).length, 0)
  // R10 rejects the missing original before reserving: no new delivery row,
  // no media fetch, no append and no quota consumption.
  const deliveriesAfterMissing = await listDeliveries()
  assert.equal(deliveriesAfterMissing.length, deliveriesBeforeMissing.length)
  assert.equal((await getUsage()).share_windows.daily.used, 1)

  // --- Closed sharing: search stays read-only; share returns sharing_paused,
  // never creates a delivery or fetches media.
  await updateAlbum('s5-close-sharing', (body) => { body.sharing.enabled = false })
  await runPreStep(plugin, agent, 6, '发我一张客厅沙发那张吧')
  const searchSofa6 = await callModelTool(plugin.specs, 'album_search', {
    character_id: cid, scene: '客厅', keywords: ['沙发'], limit: 1,
  }, agent, 6)
  assert.equal(searchSofa6.ok, true, JSON.stringify(searchSofa6))
  const candSofa6 = searchSofa6.data.items[0].candidate_ref
  const logBeforePaused = fetchLog.length
  const deliveriesBeforePaused = await listDeliveries()
  const pausedShare = await callModelTool(plugin.specs, 'album_share', { candidate_ref: candSofa6 }, agent, 6)
  assert.equal(pausedShare.ok, false, JSON.stringify(pausedShare))
  assert.equal(pausedShare.error.code, 'sharing_paused', JSON.stringify(pausedShare))
  const pausedFetch = fetchLog.slice(logBeforePaused)
  assert.equal(pausedFetch.some(e => e.path.endsWith('/deliveries') || e.path.includes('/deliveries/')), false)
  session.seedAssistant(6, '分享暂时关着呢。')
  await fireTurnStopping(plugin, agent, 6)
  assert.equal(session.photoSteps(6).length, 0)
  assert.equal((await listDeliveries()).length, deliveriesBeforePaused.length)
  assert.equal((await getUsage()).share_windows.daily.used, 1)

  // --- Over limit: reopen with daily_limit=1 while used=1 → share_limit, no append.
  await updateAlbum('s5-reopen-limit1', (body) => {
    body.sharing.enabled = true
    body.sharing.daily_limit = 1
  })
  await runPreStep(plugin, agent, 7, '那发一张客厅沙发吧')
  const searchSofa7 = await callModelTool(plugin.specs, 'album_search', {
    character_id: cid, scene: '客厅', keywords: ['沙发'], limit: 1,
  }, agent, 7)
  assert.equal(searchSofa7.ok, true, JSON.stringify(searchSofa7))
  const candSofa7 = searchSofa7.data.items[0].candidate_ref
  const deliveriesBeforeLimit = await listDeliveries()
  const logBeforeLimit = fetchLog.length
  const limitShare = await callModelTool(plugin.specs, 'album_share', { candidate_ref: candSofa7 }, agent, 7)
  assert.equal(limitShare.ok, false, JSON.stringify(limitShare))
  assert.equal(limitShare.error.code, 'share_limit', JSON.stringify(limitShare))
  const limitFetch = fetchLog.slice(logBeforeLimit)
  assert.equal(limitFetch.some(e => e.method === 'GET' && /\/media$/u.test(e.path)), false)
  session.seedAssistant(7, '今天这张先不发了。')
  await fireTurnStopping(plugin, agent, 7)
  assert.equal(session.photoSteps(7).length, 0)
  assert.equal((await listDeliveries()).length, deliveriesBeforeLimit.length)
  assert.equal((await getUsage()).share_windows.daily.used, 1)

  // --- Revoke binding: old candidate_ref and new searches fail closed; old
  // photo and its receipts remain intact for the manager only.
  await runPreStep(plugin, agent, 8, '再发一张客厅沙发吧')
  const searchSofa8 = await callModelTool(plugin.specs, 'album_search', {
    character_id: cid, scene: '客厅', keywords: ['沙发'], limit: 1,
  }, agent, 8)
  assert.equal(searchSofa8.ok, true, JSON.stringify(searchSofa8))
  const candSofa8 = searchSofa8.data.items[0].candidate_ref
  const revokeRes = await mgrJson('PUT', `/v2/me/bindings/${proofData.binding_id}`, 's5-revoke-binding', {
    status: 'revoked',
  }, { 'If-Match': '"1"' })
  assert.equal(revokeRes.status, 200, JSON.stringify(revokeRes.json))
  const logBeforeRevoked = fetchLog.length
  const deliveriesBeforeRevoked = await listDeliveries()
  const revokedSearch = await callModelTool(plugin.specs, 'album_search', {
    character_id: cid, scene: '客厅', limit: 1,
  }, agent, 8)
  assert.equal(revokedSearch.ok, false, JSON.stringify(revokedSearch))
  assert.equal(revokedSearch.error.code, 'forbidden', JSON.stringify(revokedSearch))
  const revokedShare = await callModelTool(plugin.specs, 'album_share', { candidate_ref: candSofa8 }, agent, 8)
  assert.equal(revokedShare.ok, false, JSON.stringify(revokedShare))
  assert.equal(revokedShare.error.code, 'forbidden', JSON.stringify(revokedShare))
  const revokedFetch = fetchLog.slice(logBeforeRevoked)
  assert.equal(revokedFetch.some(e => e.path.includes('/deliveries') || /\/media$/u.test(e.path)), false)
  session.seedAssistant(8, '现在看不到那张照片了。')
  await fireTurnStopping(plugin, agent, 8)
  assert.equal(session.photoSteps(8).length, 0)
  const deliveriesAfterRevoke = await listDeliveries()
  assert.equal(deliveriesAfterRevoke.length, deliveriesBeforeRevoked.length)
  assert.equal((await getUsage()).share_windows.daily.used, 1)
  assert.equal(deliveriesAfterRevoke.find(d => d.delivery_id === d1.delivery_id).status, 'unknown')
  assert.equal(session.balanced(), true)
})
test('slice 5 channel evidence and failures: handoff-only, attachment rejected, network down, lost receipt, restart, old-key replay', {
  skip: !process.env.TOKILIFE_TEST_EXE,
  timeout: 180000,
}, async (t) => {
  const exe = process.env.TOKILIFE_TEST_EXE
  const root = tmpRootFor('slice5-channel')
  const envNames = {
    sign: 'SLICE5_CH_SIGN', owner: 'SLICE5_CH_OWNER', mgr: 'SLICE5_CH_MGR',
    host: 'SLICE5_CH_HOST', subj: 'SLICE5_CH_SUBJ',
    hostB: 'SLICE5_CH_HOST_B', subjB: 'SLICE5_CH_SUBJ_B',
    genKey: 'SLICE5_CH_GEN_KEY',
  }
  const tokens = { owner: 'tok-s5-ch-owner', mgr: 'tok-s5-ch-mgr', host: 'tok-s5-ch-host', hostB: 'tok-s5-ch-host-b' }
  const provider = await startFakeImageProvider({ rgb: [180, 90, 40] })
  t.after(() => provider.close())
  const env = {
    ...process.env,
    ARK_API_KEY: '',
    [envNames.sign]: '2b'.repeat(32),
    [envNames.owner]: tokens.owner,
    [envNames.mgr]: tokens.mgr,
    [envNames.host]: tokens.host,
    [envNames.subj]: 's5-channel-account-a',
    [envNames.hostB]: tokens.hostB,
    [envNames.subjB]: 's5-channel-account-b',
    [envNames.genKey]: 's5-test-gen-key',
  }
  const core = await startCoreProcess({
    exe, t, name: 'channel', root,
    config: baseConfig({ envNames, providerUrl: provider.url }),
    env,
    readyToken: tokens.mgr,
  })
  const { baseUrl, mgrJson } = core

  const { cid, albumId, albumBody } = await createCharacterAlbum(mgrJson, {
    name: '小橙',
    charKey: 's5-char-channel',
    albumKey: 's5-album-channel',
    sharing: { enabled: true, daily_limit: 6, daily_window_minutes: 60, try_on_limit: 2, try_on_window_minutes: 120 },
    generation: {
      agent_enabled: true, preset: 'custom',
      max_daily_count: 5, min_interval_minutes: 5, max_daily_units: 100000,
      provider_profile_id: 'stubgen',
      consent: {
        accepted: true, notice_version: 'notice-v1',
        reference_scope: 'character,outfit,scene_camera,style_anchor',
      },
    },
  })
  let albumRev = 1
  await uploadReference(baseUrl, tokens.mgr, 's5-ch-ref-face', albumId, {
    source_ref: 'ref:face-ch', reference_kind: 'face', visual_summary: '角色面部参考',
  }, [40, 80, 120])
  const dailySpecs = [
    ['bed', '卧室晨光一号', '晨光', [201, 10, 10]],
    ['kitchen', '厨房烘焙一号', '烘焙', [10, 201, 10]],
    ['sofa', '客厅晚风一号', '晚风', [10, 10, 201]],
    ['balcony', '阳台绿植一号', '绿植', [120, 200, 30]],
    ['desk', '书桌阅读一号', '阅读', [200, 120, 30]],
    ['bed', '卧室夜灯一号', '夜灯', [60, 20, 140]],
  ]
  const photos = {}
  for (let i = 0; i < dailySpecs.length; i++) {
    const [sceneTag, summary, keyword, rgb] = dailySpecs[i]
    const p = await uploadDaily(baseUrl, tokens.mgr, `s5-ch-day-${i}`, albumId,
      `src:ch-${i}`, summary, sceneTag, rgb)
    photos[keyword] = p
  }

  const proofRes = await fetch(`${baseUrl}/v2/me/binding-proofs`, {
    method: 'POST',
    headers: {
      Authorization: `Bearer ${tokens.host}`, 'Content-Type': 'application/json',
      'Idempotency-Key': 's5-ch-proof',
    },
    body: JSON.stringify({ intent: 'link', target_space_id: 'space-a' }),
  })
  const proofText = await proofRes.text()
  assert.equal(proofRes.status, 201, proofText)
  const proofData = JSON.parse(proofText).data
  const bindRes = await fetch(`${baseUrl}/v2/me/bindings/${proofData.binding_id}`, {
    method: 'PUT',
    headers: {
      Authorization: `Bearer ${tokens.mgr}`, 'Content-Type': 'application/json',
      'Idempotency-Key': 's5-ch-bind', 'If-None-Match': '*',
    },
    body: JSON.stringify({
      proof: proofData.proof, mode: 'link',
      grants: [{ album_id: albumId, scopes: '["read","deliver","request_image"]', is_default: true }],
    }),
  })
  const bindText = await bindRes.text()
  assert.equal(bindRes.status, 201, bindText)

  const ledgerPath = path.join(root, 'host-state', 'share-ledger.json')
  const fetchLog = []
  let networkDown = false
  let failNextOutcomes = false
  const makeFetch = (tag) => async (url, options = {}) => {
    const u = new URL(String(url))
    fetchLog.push({ tag, method: options.method || 'GET', path: u.pathname, search: u.search })
    if (networkDown) throw new TypeError('simulated host network down')
    if (failNextOutcomes && /\/outcomes$/u.test(u.pathname)) {
      failNextOutcomes = false
      const err = new Error('simulated lost receipt response')
      err.name = 'AbortError'
      throw err
    }
    return fetch(url, options)
  }
  let activePlugin = mountSharePlugin({
    baseUrl, hostToken: tokens.host, shareStatePath: ledgerPath,
    baseDeps: { fetchImpl: makeFetch('p1'), shareHooks: {} },
  })
  await activePlugin.mounted.shareRecovery

  const listDeliveries = async () => {
    const r = await mgrJson('GET', `/v2/albums/${albumId}/deliveries?state=all&limit=100`)
    assert.equal(r.status, 200, JSON.stringify(r.json))
    return r.json.data.items
  }
  const getUsage = async () => {
    const r = await mgrJson('GET', `/v2/characters/${cid}/album?day=${todayDay()}`)
    assert.equal(r.status, 200, JSON.stringify(r.json))
    return r.json.data.usage.share_windows.daily
  }
  const genList = async () => {
    const r = await mgrJson('GET', `/v2/albums/${albumId}/generations?limit=20`)
    assert.equal(r.status, 200, JSON.stringify(r.json))
    return r.json.data.items
  }
  const rawJson = async (method, route, token, key, body) => {
    const headers = { Authorization: `Bearer ${token}` }
    if (body !== undefined) headers['Content-Type'] = 'application/json'
    if (key) headers['Idempotency-Key'] = key
    const res = await fetch(baseUrl + route, {
      method, headers, ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
    })
    const text = await res.text()
    let json = null
    try { json = text ? JSON.parse(text) : null } catch {}
    return { status: res.status, json, text, replayed: res.headers.get('idempotency-replayed') }
  }
  const searchPhoto = async (plugin, agent, turn, scene, keyword) => {
    const res = await callModelTool(plugin.specs, 'album_search', {
      character_id: cid, scene, keywords: [keyword], limit: 1,
    }, agent, turn)
    assert.equal(res.ok, true, JSON.stringify(res))
    assert.equal(res.data.items.length, 1, JSON.stringify(res))
    return res.data.items[0].candidate_ref
  }

  // --- A: handoff-only (no readback). Never claim channel confirmation.
  const sessionA = new MockShareSession('s5-ch-handoff-only')
  sessionA.hideReadback = true
  const agentA = { id: 's5-ch-agent-a', session: sessionA }
  await runPreStep(activePlugin, agentA, 1, '发一张卧室晨光那张吧')
  const candA = await searchPhoto(activePlugin, agentA, 1, '卧室', '晨光')
  const shareA = await callModelTool(activePlugin.specs, 'album_share', { candidate_ref: candA }, agentA, 1)
  assert.equal(shareA.ok, true, JSON.stringify(shareA))
  assert.equal(shareA.data.status, 'reserved')
  sessionA.seedAssistant(1, '给你看卧室的晨光。')
  await fireTurnStopping(activePlugin, agentA, 1)
  assert.equal(sessionA.photoSteps(1).length, 1)
  const dA = (await listDeliveries()).find(d => d.version_id === photos['晨光'].version_id)
  assert.ok(dA)
  assert.equal(dA.status, 'handed_off')
  assert.equal(dA.evidence_level, 'best_effort')
  assert.ok(dA.handed_off_at)
  assert.equal(dA.confirmed_at, undefined)
  const usageA = await getUsage()
  assert.equal(usageA.used, 1)
  assert.equal(usageA.effective_deliveries, 1)
  assert.equal(usageA.active_reservations, 0)

  // --- B: attachment rejected before assistant commit → released, no append, no usage.
  const sessionB = new MockShareSession('s5-ch-attachment-rejected')
  const agentB = { id: 's5-ch-agent-b', session: sessionB }
  await runPreStep(activePlugin, agentB, 1, '发一张厨房烘焙那张吧')
  const candB = await searchPhoto(activePlugin, agentB, 1, '厨房', '烘焙')
  const shareB = await callModelTool(activePlugin.specs, 'album_share', { candidate_ref: candB }, agentB, 1)
  assert.equal(shareB.ok, true, JSON.stringify(shareB))
  sessionB.seedAssistant(1, '厨房的照片来了。')
  sessionB.rejectNextAssistantAppend = 'host rejected attachment'
  await fireTurnStopping(activePlugin, agentB, 1)
  assert.equal(sessionB.photoSteps(1).length, 0)
  assert.equal(sessionB.balanced(), true)
  const dB = (await listDeliveries()).find(d => d.version_id === photos['烘焙'].version_id)
  assert.ok(dB)
  assert.equal(dB.status, 'released')
  assert.equal(dB.confirmed_at, undefined)
  assert.equal(dB.handed_off_at, undefined)
  const usageB = await getUsage()
  assert.equal(usageB.used, 1)
  assert.equal(usageB.effective_deliveries, 1)
  assert.equal(usageB.active_reservations, 0)

  // --- C: network down during turn-stopping → reservation held, no append;
  // DSH adapter restart releases the orphan reservation; no external send.
  const sessionC = new MockShareSession('s5-ch-network-down')
  const agentC = { id: 's5-ch-agent-c', session: sessionC }
  await runPreStep(activePlugin, agentC, 1, '发一张客厅晚风那张吧')
  const candC = await searchPhoto(activePlugin, agentC, 1, '客厅', '晚风')
  const shareC = await callModelTool(activePlugin.specs, 'album_share', { candidate_ref: candC }, agentC, 1)
  assert.equal(shareC.ok, true, JSON.stringify(shareC))
  const dCReserved = (await listDeliveries()).find(d => d.version_id === photos['晚风'].version_id)
  assert.equal(dCReserved.status, 'reserved')
  networkDown = true
  sessionC.seedAssistant(1, '晚风的照片来了。')
  await fireTurnStopping(activePlugin, agentC, 1)
  networkDown = false
  assert.equal(sessionC.photoSteps(1).length, 0)
  const dCAfterOutage = (await listDeliveries()).find(d => d.delivery_id === dCReserved.delivery_id)
  assert.equal(dCAfterOutage.status, 'reserved')
  const ledgerC = activePlugin.mounted.shareLedger.findByDeliveryId(dCReserved.delivery_id)
  assert.ok(ledgerC?.opKey)
  assert.equal(['media_ready', 'reserved'].includes(ledgerC.stage), true, `unexpected ledger stage ${ledgerC.stage}`)
  assert.equal((await getUsage()).used, 2) // A effective + C live reservation
  assert.equal((await getUsage()).active_reservations, 1)

  activePlugin.mounted.cleanup()
  activePlugin = mountSharePlugin({
    baseUrl, hostToken: tokens.host, shareStatePath: ledgerPath,
    baseDeps: { fetchImpl: makeFetch('p2'), shareHooks: {} },
  })
  await activePlugin.mounted.shareRecovery
  const dCRecovered = (await listDeliveries()).find(d => d.delivery_id === dCReserved.delivery_id)
  assert.equal(dCRecovered.status, 'released')
  assert.equal(sessionC.photoSteps(1).length, 0)
  const usageC = await getUsage()
  assert.equal(usageC.used, 1)
  assert.equal(usageC.active_reservations, 0)

  // --- D: receipt lost after append → reserved in Core; plugin restart
  // re-reports the provable hand-off exactly once without appending a second
  // copy, and never upgrades it to confirmed/channel.
  const sessionD = new MockShareSession('s5-ch-lost-receipt')
  const agentD = { id: 's5-ch-agent-d', session: sessionD }
  await runPreStep(activePlugin, agentD, 1, '发一张阳台绿植那张吧')
  const candD = await searchPhoto(activePlugin, agentD, 1, '阳台', '绿植')
  const shareD = await callModelTool(activePlugin.specs, 'album_share', { candidate_ref: candD }, agentD, 1)
  assert.equal(shareD.ok, true, JSON.stringify(shareD))
  const dDReserved = (await listDeliveries()).find(d => d.version_id === photos['绿植'].version_id)
  assert.equal(dDReserved.status, 'reserved')
  failNextOutcomes = true
  sessionD.seedAssistant(1, '阳台的绿植来了。')
  await fireTurnStopping(activePlugin, agentD, 1)
  assert.equal(sessionD.photoSteps(1).length, 1)
  const dDAfterLost = (await listDeliveries()).find(d => d.delivery_id === dDReserved.delivery_id)
  assert.equal(dDAfterLost.status, 'reserved')
  const ledgerD = activePlugin.mounted.shareLedger.findByDeliveryId(dDReserved.delivery_id)
  assert.ok(ledgerD?.opKey)
  assert.equal(ledgerD.stage, 'handoff_done')
  assert.equal(ledgerD.outcomeReported, false)

  activePlugin.mounted.cleanup()
  activePlugin = mountSharePlugin({
    baseUrl, hostToken: tokens.host, shareStatePath: ledgerPath,
    baseDeps: { fetchImpl: makeFetch('p3'), shareHooks: {} },
  })
  await activePlugin.mounted.shareRecovery
  const dDRecovered = (await listDeliveries()).find(d => d.delivery_id === dDReserved.delivery_id)
  assert.equal(dDRecovered.status, 'handed_off')
  assert.equal(dDRecovered.evidence_level, 'best_effort')
  assert.ok(dDRecovered.handed_off_at)
  assert.equal(dDRecovered.confirmed_at, undefined)
  const ledgerDAfter = activePlugin.mounted.shareLedger.findByDeliveryId(dDReserved.delivery_id)
  assert.equal(ledgerDAfter.outcomeStatus, 'handed_off')
  assert.equal(ledgerDAfter.evidenceLevel, 'best_effort')
  assert.equal(ledgerDAfter.outcomeReported, true)
  // The preserved hand-off time is the original hand-off moment recorded in
  // the ledger before the lost receipt, not the restart/recovery moment.
  assert.equal(dDRecovered.handed_off_at, new Date(ledgerDAfter.observedAtMs).toISOString().replace(/\.\d{3}Z$/u, 'Z'))
  assert.ok(Date.now() - ledgerDAfter.observedAtMs >= 0)
  assert.equal(sessionD.photoSteps(1).length, 1)
  const usageD = await getUsage()
  assert.equal(usageD.used, 2)
  assert.equal(usageD.effective_deliveries, 2)
  assert.equal(usageD.active_reservations, 0)
  // Repeated recovery stays idempotent: no extra append, row count or count bump.
  const deliveriesBeforeSecondRecovery = await listDeliveries()
  await activePlugin.mounted.recoverShares()
  assert.equal(sessionD.photoSteps(1).length, 1)
  assert.equal((await listDeliveries()).length, deliveriesBeforeSecondRecovery.length)
  assert.equal((await getUsage()).used, 2)

  // History / recall after recovery reports the latest hand-off once and must
  // not claim it was channel-confirmed.
  const recallRes = await rawJson('POST', `/v2/albums/${albumId}/photos/search`, tokens.host, '', {
    recall: { latest: true },
  })
  assert.equal(recallRes.status, 200, recallRes.text)
  assert.equal(recallRes.json.data.items.length, 1)
  assert.equal(recallRes.json.data.items[0].delivery_id, dDReserved.delivery_id)
  assert.equal(recallRes.json.data.items[0].status, 'handed_off')
  assert.equal(recallRes.json.data.items[0].evidence_level, 'best_effort')
  assert.ok(recallRes.json.data.items[0].handed_off_at)
  assert.equal(recallRes.json.data.items[0].confirmed_at, undefined)

  // --- Old-key replay: share key returns the original delivery, never sends,
  // reserves again or consumes quota.
  const ledgerA = activePlugin.mounted.shareLedger.findByDeliveryId(dA.delivery_id)
  assert.ok(ledgerA?.opKey)
  const rowsBeforeReplay = await listDeliveries()
  const usageBeforeReplay = await getUsage()
  const replayBody = {
    version_id: ledgerA.versionId || photos['晨光'].version_id,
    kind: 'daily',
    session_ref: ledgerA.sessionRef || sessionRefFor(`s5-ch-agent-a\u001f${sessionA.id}`),
  }
  if (ledgerA.expectedContextRevision != null) {
    replayBody.expected_context_revision = ledgerA.expectedContextRevision
  }
  const replayShare = await rawJson('POST', `/v2/albums/${albumId}/deliveries`, tokens.host, ledgerA.opKey, replayBody)
  assert.equal(replayShare.status, 201, replayShare.text)
  assert.equal(replayShare.replayed, 'true')
  assert.equal(replayShare.json.data.delivery_id, dA.delivery_id)
  assert.equal((await listDeliveries()).length, rowsBeforeReplay.length)
  assert.deepEqual(await getUsage(), usageBeforeReplay)
  const conflictBody = { ...replayBody, version_id: photos['夜灯'].version_id }
  const conflictShare = await rawJson('POST', `/v2/albums/${albumId}/deliveries`, tokens.host, ledgerA.opKey, conflictBody)
  assert.equal(conflictShare.status, 409, conflictShare.text)
  assert.equal(conflictShare.json.error.code, 'key_conflict')
  assert.equal((await listDeliveries()).length, rowsBeforeReplay.length)
  assert.deepEqual(await getUsage(), usageBeforeReplay)

  // --- Old-key replay for a paid generation task creates no new task or submit.
  const genKey = 's5-ch-gen-key-1'
  const genBody = { purpose: 'daily', must: { scene_tag: 'entry' }, visual_intent: '在玄关系鞋带准备出门' }
  const genRes = await rawJson('POST', `/v2/albums/${albumId}/generations`, tokens.host, genKey, genBody)
  assert.equal(genRes.status, 202, genRes.text)
  assert.equal(genRes.json.data.decision, 'accepted')
  const taskId = genRes.json.data.task_id
  assert.ok(taskId)
  const completedGen = await waitFor(async () => {
    const items = await genList()
    return items.length === 1 && items[0].state === 'completed' ? items[0] : null
  }, { label: 'replayed generation completes' })
  assert.equal(provider.state.submits, 1)
  const replayGen = await rawJson('POST', `/v2/albums/${albumId}/generations`, tokens.host, genKey, genBody)
  assert.equal(replayGen.status, 202, replayGen.text)
  assert.equal(replayGen.replayed, 'true')
  assert.equal(replayGen.json.data.task_id, taskId)
  assert.equal(replayGen.json.data.state, 'completed')
  assert.equal(replayGen.json.data.decision, 'accepted')
  const conflictGen = await rawJson('POST', `/v2/albums/${albumId}/generations`, tokens.host, genKey, {
    ...genBody, visual_intent: '换了个说法但键冲突',
  })
  assert.equal(conflictGen.status, 409, conflictGen.text)
  assert.equal(conflictGen.json.error.code, 'key_conflict')
  assert.equal((await genList()).length, 1)
  assert.equal(provider.state.submits, 1)
  assert.deepEqual(await getUsage(), usageBeforeReplay)
  // Task receipt remains recoverable by the original request key.
  const r15 = await rawJson('GET', `/v2/albums/${albumId}/generations?request_key=${encodeURIComponent(genKey)}`, tokens.host)
  assert.equal(r15.status, 200, r15.text)
  assert.equal(r15.json.data.items.length, 1)
  assert.equal(r15.json.data.items[0].task_id, taskId)
  assert.equal(r15.json.data.items[0].state, 'completed')
  assert.equal(r15.json.data.items[0].decision, 'accepted')
  assert.equal(r15.json.data.items[0].version_id, completedGen.version_id)

  activePlugin.mounted.cleanup()
})

test('slice 5 second host stand-in: same-name characters, cross-session refs, same-key and same-gap merge, revoked old refs', {
  skip: !process.env.TOKILIFE_TEST_EXE,
  timeout: 180000,
}, async (t) => {
  const exe = process.env.TOKILIFE_TEST_EXE
  const root = tmpRootFor('slice5-second-host')
  const envNames = {
    sign: 'SLICE5_H2_SIGN', owner: 'SLICE5_H2_OWNER', mgr: 'SLICE5_H2_MGR',
    host: 'SLICE5_H2_HOST', subj: 'SLICE5_H2_SUBJ',
    hostB: 'SLICE5_H2_HOST_B', subjB: 'SLICE5_H2_SUBJ_B',
    genKey: 'SLICE5_H2_GEN_KEY',
  }
  const tokens = { owner: 'tok-s5-h2-owner', mgr: 'tok-s5-h2-mgr', host: 'tok-s5-h2-host', hostB: 'tok-s5-h2-host-b' }
  const provider = await startFakeImageProvider({ rgb: [40, 160, 120] })
  t.after(() => provider.close())
  const env = {
    ...process.env,
    ARK_API_KEY: '',
    [envNames.sign]: '2b'.repeat(32),
    [envNames.owner]: tokens.owner,
    [envNames.mgr]: tokens.mgr,
    [envNames.host]: tokens.host,
    [envNames.subj]: 's5-h2-account-a',
    [envNames.hostB]: tokens.hostB,
    [envNames.subjB]: 's5-h2-account-b',
    [envNames.genKey]: 's5-test-gen-key',
  }
  const core = await startCoreProcess({
    exe, t, name: 'second-host', root,
    config: baseConfig({ envNames, providerUrl: provider.url }),
    env,
    readyToken: tokens.mgr,
  })
  const { baseUrl, mgrJson } = core

  const genAlbum = {
    agent_enabled: true, preset: 'custom',
    max_daily_count: 5, min_interval_minutes: 5, max_daily_units: 100000,
    provider_profile_id: 'stubgen',
    consent: {
      accepted: true, notice_version: 'notice-v1',
      reference_scope: 'character,outfit,scene_camera,style_anchor',
    },
  }
  const shareAlbum = {
    enabled: true, daily_limit: 6, daily_window_minutes: 60,
    try_on_limit: 2, try_on_window_minutes: 120,
  }
  const one = await createCharacterAlbum(mgrJson, {
    name: '小蓝', charKey: 's5-h2-char-1', albumKey: 's5-h2-album-1',
    sharing: shareAlbum, generation: genAlbum,
  })
  const two = await createCharacterAlbum(mgrJson, {
    name: '小蓝', charKey: 's5-h2-char-2', albumKey: 's5-h2-album-2',
    sharing: shareAlbum, generation: genAlbum,
  })
  assert.notEqual(one.cid, two.cid)
  assert.notEqual(one.albumId, two.albumId)

  // Same display name and same granted names both before binding.
  const meMA = await mgrJson('GET', '/v2/me')
  assert.equal(meMA.status, 200)
  await uploadReference(baseUrl, tokens.mgr, 's5-h2-ref-a', one.albumId, {
    source_ref: 'ref:face-a', reference_kind: 'face', visual_summary: '甲角色面部参考',
  }, [20, 40, 80])
  await uploadReference(baseUrl, tokens.mgr, 's5-h2-ref-b', two.albumId, {
    source_ref: 'ref:face-b', reference_kind: 'face', visual_summary: '乙角色面部参考',
  }, [80, 40, 20])
  const pMorning = await uploadDaily(baseUrl, tokens.mgr, 's5-h2-day-morning', one.albumId,
    'src:h2-morning', '卧室晨光甲', 'bed', [210, 20, 20])
  const pBake = await uploadDaily(baseUrl, tokens.mgr, 's5-h2-day-bake', one.albumId,
    'src:h2-bake', '厨房烘焙甲', 'kitchen', [20, 210, 20])
  const pNight = await uploadDaily(baseUrl, tokens.mgr, 's5-h2-day-night', two.albumId,
    'src:h2-night', '卧室夜灯乙', 'bed', [20, 20, 210])

  const bindHost = async (token, proofKey, bindKey, grants) => {
    const proofRes = await fetch(`${baseUrl}/v2/me/binding-proofs`, {
      method: 'POST',
      headers: {
        Authorization: `Bearer ${token}`, 'Content-Type': 'application/json',
        'Idempotency-Key': proofKey,
      },
      body: JSON.stringify({ intent: 'link', target_space_id: 'space-a' }),
    })
    const proofText = await proofRes.text()
    assert.equal(proofRes.status, 201, proofText)
    const proofData = JSON.parse(proofText).data
    const bindRes = await fetch(`${baseUrl}/v2/me/bindings/${proofData.binding_id}`, {
      method: 'PUT',
      headers: {
        Authorization: `Bearer ${tokens.mgr}`, 'Content-Type': 'application/json',
        'Idempotency-Key': bindKey, 'If-None-Match': '*',
      },
      body: JSON.stringify({ proof: proofData.proof, mode: 'link', grants }),
    })
    const bindText = await bindRes.text()
    assert.equal(bindRes.status, 201, bindText)
    return proofData.binding_id
  }
  // Host A: albumA full scope. Host B (second host stand-in): albumA read +
  // request_image only (no deliver), albumB full scope as default.
  const bindingA = await bindHost(tokens.host, 's5-h2-proof-a', 's5-h2-bind-a', [
    { album_id: one.albumId, scopes: '["read","deliver","request_image"]', is_default: true },
  ])
  const bindingB = await bindHost(tokens.hostB, 's5-h2-proof-b', 's5-h2-bind-b', [
    { album_id: one.albumId, scopes: '["read","request_image"]' },
    { album_id: two.albumId, scopes: '["read","deliver","request_image"]', is_default: true },
  ])
  assert.notEqual(bindingA, bindingB)

  const ledgerPathA = path.join(root, 'host-a-state', 'share-ledger.json')
  const ledgerPathB = path.join(root, 'host-b-state', 'share-ledger.json')
  const fetchLogB = []
  const pluginA = mountSharePlugin({
    baseUrl, hostToken: tokens.host, shareStatePath: ledgerPathA,
    baseDeps: { fetchImpl: fetch, shareHooks: {} },
  })
  const pluginB = mountSharePlugin({
    baseUrl, hostToken: tokens.hostB, shareStatePath: ledgerPathB,
    baseDeps: {
      fetchImpl: async (url, options = {}) => {
        const u = new URL(String(url))
        fetchLogB.push({ method: options.method || 'GET', path: u.pathname, search: u.search })
        return fetch(url, options)
      },
      shareHooks: {},
    },
  })
  await pluginA.mounted.shareRecovery
  await pluginB.mounted.shareRecovery

  const rawJson = async (method, route, token, key, body) => {
    const headers = { Authorization: `Bearer ${token}` }
    if (body !== undefined && body !== null) headers['Content-Type'] = 'application/json'
    if (key) headers['Idempotency-Key'] = key
    const res = await fetch(baseUrl + route, {
      method, headers, ...(body !== undefined && body !== null ? { body: JSON.stringify(body) } : {}),
    })
    const text = await res.text()
    let json = null
    try { json = text ? JSON.parse(text) : null } catch {}
    return { status: res.status, json, text, replayed: res.headers.get('idempotency-replayed') }
  }
  const listDeliveries = async (albumId) => {
    const r = await mgrJson('GET', `/v2/albums/${albumId}/deliveries?state=all&limit=100`)
    assert.equal(r.status, 200, JSON.stringify(r.json))
    return r.json.data.items
  }
  const genList = async (albumId) => {
    const r = await mgrJson('GET', `/v2/albums/${albumId}/generations?limit=20`)
    assert.equal(r.status, 200, JSON.stringify(r.json))
    return r.json.data.items
  }
  const searchCount = async (plugin, agent, turn, args) => {
    const res = await callModelTool(plugin.specs, 'album_search', args, agent, turn)
    return res
  }

  // --- Isolation: same-name characters, no cross-photo.
  const sessionA = new MockShareSession('s5-h2-session-a')
  const agentA = { id: 's5-h2-agent-a', session: sessionA }
  const sessionB = new MockShareSession('s5-h2-session-b')
  const agentB = { id: 's5-h2-agent-b', session: sessionB }
  await runPreStep(pluginA, agentA, 1, '发一张卧室晨光那张吧')
  const aMorning = await searchCount(pluginA, agentA, 1, {
    character_id: one.cid, scene: '卧室', keywords: ['晨光'], limit: 3,
  })
  assert.equal(aMorning.ok, true, JSON.stringify(aMorning))
  assert.equal(aMorning.data.items.length, 1)
  assert.ok(aMorning.data.items[0].visual_summary.includes('甲'))
  const aNight = await searchCount(pluginA, agentA, 1, {
    character_id: one.cid, scene: '卧室', keywords: ['夜灯'], limit: 3,
  })
  assert.equal(aNight.ok, true, JSON.stringify(aNight))
  assert.equal(aNight.data.items.length, 0)
  const aCrossChar = await searchCount(pluginA, agentA, 1, {
    character_id: two.cid, scene: '卧室', limit: 3,
  })
  assert.equal(aCrossChar.ok, false, JSON.stringify(aCrossChar))

  // Host B has two granted albums; a session bound to the default album
  // searches only that album and never enumerates another character/album.
  const bScoped = await searchCount(pluginB, agentB, 1, { scene: '卧室', limit: 3 })
  assert.equal(bScoped.ok, true, JSON.stringify(bScoped))
  assert.equal(bScoped.data.items.length, 1)
  assert.ok(bScoped.data.items[0].visual_summary.includes('乙'))
  assert.equal(JSON.stringify(bScoped).includes('晨光甲'), false)
  const sessionBOne = new MockShareSession('s5-h2-session-b-one')
  const agentBOne = { id: 's5-h2-agent-b-one', session: sessionBOne }
  const bMorning = await searchCount(pluginB, agentBOne, 1, {
    character_id: one.cid, scene: '卧室', keywords: ['晨光'], limit: 3,
  })
  assert.equal(bMorning.ok, true, JSON.stringify(bMorning))
  assert.equal(bMorning.data.items.length, 1) // albumA read grant is explicit
  const bNight = await searchCount(pluginB, agentB, 1, {
    character_id: two.cid, scene: '卧室', keywords: ['夜灯'], limit: 3,
  })
  assert.equal(bNight.ok, true, JSON.stringify(bNight))
  assert.equal(bNight.data.items.length, 1)
  assert.ok(bNight.data.items[0].visual_summary.includes('乙'))
  assert.equal(JSON.stringify(bMorning).includes(pNight.version_id), false)
  assert.equal(JSON.stringify(bNight).includes(pMorning.version_id), false)

  // --- Host A explicit share on albumA → handed_off/best_effort; host B cannot reuse the
  // delivery receipt or the candidate ref across sessions / hosts.
  const candMorning = aMorning.data.items[0].candidate_ref
  const shareMorning = await callModelTool(pluginA.specs, 'album_share', { candidate_ref: candMorning }, agentA, 1)
  assert.equal(shareMorning.ok, true, JSON.stringify(shareMorning))
  assert.equal(shareMorning.data.status, 'reserved')
  sessionA.seedAssistant(1, '给你看卧室晨光那张。')
  await fireTurnStopping(pluginA, agentA, 1)
  assert.equal(sessionA.photoSteps(1).length, 1)
  const dMorning = (await listDeliveries(one.albumId)).find(d => d.version_id === pMorning.version_id)
  assert.ok(dMorning)
  assert.equal(dMorning.status, 'handed_off')
  assert.equal(dMorning.evidence_level, 'best_effort')
  assert.ok(dMorning.handed_off_at)
  assert.equal(dMorning.confirmed_at, undefined)
  const ledgerMorning = pluginA.mounted.shareLedger.findByDeliveryId(dMorning.delivery_id)
  assert.ok(ledgerMorning?.opKey)

  // Host B lacks deliver scope on albumA, so R11 refuses to read or reuse host
  // A's delivery receipts at all (403 forbidden, no row leak).
  const bReadDelivery = await rawJson('GET',
    `/v2/albums/${one.albumId}/deliveries?delivery_id=${encodeURIComponent(dMorning.delivery_id)}`, tokens.hostB)
  assert.equal(bReadDelivery.status, 403, bReadDelivery.text)
  assert.equal(bReadDelivery.json.error.code, 'forbidden')
  const bReadByKey = await rawJson('GET',
    `/v2/albums/${one.albumId}/deliveries?request_key=${encodeURIComponent(ledgerMorning.opKey)}`, tokens.hostB)
  assert.equal(bReadByKey.status, 403, bReadByKey.text)
  assert.equal(bReadByKey.json.error.code, 'forbidden')
  const aReadByKey = await rawJson('GET',
    `/v2/albums/${one.albumId}/deliveries?request_key=${encodeURIComponent(ledgerMorning.opKey)}`, tokens.host)
  assert.equal(aReadByKey.status, 200, aReadByKey.text)
  assert.equal(aReadByKey.json.data.items.length, 1)
  assert.equal(aReadByKey.json.data.items[0].delivery_id, dMorning.delivery_id)

  // Host B has read+request_image but no deliver scope on albumA: search works,
  // share fails closed without reserving or fetching media.
  const candForB = bMorning.data.items[0].candidate_ref
  const logLenB = fetchLogB.length
  const bShareDenied = await callModelTool(pluginB.specs, 'album_share', { candidate_ref: candForB }, agentBOne, 1)
  assert.equal(bShareDenied.ok, false, JSON.stringify(bShareDenied))
  assert.equal(bShareDenied.error.code, 'forbidden')
  assert.equal(fetchLogB.slice(logLenB).some(e => /\/media$/u.test(e.path)), false)
  assert.equal(fetchLogB.slice(logLenB).some(e => e.path.endsWith('/outcomes')), false)
  assert.equal((await listDeliveries(one.albumId)).length, 1)
  // Same host B cannot replay host A's delivery key either.
  const bReplayA = await rawJson('POST', `/v2/albums/${one.albumId}/deliveries`, tokens.hostB, ledgerMorning.opKey, {
    version_id: pMorning.version_id, kind: 'daily', session_ref: ledgerMorning.sessionRef,
    ...(ledgerMorning.expectedContextRevision != null
      ? { expected_context_revision: ledgerMorning.expectedContextRevision } : {}),
  })
  assert.equal(bReplayA.status, 403, bReplayA.text)
  assert.equal((await listDeliveries(one.albumId)).length, 1)

  // Cross-session candidate ref fails closed within the same host.
  const otherSessionA = new MockShareSession('s5-h2-session-a-other')
  const otherAgentA = { id: 's5-h2-agent-a-other', session: otherSessionA }
  const crossSessionShare = await callModelTool(pluginA.specs, 'album_share', {
    candidate_ref: candMorning,
  }, otherAgentA, 1)
  assert.equal(crossSessionShare.ok, false, JSON.stringify(crossSessionShare))
  assert.equal(crossSessionShare.error.code, 'stale_candidate')
  // Cross-host candidate ref also fails closed.
  const crossHostShare = await callModelTool(pluginB.specs, 'album_share', {
    candidate_ref: candForB,
  }, { id: 's5-h2-agent-b-other', session: new MockShareSession('s5-h2-session-b-other') }, 1)
  assert.equal(crossHostShare.ok, false, JSON.stringify(crossHostShare))
  assert.equal(crossHostShare.error.code, 'stale_candidate')
  assert.equal((await listDeliveries(one.albumId)).length, 1)

  // --- Same idempotency key across subjects stays isolated; same gap joins.
  provider.state.hold = true
  provider.state.complete = false
  const sameKey = 's5-h2-same-key'
  const bodyA = { purpose: 'daily', must: { scene_tag: 'balcony' }, visual_intent: '在阳台晒被子' }
  const bodyB = { purpose: 'daily', must: { scene_tag: 'balcony' }, visual_intent: '在阳台给花浇水' }
  const genA = await rawJson('POST', `/v2/albums/${one.albumId}/generations`, tokens.host, sameKey, bodyA)
  assert.equal(genA.status, 202, genA.text)
  assert.equal(genA.json.data.decision, 'accepted')
  const taskA = genA.json.data.task_id
  const genB = await rawJson('POST', `/v2/albums/${two.albumId}/generations`, tokens.hostB, sameKey, bodyB)
  assert.equal(genB.status, 202, genB.text)
  assert.equal(genB.json.data.decision, 'accepted')
  const taskB = genB.json.data.task_id
  assert.notEqual(taskA, taskB)
  // Same subject + same key + same body replays the original accepted receipt.
  const genAReplay = await rawJson('POST', `/v2/albums/${one.albumId}/generations`, tokens.host, sameKey, bodyA)
  assert.equal(genAReplay.status, 202, genAReplay.text)
  assert.equal(genAReplay.replayed, 'true')
  assert.equal(genAReplay.json.data.task_id, taskA)
  assert.equal(genAReplay.json.data.decision, 'accepted')
  // Host B cannot see host A's receipt by the same key string.
  const bLookupAKey = await rawJson('GET',
    `/v2/albums/${one.albumId}/generations?request_key=${encodeURIComponent(sameKey)}`, tokens.hostB)
  assert.equal(bLookupAKey.status, 200, bLookupAKey.text)
  assert.equal(bLookupAKey.json.data.items.length, 0)
  const aLookupKey = await rawJson('GET',
    `/v2/albums/${one.albumId}/generations?request_key=${encodeURIComponent(sameKey)}`, tokens.host)
  assert.equal(aLookupKey.status, 200, aLookupKey.text)
  assert.equal(aLookupKey.json.data.items[0].task_id, taskA)

  // Wait until both tasks are in flight (remote_running), then join same gap
  // through the second host stand-in on albumA.
  await waitFor(async () => {
    const itemsA = await genList(one.albumId)
    const itemsB = await genList(two.albumId)
    return itemsA.length === 1 && itemsB.length === 1 &&
      ['dispatched', 'remote_running', 'downloaded'].includes(itemsA[0].state) &&
      ['dispatched', 'remote_running', 'downloaded'].includes(itemsB[0].state)
  }, { label: 'both generation tasks in flight' })
  await runPreStep(pluginB, agentB, 2, '阳台还缺一张，拍一张吧')
  const joinB = await callModelTool(pluginB.specs, 'album_request_image', {
    character_id: one.cid, scene: '阳台', visual_intent: '换个说法还是阳台晒被子',
  }, agentB, 2)
  assert.equal(joinB.ok, true, JSON.stringify(joinB))
  assert.equal(joinB.data.decision, 'joined')
  assert.ok(joinB.data.task_ref)
  assert.equal(['check_status', 'search_again'].includes(joinB.data.next_action), true)
  assert.equal(JSON.stringify(joinB).includes(taskA), false)
  await runPreStep(pluginA, agentA, 2, '阳台还缺一张，拍一张吧')
  const joinA = await callModelTool(pluginA.specs, 'album_request_image', {
    character_id: one.cid, scene: '阳台', visual_intent: '在阳台晒被子',
  }, agentA, 2)
  assert.equal(joinA.ok, true, JSON.stringify(joinA))
  assert.equal(joinA.data.decision, 'joined')
  assert.equal((await genList(one.albumId)).length, 1)
  assert.equal((await genList(two.albumId)).length, 1)
  assert.equal(provider.state.submits, 2)

  // Release the provider: both tasks complete once with distinct outputs.
  provider.state.complete = true
  const doneA = await waitFor(async () => {
    const items = await genList(one.albumId)
    return items.length === 1 && items[0].state === 'completed' ? items[0] : null
  }, { label: 'albumA generation completed', timeoutMs: 12000 })
  const doneB = await waitFor(async () => {
    const items = await genList(two.albumId)
    return items.length === 1 && items[0].state === 'completed' ? items[0] : null
  }, { label: 'albumB generation completed', timeoutMs: 12000 })
  assert.equal(provider.state.submits, 2)
  assert.ok(doneA.version_id && doneB.version_id)
  assert.notEqual(doneA.version_id, doneB.version_id)

  // Latest state via each host's own joined receipt: completed, search_again.
  const latestB = await callModelTool(pluginB.specs, 'album_request_image', {
    character_id: one.cid, scene: '阳台', visual_intent: '换个说法还是阳台晒被子',
  }, agentB, 3)
  assert.equal(latestB.ok, true, JSON.stringify(latestB))
  assert.equal(latestB.data.decision, 'joined')
  assert.equal(latestB.data.state, 'completed')
  assert.equal(latestB.data.next_action, 'search_again')
  const latestA = await callModelTool(pluginA.specs, 'album_request_image', {
    character_id: one.cid, scene: '阳台', visual_intent: '在阳台晒被子',
  }, agentA, 3)
  assert.equal(latestA.ok, true, JSON.stringify(latestA))
  assert.equal(latestA.data.decision, 'joined')
  assert.equal(latestA.data.state, 'completed')
  assert.equal(latestA.data.next_action, 'search_again')

  // Completed generated photos enter only their own character's album.
  const aBalcony = await searchCount(pluginA, agentA, 3, {
    character_id: one.cid, scene: '阳台', limit: 3,
  })
  assert.equal(aBalcony.ok, true, JSON.stringify(aBalcony))
  assert.equal(aBalcony.data.items.length, 1)
  const bBalcony = await searchCount(pluginB, agentB, 3, {
    character_id: two.cid, scene: '阳台', limit: 3,
  })
  assert.equal(bBalcony.ok, true, JSON.stringify(bBalcony))
  assert.equal(bBalcony.data.items.length, 1)
  assert.equal(JSON.stringify(aBalcony).includes('给花浇水'), false)
  assert.equal(JSON.stringify(bBalcony).includes('晒被子'), false)

  // Host A explicitly shares its generated balcony photo.
  await runPreStep(pluginA, agentA, 3, '发我看看阳台那张吧')
  const shareBalcony = await callModelTool(pluginA.specs, 'album_share', {
    candidate_ref: aBalcony.data.items[0].candidate_ref,
  }, agentA, 3)
  assert.equal(shareBalcony.ok, true, JSON.stringify(shareBalcony))
  sessionA.seedAssistant(3, '给你看阳台那张。')
  await fireTurnStopping(pluginA, agentA, 3)
  assert.equal(sessionA.photoSteps(3).length, 1)
  assert.equal((await listDeliveries(one.albumId)).length, 2)

  // --- Revoke host B: old refs, searches, receipts and generation tool calls
  // all fail closed; host A keeps working.
  await runPreStep(pluginB, agentB, 4, '再发一张卧室夜灯那张吧')
  const bNightAgain = await searchCount(pluginB, agentB, 4, {
    character_id: two.cid, scene: '卧室', keywords: ['夜灯'], limit: 1,
  })
  assert.equal(bNightAgain.ok, true, JSON.stringify(bNightAgain))
  const oldCandB = bNightAgain.data.items[0].candidate_ref
  const albumsBDeliveriesBefore = await listDeliveries(two.albumId)
  const revokeB = await mgrJson('PUT', `/v2/me/bindings/${bindingB}`, 's5-h2-revoke-b', {
    status: 'revoked',
  }, { 'If-Match': '"1"' })
  assert.equal(revokeB.status, 200, JSON.stringify(revokeB.json))
  const logLenBeforeRevoked = fetchLogB.length
  const revokedSearchB = await searchCount(pluginB, agentB, 5, {
    character_id: two.cid, scene: '卧室', limit: 1,
  })
  assert.equal(revokedSearchB.ok, false, JSON.stringify(revokedSearchB))
  assert.equal(revokedSearchB.error.code, 'forbidden')
  const revokedShareB = await callModelTool(pluginB.specs, 'album_share', {
    candidate_ref: oldCandB,
  }, agentB, 5)
  assert.equal(revokedShareB.ok, false, JSON.stringify(revokedShareB))
  assert.equal(revokedShareB.error.code, 'forbidden')
  assert.equal(fetchLogB.slice(logLenBeforeRevoked).some(e =>
    e.path.includes('/deliveries') || /\/media$/u.test(e.path)), false)
  assert.equal((await listDeliveries(two.albumId)).length, albumsBDeliveriesBefore.length)
  const revokedGen = await callModelTool(pluginB.specs, 'album_request_image', {
    character_id: two.cid, scene: '书房', visual_intent: '在书房整理书架',
  }, agentB, 5)
  assert.equal(revokedGen.ok, false, JSON.stringify(revokedGen))
  assert.equal(revokedGen.error.code, 'forbidden')
  const revokedRawA = await rawJson('GET',
    `/v2/albums/${one.albumId}/generations?request_key=${encodeURIComponent(sameKey)}`, tokens.hostB)
  assert.equal(revokedRawA.status, 403, revokedRawA.text)
  const revokedRawB = await rawJson('GET',
    `/v2/albums/${two.albumId}/generations?request_key=${encodeURIComponent(sameKey)}`, tokens.hostB)
  assert.equal(revokedRawB.status, 403, revokedRawB.text)

  // Host A unaffected after host B is revoked.
  await runPreStep(pluginA, agentA, 4, '发一张厨房烘焙那张吧')
  const aBake = await searchCount(pluginA, agentA, 4, {
    character_id: one.cid, scene: '厨房', keywords: ['烘焙'], limit: 1,
  })
  assert.equal(aBake.ok, true, JSON.stringify(aBake))
  assert.equal(aBake.data.items.length, 1)
  const shareBake = await callModelTool(pluginA.specs, 'album_share', {
    candidate_ref: aBake.data.items[0].candidate_ref,
  }, agentA, 4)
  assert.equal(shareBake.ok, true, JSON.stringify(shareBake))
  sessionA.seedAssistant(4, '厨房烘焙那张来了。')
  await fireTurnStopping(pluginA, agentA, 4)
  assert.equal(sessionA.photoSteps(4).length, 1)
  const deliveriesA = await listDeliveries(one.albumId)
  assert.equal(deliveriesA.length, 3)
  assert.equal(deliveriesA.find(d => d.version_id === pBake.version_id).status, 'handed_off')
  assert.equal(deliveriesA.find(d => d.version_id === pBake.version_id).evidence_level, 'best_effort')

  pluginA.mounted.cleanup()
  pluginB.mounted.cleanup()
})

test('slice 5 rework 1 DSH evidence: wrong image/message/session/path-only/missing/exception read-back stays unknown; exact attachment read-back only hands off; recovery never upgrades or rewrites', {
  skip: !process.env.TOKILIFE_TEST_EXE,
  timeout: 180000,
}, async (t) => {
  const exe = process.env.TOKILIFE_TEST_EXE
  const root = tmpRootFor('slice5-readback')
  const envNames = {
    sign: 'SLICE5_RB_SIGN', owner: 'SLICE5_RB_OWNER', mgr: 'SLICE5_RB_MGR',
    host: 'SLICE5_RB_HOST', subj: 'SLICE5_RB_SUBJ',
    hostB: 'SLICE5_RB_HOST_B', subjB: 'SLICE5_RB_SUBJ_B',
    genKey: 'SLICE5_RB_GEN_KEY',
  }
  const tokens = { owner: 'tok-s5-rb-owner', mgr: 'tok-s5-rb-mgr', host: 'tok-s5-rb-host', hostB: 'tok-s5-rb-host-b' }
  const provider = await startFakeImageProvider({ rgb: [90, 130, 70] })
  t.after(() => provider.close())
  const env = {
    ...process.env,
    ARK_API_KEY: '',
    [envNames.sign]: '2b'.repeat(32),
    [envNames.owner]: tokens.owner,
    [envNames.mgr]: tokens.mgr,
    [envNames.host]: tokens.host,
    [envNames.subj]: 's5-readback-account',
    [envNames.hostB]: tokens.hostB,
    [envNames.subjB]: 's5-readback-account-b',
    [envNames.genKey]: 's5-test-gen-key',
  }
  const core = await startCoreProcess({
    exe, t, name: 'readback', root,
    config: baseConfig({ envNames, providerUrl: provider.url }),
    env,
    readyToken: tokens.mgr,
  })
  const { baseUrl, mgrJson } = core
  const { cid, albumId } = await createCharacterAlbum(mgrJson, {
    name: '小绿',
    charKey: 's5-char-readback',
    albumKey: 's5-album-readback',
    sharing: { enabled: true, daily_limit: 20, daily_window_minutes: 60, try_on_limit: 2, try_on_window_minutes: 120 },
    generation: {
      agent_enabled: true, preset: 'custom',
      max_daily_count: 5, min_interval_minutes: 5, max_daily_units: 100000,
      provider_profile_id: 'stubgen',
      consent: {
        accepted: true, notice_version: 'notice-v1',
        reference_scope: 'character,outfit,scene_camera,style_anchor',
      },
    },
  })
  await uploadReference(baseUrl, tokens.mgr, 's5-rb-ref-face', albumId, {
    source_ref: 'ref:face-rb', reference_kind: 'face', visual_summary: '角色面部参考',
  }, [40, 80, 120])
  const dailySpecs = [
    ['bed', '错图照片', '错图', [201, 10, 10]],
    ['kitchen', '错消息照片', '错消息', [10, 201, 10]],
    ['sofa', '错会话照片', '错会话', [10, 10, 201]],
    ['balcony', '路径文本照片', '路径文本', [120, 200, 30]],
    ['desk', '回读缺失照片', '回读缺失', [200, 120, 30]],
    ['bed', '回读异常照片', '回读异常', [60, 20, 140]],
    ['sofa', '正常交接照片', '正常交接', [30, 140, 140]],
    ['balcony', '补报照片', '补报', [140, 30, 140]],
    ['desk', '旧记录照片', '旧记录', [90, 90, 90]],
    ['bed', '已报历史照片', '已报历史', [150, 150, 30]],
  ]
  const photos = {}
  for (let i = 0; i < dailySpecs.length; i++) {
    const [sceneTag, summary, keyword, rgb] = dailySpecs[i]
    photos[keyword] = await uploadDaily(baseUrl, tokens.mgr, `s5-rb-day-${i}`, albumId,
      `src:rb-${i}`, summary, sceneTag, rgb)
  }

  const proofRes = await fetch(`${baseUrl}/v2/me/binding-proofs`, {
    method: 'POST',
    headers: {
      Authorization: `Bearer ${tokens.host}`, 'Content-Type': 'application/json',
      'Idempotency-Key': 's5-rb-proof',
    },
    body: JSON.stringify({ intent: 'link', target_space_id: 'space-a' }),
  })
  const proofText = await proofRes.text()
  assert.equal(proofRes.status, 201, proofText)
  const proofData = JSON.parse(proofText).data
  const bindRes = await fetch(`${baseUrl}/v2/me/bindings/${proofData.binding_id}`, {
    method: 'PUT',
    headers: {
      Authorization: `Bearer ${tokens.mgr}`, 'Content-Type': 'application/json',
      'Idempotency-Key': 's5-rb-bind', 'If-None-Match': '*',
    },
    body: JSON.stringify({
      proof: proofData.proof, mode: 'link',
      grants: [{ album_id: albumId, scopes: '["read","deliver","request_image"]', is_default: true }],
    }),
  })
  const bindText = await bindRes.text()
  assert.equal(bindRes.status, 201, bindText)

  const ledgerPath = path.join(root, 'host-state', 'share-ledger.json')
  const fetchLog = []
  let failNextOutcome = false
  const makeFetch = (tag) => async (url, options = {}) => {
    const u = new URL(String(url))
    fetchLog.push({ tag, method: options.method || 'GET', path: u.pathname, search: u.search })
    if (failNextOutcome && /\/outcomes$/u.test(u.pathname)) {
      failNextOutcome = false
      const err = new Error('simulated lost outcome receipt')
      err.name = 'AbortError'
      throw err
    }
    return fetch(url, options)
  }
  let activePlugin = mountSharePlugin({
    baseUrl, hostToken: tokens.host, shareStatePath: ledgerPath,
    baseDeps: { fetchImpl: makeFetch('p1'), shareHooks: {} },
  })
  await activePlugin.mounted.shareRecovery

  const listDeliveries = async () => {
    const r = await mgrJson('GET', `/v2/albums/${albumId}/deliveries?state=all&limit=100`)
    assert.equal(r.status, 200, JSON.stringify(r.json))
    return r.json.data.items
  }
  const getUsage = async () => {
    const r = await mgrJson('GET', `/v2/characters/${cid}/album?day=${todayDay()}`)
    assert.equal(r.status, 200, JSON.stringify(r.json))
    return r.json.data.usage.share_windows.daily
  }
  const rawJson = async (method, route, token, key, body) => {
    const headers = { Authorization: `Bearer ${token}` }
    if (body !== undefined) headers['Content-Type'] = 'application/json'
    if (key) headers['Idempotency-Key'] = key
    const res = await fetch(baseUrl + route, {
      method, headers, ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
    })
    const text = await res.text()
    let json = null
    try { json = text ? JSON.parse(text) : null } catch {}
    return { status: res.status, json, text, replayed: res.headers.get('idempotency-replayed') }
  }
  const mediaFetches = (deliveryId) => fetchLog.filter(e => e.method === 'GET' &&
    e.path === `/v2/albums/${albumId}/deliveries/${deliveryId}/media`).length
  const outcomePosts = (deliveryId) => fetchLog.filter(e => e.method === 'POST' &&
    e.path === `/v2/albums/${albumId}/deliveries/${deliveryId}/outcomes`).length
  // Usage must always equal what the delivery rows prove: unknown/reserved only
  // occupy their own live lease and never count as effective deliveries.
  const assertUsageMatchesRows = async () => {
    const items = await listDeliveries()
    const effective = items.filter(d => d.kind === 'daily' &&
      (d.status === 'handed_off' || d.status === 'confirmed')).length
    const active = items.filter(d => d.kind === 'daily' &&
      (d.status === 'reserved' || d.status === 'unknown')).length
    const usage = await getUsage()
    assert.equal(usage.effective_deliveries, effective, 'effective deliveries must match rows')
    assert.equal(usage.active_reservations, active, 'active reservations must match rows')
    assert.equal(usage.used, effective + active, 'used must match rows')
  }

  const session = new MockShareSession('s5-rb-session')
  const agent = { id: 's5-rb-agent', session }
  const searchPhoto = async (turn, scene, keyword) => {
    const res = await callModelTool(activePlugin.specs, 'album_search', {
      character_id: cid, scene, keywords: [keyword], limit: 1,
    }, agent, turn)
    assert.equal(res.ok, true, JSON.stringify(res))
    assert.equal(res.data.items.length, 1, JSON.stringify(res))
    return res.data.items[0].candidate_ref
  }
  const sharePhoto = async (turn, scene, keyword) => {
    await runPreStep(activePlugin, agent, turn, `发一张${keyword}照片吧`)
    const cand = await searchPhoto(turn, scene, keyword)
    const share = await callModelTool(activePlugin.specs, 'album_share', { candidate_ref: cand }, agent, turn)
    assert.equal(share.ok, true, JSON.stringify(share))
    assert.equal(share.data.status, 'reserved')
    const delivery = (await listDeliveries()).find(d => d.version_id === photos[keyword].version_id)
    assert.ok(delivery, `delivery for ${keyword}`)
    const entry = activePlugin.mounted.shareLedger.findByDeliveryId(delivery.delivery_id)
    assert.ok(entry?.mediaPath, `ledger media path for ${keyword}`)
    return { delivery, entry, target: entry.mediaPath.replace(/\\/gu, '/') }
  }
  // Install a read-back wrapper for exactly one turn's appended assistant step.
  const wrapReadback = (turn, transform) => {
    const original = session.eventAt.bind(session)
    let hits = 0
    session.eventAt = (seq) => {
      const ev = original(seq)
      if (!ev || ev.type !== 'assistant/message' || ev.data?.turn !== turn || !(ev.data?.step > 1)) return ev
      hits += 1
      return transform(ev)
    }
    return {
      restore: () => { session.eventAt = original },
      hits: () => hits,
    }
  }
  const assertUnknownNotHandedOff = async (turn, keyword) => {
    const d = (await listDeliveries()).find(item => item.version_id === photos[keyword].version_id)
    assert.equal(d.status, 'unknown', `${keyword}: status`)
    assert.notEqual(d.status, 'confirmed')
    assert.notEqual(d.status, 'handed_off')
    assert.equal(d.evidence_level, undefined)
    assert.equal(d.confirmed_at, undefined)
    assert.equal(d.handed_off_at, undefined)
    assert.equal(d.reason, 'handoff_unverified')
    const entry = activePlugin.mounted.shareLedger.findByDeliveryId(d.delivery_id)
    assert.equal(entry.stage, 'handoff_unknown')
    assert.equal(entry.outcomeStatus, 'unknown')
    assert.equal(entry.outcomeReported, true)
    assert.equal(entry.outcomeEvidence.reason, 'handoff_unverified')
    assert.equal(entry.evidenceLevel, undefined)
    assert.equal(session.photoSteps(turn).length, 1, `${keyword}: exactly one append, never auto-resend`)
    assert.equal(mediaFetches(d.delivery_id), 1, `${keyword}: media fetched only once for the reservation`)
    assert.deepEqual(session.events.filter(e => e.type === 'assistant/message' && e.data?.turn === turn).length, 2)
    await assertUsageMatchesRows()
    return d
  }

  // 1. Wrong image block at our committed seq with the same message id → unknown.
  {
    const { delivery } = await sharePhoto(1, '卧室', '错图')
    const wrap = wrapReadback(1, ev => ({
      ...ev,
      data: { ...ev.data, message: { ...ev.data.message, content: [{ type: 'image_ref', image_ref: 'unrelated.png' }] } },
    }))
    session.seedAssistant(1, '给你看这张。')
    await fireTurnStopping(activePlugin, agent, 1)
    wrap.restore()
    assert.ok(wrap.hits() > 0, 'wrong-image replacement must actually happen')
    await assertUnknownNotHandedOff(1, '错图')
    // A duplicated turn-stopping hook neither appends nor re-reports.
    const posts = outcomePosts(delivery.delivery_id)
    await fireTurnStopping(activePlugin, agent, 1)
    assert.equal(session.photoSteps(1).length, 1)
    assert.equal(outcomePosts(delivery.delivery_id), posts)
  }

  // 2. Wrong message (another message id, even with intact content) → unknown.
  {
    await sharePhoto(2, '厨房', '错消息')
    const wrap = wrapReadback(2, ev => ({
      ...ev,
      data: { ...ev.data, message: { ...ev.data.message, id: 'another-message-id' } },
    }))
    session.seedAssistant(2, '给你看这张。')
    await fireTurnStopping(activePlugin, agent, 2)
    wrap.restore()
    assert.ok(wrap.hits() > 0, 'wrong-message replacement must actually happen')
    await assertUnknownNotHandedOff(2, '错消息')
  }

  // 3. Wrong session/turn read-back (same message and content, another turn) → unknown.
  {
    await sharePhoto(3, '客厅', '错会话')
    const wrap = wrapReadback(3, ev => ({
      ...ev,
      data: { ...ev.data, turn: 99 },
    }))
    session.seedAssistant(3, '给你看这张。')
    await fireTurnStopping(activePlugin, agent, 3)
    wrap.restore()
    assert.ok(wrap.hits() > 0, 'wrong-session replacement must actually happen')
    await assertUnknownNotHandedOff(3, '错会话')
  }

  // 4. Plain text containing only the target path (no exact Markdown attachment) → unknown.
  {
    const { target } = await sharePhoto(4, '阳台', '路径文本')
    const wrap = wrapReadback(4, ev => ({
      ...ev,
      data: { ...ev.data, message: { ...ev.data.message, content: [{ type: 'text', text: target }] } },
    }))
    session.seedAssistant(4, '给你看这张。')
    await fireTurnStopping(activePlugin, agent, 4)
    wrap.restore()
    assert.ok(wrap.hits() > 0, 'path-only replacement must actually happen')
    await assertUnknownNotHandedOff(4, '路径文本')
  }

  // 5. Missing read-back (eventAt returns null for our seq) → unknown.
  {
    await sharePhoto(5, '书桌', '回读缺失')
    const wrap = wrapReadback(5, () => null)
    session.seedAssistant(5, '给你看这张。')
    await fireTurnStopping(activePlugin, agent, 5)
    wrap.restore()
    assert.ok(wrap.hits() > 0, 'missing-readback replacement must actually happen')
    await assertUnknownNotHandedOff(5, '回读缺失')
  }

  // 6. Broken read-back (eventAt throws for our seq) → unknown.
  {
    await sharePhoto(6, '卧室', '回读异常')
    const wrap = wrapReadback(6, () => { throw new Error('simulated read-back failure') })
    session.seedAssistant(6, '给你看这张。')
    await fireTurnStopping(activePlugin, agent, 6)
    wrap.restore()
    assert.ok(wrap.hits() > 0, 'exception-readback replacement must actually happen')
    await assertUnknownNotHandedOff(6, '回读异常')
  }

  // 7. Exact original attachment block read back from our committed message →
  // the original session took over the original attachment, but DSH has no
  // final channel receipt: only handed_off/best_effort, counted once.
  {
    await runPreStep(activePlugin, agent, 7, '发一张正常交接照片吧')
    const cand7 = await searchPhoto(7, '客厅', '正常交接')
    const share7 = await callModelTool(activePlugin.specs, 'album_share', { candidate_ref: cand7 }, agent, 7)
    assert.equal(share7.ok, true, JSON.stringify(share7))
    session.seedAssistant(7, '给你看这张。')
    await fireTurnStopping(activePlugin, agent, 7)
    const d7 = (await listDeliveries()).find(d => d.version_id === photos['正常交接'].version_id)
    assert.equal(d7.status, 'handed_off')
    assert.equal(d7.evidence_level, 'best_effort')
    assert.ok(d7.handed_off_at)
    assert.equal(d7.confirmed_at, undefined)
    assert.equal(JSON.stringify(d7).includes('channel'), false)
    const e7 = activePlugin.mounted.shareLedger.findByDeliveryId(d7.delivery_id)
    assert.equal(e7.stage, 'handoff_done')
    assert.equal(e7.outcomeStatus, 'handed_off')
    assert.equal(e7.evidenceLevel, 'best_effort')
    assert.equal(e7.outcomeReported, true)
    const appended7 = session.photoSteps(7)
    assert.equal(appended7.length, 1, 'exactly one append for the verified hand-off')
    assert.equal(appended7[0].data.message.id, e7.messageRef)
    assert.equal(e7.outcomeEvidence.message_ref, e7.messageRef)
    assert.equal(session.photoSteps(7).length, 1)
    await assertUsageMatchesRows()
    // Recall history must not claim channel confirmation for a hand-off-only row.
    const recall7 = await rawJson('POST', `/v2/albums/${albumId}/photos/search`, tokens.host, '', { recall: { latest: true } })
    assert.equal(recall7.status, 200, recall7.text)
    assert.equal(recall7.json.data.items[0].delivery_id, d7.delivery_id)
    assert.equal(recall7.json.data.items[0].status, 'handed_off')
    assert.equal(recall7.json.data.items[0].evidence_level, 'best_effort')
    assert.equal(recall7.json.data.items[0].confirmed_at, undefined)
  }

  // 8. Lost outcome receipt: Core stays reserved; a restarted adapter re-reports
  // the recorded hand-off once, preserving hand-off time, never confirming.
  {
    await runPreStep(activePlugin, agent, 8, '发一张补报照片吧')
    const cand8 = await searchPhoto(8, '阳台', '补报')
    const share8 = await callModelTool(activePlugin.specs, 'album_share', { candidate_ref: cand8 }, agent, 8)
    assert.equal(share8.ok, true, JSON.stringify(share8))
    const d8Reserved = (await listDeliveries()).find(d => d.version_id === photos['补报'].version_id)
    assert.equal(d8Reserved.status, 'reserved')
    failNextOutcome = true
    session.seedAssistant(8, '补报测试。')
    await fireTurnStopping(activePlugin, agent, 8)
    assert.equal(failNextOutcome, false, 'the first outcome POST must have been intercepted')
    assert.equal((await listDeliveries()).find(d => d.delivery_id === d8Reserved.delivery_id).status, 'reserved')
    const e8AfterLost = activePlugin.mounted.shareLedger.findByDeliveryId(d8Reserved.delivery_id)
    assert.equal(e8AfterLost.stage, 'handoff_done')
    assert.equal(e8AfterLost.outcomeStatus, 'handed_off')
    assert.equal(e8AfterLost.evidenceLevel, 'best_effort')
    assert.equal(e8AfterLost.outcomeReported, false)
    const handoffObservedAt = e8AfterLost.observedAtMs
    assert.ok(Number.isFinite(handoffObservedAt))
    assert.equal(session.photoSteps(8).length, 1)

    activePlugin.mounted.cleanup()
    activePlugin = mountSharePlugin({
      baseUrl, hostToken: tokens.host, shareStatePath: ledgerPath,
      baseDeps: { fetchImpl: makeFetch('p2'), shareHooks: {} },
    })
    await activePlugin.mounted.shareRecovery
    const d8Recovered = (await listDeliveries()).find(d => d.delivery_id === d8Reserved.delivery_id)
    assert.equal(d8Recovered.status, 'handed_off')
    assert.equal(d8Recovered.evidence_level, 'best_effort')
    assert.equal(d8Recovered.handed_off_at, new Date(handoffObservedAt).toISOString().replace(/\.\d{3}Z$/u, 'Z'))
    assert.equal(d8Recovered.confirmed_at, undefined)
    const e8Recovered = activePlugin.mounted.shareLedger.findByDeliveryId(d8Reserved.delivery_id)
    assert.equal(e8Recovered.outcomeReported, true)
    assert.equal(e8Recovered.outcomeStatus, 'handed_off')
    assert.equal(e8Recovered.evidenceLevel, 'best_effort')
    assert.equal(session.photoSteps(8).length, 1)
    assert.equal(mediaFetches(d8Reserved.delivery_id), 1)
    await assertUsageMatchesRows()
    // Repeat recovery is idempotent: no extra report, append, count or payment.
    const again = await activePlugin.mounted.recoverShares()
    assert.equal(again.reported, 0)
    await assertUsageMatchesRows()
  }

  // 9. Legacy unreported ledger record that claimed confirmed/channel: recovery
  // re-reports it at most as handed_off/best_effort (never upgrades evidence).
  {
    const legacySessionRef = 'legacy-session-ref-rb-1'
    const legacyRes = await rawJson('POST', `/v2/albums/${albumId}/deliveries`, tokens.host, 's5-rb-legacy-op-1', {
      version_id: photos['旧记录'].version_id, kind: 'daily', session_ref: legacySessionRef,
    })
    assert.equal(legacyRes.status, 201, legacyRes.text)
    const legacyDeliveryId = legacyRes.json.data.delivery_id
    const legacyObservedAt = Date.now() - 45000
    activePlugin.mounted.shareLedger.set('s5-rb-legacy-op-1', {
      sessionKey: 'legacy-session-key-rb-1', sessionRef: legacySessionRef,
      albumId, characterId: cid, versionId: photos['旧记录'].version_id, kind: 'daily',
      deliveryId: legacyDeliveryId, stage: 'handoff_done',
      outcomeStatus: 'confirmed', evidenceLevel: 'channel',
      outcomeEvidence: {
        session_ref: legacySessionRef, attachment_sha256: photos['旧记录'].sha256,
        version_id: photos['旧记录'].version_id, message_ref: 'legacy-message-1',
      },
      observedAtMs: legacyObservedAt, outcomeReported: false, messageRef: 'legacy-message-1',
      mediaSha256: photos['旧记录'].sha256,
    })
    const legacyRecovery = await activePlugin.mounted.recoverShares()
    assert.equal(legacyRecovery.reported, 1)
    const legacyAfter = (await listDeliveries()).find(d => d.delivery_id === legacyDeliveryId)
    assert.equal(legacyAfter.status, 'handed_off')
    assert.equal(legacyAfter.evidence_level, 'best_effort')
    assert.equal(legacyAfter.confirmed_at, undefined)
    assert.equal(legacyAfter.handed_off_at, new Date(legacyObservedAt).toISOString().replace(/\.\d{3}Z$/u, 'Z'))
    const legacyLedgerAfter = activePlugin.mounted.shareLedger.get('s5-rb-legacy-op-1')
    assert.equal(legacyLedgerAfter.outcomeStatus, 'handed_off')
    assert.equal(legacyLedgerAfter.evidenceLevel, 'best_effort')
    assert.equal(legacyLedgerAfter.outcomeReported, true)
    await assertUsageMatchesRows()
  }

  // 10. History already reported to Core is never rewritten by recovery.
  {
    const histSessionRef = 'legacy-session-ref-rb-2'
    const histRes = await rawJson('POST', `/v2/albums/${albumId}/deliveries`, tokens.host, 's5-rb-legacy-op-2', {
      version_id: photos['已报历史'].version_id, kind: 'daily', session_ref: histSessionRef,
    })
    assert.equal(histRes.status, 201, histRes.text)
    const histDeliveryId = histRes.json.data.delivery_id
    const histObservedAt = Date.now() - 30000
    const histConfirmed = await rawJson('POST',
      `/v2/albums/${albumId}/deliveries/${histDeliveryId}/outcomes`, tokens.host, 's5-rb-legacy-outcome-2', {
        outcome: 'confirmed',
        evidence: {
          session_ref: histSessionRef, attachment_sha256: photos['已报历史'].sha256,
          version_id: photos['已报历史'].version_id, message_ref: 'legacy-message-2',
        },
        observed_at: new Date(histObservedAt).toISOString(),
      })
    assert.equal(histConfirmed.status, 200, histConfirmed.text)
    const histBefore = (await listDeliveries()).find(d => d.delivery_id === histDeliveryId)
    assert.equal(histBefore.status, 'confirmed')
    assert.ok(histBefore.confirmed_at)
    activePlugin.mounted.shareLedger.set('s5-rb-legacy-op-2', {
      sessionKey: 'legacy-session-key-rb-2', sessionRef: histSessionRef,
      albumId, characterId: cid, versionId: photos['已报历史'].version_id, kind: 'daily',
      deliveryId: histDeliveryId, stage: 'handoff_done',
      outcomeStatus: 'confirmed', evidenceLevel: 'channel',
      outcomeEvidence: {
        session_ref: histSessionRef, attachment_sha256: photos['已报历史'].sha256,
        version_id: photos['已报历史'].version_id, message_ref: 'legacy-message-2',
      },
      observedAtMs: histObservedAt, outcomeReported: true, messageRef: 'legacy-message-2',
      mediaSha256: photos['已报历史'].sha256,
    })
    const postsBefore = outcomePosts(histDeliveryId)
    const histRecovery = await activePlugin.mounted.recoverShares()
    assert.equal(histRecovery.reported, 0)
    assert.equal(outcomePosts(histDeliveryId), postsBefore, 'already-reported history must not be rewritten')
    const histAfter = (await listDeliveries()).find(d => d.delivery_id === histDeliveryId)
    assert.equal(histAfter.status, 'confirmed')
    assert.equal(histAfter.confirmed_at, histBefore.confirmed_at)
    await assertUsageMatchesRows()
  }

  activePlugin.mounted.cleanup()
})

test('slice 5 rework 2 cross-session handoff: same-turn session switch never appends to B or books A from B; pre-append abort releases; post-append uses A evidence; duplicate/recovery stay isolated', {
  skip: !process.env.TOKILIFE_TEST_EXE,
  timeout: 240000,
}, async (t) => {
  const exe = process.env.TOKILIFE_TEST_EXE
  const root = tmpRootFor('slice5-rework2')
  const envNames = {
    sign: 'SLICE5_R2_SIGN', owner: 'SLICE5_R2_OWNER', mgr: 'SLICE5_R2_MGR',
    host: 'SLICE5_R2_HOST', subj: 'SLICE5_R2_SUBJ',
    hostB: 'SLICE5_R2_HOST_B', subjB: 'SLICE5_R2_SUBJ_B',
    genKey: 'SLICE5_R2_GEN_KEY',
  }
  const tokens = { owner: 'tok-s5-r2-owner', mgr: 'tok-s5-r2-mgr', host: 'tok-s5-r2-host', hostB: 'tok-s5-r2-host-b' }
  const provider = await startFakeImageProvider({ rgb: [70, 150, 110] })
  t.after(() => provider.close())
  const env = {
    ...process.env,
    ARK_API_KEY: '',
    [envNames.sign]: '3c'.repeat(32),
    [envNames.owner]: tokens.owner,
    [envNames.mgr]: tokens.mgr,
    [envNames.host]: tokens.host,
    [envNames.subj]: 's5-rework2-account',
    [envNames.hostB]: tokens.hostB,
    [envNames.subjB]: 's5-rework2-account-b',
    [envNames.genKey]: 's5-test-gen-key',
  }
  const core = await startCoreProcess({
    exe, t, name: 'rework2', root,
    config: baseConfig({ envNames, providerUrl: provider.url }),
    env,
    readyToken: tokens.mgr,
  })
  const { baseUrl, mgrJson } = core
  const { cid, albumId } = await createCharacterAlbum(mgrJson, {
    name: '小青',
    charKey: 's5-char-rework2',
    albumKey: 's5-album-rework2',
    sharing: { enabled: true, daily_limit: 20, daily_window_minutes: 60, try_on_limit: 2, try_on_window_minutes: 120 },
    generation: {
      agent_enabled: true, preset: 'custom',
      max_daily_count: 5, min_interval_minutes: 5, max_daily_units: 100000,
      provider_profile_id: 'stubgen',
      consent: {
        accepted: true, notice_version: 'notice-v1',
        reference_scope: 'character,outfit,scene_camera,style_anchor',
      },
    },
  })
  await uploadReference(baseUrl, tokens.mgr, 's5-r2-ref-face', albumId, {
    source_ref: 'ref:face-r2', reference_kind: 'face', visual_summary: '角色面部参考',
  }, [50, 90, 130])
  const dailySpecs = [
    ['bed', '首切照片', '首切', [211, 20, 20]],
    ['kitchen', '认领照片', '认领', [20, 211, 20]],
    ['sofa', '追加照片', '追加', [20, 20, 211]],
    ['balcony', '回执照片', '回执', [130, 210, 40]],
    ['desk', '对照照片', '对照', [210, 130, 40]],
    ['bed', '不确定照片', '不确定', [40, 160, 200]],
  ]
  const photos = {}
  for (let i = 0; i < dailySpecs.length; i++) {
    const [sceneTag, summary, keyword, rgb] = dailySpecs[i]
    photos[keyword] = await uploadDaily(baseUrl, tokens.mgr, `s5-r2-day-${i}`, albumId,
      `src:r2-${i}`, summary, sceneTag, rgb)
  }

  const proofRes = await fetch(`${baseUrl}/v2/me/binding-proofs`, {
    method: 'POST',
    headers: {
      Authorization: `Bearer ${tokens.host}`, 'Content-Type': 'application/json',
      'Idempotency-Key': 's5-r2-proof',
    },
    body: JSON.stringify({ intent: 'link', target_space_id: 'space-a' }),
  })
  const proofText = await proofRes.text()
  assert.equal(proofRes.status, 201, proofText)
  const proofData = JSON.parse(proofText).data
  const bindRes = await fetch(`${baseUrl}/v2/me/bindings/${proofData.binding_id}`, {
    method: 'PUT',
    headers: {
      Authorization: `Bearer ${tokens.mgr}`, 'Content-Type': 'application/json',
      'Idempotency-Key': 's5-r2-bind', 'If-None-Match': '*',
    },
    body: JSON.stringify({
      proof: proofData.proof, mode: 'link',
      grants: [{ album_id: albumId, scopes: '["read","deliver","request_image"]', is_default: true }],
    }),
  })
  const bindText = await bindRes.text()
  assert.equal(bindRes.status, 201, bindText)

  const ledgerPath = path.join(root, 'host-state', 'share-ledger.json')
  const fetchLog = []
  let failNextOutcome = false
  const makeFetch = (tag) => async (url, options = {}) => {
    const u = new URL(String(url))
    fetchLog.push({ tag, method: options.method || 'GET', path: u.pathname, search: u.search })
    if (failNextOutcome && /\/outcomes$/u.test(u.pathname)) {
      failNextOutcome = false
      const err = new Error('simulated lost outcome receipt')
      err.name = 'AbortError'
      throw err
    }
    return fetch(url, options)
  }
  let currentHooks = {}
  const mount = (tag) => {
    currentHooks = {}
    return mountSharePlugin({
      baseUrl, hostToken: tokens.host, shareStatePath: ledgerPath,
      baseDeps: { fetchImpl: makeFetch(tag), shareHooks: currentHooks },
    })
  }
  let activePlugin = mount('p1')
  await activePlugin.mounted.shareRecovery

  const listDeliveries = async () => {
    const r = await mgrJson('GET', `/v2/albums/${albumId}/deliveries?state=all&limit=100`)
    assert.equal(r.status, 200, JSON.stringify(r.json))
    return r.json.data.items
  }
  const getUsage = async () => {
    const r = await mgrJson('GET', `/v2/characters/${cid}/album?day=${todayDay()}`)
    assert.equal(r.status, 200, JSON.stringify(r.json))
    return r.json.data.usage.share_windows.daily
  }
  const rawJson = async (method, route, token, key, body) => {
    const headers = { Authorization: `Bearer ${token}` }
    if (body !== undefined) headers['Content-Type'] = 'application/json'
    if (key) headers['Idempotency-Key'] = key
    const res = await fetch(baseUrl + route, {
      method, headers, ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
    })
    const text = await res.text()
    let json = null
    try { json = text ? JSON.parse(text) : null } catch {}
    return { status: res.status, json, text, replayed: res.headers.get('idempotency-replayed') }
  }
  const mediaFetches = (deliveryId) => fetchLog.filter(e => e.method === 'GET' &&
    e.path === `/v2/albums/${albumId}/deliveries/${deliveryId}/media`).length
  const outcomePosts = (deliveryId) => fetchLog.filter(e => e.method === 'POST' &&
    e.path === `/v2/albums/${albumId}/deliveries/${deliveryId}/outcomes`).length
  const assertUsageMatchesRows = async () => {
    const items = await listDeliveries()
    const effective = items.filter(d => d.kind === 'daily' &&
      (d.status === 'handed_off' || d.status === 'confirmed')).length
    const active = items.filter(d => d.kind === 'daily' &&
      (d.status === 'reserved' || d.status === 'unknown')).length
    const usage = await getUsage()
    assert.equal(usage.effective_deliveries, effective, 'effective deliveries must match rows')
    assert.equal(usage.active_reservations, active, 'active reservations must match rows')
    assert.equal(usage.used, effective + active, 'used must match rows')
    return usage
  }
  const historyFor = async ({ scene, keyword, agent, sessionA, sessionB }, otherSession = false) => {
    const probe = { id: agent.id, session: new MockShareSession((otherSession ? sessionB : sessionA).id) }
    const res = await callModelTool(activePlugin.specs, 'album_search', {
      character_id: cid, scene, keywords: [keyword], limit: 1,
    }, probe, 1)
    assert.equal(res.ok, true, JSON.stringify(res))
    assert.equal(res.data.items.length, 1, JSON.stringify(res))
    return res.data.items[0].history
  }

  let pairSeq = 0
  const makePair = (scene, keyword) => {
    pairSeq += 1
    const sessionA = new MockShareSession(`s5-r2-${pairSeq}-a`)
    const sessionB = new MockShareSession(`s5-r2-${pairSeq}-b`)
    const agent = { id: 's5-r2-agent', session: sessionA }
    const keyA = `${agent.id}\u001f${sessionA.id}`
    return { sessionA, sessionB, agent, scene, keyword, refA: sessionRefFor(keyA) }
  }
  const reserveTurn3 = async ({ agent, scene, keyword }) => {
    await runPreStep(activePlugin, agent, 3, `发一张${keyword}照片吧`)
    const search = await callModelTool(activePlugin.specs, 'album_search', {
      character_id: cid, scene, keywords: [keyword], limit: 1,
    }, agent, 3)
    assert.equal(search.ok, true, JSON.stringify(search))
    assert.equal(search.data.items.length, 1, JSON.stringify(search))
    const share = await callModelTool(activePlugin.specs, 'album_share', {
      candidate_ref: search.data.items[0].candidate_ref,
    }, agent, 3)
    assert.equal(share.ok, true, JSON.stringify(share))
    assert.equal(share.data.status, 'reserved')
    const delivery = (await listDeliveries()).find(d => d.version_id === photos[keyword].version_id)
    assert.ok(delivery, `delivery for ${keyword}`)
    const entry = activePlugin.mounted.shareLedger.findByDeliveryId(delivery.delivery_id)
    assert.ok(entry?.mediaPath, `ledger media path for ${keyword}`)
    assert.equal(entry.stage, 'media_ready')
    assert.equal(entry.sessionRef, sessionRefFor(`${agent.id}\u001f${agent.session.id}`))
    assert.equal(mediaFetches(delivery.delivery_id), 1)
    return { delivery, entry }
  }
  const seedPair = (pair) => {
    pair.sessionA.seedAssistant(3, '这张给你看。')
    pair.sessionB.seedAssistant(3, 'B 的同轮消息。')
  }
  const trackBReads = (sessionB) => {
    let reads = 0
    const original = sessionB.eventAt.bind(sessionB)
    sessionB.eventAt = (seq) => { reads += 1; return original(seq) }
    return () => reads
  }
  const assertReleasedAbort = async (pair, deliveryId) => {
    assert.equal(pair.sessionA.photoSteps(3).length, 0, 'A must have no synthetic append')
    assert.equal(pair.sessionB.photoSteps(3).length, 0, 'B must have no synthetic append')
    assert.equal(pair.sessionA.events.length, 4, 'A must stay at its seeded turn only')
    assert.equal(pair.sessionB.events.length, 4, 'B must stay at its seeded turn only')
    assert.equal(pair.sessionB.balanced(), true)
    const row = (await listDeliveries()).find(d => d.delivery_id === deliveryId)
    assert.equal(row.status, 'released', `delivery status should be released, got ${row.status}`)
    assert.equal(row.reason, 'session_changed')
    assert.equal(row.evidence_level, undefined)
    assert.equal(row.handed_off_at, undefined)
    assert.equal(row.confirmed_at, undefined)
    const entry = activePlugin.mounted.shareLedger.findByDeliveryId(deliveryId)
    assert.equal(entry.stage, 'handoff_released')
    assert.equal(entry.outcomeStatus, 'released')
    assert.equal(entry.outcomeReported, true)
    assert.equal(entry.reason, 'session_changed')
    assert.equal(entry.outcomeEvidence.reason, 'session_changed')
    assert.equal(entry.outcomeEvidence.session_ref, pair.refA)
    assert.equal(entry.outcomeEvidence.attachment_sha256, photos[pair.keyword].sha256)
    assert.equal(entry.outcomeEvidence.version_id, photos[pair.keyword].version_id)
    assert.equal(entry.outcomeEvidence.message_ref, undefined)
    assert.equal(entry.evidenceLevel, undefined)
    assert.equal(entry.messageRef, undefined)
    assert.equal(outcomePosts(deliveryId), 1, 'R13 released outcome reported exactly once')
    const r11 = await rawJson('GET',
      `/v2/albums/${albumId}/deliveries?request_key=${encodeURIComponent(entry.opKey)}`, tokens.host)
    assert.equal(r11.status, 200, r11.text)
    assert.equal(r11.json.data.items.length, 1)
    assert.equal(r11.json.data.items[0].delivery_id, deliveryId)
    assert.equal(r11.json.data.items[0].status, 'released')
    assert.equal(r11.json.data.items[0].reason, 'session_changed')
    assert.equal(await historyFor(pair), 'unshared')
    return row
  }
  const assertHandedOffOnA = async (pair, deliveryId) => {
    assert.equal(pair.sessionA.photoSteps(3).length, 1, 'A appended exactly once')
    assert.equal(pair.sessionA.balanced(), true, 'A steps balanced')
    assert.equal(pair.sessionB.photoSteps(3).length, 0, 'B must have no synthetic append')
    assert.equal(pair.sessionB.events.length, 4, 'B must stay at its seeded turn only')
    assert.equal(pair.sessionB.balanced(), true)
    const appended = pair.sessionA.photoSteps(3)[0]
    const row = (await listDeliveries()).find(d => d.delivery_id === deliveryId)
    assert.equal(row.status, 'handed_off')
    assert.equal(row.evidence_level, 'best_effort')
    assert.ok(row.handed_off_at)
    assert.equal(row.confirmed_at, undefined)
    assert.equal(row.reason, undefined)
    const entry = activePlugin.mounted.shareLedger.findByDeliveryId(deliveryId)
    assert.equal(entry.stage, 'handoff_done')
    assert.equal(entry.outcomeStatus, 'handed_off')
    assert.equal(entry.outcomeReported, true)
    assert.equal(entry.evidenceLevel, 'best_effort')
    assert.equal(entry.messageRef, appended.data.message.id)
    assert.equal(entry.outcomeEvidence.session_ref, pair.refA)
    assert.equal(entry.outcomeEvidence.attachment_sha256, photos[pair.keyword].sha256)
    assert.equal(entry.outcomeEvidence.version_id, photos[pair.keyword].version_id)
    assert.equal(entry.outcomeEvidence.message_ref, appended.data.message.id)
    assert.equal(entry.outcomeEvidence.reason, undefined)
    assert.equal(outcomePosts(deliveryId), 1, 'R13 handed_off outcome reported exactly once')
    assert.equal(await historyFor(pair), 'shared')
    assert.equal(await historyFor(pair, true), 'unshared')
  }

  // 1. Pre-fix counterexample re-run: switch agent.session to B in a microtask
  // while A's tail is being inspected for the final handoff check. A and B are
  // distinct sessions both seeded on turn 3, so B would collide if misused.
  const abortDeliveries = []
  {
    const pair = makePair('bed', '首切')
    const bReads = trackBReads(pair.sessionB)
    const { delivery } = await reserveTurn3(pair)
    seedPair(pair)
    const originalEventAt = pair.sessionA.eventAt.bind(pair.sessionA)
    let switched = false
    pair.sessionA.eventAt = (seq) => {
      if (!switched) {
        switched = true
        queueMicrotask(() => { pair.agent.session = pair.sessionB })
      }
      return originalEventAt(seq)
    }
    await fireTurnStopping(activePlugin, pair.agent, 3)
    pair.sessionA.eventAt = originalEventAt
    assert.equal(switched, true, 'the last-check switch must actually happen')
    assert.equal(pair.agent.session, pair.sessionB, 'active session must now be B')
    const outcomeRow = (await listDeliveries()).find(d => d.delivery_id === delivery.delivery_id)
    const aSteps = pair.sessionA.photoSteps(3).length
    const bSteps = pair.sessionB.photoSteps(3).length
    t.diagnostic(`rework2 switch-last-check: switched=${switched} A=${aSteps} B=${bSteps} outcome=${outcomeRow.status}`)
    assert.equal(bSteps, 0, `B must not receive A's photo (A=${aSteps} B=${bSteps} outcome=${outcomeRow.status})`)
    assert.equal(bReads(), 0, 'B events must never be read back')
    await assertReleasedAbort(pair, delivery.delivery_id)
    abortDeliveries.push(delivery.delivery_id)
    const postsBefore = outcomePosts(delivery.delivery_id)
    await fireTurnStopping(activePlugin, pair.agent, 3)
    assert.equal(outcomePosts(delivery.delivery_id), postsBefore, 'duplicate turn-stopping must not report again')
    assert.equal(pair.sessionA.events.length, 4)
    assert.equal(pair.sessionB.events.length, 4)
    assert.equal(bReads(), 0)
    const usage = await assertUsageMatchesRows()
    assert.equal(usage.used, 0)
    assert.equal(provider.state.submits, 0, 'abort must not create paid generation requests')
  }

  // 2. Switch inside the durable afterClaim hook: the entry is already
  // handoff_claimed, so the abort must close the claimed record cleanly as
  // released, before any first append.
  {
    const pair = makePair('kitchen', '认领')
    const bReads = trackBReads(pair.sessionB)
    const { delivery, entry } = await reserveTurn3(pair)
    seedPair(pair)
    let hookRan = false
    let stageAtHook = ''
    currentHooks.afterClaim = async () => {
      hookRan = true
      stageAtHook = activePlugin.mounted.shareLedger.get(entry.opKey)?.stage || ''
      pair.agent.session = pair.sessionB
      await Promise.resolve()
    }
    await fireTurnStopping(activePlugin, pair.agent, 3)
    currentHooks.afterClaim = null
    assert.equal(hookRan, true, 'afterClaim hook must run')
    assert.equal(stageAtHook, 'handoff_claimed', 'durable claim must exist before the switch')
    assert.equal(pair.agent.session, pair.sessionB)
    const outcomeRow = (await listDeliveries()).find(d => d.delivery_id === delivery.delivery_id)
    const aSteps = pair.sessionA.photoSteps(3).length
    const bSteps = pair.sessionB.photoSteps(3).length
    t.diagnostic(`rework2 switch-after-claim: claimed=${stageAtHook === 'handoff_claimed'} A=${aSteps} B=${bSteps} outcome=${outcomeRow.status}`)
    assert.equal(bSteps, 0, `B must not receive A's photo after claim (A=${aSteps} B=${bSteps} outcome=${outcomeRow.status})`)
    assert.equal(bReads(), 0, 'B events must never be read back')
    await assertReleasedAbort(pair, delivery.delivery_id)
    abortDeliveries.push(delivery.delivery_id)
    const postsBefore = outcomePosts(delivery.delivery_id)
    await fireTurnStopping(activePlugin, pair.agent, 3)
    assert.equal(outcomePosts(delivery.delivery_id), postsBefore, 'duplicate turn-stopping must not report again')
    assert.equal(pair.sessionA.events.length, 4)
    assert.equal(pair.sessionB.events.length, 4)
    const usage = await assertUsageMatchesRows()
    assert.equal(usage.used, 0)
    assert.equal(provider.state.submits, 0)
  }

  // 3. A committed its synthetic photo step, then the host switches to B
  // before the read-back. The verified target object (A) must do the read-back;
  // B must be untouched and A's own evidence yields handed_off/best_effort.
  {
    const pair = makePair('sofa', '追加')
    const bReads = trackBReads(pair.sessionB)
    const { delivery } = await reserveTurn3(pair)
    seedPair(pair)
    const originalAppend = pair.sessionA.append.bind(pair.sessionA)
    let switchedAtAppend = false
    pair.sessionA.append = (type, data, opts) => {
      const record = originalAppend(type, data, opts)
      if (!switchedAtAppend && type === 'assistant/message' && Number(data?.step) > 1) {
        switchedAtAppend = true
        pair.agent.session = pair.sessionB
      }
      return record
    }
    await fireTurnStopping(activePlugin, pair.agent, 3)
    pair.sessionA.append = originalAppend
    assert.equal(switchedAtAppend, true, 'switch must happen after A committed its message, before read-back')
    assert.equal(pair.agent.session, pair.sessionB)
    assert.equal(bReads(), 0, 'B events must never be read back')
    t.diagnostic(`rework2 switch-after-append: switched=${switchedAtAppend} A=${pair.sessionA.photoSteps(3).length} B=${pair.sessionB.photoSteps(3).length}`)
    await assertHandedOffOnA(pair, delivery.delivery_id)
    const postsBefore = outcomePosts(delivery.delivery_id)
    await fireTurnStopping(activePlugin, pair.agent, 3)
    assert.equal(pair.sessionA.photoSteps(3).length, 1)
    assert.equal(pair.sessionB.photoSteps(3).length, 0)
    assert.equal(outcomePosts(delivery.delivery_id), postsBefore, 'duplicate turn-stopping must not report again')
    const usage = await assertUsageMatchesRows()
    assert.equal(usage.used, 1)
    assert.equal(usage.effective_deliveries, 1)
    assert.equal(provider.state.submits, 0)
  }

  // 4. Appended on A then switched before read-back, with the R13 receipt lost.
  // A restart re-reports the recorded A hand-off once from original session
  // evidence; neither session is appended again and usage counts once.
  {
    const pair = makePair('balcony', '回执')
    const bReads = trackBReads(pair.sessionB)
    const { delivery } = await reserveTurn3(pair)
    seedPair(pair)
    const originalAppend = pair.sessionA.append.bind(pair.sessionA)
    let switchedAtAppend = false
    pair.sessionA.append = (type, data, opts) => {
      const record = originalAppend(type, data, opts)
      if (!switchedAtAppend && type === 'assistant/message' && Number(data?.step) > 1) {
        switchedAtAppend = true
        pair.agent.session = pair.sessionB
      }
      return record
    }
    failNextOutcome = true
    await fireTurnStopping(activePlugin, pair.agent, 3)
    pair.sessionA.append = originalAppend
    assert.equal(switchedAtAppend, true)
    assert.equal(failNextOutcome, false, 'the first outcome POST must have been intercepted')
    assert.equal(bReads(), 0)
    assert.equal(pair.sessionA.photoSteps(3).length, 1, 'A appended exactly once')
    assert.equal(pair.sessionA.balanced(), true)
    assert.equal(pair.sessionB.events.length, 4)
    const appended = pair.sessionA.photoSteps(3)[0]
    const dReserved = (await listDeliveries()).find(d => d.delivery_id === delivery.delivery_id)
    assert.equal(dReserved.status, 'reserved')
    const eAfterLost = activePlugin.mounted.shareLedger.findByDeliveryId(delivery.delivery_id)
    assert.equal(eAfterLost.stage, 'handoff_done')
    assert.equal(eAfterLost.outcomeStatus, 'handed_off')
    assert.equal(eAfterLost.outcomeReported, false)
    assert.equal(eAfterLost.evidenceLevel, 'best_effort')
    assert.equal(eAfterLost.messageRef, appended.data.message.id)
    assert.equal(eAfterLost.outcomeEvidence.session_ref, pair.refA)
    assert.equal(eAfterLost.outcomeEvidence.message_ref, appended.data.message.id)
    const handoffObservedAt = eAfterLost.observedAtMs
    assert.ok(Number.isFinite(handoffObservedAt))
    const postsBeforeRestart = outcomePosts(delivery.delivery_id)
    assert.equal(postsBeforeRestart, 1, 'lost outcome POST attempted once')
    const usageBeforeRestart = await assertUsageMatchesRows()
    assert.equal(usageBeforeRestart.used, 2)
    assert.equal(usageBeforeRestart.effective_deliveries, 1)
    assert.equal(usageBeforeRestart.active_reservations, 1)

    activePlugin.mounted.cleanup()
    activePlugin = mount('p2')
    await activePlugin.mounted.shareRecovery
    assert.equal(bReads(), 0, 'restart recovery must not read B')
    assert.equal(pair.sessionA.photoSteps(3).length, 1, 'restart must not append A again')
    assert.equal(pair.sessionB.photoSteps(3).length, 0, 'restart must not append B')
    assert.equal(pair.sessionB.events.length, 4)
    const dRecovered = (await listDeliveries()).find(d => d.delivery_id === delivery.delivery_id)
    assert.equal(dRecovered.status, 'handed_off')
    assert.equal(dRecovered.evidence_level, 'best_effort')
    assert.ok(dRecovered.handed_off_at)
    assert.equal(dRecovered.handed_off_at, new Date(handoffObservedAt).toISOString().replace(/\.\d{3}Z$/u, 'Z'))
    assert.equal(dRecovered.confirmed_at, undefined)
    assert.equal(dRecovered.version_id, photos['回执'].version_id)
    assert.equal(outcomePosts(delivery.delivery_id), postsBeforeRestart + 1)
    const eRecovered = activePlugin.mounted.shareLedger.findByDeliveryId(delivery.delivery_id)
    assert.equal(eRecovered.outcomeReported, true)
    assert.equal(eRecovered.outcomeStatus, 'handed_off')
    assert.equal(eRecovered.evidenceLevel, 'best_effort')
    assert.equal(eRecovered.messageRef, appended.data.message.id)
    assert.equal(eRecovered.outcomeEvidence.session_ref, pair.refA)
    assert.equal(eRecovered.outcomeEvidence.message_ref, appended.data.message.id)
    // Abort records stay released across restart recovery: never resent or rewritten.
    for (const abortedId of abortDeliveries) {
      const abortedRow = (await listDeliveries()).find(d => d.delivery_id === abortedId)
      assert.equal(abortedRow.status, 'released')
      assert.equal(abortedRow.reason, 'session_changed')
      assert.equal(outcomePosts(abortedId), 1)
    }
    const again = await activePlugin.mounted.recoverShares()
    assert.equal(again.reported, 0)
    // Old-key replay returns the original delivery, never reserves again.
    const rowsBeforeReplay = await listDeliveries()
    const usageBeforeReplay = await getUsage()
    const replayBody = {
      version_id: photos['回执'].version_id,
      kind: 'daily',
      session_ref: pair.refA,
    }
    if (eRecovered.expectedContextRevision != null) {
      replayBody.expected_context_revision = eRecovered.expectedContextRevision
    }
    const replayShare = await rawJson('POST', `/v2/albums/${albumId}/deliveries`,
      tokens.host, eRecovered.opKey, replayBody)
    assert.equal(replayShare.status, 201, replayShare.text)
    assert.equal(replayShare.replayed, 'true')
    assert.equal(replayShare.json.data.delivery_id, delivery.delivery_id)
    assert.equal((await listDeliveries()).length, rowsBeforeReplay.length)
    assert.deepEqual(await getUsage(), usageBeforeReplay)
    assert.equal(pair.sessionA.photoSteps(3).length, 1)
    assert.equal(pair.sessionB.photoSteps(3).length, 0)
    assert.equal(provider.state.submits, 0)
  }

  // 5. Normal control without any switch: exactly one balanced append on the
  // original session, hand-off only (no channel confirmation).
  {
    const pair = makePair('desk', '对照')
    const bReads = trackBReads(pair.sessionB)
    const { delivery } = await reserveTurn3(pair)
    seedPair(pair)
    await fireTurnStopping(activePlugin, pair.agent, 3)
    assert.equal(pair.agent.session, pair.sessionA, 'control never switches')
    assert.equal(bReads(), 0)
    await assertHandedOffOnA(pair, delivery.delivery_id)
    const usage = await assertUsageMatchesRows()
    assert.equal(usage.used, 3)
    assert.equal(usage.effective_deliveries, 3)
    assert.equal(usage.active_reservations, 0)
    assert.equal(provider.state.submits, 0)
  }

  // 6. Appended on A then switched to B before read-back, with A's own
  // read-back unavailable: must be unknown from A's evidence, never booked
  // from B's same-turn events and never auto-resent.
  {
    const pair = makePair('bed', '不确定')
    const bReads = trackBReads(pair.sessionB)
    const { delivery } = await reserveTurn3(pair)
    seedPair(pair)
    const originalEventAt = pair.sessionA.eventAt.bind(pair.sessionA)
    pair.sessionA.eventAt = (seq) => {
      const ev = originalEventAt(seq)
      if (ev && ev.type === 'assistant/message' && ev.data?.step > 1) return null
      return ev
    }
    const originalAppend = pair.sessionA.append.bind(pair.sessionA)
    let switchedAtAppend = false
    pair.sessionA.append = (type, data, opts) => {
      const record = originalAppend(type, data, opts)
      if (!switchedAtAppend && type === 'assistant/message' && Number(data?.step) > 1) {
        switchedAtAppend = true
        pair.agent.session = pair.sessionB
      }
      return record
    }
    await fireTurnStopping(activePlugin, pair.agent, 3)
    pair.sessionA.eventAt = originalEventAt
    pair.sessionA.append = originalAppend
    assert.equal(switchedAtAppend, true)
    assert.equal(pair.agent.session, pair.sessionB)
    assert.equal(bReads(), 0, 'B events must never be read back')
    assert.equal(pair.sessionA.photoSteps(3).length, 1, 'A appended exactly once')
    assert.equal(pair.sessionA.balanced(), true)
    assert.equal(pair.sessionB.photoSteps(3).length, 0, 'B must have no synthetic append')
    assert.equal(pair.sessionB.events.length, 4)
    const row = (await listDeliveries()).find(d => d.delivery_id === delivery.delivery_id)
    assert.equal(row.status, 'unknown')
    assert.notEqual(row.status, 'confirmed')
    assert.notEqual(row.status, 'handed_off')
    assert.equal(row.evidence_level, undefined)
    assert.equal(row.handed_off_at, undefined)
    assert.equal(row.confirmed_at, undefined)
    assert.equal(row.reason, 'handoff_unverified')
    const entry = activePlugin.mounted.shareLedger.findByDeliveryId(delivery.delivery_id)
    assert.equal(entry.stage, 'handoff_unknown')
    assert.equal(entry.outcomeStatus, 'unknown')
    assert.equal(entry.outcomeReported, true)
    assert.equal(entry.evidenceLevel, undefined)
    assert.equal(entry.outcomeEvidence.reason, 'handoff_unverified')
    assert.equal(entry.outcomeEvidence.session_ref, pair.refA)
    assert.equal(entry.outcomeEvidence.message_ref, undefined)
    assert.equal(outcomePosts(delivery.delivery_id), 1)
    assert.equal(await historyFor(pair), 'unknown')
    const again = await activePlugin.mounted.recoverShares()
    assert.equal(again.reported, 0)
    assert.equal(pair.sessionA.photoSteps(3).length, 1)
    assert.equal(pair.sessionB.photoSteps(3).length, 0)
    assert.equal(outcomePosts(delivery.delivery_id), 1)
    const usage = await assertUsageMatchesRows()
    assert.equal(usage.effective_deliveries, 3)
    assert.equal(usage.active_reservations, 1)
    assert.equal(usage.used, 4)
    assert.equal(provider.state.submits, 0)
  }

  activePlugin.mounted.cleanup()
})
