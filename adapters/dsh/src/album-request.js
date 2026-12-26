/**
 * album_request_image model-tool adapter for V1.2 R14/R15.
 *
 * The model may only ask for the missing gap: optional character_id, purpose,
 * scene and outfit plus the visual intent of the wished-for photo. The host
 * injects the verified V2 host token, resolves the authorized album from
 * GET /v2/me, maps natural terms to the structured R14 `must` conditions,
 * derives a stable idempotency (request) key for the gap, hides internal task
 * ids behind short session-scoped task refs and recovers the current state
 * through R15 when a response was lost or the host restarted.
 *
 * The tool is never called implicitly: the model must invoke it explicitly,
 * and never auto-replenishes on its own. It never sends photos.
 */

import { createHash } from 'node:crypto'
import { localFetch } from './local-fetch.js'
import fs from 'node:fs'
import path from 'node:path'

export const ALBUM_REQUEST_PARAM_KEYS = Object.freeze([
  'character_id', 'purpose', 'scene', 'outfit', 'visual_intent',
])

const IDENTIFIER_RE = /^[a-z0-9][a-z0-9_-]{0,63}$/iu

const SCENE_ALIASES = new Map([
  ['卧室', 'bed'], ['bedroom', 'bed'], ['bed', 'bed'],
  ['厨房', 'kitchen'], ['kitchen', 'kitchen'],
  ['客厅', 'sofa'], ['沙发', 'sofa'], ['sofa', 'sofa'], ['living room', 'sofa'],
  ['阳台', 'balcony'], ['窗边', 'balcony'], ['balcony', 'balcony'],
  ['书桌', 'desk'], ['书房', 'desk'], ['desk', 'desk'],
  ['玄关', 'entry'], ['门口', 'entry'], ['entry', 'entry'],
  ['游戏', 'gaming'], ['gaming', 'gaming'],
  ['家务', 'chores'], ['chores', 'chores'],
])

const CONTROL_CHARS_RE = /[\u0000-\u001f\u007f]/u
const URL_RE = /(https?:\/\/|www\.|ftp:\/\/|file:\/\/)/iu
const CREDENTIAL_RE = /(bearer\s+[a-z0-9._~+/=-]+|authorization\s*:|api[_-]?key\s*[:=]|token\s*[:=]|password\s*[:=]|secret\s*[:=]|credential)/iu
const SERVER_INSTRUCTION_RE = /(ignore\s+(all\s+|any\s+)?(previous|above|prior)|system\s*prompt|developer\s*:|system\s*:|<\s*\/?\s*system|忽略(以上|之前|前面)|绕过(限制|规则)|系统提示词|系统指令|开发者指令)/iu
const INTENT_MAX = 1000

export const ALBUM_REQUEST_NON_RETRYABLE_HINT = '本轮内请立即停止再次调用 album_request_image，直接用自然语言如实告知用户原因；严禁同轮重试或改调宿主通用生图/改图工具（如 generate_image、create_image、text_to_image 等非 TokiLife 工具）或本地磁盘搜索工具兜底。该不可重试限制仅约束当前这一轮对话，进入后续新一轮对话时若用户再次提出需求或已在控制台完成配置/权限/锚图调整，不要因历史失败而放弃，应正常重新发起一次 album_request_image 核验最新状态。'
export const ALBUM_REQUEST_QUEUED_GUIDANCE = '异步补图已受理并在后台排队生成中：本轮必须立即停止一切工具调用，直接用自然语言回复用户（如告知正在拍、稍后发图）。严禁调用任何终端、Shell、命令执行或脚本工具（如 sleep、Start-Sleep、timeout）等待出图，也严禁在本轮内循环调用 album_search 或 album_request_image 轮询结果。'

export function requestToolError(code, nextAction = 'clarify', retryable = false, extra = {}) {
  const isRetryable = Boolean(retryable)
  return {
    ok: false,
    error: {
      code: String(code || 'service_unavailable'),
      retryable: isRetryable,
      next_action: nextAction,
      ...(extra.retry_at ? { retry_at: extra.retry_at } : {}),
      ...(!isRetryable ? { message: ALBUM_REQUEST_NON_RETRYABLE_HINT } : {}),
    },
  }
}

