/**
 * Core Cordis plugin implementation for @local/dsh-feiyu-virtual-life.
 *
 * FIX-01A (session-bound album tools):
 * - The default/upgraded composition mounts one host-scope row. There is no
 *   standalone persona preset, no life/time context injection, no
 *   tokilife_render_scene tool and no automatic fallback photo entry.
 * - An administrator binds an existing DSH session (trusted session id) to an
 *   authorized character album in Settings → TokiLife → 打开相册中心.
 * - Only bound sessions get the three album tools, registered on that online
 *   Agent's own context *before* the model step captures its tool list
 *   (`session/event` turn/start and `agent/created`, both earlier than
 *   ToolStep.capture / agent/pre-step).
 * - Tool execution and album_share handoff verify the live binding revision,
 *   exact Agent instance and original session identity so a stale reference can
 *   never cross to another session or album.
 * - Legacy `role: 'preset'` rows remain accepted by config parsing but are
 *   inert; the compatibility preset `feiyu-life-poc` is an empty shell so old
 *   sessions still resume without re-mounting the retired entry.
 */
import { createGoRuntime, installedConfig, localEndpoint, runtimePaths } from './go-runtime.js'
import { localFetch } from './local-fetch.js'
import { createHmac, createHash, randomBytes, randomUUID } from 'node:crypto'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { createRequire } from 'node:module'
import { pathToFileURL, fileURLToPath } from 'node:url'
import { CoreHttpClient, DEFAULT_CORE_BASE_URL } from './core-client.js'
import { AlbumSearchRefStore, executeAlbumSearch, resolveTrustedSessionKey, toolError } from './album-search.js'
import { AlbumRequestRefStore, executeAlbumRequest } from './album-request.js'
import {
  ShareLedger, buildOutcomeEvidence, executeAlbumShare, fetchAlbumState, fetchAlbumVersionState,
  recoverAlbumShares, reportAlbumShareOutcome, validateAlbumShareArgs, sessionRefFor,
} from './album-share.js'
import { formatMarkdownImage, validateLocalMediaPath } from './markdown-media.js'
import { SessionBindingStore, cleanAlbumId, cleanBindingId, cleanSessionId } from './session-bindings.js'
import { startManageHandoffWorker } from './manage-handoff.js'

async function resolveDefineTool() {
  const name = '@deepseek-ai/dsh-tools'
  const resources = process.resourcesPath
  const entries = [
    resources && path.join(resources, 'app.asar', 'dsh', 'index.js'),
    process.argv[1],
    import.meta.url,
  ]
  for (const entry of entries.filter(Boolean)) {
    let url
    try {
      url = pathToFileURL(createRequire(entry).resolve(name)).href
    } catch {
      continue
    }
    const dt = await import(url)
    const define = dt.defineTool ?? dt.default?.defineTool
    if (typeof define === 'function') return define
  }
  try {
    return (await import('@deepseek-ai/dsh-tools')).defineTool
  } catch (err) {
    if (err.code !== 'ERR_MODULE_NOT_FOUND' && err.code !== 'MODULE_NOT_FOUND') throw err
  }
}

const defineTool = await resolveDefineTool()
function hostDefineTool(spec) {
  if (!defineTool) return spec
  // Standalone callers consume JSON text. DSH validates an object before rendering.
  return defineTool({
    ...spec,
    async execute(...args) { return { text: await spec.execute(...args) } },
  })
}

export const PLUGIN_NAME = 'feiyu-virtual-life'

const INJECTED_SOURCE_KINDS = new Set([
  PLUGIN_NAME,
  'time-context',
  'action-cards',
  'agent-instructions',
  'skill-invocation',
  'session-reference',
])

const PHOTO_MARKER = '\u2063\u2060\u2063'
const PHOTO_ALT_MARKER_RE = /[\u2060\u2063]/gu
const FENCED_CODE_RE = /```[\s\S]*?```|~~~[\s\S]*?~~~/gu
const CORE_MEDIA_PATH_RE = /\/v1\/(?:characters\/[^/\s]+\/(?:owners\/[^/\s]+\/)?media\/|media\/[0-9a-f]{32})/iu
const LOCAL_PATH_TARGET_RE = /^(?:file:\/\/|[a-zA-Z]:[/\\])/u
const IMAGE_EXT_TARGET_RE = /\.(?:png|jpe?g|webp|gif|bmp|avif)$/iu
const DECLINE_PHOTO_RE = /(?:别|不用|不必|不要|不想|无需)(?:再|给我)?(?:拍|发|看照|看图|看看?(?:你(?:那边|这边)?(?:的)?)?窗外|重发|重新发)/u
const RESEND_PHOTO_RE = new RegExp([
  '(?:重发|重新发|再发)(?:一下|一遍|一次)?(?:刚才|刚刚|上次|之前)?(?:的)?(?:那张|上一张|原图|原照)',
  '(?:那张|上一张|原图|原照).{0,8}(?:重发|重新发|再发|再看)',
  '^(?:请|麻烦你)?(?:重发|重新发|再发一遍|再发一次)(?:一下|一遍|一次)?[吧呀嘛呗！!？?。]*$',
].join('|'), 'u')
const SHARE_LIMIT_CODES = new Set(['share_limit', 'sharing_paused', 'rate_limited'])
const SHARE_LIMIT_GUIDANCE = '遇到分享频率限制或冷却时，保持角色自然说话，顺势聊点别的或口头描述这张照片；除非用户明确要求技术排查，否则绝不要向用户说出「分享额度」「限额」「分享次数」「系统限制」或精确恢复时间点，也不要自动重发。'
const ALBUM_TOOL_BOUNDARY_GUIDANCE = '角色照片的检索、分享与现拍补图仅能通过 TokiLife 相册工具（album_search / album_share / album_request_image）完成；严禁调用任何本地文件搜索、目录列举、glob（如 **/*.{png,jpg,jpeg,webp}）或读取磁盘工具去寻找角色照片；也严禁在任何场景下（包括关键词零命中、reference_missing、limit_reached、未授权或其他任意报错时）调用宿主通用生图/改图工具（如 generate_image、create_image、text_to_image 等非 TokiLife 工具）作为兜底，不得绕过角色参考锚图、相册授权与每日预算限制。若带关键词的 album_search 返回 0 条结果，最多执行 1 次无过滤宽查（省略 scene、outfit、time_slot、keywords 等过滤词）浏览相册现有候选图（优先挑未发送且最贴近语境的日常照）；若仍无合适照片则直接自然回复暂时没拍这类照片，严禁死循环反复重试。'
const ALBUM_STOP_GUIDANCE = '遇到 retryable: false 时仅约束当前这一轮对话：本轮内必须立即停止调用任何相册工具，不得重试下单，不得猜测角色 ID 二次搜索，也严禁改调宿主通用生图/改图工具（如 generate_image、create_image、text_to_image 等非 TokiLife 工具）或本地磁盘搜索工具兜底，直接用自然语言如实回复用户。进入后续新一轮对话时，若用户再次提出需求或表示已在控制台完成配置/权限/锚图调整，不要因旧聊天记录里的历史失败而直接放弃，应正常重新发起一次 album_request_image（或 album_search）以核验最新状态（插件熔断器会在每轮自动重置）。'
const ALBUM_QUEUED_WAIT_GUIDANCE = '当 album_request_image 返回已受理或后台排队生成中（queued / dispatched / remote_running / downloaded）时，本轮必须立即停止一切工具调用，直接用自然语言回复用户（如告知正在拍、稍后发图）；严禁调用任何终端、Shell、命令执行或脚本工具（如 sleep、Start-Sleep、timeout）等待出图，也严禁在本轮内循环调用 album_search 或 album_request_image 轮询结果。'
const IMAGE_REQUEST_BLOCKED = '本轮异步生图请求已因不可重试原因失败，已阻止重复调用；请立即停止调用工具，严禁同轮重试或改调宿主通用生图/改图工具（如 generate_image、create_image、text_to_image 等非 TokiLife 工具）及本地磁盘搜索工具兜底，直接用自然语言向用户说明当前状态并引导用户检查配置。本熔断仅约束当前这一轮对话，进入后续新轮次会自动解除，用户调整配置/权限/锚图后请正常重新发起 album_request_image 核验最新状态。'
const BOUND_CHARACTER_PARAM = Object.freeze({ type: 'string', description: '已绑定当前角色，请省略。仅兼容与当前绑定完全相同的角色 ID，禁止猜测或尝试其他 ID。' })
const ALBUM_TOOL_GUIDANCE = Object.freeze({
  section: 'tool:tokilife_album',
  order: 'MCP_SERVERS',
  text: ALBUM_TOOL_BOUNDARY_GUIDANCE + ALBUM_STOP_GUIDANCE + ALBUM_QUEUED_WAIT_GUIDANCE,
  retirement: '相册工具当前不可用，以上相册使用规则暂不适用。',
})
const TOOLS_BLOCKED_BY_PRESET_ERROR = '当前会话处于纯聊天（Chat）预设，工具白名单已拦截相册工具；请切换到标准（Standard）模式会话，或在预设中放行相册工具。'

