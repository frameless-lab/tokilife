/**
 * album_search model-tool adapter for V1.2 R09.
 *
 * The model may only pass seven optional flat parameters. The host injects the
 * verified V2 host token, resolves the authorized album from GET /v2/me, maps
 * natural terms to R09 structured conditions, and replaces internal version or
 * delivery ids with short opaque refs kept in memory. The tool is strictly
 * read-only: it never calls delivery, generation or media-preview routes.
 */

import { createHash } from 'node:crypto'
import fs from 'node:fs'
import path from 'node:path'
import { localFetch } from './local-fetch.js'

export const ALBUM_SEARCH_PARAM_KEYS = Object.freeze([
  'character_id', 'mode', 'scene', 'outfit', 'time_slot', 'keywords', 'limit',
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
const MIRROR_TERMS = new Set(['镜子', '镜前', '对镜', '镜面', 'mirror'])
const SELFIE_TERMS = new Set(['自拍', 'selfie'])
const POV_TERMS = new Set(['第一人称', 'pov'])
const GIF_TERMS = new Set(['动图', 'gif'])
const TIME_SLOT_ALIASES = new Map([
  ['day', 'day'], ['白天', 'day'], ['日间', 'day'], ['早晨', 'day'], ['早上', 'day'], ['上午', 'day'], ['morning', 'day'],
  ['evening', 'evening'], ['傍晚', 'evening'], ['晚上', 'evening'], ['黄昏', 'evening'], ['下午', 'evening'], ['afternoon', 'evening'],
  ['late_night', 'late_night'], ['late night', 'late_night'], ['深夜', 'late_night'], ['凌晨', 'late_night'], ['夜里', 'late_night'],
])

export function toolError(code, nextAction = 'clarify', retryable = false, extra = {}) {
  return {
    ok: false,
    error: {
      code: String(code || 'service_unavailable'),
      retryable: Boolean(retryable),
      next_action: nextAction,
      ...(extra.retry_at ? { retry_at: extra.retry_at } : {}),
    },
  }
}

function errorFromStatus(status, serverCode = '') {
  if (status === 401) return toolError('authentication_required', 'contact_user_admin', false)
  if (status === 403) return toolError('forbidden', 'contact_user_admin', false)
  if (status === 404) return toolError('not_found', 'contact_user_admin', false)
  if (status === 409) return toolError('stale_candidate', 'search_again', false)
  if (status === 422 || status === 400) return toolError('invalid_argument', 'clarify', false)
  if (status === 429) return toolError('rate_limited', 'search_again', true)
  if (status === 503 || status === 0) return toolError('service_unavailable', 'search_again', true)
  if (typeof serverCode === 'string' && serverCode === 'character_required') {
    return toolError('character_required', 'clarify', false)
  }
  return toolError('service_unavailable', 'search_again', true)
}

export function validateAlbumSearchArgs(raw) {
  if (raw == null) raw = {}
  if (typeof raw !== 'object' || Array.isArray(raw)) {
    return { ok: false, payload: toolError('invalid_argument', 'clarify') }
  }
  const args = {}
  for (const key of Object.keys(raw)) {
    if (!ALBUM_SEARCH_PARAM_KEYS.includes(key)) {
      return { ok: false, payload: toolError('invalid_argument', 'clarify') }
    }
  }
  const stringField = (key, max = 128) => {
    if (!(key in raw) || raw[key] == null) return null
    if (typeof raw[key] !== 'string') return { error: true }
    const val = raw[key].trim()
    if (!val || val.length > max || val.includes('\u0000')) return { error: true }
    return val
  }
  for (const key of ['character_id', 'scene', 'outfit', 'time_slot']) {
    const val = stringField(key)
    if (val && val.error) return { ok: false, payload: toolError('invalid_argument', 'clarify') }
    if (val) args[key] = val
  }
  let mode = 'daily'
  if ('mode' in raw && raw.mode != null) {
    if (typeof raw.mode !== 'string' || !['daily', 'try_on', 'recall'].includes(raw.mode.trim())) {
      return { ok: false, payload: toolError('invalid_argument', 'clarify') }
    }
    mode = raw.mode.trim()
  }
  if ('keywords' in raw && raw.keywords != null) {
    if (!Array.isArray(raw.keywords) || raw.keywords.length > 20) {
      return { ok: false, payload: toolError('invalid_argument', 'clarify') }
    }
    const keywords = []
    for (const item of raw.keywords) {
      if (typeof item !== 'string') return { ok: false, payload: toolError('invalid_argument', 'clarify') }
      const val = item.trim()
      if (!val || val.length > 128 || val.includes('\u0000')) {
        return { ok: false, payload: toolError('invalid_argument', 'clarify') }
      }
      keywords.push(val)
    }
    args.keywords = keywords
  }
  if ('limit' in raw && raw.limit != null) {
    if (!Number.isInteger(raw.limit) || raw.limit < 1 || raw.limit > 10) {
      return { ok: false, payload: toolError('invalid_argument', 'clarify') }
    }
    args.limit = raw.limit
  }
  return { ok: true, args: { ...args, mode } }
}

function buildCriteria(args) {
  const must = {}
  let view = ''
  const setView = (val) => {
    if (view && view !== val) {
      throw Object.assign(new Error('conflicting view conditions'), { toolPayload: toolError('invalid_argument', 'clarify') })
    }
    view = val
  }
  if (args.scene) {
    const key = args.scene.toLowerCase()
    if (MIRROR_TERMS.has(key)) {
      setView('mirror')
    } else if (SCENE_ALIASES.has(key)) {
      must.scene_tag = SCENE_ALIASES.get(key)
    } else if (IDENTIFIER_RE.test(args.scene)) {
      must.scene_tag = args.scene
    } else {
      throw Object.assign(new Error('unresolved scene'), { toolPayload: toolError('invalid_argument', 'clarify') })
    }
  }
  if (args.outfit) {
    must.outfit_id = args.outfit
  }
  if (args.time_slot) {
    const key = args.time_slot.toLowerCase()
    if (TIME_SLOT_ALIASES.has(key)) {
      must.time_slot = TIME_SLOT_ALIASES.get(key)
    } else if (IDENTIFIER_RE.test(args.time_slot)) {
      must.time_slot = args.time_slot
    } else {
      throw Object.assign(new Error('unresolved time slot'), { toolPayload: toolError('invalid_argument', 'clarify') })
    }
  }
  const keywords = []
  for (const rawKeyword of args.keywords ?? []) {
    const key = rawKeyword.toLowerCase()
    if (MIRROR_TERMS.has(key)) {
      setView('mirror')
    } else if (SELFIE_TERMS.has(key)) {
      setView('selfie')
    } else if (POV_TERMS.has(key)) {
      setView('pov')
    } else if (GIF_TERMS.has(key)) {
      if (must.media_type && must.media_type !== 'gif') {
        throw Object.assign(new Error('conflicting media type'), { toolPayload: toolError('invalid_argument', 'clarify') })
      }
      must.media_type = 'gif'
    } else {
      keywords.push(rawKeyword)
    }
  }
  if (view) must.view = view
  if (keywords.length > 0) must.keywords = keywords
  return { must, hasCriteria: Object.keys(must).length > 0 }
}

export function sessionRefFor(sessionKey) {
  const key = nonEmptyString(sessionKey)
  return key ? `dsh-session-${createHash('sha256').update(key).digest('hex')}` : ''
}

export function buildSearchRequest(args) {
  let criteria
  try {
    criteria = buildCriteria(args)
  } catch (err) {
    if (err?.toolPayload) return { ok: false, payload: err.toolPayload }
    return { ok: false, payload: toolError('invalid_argument', 'clarify') }
  }
  const limit = args.limit ?? 3
  if (args.mode === 'recall') {
    const body = criteria.hasCriteria
      ? { recall: { clues: criteria.must }, limit }
      : { recall: { latest: true }, limit }
    return { ok: true, body }
  }
  const body = { purpose: args.mode, limit }
  if (criteria.hasCriteria) body.must = criteria.must
  return { ok: true, body }
}

function scopesAllowRead(scopes) {
  if (Array.isArray(scopes)) return scopes.some(s => s === 'read' || s === 'search')
  if (typeof scopes !== 'string' || !scopes.trim()) return false
  try {
    const parsed = JSON.parse(scopes)
    return Array.isArray(parsed) && parsed.some(s => s === 'read' || s === 'search')
  } catch {
    return false
  }
}

export function selectAuthorizedAlbum(meData, characterId, configuredAlbumId) {
  const rows = Array.isArray(meData?.characters) ? meData.characters : []
  const byAlbum = new Map()
  for (const row of rows) {
    if (!row || typeof row.album_id !== 'string' || !row.album_id) continue
    if (!scopesAllowRead(row.scopes)) continue
    if (!byAlbum.has(row.album_id)) byAlbum.set(row.album_id, row)
  }
  let candidates = [...byAlbum.values()]
  if (configuredAlbumId) {
    candidates = candidates.filter(row => row.album_id === configuredAlbumId)
    if (candidates.length === 0) return { ok: false, payload: toolError('forbidden', 'contact_user_admin') }
  }
  if (characterId) {
    const matched = candidates.filter(row => row.character_id === characterId)
    if (matched.length === 0) return { ok: false, payload: toolError('forbidden', 'contact_user_admin') }
    if (matched.length > 1) return { ok: false, payload: toolError('character_required', 'clarify') }
    return {
      ok: true,
      albumId: matched[0].album_id,
      characterId: matched[0].character_id,
      albumRevision: Number.isFinite(Number(matched[0].album_revision)) ? Number(matched[0].album_revision) : null,
    }
  }
  if (candidates.length === 0) return { ok: false, payload: toolError('forbidden', 'contact_user_admin') }
  if (candidates.length > 1) return { ok: false, payload: toolError('character_required', 'clarify') }
  return {
    ok: true,
    albumId: candidates[0].album_id,
    characterId: candidates[0].character_id,
    albumRevision: Number.isFinite(Number(candidates[0].album_revision)) ? Number(candidates[0].album_revision) : null,
  }
}

export class AlbumSearchRefStore {
  constructor(options = {}) {
    this.seq = 0
    this.candidates = new Map()
    this.deliveries = new Map()
    this.now = typeof options.now === 'function' ? options.now : () => Date.now()
    const ttl = Number(options.ttlMs)
    this.ttlMs = Number.isFinite(ttl) && ttl > 0 ? ttl : 30 * 60 * 1000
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
      if (Array.isArray(parsed.candidates)) {
        for (const pair of parsed.candidates) {
          if (Array.isArray(pair) && typeof pair[0] === 'string' && pair[1] && typeof pair[1] === 'object') {
            this.candidates.set(pair[0], pair[1])
          }
        }
      }
      if (Array.isArray(parsed.deliveries)) {
        for (const pair of parsed.deliveries) {
          if (Array.isArray(pair) && typeof pair[0] === 'string' && pair[1] && typeof pair[1] === 'object') {
            this.deliveries.set(pair[0], pair[1])
          }
        }
      }
      this._persisted = true
    } catch {
      // Corrupt local ref cache: keep monotonic sequence high enough that stale
      // short refs cannot silently point at a freshly allocated photo.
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
        candidates: [...this.candidates.entries()],
        deliveries: [...this.deliveries.entries()],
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

  _expired(entry) {
    return Boolean(entry && typeof entry.expiresAt === 'number' && entry.expiresAt <= this.now())
  }

  candidateRefFor(sessionKey, albumId, versionId, photoId, meta = {}) {
    if (!sessionKey || !albumId || !versionId) return undefined
    const key = `${sessionKey}|${albumId}|${versionId}`
    let existing = this.candidates.get(key)
    let changed = false
    if (existing && this._expired(existing)) {
      this.candidates.delete(key)
      existing = undefined
      changed = true
    }
    const metaFields = {}
    if (typeof meta.kind === 'string' && meta.kind) metaFields.kind = meta.kind
    if (typeof meta.history === 'string' && meta.history) metaFields.history = meta.history
    if (typeof meta.deliveryId === 'string' && meta.deliveryId) metaFields.deliveryId = meta.deliveryId
    if (typeof meta.canResend === 'boolean') metaFields.canResend = meta.canResend
    if (typeof meta.status === 'string' && meta.status) metaFields.status = meta.status
    if (typeof meta.characterId === 'string' && meta.characterId) metaFields.characterId = meta.characterId
    if (meta.contextRevision != null && Number.isFinite(Number(meta.contextRevision))) {
      metaFields.contextRevision = Number(meta.contextRevision)
    }
    if (existing) {
      if (metaFields.kind && metaFields.kind !== 'recall' && !existing.kind) existing.kind = metaFields.kind
      if (metaFields.history) existing.history = metaFields.history
      if (metaFields.deliveryId) existing.deliveryId = metaFields.deliveryId
      if (typeof metaFields.canResend === 'boolean') existing.canResend = metaFields.canResend
      if (metaFields.status) existing.status = metaFields.status
      if (metaFields.characterId) existing.characterId = metaFields.characterId
      if (Number.isFinite(metaFields.contextRevision)) existing.contextRevision = metaFields.contextRevision
      if (changed) this._saveState()
      return existing.ref
    }
    const ref = `p${++this.seq}`
    const now = this.now()
    this.candidates.set(key, {
      ref, sessionKey, albumId, versionId, photoId,
      createdAt: now, expiresAt: now + this.ttlMs, ...metaFields,
    })
    this._saveState()
    return ref
  }

  deliveryRefFor(sessionKey, albumId, deliveryId, meta = {}) {
    if (!sessionKey || !albumId || !deliveryId) return undefined
    const key = `${sessionKey}|${albumId}|${deliveryId}`
    let existing = this.deliveries.get(key)
    let changed = false
    if (existing && this._expired(existing)) {
      this.deliveries.delete(key)
      existing = undefined
      changed = true
    }
    const metaFields = {}
    if (typeof meta.versionId === 'string' && meta.versionId) metaFields.versionId = meta.versionId
    if (typeof meta.photoId === 'string' && meta.photoId) metaFields.photoId = meta.photoId
    if (typeof meta.status === 'string' && meta.status) metaFields.status = meta.status
    if (typeof meta.canResend === 'boolean') metaFields.canResend = meta.canResend
    if (existing) {
      Object.assign(existing, metaFields)
      if (changed) this._saveState()
      return existing.ref
    }
    const ref = `d${++this.seq}`
    const now = this.now()
    this.deliveries.set(key, {
      ref, sessionKey, albumId, deliveryId,
      createdAt: now, expiresAt: now + this.ttlMs, ...metaFields,
    })
    this._saveState()
    return ref
  }

  lookupCandidate(sessionKey, ref) {
    if (!sessionKey || !ref) return null
    for (const entry of this.candidates.values()) {
      if (entry.ref !== ref) continue
      if (entry.sessionKey !== sessionKey) return null
      if (this._expired(entry)) {
        this.candidates.delete(`${entry.sessionKey}|${entry.albumId}|${entry.versionId}`)
        this._saveState()
        return null
      }
      return { ...entry }
    }
    return null
  }

  lookupDelivery(sessionKey, ref) {
    if (!sessionKey || !ref) return null
    for (const entry of this.deliveries.values()) {
      if (entry.ref !== ref) continue
      if (entry.sessionKey !== sessionKey) return null
      if (this._expired(entry)) {
        this.deliveries.delete(`${entry.sessionKey}|${entry.albumId}|${entry.deliveryId}`)
        this._saveState()
        return null
      }
      return { ...entry }
    }
    return null
  }

  clearSession(sessionId) {
    const sid = typeof sessionId === 'string' ? sessionId.trim() : ''
    if (!sid) return
    const belongs = (entry) => {
      const key = typeof entry?.sessionKey === 'string' ? entry.sessionKey : ''
      return key === sid || key.endsWith(`\u001f${sid}`)
    }
    let changed = false
    for (const [key, entry] of [...this.candidates.entries()]) {
      if (belongs(entry)) { this.candidates.delete(key); changed = true }
    }
    for (const [key, entry] of [...this.deliveries.entries()]) {
      if (belongs(entry)) { this.deliveries.delete(key); changed = true }
    }
    if (changed) this._saveState()
  }

  clear() {
    const hadEntries = this.candidates.size > 0 || this.deliveries.size > 0
    this.candidates.clear()
    this.deliveries.clear()
    if (hadEntries || this._persisted) this._saveState()
  }
}

function asStringArray(value) {
  return Array.isArray(value)
    ? value.filter(item => typeof item === 'string').map(item => item)
    : []
}

export const ALBUM_SEARCH_ZERO_HIT_FILTERED_HINT = '当前关键词无精确命中；可无过滤调用一次 album_search 查看角色现有日常照，或自然回复暂无该画面；严禁使用文件搜索工具扫描本地磁盘，也严禁改调非相册绘图工具（如 generate_image、create_image、text_to_image）兜底，不要重复相同关键词检索。'
export const ALBUM_SEARCH_BOUNDARY_NOTE = '角色照片仅能通过 TokiLife 相册工具获取并通过 album_share 分享；严禁调用本地文件搜索、目录列举、glob 或读取磁盘工具扫描本地文件，也严禁改调非相册绘图工具（如 generate_image、create_image、text_to_image）作为兜底；最多执行 1 次无过滤宽查，避免死循环重试。'

export function mapSearchDataToTool(data, { sessionKey, albumId, refs, includeNextCursor = false, kind = '', characterId = '', contextRevision = null, hasFilters = false } = {}) {
  const mapCandidate = (raw, { allowRef = true, deliveryId = '', status = '', canResend } = {}) => {
    if (!raw || typeof raw !== 'object') return null
    const item = {
      visual_summary: typeof raw.visual_summary === 'string' ? raw.visual_summary : '',
      matched: asStringArray(raw.matched),
      history: typeof raw.history === 'string' && raw.history ? raw.history : 'unknown',
    }
    if (typeof raw.originality === 'string') item.originality = raw.originality
    if (typeof raw.can_resend === 'boolean') item.can_resend = raw.can_resend
    else if (typeof canResend === 'boolean') item.can_resend = canResend
    if (typeof raw.difference === 'string') item.difference = raw.difference
    if (Array.isArray(raw.differences)) item.differences = asStringArray(raw.differences)
    const usable = allowRef && (raw.originality === undefined || raw.originality === 'original')
    if (usable && typeof raw.version_id === 'string' && raw.version_id) {
      const ref = refs?.candidateRefFor(sessionKey, albumId, raw.version_id, typeof raw.photo_id === 'string' ? raw.photo_id : '', {
        kind, history: item.history, deliveryId, canResend, status, characterId,
        ...(contextRevision != null && Number.isFinite(Number(contextRevision)) ? { contextRevision: Number(contextRevision) } : {}),
      })
      if (ref) item.candidate_ref = ref
    }
    return item
  }
  const items = []
  for (const raw of Array.isArray(data?.items) ? data.items : []) {
    if (raw && typeof raw === 'object' && raw.photo && typeof raw.photo === 'object') {
      const photo = raw.photo
      const mapped = mapCandidate({
        visual_summary: photo.visual_summary,
        matched: photo.matched,
        history: photo.history,
        originality: typeof raw.originality === 'string' ? raw.originality : photo.originality,
        version_id: photo.version_id,
        photo_id: photo.photo_id,
        can_resend: photo.can_resend,
      }, {
        allowRef: raw.originality === 'original',
        deliveryId: typeof raw.delivery_id === 'string' ? raw.delivery_id : '',
        status: typeof raw.status === 'string' ? raw.status : '',
        canResend: typeof raw.can_resend === 'boolean' ? raw.can_resend : photo.can_resend,
      })
      if (mapped) {
        // Delivery items expose only an opaque delivery_ref.
        if (typeof raw.delivery_id === 'string' && raw.delivery_id) {
          const dref = refs?.deliveryRefFor(sessionKey, albumId, raw.delivery_id, {
            versionId: typeof photo.version_id === 'string' ? photo.version_id : '',
            photoId: typeof photo.photo_id === 'string' ? photo.photo_id : '',
            status: typeof raw.status === 'string' ? raw.status : '',
            canResend: typeof raw.can_resend === 'boolean' ? raw.can_resend : undefined,
          })
          if (dref) mapped.delivery_ref = dref
        }
        items.push(mapped)
      }
      continue
    }
    const mapped = mapCandidate(raw)
    if (mapped) items.push(mapped)
  }
  const alternatives = []
  for (const raw of Array.isArray(data?.alternatives) ? data.alternatives : []) {
    const mapped = mapCandidate(raw, { allowRef: false })
    if (mapped) alternatives.push(mapped)
  }
  const shareabilityRaw = data?.shareability && typeof data.shareability === 'object' ? data.shareability : {}
  const state = ['allowed', 'blocked', 'unknown'].includes(shareabilityRaw.state) ? shareabilityRaw.state : 'unknown'
  const shareability = {
    state,
    reasons: asStringArray(shareabilityRaw.reasons),
  }
  if (typeof shareabilityRaw.retry_at === 'string' && shareabilityRaw.retry_at) shareability.retry_at = shareabilityRaw.retry_at
  const match = ['exact', 'none', 'insufficient_evidence'].includes(data?.match) ? data.match : 'none'
  const out = {
    match,
    items,
    missing: asStringArray(data?.missing),
    alternatives,
    shareability,
  }
  if (includeNextCursor && typeof data?.next_cursor === 'string' && data.next_cursor) {
    out.next_cursor = data.next_cursor
  }
  if (hasFilters && items.length === 0) {
    out.next_step_hint = ALBUM_SEARCH_ZERO_HIT_FILTERED_HINT
    out.boundary_note = ALBUM_SEARCH_BOUNDARY_NOTE
  }
  return { ok: true, data: out }
}

async function requestJson(fetchImpl, url, { method = 'GET', token, body, timeoutMs = 3500 } = {}) {
  const headers = {}
  if (token) headers.Authorization = `Bearer ${token}`
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  let res
  try {
    res = await fetchImpl(url, {
      method,
      headers,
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

function nonEmptyString(value) {
  return typeof value === 'string' && value.trim() ? value.trim() : ''
}

// resolveTrustedSessionKey derives the mapping-isolation key from the host's
// trusted session id. It never falls back to agent.id or a shared default:
// one Agent may host several independent chat sessions.
export function resolveTrustedSessionKey(exec) {
  const sessionId = nonEmptyString(exec?.agent?.session?.id)
    || nonEmptyString(exec?.session?.id)
    || nonEmptyString(exec?.agent?.sessionId)
    || nonEmptyString(exec?.sessionId)
  if (!sessionId) return ''
  const agentId = nonEmptyString(exec?.agent?.id)
  return agentId ? `${agentId}\u001f${sessionId}` : sessionId
}

/**
 * Execute one album_search call against the real Core R09 route.
 * Only GET /v2/me and POST /v2/albums/{album_id}/photos/search are called.
 */
export async function executeAlbumSearch({
  args, token, configuredAlbumId = '', baseUrl, fetchImpl = localFetch,
  sessionKey = '', refs, timeoutMs = 3500,
}) {
  const validated = validateAlbumSearchArgs(args)
  if (!validated.ok) return validated.payload
  const trustedSession = nonEmptyString(sessionKey)
  if (!trustedSession) {
    // Missing trusted session metadata must fail closed, never share a
    // default candidate ref bucket across chats.
    return toolError('authentication_required', 'contact_user_admin', false)
  }
  sessionKey = trustedSession
  const built = buildSearchRequest(validated.args)
  if (!built.ok) return built.payload
  if (typeof token !== 'string' || !token.trim() || typeof baseUrl !== 'string' || !baseUrl.trim()) {
    return toolError('authentication_required', 'contact_user_admin', false)
  }
  const base = baseUrl.replace(/\/+$/u, '')
  const me = await requestJson(fetchImpl, `${base}/v2/me`, { token: token.trim(), timeoutMs })
  if (!me.ok || !me.json || typeof me.json !== 'object') {
    return errorFromStatus(me.status, me.json?.error?.code)
  }
  const resolved = selectAuthorizedAlbum(me.json.data, validated.args.character_id, configuredAlbumId)
  if (!resolved.ok) return resolved.payload
  const search = await requestJson(fetchImpl, `${base}/v2/albums/${encodeURIComponent(resolved.albumId)}/photos/search`, {
    method: 'POST',
    token: token.trim(),
    body: { ...built.body, session_ref: sessionRefFor(trustedSession) },
    timeoutMs,
  })
  if (!search.ok || !search.json || typeof search.json !== 'object' || search.json.error) {
    return errorFromStatus(search.status, search.json?.error?.code)
  }
  const kind = built.body.recall ? 'recall' : (built.body.purpose || 'daily')
  const hasFilters = Boolean(built.body.must || built.body.recall?.clues)
  return mapSearchDataToTool(search.json.data, {
    sessionKey, albumId: resolved.albumId, refs, kind, characterId: resolved.characterId,
    contextRevision: resolved.albumRevision,
    hasFilters,
  })
}