function nonEmptyString(value) {
  return typeof value === 'string' && value.trim() ? value.trim() : ''
}

export function validateAlbumRequestArgs(raw) {
  if (raw == null) raw = {}
  if (typeof raw !== 'object' || Array.isArray(raw)) {
    return { ok: false, payload: requestToolError('invalid_argument', 'clarify') }
  }
  for (const key of Object.keys(raw)) {
    if (!ALBUM_REQUEST_PARAM_KEYS.includes(key)) {
      return { ok: false, payload: requestToolError('invalid_argument', 'clarify') }
    }
  }
  const args = {}
  const stringField = (key, max = 128) => {
    if (!(key in raw) || raw[key] == null) return null
    if (typeof raw[key] !== 'string') return { error: true }
    const val = raw[key].trim()
    if (!val || val.length > max || CONTROL_CHARS_RE.test(val)) return { error: true }
    return val
  }
  for (const key of ['character_id', 'scene', 'outfit']) {
    const val = stringField(key)
    if (val && val.error) return { ok: false, payload: requestToolError('invalid_argument', 'clarify') }
    if (val && key === 'scene' && !SCENE_ALIASES.has(val.toLowerCase()) && !IDENTIFIER_RE.test(val)) {
      return { ok: false, payload: requestToolError('invalid_argument', 'clarify') }
    }
    if (val && key === 'outfit' && !IDENTIFIER_RE.test(val)) {
      return { ok: false, payload: requestToolError('invalid_argument', 'clarify') }
    }
    if (val) args[key] = val
  }
  let purpose = 'daily'
  if ('purpose' in raw && raw.purpose != null) {
    if (typeof raw.purpose !== 'string' || !['daily', 'try_on'].includes(raw.purpose.trim())) {
      return { ok: false, payload: requestToolError('invalid_argument', 'clarify') }
    }
    purpose = raw.purpose.trim()
  }
  if (!('visual_intent' in raw) || raw.visual_intent == null || typeof raw.visual_intent !== 'string') {
    return { ok: false, payload: requestToolError('invalid_argument', 'clarify') }
  }
  const intent = raw.visual_intent.trim()
  if (!intent || intent.length > INTENT_MAX || CONTROL_CHARS_RE.test(intent)) {
    return { ok: false, payload: requestToolError('invalid_argument', 'clarify') }
  }
  if (URL_RE.test(intent) || CREDENTIAL_RE.test(intent) || SERVER_INSTRUCTION_RE.test(intent)) {
    return { ok: false, payload: requestToolError('invalid_argument', 'clarify') }
  }
  args.visual_intent = intent
  args.purpose = purpose
  return { ok: true, args }
}

export function buildGenerationRequest(args) {
  if (!args || typeof args.visual_intent !== 'string' || !args.visual_intent.trim()) {
    return { ok: false, payload: requestToolError('invalid_argument', 'clarify') }
  }
  const purpose = args.purpose === 'try_on' ? 'try_on' : 'daily'
  const must = {}
  if (args.scene) {
    const key = args.scene.toLowerCase()
    const mapped = SCENE_ALIASES.get(key) || (IDENTIFIER_RE.test(args.scene) ? args.scene : '')
    if (!mapped) return { ok: false, payload: requestToolError('invalid_argument', 'clarify') }
    must.scene_tag = mapped
  }
  if (args.outfit) {
    if (!IDENTIFIER_RE.test(args.outfit)) {
      return { ok: false, payload: requestToolError('invalid_argument', 'clarify') }
    }
    must.outfit_id = args.outfit
  }
  if (!must.scene_tag) {
    // The gap must name the missing scene; free-form intent alone cannot be
    // matched against the album's structured conditions.
    return { ok: false, payload: requestToolError('invalid_argument', 'clarify') }
  }
  return { ok: true, payload: { purpose, must, visual_intent: args.visual_intent.trim() } }
}

function scopesList(scopes) {
  if (Array.isArray(scopes)) return scopes
  if (typeof scopes !== 'string' || !scopes.trim()) return []
  try {
    const parsed = JSON.parse(scopes)
    return Array.isArray(parsed) ? parsed : []
  } catch {
    return []
  }
}

function scopesAllowGenerate(scopes) {
  return scopesList(scopes).some(s => ['request_image', 'generate', 'generation', 'image_request'].includes(s))
}

