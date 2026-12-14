/**
 * Media target validation and safe Markdown image formatting for DSH chat UI.
 *
 * Aligned with Feiyu Core HTTP API v1 (contract revision v1-r2):
 * - `same_machine_local` and `host_file`: resolve Core's `verified_local_path` after secondary
 *   `realpath` + `allowedAssetRoots` + image extension validation. Never silently
 *   persists an expiring signed URL into DSH chat history when local path fails.
 * - `remote_ephemeral_url`: validates same-origin signed HTTP(S) `media_url`
 *   (probed via GET without Authorization header).
 */
import fs from 'node:fs'
import path from 'node:path'

export const ALLOWED_IMAGE_EXTS = new Set(['.png', '.jpg', '.jpeg', '.webp', '.gif'])

const CONTROL_CHARS_RE = /[\u0000-\u001f\u007f]/u

/**
 * Normalize a filesystem path for case-insensitive comparison on Windows.
 * @param {string} targetPath
 * @param {string} platform
 * @returns {string}
 */
function normalizeForCompare(targetPath, platform = process.platform) {
  const resolved = path.resolve(targetPath)
  return platform === 'win32' ? resolved.toLowerCase() : resolved
}

/**
 * Check whether `candidate` is strictly inside `root`.
 * @param {string} candidate
 * @param {string} root
 * @param {string} platform
 * @returns {boolean}
 */
export function isPathInsideRoot(candidate, root, platform = process.platform) {
  const normCandidate = normalizeForCompare(candidate, platform)
  const normRoot = normalizeForCompare(root, platform)
  const rel = path.relative(normRoot, normCandidate)
  if (rel === '') return false
  return !rel.startsWith('..') && !path.isAbsolute(rel)
}

/**
 * Validate an HTTP(S) media URL returned by Feiyu Core.
 * @param {string} rawUrl
 * @param {{ coreBaseUrl?: string, allowExternalOrigins?: boolean }} [options]
 * @returns {{ ok: true, target: string, mode: 'media_url' } | { ok: false, reason: string }}
 */
export function validateMediaUrl(rawUrl, options = {}) {
  if (typeof rawUrl !== 'string') return { ok: false, reason: 'missing_media_url' }
  const trimmed = rawUrl.trim()
  if (!trimmed || trimmed !== rawUrl || CONTROL_CHARS_RE.test(trimmed) || /\s/u.test(trimmed)) {
    return { ok: false, reason: 'malformed_media_url' }
  }
  let parsed
  try {
    parsed = new URL(trimmed)
  } catch {
    return { ok: false, reason: 'invalid_media_url' }
  }
  if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
    return { ok: false, reason: 'disallowed_url_protocol' }
  }
  if (!options.allowExternalOrigins && options.coreBaseUrl) {
    try {
      const coreOrigin = new URL(options.coreBaseUrl).origin
      if (parsed.origin !== coreOrigin) {
        return { ok: false, reason: 'media_url_origin_mismatch' }
      }
    } catch {
      return { ok: false, reason: 'invalid_core_base_url' }
    }
  }
  return { ok: true, target: parsed.href, mode: 'media_url' }
}

/**
 * Validate a local filesystem image path against allowlisted asset roots and extensions.
 * @param {string} rawPath
 * @param {{
 *   allowLocalPath?: boolean,
 *   allowedAssetRoots?: readonly string[],
 *   fsOps?: { realpathSync: typeof fs.realpathSync, statSync: typeof fs.statSync },
 *   platform?: string,
 * }} [options]
 * @returns {{ ok: true, target: string, mode: 'local_path', realPath: string } | { ok: false, reason: string }}
 */
