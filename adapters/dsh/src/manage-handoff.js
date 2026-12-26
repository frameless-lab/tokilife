/**
 * FIX-01C stage 3: server-side management handoff worker.
 *
 * The DSH host process (never the browser) polls the installation-authenticated
 * local management service for two kinds of handoff tasks:
 *   - host_check:   call Core R01 GET /v2/me with the host credential and
 *                   return this host's binding state.
 *   - proof_create: call Core R05 POST /v2/me/binding-proofs with intent=link
 *                   and the fixed target_space_id, returning the one-shot proof
 *                   to the management service over the same signed local
 *                   server-to-server channel.
 *
 * Proof material and credentials never enter logs, browser responses or model
 * output. Only the management service receives the proof, and it never
 * persists it.
 */
import { createHash, createHmac, randomBytes } from 'node:crypto'
import { localFetch } from './local-fetch.js'

function normalizeOrigin(raw) {
  if (typeof raw !== 'string' || !raw.trim()) return ''
  try {
    const u = new URL(raw.trim())
    if (u.protocol !== 'http:' || u.username || u.password || u.search || u.hash) return ''
    if (u.pathname !== '/') return ''
    const host = u.hostname.toLowerCase()
    if (!['localhost', '127.0.0.1', '::1', '[::1]'].includes(host) || !u.port) return ''
    return 'http://' + u.host.toLowerCase()
  } catch {
    return ''
  }
}

function sanitizeCode(raw) {
  const value = String(raw || '').trim().toLowerCase()
  if (!value) return ''
  return value.replace(/[^a-z0-9_]+/gu, '_').slice(0, 64)
}

function parseScopes(raw) {
  if (Array.isArray(raw)) return raw.filter(s => typeof s === 'string')
  if (typeof raw === 'string') {
    try {
      const parsed = JSON.parse(raw)
      if (Array.isArray(parsed)) return parsed.filter(s => typeof s === 'string')
    } catch {}
  }
  return []
}

export function signManageRequest(secret, method, path, body, nowMs = Date.now()) {
  const timestamp = String(Math.floor(nowMs / 1000))
  const nonce = randomBytes(16).toString('hex')
  const digest = createHash('sha256').update(body).digest('hex')
  const canonical = [method, path, timestamp, nonce, digest].join('\n')
  const signature = createHmac('sha256', secret).update(canonical).digest('hex')
  return {
    'x-tokilife-instance': '',
    'x-tokilife-timestamp': timestamp,
    'x-tokilife-nonce': nonce,
    'x-tokilife-signature': signature,
  }
}

function signedHeaders(manage, method, path, body, nowMs) {
  const headers = signManageRequest(manage.instanceSecret, method, path, body, nowMs)
  headers['x-tokilife-instance'] = manage.instanceId
  return headers
}

function parseErrorCode(data) {
  return sanitizeCode(data && data.error && data.error.code)
}

function safeTaskID(task) {
  if (!task || typeof task.task_id !== 'string') return ''
  const id = task.task_id.trim()
  return /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/u.test(id) ? id : ''
}

const VALID_HANDOFF_KINDS = new Set([
  'host_check',
  'proof_create',
  'sessions_snapshot',
  'session_binding_mutate',
])

export const DEFAULT_SESSIONS_SNAPSHOT_LIMIT = 5
export const MAX_SESSIONS_SNAPSHOT_LIMIT = 20

function mismatchResult(task, code = 'handoff_mismatch') {
  const out = { task_id: safeTaskID(task), ok: false, code }
  if (task && VALID_HANDOFF_KINDS.has(task.kind)) out.kind = task.kind
  return out
}

function normalizeSnapshotLimit(raw) {
  if (raw === undefined || raw === null || raw === '') return { ok: true, limit: DEFAULT_SESSIONS_SNAPSHOT_LIMIT }
  const n = typeof raw === 'number' ? raw : (typeof raw === 'string' && /^\d+$/u.test(raw.trim()) ? Number(raw.trim()) : NaN)
  if (!Number.isSafeInteger(n) || n < 1) return { ok: false, code: 'invalid_limit' }
  return { ok: true, limit: Math.min(n, MAX_SESSIONS_SNAPSHOT_LIMIT) }
}

/**
 * Execute one handoff task against Core using the host credential (or against
 * the local DSH session/binding providers for sessions_snapshot /
 * session_binding_mutate).
 * Returns a sanitized result payload or null when the task is unusable.
 */
