/**
 * album_share model-tool adapter for V1.2 R10–R13.
 *
 * The model may only pass `candidate_ref` and optional `resend_of`. The host
 * injects the verified V2 host token, trusted session, album/target context,
 * operation keys, lease, media handoff and real delivery receipts. The host
 * persists delivery dedupe by delivery_id/op key across process restarts. A
 * reservation, a media download or a textual reply is never reported as a
 * completed delivery; only R13 hand-off/confirmation evidence is.
 */

import fs from 'node:fs'
import { constants } from 'node:os'
import path from 'node:path'
import { createHash } from 'node:crypto'
import { localFetch } from './local-fetch.js'
import { sessionRefFor, toolError } from './album-search.js'

export const ALBUM_SHARE_PARAM_KEYS = Object.freeze(['candidate_ref', 'resend_of'])

function sha256Hex(value) {
  return createHash('sha256').update(value).digest('hex')
}

function nonEmptyString(value) {
  return typeof value === 'string' && value.trim() ? value.trim() : ''
}

export function validateAlbumShareArgs(raw) {
  if (raw == null || typeof raw !== 'object' || Array.isArray(raw)) {
    return { ok: false, payload: toolError('invalid_argument', 'clarify') }
  }
  for (const key of Object.keys(raw)) {
    if (!ALBUM_SHARE_PARAM_KEYS.includes(key)) {
      return { ok: false, payload: toolError('invalid_argument', 'clarify') }
    }
  }
  const checkRef = (value) => {
    if (typeof value !== 'string') return ''
    const val = value.trim()
    if (!val || val.length > 128 || /[\u0000-\u001f\u007f]/u.test(val)) return ''
    return val
  }
  const candidateRef = checkRef(raw.candidate_ref)
  if (!candidateRef) {
    return { ok: false, payload: toolError('invalid_argument', 'clarify') }
  }
  const args = { candidate_ref: candidateRef }
  if (Object.prototype.hasOwnProperty.call(raw, 'resend_of')) {
    const resendOf = checkRef(raw.resend_of)
    if (!resendOf) return { ok: false, payload: toolError('invalid_argument', 'clarify') }
    args.resend_of = resendOf
  }
  return { ok: true, args }
}

export { sessionRefFor }

export function nextActionForShareStatus(status) {
  if (status === 'unknown') return 'check_status'
  return 'continue_chat'
}

export function buildOutcomeEvidence({
  sessionRef = '', attachmentSha256 = '', versionId = '', messageRef = '', reason = '',
} = {}) {
  const evidence = {}
  if (nonEmptyString(sessionRef)) evidence.session_ref = sessionRef
  if (nonEmptyString(attachmentSha256)) evidence.attachment_sha256 = attachmentSha256.toLowerCase()
  if (nonEmptyString(versionId)) evidence.version_id = versionId
  if (nonEmptyString(messageRef)) evidence.message_ref = messageRef
  if (nonEmptyString(reason)) evidence.reason = reason
  return evidence
}

export function outcomeKeyFor(deliveryId, outcome, evidence) {
  const digest = sha256Hex(JSON.stringify([deliveryId, outcome, evidence || {}]))
  return `dsh-share-out-${digest.slice(0, 48)}`
}

/**
 * Durable local host ledger. Entries are keyed by the deterministic operation
 * key and include delivery_id once Core allocated it. Writes are atomic
 * (temp+fsync+rename) and synchronous so a crash barrier is recorded before
 * any external handoff attempt.
 */
const SHARE_STAGE_RANK = Object.freeze({
  submitting: 0,
  reserved: 1,
  media_ready: 2,
  handoff_releasing: 3,
  handoff_claimed: 4,
  handoff_done: 5,
  handoff_released: 5,
  handoff_unknown: 5,
  rejected: 5,
  aborted: 5,
})

function sleepSync(ms) {
  const sab = new SharedArrayBuffer(4)
  Atomics.wait(new Int32Array(sab), 0, 0, ms)
}

function diagnostic(code, err) {
  const name = ['Error', 'TypeError', 'RangeError', 'SyntaxError'].includes(err?.name) ? err.name : 'Error'
  const errno = typeof err?.code === 'string' && Object.hasOwn(constants.errno, err.code) ? ' ' + err.code : ''
  return code + ' ' + name + errno
}

export class ShareLedger {
  constructor({ path: filePath = '', now = () => Date.now(), logWarn = () => {} } = {}) {
    this.filePath = typeof filePath === 'string' ? filePath : ''
    this.now = typeof now === 'function' ? now : () => Date.now()
    this.logWarn = typeof logWarn === 'function' ? logWarn : () => {}
    this.entries = new Map()
    this.loaded = false
    this.corrupted = false
  }

  _lockPath() {
    return `${this.filePath}.lock`
  }

  _withLock(fn) {
    if (!this.filePath) return fn()
    const lockPath = this._lockPath()
    fs.mkdirSync(path.dirname(this.filePath), { recursive: true })
    const deadline = Date.now() + 5000
    let fd = null
    while (fd == null) {
      try {
        fd = fs.openSync(lockPath, 'wx')
        try { fs.writeSync(fd, `${process.pid}:${Date.now()}`) } catch {}
      } catch (err) {
        if (err?.code !== 'EEXIST') throw err
        try {
          const st = fs.statSync(lockPath)
          if (Date.now() - st.mtimeMs > 30000) {
            try { fs.rmSync(lockPath, { force: true }) } catch {}
            continue
          }
        } catch {}
        if (Date.now() > deadline) throw new Error('share ledger lock timeout')
        sleepSync(5)
      }
    }
    try {
      return fn()
    } finally {
      try { fs.closeSync(fd) } catch {}
      try { fs.rmSync(lockPath, { force: true }) } catch {}
    }
  }