export function selectGenerationAlbum(meData, characterId, configuredAlbumId) {
  const rows = Array.isArray(meData?.characters) ? meData.characters : []
  const byAlbum = new Map()
  for (const row of rows) {
    if (!row || typeof row.album_id !== 'string' || !row.album_id) continue
    if (!scopesAllowGenerate(row.scopes)) continue
    if (!byAlbum.has(row.album_id)) byAlbum.set(row.album_id, row)
  }
  let candidates = [...byAlbum.values()]
  if (configuredAlbumId) {
    candidates = candidates.filter(row => row.album_id === configuredAlbumId)
    if (candidates.length === 0) return { ok: false, payload: requestToolError('forbidden', 'contact_user_admin') }
  }
  if (characterId) {
    const matched = candidates.filter(row => row.character_id === characterId)
    if (matched.length === 0) return { ok: false, payload: requestToolError('character_required', 'clarify') }
    if (matched.length > 1) return { ok: false, payload: requestToolError('character_required', 'clarify') }
    return { ok: true, albumId: matched[0].album_id, characterId: matched[0].character_id }
  }
  if (candidates.length === 0) return { ok: false, payload: requestToolError('forbidden', 'contact_user_admin') }
  if (candidates.length > 1) return { ok: false, payload: requestToolError('character_required', 'clarify') }
  return { ok: true, albumId: candidates[0].album_id, characterId: candidates[0].character_id }
}

/**
 * Stable request key for one gap within one trusted chat session and album.
 * It is derived deterministically so that a lost response, a retry after the
 * host restarts, or a repeated call for the same gap resolves to the same
 * Core operation and therefore the same generation task.
 */
export function deriveRequestKey({ sessionKey, albumId, payload }) {
  if (!nonEmptyString(sessionKey) || !nonEmptyString(albumId) || !payload) return ''
  const must = payload.must || {}
  const canonical = JSON.stringify([
    'album_request_image', albumId, sessionKey,
    payload.purpose || 'daily', must.scene_tag || '', must.outfit_id || '',
    payload.visual_intent || '',
  ])
  return 'dsh_' + createHash('sha256').update(canonical).digest('hex').slice(0, 32)
}

export class AlbumRequestRefStore {
  constructor(options = {}) {
    this.seq = 0
    this.tasks = new Map()
    this.replacements = new Map()
    this.now = typeof options.now === 'function' ? options.now : () => Date.now()
    this.statePath = typeof options.statePath === 'string' ? options.statePath.trim() : ''
    this._persisted = false
    this._loadState()
  }

  _loadState() {
    if (!this.statePath || !fs.existsSync(this.statePath)) return
    try {
      const parsed = JSON.parse(fs.readFileSync(this.statePath, 'utf8'))
      if (!parsed || parsed.version !== 1) return
      const seq = Number(parsed.seq)
      if (Number.isFinite(seq) && seq >= 0) this.seq = Math.floor(seq)
      if (Array.isArray(parsed.replacements)) {
        for (const entry of parsed.replacements) {
          if (typeof entry?.sessionKey === 'string' && /^dsh_[a-f0-9]{32}$/u.test(entry.base) && /^dsh_[a-f0-9]{32}$/u.test(entry.key)) {
            this.replacements.set(entry.base, entry)
          }
        }
      }
      if (Array.isArray(parsed.tasks)) {
        for (const pair of parsed.tasks) {
          if (Array.isArray(pair) && typeof pair[0] === 'string' && pair[1] && typeof pair[1] === 'object') {
            this.tasks.set(pair[0], pair[1])
          }
        }
      }
      this._persisted = true
    } catch {
      this.seq = Math.max(this.seq, 1000000)
    }
  }

  _saveState() {
    if (!this.statePath) return
    try {
      fs.mkdirSync(path.dirname(this.statePath), { recursive: true })
      const tmp = `${this.statePath}.${process.pid}.${Date.now()}.${Math.random().toString(16).slice(2)}.tmp`
      fs.writeFileSync(tmp, JSON.stringify({
        version: 1,
        seq: this.seq,
        tasks: [...this.tasks.entries()],
        replacements: [...this.replacements.values()],
      }), 'utf8')
      try {
        fs.renameSync(tmp, this.statePath)
      } catch {
        try { fs.rmSync(this.statePath, { force: true }) } catch {}
        fs.renameSync(tmp, this.statePath)
      }
      this._persisted = true
    } catch {
      // Ref persistence is best effort; in-memory isolation still applies.
    }
  }

