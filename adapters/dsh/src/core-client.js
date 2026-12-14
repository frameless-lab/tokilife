/**
 * Feiyu Core HTTP API v1 (contract revision v1-r2) Client & Mock Client.
 *
 * Strictly aligned with the repository's docs/CORE_HTTP_API_CONTRACT.md
 * (revision: v1-r2, SHA-256: dc91ef89d1c778551c69889a306b947bd491bffdd97ad4732935ab61b95d988b).
 */

export const CONTRACT_STATUS = 'ALIGNED_WITH_V1_R2'
export const CONTRACT_REVISION = 'v1-r2'
export const CONTRACT_SHA256 = 'dc91ef89d1c778551c69889a306b947bd491bffdd97ad4732935ab61b95d988b'

export const DEFAULT_CORE_BASE_URL = 'http://127.0.0.1:7866'

export const DeliveryStatus = Object.freeze({
  RESERVED: 'RESERVED',
  UNKNOWN: 'UNKNOWN',
  CONFIRMED: 'CONFIRMED',
  RELEASED: 'RELEASED',
})

export const CORE_ENDPOINTS = Object.freeze({
  healthz: '/healthz',
  evaluate: '/v1/life/evaluate',
  deliveryStatus: (deliveryId) => `/v1/deliveries/${encodeURIComponent(deliveryId)}`,
  confirmDelivery: (deliveryId) => `/v1/deliveries/${encodeURIComponent(deliveryId)}/confirm`,
  releaseDelivery: (deliveryId) => `/v1/deliveries/${encodeURIComponent(deliveryId)}/release`,
  unknownDelivery: (deliveryId) => `/v1/deliveries/${encodeURIComponent(deliveryId)}/unknown`,
})

/**
 * Resolve a signed relative (or same-origin absolute) `media_url` against `baseUrl`,
 * preserving exact path encoding and query parameters.
 * @param {string | null | undefined} mediaUrl
 * @param {string} baseUrl
 * @returns {string | null}
 */
export function resolveSignedMediaUrl(mediaUrl, baseUrl) {
  if (typeof mediaUrl !== 'string' || mediaUrl.trim().length === 0) return null
  const trimmed = mediaUrl.trim()
  if (trimmed !== mediaUrl) return null
  try {
    const base = new URL(baseUrl)
    // Preserve exact relative encoding/query by joining against base.origin.
    const resolved = trimmed.startsWith('/')
      ? new URL(`${base.origin}${trimmed}`)
      : new URL(trimmed, base.origin)
    return resolved.href
  } catch {
    return null
  }
}

/**
 * Combine an optional caller AbortSignal with a hard millisecond timeout.
 * @param {number} timeoutMs
 * @param {AbortSignal | undefined} parentSignal
 * @returns {{ signal: AbortSignal, cleanup: () => void }}
 */
function createTimedSignal(timeoutMs, parentSignal) {
  const controller = new AbortController()
  const onParentAbort = () => controller.abort(parentSignal?.reason ?? new Error('aborted'))
  if (parentSignal) {
    if (parentSignal.aborted) {
      controller.abort(parentSignal.reason ?? new Error('aborted'))
      return { signal: controller.signal, cleanup: () => {} }
    }
    parentSignal.addEventListener('abort', onParentAbort, { once: true })
  }
  const timer = setTimeout(() => {
    controller.abort(new Error(`timeout after ${timeoutMs}ms`))
  }, Math.max(50, Number(timeoutMs) || 1500))
  timer.unref?.()
  return {
    signal: controller.signal,
    cleanup: () => {
      clearTimeout(timer)
      parentSignal?.removeEventListener('abort', onParentAbort)
    },
  }
}

/**
 * Parse the `Idempotency-Replayed` HTTP response header (`'true'` / `'false'`).
 * @param {Headers | Record<string, string> | undefined} headers
 * @returns {boolean}
 */