  _reloadUnlocked() {
    this.loaded = true
    if (!this.filePath) return
    if (!fs.existsSync(this.filePath)) {
      this.entries.clear()
      this.corrupted = false
      return
    }
    try {
      const parsed = JSON.parse(fs.readFileSync(this.filePath, 'utf8'))
      if (!parsed || parsed.version !== 1 || !Array.isArray(parsed.entries)) {
        throw new Error('invalid share ledger format')
      }
      const next = new Map()
      for (const entry of parsed.entries) {
        if (entry && typeof entry.opKey === 'string') next.set(entry.opKey, { ...entry })
      }
      this.entries = next
      this.corrupted = false
    } catch (err) {
      // A corrupt dedupe ledger cannot safely prove what was already handed
      // off; fail closed on new sends rather than silently trusting emptiness.
      this.corrupted = true
      this.logWarn(diagnostic('share_ledger_unreadable', err))
    }
  }

  _load() {
    if (!this.filePath) {
      this.loaded = true
      return
    }
    this._reloadUnlocked()
  }

  _saveUnlocked() {
    if (!this.filePath) throw new Error('share ledger path is not configured')
    fs.mkdirSync(path.dirname(this.filePath), { recursive: true })
    const tmp = `${this.filePath}.${process.pid}.${Date.now()}.${Math.random().toString(16).slice(2)}.tmp`
    const payload = JSON.stringify({ version: 1, entries: [...this.entries.values()] })
    const fd = fs.openSync(tmp, 'w')
    try {
      fs.writeSync(fd, payload)
      fs.fsyncSync(fd)
    } finally {
      fs.closeSync(fd)
    }
    try {
      fs.renameSync(tmp, this.filePath)
    } catch (err) {
      // Windows can refuse replacing an existing destination in rare states.
      try {
        fs.rmSync(this.filePath, { force: true })
        fs.renameSync(tmp, this.filePath)
      } catch {
        try { fs.rmSync(tmp, { force: true }) } catch {}
        throw err
      }
    }
  }

  _save() {
    this._saveUnlocked()
  }

  all() {
    return this._withLock(() => {
      this._load()
      if (this.corrupted) return []
      return [...this.entries.values()].map(entry => ({ ...entry }))
    })
  }

  get(opKey) {
    return this._withLock(() => {
      this._load()
      if (this.corrupted) return null
      const entry = this.entries.get(opKey)
      return entry ? { ...entry } : null
    })
  }

  findByDeliveryId(deliveryId) {
    return this._withLock(() => {
      this._load()
      if (this.corrupted || !deliveryId) return null
      for (const entry of this.entries.values()) {
        if (entry.deliveryId === deliveryId) return { ...entry }
      }
      return null
    })
  }

  set(opKey, patch) {
    return this._withLock(() => {
      this._load()
      if (this.corrupted) throw new Error('share ledger corrupt; refusing writes')
      if (!opKey) throw new Error('opKey required')
      const previous = this.entries.get(opKey) || { opKey }
      const next = { ...previous, ...patch, opKey, updatedAt: this.now() }
      this.entries.set(opKey, next)
      this._saveUnlocked()
      return { ...next }
    })
  }

  createIfAbsent(opKey, initial = {}) {
    return this._withLock(() => {
      this._load()
      if (this.corrupted) throw new Error('share ledger corrupt; refusing writes')
      if (!opKey) throw new Error('opKey required')
      const existing = this.entries.get(opKey)
      if (existing) return { created: false, entry: { ...existing } }
      const next = { ...initial, opKey, updatedAt: this.now() }
      this.entries.set(opKey, next)
      this._saveUnlocked()
      return { created: true, entry: { ...next } }
    })
  }

  advance(opKey, patch) {
    return this._withLock(() => {
      this._load()
      if (this.corrupted) throw new Error('share ledger corrupt; refusing writes')
      if (!opKey) throw new Error('opKey required')
      const previous = this.entries.get(opKey) || { opKey }
      const next = { ...previous, ...patch, opKey, updatedAt: this.now() }
      const prevRank = SHARE_STAGE_RANK[previous.stage]
      const nextRank = SHARE_STAGE_RANK[patch.stage]
      if (patch.stage && prevRank != null && nextRank != null && prevRank > nextRank) {
        next.stage = previous.stage
        delete next.rejectedCode
        delete next.rejectedStatus
        delete next.retryAt
      }
      this.entries.set(opKey, next)
      this._saveUnlocked()
      return { ...next }
    })
  }

  // Atomically claim a hand-off across processes/instances. The claim is keyed
  // by delivery_id (not only the local operation key) so two different callers
  // can never both append the same Core delivery.
  claimForHandoff(opKey, deliveryId, patch = {}) {
    return this._withLock(() => {
      this._load()
      if (this.corrupted) throw new Error('share ledger corrupt; refusing writes')
      let target = opKey ? this.entries.get(opKey) : null
      if (!target && deliveryId) {
        for (const entry of this.entries.values()) {
          if (entry.deliveryId === deliveryId) { target = entry; break }
        }
      }
      if (!target) return null
      if (!deliveryId || target.deliveryId !== deliveryId) return null
      for (const entry of this.entries.values()) {
        if (entry.deliveryId !== deliveryId) continue
        if (entry.stage === 'handoff_claimed' || entry.stage === 'handoff_done' ||
            entry.outcomeStatus === 'handed_off' || entry.outcomeStatus === 'confirmed') {
          return null
        }
      }
      if (target.stage !== 'media_ready' || target.outcomeReported) return null
      const next = { ...target, ...patch, opKey: target.opKey, updatedAt: this.now() }
      this.entries.set(target.opKey, next)
      this._saveUnlocked()
      return { ...next }
    })
  }