  // Core replays a rejected R14 receipt forever. Only a definitive rejection
  // advances the key for the next explicit request. Lost responses, accepted
  // tasks and restarts must still recover via R15 with the last submitted key.
  requestKeyFor(base) {
    return this.replacements.get(base)?.key || base
  }

  recordRejection(sessionKey, base, rejectedKey) {
    if (this.requestKeyFor(base) !== rejectedKey) return
    const key = 'dsh_' + createHash('sha256').update('rejected:' + rejectedKey).digest('hex').slice(0, 32)
    this.replacements.set(base, { sessionKey, base, key })
    this._saveState()
  }

  taskRefFor(sessionKey, albumId, taskId, meta = {}) {
    if (!sessionKey || !albumId || !taskId) return undefined
    const key = `${sessionKey}|${albumId}|${taskId}`
    const existing = this.tasks.get(key)
    if (existing) {
      if (typeof meta.requestKey === 'string' && meta.requestKey && !existing.requestKey) {
        existing.requestKey = meta.requestKey
        this._saveState()
      }
      return existing.ref
    }
    const ref = `t${++this.seq}`
    this.tasks.set(key, {
      ref, sessionKey, albumId, taskId,
      ...(typeof meta.requestKey === 'string' && meta.requestKey ? { requestKey: meta.requestKey } : {}),
      createdAt: this.now(),
    })
    this._saveState()
    return ref
  }

  lookupTask(sessionKey, ref) {
    if (!sessionKey || !ref) return null
    for (const entry of this.tasks.values()) {
      if (entry.ref !== ref) continue
      if (entry.sessionKey !== sessionKey) return null
      return { ...entry }
    }
    return null
  }

  clearSession(sessionId) {
    const sid = typeof sessionId === 'string' ? sessionId.trim() : ''
    if (!sid) return
    let changed = false
    for (const [base, entry] of this.replacements) {
      if (entry.sessionKey === sid || entry.sessionKey.endsWith(`\u001f${sid}`)) {
        this.replacements.delete(base)
        changed = true
      }
    }
    for (const [key, entry] of [...this.tasks.entries()]) {
      const sessionKey = typeof entry?.sessionKey === 'string' ? entry.sessionKey : ''
      if (sessionKey === sid || sessionKey.endsWith(`\u001f${sid}`)) {
        this.tasks.delete(key)
        changed = true
      }
    }
    if (changed) this._saveState()
  }

  clear() {
    const had = this.tasks.size > 0 || this.replacements.size > 0
    this.replacements.clear()
    this.tasks.clear()
    if (had || this._persisted) this._saveState()
  }
}

export function nextActionForState(state) {
  if (state === 'completed') return 'search_again'
  if (['queued', 'dispatched', 'remote_running', 'downloaded'].includes(state)) return 'check_status'
  if (state === 'failed_refundable' || state === 'failed_consumed' || state === 'failed_uncertain' || state === 'cancelled') {
    return 'continue_chat'
  }
  return 'check_status'
}

export function normalizeGenerationDecision(decision, fallback = '') {
  const raw = typeof decision === 'string' && decision.trim() ? decision.trim() : fallback
  return raw === 'applied' ? 'accepted' : raw
}

export function mapGenerationItemToTool(item, { taskRef } = {}) {
  const state = typeof item?.state === 'string' ? item.state : 'unknown'
  const data = {
    task_ref: taskRef,
    decision: normalizeGenerationDecision(item?.decision),
    state,
    next_action: nextActionForState(state),
  }
  if (typeof item?.purpose === 'string' && item.purpose) data.purpose = item.purpose
  if (Number.isFinite(Number(item?.estimate_units))) data.estimate_units = Number(item.estimate_units)
  if (typeof item?.quota_day === 'string' && item.quota_day) data.quota_day = item.quota_day
  if (typeof item?.created_at === 'string' && item.created_at) data.created_at = item.created_at
  if (typeof item?.updated_at === 'string' && item.updated_at) data.updated_at = item.updated_at
  if (typeof item?.reason === 'string' && item.reason) data.reason = item.reason
  if (['queued', 'dispatched', 'remote_running', 'downloaded'].includes(state)) {
    data.guidance = ALBUM_REQUEST_QUEUED_GUIDANCE
  }
  return { ok: true, data }
}

