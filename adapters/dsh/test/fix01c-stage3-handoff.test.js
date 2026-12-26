// FIX-01C stage 3: DSH server-side handoff worker tests.
import assert from 'node:assert/strict'
import { createHash, createHmac } from 'node:crypto'
import test from 'node:test'
import { executeHandoffTask, signManageRequest, startManageHandoffWorker } from '../src/manage-handoff.js'

const manage = {
  serviceUrl: 'http://127.0.0.1:18990',
  instanceId: 'inst-stage3',
  instanceSecret: 'a'.repeat(64),
  spaceId: 'space-local',
  coreBaseUrl: 'http://127.0.0.1:18991',
}
const coreBaseUrl = 'http://127.0.0.1:18991'
const hostToken = 'host-secret-token'

function jsonResponse(status, data) {
  return new Response(JSON.stringify(data), { status, headers: { 'Content-Type': 'application/json' } })
}

function verifySignedHeaders(headers, method, path, body, secret) {
  const h = {}
  for (const [k, v] of Object.entries(headers || {})) h[k.toLowerCase()] = v
  assert.equal(h['x-tokilife-instance'], manage.instanceId)
  const digest = createHash('sha256').update(body).digest('hex')
  const canonical = [method, path, h['x-tokilife-timestamp'], h['x-tokilife-nonce'], digest].join('\n')
  const want = createHmac('sha256', secret).update(canonical).digest('hex')
  assert.equal(h['x-tokilife-signature'], want)
  assert.ok(/^[0-9a-f]{32}$/u.test(h['x-tokilife-nonce']))
}

test('stage3 handoff: host_check unbound and bound results use host credential only', async () => {
  const calls = []
  const fetchImpl = async (url, opts) => {
    calls.push({ url: String(url), opts })
    if (String(url) === coreBaseUrl + '/v2/me') {
      return jsonResponse(403, { error: { code: 'binding_required' } })
    }
    return jsonResponse(404, { error: { code: 'not_found' } })
  }
  const task = { task_id: 'task-1', kind: 'host_check', instance_id: manage.instanceId, core_base_url: coreBaseUrl, space_id: manage.spaceId }
  const unbound = await executeHandoffTask(task, { manage, coreBaseUrl, hostToken, fetchImpl })
  assert.equal(unbound.ok, true)
  assert.equal(unbound.state, 'unbound')
  assert.equal(calls.length, 1)
  assert.equal(calls[0].opts.headers.authorization, 'Bearer ' + hostToken)
  assert.equal(calls[0].opts.method, 'GET')

  const boundFetch = async () => jsonResponse(200, {
    data: {
      identity: { type: 'host', binding_id: 'b'.repeat(33), host_label: 'dsh-a', status: 'active', revision: 3 },
      characters: [{ album_id: 'a1', character_id: 'c1', display_name: '角色', scopes: '["read"]', is_default: true }],
    },
  })
  const bound = await executeHandoffTask(task, { manage, coreBaseUrl, hostToken, fetchImpl: boundFetch })
  assert.equal(bound.ok, true)
  assert.equal(bound.state, 'bound')
  assert.equal(bound.binding.binding_id, 'b'.repeat(33))
  assert.equal(bound.binding.revision, 3)
  assert.deepEqual(bound.binding.albums[0].scopes, ['read'])
  assert.equal(bound.binding.albums[0].is_default, true)
  assert.equal(JSON.stringify(bound).includes(hostToken), false)
})

test('stage3 handoff: proof_create uses fixed intent=link, target space and task idempotency key', async () => {
  const calls = []
  const fetchImpl = async (url, opts) => {
    calls.push({ url: String(url), opts })
    return jsonResponse(201, { data: { proof: 'proof-secret-value', binding_id: 'b' + '1'.repeat(32), expires_at: '2026-12-18T12:00:00Z' } })
  }
  const task = {
    task_id: 'task-2', kind: 'proof_create', instance_id: manage.instanceId, core_base_url: coreBaseUrl,
    space_id: manage.spaceId, target_space_id: manage.spaceId, album_id: 'a1', idempotency_key: 'manage-authz-proof-xyz',
  }
  const out = await executeHandoffTask(task, { manage, coreBaseUrl, hostToken, fetchImpl })
  assert.equal(out.ok, true)
  assert.equal(out.proof, 'proof-secret-value')
  assert.equal(out.binding_id, 'b' + '1'.repeat(32))
  assert.equal(calls.length, 1)
  assert.equal(calls[0].url, coreBaseUrl + '/v2/me/binding-proofs')
  assert.equal(calls[0].opts.method, 'POST')
  assert.equal(calls[0].opts.headers.authorization, 'Bearer ' + hostToken)
  assert.equal(calls[0].opts.headers['idempotency-key'], 'manage-authz-proof-xyz')
  assert.deepEqual(JSON.parse(calls[0].opts.body), { intent: 'link', target_space_id: manage.spaceId })
})

