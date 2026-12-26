/**
 * Local host-side session → album binding store.
 *
 * One DSH chat session (trusted session id) is linked to at most one
 * authorized character album. Multiple sessions may share the same album.
 * A binding is only an association: it never grants identity, sharing or
 * billing permissions — every tool call is still checked by Core.
 */
import { createHash, randomUUID } from 'node:crypto'
import fs from 'node:fs'
import path from 'node:path'

export const BINDING_SCHEMA_VERSION = 1

const MAX_ID_LENGTH = 256
const MAX_LABEL_LENGTH = 200

function cleanString(value, maxLength = MAX_LABEL_LENGTH) {
  if (typeof value !== 'string') return ''
  const trimmed = value.trim()
  if (!trimmed || trimmed.length > maxLength) return ''
  if (/[\u0000-\u001f\u007f]/u.test(trimmed)) return ''
  return trimmed
}

export function cleanSessionId(value) {
  return cleanString(value, MAX_ID_LENGTH)
}

export function cleanAlbumId(value) {
  return cleanString(value, MAX_ID_LENGTH)
}

export function cleanBindingId(value) {
  return cleanString(value, MAX_ID_LENGTH)
}

function legacyBindingId(sessionId, albumId, boundAt, revision) {
  const digest = createHash('sha256')
    .update(`${sessionId}\u0000${albumId}\u0000${boundAt}\u0000${revision}`)
    .digest('hex')
  return `legacy-${digest.slice(0, 32)}`
}

function normalizeStoredBinding(sessionId, raw, fallbackNow) {
  const sid = cleanSessionId(sessionId)
  if (!sid || !raw || typeof raw !== 'object' || Array.isArray(raw)) return null
  const albumId = cleanAlbumId(raw.albumId)
  if (!albumId) return null
  const boundAt = Number.isFinite(Number(raw.boundAt)) ? Number(raw.boundAt) : fallbackNow
  const updatedAt = Number.isFinite(Number(raw.updatedAt)) ? Number(raw.updatedAt) : boundAt
  const revision = Number.isSafeInteger(Number(raw.revision)) && Number(raw.revision) >= 1
    ? Math.floor(Number(raw.revision)) : 1
  const bindingId = cleanBindingId(raw.bindingId) || legacyBindingId(sid, albumId, boundAt, revision)
  return {
    bindingId,
    sessionId: sid,
    albumId,
    characterId: cleanString(raw.characterId, MAX_ID_LENGTH),
    characterName: cleanString(raw.characterName, 120),
    albumName: cleanString(raw.albumName, 120),
    sessionTitle: cleanString(raw.sessionTitle, 160),
    workspaceLabel: cleanString(raw.workspaceLabel, 160),
    boundAt,
    updatedAt,
    revision,
  }
}

export class SessionBindingStore {
  constructor({ path: filePath = '', now = () => Date.now(), logWarn = () => {} } = {}) {
    this.filePath = typeof filePath === 'string' ? filePath.trim() : ''
    this.now = typeof now === 'function' ? now : () => Date.now()
    this.logWarn = typeof logWarn === 'function' ? logWarn : () => {}
    this.bindings = new Map()
    this.loaded = false
    this.corrupted = false
    this.load()
  }

  load() {
    this.loaded = true
    this.bindings = new Map()
    this.corrupted = false
    if (!this.filePath || !fs.existsSync(this.filePath)) return
    let parsed = null
    try {
      parsed = JSON.parse(fs.readFileSync(this.filePath, 'utf8'))
    } catch (err) {
      this.corrupted = true
      this.logWarn(`session bindings file unreadable (${err?.message || err}); starting without bindings`)
      return
    }
    if (!parsed || typeof parsed !== 'object' || parsed.version !== BINDING_SCHEMA_VERSION
        || !parsed.bindings || typeof parsed.bindings !== 'object' || Array.isArray(parsed.bindings)) {
      this.corrupted = true
      this.logWarn('session bindings file has an unsupported format; starting without bindings')
      return
    }
    const now = this.now()
    for (const [sessionId, raw] of Object.entries(parsed.bindings)) {
      const normalized = normalizeStoredBinding(sessionId, raw, now)
      if (normalized) this.bindings.set(normalized.sessionId, normalized)
    }
  }