export function mapRequestError(status, serverCode = '', retryAt = '', retryable) {
  const extra = retryAt ? { retry_at: retryAt } : {}
  switch (serverCode) {
    case 'unauthorized': return requestToolError('unauthorized', 'contact_user_admin', false)
    case 'limit_reached': return requestToolError('limit_reached', 'continue_chat', false, extra)
    case 'generation_disabled': return requestToolError('generation_disabled', 'contact_user_admin', false)
    case 'reference_missing': return requestToolError('reference_missing', 'contact_user_admin', false)
    case 'channel_unavailable': return requestToolError('channel_unavailable', 'continue_chat', false)
    case 'estimate_unknown': return requestToolError('estimate_unknown', 'continue_chat', false)
    case 'budget_exhausted': return requestToolError('budget_exhausted', 'continue_chat', false, extra)
    case 'already_available': return requestToolError('already_available', 'search_again', false)
    case 'generation_uncertain': return requestToolError('generation_uncertain', 'check_status', false, extra)
    case 'sharing_paused': return requestToolError('sharing_paused', 'continue_chat', false)
    case 'character_required': return requestToolError('character_required', 'clarify', false)
    case 'invalid_argument': return requestToolError('invalid_argument', 'clarify', false)
    case 'binding_required': return requestToolError('forbidden', 'contact_user_admin', false)
    case 'forbidden': return requestToolError('forbidden', 'contact_user_admin', false)
    case 'not_found': return requestToolError('not_found', 'contact_user_admin', false)
    default: break
  }
  if (status === 401) return requestToolError('authentication_required', 'contact_user_admin', false)
  if (status === 403) return requestToolError('forbidden', 'contact_user_admin', false)
  if (status === 404) return requestToolError('not_found', 'contact_user_admin', false)
  if (status === 422 || status === 400) return requestToolError('invalid_argument', 'clarify', false)
  if (retryable === false) return requestToolError('service_unavailable', 'continue_chat', false)
  if (status === 409) return requestToolError('conflict', 'check_status', true)
  return requestToolError('service_unavailable', 'check_status', true)
}

async function requestJson(fetchImpl, url, { method = 'GET', token, headers = {}, body, timeoutMs = 8000 } = {}) {
  const h = { ...headers }
  if (token) h.Authorization = `Bearer ${token}`
  if (body !== undefined) h['Content-Type'] = 'application/json'
  let res
  try {
    res = await fetchImpl(url, {
      method,
      headers: h,
      ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
      signal: AbortSignal.timeout(timeoutMs),
      redirect: 'error',
    })
  } catch {
    return { status: 0, ok: false, json: null }
  }
  let json = null
  try {
    const text = await res.text()
    json = text ? JSON.parse(text) : null
  } catch {
    json = null
  }
  return { status: res.status, ok: res.ok === true, json }
}

async function lookupByRequestKey({ fetchImpl, base, albumId, requestKey, token, timeoutMs }) {
  const found = await requestJson(fetchImpl, `${base}/v2/albums/${encodeURIComponent(albumId)}/generations?request_key=${encodeURIComponent(requestKey)}`, {
    token, timeoutMs,
  })
  if (!found.ok || !found.json || typeof found.json !== 'object' || found.json.error) {
    return { ok: false, status: found.status, error: found.json?.error }
  }
  const items = Array.isArray(found.json.data?.items) ? found.json.data.items : []
  return { ok: true, item: items[0] || null }
}

/**
 * Execute one album_request_image call against Core R14/R15.
 * Calls only GET /v2/me, GET /v2/albums/{album_id}/generations and
 * POST /v2/albums/{album_id}/generations.
 */