export async function executeHandoffTask(task, options) {
  const opts = options || {}
  const manage = opts.manage || {}
  const fetchImpl = opts.fetchImpl || localFetch
  const timeoutMs = Number.isFinite(Number(opts.timeoutMs)) ? Number(opts.timeoutMs) : 8000
  if (!task || typeof task !== 'object') return null
  if (!VALID_HANDOFF_KINDS.has(task.kind)) return null
  const taskId = safeTaskID(task)
  if (!taskId) return null
  if (!manage.instanceId || !manage.spaceId || !manage.serviceUrl) return mismatchResult(task)
  if (task.instance_id !== manage.instanceId) return mismatchResult(task)
  const pluginCore = normalizeOrigin(opts.coreBaseUrl)
  const manageCore = normalizeOrigin(manage.coreBaseUrl)
  const taskCore = normalizeOrigin(task.core_base_url)
  if (!pluginCore || !manageCore || pluginCore !== manageCore || taskCore !== manageCore) {
    return mismatchResult(task)
  }
  if (task.space_id !== manage.spaceId) return mismatchResult(task)

  if (task.kind === 'sessions_snapshot') {
    const lim = normalizeSnapshotLimit(task.limit)
    if (!lim.ok) {
      return { task_id: taskId, kind: 'sessions_snapshot', ok: false, code: lim.code }
    }
    if (typeof opts.sessionsSnapshot !== 'function') {
      return { task_id: taskId, kind: 'sessions_snapshot', ok: false, code: 'sessions_unavailable' }
    }
    const currentSessionId = typeof task.current_session_id === 'string' ? task.current_session_id.trim() : ''
    const res = await opts.sessionsSnapshot({ limit: lim.limit, currentSessionId })
    if (!res || res.ok !== true) {
      return {
        task_id: taskId,
        kind: 'sessions_snapshot',
        ok: false,
        code: sanitizeCode(res?.code) || 'sessions_unavailable',
      }
    }
    return {
      task_id: taskId,
      kind: 'sessions_snapshot',
      ok: true,
      current_session_known: res.current_session_known === true,
      limit: lim.limit,
      total: Number.isFinite(Number(res.total)) ? Number(res.total) : (Array.isArray(res.sessions) ? res.sessions.length : 0),
      has_more: res.has_more === true,
      sessions: Array.isArray(res.sessions) ? res.sessions : [],
      bindings: Array.isArray(res.bindings) ? res.bindings : [],
    }
  }

  if (task.kind === 'session_binding_mutate') {
    if (typeof opts.sessionBindingMutate !== 'function') {
      return { task_id: taskId, kind: 'session_binding_mutate', ok: false, code: 'bindings_unavailable' }
    }
    const action = typeof task.action === 'string' ? task.action.trim().toLowerCase() : ''
    if (action !== 'bind' && action !== 'rebind' && action !== 'unbind') {
      return { task_id: taskId, kind: 'session_binding_mutate', ok: false, code: 'invalid_argument' }
    }
    const res = await opts.sessionBindingMutate({
      action,
      session_id: typeof task.session_id === 'string' ? task.session_id.trim() : '',
      album_id: typeof task.album_id === 'string' ? task.album_id.trim() : '',
      binding_id: typeof task.binding_id === 'string' ? task.binding_id.trim() : '',
      binding_revision: task.binding_revision,
      from_album_id: typeof task.from_album_id === 'string' ? task.from_album_id.trim() : '',
    })
    if (!res || res.ok !== true) {
      return {
        task_id: taskId,
        kind: 'session_binding_mutate',
        ok: false,
        ...(Number.isInteger(res?.status) ? { status: res.status } : {}),
        code: sanitizeCode(res?.code) || 'binding_mutate_failed',
      }
    }
    return {
      task_id: taskId,
      kind: 'session_binding_mutate',
      ok: true,
      ...(res.binding ? { session_binding: res.binding } : {}),
    }
  }

  const hostToken = typeof opts.hostToken === 'string' ? opts.hostToken.trim() : ''
  if (!hostToken) {
    return { task_id: taskId, kind: task.kind, ok: false, code: 'no_credential' }
  }
  const core = manageCore.replace(/\/+$/u, '')

  if (task.kind === 'host_check') {
    let res
    try {
      res = await fetchImpl(core + '/v2/me', {
        method: 'GET',
        headers: { accept: 'application/json', authorization: 'Bearer ' + hostToken },
        signal: AbortSignal.timeout(timeoutMs),
        redirect: 'error',
      })
    } catch {
      return { task_id: taskId, kind: 'host_check', ok: false, code: 'core_unavailable' }
    }
    const data = await res.json().catch(() => ({}))
    if (res.status === 200 && data && data.data && data.data.identity && data.data.identity.type === 'host') {
      const identity = data.data.identity
      const albums = Array.isArray(data.data.characters) ? data.data.characters.map(item => ({
        album_id: typeof item?.album_id === 'string' ? item.album_id : '',
        character_id: typeof item?.character_id === 'string' ? item.character_id : '',
        display_name: typeof item?.display_name === 'string' ? item.display_name : '',
        scopes: parseScopes(item?.scopes),
        is_default: item?.is_default === true,
      })).filter(item => item.album_id) : []
      const revision = Number.isFinite(Number(identity.revision)) ? Number(identity.revision) : 0
      return {
        task_id: taskId,
        kind: 'host_check',
        ok: true,
        state: 'bound',
        binding: {
          binding_id: typeof identity.binding_id === 'string' ? identity.binding_id : '',
          host_label: typeof identity.host_label === 'string' ? identity.host_label : '',
          status: typeof identity.status === 'string' ? identity.status : '',
          revision,
          albums,
        },
      }
    }
    const code = parseErrorCode(data)
    if (res.status === 403 && code === 'binding_required') {
      return { task_id: taskId, kind: 'host_check', ok: true, state: 'unbound' }
    }
    if (res.status >= 500) {
      return { task_id: taskId, kind: 'host_check', ok: false, status: res.status, code: 'core_unavailable' }
    }
    return { task_id: taskId, kind: 'host_check', ok: false, status: res.status, code: code || 'host_check_rejected' }
  }

  // proof_create
  if (task.target_space_id !== manage.spaceId) return mismatchResult(task)
  const key = typeof task.idempotency_key === 'string' ? task.idempotency_key.trim() : ''
  if (!key || key.length > 200) {
    return { task_id: taskId, kind: 'proof_create', ok: false, code: 'invalid_handoff_task' }
  }
  const body = JSON.stringify({ intent: 'link', target_space_id: manage.spaceId })
  const headers = {
    'content-type': 'application/json',
    accept: 'application/json',
    authorization: 'Bearer ' + hostToken,
    'idempotency-key': key,
  }
  let res = null
  let lastError = false
  for (let attempt = 0; attempt < 2; attempt += 1) {
    try {
      res = await fetchImpl(core + '/v2/me/binding-proofs', {
        method: 'POST',
        headers,
        body,
        signal: AbortSignal.timeout(timeoutMs),
        redirect: 'error',
      })
      lastError = false
      break
    } catch {
      lastError = true
      res = null
      if (opts.sleep && attempt === 0) {
        try { await opts.sleep(150) } catch {}
      }
    }
  }
  if (lastError || !res) {
    return { task_id: taskId, kind: 'proof_create', ok: false, code: 'core_unavailable' }
  }
  const data = await res.json().catch(() => ({}))
  if (res.status === 201 && data && data.data && typeof data.data.proof === 'string' && data.data.proof.trim()) {
    return {
      task_id: taskId,
      kind: 'proof_create',
      ok: true,
      proof: data.data.proof,
      binding_id: typeof data.data.binding_id === 'string' ? data.data.binding_id : '',
      expires_at: typeof data.data.expires_at === 'string' ? data.data.expires_at : '',
    }
  }
  if (res.status === 201) {
    // Same-key replay from Core returns proof:null; the original proof cannot be
    // recovered, so the user must re-confirm with a new key.
    return {
      task_id: taskId,
      kind: 'proof_create',
      ok: false,
      code: 'proof_unavailable',
      binding_id: typeof data?.data?.binding_id === 'string' ? data.data.binding_id : '',
    }
  }
  const code = parseErrorCode(data)
  if (res.status >= 500 || res.status === 408 || res.status === 429) {
    return { task_id: taskId, kind: 'proof_create', ok: false, status: res.status, code: 'core_unavailable' }
  }
  return { task_id: taskId, kind: 'proof_create', ok: false, status: res.status, code: code || 'r05_rejected' }
}