function parseIdempotencyReplayed(headers) {
  if (!headers) return false
  const raw = typeof headers.get === 'function'
    ? headers.get('idempotency-replayed')
    : (headers['idempotency-replayed'] ?? headers['Idempotency-Replayed'])
  return String(raw || '').trim().toLowerCase() === 'true'
}

/**
 * Normalize a Core v1-r2 `POST /v1/life/evaluate` response into plugin-internal shape.
 * @param {Record<string, any>} raw
 * @param {{ baseUrl: string, replayed?: boolean }} meta
 */
export function normalizeEvaluateResponse(raw, meta) {
  const data = raw && typeof raw === 'object' ? raw : {}
  const ok = data.ok === true
  const shouldSendImage = data.should_send_image === true
  const relativeMediaUrl = typeof data.media_url === 'string' && data.media_url.length > 0 ? data.media_url : null
  const absoluteMediaUrl = relativeMediaUrl ? resolveSignedMediaUrl(relativeMediaUrl, meta.baseUrl) : null
  const relativeOpaqueMediaUrl =
    typeof data.opaque_media_url === 'string' && data.opaque_media_url.length > 0 ? data.opaque_media_url : null
  const absoluteOpaqueMediaUrl = relativeOpaqueMediaUrl
    ? resolveSignedMediaUrl(relativeOpaqueMediaUrl, meta.baseUrl)
    : null

  return {
    ok,
    httpOk: true,
    replayed: Boolean(meta.replayed),
    room: data.room ?? null,
    timeSlot: data.time_slot ?? null,
    dailyOutfit: data.daily_outfit ?? null,
    activity: data.activity ?? '',
    activeEvent: data.active_event ?? null,
    sceneTag: data.scene_tag ?? null,
    itemId: data.item_id ?? null,
    mediaType: data.media_type ?? null,
    isSticky: Boolean(data.is_sticky),
    message: data.message ?? '',
    promptContext: String(data.prompt_context ?? '').trim(),
    shouldSendImage,
    deliveryId: typeof data.delivery_id === 'string' && data.delivery_id.length > 0 ? data.delivery_id : null,
    mediaUrl: absoluteMediaUrl,
    opaqueMediaUrl: absoluteOpaqueMediaUrl,
    rawMediaUrl: relativeMediaUrl,
    verifiedLocalPath:
      typeof data.verified_local_path === 'string' && data.verified_local_path.length > 0
        ? data.verified_local_path
        : null,
    blockingDeliveryId:
      typeof data.blocking_delivery_id === 'string' && data.blocking_delivery_id.length > 0
        ? data.blocking_delivery_id
        : null,
    altText: String(data.activity || data.message || '日常照片').trim() || '日常照片',
    raw: data,
  }
}

/**
 * Parse a v1-r2 Delivery operation response (`confirm`, `release`, `unknown`, `GET`).
 * @param {Record<string, any>} json
 */
function normalizeDeliveryPayload(json) {
  const data = json && typeof json === 'object' ? json : {}
  const rawStatus = typeof data.status === 'string' ? data.status.toUpperCase() : ''
  return {
    deliveryId: data.delivery_id ?? null,
    characterId: data.character_id ?? null,
    requestId: data.request_id ?? null,
    itemId: data.item_id ?? null,
    status: Object.values(DeliveryStatus).includes(rawStatus) ? rawStatus : null,
    updatedAt: data.updated_at ?? null,
    raw: data,
  }
}

/**
 * HTTP client strictly implementing Feiyu Core HTTP API v1 (v1-r2).
 * Always fails safely into structured objects; never throws uncaught errors.
 */
export class CoreHttpClient {
  /**
   * @param {{
   *   baseUrl?: string,
   *   authToken?: string,
   *   evaluateTimeoutMs?: number,
   *   deliveryTimeoutMs?: number,
   *   mediaProbeTimeoutMs?: number,
   *   fetchImpl?: typeof fetch,
   * }} [options]
   */
  constructor(options = {}) {
    this.baseUrl = String(options.baseUrl || DEFAULT_CORE_BASE_URL).replace(/\/+$/u, '')
    this.authToken = typeof options.authToken === 'string' ? options.authToken : ''
    this.evaluateTimeoutMs = Number(options.evaluateTimeoutMs) || 1500
    this.deliveryTimeoutMs = Number(options.deliveryTimeoutMs) || 1500
    this.mediaProbeTimeoutMs = Number(options.mediaProbeTimeoutMs) || 1000
    this.fetchImpl = options.fetchImpl ?? globalThis.fetch
  }

