/**
 * Feiyu Core HTTP API v1 (contract revision v1-r2) Client & Mock Client.
 *
 * Strictly aligned with the repository's docs/CORE_HTTP_API_CONTRACT.md
 * (revision: v1-r2, SHA-256: dc91ef89d1c778551c69889a306b947bd491bffdd97ad4732935ab61b95d988b).
 */

import { localFetch } from './local-fetch.js'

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
  return {
    signal: controller.signal,
    cleanup: () => {
      clearTimeout(timer)
      parentSignal?.removeEventListener('abort', onParentAbort)
    },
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
    this.evaluateTimeoutMs = Number(options.evaluateTimeoutMs) || 8500
    this.deliveryTimeoutMs = Number(options.deliveryTimeoutMs) || 1500
    this.mediaProbeTimeoutMs = Number(options.mediaProbeTimeoutMs) || 1000
    this.fetchImpl = options.fetchImpl ?? localFetch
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
    this.confirmHandler = options.confirmHandler ?? null
    this.releaseHandler = options.releaseHandler ?? null
    this.unknownHandler = options.unknownHandler ?? null
    this.statusHandler = options.statusHandler ?? null
    this.probeHandler = options.probeHandler ?? (async () => true)
    /** @type {Array<{ method: string, args: any }>} */
    this.calls = []
    /** @type {Map<string, { delivery_id: string, character_id: string, request_id: string, item_id: string, status: string, updated_at: string }>} */
    this.deliveries = new Map()
  }

  async healthz() {
    this.calls.push({ method: 'healthz', args: {} })
    return { ok: this.online, status: this.online ? 200 : 503 }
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