test('stage3 handoff: R05 same-key replay proof:null becomes proof_unavailable without proof field', async () => {
  const fetchImpl = async () => jsonResponse(201, { data: { binding_id: 'b' + '2'.repeat(32), proof: null } })
  const task = {
    task_id: 'task-3', kind: 'proof_create', instance_id: manage.instanceId, core_base_url: coreBaseUrl,
    space_id: manage.spaceId, target_space_id: manage.spaceId, idempotency_key: 'manage-authz-proof-replay',
  }
  const out = await executeHandoffTask(task, { manage, coreBaseUrl, hostToken, fetchImpl })
  assert.equal(out.ok, false)
  assert.equal(out.code, 'proof_unavailable')
  assert.equal('proof' in out, false)
  assert.equal('binding_id' in out, true)
})

test('stage3 handoff: mismatched instance/core/space/target never calls Core', async () => {
  let calls = 0
  const fetchImpl = async () => { calls += 1; return jsonResponse(500, {}) }
  const base = { task_id: 'task-m', kind: 'proof_create', instance_id: manage.instanceId, core_base_url: coreBaseUrl, space_id: manage.spaceId, target_space_id: manage.spaceId, idempotency_key: 'k-1' }
  const cases = [
    { ...base, instance_id: 'inst-other' },
    { ...base, core_base_url: 'http://127.0.0.1:19999' },
    { ...base, space_id: 'space-other' },
    { ...base, target_space_id: 'space-other' },
  ]
  for (const task of cases) {
    const out = await executeHandoffTask(task, { manage, coreBaseUrl, hostToken, fetchImpl })
    assert.equal(out.ok, false)
    assert.equal(out.code, 'handoff_mismatch')
  }
  assert.equal(calls, 0)
  const noCred = await executeHandoffTask(base, { manage, coreBaseUrl, hostToken: '', fetchImpl })
  assert.equal(noCred.code, 'no_credential')
  assert.equal(calls, 0)
  // plugin Core mismatch against installed coreBaseUrl also blocks
  const mismatchCore = await executeHandoffTask(base, { manage, coreBaseUrl: 'http://127.0.0.1:19999', hostToken, fetchImpl })
  assert.equal(mismatchCore.code, 'handoff_mismatch')
  assert.equal(calls, 0)
})

test('stage3 handoff: R05 network error retries the same key then reports core_unavailable', async () => {
  const keys = []
  const fetchImpl = async (url, opts) => {
    keys.push(opts.headers['idempotency-key'])
    throw new Error('connect ECONNREFUSED')
  }
  const task = { task_id: 'task-n', kind: 'proof_create', instance_id: manage.instanceId, core_base_url: coreBaseUrl, space_id: manage.spaceId, target_space_id: manage.spaceId, idempotency_key: 'manage-authz-proof-same' }
  const out = await executeHandoffTask(task, { manage, coreBaseUrl, hostToken, fetchImpl, sleep: async () => {} })
  assert.equal(out.ok, false)
  assert.equal(out.code, 'core_unavailable')
  assert.deepEqual(keys, ['manage-authz-proof-same', 'manage-authz-proof-same'])
})