  _authHeaders(extra = {}) {
    const headers = { accept: 'application/json', ...extra }
    if (this.authToken && !this.authToken.startsWith('${credential:')) {
      headers.authorization = `Bearer ${this.authToken}`
    }
    return headers
  }

  async healthz({ signal } = {}) {
    const timed = createTimedSignal(this.evaluateTimeoutMs, signal)
    try {
      const res = await this.fetchImpl(`${this.baseUrl}${CORE_ENDPOINTS.healthz}`, {
        method: 'GET',
        headers: this._authHeaders(),
        signal: timed.signal,
      })
      if (!res.ok) return { ok: false, status: res.status }
      const json = await res.json().catch(() => null)
      return { ok: Boolean(json?.ok === true), status: res.status, raw: json }
    } catch (error) {
      return { ok: false, status: 0, error: String(error?.message || error) }
    } finally {
      timed.cleanup()
    }
  }

  /**
   * Call `POST /v1/life/evaluate` with exact v1-r2 request fields.
   * @param {{
   *   characterId: string,
   *   requestId: string,
   *   userText?: string,
   *   allowMedia?: boolean,
   *   includeVerifiedLocalPath?: boolean,
   *   ownerId?: string,
   *   signal?: AbortSignal,
   * }} params
   */
  async evaluate({
    characterId,
    requestId,
    userText = '',
    allowMedia = true,
    includeVerifiedLocalPath = false,
    mode, scene_hint, outfit_hint, occasion, prefer_gif,
    ownerId,
    signal,
  }) {
    const timed = createTimedSignal(this.evaluateTimeoutMs, signal)
    const body = {
      character_id: characterId,
      request_id: requestId,
      user_text: String(userText ?? ''),
      allow_media: Boolean(allowMedia),
      include_verified_local_path: Boolean(includeVerifiedLocalPath),
      mode, scene_hint, outfit_hint, occasion, prefer_gif,
    }
    if (typeof ownerId === 'string' && ownerId.trim().length > 0) {
      body.owner_id = ownerId.trim()
    }

    try {
      const res = await this.fetchImpl(`${this.baseUrl}${CORE_ENDPOINTS.evaluate}`, {
        method: 'POST',
        headers: this._authHeaders({ 'content-type': 'application/json' }),
        body: JSON.stringify(body),
        signal: timed.signal,
      })
      if (!res.ok) {
        return {
          ok: false,
          httpOk: false,
          status: res.status,
          reason: `http_${res.status}`,
        }
      }
      const json = await res.json()
      const replayed = parseIdempotencyReplayed(res.headers)
      return normalizeEvaluateResponse(json, { baseUrl: this.baseUrl, replayed })
    } catch (error) {
      const msg = String(error?.message || error)
      const isTimeout = msg.includes('timeout') || error?.name === 'AbortError'
      return {
        ok: false,
        httpOk: false,
        status: 0,
        reason: isTimeout ? 'timeout' : 'network_error',
        error: msg,
      }
    } finally {
      timed.cleanup()
    }
  }