  // Atomically move an unsent entry to a terminal/releasing stage only when it
  // is still in one of the allowed stages. Prevents cleanup from racing a
  // hand-off claim that already started appending.
  claimStage(opKey, allowedStages, patch = {}) {
    return this._withLock(() => {
      this._load()
      if (this.corrupted) throw new Error('share ledger corrupt; refusing writes')
      const target = this.entries.get(opKey)
      if (!target || target.outcomeReported) return null
      if (!Array.isArray(allowedStages) || !allowedStages.includes(target.stage)) return null
      const next = { ...target, ...patch, opKey, updatedAt: this.now() }
      this.entries.set(opKey, next)
      this._saveUnlocked()
      return { ...next }
    })
  }

  delete(opKey) {
    return this._withLock(() => {
      this._load()
      if (this.corrupted) throw new Error('share ledger corrupt; refusing writes')
      this.entries.delete(opKey)
      this._saveUnlocked()
    })
  }
}

async function requestJson(fetchImpl, url, { method = 'GET', token, body, idempotencyKey, timeoutMs = 3500 } = {}) {
  const headers = { accept: 'application/json' }
  if (token) headers.Authorization = `Bearer ${token}`
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  if (idempotencyKey) headers['Idempotency-Key'] = idempotencyKey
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

async function fetchMedia(fetchImpl, url, { token, timeoutMs = 8000 } = {}) {
  const headers = { accept: 'image/*' }
  if (token) headers.Authorization = `Bearer ${token}`
  let res
  try {
    res = await fetchImpl(url, {
      method: 'GET',
      headers,
      signal: AbortSignal.timeout(timeoutMs),
      redirect: 'error',
    })
  } catch {
    return { status: 0, ok: false, bytes: null, contentType: '', sha256Header: '', json: null }
  }
  if (!res.ok) {
    let json = null
    try {
      const text = await res.text()
      json = text ? JSON.parse(text) : null
    } catch {
      json = null
    }
    return { status: res.status, ok: false, bytes: null, contentType: '', sha256Header: '', json }
  }
  let bytes
  try {
    bytes = Buffer.from(await res.arrayBuffer())
  } catch {
    return { status: 0, ok: false, bytes: null, contentType: '', sha256Header: '', json: null }
  }
  return {
    status: res.status,
    ok: true,
    bytes,
    contentType: String(res.headers?.get?.('content-type') || '').split(';')[0].trim().toLowerCase(),
    sha256Header: String(res.headers?.get?.('x-content-sha256') || '').trim().toLowerCase(),
    json: null,
  }
}

function toolErrorFromHttp(status, json, { writeUncertain = false } = {}) {
  const serverCode = typeof json?.error?.code === 'string' ? json.error.code : ''
  const retryAt = typeof json?.error?.retry_at === 'string' && json.error.retry_at ? json.error.retry_at : ''
  const extra = retryAt ? { retry_at: retryAt } : {}
  if (status === 401) return toolError('authentication_required', 'contact_user_admin', false)
  if (status === 403) return toolError('forbidden', 'contact_user_admin', false)
  if (status === 404) return toolError('not_found', 'contact_user_admin', false)
  if (status === 410) {
    if (serverCode === 'media_missing') return toolError('media_missing', 'search_again', false)
    return toolError('stale_candidate', 'search_again', false)
  }
  if (status === 422 || status === 400) return toolError('invalid_argument', 'clarify', false)
  if (status === 409) {
    switch (serverCode) {
      case 'share_limit': return toolError('share_limit', 'continue_chat', false, extra)
      case 'sharing_paused': return toolError('sharing_paused', 'continue_chat', false, extra)
      case 'delivery_pending': return toolError('delivery_pending', 'continue_chat', false, extra)
      case 'resend_denied': return toolError('resend_denied', 'clarify', false)
      case 'context_changed': return toolError('context_changed', 'search_again', false)
      case 'stale_candidate':
      default:
        return toolError('stale_candidate', 'search_again', false)
    }
  }
  if (status === 429) return toolError('rate_limited', 'check_status', true, extra)
  if (status === 503 || status === 0) {
    return toolError('service_unavailable', writeUncertain ? 'check_status' : 'search_again', true)
  }
  return toolError('service_unavailable', writeUncertain ? 'check_status' : 'search_again', true)
}

function extensionForContentType(contentType) {
  switch (contentType) {
    case 'image/png': return '.png'
    case 'image/jpeg': return '.jpg'
    case 'image/webp': return '.webp'
    case 'image/gif': return '.gif'
    default: return ''
  }
}

function safeFileComponent(value) {
  return String(value || '').replace(/[^a-zA-Z0-9_-]/gu, '_').slice(0, 96)
}

function saveMediaBytes(shareMediaDir, deliveryId, bytes, ext) {
  if (!shareMediaDir) throw new Error('share media dir unavailable')
  fs.mkdirSync(shareMediaDir, { recursive: true })
  const finalPath = path.join(shareMediaDir, `${safeFileComponent(deliveryId)}${ext}`)
  const tmpPath = `${finalPath}.${process.pid}.${Date.now()}.tmp`
  const fd = fs.openSync(tmpPath, 'w')
  try {
    fs.writeSync(fd, bytes)
    fs.fsyncSync(fd)
  } finally {
    fs.closeSync(fd)
  }
  try {
    fs.renameSync(tmpPath, finalPath)
  } catch (err) {
    try {
      fs.rmSync(finalPath, { force: true })
      fs.renameSync(tmpPath, finalPath)
    } catch {
      try { fs.rmSync(tmpPath, { force: true }) } catch {}
      throw err
    }
  }
  return finalPath
}

export async function fetchAlbumState({ baseUrl, token, characterId, fetchImpl = localFetch, timeoutMs = 3500 }) {
  if (!baseUrl || !token || !characterId) return { ok: false, status: 0, json: null }
  const base = String(baseUrl).replace(/\/+$/u, '')
  const res = await requestJson(fetchImpl, `${base}/v2/characters/${encodeURIComponent(characterId)}/album`, {
    token, timeoutMs,
  })
  if (!res.ok || !res.json || typeof res.json !== 'object' || res.json.error) {
    return { ok: false, status: res.status, json: res.json }
  }
  const data = res.json.data && typeof res.json.data === 'object' ? res.json.data : {}
  const sharing = data.effective?.sharing || data.configured?.sharing || {}
  return {
    ok: true,
    status: res.status,
    revision: Number.isFinite(Number(data.revision)) ? Number(data.revision) : null,
    sharingEnabled: sharing.enabled !== false,
    data,
  }
}

export async function fetchAlbumVersionState({
  baseUrl, token, albumId, versionId, fetchImpl = localFetch, timeoutMs = 3500,
}) {
  if (!baseUrl || !token || !albumId || !versionId) return { ok: false, status: 0, json: null, available: false }
  const base = String(baseUrl).replace(/\/+$/u, '')
  const res = await requestJson(fetchImpl,
    `${base}/v2/albums/${encodeURIComponent(albumId)}/photos/search`,
    {
      method: 'POST', token,
      body: { version_id: versionId },
      timeoutMs,
    })
  if (!res.ok || !res.json || typeof res.json !== 'object' || res.json.error) {
    return { ok: false, status: res.status, json: res.json, available: false }
  }
  const data = res.json.data && typeof res.json.data === 'object' ? res.json.data : {}
  const items = Array.isArray(data.items) ? data.items : []
  const item = items.find(entry => entry && entry.version_id === versionId) || items[0] || null
  const available = data.match === 'exact' && Boolean(item) &&
    item.originality !== 'removed' && item.originality !== 'unknown'
  return { ok: true, status: res.status, match: data.match, item, available }
}

export function sharePayloadForItem({
  refs, sessionKey, albumId, item, versionId = '', photoId = '',
}) {
  if (!item || typeof item.delivery_id !== 'string' || !item.delivery_id) {
    return toolError('service_unavailable', 'check_status', true)
  }
  const deliveryRef = refs?.deliveryRefFor(sessionKey, albumId, item.delivery_id, {
    versionId: versionId || item.version_id || '',
    photoId: photoId || item.photo_id || '',
    status: typeof item.status === 'string' ? item.status : '',
  })
  if (!deliveryRef) return toolError('forbidden', 'contact_user_admin', false)
  const data = {
    delivery_ref: deliveryRef,
    status: typeof item.status === 'string' ? item.status : 'unknown',
    next_action: nextActionForShareStatus(item.status),
  }
  if (typeof item.evidence_level === 'string' && item.evidence_level) {
    data.evidence_level = item.evidence_level
  }
  if (typeof item.reason === 'string' && item.reason) data.reason = item.reason
  return { ok: true, data }
}

function buildShareRequestKey({ sessionKey, turn, candidateRef, resendOf }) {
  const digest = sha256Hex(JSON.stringify([sessionKey, turn, candidateRef, resendOf || '']))
  return `dsh-share-${digest.slice(0, 48)}`
}

async function fetchDeliveryByKeyOrId({
  baseUrl, token, albumId, requestKey = '', deliveryId = '', fetchImpl = localFetch, timeoutMs = 3500,
}) {
  const base = String(baseUrl).replace(/\/+$/u, '')
  const query = requestKey
    ? `request_key=${encodeURIComponent(requestKey)}`
    : `delivery_id=${encodeURIComponent(deliveryId)}`
  const res = await requestJson(fetchImpl,
    `${base}/v2/albums/${encodeURIComponent(albumId)}/deliveries?${query}`,
    { token, timeoutMs })
  if (!res.ok || !res.json || res.json.error) {
    return { ok: false, status: res.status, json: res.json, item: null }
  }
  const items = Array.isArray(res.json.data?.items) ? res.json.data.items : []
  return { ok: true, status: res.status, json: res.json, item: items.length > 0 ? items[0] : null }
}

export async function reportAlbumShareOutcome({
  baseUrl, token, albumId, deliveryId, outcome, evidence, observedAtMs = Date.now(),
  fetchImpl = localFetch, timeoutMs = 3500, idempotencyKey = '',
}) {
  if (!baseUrl || !token || !albumId || !deliveryId) {
    return { status: 0, ok: false, json: null }
  }
  const base = String(baseUrl).replace(/\/+$/u, '')
  const key = idempotencyKey || outcomeKeyFor(deliveryId, outcome, evidence)
  return await requestJson(fetchImpl,
    `${base}/v2/albums/${encodeURIComponent(albumId)}/deliveries/${encodeURIComponent(deliveryId)}/outcomes`,
    {
      method: 'POST', token, body: {
        outcome,
        evidence,
        observed_at: new Date(observedAtMs).toISOString(),
      },
      idempotencyKey: key,
      timeoutMs,
    })
}

export async function executeAlbumShare({
  args, token, configuredAlbumId = '', baseUrl, fetchImpl = localFetch,
  sessionKey = '', refs, ledger, turn = null, now = () => Date.now(),
  shareMediaDir = '', mediaMode = 'same_machine_local',
  timeoutMs = 3500, onPending = null, logWarn = () => {}, allowMedia = true, appendMode = 'synthetic_step',
} = {}) {
  const validated = validateAlbumShareArgs(args)
  if (!validated.ok) return validated.payload
  if (allowMedia === false || appendMode === 'prompt_hint_only') {
    return toolError('forbidden', 'continue_chat', false)
  }
  const trustedSession = nonEmptyString(sessionKey)
  if (!trustedSession) return toolError('authentication_required', 'contact_user_admin', false)
  if (typeof token !== 'string' || !token.trim() || typeof baseUrl !== 'string' || !baseUrl.trim()) {
    return toolError('authentication_required', 'contact_user_admin', false)
  }
  if (!refs || typeof refs.lookupCandidate !== 'function' || typeof refs.lookupDelivery !== 'function') {
    return toolError('service_unavailable', 'contact_user_admin', false)
  }
  if (!ledger || typeof ledger.set !== 'function' || typeof ledger.get !== 'function') {
    return toolError('service_unavailable', 'contact_user_admin', false)
  }
  if (mediaMode === 'remote_ephemeral_url') {
    // R12 returns authenticated bytes; the remote ephemeral URL mode has no
    // configured host media route yet, so fail closed without reserving.
    return toolError('service_unavailable', 'contact_user_admin', false)
  }
  if (!Number.isSafeInteger(turn)) {
    logWarn('share_turn_missing')
    return toolError('service_unavailable', 'continue_chat', false)
  }
  const base = String(baseUrl).replace(/\/+$/u, '')
  const cleanToken = token.trim()
  const candidate = refs.lookupCandidate(trustedSession, validated.args.candidate_ref)
  if (!candidate) return toolError('stale_candidate', 'search_again', false)
  if (configuredAlbumId && candidate.albumId !== configuredAlbumId) {
    return toolError('forbidden', 'contact_user_admin', false)
  }
  let resendDelivery = null
  if (validated.args.resend_of) {
    resendDelivery = refs.lookupDelivery(trustedSession, validated.args.resend_of)
    if (!resendDelivery) return toolError('resend_denied', 'clarify', false)
    if (resendDelivery.albumId !== candidate.albumId ||
        (resendDelivery.versionId && resendDelivery.versionId !== candidate.versionId)) {
      return toolError('stale_candidate', 'search_again', false)
    }
    if (resendDelivery.canResend === false) {
      return toolError('resend_denied', 'clarify', false)
    }
  }
  const kind = resendDelivery ? 'resend' : candidate.kind
  if (!resendDelivery) {
    if (candidate.deliveryId || candidate.history === 'shared') {
      // An original candidate cannot omit its resend evidence and pose as new.
      return toolError('stale_candidate', 'search_again', false)
    }
    if (kind !== 'daily' && kind !== 'try_on') {
      return toolError('stale_candidate', 'search_again', false)
    }
  }
  const sourceDeliveryId = resendDelivery ? resendDelivery.deliveryId : ''

  // Verify the host identity still authorizes the target album/character.
  const me = await requestJson(fetchImpl, `${base}/v2/me`, { token: cleanToken, timeoutMs })
  if (!me.ok || !me.json || typeof me.json !== 'object' || me.json.error) {
    return toolErrorFromHttp(me.status, me.json)
  }
  const rows = Array.isArray(me.json.data?.characters) ? me.json.data.characters : []
  const albumRow = rows.find(row => row && row.album_id === candidate.albumId)
  if (!albumRow) return toolError('forbidden', 'contact_user_admin', false)
  if (candidate.characterId && albumRow.character_id !== candidate.characterId) {
    return toolError('forbidden', 'contact_user_admin', false)
  }
  const characterId = albumRow.character_id
  const albumState = await fetchAlbumState({
    baseUrl: base, token: cleanToken, characterId, fetchImpl, timeoutMs,
  })
  if (!albumState.ok) return toolErrorFromHttp(albumState.status, albumState.json)
  if (!albumState.sharingEnabled) {
    return toolError('sharing_paused', 'continue_chat', false)
  }
  const expectedRevision = candidate.contextRevision != null && Number.isFinite(Number(candidate.contextRevision))
    ? Number(candidate.contextRevision)
    : albumState.revision
  const sessionRef = sessionRefFor(trustedSession)
  if (!sessionRef) return toolError('authentication_required', 'contact_user_admin', false)
  const opKey = buildShareRequestKey({
    sessionKey: trustedSession, turn,
    candidateRef: validated.args.candidate_ref, resendOf: validated.args.resend_of,
  })

  const advanceLedger = (key, patch) => (
    typeof ledger.advance === 'function' ? ledger.advance(key, patch) : ledger.set(key, patch)
  )
  const claimLedgerStage = (key, stages, patch) => {
    if (typeof ledger.claimStage === 'function') return ledger.claimStage(key, stages, patch)
    const cur = ledger.get(key)
    if (!cur || cur.outcomeReported || !stages.includes(cur.stage)) return null
    return ledger.set(key, patch)
  }

  const intentFailure = err => {
    logWarn(diagnostic('share_ledger_intent_failed', err))
    return toolError('service_unavailable', 'continue_chat', false)
  }
  let existing
  try { existing = ledger.get(opKey) } catch (err) { return intentFailure(err) }
  if (existing) {
    if (existing.stage === 'rejected') {
      const mapped = toolErrorFromHttp(existing.rejectedStatus || 409, {
        error: { code: existing.rejectedCode || 'stale_candidate', retry_at: existing.retryAt || '' },
      }, { writeUncertain: false })
      return mapped
    }
    if (existing.deliveryId) {
      const lookup = await fetchDeliveryByKeyOrId({
        baseUrl: base, token: cleanToken, albumId: candidate.albumId,
        deliveryId: existing.deliveryId, fetchImpl, timeoutMs,
      })
      if (lookup.ok && lookup.item) {
        return sharePayloadForItem({
          refs, sessionKey: trustedSession, albumId: candidate.albumId,
          item: lookup.item, versionId: candidate.versionId, photoId: candidate.photoId,
        })
      }
      if (lookup.status === 403 || lookup.status === 404) {
        return toolErrorFromHttp(lookup.status, lookup.json)
      }
      return toolError('service_unavailable', 'check_status', true)
    }
    if (existing.stage === 'submitting') {
      const recovered = await fetchDeliveryByKeyOrId({
        baseUrl: base, token: cleanToken, albumId: candidate.albumId,
        requestKey: opKey, fetchImpl, timeoutMs,
      })
      if (!recovered.ok) return toolError('service_unavailable', 'check_status', true)
      if (recovered.item) {
        try {
          advanceLedger(opKey, {
            deliveryId: recovered.item.delivery_id,
            stage: 'reserved',
            leaseExpiresMs: Date.parse(recovered.item.lease_expires_at || '') || null,
          })
        } catch {}
        return sharePayloadForItem({
          refs, sessionKey: trustedSession, albumId: candidate.albumId,
          item: recovered.item, versionId: candidate.versionId, photoId: candidate.photoId,
        })
      }
      // No delivery was committed under this key; it is safe to reuse the
      // same deterministic key for a fresh reservation.
    }
  }

  // Persist the intent before the external write so a crash can be recovered
  // and never resends blindly. The first writer wins atomically across host
  // instances sharing the same ledger file.
  const intentPatch = {
    opKey,
    sessionKey: trustedSession,
    sessionRef,
    albumId: candidate.albumId,
    characterId,
    versionId: candidate.versionId,
    photoId: candidate.photoId || '',
    kind,
    sourceDeliveryId,
    turn,
    stage: 'submitting',
    expectedContextRevision: expectedRevision,
    outcomeReported: false,
  }
  try {
    if (typeof ledger.createIfAbsent === 'function') {
      const begun = ledger.createIfAbsent(opKey, intentPatch)
      if (!begun?.created) {
        const raced = begun?.entry || ledger.get(opKey)
        if (raced?.stage === 'rejected') {
          return toolErrorFromHttp(raced.rejectedStatus || 409, {
            error: { code: raced.rejectedCode || 'stale_candidate', retry_at: raced.retryAt || '' },
          }, { writeUncertain: false })
        }
        if (raced?.deliveryId) {
          const lookup = await fetchDeliveryByKeyOrId({
            baseUrl: base, token: cleanToken, albumId: candidate.albumId,
            deliveryId: raced.deliveryId, fetchImpl, timeoutMs,
          })
          if (lookup.ok && lookup.item) {
            return sharePayloadForItem({
              refs, sessionKey: trustedSession, albumId: candidate.albumId,
              item: lookup.item, versionId: candidate.versionId, photoId: candidate.photoId,
            })
          }
          if (lookup.status === 403 || lookup.status === 404) {
            return toolErrorFromHttp(lookup.status, lookup.json)
          }
          return toolError('service_unavailable', 'check_status', true)
        }
      }
    } else {
      ledger.set(opKey, intentPatch)
    }
  } catch (err) {
    return intentFailure(err)
  }

  const createBody = {
    version_id: candidate.versionId,
    kind,
    session_ref: sessionRef,
  }
  if (sourceDeliveryId) createBody.source_delivery_id = sourceDeliveryId
  if (expectedRevision != null) createBody.expected_context_revision = expectedRevision
  const createRes = await requestJson(fetchImpl,
    `${base}/v2/albums/${encodeURIComponent(candidate.albumId)}/deliveries`,
    {
      method: 'POST', token: cleanToken, body: createBody,
      idempotencyKey: opKey, timeoutMs,
    })
  if (!createRes.ok || !createRes.json || typeof createRes.json !== 'object' || createRes.json.error) {
    if (createRes.status >= 400 && createRes.status < 500 && createRes.status !== 429) {
      const code = typeof createRes.json?.error?.code === 'string' ? createRes.json.error.code : 'stale_candidate'
      const retryAt = typeof createRes.json?.error?.retry_at === 'string' ? createRes.json.error.retry_at : ''
      try { claimLedgerStage(opKey, ['submitting'], { stage: 'rejected', rejectedCode: code, rejectedStatus: createRes.status, retryAt }) } catch {}
      return toolErrorFromHttp(createRes.status, createRes.json, { writeUncertain: false })
    }
    // Uncertain write: check the original request key before ever retrying.
    const lookup = await fetchDeliveryByKeyOrId({
      baseUrl: base, token: cleanToken, albumId: candidate.albumId,
      requestKey: opKey, fetchImpl, timeoutMs,
    })
    if (lookup.ok && lookup.item) {
      try {
        advanceLedger(opKey, {
          deliveryId: lookup.item.delivery_id,
          stage: 'reserved',
          leaseExpiresMs: Date.parse(lookup.item.lease_expires_at || '') || null,
        })
      } catch {}
      return sharePayloadForItem({
        refs, sessionKey: trustedSession, albumId: candidate.albumId,
        item: lookup.item, versionId: candidate.versionId, photoId: candidate.photoId,
      })
    }
    return toolError('service_unavailable', 'check_status', true)
  }
  const deliveryData = createRes.json.data || {}
  const deliveryId = typeof deliveryData.delivery_id === 'string' ? deliveryData.delivery_id : ''
  if (!deliveryId) return toolError('service_unavailable', 'check_status', true)
  const leaseExpiresMs = Date.parse(deliveryData.lease_expires_at || '') || (now() + 5 * 60 * 1000)
  try {
    advanceLedger(opKey, {
      deliveryId,
      stage: 'reserved',
      leaseExpiresMs,
      versionId: deliveryData.version_id || candidate.versionId,
      status: deliveryData.status || 'reserved',
    })
  } catch {
    // Cannot persist dedupe state: release the unsent reservation and stop.
    try {
      const ev = buildOutcomeEvidence({
        sessionRef, versionId: candidate.versionId, reason: 'host_ledger_failed',
      })
      await reportAlbumShareOutcome({
        baseUrl: base, token: cleanToken, albumId: candidate.albumId, deliveryId,
        outcome: 'released', evidence: ev, observedAtMs: now(), fetchImpl, timeoutMs,
      })
    } catch {}
    return toolError('service_unavailable', 'contact_user_admin', false)
  }

  // Fetch the exact immutable version bytes through R12 (never via R17).
  const mediaRes = await fetchMedia(fetchImpl,
    `${base}/v2/albums/${encodeURIComponent(candidate.albumId)}/deliveries/${encodeURIComponent(deliveryId)}/media`,
    { token: cleanToken, timeoutMs: Math.max(timeoutMs * 2, 5000) })
  if (!mediaRes.ok || !mediaRes.bytes || mediaRes.bytes.length === 0) {
    const failureReason = mediaRes.status === 0
      ? 'media_fetch_failed'
      : (mediaRes.json?.error?.code === 'media_missing' ? 'media_missing' : 'attachment_rejected')
    try {
      const ev = buildOutcomeEvidence({
        sessionRef, versionId: candidate.versionId, reason: failureReason,
      })
      const observedAt = now()
      const report = await reportAlbumShareOutcome({
        baseUrl: base, token: cleanToken, albumId: candidate.albumId, deliveryId,
        outcome: 'released', evidence: ev, observedAtMs: observedAt, fetchImpl, timeoutMs,
      })
      claimLedgerStage(opKey, ['reserved'], {
        stage: 'handoff_released', outcomeStatus: 'released', outcomeEvidence: ev,
        observedAtMs: observedAt, outcomeReported: report.status === 200,
      })
    } catch {}
    if (mediaRes.status === 0 || mediaRes.status >= 500 || mediaRes.status === 429) {
      return toolError('service_unavailable', 'check_status', true)
    }
    return toolErrorFromHttp(mediaRes.status, mediaRes.json)
  }
  const mediaBytes = mediaRes.bytes
  const mediaSha256 = sha256Hex(mediaBytes)
  if (mediaRes.sha256Header && mediaRes.sha256Header !== mediaSha256) {
    try {
      const ev = buildOutcomeEvidence({ sessionRef, versionId: candidate.versionId, reason: 'attachment_rejected' })
      const observedAt = now()
      await reportAlbumShareOutcome({
        baseUrl: base, token: cleanToken, albumId: candidate.albumId, deliveryId,
        outcome: 'released', evidence: ev, observedAtMs: observedAt, fetchImpl, timeoutMs,
      })
      claimLedgerStage(opKey, ['reserved'], { stage: 'handoff_released', outcomeStatus: 'released', outcomeEvidence: ev, observedAtMs: observedAt, outcomeReported: true })
    } catch {}
    return toolError('media_missing', 'search_again', false)
  }
  const ext = extensionForContentType(mediaRes.contentType)
  if (!ext) {
    try {
      const ev = buildOutcomeEvidence({ sessionRef, versionId: candidate.versionId, reason: 'attachment_rejected' })
      const observedAt = now()
      await reportAlbumShareOutcome({
        baseUrl: base, token: cleanToken, albumId: candidate.albumId, deliveryId,
        outcome: 'released', evidence: ev, observedAtMs: observedAt, fetchImpl, timeoutMs,
      })
      claimLedgerStage(opKey, ['reserved'], { stage: 'handoff_released', outcomeStatus: 'released', outcomeEvidence: ev, observedAtMs: observedAt, outcomeReported: true })
    } catch {}
    return toolError('media_missing', 'search_again', false)
  }
  let mediaPath
  try {
    mediaPath = saveMediaBytes(shareMediaDir, deliveryId, mediaBytes, ext)
  } catch (err) {
    logWarn(diagnostic('share_media_save_failed', err))
    try {
      const ev = buildOutcomeEvidence({ sessionRef, versionId: candidate.versionId, reason: 'attachment_rejected' })
      const observedAt = now()
      await reportAlbumShareOutcome({
        baseUrl: base, token: cleanToken, albumId: candidate.albumId, deliveryId,
        outcome: 'released', evidence: ev, observedAtMs: observedAt, fetchImpl, timeoutMs,
      })
      claimLedgerStage(opKey, ['reserved'], { stage: 'handoff_released', outcomeStatus: 'released', outcomeEvidence: ev, observedAtMs: observedAt, outcomeReported: true })
    } catch {}
    return toolError('service_unavailable', 'continue_chat', false)
  }
  try {
    advanceLedger(opKey, {
      stage: 'media_ready',
      mediaPath,
      mediaSha256,
      mediaType: mediaRes.contentType,
      leaseExpiresMs,
    })
  } catch {
    try {
      const ev = buildOutcomeEvidence({
        sessionRef, attachmentSha256: mediaSha256, versionId: candidate.versionId, reason: 'host_ledger_failed',
      })
      const observedAt = now()
      await reportAlbumShareOutcome({
        baseUrl: base, token: cleanToken, albumId: candidate.albumId, deliveryId,
        outcome: 'released', evidence: ev, observedAtMs: observedAt, fetchImpl, timeoutMs,
      })
    } catch {}
    return toolError('service_unavailable', 'contact_user_admin', false)
  }
  const deliveryRef = refs.deliveryRefFor(trustedSession, candidate.albumId, deliveryId, {
    versionId: candidate.versionId, photoId: candidate.photoId || '', status: 'reserved', canResend: false,
  })
  if (typeof onPending === 'function') {
    onPending({
      opKey, deliveryId, deliveryRef,
      albumId: candidate.albumId,
      characterId,
      versionId: candidate.versionId,
      photoId: candidate.photoId || '',
      sessionKey: trustedSession,
      sessionRef,
      turn,
      kind,
      sourceDeliveryId,
      mediaPath,
      mediaSha256,
      mediaType: mediaRes.contentType,
      mediaMode,
      leaseExpiresMs,
      expectedContextRevision: expectedRevision,
      altText: '照片',
    })
  }
  return {
    ok: true,
    data: {
      delivery_ref: deliveryRef,
      status: 'reserved',
      next_action: 'continue_chat',
    },
  }
}
/**
 * Restart recovery for persisted share entries. Only local host steps are
 * retried: a reservation that was never handed off is released; an entry that
 * crossed the handoff claim barrier without a recorded result becomes unknown
 * (never re-appended); a completed handoff re-reports its original evidence.
 */
export async function recoverAlbumShares({
  ledger, token, baseUrl, fetchImpl = localFetch, now = () => Date.now(),
  timeoutMs = 3500, logWarn = () => {},
} = {}) {
  if (!ledger || typeof ledger.all !== 'function' || !token || !baseUrl) {
    return { checked: 0, reported: 0 }
  }
  const base = String(baseUrl).replace(/\/+$/u, '')
  const cleanToken = String(token || '').trim()
  if (!cleanToken) return { checked: 0, reported: 0 }
  const entries = ledger.all().filter(entry =>
    entry && !entry.outcomeReported && entry.stage !== 'rejected' && entry.stage !== 'aborted')
  let reported = 0
  for (const original of entries) {
    let working = { ...original }
    try {
      if (!working.deliveryId && working.stage === 'submitting' && working.opKey && working.albumId) {
        const lookup = await fetchDeliveryByKeyOrId({
          baseUrl: base, token: cleanToken, albumId: working.albumId,
          requestKey: working.opKey, fetchImpl, timeoutMs,
        })
        if (!lookup.ok) continue
        if (!lookup.item) {
          ledger.set(working.opKey, { stage: 'aborted', outcomeReported: true })
          continue
        }
        working = {
          ...working,
          deliveryId: lookup.item.delivery_id,
          stage: lookup.item.status === 'reserved' || lookup.item.status === 'unknown' ? 'reserved' : working.stage,
        }
        ledger.set(working.opKey, {
          deliveryId: working.deliveryId,
          stage: working.stage,
          leaseExpiresMs: Date.parse(lookup.item.lease_expires_at || '') || working.leaseExpiresMs || null,
        })
      }
      if (!working.deliveryId || !working.albumId) continue
      let outcome = ''
      let evidence = null
      if (working.stage === 'handoff_done' || working.outcomeStatus === 'confirmed' || working.outcomeStatus === 'handed_off') {
        // DSH has no final-channel receipt capability: recovery never reports
        // confirmed/channel and never upgrades the evidence level. Entries
        // already reported to Core were filtered out above and are never
        // rewritten; a legacy unreported record that claimed confirmed/channel
        // is re-reported at most as handed_off/best_effort.
        outcome = 'handed_off'
        evidence = working.outcomeEvidence || buildOutcomeEvidence({
          sessionRef: working.sessionRef,
          attachmentSha256: working.mediaSha256,
          versionId: working.versionId,
          messageRef: working.messageRef,
        })
      } else if (working.stage === 'handoff_claimed') {
        outcome = 'unknown'
        evidence = working.outcomeEvidence || buildOutcomeEvidence({
          sessionRef: working.sessionRef,
          attachmentSha256: working.mediaSha256,
          versionId: working.versionId,
          reason: 'process_interrupted_during_handoff',
        })
      } else if (working.stage === 'handoff_unknown' || working.outcomeStatus === 'unknown') {
        outcome = 'unknown'
        evidence = working.outcomeEvidence || buildOutcomeEvidence({
          sessionRef: working.sessionRef,
          attachmentSha256: working.mediaSha256,
          versionId: working.versionId,
          reason: 'process_interrupted_during_handoff',
        })
      } else if (working.stage === 'media_ready' || working.stage === 'reserved' ||
          working.stage === 'handoff_releasing' || working.stage === 'handoff_released' ||
          working.outcomeStatus === 'released') {
        outcome = 'released'
        evidence = working.outcomeEvidence || buildOutcomeEvidence({
          sessionRef: working.sessionRef,
          attachmentSha256: working.mediaSha256,
          versionId: working.versionId,
          reason: working.reason || 'process_interrupted',
        })
      } else {
        continue
      }
      const observedAtMs = Number.isFinite(Number(working.observedAtMs)) ? Number(working.observedAtMs) : now()
      const report = await reportAlbumShareOutcome({
        baseUrl: base, token: cleanToken, albumId: working.albumId,
        deliveryId: working.deliveryId, outcome, evidence, observedAtMs,
        fetchImpl, timeoutMs,
      })
      if (report.ok || report.status === 200) {
        ledger.set(working.opKey, {
          outcomeStatus: outcome,
          outcomeEvidence: evidence,
          observedAtMs,
          outcomeReported: true,
          ...(outcome === 'handed_off' ? { evidenceLevel: 'best_effort' } : {}),
        })
        reported += 1
      } else if (report.status === 409 || report.status === 422 || report.status === 403 || report.status === 404) {
        // Revoked/terminal/conflict: keep local evidence and stop repeating;
        // recovery never bypasses current authorization.
        ledger.set(working.opKey, { outcomeReported: true, recoveryStatus: report.status })
        logWarn(`Share recovery stopped for ${working.deliveryId} with status ${report.status}`)
      }
    } catch (err) {
      logWarn(`Share recovery failed for ${working.opKey || working.deliveryId}: ${err?.message || err}`)
    }
  }
  return { checked: entries.length, reported }
}