export function validateLocalMediaPath(rawPath, options = {}) {
  if (!options.allowLocalPath) {
    return { ok: false, reason: 'local_path_mode_disabled' }
  }
  if (typeof rawPath !== 'string' || rawPath.trim().length === 0) {
    return { ok: false, reason: 'missing_verified_local_path' }
  }
  if (CONTROL_CHARS_RE.test(rawPath)) {
    return { ok: false, reason: 'control_char_in_path' }
  }
  if (!path.isAbsolute(rawPath)) {
    return { ok: false, reason: 'non_absolute_local_path' }
  }
  const roots = Array.isArray(options.allowedAssetRoots)
    ? options.allowedAssetRoots.filter(r => typeof r === 'string' && r.trim().length > 0)
    : []
  if (roots.length === 0) {
    return { ok: false, reason: 'empty_allowed_asset_roots' }
  }

  const fsOps = options.fsOps ?? fs
  const platform = options.platform ?? process.platform

  let realTarget
  try {
    realTarget = fsOps.realpathSync(rawPath)
  } catch {
    return { ok: false, reason: 'local_file_not_found' }
  }

  const ext = path.extname(realTarget).toLowerCase()
  if (!ALLOWED_IMAGE_EXTS.has(ext)) {
    return { ok: false, reason: 'disallowed_image_extension' }
  }

  let stat
  try {
    stat = fsOps.statSync(realTarget)
  } catch {
    return { ok: false, reason: 'local_file_stat_failed' }
  }
  if (!stat.isFile()) {
    return { ok: false, reason: 'local_path_not_regular_file' }
  }

  let insideAnyRoot = false
  for (const root of roots) {
    let realRoot
    try {
      realRoot = fsOps.realpathSync(root)
    } catch {
      continue
    }
    if (isPathInsideRoot(realTarget, realRoot, platform)) {
      insideAnyRoot = true
      break
    }
  }
  if (!insideAnyRoot) {
    return { ok: false, reason: 'local_path_outside_allowed_roots' }
  }

  // Forward slashes keep Markdown destinations clean for DSH's `fileMediaUrl()`.
  const markdownDest = realTarget.replace(/\\/gu, '/')
  return { ok: true, target: markdownDest, mode: 'local_path', realPath: realTarget }
}

/**
 * Resolve the renderable media destination according to Core HTTP API v1-r2 media mode:
 * - `same_machine_local` and `host_file`: ONLY accept Core's `verified_local_path` passing secondary
 *   root/extension checks (never silently writes a 120s expiring signed URL to persistent history).
 * - `remote_ephemeral_url`: ONLY accepts Core's same-origin signed `media_url` (with optional GET probe).
 *
 * @param {{
 *   mediaUrl?: string | null,
 *   verifiedLocalPath?: string | null,
 * }} media
 * @param {{
 *   coreBaseUrl?: string,
 *   mediaMode?: 'same_machine_local' | 'host_file' | 'remote_ephemeral_url',
 *   allowedAssetRoots?: readonly string[],
 *   probeMediaUrl?: ((url: string) => Promise<boolean>) | null,
 *   fsOps?: { realpathSync: typeof fs.realpathSync, statSync: typeof fs.statSync },
 *   platform?: string,
 * }} options
 * @returns {Promise<{ ok: true, target: string, mode: 'media_url' | 'local_path' } | { ok: false, reason: string }>}
 */
export async function resolveRenderableMedia(media, options = {}) {
  if (options.mediaMode !== 'remote_ephemeral_url') {
    return validateLocalMediaPath(media?.verifiedLocalPath, {
      allowLocalPath: true,
      allowedAssetRoots: options.allowedAssetRoots,
      fsOps: options.fsOps,
      platform: options.platform,
    })
  }

  const validated = validateMediaUrl(media?.mediaUrl, { coreBaseUrl: options.coreBaseUrl })
  if (!validated.ok) return validated

  if (typeof options.probeMediaUrl === 'function') {
    const reachable = await options.probeMediaUrl(validated.target)
    if (!reachable) return { ok: false, reason: 'media_url_probe_failed' }
  }
  return validated
}

/**
 * Format a safe Markdown image line compatible with DSH `AssistantMarkdown`.
 * @param {string} target - Validated HTTP(S) URL or normalized local absolute path.
 * @param {string} [altText]
 * @returns {string}
 */
export function formatMarkdownImage(target, altText = '照片') {
  const safeAlt = String(altText || '照片')
    .replace(/[\r\n]+/gu, ' ')
    .replace(/[[\]]/gu, '')
    .trim() || '照片'
  const needsAngles = /[\s()]/u.test(target)
  const dest = needsAngles ? `<${target}>` : target
  return `![${safeAlt}](${dest})`
}