  /**
   * Internal helper for body-less delivery transition POSTs (`/confirm`, `/release`, `/unknown`).
   * @param {string} path
   * @param {string} expectedStatus
   * @param {AbortSignal | undefined} signal
   */
  async _postDeliveryTransition(path, expectedStatus, signal) {
    const timed = createTimedSignal(this.deliveryTimeoutMs, signal)
    try {
      // Per Core HTTP API v1-r2: confirm / release / unknown take NO request body.
      const res = await this.fetchImpl(`${this.baseUrl}${path}`, {
        method: 'POST',
        headers: this._authHeaders(),
        signal: timed.signal,
      })
      if (res.ok) {
        const json = await res.json().catch(() => null)
        const parsed = normalizeDeliveryPayload(json)
        return {
          outcome: 'ok',
          status: parsed.status ?? expectedStatus,
          httpStatus: res.status,
          delivery: parsed,
        }
      }
      if (res.status === 409) {
        return { outcome: 'conflict', status: null, httpStatus: 409 }
      }
      if (res.status >= 400 && res.status < 500) {
        return { outcome: 'rejected', status: null, httpStatus: res.status }
      }
      return { outcome: 'uncertain', status: null, httpStatus: res.status }
    } catch (error) {
      return { outcome: 'uncertain', status: null, httpStatus: 0, error: String(error?.message || error) }
    } finally {
      timed.cleanup()
    }
  }

  async confirmDelivery({ deliveryId, signal }) {
    if (!deliveryId) return { outcome: 'ok', status: DeliveryStatus.CONFIRMED, skipped: true }
    return await this._postDeliveryTransition(
      CORE_ENDPOINTS.confirmDelivery(deliveryId),
      DeliveryStatus.CONFIRMED,
      signal,
    )
  }

  async releaseDelivery({ deliveryId, signal }) {
    if (!deliveryId) return { outcome: 'ok', status: DeliveryStatus.RELEASED, skipped: true }
    return await this._postDeliveryTransition(
      CORE_ENDPOINTS.releaseDelivery(deliveryId),
      DeliveryStatus.RELEASED,
      signal,
    )
  }

  async markDeliveryUnknown({ deliveryId, signal }) {
    if (!deliveryId) return { outcome: 'ok', status: DeliveryStatus.UNKNOWN, skipped: true }
    return await this._postDeliveryTransition(
      CORE_ENDPOINTS.unknownDelivery(deliveryId),
      DeliveryStatus.UNKNOWN,
      signal,
    )
  }

  async getDeliveryStatus({ deliveryId, signal }) {
    if (!deliveryId) return { ok: false, status: null }
    const timed = createTimedSignal(this.deliveryTimeoutMs, signal)
    try {
      const res = await this.fetchImpl(`${this.baseUrl}${CORE_ENDPOINTS.deliveryStatus(deliveryId)}`, {
        method: 'GET',
        headers: this._authHeaders(),
        signal: timed.signal,
      })
      if (!res.ok) return { ok: false, status: null, httpStatus: res.status }
      const json = await res.json().catch(() => null)
      const parsed = normalizeDeliveryPayload(json)
      return { ok: parsed.status !== null, status: parsed.status, httpStatus: res.status, delivery: parsed }
    } catch (error) {
      return { ok: false, status: null, httpStatus: 0, error: String(error?.message || error) }
    } finally {
      timed.cleanup()
    }
  }

  /**
   * Probe a signed `media_url` using `GET` WITHOUT an `Authorization` header,
   * matching Core HTTP API v1-r2 (`GET /v1/characters/.../media/{item_id}`) and
   * browser `<img src="..." referrerPolicy="no-referrer">` behavior.
   * Immediately cancels the response stream once headers confirm `200` + `image/*`.
   */
  async probeMediaUrl({ url, signal }) {
    const timed = createTimedSignal(this.mediaProbeTimeoutMs, signal)
    try {
      const res = await this.fetchImpl(url, {
        method: 'GET',
        redirect: 'follow',
        signal: timed.signal,
      })
      const contentType = String(res.headers?.get?.('content-type') || '').toLowerCase()
      const valid = res.ok && (!contentType || contentType.startsWith('image/'))
      await res.body?.cancel?.().catch(() => {})
      return valid
    } catch {
      return false
    } finally {
      timed.cleanup()
    }
  }
}

/**
 * In-memory v1-r2 compliant Mock Core Client for offline unit & contract testing.
 */