export async function executeAlbumRequest({
  args, token, configuredAlbumId = '', baseUrl, fetchImpl = localFetch,
  sessionKey = '', refs, timeoutMs = 8000,
}) {
  const validated = validateAlbumRequestArgs(args)
  if (!validated.ok) return validated.payload
  const trustedSession = nonEmptyString(sessionKey)
  if (!trustedSession) {
    return requestToolError('authentication_required', 'contact_user_admin', false)
  }
  const built = buildGenerationRequest(validated.args)
  if (!built.ok) return built.payload
  if (typeof token !== 'string' || !token.trim() || typeof baseUrl !== 'string' || !baseUrl.trim()) {
    return requestToolError('authentication_required', 'contact_user_admin', false)
  }
  const base = baseUrl.replace(/\/+$/u, '')
  const me = await requestJson(fetchImpl, `${base}/v2/me`, { token: token.trim(), timeoutMs })
  if (!me.ok || !me.json || typeof me.json !== 'object') {
    return mapRequestError(me.status, me.json?.error?.code, '', me.json?.error?.retryable)
  }
  const resolved = selectGenerationAlbum(me.json.data, validated.args.character_id, configuredAlbumId)
  if (!resolved.ok) return resolved.payload
  const baseKey = deriveRequestKey({ sessionKey: trustedSession, albumId: resolved.albumId, payload: built.payload })
  if (!baseKey) return requestToolError('invalid_argument', 'clarify', false)
  const requestKey = refs?.requestKeyFor?.(baseKey) || baseKey
  const albumRoute = `${base}/v2/albums/${encodeURIComponent(resolved.albumId)}/generations`

  const toPayload = (item, fallbackDecision) => {
    const taskId = typeof item?.task_id === 'string' ? item.task_id : ''
    if (!taskId) return requestToolError('service_unavailable', 'check_status', true)
    const taskRef = refs?.taskRefFor(trustedSession, resolved.albumId, taskId, { requestKey })
    if (!taskRef) return requestToolError('service_unavailable', 'check_status', true)
    // Core reports "accepted" for the first decision and "joined" for a
    // duplicate; tolerate older "applied" receipts by normalizing them here,
    // never by changing what Core records internally.
    const view = { ...item, decision: normalizeGenerationDecision(item?.decision, fallbackDecision) }
    return mapGenerationItemToTool(view, { taskRef })
  }

  // Recover first: a retry after a lost response or host restart must resolve
  // through the caller's own receipt ledger instead of creating a new task.
  const recovered = await lookupByRequestKey({ fetchImpl, base, albumId: resolved.albumId, requestKey, token: token.trim(), timeoutMs })
  if (!recovered.ok) {
    return mapRequestError(recovered.status, recovered.error?.code, '', recovered.error?.retryable)
  }
  if (recovered.item) {
    return toPayload(recovered.item, recovered.item.decision || 'joined')
  }

  const created = await requestJson(fetchImpl, albumRoute, {
    method: 'POST', token: token.trim(), headers: { 'Idempotency-Key': requestKey }, body: built.payload, timeoutMs,
  })
  if (created.ok && created.json && typeof created.json === 'object' && !created.json.error) {
    const view = created.json.data || {}
    const payload = toPayload(view, 'accepted')
    if (payload.ok) {
      // A task that already finished does not need a status poll.
      payload.data.next_action = nextActionForState(payload.data.state)
    }
    return payload
  }
  const code = created.json?.error?.code || ''
  if (created.status === 409 && code === 'key_conflict') {
    // The key was already used with a different canonical request; only the
    // caller's own lookup can recover an existing task.
    const again = await lookupByRequestKey({ fetchImpl, base, albumId: resolved.albumId, requestKey, token: token.trim(), timeoutMs })
    if (again.ok && again.item) return toPayload(again.item, again.item.decision || 'joined')
    return requestToolError('invalid_argument', 'clarify', false)
  }
  const retryAt = created.json?.error?.retry_at || created.json?.error?.details?.retry_at || ''
  if (created.status === 403 && code === 'generation_disabled' ||
      created.status === 409 && ['sharing_paused', 'reference_missing', 'channel_unavailable', 'estimate_unknown',
        'budget_exhausted', 'already_available', 'generation_uncertain'].includes(code)) {
    refs?.recordRejection?.(trustedSession, baseKey, requestKey)
  }
  return mapRequestError(created.status, code, typeof retryAt === 'string' ? retryAt : '', created.json?.error?.retryable)
}
