/**
 * Per-(sessionId, turn) idempotency and delivery lifecycle tracker.
 *
 * Guarantees:
 * - `evaluate` runs at most once per `(sessionId, turn)` (ignores `step > 1` and retries).
 * - `turn-stopping` appends at most once per `(sessionId, turn)`.
 * - Uncertain delivery confirmations NEVER trigger blind retries or duplicate appends.
 */

export const DeliveryPhase = Object.freeze({
  NO_MEDIA: 'no_media',
  PENDING: 'pending',
  APPENDING: 'appending',
  APPENDED: 'appended',
  CONFIRMED: 'confirmed',
  RELEASED: 'released',
  UNCERTAIN: 'uncertain',
})

/**
 * Build the deterministic turn key shared between pre-step and turn-stopping.
 * @param {string} sessionId
 * @param {number} turn
 * @returns {string}
 */
export function makeTurnKey(sessionId, turn) {
  return `${sessionId}:${turn}`
}

/**
 * Build the deterministic idempotency request_id sent to Feiyu Core.
 * @param {string} sessionId
 * @param {number} turn
 * @returns {string}
 */
export function makeRequestId(sessionId, turn) {
  return `dsh:${sessionId}:turn:${turn}`
}

export class TurnDeliveryTracker {
  /**
   * @param {{ maxEntries?: number }} [options]
   */
  constructor(options = {}) {
    this.maxEntries = options.maxEntries ?? 256
    /** @type {Map<string, Record<string, any>>} */
    this.turns = new Map()
  }

  /**
   * @param {string} sessionId
   * @param {number} turn
   * @returns {boolean}
   */
  hasEvaluated(sessionId, turn) {
    return this.turns.has(makeTurnKey(sessionId, turn))
  }

  /**
   * @param {string} sessionId
   * @param {number} turn
   */
  get(sessionId, turn) {
    return this.turns.get(makeTurnKey(sessionId, turn))
  }

  /**
   * Record the result of a `step === 1` evaluation for `(sessionId, turn)`.
   * @param {string} sessionId
   * @param {number} turn
   * @param {{
   *   requestId: string,
   *   deliveryId?: string | null,
   *   mediaUrl?: string | null,
   *   verifiedLocalPath?: string | null,
   *   altText?: string,
   *   shouldSendMedia?: boolean,
   *   rawResult?: unknown,
   * }} record
   */
  recordEvaluation(sessionId, turn, record) {
    const key = makeTurnKey(sessionId, turn)
    const hasMedia = Boolean(record.shouldSendMedia && (record.mediaUrl || record.verifiedLocalPath))
    const entry = this.turns.get(key) ?? { handled_by_tool: false }
    Object.assign(entry, {
      sessionId,
      turn,
      requestId: record.requestId,
      deliveryId: record.deliveryId ?? null,
      mediaUrl: record.mediaUrl ?? null,
      opaqueMediaUrl: record.opaqueMediaUrl ?? null,
      verifiedLocalPath: record.verifiedLocalPath ?? null,
      altText: record.altText ?? '日常照片',
      phase: hasMedia ? DeliveryPhase.PENDING : DeliveryPhase.NO_MEDIA,
      appendAttempts: 0,
      lastReason: null,
      createdAt: Date.now(),
    })
    this.turns.set(key, entry)
    this._pruneIfNeeded()
    return entry
  }

  /**
   * Atomically claim the right to append media for `(sessionId, turn)`.
   * Returns the entry ONLY if it is still `pending`; otherwise returns `null`
   * so retries or duplicate turn-stopping hooks never append twice.
   * @param {string} sessionId
   * @param {number} turn
   */
  claimForAppend(sessionId, turn) {
    const entry = this.get(sessionId, turn)
    if (!entry || entry.phase !== DeliveryPhase.PENDING) return null
    entry.phase = DeliveryPhase.APPENDING
    entry.appendAttempts += 1
    return entry
  }

  /** @param {string} sessionId @param {number} turn @param {string} mode */
  markAppended(sessionId, turn, mode) {
    const entry = this.get(sessionId, turn)
    if (!entry) return null
    entry.phase = DeliveryPhase.APPENDED
    entry.renderedMode = mode
    return entry
  }

  /** @param {string} sessionId @param {number} turn */
  markConfirmed(sessionId, turn) {
    const entry = this.get(sessionId, turn)
    if (!entry) return null
    entry.phase = DeliveryPhase.CONFIRMED
    return entry
  }

  /** @param {string} sessionId @param {number} turn @param {string} reason */
  markReleased(sessionId, turn, reason) {
    const entry = this.get(sessionId, turn)
    if (!entry) return null
    entry.phase = DeliveryPhase.RELEASED
    entry.lastReason = reason
    return entry
  }

  /** @param {string} sessionId @param {number} turn @param {string} reason */
  markUncertain(sessionId, turn, reason) {
    const entry = this.get(sessionId, turn)
    if (!entry) return null
    entry.phase = DeliveryPhase.UNCERTAIN
    entry.lastReason = reason
    return entry
  }

  /**
   * Pop all still-pending deliveries belonging to a disposed/errored session so
   * the caller can best-effort release their reservations.
   * @param {string} sessionId
   * @returns {Array<Record<string, any>>}
   */
  drainPendingForSession(sessionId) {
    const pending = []
    for (const [key, entry] of this.turns.entries()) {
      if (entry.sessionId !== sessionId) continue
      if (entry.phase === DeliveryPhase.PENDING) {
        entry.phase = DeliveryPhase.RELEASED
        entry.lastReason = 'session_disposed'
        pending.push(entry)
      }
      this.turns.delete(key)
    }
    return pending
  }

  clearAll() {
    this.turns.clear()
  }

  _pruneIfNeeded() {
    while (this.turns.size > this.maxEntries) {
      const oldestKey = this.turns.keys().next().value
      if (oldestKey === undefined) break
      this.turns.delete(oldestKey)
    }
  }
}