export class MockCoreClient {
  /**
   * @param {{
   *   baseUrl?: string,
   *   online?: boolean,
   *   trustedLocalPaths?: boolean,
   *   defaultVerifiedLocalPath?: string | null,
   *   evaluateDelayMs?: number,
   *   evaluateHandler?: (req: any) => any,
   *   confirmHandler?: (req: any) => any,
   *   releaseHandler?: (req: any) => any,
   *   unknownHandler?: (req: any) => any,
   *   statusHandler?: (req: any) => any,
   *   probeHandler?: (url: string) => boolean | Promise<boolean>,
   * }} [options]
   */
  constructor(options = {}) {
    this.baseUrl = String(options.baseUrl || DEFAULT_CORE_BASE_URL).replace(/\/+$/u, '')
    this.online = options.online ?? true
    this.trustedLocalPaths = options.trustedLocalPaths ?? true
    this.defaultVerifiedLocalPath = options.defaultVerifiedLocalPath ?? null
    this.evaluateDelayMs = options.evaluateDelayMs ?? 0
    this.evaluateHandler = options.evaluateHandler ?? null
    this.confirmHandler = options.confirmHandler ?? null
    this.releaseHandler = options.releaseHandler ?? null
    this.unknownHandler = options.unknownHandler ?? null
    this.statusHandler = options.statusHandler ?? null
    this.probeHandler = options.probeHandler ?? (async () => true)
    /** @type {Array<{ method: string, args: any }>} */
    this.calls = []
    /** @type {Map<string, { fingerprint: string, raw: Record<string, any> }>} */
    this.idempotencyCache = new Map()
    /** @type {Map<string, { delivery_id: string, character_id: string, request_id: string, item_id: string, status: string, updated_at: string }>} */
    this.deliveries = new Map()
  }

  async healthz() {
    this.calls.push({ method: 'healthz', args: {} })
    return { ok: this.online, status: this.online ? 200 : 503 }
  }

  async evaluate(req) {
    this.calls.push({ method: 'evaluate', args: req })
    if (!this.online) return { ok: false, httpOk: false, status: 0, reason: 'network_error' }
    if (this.evaluateDelayMs > 0) {
      await new Promise(resolve => setTimeout(resolve, this.evaluateDelayMs))
    }

    if (req.includeVerifiedLocalPath && !this.trustedLocalPaths) {
      return { ok: false, httpOk: false, status: 403, reason: 'http_403' }
    }

    const fingerprint = JSON.stringify({
      user_text: String(req.userText ?? ''),
      allow_media: req.allowMedia !== false,
      include_verified_local_path: Boolean(req.includeVerifiedLocalPath),
      owner_id: req.ownerId ?? null,
      mode: req.mode ?? null,
      scene_hint: req.scene_hint ?? null,
      outfit_hint: req.outfit_hint ?? null,
      prefer_gif: req.prefer_gif ?? false,
    })
    const cacheKey = `${req.characterId}:${req.requestId}`
    const cached = this.idempotencyCache.get(cacheKey)
    if (cached) {
      if (cached.fingerprint !== fingerprint) {
        return { ok: false, httpOk: false, status: 409, reason: 'http_409' }
      }
      return normalizeEvaluateResponse(cached.raw, { baseUrl: this.baseUrl, replayed: true })
    }

    // Check if an unresolved RESERVED/UNKNOWN delivery is blocking this character.
    let blockingId = null
    for (const d of this.deliveries.values()) {
      if (d.character_id === req.characterId
        && (d.status === DeliveryStatus.RESERVED || d.status === DeliveryStatus.UNKNOWN)) {
        blockingId = d.delivery_id
        break
      }
    }

    const raw = this.evaluateHandler
      ? await this.evaluateHandler(req, { blockingId })
      : this._defaultEvaluateRaw(req, blockingId)

    if (raw?.httpOk === false) return raw

    const normalized = normalizeEvaluateResponse(raw, { baseUrl: this.baseUrl, replayed: false })
    if (normalized.deliveryId && normalized.shouldSendImage) {
      this.deliveries.set(normalized.deliveryId, {
        delivery_id: normalized.deliveryId,
        character_id: req.characterId,
        request_id: req.requestId,
        item_id: normalized.itemId || 'item_01',
        status: DeliveryStatus.RESERVED,
        updated_at: new Date().toISOString(),
      })
    }
    this.idempotencyCache.set(cacheKey, { fingerprint, raw })
    return normalized
  }