/**
 * Start the long-poll handoff worker. Safe to call when the plugin was mounted
 * without a manage installation; that returns an inert handle.
 */
export function startManageHandoffWorker(options) {
  const opts = options || {}
  const manage = opts.manage || {}
  const fetchImpl = opts.fetchImpl || localFetch
  const logWarn = typeof opts.logWarn === 'function' ? opts.logWarn : () => {}
  const currentHostToken = () => (typeof opts.hostToken === 'function' ? opts.hostToken() : opts.hostToken)
  const pollWaitMs = Number.isFinite(Number(opts.pollWaitMs)) ? Number(opts.pollWaitMs) : 6000
  const pluginCore = normalizeOrigin(opts.coreBaseUrl)
  const manageCore = normalizeOrigin(manage.coreBaseUrl)
  const configured = Boolean(manage.serviceUrl && manage.instanceId && manage.instanceSecret &&
    manage.spaceId && pluginCore && manageCore && pluginCore === manageCore)
  if (!configured) {
    return { enabled: false, stop() {}, done: Promise.resolve() }
  }
  let stopped = false
  let wakeSleep = null
  const abort = new AbortController()
  const sleep = (ms) => new Promise((resolve) => {
    if (stopped) { resolve(); return }
    const timer = setTimeout(() => { wakeSleep = null; resolve() }, ms)
    if (typeof timer.unref === 'function') timer.unref()
    wakeSleep = () => { clearTimeout(timer); wakeSleep = null; resolve() }
  })
  const stop = () => {
    if (stopped) return
    stopped = true
    abort.abort()
    if (wakeSleep) wakeSleep()
  }
  const deliverResult = async (result) => {
    if (!result || !result.task_id || !VALID_HANDOFF_KINDS.has(result.kind)) return false
    const body = JSON.stringify(result)
    for (let attempt = 0; attempt < 4 && !stopped; attempt += 1) {
      try {
        const headers = signedHeaders(manage, 'POST', '/internal/manage/host-handoff/result', body)
        headers['content-type'] = 'application/json'
        const res = await fetchImpl(new URL('/internal/manage/host-handoff/result', manage.serviceUrl), {
          method: 'POST',
          headers,
          body,
          signal: AbortSignal.timeout(15000),
          redirect: 'error',
        })
        if (res.status >= 200 && res.status < 300) {
          await res.text().catch(() => '')
          return true
        }
        await res.text().catch(() => '')
        if (res.status >= 400 && res.status < 500) return false
      } catch {}
      if (attempt < 3 && !stopped) await sleep(300)
    }
    return false
  }
  const loop = async () => {
    while (!stopped) {
      try {
        const body = JSON.stringify({
          wait_ms: pollWaitMs,
          core_base_url: manage.coreBaseUrl,
          space_id: manage.spaceId,
        })
        const headers = signedHeaders(manage, 'POST', '/internal/manage/host-handoff/poll', body)
        headers['content-type'] = 'application/json'
        const res = await fetchImpl(new URL('/internal/manage/host-handoff/poll', manage.serviceUrl), {
          method: 'POST',
          headers,
          body,
          signal: AbortSignal.timeout(pollWaitMs + 4000),
          redirect: 'error',
        })
        if (res.status === 404) {
          await res.text().catch(() => '')
          await sleep(30000)
          continue
        }
        if (res.status === 401 || res.status === 403) {
          await res.text().catch(() => '')
          logWarn('manage handoff poll rejected: installation authorization not valid')
          await sleep(10000)
          continue
        }
        if (!res.ok) {
          await res.text().catch(() => '')
          await sleep(2000)
          continue
        }
        const data = await res.json().catch(() => ({}))
        const task = data && data.task
        if (!task) continue
        let result = null
        try {
          result = await executeHandoffTask(task, {
            manage,
            coreBaseUrl: opts.coreBaseUrl,
            hostToken: currentHostToken(),
            sessionsSnapshot: opts.sessionsSnapshot,
            sessionBindingMutate: opts.sessionBindingMutate,
            fetchImpl,
            timeoutMs: opts.coreTimeoutMs,
            sleep,
          })
        } catch {
          result = { task_id: safeTaskID(task), kind: task.kind, ok: false, code: 'handoff_failed' }
        }
        if (result) {
          const ok = await deliverResult(result)
          if (!ok && !stopped) logWarn('manage handoff result was not accepted by local management service')
        }
      } catch {
        if (stopped) break
        await sleep(1000)
      }
    }
  }
  const done = loop().catch(() => {})
  return { enabled: true, stop, done }
}