test('stage3 handoff: worker signs poll/result, carries proof only in result body, never logs proof or token', async () => {
  const pollBodies = []
  const resultBodies = []
  const logs = []
  let pollCount = 0
  let coreCalls = 0
  let releasePoll = null
  const fetchImpl = async (url, opts) => {
    const u = String(url)
    if (u === manage.serviceUrl + '/internal/manage/host-handoff/poll') {
      pollCount += 1
      verifySignedHeaders(opts.headers, 'POST', '/internal/manage/host-handoff/poll', opts.body, manage.instanceSecret)
      pollBodies.push(JSON.parse(opts.body))
      if (pollCount === 1) {
        return jsonResponse(200, {
          task: {
            task_id: 'task-worker-1', kind: 'proof_create', instance_id: manage.instanceId,
            core_base_url: coreBaseUrl, space_id: manage.spaceId, target_space_id: manage.spaceId,
            album_id: 'a1', idempotency_key: 'manage-authz-proof-worker',
          },
        })
      }
      return new Promise((resolve) => {
        const finish = () => { releasePoll = null; resolve(jsonResponse(200, { task: null })) }
        releasePoll = finish
        if (opts.signal && typeof opts.signal.addEventListener === 'function') {
          if (opts.signal.aborted) finish()
          else opts.signal.addEventListener('abort', finish, { once: true })
        }
      })
    }
    if (u === manage.serviceUrl + '/internal/manage/host-handoff/result') {
      verifySignedHeaders(opts.headers, 'POST', '/internal/manage/host-handoff/result', opts.body, manage.instanceSecret)
      const body = JSON.parse(opts.body)
      resultBodies.push(body)
      return jsonResponse(200, { accepted: true })
    }
    if (u === coreBaseUrl + '/v2/me/binding-proofs') {
      coreCalls += 1
      assert.equal(opts.headers.authorization, 'Bearer ' + hostToken)
      return jsonResponse(201, { data: { proof: 'worker-proof-secret-value', binding_id: 'b' + '3'.repeat(32), expires_at: '2026-12-18T12:30:00Z' } })
    }
    throw new Error('unexpected fetch ' + u)
  }
  const worker = startManageHandoffWorker({
    manage, coreBaseUrl, hostToken: () => hostToken, fetchImpl,
    logWarn: (msg) => logs.push(String(msg)), pollWaitMs: 20,
  })
  assert.equal(worker.enabled, true)
  // Wait until result delivered and second poll started.
  for (let i = 0; i < 100 && resultBodies.length === 0; i += 1) {
    await new Promise(r => setTimeout(r, 10))
  }
  assert.equal(coreCalls, 1)
  assert.equal(resultBodies.length, 1)
  assert.equal(resultBodies[0].ok, true)
  assert.equal(resultBodies[0].proof, 'worker-proof-secret-value')
  assert.equal(pollBodies[0].core_base_url, coreBaseUrl)
  assert.equal(pollBodies[0].space_id, manage.spaceId)
  worker.stop()
  if (releasePoll) releasePoll(jsonResponse(200, { task: null }))
  await worker.done
  for (const msg of logs) {
    assert.equal(msg.includes('worker-proof-secret-value'), false)
    assert.equal(msg.includes(hostToken), false)
    assert.equal(msg.includes(manage.instanceSecret), false)
  }
  // The result signature is over the body including proof, but the proof is
  // never in poll traffic or logs.
  assert.equal(JSON.stringify(pollBodies).includes('worker-proof-secret-value'), false)
})

test('stage3 handoff: worker disabled for missing config or core mismatch and stops cleanly on 404 poll', async () => {
  let calls = 0
  const fetchImpl = async () => { calls += 1; return jsonResponse(404, { error: { code: 'not_found' } }) }
  const disabled = startManageHandoffWorker({ manage: { ...manage, serviceUrl: '' }, coreBaseUrl, hostToken, fetchImpl })
  assert.equal(disabled.enabled, false)
  const mismatch = startManageHandoffWorker({ manage, coreBaseUrl: 'http://127.0.0.1:19999', hostToken, fetchImpl })
  assert.equal(mismatch.enabled, false)
  assert.equal(calls, 0)
  const logs = []
  const worker = startManageHandoffWorker({ manage, coreBaseUrl, hostToken, fetchImpl, pollWaitMs: 10, logWarn: m => logs.push(m) })
  await new Promise(r => setTimeout(r, 30))
  assert.ok(calls >= 1)
  worker.stop()
  await worker.done
  assert.equal(logs.length, 0)
  assert.ok(calls <= 2, '404 poll must back off instead of tight looping: ' + calls)
})

test('stage3 handoff: signManageRequest canonical signature matches management verification', () => {
  const body = '{"a":1}'
  const headers = signManageRequest(manage.instanceSecret, 'POST', '/internal/manage/host-handoff/poll', body, 1700000000000)
  headers['x-tokilife-instance'] = manage.instanceId
  verifySignedHeaders(headers, 'POST', '/internal/manage/host-handoff/poll', body, manage.instanceSecret)
  assert.equal(headers['x-tokilife-timestamp'], '1700000000')
})