  _defaultEvaluateRaw(req, blockingId) {
    const canReserve = req.allowMedia !== false && !blockingId
    const deliveryId = canReserve ? `deliv_${this.deliveries.size + 1}` : null
    const itemId = canReserve ? 'home_day_sofa_01' : null
    return {
      ok: true,
      room: 'home',
      time_slot: 'day',
      daily_outfit: 'casual_home',
      activity: '下午在客厅沙发看书',
      active_event: null,
      scene_tag: 'sofa',
      item_id: itemId,
      media_type: canReserve ? 'image' : null,
      is_sticky: false,
      message: canReserve ? '已选中日常照' : (blockingId ? '存在未决投递' : '仅文字回复'),
      prompt_context: '[当前生活状态] 下午在家里客厅沙发看书，穿着日常居家服。',
      should_send_image: canReserve,
      delivery_id: deliveryId,
      media_url: canReserve
        ? `/v1/characters/${encodeURIComponent(req.characterId)}/owners/local/media/${itemId}?delivery_id=${deliveryId}&exp=9999999999&sig=mock`
        : null,
      verified_local_path: canReserve && req.includeVerifiedLocalPath ? this.defaultVerifiedLocalPath : null,
      blocking_delivery_id: blockingId,
    }
  }

  _transition(deliveryId, targetStatus) {
    const rec = this.deliveries.get(deliveryId)
    if (!rec) return { outcome: 'rejected', status: null, httpStatus: 404 }
    if (rec.status === targetStatus) {
      return { outcome: 'ok', status: rec.status, httpStatus: 200, delivery: normalizeDeliveryPayload(rec) }
    }
    if (rec.status === DeliveryStatus.CONFIRMED || rec.status === DeliveryStatus.RELEASED) {
      return { outcome: 'conflict', status: null, httpStatus: 409 }
    }
    rec.status = targetStatus
    rec.updated_at = new Date().toISOString()
    return { outcome: 'ok', status: rec.status, httpStatus: 200, delivery: normalizeDeliveryPayload(rec) }
  }

  async confirmDelivery(req) {
    this.calls.push({ method: 'confirmDelivery', args: req })
    if (this.confirmHandler) return await this.confirmHandler(req)
    if (!this.online) return { outcome: 'uncertain', status: null, httpStatus: 0 }
    return this._transition(req.deliveryId, DeliveryStatus.CONFIRMED)
  }

  async releaseDelivery(req) {
    this.calls.push({ method: 'releaseDelivery', args: req })
    if (this.releaseHandler) return await this.releaseHandler(req)
    if (!this.online) return { outcome: 'uncertain', status: null, httpStatus: 0 }
    return this._transition(req.deliveryId, DeliveryStatus.RELEASED)
  }

  async markDeliveryUnknown(req) {
    this.calls.push({ method: 'markDeliveryUnknown', args: req })
    if (this.unknownHandler) return await this.unknownHandler(req)
    if (!this.online) return { outcome: 'uncertain', status: null, httpStatus: 0 }
    return this._transition(req.deliveryId, DeliveryStatus.UNKNOWN)
  }

  async getDeliveryStatus(req) {
    this.calls.push({ method: 'getDeliveryStatus', args: req })
    if (this.statusHandler) return await this.statusHandler(req)
    if (!this.online) return { ok: false, status: null, httpStatus: 0 }
    const rec = this.deliveries.get(req.deliveryId)
    if (!rec) return { ok: false, status: null, httpStatus: 404 }
    return { ok: true, status: rec.status, httpStatus: 200, delivery: normalizeDeliveryPayload(rec) }
  }

  async probeMediaUrl({ url }) {
    this.calls.push({ method: 'probeMediaUrl', args: { url } })
    return Boolean(await this.probeHandler(url))
  }
}