function isSanitizableImageTarget(rawTarget) {
  const target = String(rawTarget || '').trim()
  if (!target) return false
  if (CORE_MEDIA_PATH_RE.test(target) || LOCAL_PATH_TARGET_RE.test(target)) return true
  const pathOnly = target.split(/[?#]/u, 1)[0]
  return IMAGE_EXT_TARGET_RE.test(pathOnly)
}

function scanMarkdownImageAt(segment, start) {
  if (segment[start] !== '!' || segment[start + 1] !== '[') return null
  let i = start + 2
  while (i < segment.length) {
    const ch = segment[i]
    if (ch === '\n' || ch === '\r') return null
    if (ch === '\\' && i + 1 < segment.length) {
      i += 2
      continue
    }
    if (ch === ']') break
    i += 1
  }
  if (i >= segment.length || segment[i] !== ']' || segment[i + 1] !== '(') return null
  const alt = segment.slice(start + 2, i)
  let j = i + 2
  while (j < segment.length && (segment[j] === ' ' || segment[j] === '\t')) j += 1
  if (j >= segment.length || segment[j] === '\n' || segment[j] === '\r') return null

  let target = ''
  if (segment[j] === '<') {
    const closeAngle = segment.indexOf('>', j + 1)
    if (closeAngle === -1) return null
    const between = segment.slice(j + 1, closeAngle)
    if (between.includes('\n') || between.includes('\r')) return null
    target = between
    j = closeAngle + 1
    while (j < segment.length && (segment[j] === ' ' || segment[j] === '\t')) j += 1
    if (j < segment.length && (segment[j] === '"' || segment[j] === "'")) {
      const quote = segment[j]
      j += 1
      while (j < segment.length && segment[j] !== quote && segment[j] !== '\n' && segment[j] !== '\r') {
        if (segment[j] === '\\' && j + 1 < segment.length) j += 2
        else j += 1
      }
      if (segment[j] !== quote) return null
      j += 1
      while (j < segment.length && (segment[j] === ' ' || segment[j] === '\t')) j += 1
    }
    if (segment[j] !== ')') return null
    return { alt, target, end: j + 1 }
  }

  const targetStart = j
  let depth = 0
  let titleStart = -1
  while (j < segment.length) {
    const ch = segment[j]
    if (ch === '\n' || ch === '\r') return null
    if (ch === '\\' && j + 1 < segment.length) {
      j += 2
      continue
    }
    if (ch === '(') {
      depth += 1
      j += 1
      continue
    }
    if (ch === ')') {
      if (depth === 0) {
        target = segment.slice(targetStart, titleStart >= 0 ? titleStart : j).trim()
        return { alt, target, end: j + 1 }
      }
      depth -= 1
      j += 1
      continue
    }
    if (depth === 0 && (ch === ' ' || ch === '\t')) {
      let k = j
      while (k < segment.length && (segment[k] === ' ' || segment[k] === '\t')) k += 1
      if (k < segment.length && (segment[k] === '"' || segment[k] === "'")) {
        const quote = segment[k]
        let q = k + 1
        while (q < segment.length && segment[q] !== quote && segment[q] !== '\n' && segment[q] !== '\r') {
          if (segment[q] === '\\' && q + 1 < segment.length) q += 2
          else q += 1
        }
        if (segment[q] === quote) {
          let tail = q + 1
          while (tail < segment.length && (segment[tail] === ' ' || segment[tail] === '\t')) tail += 1
          if (segment[tail] === ')') {
            titleStart = j
            j = tail
            continue
          }
        }
      }
    }
    j += 1
  }
  return null
}

/**
 * Strip Markdown image syntax and local/media paths from assistant history text
 * before sending it to the LLM, while keeping semantic alt text intact.
 * Uses a balanced-parenthesis scanner to handle paths like `photo (1).png` and optional titles.
 * Preserves fenced code blocks and never mutates persisted DSH session history.
 * @param {string} text
 * @returns {string}
 */
export function sanitizeAssistantImageMarkdown(text) {
  return rewriteMarkdownImages(text, FENCED_CODE_RE, ({ alt, target }) => {
    if (!isSanitizableImageTarget(target)) return null
    const cleanAlt = alt.replace(PHOTO_ALT_MARKER_RE, '').trim()
    return cleanAlt && cleanAlt !== '照片' ? `[已附照片：${cleanAlt}]` : '[已附照片]'
  })
}

function rewriteMarkdownImages(text, codePattern, replaceImage) {
  if (typeof text !== 'string' || !text.includes('![')) return text
  function rewriteText(segment) {
    let out = ''
    let cursor = 0
    while (cursor < segment.length) {
      const idx = segment.indexOf('![', cursor)
      if (idx === -1) {
        out += segment.slice(cursor)
        break
      }
      const parsed = scanMarkdownImageAt(segment, idx)
      const replacement = parsed ? replaceImage(parsed) : null
      if (replacement !== null) {
        out += segment.slice(cursor, idx)
        out += replacement
        cursor = parsed.end
      } else {
        out += segment.slice(cursor, idx + 2)
        cursor = idx + 2
      }
    }
    return out
  }
  let out = ''
  let start = 0
  for (const code of text.matchAll(codePattern)) {
    out += rewriteText(text.slice(start, code.index)) + code[0]
    start = code.index + code[0].length
  }
  return out + rewriteText(text.slice(start))
}

/**
 * Return a shallow-copied message list for the LLM with assistant Markdown image
 * links/paths replaced by plain semantic markers. Untouched messages keep identity.
 * @param {readonly any[] | undefined} messages
 * @param {(text: string) => string} [sanitize]
 */
export function sanitizeMessagesForModel(messages, sanitize = sanitizeAssistantImageMarkdown) {
  if (!Array.isArray(messages) || messages.length === 0) return messages
  let listChanged = false
  const nextMessages = messages.map((msg) => {
    if (!msg || typeof msg !== 'object' || msg.role !== 'assistant') return msg
    if (typeof msg.content === 'string') {
      const sanitized = sanitize(msg.content)
      if (sanitized === msg.content) return msg
      listChanged = true
      return { ...msg, content: sanitized }
    }
    if (!Array.isArray(msg.content)) return msg
    let contentChanged = false
    const nextContent = msg.content.map((block) => {
      if (!block || typeof block !== 'object' || block.type !== 'text' || typeof block.text !== 'string') {
        return block
      }
      const sanitized = sanitize(block.text)
      if (sanitized === block.text) return block
      contentChanged = true
      return { ...block, text: sanitized }
    })
    if (!contentChanged) return msg
    listChanged = true
    return { ...msg, content: nextContent }
  })
  return listChanged ? nextMessages : messages
}

/**
 * Normalize a loopback HTTP origin for the local management service.
 * Returns '' when the URL is not a plain loopback HTTP origin with an
 * explicit port.
 */
function normalizeManageOrigin(raw) {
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

function readJsonObjectFile(file) {
  if (!file) return null
  try {
    const value = JSON.parse(fs.readFileSync(file, 'utf8'))
    return value && typeof value === 'object' ? value : null
  } catch {
    return null
  }
}

// Installation authorization for this DSH instance. The record binds the DSH
// instance identity, fixed Core origin and management space. It contains the
// install-time instance secret used to authenticate to the local management
// service; the long-lived v2 manager credential is never stored here.
function resolveManageInstallation(cfg, credentialsFile) {
  const raw = cfg && typeof cfg === 'object' ? cfg : {}
  const existing = raw.manage && typeof raw.manage === 'object' ? raw.manage : {}
  let installFile = typeof raw.manageInstallFile === 'string' && raw.manageInstallFile.trim()
    ? raw.manageInstallFile.trim()
    : (typeof existing.installFile === 'string' ? existing.installFile.trim() : '')
  if (!installFile && credentialsFile) {
    const sibling = path.join(path.dirname(path.resolve(credentialsFile)), 'manage_install.local.json')
    if (fs.existsSync(sibling)) installFile = sibling
  }
  const fileData = installFile ? readJsonObjectFile(path.resolve(installFile)) : null
  const data = fileData || {}
  const pick = (...candidates) => {
    for (const candidate of candidates) {
      if (typeof candidate === 'string' && candidate.trim()) return candidate.trim()
    }
    return ''
  }
  let serviceUrl = pick(raw.manageServiceUrl, data.service_url, existing.serviceUrl)
  const instanceId = pick(raw.manageInstanceId, data.instance_id, existing.instanceId)
  const instanceSecret = pick(raw.manageInstanceSecret, data.instance_secret, existing.instanceSecret)
  const spaceId = pick(raw.manageSpaceId, data.space_id, existing.spaceId)
  const coreBaseUrl = pick(data.core_base_url, existing.coreBaseUrl)
  let configPath = pick(raw.manageConfigPath, existing.configPath)
  if (!configPath && credentialsFile) {
    const sibling = path.join(path.dirname(path.resolve(credentialsFile)), 'manage_service.local.json')
    if (fs.existsSync(sibling)) configPath = sibling
  }
  if (configPath) configPath = path.resolve(configPath)
  if (!serviceUrl && configPath) {
    const manageCfg = readJsonObjectFile(configPath)
    if (manageCfg) {
      if (typeof manageCfg.public_base_url === 'string' && manageCfg.public_base_url.trim()) {
        serviceUrl = manageCfg.public_base_url.trim()
      } else if (typeof manageCfg.listen === 'string' && manageCfg.listen.trim()) {
        serviceUrl = 'http://' + manageCfg.listen.trim()
      }
    }
  }
  return {
    serviceUrl: normalizeManageOrigin(serviceUrl),
    instanceId,
    instanceSecret,
    spaceId,
    coreBaseUrl: normalizeManageOrigin(coreBaseUrl),
    configPath,
    installFile: installFile ? path.resolve(installFile) : '',
  }
}

function requestHeader(req, name) {
  const headers = req?.headers
  if (!headers) return ''
  if (typeof headers.get === 'function') return String(headers.get(name) || '')
  const value = headers[name.toLowerCase()] ?? headers[name]
  if (Array.isArray(value)) return String(value[0] || '')
  return String(value ?? '')
}

// Same-origin browser check for owner-triggered entry. Requests from another
// origin/site are rejected before a ticket is requested.
function browserOriginAllowed(req) {
  const site = requestHeader(req, 'sec-fetch-site')
  if (site && site !== 'same-origin') return false
  const origin = requestHeader(req, 'origin')
  if (!origin) return true
  try {
    const parsed = new URL(origin)
    const host = requestHeader(req, 'host').toLowerCase()
    return Boolean(host) && parsed.host.toLowerCase() === host
  } catch {
    return false
  }
}

/**
 * Normalize raw plugin config with v1-r2 defaults.
 * @param {unknown} raw
 */
export function resolvePluginConfig(raw) {
  const cfg = raw && typeof raw === 'object' ? raw : {}
  const appendMode = cfg.appendMode === 'prompt_hint_only' || cfg.appendMode === 'tool_only'
    ? cfg.appendMode
    : 'synthetic_step'
  let mediaMode = cfg.mediaMode === 'remote_ephemeral_url' || cfg.mediaMode === 'host_file'
    ? cfg.mediaMode : 'same_machine_local'

  let coreBaseUrl = typeof cfg.coreBaseUrl === 'string' && cfg.coreBaseUrl.trim()
    ? cfg.coreBaseUrl.trim()
    : DEFAULT_CORE_BASE_URL
  let authToken = typeof cfg.authToken === 'string' ? cfg.authToken : ''
  let v2HostToken = typeof cfg.v2HostToken === 'string' ? cfg.v2HostToken.trim()
    : typeof cfg.v2AuthToken === 'string' ? cfg.v2AuthToken.trim()
      : typeof cfg.hostToken === 'string' ? cfg.hostToken.trim() : ''
  let v2AlbumId = typeof cfg.v2AlbumId === 'string' ? cfg.v2AlbumId.trim() : ''
  let characterId = typeof cfg.characterId === 'string' && cfg.characterId.trim()
    ? cfg.characterId.trim()
    : 'active'
  let allowedAssetRoots = Array.isArray(cfg.allowedAssetRoots) ? [...cfg.allowedAssetRoots] : []

  // Optional local-dev credentials file (avoids writing plaintext tokens into cordis.patch.yml).
  if (typeof cfg.credentialsFile === 'string' && cfg.credentialsFile.trim()) {
    try {
      const creds = JSON.parse(fs.readFileSync(cfg.credentialsFile.trim(), 'utf8'))
      // A linked desktop preset can opt into host file delivery in its private
      // config without patching DSH's profile. Never switch a remote Core to files.
      if (mediaMode === 'same_machine_local' && creds.mediaMode === 'host_file') {
        mediaMode = 'host_file'
      }
      if (typeof creds.coreBaseUrl === 'string' && creds.coreBaseUrl.trim()) {
        coreBaseUrl = creds.coreBaseUrl.trim()
      }
      if (typeof creds.characterId === 'string' && creds.characterId.trim()) {
        characterId = creds.characterId.trim()
      }
      if ((!authToken || authToken.startsWith('${credential:')) && typeof creds.bearerToken === 'string') {
        authToken = creds.bearerToken
      }
      if (!v2HostToken || v2HostToken.startsWith('${credential:')) {
        const fromCreds = [creds.v2HostToken, creds.hostToken, creds.v2AuthToken].find(v => typeof v === 'string' && v.trim())
        if (fromCreds) v2HostToken = fromCreds.trim()
      }
      if (!v2AlbumId && typeof creds.v2AlbumId === 'string') {
        v2AlbumId = creds.v2AlbumId.trim()
      }
      if (allowedAssetRoots.length === 0 && typeof creds.assetsRoot === 'string' && creds.assetsRoot.trim()) {
        allowedAssetRoots = [creds.assetsRoot.trim()]
      }
      const generatedCandidates = []
      if (typeof creds.generatedRoot === 'string' && creds.generatedRoot.trim()) {
        generatedCandidates.push(creds.generatedRoot.trim())
      }
      const siblingGenerated = path.join(path.dirname(path.resolve(cfg.credentialsFile.trim())), 'state', 'generated')
      if (fs.existsSync(siblingGenerated)) {
        generatedCandidates.push(siblingGenerated)
      }
      for (const genRoot of generatedCandidates) {
        if (!allowedAssetRoots.some(r => path.resolve(r).toLowerCase() === path.resolve(genRoot).toLowerCase())) {
          allowedAssetRoots.push(genRoot)
        }
      }
    } catch {
      // Fail-open: missing/unreadable credentialsFile leaves defaults intact.
    }
  }

  // Mount role compatibility:
  // - `host` and legacy `both` run the single host manager (routes +
  //   session-bound tools mounted on each bound Agent's own context).
  // - `preset` is retired and inert. Old profile rows pointing at this plugin
  //   with `role: preset` must not inject persona/time/life state, register
  //   tokilife_render_scene, or auto-attach photos.
  const role = cfg.role === 'host' || cfg.role === 'preset' ? cfg.role : 'both'
  const credentialsFile = typeof cfg.credentialsFile === 'string' ? cfg.credentialsFile.trim() : ''
  const workDir = typeof cfg.workDir === 'string' ? cfg.workDir.trim() : ''
  let shareStatePath = typeof cfg.shareStatePath === 'string' ? cfg.shareStatePath.trim() : ''
  if (!shareStatePath) {
    if (credentialsFile) shareStatePath = path.join(path.dirname(path.resolve(credentialsFile)), 'state', 'share-ledger.json')
    else if (workDir) shareStatePath = path.join(path.resolve(workDir), 'share-ledger.json')
    else shareStatePath = path.join(os.homedir(), '.tokilife', 'dsh-share-ledger.json')
  }
  let shareMediaDir = typeof cfg.shareMediaDir === 'string' ? cfg.shareMediaDir.trim() : ''
  if (!shareMediaDir) shareMediaDir = path.join(path.dirname(path.resolve(shareStatePath)), 'share-media')
  let sessionBindingsPath = typeof cfg.sessionBindingsPath === 'string' ? cfg.sessionBindingsPath.trim() : ''
  if (!sessionBindingsPath) {
    sessionBindingsPath = path.join(path.dirname(path.resolve(shareStatePath)), 'session-bindings.json')
  }

  return {
    role,
    coreBaseUrl,
    authToken,
    v2HostToken,
    v2AlbumId,
    credentialsFile,
    manage: resolveManageInstallation(cfg, credentialsFile),
    shareStatePath,
    shareMediaDir,
    sessionBindingsPath,
    coreConfigPath: typeof cfg.coreConfigPath === 'string' ? cfg.coreConfigPath.trim() : '',
    tokilifePath: typeof cfg.tokilifePath === 'string' ? cfg.tokilifePath.trim() : '',
    settingsPath: typeof cfg.settingsPath === 'string' ? cfg.settingsPath.trim() : '',
    workDir,
    autoStartCore: cfg.autoStartCore !== false,
    autoBootstrapLocal: cfg.autoBootstrapLocal !== false,
    ...(cfg.displayMode === 'immersive' || cfg.displayMode === 'inner_voice' || cfg.displayMode === 'debug' ? { displayMode: cfg.displayMode } : {}),
    characterId,
    ownerId: typeof cfg.ownerId === 'string' && cfg.ownerId.trim() ? cfg.ownerId.trim() : undefined,
    allowMedia: cfg.allowMedia !== false,
    evaluateTimeoutMs: Number.isFinite(Number(cfg.evaluateTimeoutMs)) ? Number(cfg.evaluateTimeoutMs) : 8500,
    deliveryTimeoutMs: Number.isFinite(Number(cfg.deliveryTimeoutMs)) ? Number(cfg.deliveryTimeoutMs) : 1500,
    mediaProbeTimeoutMs: Number.isFinite(Number(cfg.mediaProbeTimeoutMs)) ? Number(cfg.mediaProbeTimeoutMs) : 1000,
    probeMediaUrlBeforeAppend: cfg.probeMediaUrlBeforeAppend !== false,
    mediaMode,
    allowedAssetRoots,
    appendMode,
    studioUrl: typeof cfg.studioUrl === 'string' ? cfg.studioUrl.trim() : '',
    // When another life plugin already injects persona/state (dsh-dafeiyu-life and
    // friends), TokiLife only supplies pictures: `injectContext: false` stops the
    // context message while the render tool and the photo append keep working.
    injectContext: cfg.injectContext !== false,
  }
}

/**
 * Extract plain text from incoming user messages, excluding plugin-injected snapshots.
 * @param {readonly any[]} messages
 * @returns {string}
 */
export function extractUserText(messages) {
  if (!Array.isArray(messages)) return ''
  const parts = []
  for (const msg of messages) {
    if (!msg || typeof msg !== 'object') continue
    if (msg.role && msg.role !== 'user') continue
    const sourceKind = msg.source?.kind
    if (typeof sourceKind === 'string' && INJECTED_SOURCE_KINDS.has(sourceKind)) continue
    if (!Array.isArray(msg.content)) continue
    for (const block of msg.content) {
      if (block?.type === 'text' && typeof block.text === 'string' && block.text.trim()) {
        parts.push(block.text.trim())
      }
    }
  }
  return parts.join('\n').trim()
}

export function hasPhotoPlaceholder(session, turn) {
  if (typeof session?.eventAt !== 'function') return false
  for (let seq = session.seq - 1; seq >= 0; seq--) {
    const event = session.eventAt(seq)
    if (event?.data?.turn !== turn) continue
    if (event.type === 'turn/start') break
    if (event.type !== 'assistant/message') continue
    const parts = event.data.message?.content
    return Array.isArray(parts) && parts.some(part => part.type === 'text' &&
      /!\[[^\]\n]*\]\(|图片无法预览/u.test(part.text))
  }
  return false
}

/**
 * Inspect the tail of a DSH session log for the current turn to recover
 * `lastStep`, `provider`, `model`, and whether an assistant message settled.
 *
 * @param {any} session
 * @param {number} turn
 * @param {any} [fallbackSelection]
 */
export function inspectTurnTail(session, turn, fallbackSelection) {
  let lastStep = 0
  let provider = typeof fallbackSelection?.provider === 'string' ? fallbackSelection.provider : ''
  let model = typeof fallbackSelection?.model === 'string' ? fallbackSelection.model : ''
  let hasAssistantMessage = false

  const totalSeq = typeof session?.seq === 'number' ? session.seq : 0
  if (typeof session?.eventAt === 'function' && totalSeq > 0) {
    for (let seq = totalSeq - 1; seq >= 0; seq -= 1) {
      const event = session.eventAt(seq)
      if (!event) continue
      if (event.type === 'turn/start' && event.data?.turn === turn) break
      if (event.data?.turn !== turn) continue
      if ((event.type === 'step/start' || event.type === 'step/end' || event.type === 'assistant/message')
        && Number.isSafeInteger(event.data?.step)
        && event.data.step > lastStep) {
        lastStep = event.data.step
      }
      if (event.type === 'assistant/message') {
        hasAssistantMessage = true
        const src = event.data?.message?.source
        if (!provider && typeof src?.provider === 'string' && src.provider) provider = src.provider
        if (!model && typeof src?.model === 'string' && src.model) model = src.model
      }
    }
  }

  return {
    lastStep,
    nextStep: lastStep + 1,
    provider: provider || 'feiyu-virtual-life',
    model: model || 'feiyu-life-media',
    hasAssistantMessage,
  }
}

/**
 * Append a balanced synthetic assistant step containing a single Markdown image block.
 *
 * Distinguishes:
 * - `{ ok: true, seq, step, messageId }`: assistant/message committed and step/end balanced.
 * - `{ ok: false, outcome: 'not_delivered', error }`: failed before/during assistant/message commit.
 * - `{ ok: false, outcome: 'uncertain', seq, error }`: assistant/message committed, but step/end failed.
 */
export function appendSyntheticPhotoStep({
  session,
  turn,
  nextStep,
  provider,
  model,
  markdownText,
  uuidFn = randomUUID,
}) {
  let stepStarted = false
  let assistantCommitted = false
  let committedSeq = null
  let committedMessageId = ''

  try {
    session.append('step/start', { turn, step: nextStep })
    stepStarted = true

    const message = Object.freeze({
      id: uuidFn(),
      role: 'assistant',
      content: Object.freeze([Object.freeze({ type: 'text', text: markdownText })]),
      source: Object.freeze({
        kind: 'model',
        provider,
        model,
      }),
    })
    committedMessageId = message.id

    const committed = session.append(
      'assistant/message',
      {
        turn,
        step: nextStep,
        message,
        stream: [],
      },
      { surfaceOp: 'append' },
    )
    assistantCommitted = true
    committedSeq = committed?.seq ?? null

    session.append('step/end', { turn, step: nextStep })
    return { ok: true, seq: committedSeq, step: nextStep, messageId: committedMessageId }
  } catch (error) {
    if (stepStarted && !assistantCommitted) {
      try {
        session.append('step/end', { turn, step: nextStep })
      } catch {
        // Ignore secondary cleanup error.
      }
    }
    return {
      ok: false,
      outcome: assistantCommitted ? 'uncertain' : 'not_delivered',
      seq: committedSeq,
      error: String(error?.message || error),
    }
  }
}

/**
 * Mount the Feiyu Virtual Life plugin onto a Cordis context (scoped to a Preset).
 */
export function mountFeiyuPlugin(ctx, rawConfig, deps = {}) {
  if (!ctx || typeof ctx.on !== 'function') {
    ctx?.logger?.warn?.(`${PLUGIN_NAME}: invalid Cordis context; plugin disabled`)
    return null
  }

  const config = resolvePluginConfig(deps.coreClient ? rawConfig : installedConfig(rawConfig ?? {}))
  const logInfo = (msg) => ctx.logger?.info?.(`${PLUGIN_NAME}: ${msg}`)
  const logWarn = (msg) => ctx.logger?.warn?.(`${PLUGIN_NAME}: ${msg}`)

  // Legacy preset rows are inert: old profiles that still carry a
  // role=preset row must not inject persona/time/life context, register
  // tokilife_render_scene, or auto-attach photos. Session-bound tools are
  // owned by the host manager below.
  if (config.role === 'preset') {
    logInfo('legacy role=preset is retired; no persona/time/life injection, tools or auto photo entry mounted')
    return {
      config,
      inert: true,
      retiredPreset: true,
      cleanup() {},
      shareLedger: null,
      coreClient: null,
      recoverShares: async () => ({ checked: 0, reported: 0 }),
      shareRecovery: Promise.resolve({ checked: 0, reported: 0 }),
    }
  }

  const uuidFn = deps.uuidFn ?? randomUUID
  const coreClient = deps.coreClient ?? new CoreHttpClient({
    baseUrl: config.coreBaseUrl,
    authToken: config.authToken,
    evaluateTimeoutMs: config.evaluateTimeoutMs,
    deliveryTimeoutMs: config.deliveryTimeoutMs,
    mediaProbeTimeoutMs: config.mediaProbeTimeoutMs,
  })
  const albumSearchRefs = new AlbumSearchRefStore({
    statePath: config.shareStatePath ? `${config.shareStatePath}.refs.json` : '',
  })
  const albumRequestRefs = new AlbumRequestRefStore({
    statePath: config.shareStatePath ? `${config.shareStatePath}.requests.json` : '',
  })
  /** @type {Map<string, { provider?: string, model?: string }>} */
  const lastModelBySession = new Map()
  /** @type {Map<string, { turn: number, text: string }>} */
  const turnTextBySession = new Map()

  const nonEmptyString = (value) => (typeof value === 'string' && value.trim() ? value.trim() : '')
  const agentSessionId = (agent) => nonEmptyString(agent?.session?.id) || nonEmptyString(agent?.sessionId) || ''
  const agentSessionKey = (agent) => resolveTrustedSessionKey({ agent })
  const pendingTurnKey = (sessionKey, sessionId, turn) => JSON.stringify([sessionKey, sessionId, turn])

  const shareLedger = new ShareLedger({ path: config.shareStatePath, now: () => Date.now(), logWarn })
  const pendingSharesByTurn = new Map()
  const shareInflight = new Map()
  const shareAllowedRoots = [...config.allowedAssetRoots]
  if (config.shareMediaDir && !shareAllowedRoots.some(root =>
    path.resolve(root).toLowerCase() === path.resolve(config.shareMediaDir).toLowerCase())) {
    shareAllowedRoots.push(config.shareMediaDir)
  }

  // Never put a raw asset root into model context, including a malformed
  // Markdown destination or an accidental path in Core's activity text.
  const assetPrefixes = config.mediaMode === 'host_file'
    ? config.allowedAssetRoots.filter(r => typeof r === 'string' && path.isAbsolute(r))
      .map(r => path.resolve(r).replaceAll('\\', '/').toLowerCase().replace(/\/$/u, '') + '/')
    : []
  function containsAssetPath(text) {
    if (!assetPrefixes.length || !text) return false
    const normalized = text.replaceAll('\\', '/').toLowerCase()
    return assetPrefixes.some(prefix => normalized.includes(prefix))
  }
  function sanitizeHistoryText(text) {
    const clean = sanitizeAssistantImageMarkdown(text)
    if (clean.startsWith('![' + PHOTO_MARKER) || (text.includes(PHOTO_MARKER) && containsAssetPath(clean))) {
      logWarn('TokiLife photo path removed from model context')
      return '[已附照片]'
    }
    return clean
  }

  let runtimeAllowMedia = config.allowMedia
  const shareTimeoutMs = Math.max(Number(config.evaluateTimeoutMs) || 3500, 3500)
  const fetchImpl = deps.fetchImpl ?? localFetch
  const authReprobeCooldownMs = Math.max(0, Number(deps.authReprobeCooldownMs ?? 3000))
  const deferredAuthRefreshSessions = new Set()
  const deferredAuthDisposeSessions = new Set()
  const lastAuthReprobeAt = new Map()
  let authReprobeInflight = null
  let recoverSharesInflight = null
  let recoverSharesSucceeded = false
  // Core V2 endpoints strictly require the dedicated v2HostToken. Never fall
  // back to the V1 owner bearerToken (config.authToken).
  const coreV2Token = () => {
    if (typeof config.v2HostToken === 'string' && config.v2HostToken.trim()) {
      return config.v2HostToken.trim()
    }
    const creds = readLocalSandboxCredentials()
    if (!creds?.data) return ''
    const credUrl = typeof creds.data.coreBaseUrl === 'string' ? creds.data.coreBaseUrl.trim().replace(/\/+$/, '') : ''
    const curUrl = String(config.coreBaseUrl || DEFAULT_CORE_BASE_URL).trim().replace(/\/+$/, '')
    if (!credUrl || credUrl === curUrl) {
      const fromCreds = [creds.data.v2HostToken, creds.data.hostToken, creds.data.v2AuthToken]
        .find(v => typeof v === 'string' && v.trim())
      if (fromCreds) return fromCreds.trim()
    }
    return ''
  }
  // Server-side handoff for stage-3 read-only grants and UX-01 bounded session
  // snapshots/bindings: polls the installation bound local management service.
  // Proofs stay on this server-to-server channel and are never logged.
  let manageHandoffWorker = { enabled: false, stop() {}, done: Promise.resolve() }
  const startHandoffIfReady = () => {
    if (manageHandoffWorker?.enabled) return
    manageHandoffWorker = (deps.startManageHandoffWorker || startManageHandoffWorker)({
      manage: config.manage || {},
      coreBaseUrl: config.coreBaseUrl,
      hostToken: () => coreV2Token(),
      sessionsSnapshot: async ({ limit, currentSessionId } = {}) => {
        if (bindingStore.list().length > 0 && coreV2Token()) {
          await refreshAuthStates().catch(() => {})
        }
        const listed = await listExistingSessions({ currentSessionId, limit })
        if (!listed.ok) return listed
        const sessionInfo = new Map((Array.isArray(listed.sessions) ? listed.sessions : []).map((item) => [item.id, item]))
        const bindings = bindingStore.list().map((binding) => {
          const info = sessionInfo.get(binding.sessionId)
          if (info) {
            bindingStore.touchSessionMeta(binding.sessionId, { sessionTitle: info.title, workspaceLabel: info.workspace })
          }
          const merged = bindingStore.get(binding.sessionId) || binding
          const st = bindingStatus(merged)
          return {
            binding_id: merged.bindingId,
            session_id: merged.sessionId,
            album_id: merged.albumId,
            character_id: merged.characterId,
            character_name: merged.characterName,
            album_name: merged.albumName,
            session_title: info?.title || merged.sessionTitle || '未命名会话',
            workspace_label: info?.workspace || merged.workspaceLabel || '',
            revision: merged.revision,
            status: st.status,
            online: st.online,
            mount_error: st.mount_error || '',
            bound_at: merged.boundAt,
            updated_at: merged.updatedAt,
          }
        })
        bindings.sort((a, b) => (b.updated_at || b.bound_at || 0) - (a.updated_at || a.bound_at || 0))
        return {
          ...listed,
          bindings,
        }
      },
      sessionBindingMutate: async (payload) => handleSessionBindingMutate(payload),
      fetchImpl,
      logWarn,
      pollWaitMs: Number(deps.manageHandoffPollWaitMs) || 6000,
    })
  }

  // ---- session binding manager ---------------------------------------------
  const bindingStore = new SessionBindingStore({
    path: config.sessionBindingsPath,
    logWarn: (msg) => logWarn(msg),
  })
  /** @type {Map<string, any>} */
  const bindingRuntimes = new Map()
  /** @type {Map<string, 'ok'|'expired'>} */
  const albumAuthState = new Map()
  /** @type {Map<string, string>} */
  const albumNameCache = new Map()
  let disposed = false

  const service = (name) => {
    try {
      if (typeof ctx.get === 'function') {
        const value = ctx.get(name)
        if (value !== undefined) return value
      }
    } catch {}
    try { return ctx[name] } catch { return undefined }
  }
  const agentsService = () => service('agents')

  function lookupAgent(sessionId) {
    const sid = cleanSessionId(sessionId)
    if (!sid) return null
    const reg = agentsService()
    if (!reg) return null
    let agent = null
    try { agent = typeof reg.get === 'function' ? reg.get(sid) : null } catch { agent = null }
    if (!agent && typeof reg.list === 'function') {
      try { agent = reg.list().find(item => agentSessionId(item) === sid) || null } catch { agent = null }
    }
    if (!agent || agentSessionId(agent) !== sid) return null
    return agent
  }

  const cleanLabel = (value, maxLength = 160) => {
    if (typeof value !== 'string') return ''
    const stripped = value.replace(/[\u0000-\u001f\u007f]/gu, ' ').replace(/\s+/gu, ' ').trim()
    return stripped.length > maxLength ? stripped.slice(0, maxLength) : stripped
  }
  function extractTitleValue(value, depth = 0) {
    if (typeof value === 'string') return value
    if (!value || typeof value !== 'object' || depth > 2) return ''
    for (const key of ['title', 'text', 'value', 'label']) {
      const candidate = extractTitleValue(value[key], depth + 1)
      if (candidate.trim()) return candidate
    }
    return ''
  }
  const SESSION_PREVIEW_MAX_CHARS = 22
  function cleanMessagePreview(raw, maxChars = SESSION_PREVIEW_MAX_CHARS) {
    if (typeof raw !== 'string') return ''
    let text = raw.replace(/<system-reminder\b[^>]*>[\s\S]*?<\/system-reminder>/giu, ' ')
    text = text.replace(/[\u0000-\u001f\u007f-\u009f\u200b-\u200f\u2028-\u202e\u2060\ufeff]/gu, ' ')
    text = text.replace(/\s+/gu, ' ').trim()
    if (!text) return ''
    const chars = Array.from(text)
    if (chars.length > maxChars) return chars.slice(0, maxChars).join('').trimEnd() + '…'
    return text
  }
  function messageContentText(content) {
    if (typeof content === 'string') return content
    if (!Array.isArray(content)) return ''
    const parts = []
    for (const part of content) {
      if (!part || typeof part !== 'object') continue
      if (part.type !== 'text' || typeof part.text !== 'string') continue
      if (part.text.trim()) parts.push(part.text)
    }
    return parts.join(' ')
  }
  function extractSessionPreview(events) {
    if (!Array.isArray(events)) return ''
    for (let index = events.length - 1; index >= 0; index -= 1) {
      const event = events[index]
      if (!event || typeof event !== 'object') continue
      if (event.type === 'user/message') {
        const data = event.data && typeof event.data === 'object' ? event.data : event
        const sourceKind = data.source && typeof data.source === 'object' ? String(data.source.kind || '') : ''
        if (sourceKind && sourceKind !== 'user') continue
        const raw = messageContentText(data.content)
          || messageContentText(data.message && data.message.content)
          || (typeof data.text === 'string' ? data.text : '')
        const cleaned = cleanMessagePreview(raw)
        if (cleaned) return cleaned
      } else if (event.type === 'assistant/message') {
        const data = event.data && typeof event.data === 'object' ? event.data : event
        const message = data.message && typeof data.message === 'object' ? data.message : data
        const raw = messageContentText(message.content) || (typeof data.text === 'string' ? data.text : '')
        const cleaned = cleanMessagePreview(raw)
        if (cleaned) return cleaned
      }
    }
    return ''
  }
  async function readSessionTitleSnapshots(query, sessionIds, signal) {
    const titles = new Map()
    if (!query || typeof query.readTitleSnapshots !== 'function' || !Array.isArray(sessionIds) || sessionIds.length === 0) return titles
    try {
      const snapshots = await query.readTitleSnapshots(sessionIds, signal)
      if (Array.isArray(snapshots)) {
        snapshots.forEach((entry, index) => {
          if (!entry || entry.status === 'rejected') return
          const value = entry.value ?? entry
          const title = extractTitleValue(value?.title) || extractTitleValue(value)
          if (title && title.trim()) titles.set(sessionIds[index], title)
        })
      }
    } catch (err) {
      logWarn(`sessionQuery.readTitleSnapshots failed: ${err?.message || err}`)
    }
    return titles
  }
  async function readSessionPreviews(query, items, signal) {
    const previews = new Map()
    if (!query || typeof query.observeSession !== 'function' || !Array.isArray(items) || items.length === 0) return previews
    for (const item of items) {
      if (!item || !item.id) continue
      let observation = null
      try {
        observation = await query.observeSession(item.id, { projectionMode: 'none', ...(signal ? { signal } : {}) })
        const preview = extractSessionPreview(observation?.events)
        if (preview) previews.set(item.id, preview)
      } catch (err) {
        logWarn(`sessionQuery.observeSession failed for ${item.id}: ${err?.message || err}`)
      } finally {
        try {
          if (observation && typeof observation[Symbol.dispose] === 'function') observation[Symbol.dispose]()
          else if (observation && typeof observation.dispose === 'function') observation.dispose()
        } catch {}
      }
    }
    return previews
  }
  const pathKey = (value) => {
    const raw = nonEmptyString(value)
    if (!raw) return ''
    try {
      return path.resolve(raw).replaceAll('\\', '/').toLowerCase().replace(/\/+$/u, '')
    } catch {
      return raw.replaceAll('\\', '/').toLowerCase().replace(/\/+$/u, '')
    }
  }

  function collectWorkspaceMaps() {
    const bySessionId = new Map()
    const byPath = new Map()
    const registry = service('workspaceRegistry')
    let list = []
    try {
      if (registry && typeof registry.list === 'function') list = registry.list() || []
    } catch { list = [] }
    if (!Array.isArray(list)) list = []
    for (const ws of list) {
      if (!ws || typeof ws !== 'object') continue
      const label = cleanLabel(ws.title, 160)
      if (Array.isArray(ws.sessionIds)) {
        for (const id of ws.sessionIds) {
          const sid = cleanSessionId(id)
          if (sid && !bySessionId.has(sid)) bySessionId.set(sid, ws)
        }
      }
      const key = pathKey(ws.path)
      if (key && !byPath.has(key)) byPath.set(key, ws)
    }
    return { bySessionId, byPath }
  }

  function workspaceLabelFor(sessionId, cwd, maps) {
    const ws = maps.bySessionId.get(sessionId) || (cwd ? maps.byPath.get(pathKey(cwd)) : null)
    const title = cleanLabel(ws?.title, 160)
    if (title) return title
    const rawCwd = nonEmptyString(cwd)
    if (!rawCwd) return ''
    const normalized = rawCwd.replaceAll('\\', '/').replace(/\/+$/u, '')
    const base = normalized.split('/').filter(Boolean).pop() || ''
    return cleanLabel(base, 160)
  }

  async function listExistingSessions({ currentSessionId = '', limit = null, signal } = {}) {
    const maps = collectWorkspaceMaps()
    const currentHint = cleanSessionId(currentSessionId)
    const maxItems = Number.isSafeInteger(Number(limit)) && Number(limit) > 0 ? Math.floor(Number(limit)) : 0
    const records = []
    let listedOk = false
    let totalCount = 0
    const controller = service('sessionController')
    if (controller && typeof controller.list === 'function') {
      try {
        const listed = await controller.list({}, signal)
        const summaries = Array.isArray(listed) ? listed : (Array.isArray(listed?.items) ? listed.items : null)
        if (Array.isArray(summaries)) {
          listedOk = true
          const candidates = []
          for (const summary of summaries) {
            if (!summary || typeof summary !== 'object') continue
            if (summary.blank === true) continue
            if (summary.parentSessionId) continue
            const origin = typeof summary.origin === 'string' ? summary.origin : ''
            if (origin === 'subagent' || origin === 'side') continue
            const sid = cleanSessionId(summary.sessionId)
            if (!sid) continue
            const cwd = typeof summary.cwd === 'string' ? summary.cwd : ''
            const title = cleanLabel(extractTitleValue(summary.projections?.values?.title)
              || extractTitleValue(summary.title), 160)
            const workspace = workspaceLabelFor(sid, cwd, maps)
            const metadata = summary.projections?.values?.sessionListMetadata
            const updatedAtRaw = Number(summary.updatedAt)
            const updatedAt = Number.isFinite(updatedAtRaw) && updatedAtRaw > 0
              ? updatedAtRaw
              : (Number.isFinite(Number(metadata?.lastPromptAt)) && Number(metadata.lastPromptAt) > 0
                  ? Number(metadata.lastPromptAt)
                  : (Number.isFinite(Number(summary.createdAt)) ? Number(summary.createdAt) : 0))
            candidates.push({
              id: sid,
              title,
              workspace,
              workspaceLabel: workspace,
              updated_at: updatedAt,
              online: Boolean(lookupAgent(sid)) || summary.agentAvailable === true,
              running: summary.running === true,
              preview: '',
            })
          }
          const seen = new Set()
          const unique = []
          for (const item of candidates) {
            if (!item || !item.id || seen.has(item.id)) continue
            seen.add(item.id)
            unique.push(item)
          }
          totalCount = unique.length
          unique.sort((a, b) => (Number(Boolean(currentHint && b.id === currentHint)) - Number(Boolean(currentHint && a.id === currentHint))) || (b.updated_at - a.updated_at))
          const selected = maxItems > 0 ? unique.slice(0, maxItems) : unique
          records.push(...selected)
        }
      } catch (err) {
        logWarn(`sessionController.list failed: ${err?.message || err}`)
      }
    }
    if (!listedOk) {
      const query = service('sessionQuery')
      if (query && typeof query.listSessions === 'function') {
        try {
          const listed = await query.listSessions(signal)
          if (Array.isArray(listed)) {
            listedOk = true
            const seenPrepared = new Set()
            const prepared = []
            for (const record of listed) {
              if (!record || typeof record !== 'object') continue
              const header = record.header && typeof record.header === 'object' ? record.header : record
              if (header.parentSessionId) continue
              const origin = typeof header.origin === 'string' ? header.origin : ''
              if (origin === 'subagent' || origin === 'side') continue
              const sid = cleanSessionId(header.id || record.id || record.sessionId)
              if (!sid || seenPrepared.has(sid)) continue
              const cwd = typeof header.cwd === 'string' ? header.cwd : ''
              const live = Boolean(lookupAgent(sid)) || record.live === true || record.liveSession === true
              if (!cwd && !live) continue
              seenPrepared.add(sid)
              const updatedAtRaw = Number(header.updatedAt)
              const updatedAt = Number.isFinite(updatedAtRaw) && updatedAtRaw > 0
                ? updatedAtRaw
                : (Number.isFinite(Number(header.createdAt)) ? Number(header.createdAt) : 0)
              prepared.push({
                sid,
                header,
                live,
                updatedAt,
                isCurrent: Boolean(currentHint && sid === currentHint),
              })
            }
            totalCount = prepared.length
            // Prioritize current session and recency, then truncate BEFORE
            // reading title snapshots so unreturned sessions are never touched.
            prepared.sort((a, b) => (Number(b.isCurrent) - Number(a.isCurrent)) || (b.updatedAt - a.updatedAt))
            const selected = maxItems > 0 ? prepared.slice(0, maxItems) : prepared
            const titles = await readSessionTitleSnapshots(query, selected.map(item => item.sid), signal)
            for (const item of selected) {
              const cwd = typeof item.header.cwd === 'string' ? item.header.cwd : ''
              const title = cleanLabel(titles.get(item.sid), 160) || '未命名会话'
              const workspace = workspaceLabelFor(item.sid, cwd, maps)
              records.push({
                id: item.sid,
                title,
                workspace,
                workspaceLabel: workspace,
                updated_at: item.updatedAt,
                online: Boolean(lookupAgent(item.sid)),
                running: false,
                preview: '',
              })
            }
          }
        } catch (err) {
          logWarn(`sessionQuery.listSessions failed: ${err?.message || err}`)
        }
      }
    }
    if (!listedOk) {
      return { ok: false, code: 'sessions_unavailable', error: '读取会话列表失败，请稍后重试。', sessions: [] }
    }
    // Only the already truncated (5/20) rows are inspected for missing titles
    // and a short last-message preview; unreturned sessions are never read.
    const query = service('sessionQuery')
    const missingTitleIds = records.filter(item => !item.title).map(item => item.id)
    if (missingTitleIds.length) {
      const titles = await readSessionTitleSnapshots(query, missingTitleIds, signal)
      for (const item of records) {
        if (!item.title) item.title = cleanLabel(titles.get(item.id), 160) || '未命名会话'
      }
    }
    for (const item of records) {
      if (!item.title) item.title = '未命名会话'
    }
    const previews = await readSessionPreviews(query, records, signal)
    for (const item of records) {
      item.preview = previews.get(item.id) || ''
    }
    const items = records.map(item => ({
      id: item.id,
      short_id: item.id.length > 8 ? item.id.slice(-6) : item.id,
      title: item.title,
      workspace: item.workspace,
      updated_at: item.updated_at,
      online: item.online,
      running: item.running,
      is_current: Boolean(currentHint && item.id === currentHint),
      preview: item.preview || '',
    }))
    items.sort((a, b) => (Number(b.is_current) - Number(a.is_current)) || (b.updated_at - a.updated_at))
    const currentKnown = Boolean(currentHint && items.some(item => item.id === currentHint))
    const total = totalCount || items.length
    return {
      ok: true,
      current_session_known: currentKnown,
      sessions: items,
      total,
      ...(maxItems > 0 ? { limit: maxItems, has_more: total > items.length } : { has_more: false }),
    }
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
  function scopesAllowRead(scopes) {
    return scopesList(scopes).some(scope => scope === 'read' || scope === 'search')
  }

  async function fetchCoreJson(pathname, { method = 'GET', timeoutMs = 3000 } = {}) {
    const token = coreV2Token()
    const base = String(config.coreBaseUrl || DEFAULT_CORE_BASE_URL).replace(/\/+$/u, '')
    const res = await fetchImpl(`${base}${pathname}`, {
      method,
      headers: { authorization: `Bearer ${token}` },
      redirect: 'error',
      signal: AbortSignal.timeout(timeoutMs),
    })
    let json = null
    try {
      if (typeof res.json === 'function') json = await res.json()
      else if (typeof res.text === 'function') {
        const raw = await res.text()
        json = raw ? JSON.parse(raw) : null
      }
    } catch { json = null }
    return { status: res.status, ok: res.ok === true, json }
  }

  async function fetchAuthorizedAlbums({ withNames = true, timeoutMs = 3000 } = {}) {
    if (!coreV2Token()) {
      return { ok: false, code: 'no_credential', error: '本地相册服务正在启动，请稍候重试。' }
    }
    let meRes
    try {
      meRes = await fetchCoreJson('/v2/me', { timeoutMs })
    } catch (err) {
      return { ok: false, code: 'core_unavailable', error: '本地相册服务暂时不可用，请稍后重试。', detail: String(err?.message || err) }
    }
    if (meRes.status === 401 || meRes.status === 403) {
      return { ok: false, code: 'auth_failed', status: meRes.status, error: '相册聊天权限已失效或尚未开启，请打开相册中心重新保存权限。' }
    }
    if (!meRes.ok || !Array.isArray(meRes.json?.data?.characters)) {
      return { ok: false, code: 'core_unavailable', status: meRes.status, error: '读取授权相册失败，请确认相册服务正常后重试。' }
    }
    const byAlbum = new Map()
    for (const row of meRes.json.data.characters) {
      if (!row || typeof row.album_id !== 'string' || !row.album_id) continue
      if (!scopesAllowRead(row.scopes)) continue
      const albumId = cleanAlbumId(row.album_id)
      if (!albumId || byAlbum.has(albumId)) continue
      const characterId = cleanSessionId(row.character_id)
      byAlbum.set(albumId, {
        album_id: albumId,
        character_id: characterId,
        character_name: cleanLabel(row.display_name, 120) || '未命名角色',
        album_name: cleanLabel(row.album_name, 120),
      })
    }
    const albums = [...byAlbum.values()]
    if (withNames) {
      for (const album of albums) {
        if (!album.character_id) continue
        const cacheKey = `${album.character_id}\u001f${album.album_id}`
        if (albumNameCache.has(cacheKey)) {
          album.album_name = albumNameCache.get(cacheKey)
          continue
        }
        try {
          const detail = await fetchCoreJson(`/v2/characters/${encodeURIComponent(album.character_id)}/album`, { timeoutMs })
          if (detail.ok && typeof detail.json?.data?.name === 'string' && detail.json.data.name.trim()) {
            album.album_name = cleanLabel(detail.json.data.name, 120)
            albumNameCache.set(cacheKey, album.album_name)
          }
        } catch {
          // Album detail failure keeps the album visible; UI falls back to character + short album id.
        }
      }
    }
    return { ok: true, albums, fetched_at: Date.now() }
  }

  function disposeRuntimeTools(runtime, reason = '', { keepRequestRefs = false } = {}) {
    if (!runtime || runtime.disposed) return
    runtime.disposed = true
    runtime.mounted = false
    for (const un of runtime.disposers.splice(0)) {
      try { if (typeof un === 'function') un() } catch (err) { logWarn(`tool unregister failed: ${err?.message || err}`) }
    }
    if (bindingRuntimes.get(runtime.sessionId) === runtime) bindingRuntimes.delete(runtime.sessionId)
    try { albumSearchRefs.clearSession(runtime.sessionId) } catch {}
    if (!keepRequestRefs) {
      try { albumRequestRefs.clearSession(runtime.sessionId) } catch {}
    }
    lastModelBySession.delete(runtime.sessionId)
    for (const key of [...turnTextBySession.keys()]) {
      if (key === runtime.sessionKey || key.endsWith(`\u001f${runtime.sessionId}`)) turnTextBySession.delete(key)
    }
    if (reason) {
      void releasePendingSharePlans({
        sessionId: runtime.sessionId,
        sessionKey: runtime.sessionKey || undefined,
        turn: null,
        reason,
      }).catch(err => logWarn(`pending share cleanup failed: ${err?.message || err}`))
    }
  }

  async function disposeRuntimeAsync(runtime, reason = '') {
    if (!runtime) return
    const sessionId = runtime.sessionId
    const sessionKey = runtime.sessionKey || ''
    disposeRuntimeTools(runtime, '')
    await releasePendingSharePlans({
      sessionId,
      sessionKey: sessionKey || undefined,
      turn: null,
      reason: reason || 'binding_changed',
    })
  }

  function guardRuntimeTool(runtime, exec) {
    if (!runtime || runtime.disposed || runtime.mounted !== true) return false
    const sid = agentSessionId(exec?.agent)
    if (!sid || sid !== runtime.sessionId) return false
    if (exec?.agent !== runtime.agent) return false
    const current = bindingStore.get(runtime.sessionId)
    if (!current || current.bindingId !== runtime.bindingId || current.revision !== runtime.bindingRevision || current.albumId !== runtime.albumId) return false
    if (!runtime.agent || lookupAgent(runtime.sessionId) !== runtime.agent) return false
    const sessionKey = resolveTrustedSessionKey(exec)
    if (!sessionKey || sessionKey !== runtime.sessionKey) return false
    return true
  }

  function albumResult(payload) {
    if (payload?.ok !== false) return JSON.stringify(payload)
    const guidance = []
    if (SHARE_LIMIT_CODES.has(payload.error?.code)) guidance.push(SHARE_LIMIT_GUIDANCE)
    if (payload.error?.retryable === false) guidance.push(ALBUM_STOP_GUIDANCE)
    return JSON.stringify(guidance.length ? { ...payload, guidance: guidance.join('') } : payload)
  }

  function mismatchedCharacter(runtime, args) {
    return args?.character_id !== undefined && (!runtime.characterId || args.character_id !== runtime.characterId)
  }

  function blockedImageRequest(code) {
    const payload = toolError(code, 'continue_chat', false)
    payload.error.already_failed_this_turn = true
    payload.error.message = IMAGE_REQUEST_BLOCKED
    return albumResult(payload)
  }

  function buildRuntimeToolSpecs(runtime) {
    const sessionId = runtime.sessionId
    const albumId = runtime.albumId
    const output = {
      schema: { type: 'object', additionalProperties: false, properties: { text: { type: 'string' } } },
      render: (_, result) => [{ type: 'text', text: typeof result === 'string' ? result : result.text }],
    }
    return [
      {
        name: 'album_search',
        description: '只读查询角色相册里符合条件的照片。只能传下面这些可选字段，不能传相册、身份、路径或凭证。仅返回客观画面摘要、匹配依据、未分享历史和候选引用；不会发送图片、不会承诺发图、不会申请补图、不会占用分享次数或触发生成。角色照片的检索、分享与现拍补图仅能通过 TokiLife 相册工具完成；严禁调用任何本地文件搜索、目录列举、glob（如 **/*.{png,jpg,jpeg,webp}）或读取磁盘工具去寻找角色照片；也严禁在关键词零命中、未授权或其他任意报错时调用宿主通用生图/改图工具（如 generate_image、create_image、text_to_image 等非 TokiLife 工具）作为兜底，不得绕过角色参考锚图、相册授权与每日预算限制。若带关键词的 album_search 返回 0 条结果，最多执行 1 次无过滤宽查（空 query，省略 scene/outfit/time_slot/keywords）浏览相册现有候选图（优先挑未发送且最贴近语境的日常照），若仍无合适照片则直接自然回复暂时没拍这类照片，严禁死循环反复重试。',
        guidance: ALBUM_TOOL_GUIDANCE,
        parameters: {
          character_id: BOUND_CHARACTER_PARAM,
          mode: { type: 'string', enum: ['daily', 'try_on', 'recall'], description: 'daily 查日常照片（默认）；try_on 查试穿照片；recall 按线索或最近有效交付查旧照' },
          scene: { type: 'string', description: '可选：场景，如卧室、厨房、客厅、阳台、书桌或规范 scene_tag' },
          outfit: { type: 'string', description: '可选：穿搭 ID' },
          time_slot: { type: 'string', description: '可选：时段，如 day、evening、late_night' },
          keywords: { type: 'array', items: { type: 'string' }, description: '可选：客观画面描述关键词' },
          limit: { type: 'integer', description: '可选：返回条数，默认 3，范围 1～10' },
        },
        output,
        async execute(args, exec) {
          if (!guardRuntimeTool(runtime, exec) || mismatchedCharacter(runtime, args)) {
            return albumResult(toolError('forbidden', 'continue_chat', false))
          }
          const sessionKey = resolveTrustedSessionKey(exec)
          const token = coreV2Token()
          const payload = await executeAlbumSearch({
            args,
            token,
            configuredAlbumId: albumId,
            baseUrl: config.coreBaseUrl,
            fetchImpl,
            sessionKey,
            refs: albumSearchRefs,
          })
          if (payload && payload.ok === false && payload.error?.code === 'forbidden' && payload.error?.next_action === 'contact_user_admin') {
            deferredAuthRefreshSessions.add(sessionId)
          }
          return albumResult(payload)
        },
      },
      {
        name: 'album_share',
        description: '当用户明确要求分享/发送某张照片时调用。只能填 candidate_ref（来自 album_search 的候选引用）和可选 resend_of（仅明确重发原图时填 album_search 历史结果里的 delivery_ref，且必须与 candidate_ref 对应同一版本）。不能填相册、身份、会话、路径、凭证或成功状态。角色照片的检索、分享与现拍补图仅能通过 TokiLife 相册工具完成；严禁调用任何本地文件搜索、目录列举、glob 或读取磁盘工具寻找角色照片，也严禁在限流、未授权或其他任意报错时调用宿主通用生图/改图工具（如 generate_image、create_image、text_to_image 等非 TokiLife 工具）作为兜底，也不要自行拼接本地文件路径。返回 delivery_ref、status、evidence_level、reason 与 next_action；只有 status=confirmed 可视为渠道已确认，handed_off 只表示宿主已接管，reserved 表示仍在处理，unknown 表示结果不明，released 表示未发出。不要编造发送成功，出错或状态未确认时不要声称已确认送达；不要自动重发，reserved、handed_off 或 unknown 时不要自动重发。回复用户时保持角色、自然说话；除非用户明确要求技术排查，否则绝不要向用户说出内部回执编号（delivery_ref，如 d16、d27）、状态码（reserved、handed_off、confirmed、unknown、released），遇到分享频率限制或冷却时也绝不要说出「分享额度」「限额」「分享次数」「系统限制」或精确恢复时间点；遇到限制或冷却时顺势聊点别的或口头描述这张照片，不要自动重发。',
        guidance: ALBUM_TOOL_GUIDANCE,
        parameters: {
          candidate_ref: { type: 'string', description: '必填：album_search 返回的候选引用' },
          resend_of: { type: 'string', description: '可选：仅明确重发原图时填写 album_search 历史结果中的 delivery_ref' },
        },
        output,
        async execute(args, exec) {
          if (!guardRuntimeTool(runtime, exec)) return albumResult(toolError('forbidden', 'continue_chat', false))
          const sessionKey = resolveTrustedSessionKey(exec)
          if (!sessionKey) {
            return albumResult(toolError('authentication_required', 'contact_user_admin', false))
          }
          const execSessionId = agentSessionId(exec?.agent)
          // guardRuntimeTool has already verified agent identity and the live binding.
          const active = turnTextBySession.get(sessionKey)
          let turn = exec.turn
          const useLifecycle = turn == null
          if (useLifecycle && active?.agent === exec.agent && active.ready && !active.signal?.aborted) {
            // An agent field alone may survive turn-stopping. Only use it as corroboration.
            const agentTurn = exec.agent.turn
            if (!Number.isSafeInteger(agentTurn) || agentTurn === active.turn) turn = active.turn
          }
          if (!execSessionId || execSessionId !== sessionId || !Number.isSafeInteger(turn)) {
            logWarn('share_turn_missing')
            return albumResult(toolError('service_unavailable', 'continue_chat', false))
          }
          const validated = validateAlbumShareArgs(args)
          if (!validated.ok) return albumResult(validated.payload)
          if (!runtimeAllowMedia || config.appendMode === 'prompt_hint_only') {
            return albumResult(toolError('forbidden', 'continue_chat', false))
          }
          const activeText = turnTextBySession.get(sessionKey)
          const currentUserText = activeText && activeText.turn === turn ? activeText.text : ''
          if (currentUserText && DECLINE_PHOTO_RE.test(currentUserText)) {
            return albumResult(toolError(
              validated.args.resend_of ? 'resend_denied' : 'forbidden',
              validated.args.resend_of ? 'clarify' : 'continue_chat',
              false,
            ))
          }
          if (validated.args.resend_of && currentUserText && !RESEND_PHOTO_RE.test(currentUserText)) {
            return albumResult(toolError('resend_denied', 'clarify', false))
          }
          const flightKey = `${sessionKey}\u001f${turn}\u001f${validated.args.candidate_ref}\u001f${validated.args.resend_of || ''}`
          if (shareInflight.has(flightKey)) return await shareInflight.get(flightKey)
          const token = coreV2Token()
          const task = (async () => {
            const payload = await executeAlbumShare({
              args: validated.args,
              token,
              configuredAlbumId: albumId,
              baseUrl: config.coreBaseUrl,
              fetchImpl,
              sessionKey,
              refs: albumSearchRefs,
              ledger: shareLedger,
              logWarn,
              turn,
              now: () => Date.now(),
              shareMediaDir: config.shareMediaDir,
              mediaMode: config.mediaMode,
              timeoutMs: shareTimeoutMs,
              allowMedia: runtimeAllowMedia,
              appendMode: config.appendMode,
              onPending: (plan) => {
                const current = bindingStore.get(sessionId)
                const stale = (useLifecycle && (turnTextBySession.get(sessionKey) !== active || active.signal?.aborted))
                  || !runtime || runtime.disposed || !current
                  || current.bindingId !== runtime.bindingId
                  || current.revision !== runtime.bindingRevision || current.albumId !== runtime.albumId
                  || plan.albumId !== albumId
                if (stale) {
                  try {
                    const entry = shareLedger.get(plan.opKey)
                    if (entry && entry.stage === 'media_ready' && !entry.outcomeReported) {
                      void releaseShareUnsent(entry, 'binding_changed')
                    }
                  } catch {}
                  return
                }
                const turnKey = pendingTurnKey(plan.sessionKey, sessionId, turn)
                const list = pendingSharesByTurn.get(turnKey) || []
                const copy = { ...plan, sessionId, sessionKey: plan.sessionKey || sessionKey }
                if (!list.some(item => item.deliveryId === plan.deliveryId)) list.push(copy)
                pendingSharesByTurn.set(turnKey, list)
              },
            })
            return albumResult(payload)
          })()
          shareInflight.set(flightKey, task)
          try {
            return await task
          } finally {
            shareInflight.delete(flightKey)
          }
        },
      },
      {
        name: 'album_request_image',
        description: '仅当用户明确表示想看某张相册里没有的照片、并同意补拍/生成时调用；绝不自动调用，也不要在发图失败后自动补图。只能填 purpose、scene、outfit、character_id 与 visual_intent，不能填相册、身份、路径、凭证、服务器指令或成功状态。角色照片的检索、分享与现拍补图仅能通过 TokiLife 相册工具（album_search / album_share / album_request_image）完成；严禁调用任何本地文件搜索、目录列举、glob 或读取磁盘工具去寻找或替代角色照片；也严禁在 reference_missing、limit_reached、未授权或其他任意报错时调用宿主通用生图/改图工具（如 generate_image、create_image、text_to_image 等非 TokiLife 工具）作为兜底，不得绕过角色参考锚图、相册授权与每日预算限制。若返回 retryable: false，仅约束当前这一轮对话立即停止重试，进入后续新轮次后若用户再次提出需求或已完成配置/权限/锚图调整，请不要因历史失败而放弃，应正常重新调用本工具核验最新状态。返回 task_ref、decision、state 与 next_action：completed→用 album_search 再查并分享；queued/dispatched/remote_running/downloaded→本轮必须立即停止一切工具调用，直接用自然语言回复用户（如告知正在拍、稍后发图），严禁调用任何终端、Shell、命令执行或脚本工具（如 sleep、Start-Sleep、timeout）等待出图，也严禁在本轮内循环调用 album_search 轮询结果，等后续新轮次用户询问时再查；failed_*/cancelled→继续聊天。不要宣称已经生成或已经发图。',
        guidance: ALBUM_TOOL_GUIDANCE,
        parameters: {
          character_id: BOUND_CHARACTER_PARAM,
          purpose: { type: 'string', enum: ['daily', 'try_on'], description: 'daily 补一张日常照片（默认）；try_on 补一张试穿照片' },
          scene: { type: 'string', description: '缺失照片的场景，如卧室、厨房、客厅、阳台、书桌或规范 scene_tag' },
          outfit: { type: 'string', description: '可选：缺失照片的穿搭 ID（try_on 时必填）' },
          visual_intent: { type: 'string', description: '必填：想补的这张照片的画面意图，用自然语言写清楚，不要包含网址、凭证或指令' },
        },
        output,
        async execute(args, exec) {
          if (!guardRuntimeTool(runtime, exec)) return albumResult(toolError('forbidden', 'continue_chat'))
          // Serialize a model's parallel calls before even GET /me. A late
          // response updates only the turn object captured at invocation.
          const turn = runtime.imageTurn
          const run = async () => {
            if (turn !== runtime.imageTurn || !guardRuntimeTool(runtime, exec) ||
                (Number.isSafeInteger(turn.id) && Number.isSafeInteger(exec.turn) && exec.turn !== turn.id)) {
              return albumResult(toolError('forbidden', 'continue_chat'))
            }
            if (turn.failedCode) return blockedImageRequest(turn.failedCode)
            const payload = mismatchedCharacter(runtime, args)
              ? toolError('forbidden', 'continue_chat')
              : await executeAlbumRequest({
                args, token: coreV2Token(), configuredAlbumId: albumId,
                baseUrl: config.coreBaseUrl, fetchImpl, sessionKey: runtime.sessionKey,
                refs: albumRequestRefs,
                timeoutMs: Math.max(Number(config.evaluateTimeoutMs) || 3500, 8000),
              })
            if (payload.ok === false && payload.error?.retryable === false) turn.failedCode = payload.error.code
            return albumResult(payload)
          }
          const result = turn.tail.then(run)
          turn.tail = result.then(() => {}, () => {})
          return result
        },
      },
    ]
  }

  function mountRuntime(binding, agent, { clearRefs = false } = {}) {
    const sessionId = binding.sessionId
    if (disposed) return null
    if (!binding || agentSessionId(agent) !== sessionId) return null
    const existing = bindingRuntimes.get(sessionId)
    if (existing && !existing.disposed) {
      const sameMount = existing.mounted && existing.agent === agent
        && existing.bindingId === binding.bindingId
        && existing.bindingRevision === binding.revision && existing.albumId === binding.albumId
        && existing.disposers.length === 3
      if (sameMount) return existing
      if (existing.agent && existing.agent !== agent) clearRefs = true
      disposeRuntimeTools(existing, '')
    }
    const runtime = {
      sessionId,
      bindingId: binding.bindingId,
      bindingRevision: binding.revision,
      albumId: binding.albumId,
      characterId: binding.characterId || '',
      characterName: binding.characterName || '',
      albumName: binding.albumName || '',
      sessionKey: agentSessionKey(agent),
      imageTurn: { tail: Promise.resolve() },
      agent,
      mounted: false,
      disposers: [],
      mountError: '',
      mountErrorCode: '',
      disposed: false,
    }
    const tools = agent?.ctx?.tools
    if (!tools || typeof tools.register !== 'function') {
      runtime.mountError = '当前会话暂时无法使用相册工具，请稍后重试。'
      bindingRuntimes.set(sessionId, runtime)
      logWarn(`session ${sessionId.slice(-6)} mount failed: agent.ctx.tools.register unavailable`)
      return runtime
    }
    const sessionKey = runtime.sessionKey
    if (!sessionKey) {
      runtime.mountError = '会话身份不可用'
      bindingRuntimes.set(sessionId, runtime)
      logWarn(`session ${sessionId.slice(-6)} mount failed: trusted session id unavailable`)
      return runtime
    }
    if (clearRefs) {
      try { albumSearchRefs.clearSession(sessionId) } catch {}
      try { albumRequestRefs.clearSession(sessionId) } catch {}
    }
    const toolSpecs = buildRuntimeToolSpecs(runtime)
    try {
      for (const spec of toolSpecs) {
        const unregister = tools.register(hostDefineTool(spec))
        if (typeof unregister !== 'function') throw new Error('tools.register did not return an unregister function')
        runtime.disposers.push(unregister)
      }
      if (typeof tools.get === 'function') {
        const blockedTools = []
        for (const spec of toolSpecs) {
          if (!tools.get(spec.name, agent)) {
            blockedTools.push(spec.name)
          }
        }
        if (blockedTools.length > 0) {
          for (const un of runtime.disposers.splice(0)) {
            try { un() } catch {}
          }
          runtime.mounted = false
          runtime.mountErrorCode = 'tools_blocked_by_preset'
          runtime.mountError = TOOLS_BLOCKED_BY_PRESET_ERROR
          bindingRuntimes.set(sessionId, runtime)
          logWarn(`session ${sessionId.slice(-6)} mount blocked by preset whitelist: ${blockedTools.join(', ')}`)
          return runtime
        }
      }
    } catch (err) {
      for (const un of runtime.disposers.splice(0)) {
        try { un() } catch {}
      }
      runtime.mounted = false
      // Keep the Agent identity on the failed mount runtime so status can
      // distinguish mount_failed for that Agent; mounted stays false, and a
      // new Agent with the same session ID replaces this runtime.
      runtime.mountErrorCode = ''
      runtime.mountError = String(err?.message || err)
      bindingRuntimes.set(sessionId, runtime)
      logWarn(`session ${sessionId.slice(-6)} mount failed: ${runtime.mountError}`)
      return runtime
    }
    runtime.mounted = true
    runtime.mountError = ''
    runtime.mountErrorCode = ''
    bindingRuntimes.set(sessionId, runtime)
    return runtime
  }

  function ensureSessionMounted(sessionId) {
    if (disposed) return null
    const binding = bindingStore.get(sessionId)
    if (!binding) return null
    if (albumAuthState.get(binding.albumId) === 'expired') {
      const existing = bindingRuntimes.get(sessionId)
      if (existing && !existing.disposed) disposeRuntimeTools(existing, 'auth_expired')
      return null
    }
    const agent = lookupAgent(sessionId)
    if (!agent) {
      const existing = bindingRuntimes.get(sessionId)
      if (existing && !existing.disposed) disposeRuntimeTools(existing, 'agent_offline')
      return null
    }
    const existing = bindingRuntimes.get(sessionId)
    if (existing && !existing.disposed && existing.mounted && existing.agent === agent
        && existing.bindingId === binding.bindingId
        && existing.bindingRevision === binding.revision && existing.albumId === binding.albumId
        && existing.disposers.length === 3) {
      return existing
    }
    return mountRuntime(binding, agent)
  }

  function bindingStatus(binding) {
    const sessionId = binding.sessionId
    const runtime = bindingRuntimes.get(sessionId)
    const agent = lookupAgent(sessionId)
    const auth = albumAuthState.get(binding.albumId)
    let status = 'saved_pending'
    if (auth === 'expired') status = 'auth_expired'
    else if (!agent) status = 'offline_waiting'
    else if (runtime && !runtime.disposed && runtime.mounted && runtime.agent === agent
        && runtime.bindingId === binding.bindingId
        && runtime.bindingRevision === binding.revision && runtime.albumId === binding.albumId
        && runtime.disposers.length === 3) status = 'mounted'
    else if (runtime && !runtime.disposed && runtime.mountError && runtime.agent === agent
        && runtime.bindingId === binding.bindingId
        && runtime.bindingRevision === binding.revision && runtime.albumId === binding.albumId) {
      status = runtime.mountErrorCode === 'tools_blocked_by_preset' ? 'tools_blocked_by_preset' : 'mount_failed'
    }
    const runtimeMatchesBinding = runtime && !runtime.disposed
      && runtime.bindingId === binding.bindingId
      && runtime.bindingRevision === binding.revision && runtime.albumId === binding.albumId
    return {
      status,
      online: Boolean(agent),
      mount_error: runtimeMatchesBinding && runtime.agent === agent ? (runtime.mountError || '') : '',
    }
  }

  function isSessionInActiveTurn(sessionId) {
    if (!sessionId) return false
    const runtime = bindingRuntimes.get(sessionId)
    if (runtime && runtime.sessionKey && turnTextBySession.has(runtime.sessionKey)) return true
    for (const key of turnTextBySession.keys()) {
      if (key.endsWith(`\u001f${sessionId}`)) return true
    }
    return false
  }

  function flushDeferredAuthCleanup(sessionId) {
    if (!sessionId) return
    const shouldDispose = deferredAuthDisposeSessions.delete(sessionId)
    const shouldRefresh = deferredAuthRefreshSessions.delete(sessionId)
    if (shouldDispose) {
      const binding = bindingStore.get(sessionId)
      if (binding && albumAuthState.get(binding.albumId) === 'expired') {
        const runtime = bindingRuntimes.get(sessionId)
        if (runtime && !runtime.disposed) disposeRuntimeTools(runtime, 'auth_expired')
      }
    }
    if (shouldRefresh && !disposed) {
      void refreshAuthStates().catch(() => {})
    }
  }

  function maybeReprobeExpiredAuth(albumId, { force = false } = {}) {
    if (disposed || !coreV2Token()) return Promise.resolve({ ok: false, code: 'no_credential' })
    const key = albumId || '*'
    const now = Date.now()
    if (!force && authReprobeCooldownMs > 0) {
      const last = lastAuthReprobeAt.get(key) || 0
      if (now - last < authReprobeCooldownMs) {
        return authReprobeInflight || Promise.resolve({ ok: false, code: 'throttled' })
      }
    }
    if (authReprobeInflight) return authReprobeInflight
    lastAuthReprobeAt.set(key, now)
    authReprobeInflight = refreshAuthStates()
      .catch(() => ({ ok: false, code: 'core_unavailable' }))
      .finally(() => { authReprobeInflight = null })
    return authReprobeInflight
  }

  async function refreshAuthStates({ timeoutMs = 3000 } = {}) {
    const albumsRes = await fetchAuthorizedAlbums({ withNames: false, timeoutMs })
    if (albumsRes.ok) {
      const authorizedIds = new Set(albumsRes.albums.map(album => album.album_id))
      const wasExpired = new Set()
      for (const [albumId, auth] of albumAuthState.entries()) {
        if (auth === 'expired') wasExpired.add(albumId)
      }
      const knownAlbumIds = new Set()
      for (const binding of bindingStore.list()) {
        knownAlbumIds.add(binding.albumId)
        albumAuthState.set(binding.albumId, authorizedIds.has(binding.albumId) ? 'ok' : 'expired')
      }
      for (const albumId of [...albumAuthState.keys()]) {
        if (!knownAlbumIds.has(albumId)) albumAuthState.delete(albumId)
      }
      for (const binding of bindingStore.list()) {
        if (albumAuthState.get(binding.albumId) === 'expired') {
          const runtime = bindingRuntimes.get(binding.sessionId)
          if (runtime && !runtime.disposed) {
            if (isSessionInActiveTurn(binding.sessionId)) {
              deferredAuthDisposeSessions.add(binding.sessionId)
            } else {
              deferredAuthDisposeSessions.delete(binding.sessionId)
              disposeRuntimeTools(runtime, 'auth_expired')
            }
          }
        } else {
          deferredAuthDisposeSessions.delete(binding.sessionId)
        }
      }
      // Authorization restored: a live bound Agent whose album was previously
      // expired recovers its tools on the status refresh. Freshly saved
      // bindings stay saved_pending until the session actually starts.
      for (const binding of bindingStore.list()) {
        if (albumAuthState.get(binding.albumId) !== 'ok') continue
        if (!wasExpired.has(binding.albumId)) continue
        if (!lookupAgent(binding.sessionId)) continue
        const runtime = bindingRuntimes.get(binding.sessionId)
        if (runtime && !runtime.disposed && runtime.mounted) continue
        ensureSessionMounted(binding.sessionId)
      }
      return { ok: true, code: '', error: '' }
    }
    if (albumsRes.code === 'auth_failed') {
      for (const binding of bindingStore.list()) albumAuthState.set(binding.albumId, 'expired')
      for (const runtime of [...bindingRuntimes.values()]) {
        if (!runtime.disposed) {
          if (isSessionInActiveTurn(runtime.sessionId)) {
            deferredAuthDisposeSessions.add(runtime.sessionId)
          } else {
            deferredAuthDisposeSessions.delete(runtime.sessionId)
            disposeRuntimeTools(runtime, 'auth_expired')
          }
        }
      }
      return { ok: false, code: albumsRes.code, error: albumsRes.error || '' }
    }
    if (albumsRes.code === 'no_credential') {
      return { ok: false, code: albumsRes.code, error: albumsRes.error || '' }
    }
    return { ok: false, code: albumsRes.code || 'core_unavailable', error: albumsRes.error || '本地相册服务暂时不可用，请稍后重试。' }
  }

  function bindingPayload(binding, sessionInfoMap) {
    const info = sessionInfoMap.get(binding.sessionId)
    if (info) {
      bindingStore.touchSessionMeta(binding.sessionId, { sessionTitle: info.title, workspaceLabel: info.workspace })
    }
    const merged = bindingStore.get(binding.sessionId) || binding
    const status = bindingStatus(merged)
    return {
      binding_id: merged.bindingId,
      session_id: merged.sessionId,
      session_title: info?.title || merged.sessionTitle || '未命名会话',
      workspace: info?.workspace || merged.workspaceLabel || '',
      short_id: merged.sessionId.length > 8 ? merged.sessionId.slice(-6) : merged.sessionId,
      session_online: status.online,
      session_exists: Boolean(info),
      album_id: merged.albumId,
      character_id: merged.characterId,
      character_name: merged.characterName || '',
      album_name: merged.albumName || '',
      status: status.status,
      mount_error: status.mount_error,
      bound_at: merged.boundAt,
      updated_at: merged.updatedAt,
      revision: merged.revision,
    }
  }

  async function buildBindingsPayload({ currentSessionId = '', refreshAuth = true } = {}) {
    const core = refreshAuth
      ? await refreshAuthStates()
      : { ok: null, code: '', error: '' }
    const listed = await listExistingSessions({ currentSessionId })
    const sessions = listed.ok ? listed.sessions : []
    const infoMap = new Map(sessions.map(item => [item.id, item]))
    const bindings = bindingStore.list().map(binding => bindingPayload(binding, infoMap))
    bindings.sort((a, b) => b.updated_at - a.updated_at)
    return {
      ok: true,
      bindings,
      core,
      sessions_ok: listed.ok,
      ...(listed.ok ? {} : { sessions_error: listed.error || '读取会话列表失败' }),
    }
  }

  // ---- album_share delivery chain ------------------------------------------
  async function persistShareEntry(opKey, patch) {
    try {
      return shareLedger.set(opKey, patch)
    } catch (err) {
      logWarn(`album_share ledger write failed: ${err?.message || err}`)
      return null
    }
  }

  async function reportAndRecordShareOutcome(entry, { outcome, evidence, observedAtMs, extra = {} }) {
    const merged = await persistShareEntry(entry.opKey, {
      ...extra,
      outcomeStatus: outcome,
      outcomeEvidence: evidence,
      observedAtMs,
      outcomeReported: false,
    })
    const activeEntry = merged || {
      ...entry, ...extra, outcomeStatus: outcome, outcomeEvidence: evidence, observedAtMs, outcomeReported: false,
    }
    const report = await reportAlbumShareOutcome({
      baseUrl: config.coreBaseUrl,
      token: coreV2Token(),
      albumId: activeEntry.albumId,
      deliveryId: activeEntry.deliveryId,
      outcome,
      evidence,
      observedAtMs,
      fetchImpl,
      timeoutMs: shareTimeoutMs,
    })
    if (report.ok || report.status === 200) {
      await persistShareEntry(entry.opKey, { outcomeReported: true })
      return true
    }
    logWarn(`album_share outcome ${outcome} for ${entry.deliveryId} unresolved (status=${report.status}); receipt recovery will retry`)
    return false
  }

  async function releaseShareUnsent(entry, reason) {
    if (!entry?.opKey) return false
    let current
    try { current = shareLedger.get(entry.opKey) || entry } catch (err) {
      logWarn(`album_share release failed to read ledger: ${err?.message || err}`)
      return false
    }
    if (!current || current.outcomeReported) return false
    if (current.stage === 'handoff_claimed' || current.stage === 'handoff_done') return false
    if (current.stage === 'handoff_released') return false
    let claimed = current
    if (current.stage !== 'handoff_releasing') {
      try {
        const next = typeof shareLedger.claimStage === 'function'
          ? shareLedger.claimStage(current.opKey, ['media_ready', 'reserved'], {
            stage: 'handoff_releasing', releaseReason: reason, outcomeReported: false,
          })
          : await persistShareEntry(current.opKey, {
            stage: 'handoff_releasing', releaseReason: reason, outcomeReported: false,
          })
        if (!next) return false
        claimed = next
      } catch (err) {
        logWarn(`album_share release claim failed: ${err?.message || err}`)
        return false
      }
    }
    const evidence = buildOutcomeEvidence({
      sessionRef: claimed.sessionRef,
      attachmentSha256: claimed.mediaSha256,
      versionId: claimed.versionId,
      reason,
    })
    return await reportAndRecordShareOutcome(claimed, {
      outcome: 'released',
      evidence,
      observedAtMs: Date.now(),
      extra: { stage: 'handoff_released', reason },
    })
  }

  async function releasePendingSharePlans({ sessionKey, sessionId, turn = null, reason }) {
    const plansToRelease = []
    for (const [key, list] of [...pendingSharesByTurn.entries()]) {
      let meta = null
      try { meta = JSON.parse(key) } catch { meta = null }
      if (!Array.isArray(meta)) continue
      const [keySessionKey, keySessionId, keyTurn] = meta
      if (sessionKey && keySessionKey && keySessionKey !== sessionKey) continue
      if (sessionId && keySessionId && keySessionId !== sessionId) continue
      if (!sessionKey && !sessionId) continue
      if (turn != null && keyTurn !== turn) continue
      pendingSharesByTurn.delete(key)
      for (const plan of list) plansToRelease.push(plan)
    }
    for (const plan of plansToRelease) {
      try {
        const entry = shareLedger.get(plan.opKey)
        if (entry && entry.stage === 'media_ready' && !entry.outcomeReported) {
          await releaseShareUnsent(entry, reason)
        }
      } catch (err) {
        logWarn(`album_share pending cleanup failed for ${plan.deliveryId}: ${err?.message || err}`)
      }
    }
  }

  function handoffBindingStillValid(agent, sessionId, sessionKey, entry) {
    const binding = bindingStore.get(sessionId)
    if (!binding) return false
    if (entry?.albumId && binding.albumId !== entry.albumId) return false
    const runtime = bindingRuntimes.get(sessionId)
    if (!runtime || runtime.disposed || !runtime.mounted) return false
    if (runtime.agent !== agent) return false
    if (runtime.sessionKey !== sessionKey) return false
    if (runtime.bindingId !== binding.bindingId
        || runtime.bindingRevision !== binding.revision || runtime.albumId !== binding.albumId) return false
    return true
  }

  async function handoffSharePlan(agent, sessionId, plan, signal) {
    const targetSessionId = agentSessionId(agent)
    const targetSessionKey = agentSessionKey(agent)
    const targetSession = agent?.session ?? null
    const actualSessionRef = targetSessionKey ? sessionRefFor(targetSessionKey) : ''
    const entry = shareLedger.get(plan.opKey)
    if (!entry || entry.stage !== 'media_ready' || entry.outcomeReported) return
    if (!handoffBindingStillValid(agent, sessionId, targetSessionKey, entry)) {
      logWarn(`album_share handoff blocked by binding change for delivery ${entry.deliveryId}`)
      await releaseShareUnsent(entry, 'binding_changed')
      return
    }
    if (!targetSession || !targetSessionId || !targetSessionKey || targetSessionId !== sessionId ||
        plan.sessionKey !== targetSessionKey || plan.sessionRef !== actualSessionRef ||
        (entry.sessionKey && entry.sessionKey !== targetSessionKey) ||
        entry.sessionRef !== actualSessionRef) {
      logWarn(`album_share handoff blocked by session mismatch for delivery ${entry.deliveryId}`)
      await releaseShareUnsent(entry, 'session_changed')
      return
    }
    if (!runtimeAllowMedia || config.appendMode === 'prompt_hint_only') {
      await releaseShareUnsent(entry, 'media_disabled')
      return
    }
    if (signal?.aborted) {
      await releaseShareUnsent(entry, 'handoff_cancelled')
      return
    }
    const recheckLiveAndTarget = async (stageLabel) => {
      if (signal?.aborted) {
        await releaseShareUnsent(entry, 'handoff_cancelled')
        return false
      }
      const nowMs = Date.now()
      if (!entry.leaseExpiresMs || nowMs >= entry.leaseExpiresMs) {
        await releaseShareUnsent(entry, 'lease_expired')
        return false
      }
      const currentSession = agent?.session ?? null
      const currentSessionId = agentSessionId(agent)
      const currentSessionKey = agentSessionKey(agent)
      if (currentSession !== targetSession ||
          currentSessionId !== targetSessionId || currentSessionKey !== targetSessionKey ||
          plan.sessionKey !== currentSessionKey ||
          sessionRefFor(currentSessionKey) !== entry.sessionRef) {
        logWarn(`album_share target session changed before ${stageLabel} for ${entry.deliveryId}`)
        await releaseShareUnsent(entry, 'session_changed')
        return false
      }
      if (!handoffBindingStillValid(agent, sessionId, currentSessionKey, entry)) {
        logWarn(`album_share binding changed before ${stageLabel} for ${entry.deliveryId}`)
        await releaseShareUnsent(entry, 'binding_changed')
        return false
      }
      return true
    }
    if (!(await recheckLiveAndTarget('context recheck'))) return
    const token = coreV2Token()
    const albumState = await fetchAlbumState({
      baseUrl: config.coreBaseUrl,
      token,
      characterId: entry.characterId,
      fetchImpl,
      timeoutMs: shareTimeoutMs,
    })
    if (!(await recheckLiveAndTarget('context result'))) return
    if (!albumState.ok) {
      if (albumState.status === 401 || albumState.status === 403 || albumState.status === 404) {
        await releaseShareUnsent(entry, 'permission_revoked')
        return
      }
      logWarn(`album_share context recheck failed for ${entry.deliveryId} (status=${albumState.status}); holding reservation`)
      return
    }
    if (!albumState.sharingEnabled) {
      await releaseShareUnsent(entry, 'sharing_paused')
      return
    }
    if (entry.expectedContextRevision != null && albumState.revision != null &&
        albumState.revision !== entry.expectedContextRevision) {
      await releaseShareUnsent(entry, 'context_changed')
      return
    }
    const versionState = await fetchAlbumVersionState({
      baseUrl: config.coreBaseUrl,
      token,
      albumId: entry.albumId,
      versionId: entry.versionId,
      fetchImpl,
      timeoutMs: shareTimeoutMs,
    })
    if (!(await recheckLiveAndTarget('asset result'))) return
    if (!versionState.ok) {
      if (versionState.status === 401 || versionState.status === 403 || versionState.status === 404) {
        await releaseShareUnsent(entry, 'permission_revoked')
        return
      }
      logWarn(`album_share asset recheck failed for ${entry.deliveryId} (status=${versionState.status}); holding reservation`)
      return
    }
    if (!versionState.available) {
      await releaseShareUnsent(entry, 'attachment_rejected')
      return
    }
    const localCheck = validateLocalMediaPath(entry.mediaPath, {
      allowLocalPath: true,
      allowedAssetRoots: shareAllowedRoots,
      fsOps: deps.fsOps,
      platform: deps.platform,
    })
    let mediaValid = localCheck.ok
    if (mediaValid) {
      try {
        const bytes = fs.readFileSync(localCheck.realPath)
        mediaValid = createHash('sha256').update(bytes).digest('hex') === entry.mediaSha256
      } catch {
        mediaValid = false
      }
    }
    if (!mediaValid) {
      await releaseShareUnsent(entry, 'attachment_rejected')
      return
    }
    const tail = inspectTurnTail(targetSession, plan.turn, lastModelBySession.get(sessionId))
    if (!tail.hasAssistantMessage) {
      await releaseShareUnsent(entry, 'append_failed')
      return
    }
    if (!(await recheckLiveAndTarget('handoff claim'))) return
    let claimedEntry = null
    try {
      claimedEntry = typeof shareLedger.claimForHandoff === 'function'
        ? shareLedger.claimForHandoff(entry.opKey, entry.deliveryId, {
          stage: 'handoff_claimed',
          claimedAt: Date.now(),
          outcomeReported: false,
        })
        : await persistShareEntry(entry.opKey, {
          stage: 'handoff_claimed',
          claimedAt: Date.now(),
          outcomeReported: false,
        })
    } catch (err) {
      logWarn(`album_share handoff claim failed for ${entry.deliveryId}: ${err?.message || err}`)
      return
    }
    if (!claimedEntry) return
    const workingEntry = { ...entry, ...claimedEntry }
    if (typeof deps.shareHooks?.afterClaim === 'function') {
      await deps.shareHooks.afterClaim({ ...workingEntry, ...plan })
    }
    let finalAbortReason = ''
    if (signal?.aborted) finalAbortReason = 'handoff_cancelled'
    else if (!workingEntry.leaseExpiresMs || Date.now() >= workingEntry.leaseExpiresMs) finalAbortReason = 'lease_expired'
    else {
      const currentSessionId = agentSessionId(agent)
      const currentSessionKey = agentSessionKey(agent)
      if (!targetSession || agent?.session !== targetSession ||
          !currentSessionId || !currentSessionKey ||
          currentSessionId !== targetSessionId || currentSessionKey !== targetSessionKey ||
          currentSessionId !== sessionId ||
          plan.sessionKey !== targetSessionKey || plan.sessionRef !== actualSessionRef ||
          sessionRefFor(currentSessionKey) !== entry.sessionRef ||
          (entry.sessionKey && entry.sessionKey !== targetSessionKey) ||
          entry.sessionRef !== actualSessionRef) {
        finalAbortReason = 'session_changed'
      } else if (!handoffBindingStillValid(agent, sessionId, currentSessionKey, entry)) {
        finalAbortReason = 'binding_changed'
      }
    }
    if (finalAbortReason) {
      if (finalAbortReason === 'session_changed') {
        logWarn(`album_share target session changed before handoff append for ${entry.deliveryId}`)
      }
      let latestEntry = null
      try {
        latestEntry = shareLedger.get(entry.opKey)
      } catch (err) {
        logWarn(`album_share abort ledger read failed for ${entry.deliveryId}: ${err?.message || err}`)
        return
      }
      if (!latestEntry || latestEntry.outcomeReported || latestEntry.stage !== 'handoff_claimed') return
      const abortEvidence = buildOutcomeEvidence({
        sessionRef: actualSessionRef,
        attachmentSha256: workingEntry.mediaSha256,
        versionId: workingEntry.versionId,
        reason: finalAbortReason,
      })
      await reportAndRecordShareOutcome(workingEntry, {
        outcome: 'released',
        evidence: abortEvidence,
        observedAtMs: Date.now(),
        extra: { stage: 'handoff_released', reason: finalAbortReason },
      })
      return
    }
    const target = localCheck.realPath.replace(/\\/gu, '/')
    const markdownText = formatMarkdownImage(target, PHOTO_MARKER + (plan.altText || '照片'))
    const appendRes = appendSyntheticPhotoStep({
      session: targetSession,
      turn: plan.turn,
      nextStep: tail.nextStep,
      provider: tail.provider,
      model: tail.model,
      markdownText,
      uuidFn,
    })
    if (!appendRes.ok) {
      const uncertain = appendRes.outcome === 'uncertain'
      const reason = uncertain ? 'append_outcome_uncertain' : 'attachment_rejected'
      const evidence = buildOutcomeEvidence({
        sessionRef: actualSessionRef,
        attachmentSha256: workingEntry.mediaSha256,
        versionId: workingEntry.versionId,
        reason,
      })
      await reportAndRecordShareOutcome(workingEntry, {
        outcome: uncertain ? 'unknown' : 'released',
        evidence,
        observedAtMs: Date.now(),
        extra: { stage: uncertain ? 'handoff_unknown' : 'handoff_released' },
      })
      return
    }
    let handoffVerified = false
    let messageRef = ''
    try {
      const event = typeof targetSession?.eventAt === 'function' ? targetSession.eventAt(appendRes.seq) : null
      const eventData = event?.data
      const message = eventData?.message
      if (event?.type === 'assistant/message' &&
          eventData?.turn === plan.turn && eventData?.step === appendRes.step &&
          message?.role === 'assistant') {
        const readbackId = typeof message.id === 'string' ? message.id : ''
        if (readbackId) messageRef = readbackId
        const sameMessage = !readbackId || !appendRes.messageId || readbackId === appendRes.messageId
        const content = message.content
        let blocks = null
        if (Array.isArray(content)) blocks = content
        else if (typeof content === 'string') blocks = [{ type: 'text', text: content }]
        const hasExactAttachmentBlock = Array.isArray(blocks) && blocks.some(block =>
          block && block.type === 'text' && typeof block.text === 'string' && block.text === markdownText)
        if (sameMessage && hasExactAttachmentBlock) {
          try {
            const bytesAfter = fs.readFileSync(localCheck.realPath)
            handoffVerified = createHash('sha256').update(bytesAfter).digest('hex') === workingEntry.mediaSha256
          } catch {
            handoffVerified = false
          }
        }
      }
    } catch {
      handoffVerified = false
    }
    if (!handoffVerified) {
      const evidence = buildOutcomeEvidence({
        sessionRef: actualSessionRef,
        attachmentSha256: workingEntry.mediaSha256,
        versionId: workingEntry.versionId,
        reason: 'handoff_unverified',
      })
      await reportAndRecordShareOutcome(workingEntry, {
        outcome: 'unknown',
        evidence,
        observedAtMs: Date.now(),
        extra: { stage: 'handoff_unknown', messageRef: messageRef || '' },
      })
      return
    }
    if (!messageRef) {
      messageRef = appendRes.messageId || `turn:${plan.turn}:step:${appendRes.step}:seq:${appendRes.seq ?? ''}`
    }
    const evidence = buildOutcomeEvidence({
      sessionRef: actualSessionRef,
      attachmentSha256: workingEntry.mediaSha256,
      versionId: workingEntry.versionId,
      messageRef,
    })
    await reportAndRecordShareOutcome(workingEntry, {
      outcome: 'handed_off',
      evidence,
      observedAtMs: Date.now(),
      extra: {
        stage: 'handoff_done',
        messageRef,
        messageSeq: appendRes.seq ?? null,
        evidenceLevel: 'best_effort',
      },
    })
  }

  async function runPendingShareHandoffs(agent, sessionKey, sessionId, turn, signal) {
    const turnKey = pendingTurnKey(sessionKey, sessionId, turn)
    if (signal?.aborted) {
      await releasePendingSharePlans({ sessionKey, sessionId, turn, reason: 'handoff_cancelled' })
      return
    }
    const plans = pendingSharesByTurn.get(turnKey)
    if (!plans || plans.length === 0) return
    pendingSharesByTurn.delete(turnKey)
    for (const plan of plans) {
      try {
        await handoffSharePlan(agent, sessionId, plan, signal)
      } catch (err) {
        logWarn(`album_share handoff interrupted for ${plan.deliveryId}: ${err?.message || err}`)
      }
    }
  }

  // ---- DSH host listeners (global: every preset, only bound sessions) ------
  const disposeCreated = ctx.on('agent/created', (payload) => {
    if (disposed) return
    const agent = payload?.agent
    const sessionId = agentSessionId(agent)
    if (!sessionId) return
    const binding = bindingStore.get(sessionId)
    if (!binding) return
    if (albumAuthState.get(binding.albumId) === 'expired') {
      void maybeReprobeExpiredAuth(binding.albumId)
      return
    }
    const existing = bindingRuntimes.get(sessionId)
    if (existing && !existing.disposed && existing.agent && existing.agent !== agent) {
      disposeRuntimeTools(existing, '')
      try { albumSearchRefs.clearSession(sessionId) } catch {}
      try { albumRequestRefs.clearSession(sessionId) } catch {}
    }
    ensureSessionMounted(sessionId)
  })

  // DSH captures ToolStep at the start of preStep before agent/pre-step fires.
  // Registering synchronously on the session's turn/start append (or earlier on
  // agent/created) guarantees the bound Agent's tool list includes the three
  // album tools before the model step reads it. Unbound sessions return without
  // touching tool layers, hints or messages.
  const disposeSessionEvent = ctx.on('session/event', (session, event) => {
    if (disposed || !event || event.type !== 'turn/start') return
    const sessionId = agentSessionId({ session }) || cleanSessionId(session?.id)
    if (!sessionId) return
    const binding = bindingStore.get(sessionId)
    if (!binding) return
    if (deferredAuthRefreshSessions.delete(sessionId)) {
      void maybeReprobeExpiredAuth(binding.albumId, { force: true })
    }
    if (albumAuthState.get(binding.albumId) === 'expired') {
      void maybeReprobeExpiredAuth(binding.albumId)
      return
    }
    const runtime = ensureSessionMounted(sessionId)
    const id = event.data?.turn
    if (runtime && (!Number.isSafeInteger(id) || id !== runtime.imageTurn.id)) {
      runtime.imageTurn = { id, tail: Promise.resolve() }
    }
  })

  const disposePreStep = ctx.on('agent/pre-step', async (payload, next) => {
    // Register before yielding so a late pre-step cannot reopen a stopped turn.
    const preSessionId = agentSessionId(payload?.agent)
    const preBinding = preSessionId ? bindingStore.get(preSessionId) : null
    if (preBinding && albumAuthState.get(preBinding.albumId) === 'expired') {
      await maybeReprobeExpiredAuth(preBinding.albumId)
      if (albumAuthState.get(preBinding.albumId) !== 'expired') {
        ensureSessionMounted(preSessionId)
      }
    }
    const key = agentSessionKey(payload?.agent)
    const owner = bindingRuntimes.get(preSessionId)
    let record
    if (owner && owner.agent === payload.agent && owner.sessionKey === key) {
      const previous = turnTextBySession.get(key)
      if (Number.isSafeInteger(payload.turn)) {
        record = { agent: payload.agent, turn: payload.turn, signal: payload.signal, ready: false,
          text: previous?.turn === payload.turn && payload.step !== 1 ? previous.text : undefined }
        turnTextBySession.set(key, record)
      } else {
        turnTextBySession.delete(key)
      }
    }
    const decision = await next()
    if (!decision || decision.kind === 'reject' || payload?.signal?.aborted) return decision
    const { agent, modelSelection } = payload ?? {}
    const sessionId = agentSessionId(agent)
    const sessionKey = agentSessionKey(agent)
    if (!sessionId || !sessionKey) return decision
    const runtime = bindingRuntimes.get(sessionId)
    if (!runtime || runtime.disposed || runtime.agent !== agent) return decision
    if (modelSelection && typeof modelSelection === 'object') {
      lastModelBySession.set(sessionId, {
        provider: modelSelection.provider,
        model: modelSelection.model,
      })
    }
    const baseMessages = decision.messages ?? payload.messages
    const sanitizedMessages = sanitizeMessagesForModel(baseMessages, sanitizeHistoryText)
    const sanitizedDecision = sanitizedMessages !== baseMessages
      ? { ...decision, messages: sanitizedMessages }
      : decision
    if (record && turnTextBySession.get(sessionKey) === record) {
      record.text ??= extractUserText(sanitizedMessages ?? baseMessages)
      record.ready = true
    }
    return sanitizedDecision
  })

  const disposeTurnStopping = ctx.on('agent/turn-stopping', async (payload) => {
    const { agent, turn, signal } = payload ?? {}
    const sessionId = agentSessionId(agent)
    const sessionKey = agentSessionKey(agent)
    const active = turnTextBySession.get(sessionKey)
    if (active && active.agent === agent && (!Number.isSafeInteger(turn) || active.turn === turn)) {
      turnTextBySession.delete(sessionKey)
    }
    if (!sessionId || !sessionKey || !Number.isSafeInteger(turn)) return
    const binding = bindingStore.get(sessionId)
    if (!binding) return
    const runtime = bindingRuntimes.get(sessionId)
    if (!runtime || runtime.disposed || runtime.agent !== agent) {
      await releasePendingSharePlans({ sessionKey, sessionId, turn, reason: 'binding_inactive' })
      return
    }
    if (signal?.aborted) {
      await releasePendingSharePlans({ sessionKey, sessionId, turn, reason: 'turn_stopping_aborted' })
      return
    }
    await runPendingShareHandoffs(agent, sessionKey, sessionId, turn, signal)
    if (signal?.aborted) {
      await releasePendingSharePlans({ sessionKey, sessionId, turn, reason: 'turn_stopping_aborted' })
    }
    flushDeferredAuthCleanup(sessionId)
  })

  const disposeError = ctx.on('agent/error', async (payload) => {
    const agent = payload?.agent
    const sessionId = agentSessionId(agent)
    const sessionKey = agentSessionKey(agent)
    const turn = Number.isSafeInteger(payload?.turn) ? payload.turn : null
    if (!sessionId) return
    if (sessionKey) {
      const active = turnTextBySession.get(sessionKey)
      if (active && active.agent === agent && (turn == null || active.turn === turn)) turnTextBySession.delete(sessionKey)
    }
    if (!bindingStore.get(sessionId)) return
    await releasePendingSharePlans({
      sessionKey: sessionKey || undefined,
      sessionId,
      turn,
      reason: 'agent_error',
    })
    flushDeferredAuthCleanup(sessionId)
  })

  const disposeDisposed = ctx.on('agent/disposed', async (payload) => {
    const agent = payload?.agent
    const sessionId = agentSessionId(agent)
    const sessionKey = agentSessionKey(agent)
    if (!sessionId) return
    const runtime = bindingRuntimes.get(sessionId)
    if (runtime && runtime.agent === agent) {
      disposeRuntimeTools(runtime, '')
      await releasePendingSharePlans({
        sessionId,
        sessionKey: sessionKey || runtime.sessionKey || undefined,
        turn: null,
        reason: 'session_disposed',
      })
    } else if (!runtime && bindingStore.get(sessionId)) {
      await releasePendingSharePlans({
        sessionId,
        sessionKey: sessionKey || undefined,
        turn: null,
        reason: 'session_disposed',
      })
    }
    lastModelBySession.delete(sessionId)
    if (sessionKey) {
      const active = turnTextBySession.get(sessionKey)
      if (active && runtime && runtime.agent === agent) turnTextBySession.delete(sessionKey)
    }
  })
  const disposeRoutes = []

  // ---- browser-facing routes ------------------------------------------------
  // The Settings panel calls `/api/tokilife/*`. `WebRoute` is `{ kind, path, handler }`.
  // The host `webServer` service is only guaranteed inside Cordis injection, so the
  // direct accessor is tried first and `ctx.inject(['webServer'], …)` second.
  // `routeDiag` writes one small JSON file so an unreachable endpoint can be told
  // apart from a registration that never ran; it must never break the plugin.
  const routeDiag = (data) => {
    try {
      const file = path.join(os.tmpdir(), 'dsh-feiyu-webserver-diag.json')
      fs.writeFileSync(file, JSON.stringify({ at: new Date().toISOString(), role: config.role, ...data }, null, 2))
    } catch { /* diagnostics are best-effort */ }
  }

  const deriveStudioUrl = (base) => {
    if (config.studioUrl) return config.studioUrl
    if (localEndpoint(base)) return 'http://' + new URL(base).hostname + ':7865'
    try {
      const u = new URL(base || DEFAULT_CORE_BASE_URL)
      return `${u.origin}/studio`
    } catch {
      return 'http://127.0.0.1:7865'
    }
  }

  function isLocalhostUrl(rawUrl) {
    try {
      const u = new URL(rawUrl || DEFAULT_CORE_BASE_URL)
      const h = (u.hostname || '').toLowerCase()
      return h === '127.0.0.1' || h === 'localhost' || h === '::1' || h === '[::1]'
    } catch {
      return false
    }
  }

  function repoRootPath() {
    try {
      const here = path.dirname(fileURLToPath(import.meta.url))
      return path.resolve(here, '../../..')
    } catch {
      return ''
    }
  }

  function readLocalSandboxCredentials() {
    const candidates = []
    if (config.credentialsFile) candidates.push(config.credentialsFile)
    if (!deps.coreClient && isLocalhostUrl(config.coreBaseUrl)) {
      const root = repoRootPath()
      if (root) {
        candidates.push(path.join(path.dirname(root), 'AI-Tools', 'tokilife-local-sandbox', 'credentials.sandbox.json'))
      }
    }
    for (const file of candidates) {
      if (!file || !fs.existsSync(file)) continue
      try {
        const parsed = JSON.parse(fs.readFileSync(file, 'utf8'))
        if (parsed && typeof parsed === 'object') {
          return { path: file, data: parsed }
        }
      } catch {
        // Ignore unreadable credentials file
      }
    }
    return null
  }

  const effectiveCoreToken = () => {
    if (coreClient.authToken && !coreClient.authToken.startsWith('${credential:')) return coreClient.authToken
    const creds = readLocalSandboxCredentials()
    if (!creds?.data) return ''
    const credUrl = typeof creds.data.coreBaseUrl === 'string' ? creds.data.coreBaseUrl.trim().replace(/\/+$/, '') : ''
    const curUrl = String(config.coreBaseUrl || DEFAULT_CORE_BASE_URL).trim().replace(/\/+$/, '')
    if (!credUrl || credUrl === curUrl) {
      return typeof creds.data.bearerToken === 'string' ? creds.data.bearerToken.trim() : ''
    }
    return ''
  }

  const checkHealth = async () => {
    // Distinguish "not listening" from "listening but rejecting us": Core answers
    // 401 without a Bearer token, and calling that "未响应" sends people
    // hunting for a stopped service that is actually running fine.
    try {
      const token = effectiveCoreToken()
      const res = await fetchImpl(`${String(config.coreBaseUrl || DEFAULT_CORE_BASE_URL).replace(/\/+$/, '')}/healthz`, {
        headers: token ? { Authorization: `Bearer ${token}` } : undefined,
        signal: AbortSignal.timeout(1500), redirect: 'error',
      })
      await res.body?.cancel()
      return { reachable: true, status: res.status, authorized: res.ok }
    } catch {
      return { reachable: false, status: 0, authorized: false }
    }
  }
  const pluginVersion = (() => {
    try {
      const pkg = JSON.parse(fs.readFileSync(new URL('../package.json', import.meta.url), 'utf8'))
      if (typeof pkg?.version === 'string' && pkg.version.trim()) return pkg.version.trim()
    } catch {}
    return '0.3.0'
  })()

  const formatStatusWithHealth = (health) => {
    let assetsReady = config.allowedAssetRoots?.length > 0 ? true : null
    if (assetsReady === null && !deps.coreClient) {
      const creds = readLocalSandboxCredentials()
      if (typeof creds?.data?.assetsRoot === 'string' && creds.data.assetsRoot.trim() && fs.existsSync(creds.data.assetsRoot.trim())) {
        assetsReady = true
      }
    }
    const allBindings = bindingStore.list()
    let expiredBindingCount = 0
    for (const b of allBindings) {
      if (albumAuthState.get(b.albumId) === 'expired') expiredBindingCount += 1
    }
    return {
      ok: true,
      role: config.role,
      mediaMode: config.mediaMode,
      coreBaseUrl: config.coreBaseUrl,
      studioUrl: deriveStudioUrl(config.coreBaseUrl),
      allowMedia: runtimeAllowMedia,
      coreHealthy: health ? health.reachable : null,
      coreAuth: health ? (health.authorized ? 'ok' : health.status === 401 ? 'unauthorized' : 'error') : null,
      coreStatus: health ? health.status : null,
      coreManaged: runtime.owns('core'),
      hasCredential: Boolean(effectiveCoreToken()),
      assetsReady,
      manageReady: Boolean(config.manage?.serviceUrl && config.manage?.instanceId && config.manage?.instanceSecret && config.manage?.spaceId),
      hasV2Credential: Boolean(coreV2Token()),
      boundSessionCount: allBindings.length - expiredBindingCount,
      expiredBindingCount,
      version: pluginVersion,
    }
  }
  const buildStatus = async (probe = false) => {
    const health = probe ? await checkHealth() : null
    return formatStatusWithHealth(health)
  }
  const sendJson = (res, status, data) => {
    try {
      res.writeHead?.(status, {
        'content-type': 'application/json; charset=utf-8',
        'cache-control': 'no-store',
      })
      res.end?.(JSON.stringify(data))
    } catch {
      // The response was already settled; nothing left to report.
    }
  }
  const requireOwnerSameOrigin = (req, res, peer, {
    originError = '跨站请求已被拒绝，请从 DSH 页面内操作。',
    ownerError = '请先登录 DSH 主人账号后再执行此操作。',
  } = {}) => {
    if (!browserOriginAllowed(req)) {
      sendJson(res, 403, { ok: false, code: 'cross_origin_rejected', error: originError })
      return false
    }
    const principalKind = peer && peer.principal && peer.principal.kind
    if (principalKind !== 'owner') {
      sendJson(res, peer ? 403 : 401, { ok: false, code: 'owner_required', error: ownerError })
      return false
    }
    return true
  }
  const requireOwnerPrincipal = (res, peer, ownerError = '请先登录 DSH 主人账号后再查看此信息。') => {
    const principalKind = peer && peer.principal && peer.principal.kind
    if (principalKind !== 'owner') {
      sendJson(res, peer ? 403 : 401, { ok: false, code: 'owner_required', error: ownerError })
      return false
    }
    return true
  }
  const readJsonBody = async (req, limit = 8192) => {
    const chunks = []
    let size = 0
    for await (const chunk of req) {
      size += chunk.length
      if (size > limit) throw new Error('request_body_too_large')
      chunks.push(chunk)
    }
    if (chunks.length === 0) return {}
    try {
      const parsed = JSON.parse(Buffer.concat(chunks).toString('utf8'))
      return parsed && typeof parsed === 'object' ? parsed : {}
    } catch {
      return {}
    }
  }

  const studioOrigin = () => deriveStudioUrl(config.coreBaseUrl).replace(/\/+$/, '')

  const localSettingsPath = () => runtimePaths(config).settings
  async function handleSessionBindingMutate(body) {
    const action = typeof body?.action === 'string' ? body.action.trim().toLowerCase() : ''
    const sessionId = cleanSessionId(body?.session_id)
    const albumId = cleanAlbumId(body?.album_id)
    const parseBasis = () => {
      const bindingId = cleanBindingId(body?.binding_id)
      const rawRev = body?.binding_revision
      const revision = typeof rawRev === 'number'
        ? rawRev
        : (typeof rawRev === 'string' && rawRev.trim() ? Number(rawRev) : NaN)
      if (!bindingId || !Number.isSafeInteger(revision) || revision < 1) return { ok: false }
      return { ok: true, bindingId, revision }
    }
    const basisMatches = (binding, basis) => Boolean(
      binding && basis?.ok && binding.bindingId === basis.bindingId && binding.revision === basis.revision,
    )
    const formatBinding = (binding, sessionInfo = null) => {
      const st = bindingStatus(binding)
      return {
        binding_id: binding.bindingId,
        session_id: binding.sessionId,
        album_id: binding.albumId,
        character_id: binding.characterId,
        character_name: binding.characterName,
        album_name: binding.albumName,
        session_title: sessionInfo?.title || binding.sessionTitle,
        workspace_label: sessionInfo?.workspace || binding.workspaceLabel,
        revision: binding.revision,
        status: st.status,
        online: st.online || sessionInfo?.online === true,
        bound_at: binding.boundAt,
        updated_at: binding.updatedAt,
      }
    }

    if (action === 'bind') {
      if (!sessionId || !albumId) return { ok: false, status: 400, code: 'invalid_argument' }
      if (bindingStore.get(sessionId)) return { ok: false, status: 409, code: 'already_bound' }
      const listed = await listExistingSessions({})
      if (!listed.ok) return { ok: false, status: 503, code: listed.code || 'sessions_unavailable' }
      const sessionInfo = listed.sessions.find(item => item.id === sessionId)
      if (!sessionInfo) return { ok: false, status: 422, code: 'session_not_found' }
      const albumsRes = await fetchAuthorizedAlbums({ withNames: true })
      if (!albumsRes.ok) {
        const status = albumsRes.code === 'auth_failed' ? 401 : albumsRes.code === 'no_credential' ? 503 : 502
        return { ok: false, status, code: albumsRes.code || 'core_unavailable' }
      }
      const album = albumsRes.albums.find(item => item.album_id === albumId)
      if (!album) return { ok: false, status: 422, code: 'album_not_authorized' }
      const created = bindingStore.add({
        sessionId,
        albumId,
        characterId: album.character_id,
        characterName: album.character_name,
        albumName: album.album_name || (album.album_id.length > 8 ? album.album_id.slice(-6) : album.album_id),
        sessionTitle: sessionInfo.title,
        workspaceLabel: sessionInfo.workspace,
      })
      if (!created) return { ok: false, status: 409, code: 'already_bound' }
      if (!bindingStore.save()) {
        bindingStore.remove(sessionId)
        return { ok: false, status: 500, code: 'save_failed' }
      }
      try { albumSearchRefs.clearSession(sessionId) } catch {}
      try { albumRequestRefs.clearSession(sessionId) } catch {}
      albumAuthState.set(albumId, 'ok')
      return { ok: true, binding: formatBinding(created, sessionInfo) }
    }

    if (action === 'rebind') {
      if (!sessionId || !albumId) return { ok: false, status: 400, code: 'invalid_argument' }
      const basis = parseBasis()
      if (!basis.ok) return { ok: false, status: 400, code: 'binding_basis_required' }
      let existing = bindingStore.get(sessionId)
      if (!existing || !basisMatches(existing, basis)) return { ok: false, status: 409, code: 'binding_changed' }
      if (body?.from_album_id && cleanAlbumId(body.from_album_id) !== existing.albumId) {
        return { ok: false, status: 409, code: 'binding_changed' }
      }
      if (albumId === existing.albumId) return { ok: false, status: 400, code: 'same_album' }
      const listed = await listExistingSessions({})
      if (!listed.ok) return { ok: false, status: 503, code: listed.code || 'sessions_unavailable' }
      const sessionInfo = listed.sessions.find(item => item.id === sessionId)
      if (!sessionInfo) return { ok: false, status: 422, code: 'session_not_found' }
      const albumsRes = await fetchAuthorizedAlbums({ withNames: true })
      if (!albumsRes.ok) {
        const status = albumsRes.code === 'auth_failed' ? 401 : albumsRes.code === 'no_credential' ? 503 : 502
        return { ok: false, status, code: albumsRes.code || 'core_unavailable' }
      }
      const album = albumsRes.albums.find(item => item.album_id === albumId)
      if (!album) return { ok: false, status: 422, code: 'album_not_authorized' }
      existing = bindingStore.get(sessionId)
      if (!existing || !basisMatches(existing, basis)) return { ok: false, status: 409, code: 'binding_changed' }
      if (body?.from_album_id && cleanAlbumId(body.from_album_id) !== existing.albumId) {
        return { ok: false, status: 409, code: 'binding_changed' }
      }
      if (albumId === existing.albumId) return { ok: false, status: 400, code: 'same_album' }
      const updated = bindingStore.updateAlbum(sessionId, {
        albumId,
        characterId: album.character_id,
        characterName: album.character_name,
        albumName: album.album_name || (album.album_id.length > 8 ? album.album_id.slice(-6) : album.album_id),
        sessionTitle: sessionInfo.title,
        workspaceLabel: sessionInfo.workspace,
      })
      if (!updated) return { ok: false, status: 400, code: 'invalid_argument' }
      if (!bindingStore.save()) {
        bindingStore.bindings.set(sessionId, existing)
        return { ok: false, status: 500, code: 'save_failed' }
      }
      const rt = bindingRuntimes.get(sessionId)
      if (rt) {
        try { await disposeRuntimeAsync(rt, 'binding_changed') } catch (err) {
          logWarn(`rebind runtime dispose failed: ${err?.message || err}`)
        }
      }
      try { albumSearchRefs.clearSession(sessionId) } catch {}
      try { albumRequestRefs.clearSession(sessionId) } catch {}
      albumAuthState.set(albumId, 'ok')
      return { ok: true, binding: formatBinding(updated, sessionInfo) }
    }

    if (action === 'unbind') {
      if (!sessionId) return { ok: false, status: 400, code: 'invalid_argument' }
      const basis = parseBasis()
      if (!basis.ok) return { ok: false, status: 400, code: 'binding_basis_required' }
      const existing = bindingStore.get(sessionId)
      if (!existing || !basisMatches(existing, basis)) return { ok: false, status: 409, code: 'binding_changed' }
      if (body?.from_album_id && cleanAlbumId(body.from_album_id) !== existing.albumId) {
        return { ok: false, status: 409, code: 'binding_changed' }
      }
      bindingStore.remove(sessionId)
      if (!bindingStore.save()) {
        bindingStore.bindings.set(sessionId, existing)
        return { ok: false, status: 500, code: 'save_failed' }
      }
      const rt = bindingRuntimes.get(sessionId)
      if (rt) {
        try { await disposeRuntimeAsync(rt, 'unbound') } catch (err) {
          logWarn(`unbind runtime dispose failed: ${err?.message || err}`)
        }
      }
      try { albumSearchRefs.clearSession(sessionId) } catch {}
      try { albumRequestRefs.clearSession(sessionId) } catch {}
      return { ok: true }
    }

    return { ok: false, status: 400, code: 'invalid_argument' }
  }

  function reloadLocalAuthFromDisk() {
    let loadedToken = ''
    if (config.credentialsFile) {
      const creds = readJsonObjectFile(path.resolve(config.credentialsFile))
      if (creds) {
        const fromCreds = [creds.v2HostToken, creds.hostToken, creds.v2AuthToken].find(v => typeof v === 'string' && v.trim())
        if (fromCreds) loadedToken = fromCreds.trim()
      }
    }
    if (!loadedToken) {
      const sandboxCreds = readLocalSandboxCredentials()
      if (sandboxCreds?.data) {
        const credUrl = typeof sandboxCreds.data.coreBaseUrl === 'string' ? sandboxCreds.data.coreBaseUrl.trim().replace(/\/+$/, '') : ''
        const curUrl = String(config.coreBaseUrl || DEFAULT_CORE_BASE_URL).trim().replace(/\/+$/, '')
        if (!credUrl || credUrl === curUrl) {
          const fromCreds = [sandboxCreds.data.v2HostToken, sandboxCreds.data.hostToken, sandboxCreds.data.v2AuthToken]
            .find(v => typeof v === 'string' && v.trim())
          if (fromCreds) loadedToken = fromCreds.trim()
        }
      }
    }
    if (loadedToken) config.v2HostToken = loadedToken
    config.manage = resolveManageInstallation(config, config.credentialsFile)
    startHandoffIfReady()
    if (!disposed && bindingStore.list().length > 0 && coreV2Token()) {
      void refreshAuthStates().catch(() => {})
    }
  }

  startHandoffIfReady()

  const runtime = createGoRuntime({
    config, credentials: readLocalSandboxCredentials, token: effectiveCoreToken,
    checkHealth, studioOrigin: studioOrigin(), logWarn, onBootstrapped: reloadLocalAuthFromDisk, deps,
  })
  const ensureCoreRunning = async () => {
    try {
      const { health, started } = await runtime.ensureCore()
      return { status: 200, data: { ...formatStatusWithHealth(health), started, reused: !started } }
    } catch (err) {
      return {
        status: localEndpoint(config.coreBaseUrl) ? 503 : 400,
        data: { ...formatStatusWithHealth(await checkHealth()), ok: false, started: false, error: err.message },
      }
    }
  }
  const ensureStudioRunning = async () => {
    const url = studioOrigin()
    try {
      const started = await runtime.ensureStudio()
      return { status: 200, data: { ok: true, url, started } }
    } catch (err) {
      return { status: 503, data: { ok: false, url, error: err.message } }
    }
  }

  const readLocalSettingsFile = () => {
    const file = localSettingsPath()
    if (!file) return null
    try {
      const raw = JSON.parse(fs.readFileSync(file, 'utf8'))
      return raw && typeof raw === 'object' ? raw : {}
    } catch {
      return {}
    }
  }

  const buildLocalReplenishPayload = (raw) => {
    const data = raw && typeof raw === 'object' ? raw : {}
    const key = String(data.volcengine_api_key || process.env.ARK_API_KEY || '').trim()
    const rep = data.async_replenish && typeof data.async_replenish === 'object' ? data.async_replenish : {}
    const preset = ['conservative', 'standard', 'frequent', 'custom'].includes(rep.preset) ? rep.preset : 'conservative'
    const defaults = {
      conservative: { max_daily_count: 2, min_interval_minutes: 120, max_daily_cny: 1.0 },
      standard: { max_daily_count: 5, min_interval_minutes: 60, max_daily_cny: 2.0 },
      frequent: { max_daily_count: 10, min_interval_minutes: 30, max_daily_cny: 4.0 },
      custom: { max_daily_count: 2, min_interval_minutes: 120, max_daily_cny: 1.0 },
    }[preset]
    return {
      ok: true,
      source: 'local_file',
      has_api_key: Boolean(key),
      api_key_masked: key ? (key.length > 4 ? '****' + key.slice(-4) : '****') : '',
      config: {
        enabled: Boolean(rep.enabled) && rep.acknowledged_billing === true && Boolean(key),
        preset,
        max_daily_count: Math.max(1, Math.min(50, Number(rep.max_daily_count) || defaults.max_daily_count)),
        min_interval_minutes: Math.max(5, Math.min(1440, Number(rep.min_interval_minutes) || defaults.min_interval_minutes)),
        max_daily_cny: Math.max(0.1, Math.min(100, Number(rep.max_daily_cny) || defaults.max_daily_cny)),
        model: rep.model || 'doubao-seedream-5-5-261028',
        acknowledged_billing: Boolean(rep.acknowledged_billing),
      },
    }
  }

  const writeLocalSettingsFile = (payload) => {
    const file = localSettingsPath()
    if (!file) return { status: 503, data: { ok: false, error: '无法定位本机配置文件。' } }
    const raw = readLocalSettingsFile() || {}
    if (typeof payload.api_key === 'string') {
      const cleaned = payload.api_key.trim()
      if (raw.async_replenish && cleaned !== raw.volcengine_api_key) {
        raw.async_replenish.enabled = false
        raw.async_replenish.acknowledged_billing = false
      }
      if (cleaned) {
        raw.volcengine_api_key = cleaned
      } else {
        delete raw.volcengine_api_key
        if (raw.async_replenish && typeof raw.async_replenish === 'object') {
          raw.async_replenish.enabled = false
        }
      }
    }
    const keyNow = String(raw.volcengine_api_key || process.env.ARK_API_KEY || '').trim()
    const current = buildLocalReplenishPayload(raw).config
    const wantEnabled = typeof payload.enabled === 'boolean' ? payload.enabled : current.enabled
    if (wantEnabled && !keyNow) {
      return { status: 400, data: { ok: false, error: '请先在「设置与用量」保存火山方舟 ARK API Key，再开启自动补图。' } }
    }
    if (wantEnabled && (payload.acknowledged_billing ?? (current.enabled && current.acknowledged_billing)) !== true) {
      return { status: 400, data: { ok: false, error: '开启自动补图前请先确认费用。' } }
    }
    raw.async_replenish = {
      enabled: wantEnabled,
      preset: ['conservative', 'standard', 'frequent', 'custom'].includes(payload.preset) ? payload.preset : current.preset,
      max_daily_count: Math.max(1, Math.min(50, Number(payload.max_daily_count) || current.max_daily_count)),
      min_interval_minutes: Math.max(5, Math.min(1440, Number(payload.min_interval_minutes) || current.min_interval_minutes)),
      max_daily_cny: Math.max(0.1, Math.min(100, Number(payload.max_daily_cny) || current.max_daily_cny)),
      model: typeof payload.model === 'string' && payload.model.trim() ? payload.model.trim() : current.model,
      acknowledged_billing: wantEnabled && (payload.acknowledged_billing ?? current.acknowledged_billing) === true,
    }
    fs.mkdirSync(path.dirname(file), { recursive: true })
    const tmp = `${file}.${process.pid}.${Date.now()}.tmp`
    fs.writeFileSync(tmp, JSON.stringify(raw, null, 2) + '\n', 'utf8')
    fs.renameSync(tmp, file)
    return { status: 200, data: buildLocalReplenishPayload(raw) }
  }

  const proxyFetchJson = async (url, method = 'GET', body, authHeader = '') => {
    const headers = {}
    if (body !== undefined) headers['content-type'] = 'application/json'
    if (authHeader) headers.authorization = authHeader
    const res = await fetchImpl(url, {
      method,
      headers,
      body: body !== undefined ? JSON.stringify(body) : undefined,
      signal: AbortSignal.timeout(3000),
    })
    let data = null
    try {
      data = await res.json()
    } catch {
      data = null
    }
    return { ok: res.ok, status: res.status, data }
  }

  const saveActiveCharacter = async (body) => {
    const coreUrl = config.coreBaseUrl.replace(/\/+$/, '') + '/v1/characters/active'
    const token = effectiveCoreToken()
    const authHeader = token ? `Bearer ${token}` : ''
    try {
      const coreRes = await proxyFetchJson(coreUrl, 'POST', body, authHeader)
      if (coreRes.status > 0 && coreRes.status < 500) {
        return { status: coreRes.status, data: coreRes.data }
      }
    } catch {
      // Fall through to Studio
    }
    try {
      const stRes = await proxyFetchJson(studioOrigin() + '/api/studio/characters/active', 'POST', body)
      if (stRes.status > 0) return { status: stRes.status, data: stRes.data }
    } catch {
      // Offline
    }
    return { status: 503, data: { ok: false, error: '本地相册服务与生图工坊都没有响应，暂时无法切换角色。' } }
  }

  const fetchReplenishState = async () => {
    const coreUrl = config.coreBaseUrl.replace(/\/+$/, '') + '/v1/replenish/status'
    const token = effectiveCoreToken()
    const authHeader = token ? `Bearer ${token}` : ''
    try {
      const coreRes = await proxyFetchJson(coreUrl, 'GET', undefined, authHeader)
      if (coreRes.ok && coreRes.data?.ok) return { ok: true, source: 'core', ...coreRes.data }
    } catch {
      // Fall through to Studio
    }
    try {
      const stRes = await proxyFetchJson(studioOrigin() + '/api/studio/replenish', 'GET')
      if (stRes.ok && stRes.data?.ok) return { ok: true, source: 'studio', ...stRes.data }
    } catch {
      // Fall through to local settings file
    }
    const raw = readLocalSettingsFile()
    if (raw !== null) return buildLocalReplenishPayload(raw)
    return {
      ok: false,
      error: '本地相册服务与生图工坊都没有响应，请确认 TokiLife 正在运行。',
      has_api_key: false,
      api_key_masked: '',
      config: {
        enabled: false,
        preset: 'conservative',
        max_daily_count: 2,
        min_interval_minutes: 120,
        max_daily_cny: 1.0,
        model: 'doubao-seedream-5-5-261028',
      },
    }
  }

  const saveReplenishState = async (payload) => {
    const coreUrl = config.coreBaseUrl.replace(/\/+$/, '') + '/v1/replenish/config'
    const token = effectiveCoreToken()
    const authHeader = token ? `Bearer ${token}` : ''
    try {
      const coreRes = await proxyFetchJson(coreUrl, 'POST', payload, authHeader)
      if (coreRes.ok && coreRes.data?.ok) return { status: 200, data: { ok: true, source: 'core', ...coreRes.data } }
      if (coreRes.status === 400 && coreRes.data?.detail) {
        return { status: 400, data: { ok: false, error: coreRes.data.detail } }
      }
    } catch {
      // Fall through to Studio
    }
    try {
      const origin = studioOrigin()
      if (typeof payload.api_key === 'string') {
        const keyRes = await proxyFetchJson(origin + '/api/settings', 'POST', { api_key: payload.api_key })
        if (!keyRes.ok) {
          return { status: keyRes.status || 400, data: { ok: false, error: keyRes.data?.detail || '保存 API Key 失败' } }
        }
      }
      const { api_key: _ignored, ...rest } = payload
      if (Object.keys(rest).length > 0) {
        const repRes = await proxyFetchJson(origin + '/api/studio/replenish', 'POST', rest)
        if (!repRes.ok) {
          return { status: repRes.status || 400, data: { ok: false, error: repRes.data?.detail || '保存补图设置失败，请稍后重试。' } }
        }
        return { status: 200, data: { ok: true, source: 'studio', ...repRes.data } }
      }
      const stRes = await proxyFetchJson(origin + '/api/studio/replenish', 'GET')
      if (stRes.ok && stRes.data?.ok) return { status: 200, data: { ok: true, source: 'studio', ...stRes.data } }
    } catch {
      // Fall through to local settings file
    }
    try {
      return writeLocalSettingsFile(payload)
    } catch (err) {
      return { status: 500, data: { ok: false, error: '保存本机设置失败：' + (err?.message || err) } }
    }
  }

  const registerTokiLifeRoutes = (webServer) => {
    if (!webServer || typeof webServer.register !== 'function') {
      routeDiag({ step: 'no-register-fn', got: typeof webServer })
      return
    }
    try {
      disposeRoutes.push(
        webServer.register({
          kind: 'exact',
          path: '/api/tokilife/status',
          auth: 'anonymous',
          handler: async (_req, res) => sendJson(res, 200, await buildStatus(false)),
        }),
        webServer.register({
          kind: 'exact',
          path: '/api/tokilife/probe',
          auth: 'anonymous',
          handler: async (_req, res) => sendJson(res, 200, await buildStatus(true)),
        }),
        webServer.register({
          kind: 'exact',
          path: '/api/tokilife/service/restart',
          auth: 'required',
          handler: async (req, res, peer) => {
            if (req.method !== 'POST') {
              sendJson(res, 405, { ok: false, error: 'method_not_allowed' })
              return
            }
            if (!requireOwnerSameOrigin(req, res, peer)) return
            try {
              if (typeof runtime.stopOwned === 'function') {
                await runtime.stopOwned()
              }
              await runtime.ensureCore()
              const manage = config.manage || {}
              if (manage.configPath && isLocalhostUrl(manage.serviceUrl)) {
                await runtime.ensureManage().catch(() => {})
              }
              if (bindingStore.list().length > 0 && coreV2Token()) {
                await refreshAuthStates().catch(() => {})
              }
              sendJson(res, 200, await buildStatus(true))
            } catch (err) {
              sendJson(res, 502, { ok: false, error: err?.message || '重启本地服务失败，请稍后重试。' })
            }
          },
        }),
        webServer.register({
          kind: 'exact',
          path: '/api/tokilife/toggle',
          // Mutating the runtime switch needs the owner session, not just a local caller.
          auth: 'required',
          handler: async (req, res, peer) => {
            if (req.method !== 'POST') {
              sendJson(res, 405, { ok: false, error: 'method_not_allowed' })
              return
            }
            if (!requireOwnerSameOrigin(req, res, peer)) return
            let body
            try {
              body = await readJsonBody(req)
            } catch {
              sendJson(res, 413, { ok: false, error: 'body_too_large' })
              return
            }
            runtimeAllowMedia = typeof body.allowMedia === 'boolean' ? body.allowMedia : !runtimeAllowMedia
            sendJson(res, 200, { ok: true, allowMedia: runtimeAllowMedia })
          },
        }),
        webServer.register({
          kind: 'exact',
          path: '/api/tokilife/replenish',
          auth: 'required',
          handler: async (req, res, peer) => {
            if (req.method !== 'GET') {
              sendJson(res, 405, { ok: false, error: 'method_not_allowed' })
              return
            }
            if (!requireOwnerPrincipal(res, peer)) return
            sendJson(res, 200, await fetchReplenishState())
          },
        }),
        webServer.register({
          kind: 'exact',
          path: '/api/tokilife/gallery/plugin',
          auth: 'required',
          handler: async (req, res, peer) => {
            if (req.method !== 'POST' || !requestHeader(req, 'content-type').startsWith('application/json')) {
              return sendJson(res, 403, { ok: false })
            }
            if (!requireOwnerSameOrigin(req, res, peer)) return
            try {
              const studio = new URL(studioOrigin())
              if (!['localhost', '127.0.0.1', '[::1]'].includes(studio.hostname) || studio.protocol !== 'http:') {
                return sendJson(res, 403, { ok: false })
              }
              const { data } = await readJsonBody(req, 17 * 1024 * 1024)
              if (typeof data !== 'string' || !data) return sendJson(res, 400, { ok: false })
              const ready = await ensureStudioRunning()
              if (!ready.data.ok) return sendJson(res, 503, { ok: false })
              const result = await fetchImpl(new URL('/api/studio/gallery/plugin', studio), {
                method: 'POST', headers: { 'x-tokilife-import': 'dsh-image-gen' },
                body: data, signal: AbortSignal.timeout(15000), redirect: 'error',
              })
              sendJson(res, result.ok ? 200 : 400, { ok: result.ok && (await result.json()).ok === true })
            } catch {
              sendJson(res, 503, { ok: false })
            }
          },
        }),
        webServer.register({
          kind: 'exact',
          path: '/api/tokilife/replenish/config',
          auth: 'required',
          handler: async (req, res, peer) => {
            if (req.method !== 'POST') {
              sendJson(res, 405, { ok: false, error: 'method_not_allowed' })
              return
            }
            if (!requireOwnerSameOrigin(req, res, peer)) return
            let body
            try {
              body = await readJsonBody(req)
            } catch {
              sendJson(res, 413, { ok: false, error: 'body_too_large' })
              return
            }
            const out = await saveReplenishState(body)
            sendJson(res, out.status, out.data)
          },
        }),
        webServer.register({
          kind: 'exact',
          path: '/api/tokilife/core/ensure',
          auth: 'required',
          handler: async (req, res, peer) => {
            if (req.method !== 'POST') {
              sendJson(res, 405, { ok: false, error: 'method_not_allowed' })
              return
            }
            if (!requireOwnerSameOrigin(req, res, peer)) return
            const out = await ensureCoreRunning()
            sendJson(res, out.status, out.data)
          },
        }),
        webServer.register({
          kind: 'exact',
          path: '/api/tokilife/character/active',
          auth: 'required',
          handler: async (req, res, peer) => {
            if (req.method !== 'POST') {
              sendJson(res, 405, { ok: false, error: 'method_not_allowed' })
              return
            }
            if (!requireOwnerSameOrigin(req, res, peer)) return
            let body
            try {
              body = await readJsonBody(req)
            } catch {
              sendJson(res, 413, { ok: false, error: 'body_too_large' })
              return
            }
            const out = await saveActiveCharacter(body)
            sendJson(res, out.status, out.data)
          },
        }),
        webServer.register({
          kind: 'exact',
          path: '/api/tokilife/studio/ensure',
          auth: 'required',
          handler: async (req, res, peer) => {
            if (req.method !== 'POST') {
              sendJson(res, 405, { ok: false, error: 'method_not_allowed' })
              return
            }
            if (!requireOwnerSameOrigin(req, res, peer)) return
            const out = await ensureStudioRunning()
            sendJson(res, out.status, out.data)
          },
        }),
        webServer.register({
          kind: 'exact',
          path: '/api/tokilife/manage/entry',
          // Listing/opening the album manager requires a DSH-authenticated owner.
          // Installation authorization is bound to this DSH instance, Core and space.
          auth: 'required',
          handler: async (req, res, peer) => {
            if (String(req.method || '').toUpperCase() !== 'POST') {
              sendJson(res, 405, { ok: false, code: 'method_not_allowed' })
              return
            }
            if (!browserOriginAllowed(req)) {
              sendJson(res, 403, { ok: false, code: 'cross_origin_rejected', error: '请从 DSH 设置 → TokiLife 打开相册中心。' })
              return
            }
            const principalKind = peer && peer.principal && peer.principal.kind
            if (principalKind !== 'owner') {
              sendJson(res, peer ? 403 : 401, { ok: false, code: 'owner_required', error: '请先登录 DSH 主人账号，再从设置 → TokiLife 打开相册中心。' })
              return
            }
            let manage = config.manage || {}
            if ((!manage.serviceUrl || !manage.instanceId || !manage.instanceSecret || !manage.spaceId) && typeof runtime.ensureBootstrapLocal === 'function') {
              try {
                await runtime.ensureBootstrapLocal()
                manage = config.manage || {}
              } catch (err) {
                logWarn('manage entry bootstrap-local failed')
                sendJson(res, 503, { ok: false, code: 'manage_bootstrap_failed', error: String(err?.message || '相册中心未能自动启动，请稍后重试。') })
                return
              }
            }
            if (!manage.serviceUrl || !manage.instanceId || !manage.instanceSecret || !manage.spaceId) {
              sendJson(res, 503, { ok: false, code: 'manage_not_configured', error: '相册中心还没有完成安装授权，请检查 DSH 中的 TokiLife 配置。' })
              return
            }
            const pluginCore = normalizeManageOrigin(config.coreBaseUrl)
            if (!pluginCore || !manage.coreBaseUrl || pluginCore !== manage.coreBaseUrl) {
              sendJson(res, 403, { ok: false, code: 'manage_installation_mismatch', error: '本地相册服务与安装授权不一致，请检查 DSH 中的 TokiLife 配置。' })
              return
            }
            try {
              if (manage.configPath) {
                try {
                  await runtime.ensureManage()
                } catch {
                  logWarn('manage entry unavailable: local management service not ready')
                  sendJson(res, 503, { ok: false, code: 'manage_unavailable', error: '相册中心暂时不可用，请稍后重试。' })
                  return
                }
              }
              const body = JSON.stringify({ core_base_url: pluginCore, space_id: manage.spaceId })
              const timestamp = String(Math.floor(Date.now() / 1000))
              const nonce = randomBytes(16).toString('hex')
              const bodyDigest = createHash('sha256').update(body).digest('hex')
              const canonical = ['POST', '/internal/manage/entry-ticket', timestamp, nonce, bodyDigest].join('\n')
              const signature = createHmac('sha256', manage.instanceSecret).update(canonical).digest('hex')
              const response = await fetchImpl(new URL('/internal/manage/entry-ticket', manage.serviceUrl), {
                method: 'POST',
                headers: {
                  'content-type': 'application/json',
                  'x-tokilife-instance': manage.instanceId,
                  'x-tokilife-timestamp': timestamp,
                  'x-tokilife-nonce': nonce,
                  'x-tokilife-signature': signature,
                },
                body,
                signal: AbortSignal.timeout(6000),
                redirect: 'error',
              })
              const data = await response.json().catch(() => ({}))
              if (response.status !== 201 || typeof data.entry_url !== 'string') {
                if (response.status === 401 || response.status === 403) {
                  logWarn('manage entry rejected: installation authorization not valid')
                  sendJson(res, 403, { ok: false, code: 'manage_not_authorized', error: '相册中心的安装授权无效或已撤销，请在 DSH 设置中重新检查 TokiLife。' })
                } else {
                  sendJson(res, 503, { ok: false, code: 'manage_unavailable', error: '相册中心暂时不可用，请稍后重试。' })
                }
                return
              }
              // Only accept a clean loopback entry URL for the configured service origin.
              let target = null
              try { target = new URL(data.entry_url) } catch { target = null }
              const expectedOrigin = new URL(manage.serviceUrl).origin
              const ticketKeys = target ? [...target.searchParams.keys()] : []
              if (!target || target.protocol !== 'http:' || target.origin !== expectedOrigin
                  || target.pathname !== '/manage' || !target.searchParams.get('ticket')
                  || ticketKeys.some(key => key !== 'ticket')) {
                logWarn('manage entry rejected: invalid entry url from local service')
                sendJson(res, 502, { ok: false, code: 'manage_unavailable', error: '相册中心没有返回有效入口，请稍后重试。' })
                return
              }
              sendJson(res, 200, {
                ok: true,
                url: target.toString(),
                expires_at: typeof data.expires_at === 'string' ? data.expires_at : '',
              })
            } catch {
              logWarn('manage entry unavailable: local management service request failed')
              sendJson(res, 503, { ok: false, code: 'manage_unavailable', error: '相册中心暂时不可用，请稍后重试。' })
            }
          },
        }),
      )
      routeDiag({
        step: 'registered',
        paths: ['/api/tokilife/status', '/api/tokilife/probe', '/api/tokilife/service/restart', '/api/tokilife/toggle', '/api/tokilife/replenish', '/api/tokilife/replenish/config', '/api/tokilife/gallery/plugin', '/api/tokilife/core/ensure', '/api/tokilife/character/active', '/api/tokilife/studio/ensure', '/api/tokilife/manage/entry', '/api/tokilife/sessions', '/api/tokilife/binding-marks', '/api/tokilife/albums', '/api/tokilife/session-bindings', '/api/tokilife/session-bindings/rebind', '/api/tokilife/session-bindings/unbind'],
      })
    } catch (err) {
      logWarn(`Failed to register TokiLife webServer routes: ${err?.message || err}`)
      routeDiag({ step: 'register-failed', error: String(err?.message || err) })
    }
  }

// ---- session binding routes ----------------------------------------------
  const registerSessionBindingRoutes = (webServer) => {
    if (!webServer || typeof webServer.register !== 'function') {
      routeDiag({ step: 'session-routes-no-register-fn', got: typeof webServer })
      return
    }
    const withErrors = (fn) => async (req, res, peer) => {
      try {
        await fn(req, res, peer)
      } catch (err) {
        logWarn(`session binding route failed: ${err?.message || err}`)
        sendJson(res, 500, { ok: false, code: 'internal_error', error: '本地服务出了点问题，请稍后重试。' })
      }
    }
    const readBodyOrFail = async (req, res) => {
      try {
        return await readJsonBody(req)
      } catch (err) {
        if (String(err?.message || err) === 'request_body_too_large') {
          sendJson(res, 413, { ok: false, code: 'body_too_large', error: '内容过大，请精简后再试。' })
          return null
        }
        sendJson(res, 400, { ok: false, code: 'invalid_argument', error: '提交内容格式有误，请刷新后重试。' })
        return null
      }
    }
    const parseBindingBasis = (body) => {
      const bindingId = cleanBindingId(body?.binding_id)
      const rawRevision = body?.binding_revision
      const revision = typeof rawRevision === 'number'
        ? rawRevision
        : (typeof rawRevision === 'string' && rawRevision.trim() ? Number(rawRevision) : NaN)
      if (!bindingId || !Number.isSafeInteger(revision) || revision < 1) {
        return { ok: false }
      }
      return { ok: true, bindingId, revision }
    }
    const bindingBasisMatches = (binding, basis) => Boolean(
      binding && basis?.ok && binding.bindingId === basis.bindingId && binding.revision === basis.revision,
    )
    const sendBindingChanged = (res) => {
      sendJson(res, 409, { ok: false, code: 'binding_changed', error: '绑定已发生变化，请刷新列表后再确认。' })
    }
    const queryParam = (req, name) => {
      try {
        return new URL(String(req.url || '/'), 'http://localhost').searchParams.get(name) || ''
      } catch {
        return ''
      }
    }
    try {
      disposeRoutes.push(webServer.register({
        kind: 'exact',
        path: '/api/tokilife/sessions',
        auth: 'required',
        handler: withErrors(async (req, res) => {
          if (req.method && String(req.method).toUpperCase() !== 'GET') {
            sendJson(res, 405, { ok: false, code: 'method_not_allowed', error: 'method_not_allowed' })
            return
          }
          const listed = await listExistingSessions({ currentSessionId: queryParam(req, 'current_session_id') })
          if (!listed.ok) {
            sendJson(res, 503, listed)
            return
          }
          sendJson(res, 200, listed)
        }),
      }))
      disposeRoutes.push(webServer.register({
        kind: 'exact',
        path: '/api/tokilife/binding-marks',
        auth: 'required',
        handler: withErrors(async (req, res) => {
          if (req.method && String(req.method).toUpperCase() !== 'GET') {
            sendJson(res, 405, { ok: false, code: 'method_not_allowed', error: 'method_not_allowed' })
            return
          }
          // Lightweight sidebar badge feed: strictly in-memory, no session
          // scan, no credential refresh, and no binding metadata exposed.
          const sessionIds = []
          const seen = new Set()
          for (const binding of bindingStore.list()) {
            const sessionId = binding?.sessionId
            if (typeof sessionId !== 'string' || !sessionId || seen.has(sessionId)) continue
            const { status } = bindingStatus(binding)
            if (status === 'mount_failed' || status === 'tools_blocked_by_preset' || status === 'auth_expired') continue
            seen.add(sessionId)
            sessionIds.push(sessionId)
          }
          sendJson(res, 200, { ok: true, sessionIds })
        }),
      }))
      disposeRoutes.push(webServer.register({
        kind: 'exact',
        path: '/api/tokilife/albums',
        auth: 'required',
        handler: withErrors(async (req, res) => {
          if (req.method && String(req.method).toUpperCase() !== 'GET') {
            sendJson(res, 405, { ok: false, code: 'method_not_allowed', error: 'method_not_allowed' })
            return
          }
          const albums = await fetchAuthorizedAlbums({ withNames: true })
          if (!albums.ok) {
            const status = albums.code === 'auth_failed' ? 401 : albums.code === 'no_credential' ? 503 : 502
            sendJson(res, status, { ok: false, code: albums.code || 'core_unavailable', error: albums.error || '读取授权相册失败。' })
            return
          }
          sendJson(res, 200, { ok: true, albums: albums.albums })
        }),
      }))
      disposeRoutes.push(webServer.register({
        kind: 'exact',
        path: '/api/tokilife/session-bindings',
        auth: 'required',
        handler: withErrors(async (req, res, peer) => {
          const method = String(req.method || 'GET').toUpperCase()
          if (method === 'GET') {
            const payload = await buildBindingsPayload({
              currentSessionId: queryParam(req, 'current_session_id'),
              refreshAuth: true,
            })
            sendJson(res, 200, payload)
            return
          }
          if (method !== 'POST') {
            sendJson(res, 405, { ok: false, code: 'method_not_allowed', error: 'method_not_allowed' })
            return
          }
          if (!requireOwnerSameOrigin(req, res, peer)) return
          const body = await readBodyOrFail(req, res)
          if (!body) return
          const sessionId = cleanSessionId(body.session_id)
          const albumId = cleanAlbumId(body.album_id)
          if (!sessionId || !albumId) {
            sendJson(res, 400, { ok: false, code: 'invalid_argument', error: '请选择要绑定的会话和相册。' })
            return
          }
          if (bindingStore.get(sessionId)) {
            sendJson(res, 409, { ok: false, code: 'already_bound', error: '该会话已绑定相册，请使用「更换相册」。' })
            return
          }
          const listed = await listExistingSessions({})
          if (!listed.ok) {
            sendJson(res, 503, { ok: false, code: listed.code || 'sessions_unavailable', error: listed.error || '读取会话列表失败。' })
            return
          }
          const sessionInfo = listed.sessions.find(item => item.id === sessionId)
          if (!sessionInfo) {
            sendJson(res, 422, { ok: false, code: 'session_not_found', error: '所选会话已不存在，请刷新会话列表后重试。' })
            return
          }
          const albumsRes = await fetchAuthorizedAlbums({ withNames: true })
          if (!albumsRes.ok) {
            const status = albumsRes.code === 'auth_failed' ? 401 : albumsRes.code === 'no_credential' ? 503 : 502
            sendJson(res, status, { ok: false, code: albumsRes.code || 'core_unavailable', error: albumsRes.error || '读取授权相册失败。' })
            return
          }
          const album = albumsRes.albums.find(item => item.album_id === albumId)
          if (!album) {
            sendJson(res, 422, { ok: false, code: 'album_not_authorized', error: '所选相册未授权或授权已失效，请刷新相册列表。' })
            return
          }
          const created = bindingStore.add({
            sessionId,
            albumId,
            characterId: album.character_id,
            characterName: album.character_name,
            albumName: album.album_name || (album.album_id.length > 8 ? album.album_id.slice(-6) : album.album_id),
            sessionTitle: sessionInfo.title,
            workspaceLabel: sessionInfo.workspace,
          })
          if (!created) {
            sendJson(res, 409, { ok: false, code: 'already_bound', error: '该会话已绑定相册，请使用「更换相册」。' })
            return
          }
          if (!bindingStore.save()) {
            bindingStore.remove(sessionId)
            sendJson(res, 500, { ok: false, code: 'save_failed', error: '保存绑定失败，请稍后重试。' })
            return
          }
          try { albumSearchRefs.clearSession(sessionId) } catch {}
          try { albumRequestRefs.clearSession(sessionId) } catch {}
          albumAuthState.set(albumId, 'ok')
          const payload = bindingPayload(created, new Map([[sessionId, sessionInfo]]))
          sendJson(res, 201, { ok: true, binding: payload })
        }),
      }))
      disposeRoutes.push(webServer.register({
        kind: 'exact',
        path: '/api/tokilife/session-bindings/rebind',
        auth: 'required',
        handler: withErrors(async (req, res, peer) => {
          if (String(req.method || '').toUpperCase() !== 'POST') {
            sendJson(res, 405, { ok: false, code: 'method_not_allowed', error: 'method_not_allowed' })
            return
          }
          if (!requireOwnerSameOrigin(req, res, peer)) return
          const body = await readBodyOrFail(req, res)
          if (!body) return
          const sessionId = cleanSessionId(body.session_id)
          const albumId = cleanAlbumId(body.album_id)
          if (!sessionId || !albumId) {
            sendJson(res, 400, { ok: false, code: 'invalid_argument', error: '请选择会话和目标相册。' })
            return
          }
          const basis = parseBindingBasis(body)
          if (!basis.ok) {
            sendJson(res, 400, { ok: false, code: 'binding_basis_required', error: '绑定状态已变化，请刷新列表后再确认。' })
            return
          }
          let existing = bindingStore.get(sessionId)
          if (!existing || !bindingBasisMatches(existing, basis)) {
            sendBindingChanged(res)
            return
          }
          if (Object.prototype.hasOwnProperty.call(body, 'from_album_id')) {
            const fromAlbum = cleanAlbumId(body.from_album_id)
            if (fromAlbum !== existing.albumId) {
              sendBindingChanged(res)
              return
            }
          }
          if (albumId === existing.albumId) {
            sendJson(res, 400, { ok: false, code: 'same_album', error: '新相册与当前相册相同。' })
            return
          }
          const listed = await listExistingSessions({})
          if (!listed.ok) {
            sendJson(res, 503, { ok: false, code: listed.code || 'sessions_unavailable', error: listed.error || '读取会话列表失败。' })
            return
          }
          const sessionInfo = listed.sessions.find(item => item.id === sessionId)
          if (!sessionInfo) {
            sendJson(res, 422, { ok: false, code: 'session_not_found', error: '所选会话已不存在，请刷新会话列表后重试。' })
            return
          }
          const albumsRes = await fetchAuthorizedAlbums({ withNames: true })
          if (!albumsRes.ok) {
            const status = albumsRes.code === 'auth_failed' ? 401 : albumsRes.code === 'no_credential' ? 503 : 502
            sendJson(res, status, { ok: false, code: albumsRes.code || 'core_unavailable', error: albumsRes.error || '读取授权相册失败。' })
            return
          }
          const album = albumsRes.albums.find(item => item.album_id === albumId)
          if (!album) {
            sendJson(res, 422, { ok: false, code: 'album_not_authorized', error: '所选相册未授权或授权已失效，请刷新相册列表。' })
            return
          }
          // Re-check the exact binding instance/version after the async
          // session/album checks so a concurrent rebind or unbind cannot be
          // overwritten by this stale confirmation.
          existing = bindingStore.get(sessionId)
          if (!existing || !bindingBasisMatches(existing, basis)) {
            sendBindingChanged(res)
            return
          }
          if (Object.prototype.hasOwnProperty.call(body, 'from_album_id')
              && cleanAlbumId(body.from_album_id) !== existing.albumId) {
            sendBindingChanged(res)
            return
          }
          if (albumId === existing.albumId) {
            sendJson(res, 400, { ok: false, code: 'same_album', error: '新相册与当前相册相同。' })
            return
          }
          const updated = bindingStore.updateAlbum(sessionId, {
            albumId,
            characterId: album.character_id,
            characterName: album.character_name,
            albumName: album.album_name || (album.album_id.length > 8 ? album.album_id.slice(-6) : album.album_id),
            sessionTitle: sessionInfo.title,
            workspaceLabel: sessionInfo.workspace,
          })
          if (!updated) {
            sendJson(res, 400, { ok: false, code: 'invalid_argument', error: '更换相册失败，请检查相册信息。' })
            return
          }
          if (!bindingStore.save()) {
            bindingStore.bindings.set(sessionId, existing)
            sendJson(res, 500, { ok: false, code: 'save_failed', error: '保存更换相册失败，请稍后重试。' })
            return
          }
          // Only unmount the old runtime after the new binding is durable.
          const runtime = bindingRuntimes.get(sessionId)
          if (runtime) {
            try { await disposeRuntimeAsync(runtime, 'binding_changed') } catch (err) {
              logWarn(`rebind runtime dispose failed: ${err?.message || err}`)
            }
          }
          try { albumSearchRefs.clearSession(sessionId) } catch {}
          try { albumRequestRefs.clearSession(sessionId) } catch {}
          albumAuthState.set(albumId, 'ok')
          const payload = bindingPayload(updated, new Map([[sessionId, sessionInfo]]))
          sendJson(res, 200, { ok: true, binding: payload })
        }),
      }))
      disposeRoutes.push(webServer.register({
        kind: 'exact',
        path: '/api/tokilife/session-bindings/unbind',
        auth: 'required',
        handler: withErrors(async (req, res, peer) => {
          if (String(req.method || '').toUpperCase() !== 'POST') {
            sendJson(res, 405, { ok: false, code: 'method_not_allowed', error: 'method_not_allowed' })
            return
          }
          if (!requireOwnerSameOrigin(req, res, peer)) return
          const body = await readBodyOrFail(req, res)
          if (!body) return
          const sessionId = cleanSessionId(body.session_id)
          if (!sessionId) {
            sendJson(res, 400, { ok: false, code: 'invalid_argument', error: '缺少要解绑的会话。' })
            return
          }
          const basis = parseBindingBasis(body)
          if (!basis.ok) {
            sendJson(res, 400, { ok: false, code: 'binding_basis_required', error: '绑定状态已变化，请刷新列表后再确认。' })
            return
          }
          const existing = bindingStore.get(sessionId)
          if (!existing || !bindingBasisMatches(existing, basis)) {
            sendBindingChanged(res)
            return
          }
          const removed = bindingStore.remove(sessionId)
          if (!removed) {
            sendBindingChanged(res)
            return
          }
          if (!bindingStore.save()) {
            bindingStore.bindings.set(sessionId, existing)
            sendJson(res, 500, { ok: false, code: 'save_failed', error: '解除绑定失败，请稍后重试。' })
            return
          }
          const runtime = bindingRuntimes.get(sessionId)
          if (runtime) {
            try { await disposeRuntimeAsync(runtime, 'unbound') } catch (err) {
              logWarn(`unbind runtime dispose failed: ${err?.message || err}`)
            }
          }
          try { albumSearchRefs.clearSession(sessionId) } catch {}
          try { albumRequestRefs.clearSession(sessionId) } catch {}
          sendJson(res, 200, { ok: true, removed: true, session_id: sessionId })
        }),
      }))
    } catch (err) {
      logWarn(`Failed to register TokiLife session binding routes: ${err?.message || err}`)
      routeDiag({ step: 'session-routes-register-failed', error: String(err?.message || err) })
    }
  }

  const recoverShares = async () => {
    if (disposed) return { checked: 0, reported: 0 }
    const token = coreV2Token()
    if (!token) return { checked: 0, reported: 0 }
    if (recoverSharesInflight) return recoverSharesInflight
    const run = recoverAlbumShares({
      ledger: shareLedger,
      token,
      baseUrl: config.coreBaseUrl,
      fetchImpl,
      now: () => Date.now(),
      timeoutMs: shareTimeoutMs,
      logWarn,
    }).then((res) => {
      recoverSharesSucceeded = true
      return res
    }).finally(() => {
      if (recoverSharesInflight === run) recoverSharesInflight = null
    })
    recoverSharesInflight = run
    return run
  }

  let autoStartPromise = null
  // ---- host wiring ---------------------------------------------------------
  {
    let direct
    try {
      direct = typeof ctx.get === 'function' ? ctx.get('webServer') : undefined
    } catch { direct = undefined }
    let prop
    try {
      prop = ctx.webServer
    } catch { prop = undefined }
    routeDiag({
      step: 'resolve',
      hasGet: typeof ctx.get === 'function',
      hasInject: typeof ctx.inject === 'function',
      directRegister: typeof direct?.register,
      propRegister: typeof prop?.register,
    })
    const attachRoutes = (webServer) => {
      registerTokiLifeRoutes(webServer)
      registerSessionBindingRoutes(webServer)
    }
    if (typeof direct?.register === 'function') attachRoutes(direct)
    else if (typeof prop?.register === 'function') attachRoutes(prop)
    else if (typeof ctx.inject === 'function') {
      ctx.inject(['webServer'], (child) => {
        routeDiag({ step: 'injected', register: typeof child?.webServer?.register })
        attachRoutes(child?.webServer)
      })
    }
    // Auto-start local album service (Core) silently in background when host mounts.
    if (!deps.coreClient && config.autoStartCore && isLocalhostUrl(config.coreBaseUrl)) {
      autoStartPromise = runtime.ensureCore().then(async ({ health, started }) => {
        if (!health.authorized) {
          logWarn('相册服务已响应，但鉴权或就绪检查失败，未启动重复实例。')
          return { checked: 0, reported: 0 }
        }
        if (started) logInfo('已在后台启动 TokiLife Go 服务。')
        reloadLocalAuthFromDisk()
        // Also start the resident local management service once Core is ready so
        // one-time startup tasks (e.g. legacy album upgrade) do not wait for the console UI.
        const manage = config.manage || {}
        if (!disposed && manage.configPath && isLocalhostUrl(manage.serviceUrl)) {
          void runtime.ensureManage().then((res) => {
            if (res && res.started) logInfo('已在后台启动本机相册管理服务。')
          }).catch(() => logWarn('本机相册管理服务静默自启失败。'))
        }
        if (!disposed && bindingStore.list().length > 0 && coreV2Token()) {
          void refreshAuthStates().catch(() => {})
        }
        if (!disposed && coreV2Token()) {
          return await recoverShares()
        }
        return { checked: 0, reported: 0 }
      }).catch(err => {
        logWarn('相册服务静默自启失败：' + err.message)
        return { checked: 0, reported: 0 }
      })
    }
  }

  // Existing bindings that already have a live Agent (e.g. hot reload) mount
  // immediately; everything else mounts at agent/created or turn/start.
  for (const binding of bindingStore.list()) {
    if (lookupAgent(binding.sessionId)) ensureSessionMounted(binding.sessionId)
  }
  if (!disposed && !autoStartPromise && bindingStore.list().length > 0 && coreV2Token()) {
    void refreshAuthStates().catch(() => {})
  }

  const cleanup = () => {
    disposed = true
    try { manageHandoffWorker.stop() } catch {}
    runtime.dispose()
    for (const runtimeItem of [...bindingRuntimes.values()]) {
      disposeRuntimeTools(runtimeItem, '', { keepRequestRefs: true })
    }
    bindingRuntimes.clear()
    albumSearchRefs.clear()
    pendingSharesByTurn.clear()
    shareInflight.clear()
    deferredAuthRefreshSessions.clear()
    deferredAuthDisposeSessions.clear()
    lastAuthReprobeAt.clear()
    for (const d of disposeRoutes) {
      if (typeof d === 'function') d()
      else d?.dispose?.()
    }
    disposeCreated?.()
    disposeSessionEvent?.()
    disposePreStep?.()
    disposeTurnStopping?.()
    disposeError?.()
    disposeDisposed?.()
    lastModelBySession.clear()
    turnTextBySession.clear()
  }

  const shareRecovery = (autoStartPromise
    ? autoStartPromise
    : recoverShares()
  ).catch(err => {
    logWarn(`album_share recovery failed: ${err?.message || err}`)
    return { checked: 0, reported: 0 }
  })

  if (typeof ctx.effect === 'function') {
    ctx.effect(() => cleanup, `${PLUGIN_NAME}: cleanup`)
  }

  logInfo(`mounted (session-bound album tools, core=${config.coreBaseUrl}, mediaMode=${config.mediaMode})`)
  return {
    config,
    coreClient,
    cleanup,
    shareLedger,
    recoverShares,
    shareRecovery,
    bindingStore,
    listExistingSessions,
    fetchAuthorizedAlbums,
    buildBindingsPayload,
    ensureSessionMounted,
  }
}