  save() {
    if (!this.filePath) return false
    let tmp = ''
    try {
      fs.mkdirSync(path.dirname(this.filePath), { recursive: true })
      const out = {
        version: BINDING_SCHEMA_VERSION,
        bindings: Object.fromEntries([...this.bindings.entries()].map(([sessionId, binding]) => [sessionId, { ...binding }])),
      }
      tmp = `${this.filePath}.${process.pid}.${Date.now()}.${Math.random().toString(16).slice(2)}.tmp`
      fs.writeFileSync(tmp, JSON.stringify(out, null, 2) + '\n', 'utf8')
      try {
        fs.renameSync(tmp, this.filePath)
      } catch (err) {
        // Keep the last successfully saved file intact. Deleting the only
        // valid copy before retrying would lose every saved association.
        try { fs.rmSync(tmp, { force: true }) } catch {}
        this.logWarn(`session bindings replace failed (${err?.message || err}); previous file kept`)
        return false
      }
      this.corrupted = false
      return true
    } catch (err) {
      if (tmp) {
        try { fs.rmSync(tmp, { force: true }) } catch {}
      }
      this.logWarn(`session bindings write failed (${err?.message || err})`)
      return false
    }
  }

  get(sessionId) {
    const sid = cleanSessionId(sessionId)
    if (!sid) return null
    const found = this.bindings.get(sid)
    return found ? { ...found } : null
  }

  list() {
    return [...this.bindings.values()].map(binding => ({ ...binding }))
  }

  add(input) {
    const sessionId = cleanSessionId(input?.sessionId)
    const albumId = cleanAlbumId(input?.albumId)
    if (!sessionId || !albumId) return null
    if (this.bindings.has(sessionId)) return null
    const now = this.now()
    const binding = normalizeStoredBinding(sessionId, {
      ...input,
      bindingId: randomUUID(),
      albumId,
      boundAt: now,
      updatedAt: now,
      revision: 1,
    }, now)
    if (!binding) return null
    this.bindings.set(sessionId, binding)
    return { ...binding }
  }

  updateAlbum(sessionId, input) {
    const sid = cleanSessionId(sessionId)
    const existing = this.bindings.get(sid)
    if (!existing) return null
    const albumId = cleanAlbumId(input?.albumId)
    if (!albumId) return null
    const now = this.now()
    const binding = normalizeStoredBinding(sid, {
      ...existing,
      ...input,
      bindingId: existing.bindingId,
      sessionId: sid,
      albumId,
      boundAt: existing.boundAt,
      updatedAt: now,
      revision: existing.revision + 1,
    }, now)
    if (!binding) return null
    this.bindings.set(sid, binding)
    return { ...binding }
  }

  touchSessionMeta(sessionId, input) {
    const sid = cleanSessionId(sessionId)
    const existing = this.bindings.get(sid)
    if (!existing) return null
    const title = cleanString(input?.sessionTitle, 160)
    const workspaceLabel = cleanString(input?.workspaceLabel, 160)
    if (!title && !workspaceLabel) return existing
    const next = {
      ...existing,
      ...(title ? { sessionTitle: title } : {}),
      ...(workspaceLabel ? { workspaceLabel } : {}),
    }
    if (next.sessionTitle === existing.sessionTitle && next.workspaceLabel === existing.workspaceLabel) {
      return { ...existing }
    }
    this.bindings.set(sid, next)
    return { ...next }
  }

  remove(sessionId) {
    const sid = cleanSessionId(sessionId)
    if (!sid) return null
    const existing = this.bindings.get(sid)
    if (!existing) return null
    this.bindings.delete(sid)
    return { ...existing }
  }
}