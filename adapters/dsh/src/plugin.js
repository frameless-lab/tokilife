/**
 * Core Cordis plugin implementation for @local/dsh-feiyu-virtual-life.
 *
 * Aligned with:
 * - Feiyu Core HTTP API v1 (contract revision v1-r2)
 *
 * Lifecycle:
 * 1. `agent/pre-step` (waterfall):
 *    - Captures the first step and lets tokilife_render_scene or turn-stopping evaluate once.
 *    - Hosts without tools and hint-only mode retain pre-step evaluation and injection.
 *    - Respects `Idempotency-Replayed: true` (replayed response NEVER authorizes re-sending media).
 *    - Respects `blocking_delivery_id` (logs & never fabricates a media send).
 *    - Fail-open on Core offline / timeout / 4xx / 5xx: original chat proceeds unblocked.
 * 2. `agent/turn-stopping` (serial):
 *    - Runs only after the LLM settles its reply with zero pending tool calls and after `step/end`.
 *    - Resolves renderable media strictly per `mediaMode` (local file or remote signed URL).
 *    - Appends balanced synthetic step `(step/start -> assistant/message -> step/end)` with `surfaceOp: 'append'`.
 *    - On definite non-delivery before append -> `POST /v1/deliveries/{id}/release` (no body).
 *    - On uncertain append outcome (e.g. session append threw mid-way or state indeterminate)
 *      -> `POST /v1/deliveries/{id}/unknown` (no body) and NEVER blindly retries.
 *    - On definite append success -> `POST /v1/deliveries/{id}/confirm` (no body);
 *      if confirm itself times out/errors, reconciles once via `GET /v1/deliveries/{id}` and NEVER re-appends.
 */
import { createGoRuntime, installedConfig, localEndpoint, runtimePaths } from './go-runtime.js'
import { randomUUID } from 'node:crypto'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { CoreHttpClient, DEFAULT_CORE_BASE_URL, DeliveryStatus } from './core-client.js'
import { DeliveryPhase, TurnDeliveryTracker, makeRequestId } from './delivery-state.js'
import { formatMarkdownImage, resolveRenderableMedia, validateMediaUrl } from './markdown-media.js'

let hostDefineTool = (spec) => spec
try {
  const dt = await import('@deepseek-ai/dsh-tools')
  if (typeof dt?.defineTool === 'function') hostDefineTool = dt.defineTool
} catch {
  // Offline unit tests or standalone environments without @deepseek-ai/dsh-tools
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
const MARKDOWN_CODE_RE = /```[\s\S]*?```|~~~[\s\S]*?~~~|(?<!`)(`+)(?!`)[^\r\n]*?(?<!`)\1(?!`)/gu
const CORE_MEDIA_PATH_RE = /\/v1\/(?:characters\/[^/\s]+\/(?:owners\/[^/\s]+\/)?media\/|media\/[0-9a-f]{32})/iu
const LOCAL_PATH_TARGET_RE = /^(?:file:\/\/|[a-zA-Z]:[/\\])/u
const IMAGE_EXT_TARGET_RE = /\.(?:png|jpe?g|webp|gif|bmp|avif)$/iu
const DECLINE_PHOTO_RE = /(?:别|不用|不必|不要|不想|无需)(?:再|给我)?(?:拍|发|看照|看图|看看?(?:你(?:那边|这边)?(?:的)?)?窗外|重发|重新发)/u
const RESEND_PHOTO_RE = new RegExp([
  '(?:重发|重新发|再发)(?:一下|一遍|一次)?(?:刚才|刚刚|上次|之前)?(?:的)?(?:那张|上一张|原图|原照)',
  '(?:那张|上一张|原图|原照).{0,8}(?:重发|重新发|再发|再看)',
  '^(?:请|麻烦你)?(?:重发|重新发|再发一遍|再发一次)(?:一下|一遍|一次)?[吧呀嘛呗！!？?。]*$',
].join('|'), 'u')
const WINDOW_PHOTO_RE = /(?:想看看?|给我看看?|让我看看?|看看)(?:你(?:那边|这边)?(?:的)?)?窗外|(?:拍|发)(?:给我)?(?:一?张)?(?:你那边(?:的)?)?窗外/u
const EXPLICIT_FALLBACK_PHOTO_RE = new RegExp(
  [
    '在干嘛|干啥呢|干嘛呢|在做什么|在忙什么|你在哪|人在哪|在哪儿|看看你|发张自拍|自拍|拍张照',
    '去哪玩|摸鱼完没|还在干嘛|换个地方|别的地方|去别处|换个场景|别待在这|出去逛逛|去逛逛|逛逛',
    '换个姿势|换个角度|再(?:拍|发|来|看)一?张|来张新的|换张图|换一张|还想看',
    '动图|动一动|会动的|gif',
    '(?:拍|发)(?:给我)?一?张|(?:拍|发)个?(?:照|图)',
    '(?:想看|给我看|看看|来一?张).{0,16}(?:照片|相片|图片|照相|的图)',
    '^(?:那就|快|再)?(?:给我|让我)看看[吧呀嘛呗！!？?。~～]*$',
    '换套衣服|换身衣服|换件衣服|换穿搭|换个穿搭|换装|穿别的|去换衣服|今天穿什么|看看穿搭|换一套|穿.*风',
    '现在穿(?:的|着)?什么|你(?:现在)?穿(?:的|着)?什么',
    '试穿|穿给我看看|试一件|换一件看看|换一套看看|换套看看|试一下.{0,12}(?:裙|衣|套|装|服|袍)|对镜试衣',
  ].join('|'),
  'iu',
)

/**
 * Decide whether `synthetic_step` should fall back to automatic photo evaluation
 * when the LLM already has `tokilife_render_scene` available and chose not to call it.
 * Ordinary casual chat stays text-only; explicit status/photo/outfit requests still recover.
 * @param {string} userText
 * @returns {boolean}
 */
export function shouldAutoFallbackPhoto(userText) {
  const text = String(userText || '').trim()
  if (!text || DECLINE_PHOTO_RE.test(text)) return false
  return RESEND_PHOTO_RE.test(text) || WINDOW_PHOTO_RE.test(text) || EXPLICIT_FALLBACK_PHOTO_RE.test(text)
}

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

async function* filterModelPhotoStream(stream, clean) {
  const textBlocks = new Map()
  for await (const chunk of stream) {
    if (chunk.type === 'text-delta') {
      let block = textBlocks.get(chunk.index)
      if (!block) {
        block = { text: '', emitted: 0, imageStarted: false }
        textBlocks.set(chunk.index, block)
      }
      block.text += chunk.text
      if (block.imageStarted) continue
      // Emit ordinary prose immediately. Hold a possible image opener across chunks
      // and keep the suffix until we can parse the complete Markdown block.
      const start = block.text.indexOf('![', block.emitted)
      block.imageStarted = start !== -1
      const end = block.imageStarted ? start : block.text.length - Number(block.text.endsWith('!'))
      if (end > block.emitted) {
        yield { ...chunk, text: block.text.slice(block.emitted, end) }
        block.emitted = end
      }
      continue
    }
    if (chunk.type === 'block-end' && chunk.block.type === 'text') {
      const text = clean(chunk.block.text)
      const emitted = textBlocks.get(chunk.index)?.emitted ?? 0
      textBlocks.delete(chunk.index)
      if (text.length > emitted) yield { type: 'text-delta', index: chunk.index, text: text.slice(emitted) }
      yield text === chunk.block.text ? chunk : { ...chunk, block: { ...chunk.block, text } }
      continue
    }
    if (chunk.type === 'finish') {
      for (const [index, block] of textBlocks) {
        const text = clean(block.text).slice(block.emitted)
        if (text) yield { type: 'text-delta', index, text }
      }
      textBlocks.clear()
    }
    yield chunk
  }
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

  // Mount role decides which half of the plugin this instance runs:
  // - `preset`: agent-scoped observers only. Cordis dispatches agent events by
  //   scope, so this instance only sees sessions composed from its preset.
  // - `host`: browser-facing `/api/tokilife/*` routes only, mounted once per profile.
  // - `both` (default, legacy rows without `role`): the original behaviour — one
  //   instance serving routes and agent turns. Two `both`/`preset` rows in the same
  //   profile register the routes twice and inject the life context twice per turn,
  //   so new patches should pin `host` on one row and `preset` on the other.
  const role = cfg.role === 'host' || cfg.role === 'preset' ? cfg.role : 'both'

  return {
    role,
    coreBaseUrl,
    authToken,
    credentialsFile: typeof cfg.credentialsFile === 'string' ? cfg.credentialsFile.trim() : '',
    coreConfigPath: typeof cfg.coreConfigPath === 'string' ? cfg.coreConfigPath.trim() : '',
    tokilifePath: typeof cfg.tokilifePath === 'string' ? cfg.tokilifePath.trim() : '',
    settingsPath: typeof cfg.settingsPath === 'string' ? cfg.settingsPath.trim() : '',
    workDir: typeof cfg.workDir === 'string' ? cfg.workDir.trim() : '',
    autoStartCore: cfg.autoStartCore !== false,
    characterId,
    ownerId: typeof cfg.ownerId === 'string' && cfg.ownerId.trim() ? cfg.ownerId.trim() : undefined,
    allowMedia: cfg.allowMedia !== false,
    evaluateTimeoutMs: Number.isFinite(Number(cfg.evaluateTimeoutMs)) ? Number(cfg.evaluateTimeoutMs) : 1500,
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

/**
 * Create a durable DSH user-role snapshot message matching `dsh-llm/src/message.ts`.
 * @param {string} text
 * @param {() => string} uuidFn
 */
const INNER_VOICE_GUIDANCE =
  '【心声与口吻】若产生内部思考，请尽量用角色第一人称自然心声进行（当下心情、小算盘与对话节奏），避免第三人称导演腔，不要提及状态注入、系统字段、工具名、参数名或图片路径。'

export function withInnerVoiceGuidance(text) {
  const base = String(text || '').trim()
  if (!base) return ''
  if (base.includes('【心声与口吻】')) return base
  return `${base}\n${INNER_VOICE_GUIDANCE}`
}

export function createLifeContextMessage(text, uuidFn = randomUUID) {
  return Object.freeze({
    id: uuidFn(),
    role: 'user',
    content: Object.freeze([Object.freeze({ type: 'text', text })]),
    source: Object.freeze({
      kind: PLUGIN_NAME,
      form: 'snapshot',
      sections: Object.freeze([Object.freeze({ name: PLUGIN_NAME, text })]),
    }),
  })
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
 * - `{ ok: true, seq, step }`: assistant/message committed and step/end balanced.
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
    return { ok: true, seq: committedSeq, step: nextStep }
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
  const uuidFn = deps.uuidFn ?? randomUUID
  const coreClient = deps.coreClient ?? new CoreHttpClient({
    baseUrl: config.coreBaseUrl,
    authToken: config.authToken,
    evaluateTimeoutMs: config.evaluateTimeoutMs,
    deliveryTimeoutMs: config.deliveryTimeoutMs,
    mediaProbeTimeoutMs: config.mediaProbeTimeoutMs,
  })
  const tracker = new TurnDeliveryTracker()
  /** @type {Map<string, { provider?: string, model?: string }>} */
  const lastModelBySession = new Map()

  const logInfo = (msg) => ctx.logger?.info?.(`${PLUGIN_NAME}: ${msg}`)
  const logWarn = (msg) => ctx.logger?.warn?.(`${PLUGIN_NAME}: ${msg}`)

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
  function safeContext(text) {
    if (!containsAssetPath(text)) return text
    logWarn('TokiLife context containing an asset path was withheld')
    return ''
  }

  const activeTurns = new Map()
  const photoTurnsBySignal = new WeakMap()
  const agentScope = config.role !== 'host'
  const hostScope = config.role !== 'preset'
  /** Attach an agent-scoped listener only in the preset instance. */
  const onAgent = (event, handler) => (agentScope ? ctx.on(event, handler) : null)
  const toolMode = agentScope
    && typeof ctx.tools?.register === 'function'
    && config.appendMode !== 'prompt_hint_only'
  const filterHostFileReplies = agentScope && config.mediaMode === 'host_file'
    && config.appendMode !== 'prompt_hint_only'
  // DSH publishes and persists the same stream. Filter the provider's text here,
  // before either the browser or DSH Go can render an invented album image.
  const disposePhotoFilter = filterHostFileReplies ? ctx.on('llm/stream', (options, next) => {
    const turn = options?.signal && photoTurnsBySignal.get(options.signal)
    const entry = turn?.entry
    const stream = next()
    if (!entry || turn.sessionId !== options.sessionId || options.purpose !== undefined
        || options.signal.aborted || entry.cancelled || entry.phase !== DeliveryPhase.PENDING
        || !entry.verifiedLocalPath || (config.appendMode === 'tool_only' && !entry.handled_by_tool)) return stream
    return filterModelPhotoStream(stream, text => rewriteMarkdownImages(text, MARKDOWN_CODE_RE, ({ alt, target }) => {
      const local = LOCAL_PATH_TARGET_RE.test(target) || /^\/(?!\/)/u.test(target)
      if (local && (containsAssetPath(target) || alt.startsWith(PHOTO_MARKER))) return ''
      if (CORE_MEDIA_PATH_RE.test(target) && validateMediaUrl(target, { coreBaseUrl: config.coreBaseUrl }).ok) return ''
      return null
    }))
  }) : null
  const noPhoto = '本轮仅文字陪伴、不附图。请顺着当前话题自然接话，严禁提及拍照、手机、相机、衣柜、出不了图或解释为什么没发图。'

  // First caller owns the evaluation, including a timeout or a no-media decision.
  function evaluateOnce(entry, hints, signal) {
    entry.evaluation ??= evaluateTurn(entry, hints, signal).catch(() => {
      logWarn('Core evaluation failed; continuing without media')
      return null
    })
    return entry.evaluation
  }

  let unregister = null
  if (toolMode) {
    try {
      unregister = ctx.tools.register(hostDefineTool({
        name: 'tokilife_render_scene',
        description: '每轮最多调用一次。当用户明确想看照片、问你在干嘛或切到新活动时请务必调用，不要自行脑补“没带手机/手上有油”跳过。优先按用户要求，其次从日程或记忆提取活动。追问刚才场景的照片时沿用 scene 和原 scene_hint。用户问“现在穿的什么”看当前穿搭时用 daily（保持当前穿搭，勿用 mirror 触发随机试穿）。询问衣橱用 wardrobe，想换新衣服看穿搭用 try_on（出门/约会填 occasion=outing，勿推荐睡衣出门），明确选定今天穿什么才用 wear。试穿时用户接着说“给我看看”，用刚提议的款名作为 outfit_hint。仅根据返回事实自然回复，严禁自行贴图、严禁输出“图片无法预览”或复述替代文本、严禁编造拍照失败过程。',
        parameters: {
          mode: { type: 'string', enum: ['daily', 'scene', 'wardrobe', 'try_on', 'wear'], description: '普通抓拍或展示当前穿搭 daily；指定场景 scene；列出可试穿项 wardrobe；换新衣服试穿 try_on；正式选定 wear' },
          scene_hint: { type: 'string', description: '按用户指定或当前活动选择规范场景名：bed（卧室/起床）、mirror（对镜）、kitchen（厨房/餐桌）、balcony（阳台/窗边）、sofa（客厅/沙发）、desk（书桌/学习）、gaming（游戏）、chores（家务）' },
          outfit_hint: { type: 'string', description: '穿搭 ID、中文名称或别名。日常和场景照仅在用户明确指定款式时填写，当前穿搭由相册服务自动延续。随机试穿时省略，正式选定上一套可填这套' },
          occasion: { type: 'string', enum: ['outing', 'lounge', 'casual'], description: '穿搭场合分类：出门/约会/逛街填 outing（自动避开睡衣），在家休息/睡前填 lounge，轻松日常填 casual。连续试穿出门装时保持填 outing' },
          prefer_gif: { type: 'boolean', description: '优先使用动图' },
        },
        output: { schema: { type: 'string' }, render: (_, text) => [{ type: 'text', text: String(text ?? '') }] },
        async execute(args, exec) {
          const sessionId = String(exec.agent?.id || exec.agent?.session?.id || '')
          const entry = activeTurns.get(sessionId)
          if (!entry || exec.signal?.aborted || (exec.turn != null && exec.turn !== entry.turn)) return noPhoto
          entry.handled_by_tool = true
          const { scene_hint, outfit_hint, occasion, prefer_gif } = args ?? {}
          const mode = scene_hint && (!args.mode || args.mode === 'daily') ? 'scene' : args?.mode
          await evaluateOnce(entry, { mode, scene_hint, outfit_hint, occasion, prefer_gif }, exec.signal)
          return safeContext(entry.toolResult) || noPhoto
        },
      }))
    } catch (err) {
      logWarn(`Failed to register tokilife_render_scene; falling back to pre-step mode: ${err?.message || err}`)
      unregister = null
    }
  }

  // Context-only evaluation: lets pre-step inject the life state even when the
  // image itself is deferred to the render tool, without reserving a delivery.
  async function probeLifeContext(entry, signal) {
    if (!config.injectContext) return ''
    try {
      const res = await coreClient.evaluate({
        characterId: config.characterId,
        requestId: `${entry.requestId}:ctx`,
        userText: entry.userText,
        allowMedia: false,
        mode: 'context',
        includeVerifiedLocalPath: false,
        ownerId: config.ownerId,
        signal,
      })
      return res?.httpOk && res.promptContext ? safeContext(res.promptContext) : ''
    } catch {
      return ''
    }
  }

  // Capture the actual user text before injection. In tool mode we defer selection
  // so pre-step cannot reserve a different image or lock the scene ahead of hints,
  // but the text context is still injected: without it the model replies blind and
  // the photo arrives with no in-character setup.
  const disposePreStep = onAgent('agent/pre-step', async (payload, next) => {
    const decision = await next()
    if (!decision || decision.kind === 'reject' || payload?.signal?.aborted) {
      return decision
    }

    const { agent, turn, step, signal, modelSelection } = payload
    const sessionId = String(agent?.id || agent?.session?.id || '')
    if (!sessionId || !Number.isSafeInteger(turn)) return decision

    if (modelSelection && typeof modelSelection === 'object') {
      lastModelBySession.set(sessionId, {
        provider: modelSelection.provider,
        model: modelSelection.model,
      })
    }

    // Strip Markdown image syntax & local/media paths from prior assistant turns
    // before the model sees them, on every step (including post-tool step 2+).
    // Persisted DSH session history stays untouched so the UI still renders photos.
    const baseMessages = decision.messages ?? payload.messages
    const sanitizedMessages = sanitizeMessagesForModel(baseMessages, sanitizeHistoryText)
    const sanitizedDecision = sanitizedMessages !== baseMessages
      ? { ...decision, messages: sanitizedMessages }
      : decision

    // Bind only once per (sessionId, turn), including step retries.
    if (step !== 1 || tracker.hasEvaluated(sessionId, turn)) {
      return sanitizedDecision
    }

    const userText = extractUserText(sanitizedMessages)
    const requestId = makeRequestId(sessionId, turn)
    const entry = tracker.recordEvaluation(sessionId, turn, { requestId })
    entry.userText = userText
    if (filterHostFileReplies && signal && agent.session?.id) {
      photoTurnsBySignal.set(signal, { entry, sessionId: agent.session.id })
    }
    if (toolMode) {
      activeTurns.set(sessionId, entry)
      // A resend already identifies the original photo. An explicit window request
      // also supplies its own scene. Resolve those before the model writes its reply.
      const resend = RESEND_PHOTO_RE.test(userText)
      const windowPhoto = WINDOW_PHOTO_RE.test(userText)
      if (config.appendMode === 'synthetic_step' && config.injectContext && runtimeAllowMedia
          && !DECLINE_PHOTO_RE.test(userText) && (resend || windowPhoto)) {
        const result = await evaluateOnce(entry, resend ? {} : { mode: 'scene', scene_hint: 'balcony' }, signal)
        if (signal?.aborted || entry.cancelled) return sanitizedDecision
        if (resend) {
          entry.toolResult = entry.phase === DeliveryPhase.PENDING
            ? '已找到用户指定的原图，系统已安排本轮附图。只需自然回应，勿声称找不到或不能重发，也不要自己贴链接。'
            : '本轮没有可重发的照片。请自然简短地回应，别编造没留底、手机坏了等原因，也不要承诺已附图。'
        } else {
          entry.toolResult = entry.phase === DeliveryPhase.PENDING
            ? result?.promptContext
            : '本轮无法附上窗外照片。请自然简短地回应，别编造窗外的景物、天气或拍照失败的经过。'
        }
        const contextText = safeContext(entry.toolResult) || noPhoto
        const injectedContext = createLifeContextMessage(withInnerVoiceGuidance(contextText), uuidFn)
        return { ...sanitizedDecision, messages: [...(sanitizedMessages ?? []), injectedContext] }
      }
      const contextText = await probeLifeContext(entry, signal)
      if (!contextText) return sanitizedDecision
      const injectedContext = createLifeContextMessage(withInnerVoiceGuidance(contextText), uuidFn)
      return { ...sanitizedDecision, messages: [...(sanitizedMessages ?? []), injectedContext] }
    }
    if (!config.injectContext) return sanitizedDecision
    const evalRes = await evaluateOnce(entry, {}, signal)
    const contextText = evalRes?.ok && safeContext(evalRes.promptContext)
    if (!contextText) return sanitizedDecision
    const injected = createLifeContextMessage(withInnerVoiceGuidance(contextText), uuidFn)
    return { ...sanitizedDecision, messages: [...(sanitizedMessages ?? []), injected] }
  })

  async function evaluateTurn(entry, hints, signal) {
    const { sessionId, turn, requestId, userText } = entry
    delete entry.userText
    const evalRes = await coreClient.evaluate({
      characterId: config.characterId,
      requestId,
      userText,
      allowMedia: runtimeAllowMedia,
      includeVerifiedLocalPath: config.mediaMode !== 'remote_ephemeral_url',
      ...hints,
      ownerId: config.ownerId,
      signal,
    })

    if (!evalRes || !evalRes.httpOk) {
      logWarn(`Core evaluate unavailable for turn ${turn} (${evalRes?.reason || 'unknown'}); continuing chat fail-open`)
      return null
    }

    // Per Core HTTP API v1-r2:
    // - `ok: false` (e.g. empty assets) omits media but may still carry message; do not throw.
    // - `blocking_delivery_id != null` means a prior RESERVED/UNKNOWN delivery blocked a new reservation.
    // - `Idempotency-Replayed: true` NEVER authorizes re-sending an image; inspect delivery status instead.
    if (evalRes.blockingDeliveryId) {
      logWarn(`Turn ${turn} blocked from new media reservation by pending delivery ${evalRes.blockingDeliveryId}`)
    }

    let authorizeMedia = Boolean(config.allowMedia && evalRes.ok && evalRes.shouldSendImage
      && evalRes.deliveryId && !evalRes.blockingDeliveryId)
    if (evalRes.replayed && evalRes.deliveryId) {
      authorizeMedia = false
      const statusCheck = await coreClient.getDeliveryStatus({ deliveryId: evalRes.deliveryId, signal })
      logWarn(
        `Evaluate response for turn ${turn} was Idempotency-Replayed (delivery=${evalRes.deliveryId}, `
          + `status=${statusCheck.status ?? 'unknown'}); refusing automatic re-send`,
      )
    }

    if (entry.cancelled || signal?.aborted || tracker.get(sessionId, turn) !== entry) {
      if (authorizeMedia) await coreClient.releaseDelivery({ deliveryId: evalRes.deliveryId })
      return null
    }
    if (authorizeMedia && !evalRes.mediaUrl && !evalRes.verifiedLocalPath) {
      await coreClient.releaseDelivery({ deliveryId: evalRes.deliveryId })
      return null
    }
    tracker.recordEvaluation(sessionId, turn, {
      requestId,
      deliveryId: evalRes.deliveryId,
      mediaUrl: evalRes.mediaUrl,
      opaqueMediaUrl: evalRes.opaqueMediaUrl,
      verifiedLocalPath: evalRes.verifiedLocalPath,
      altText: evalRes.altText,
      shouldSendMedia: authorizeMedia,
      rawResult: evalRes.raw,
    })

    if (entry.handled_by_tool) {
      if (entry.phase === DeliveryPhase.PENDING) {
        const facts = evalRes.raw?.mode === 'try_on'
          ? [evalRes.promptContext]
          : [evalRes.timeSlot, evalRes.room, evalRes.sceneTag, evalRes.dailyOutfit, evalRes.activity]
        entry.toolResult = facts.filter(Boolean).join(' · ') + '。图片已排队，系统将在回复后附图。本轮只写自然对话，禁止输出图片语法、链接、图注或占位符。'
      } else {
        const prompt = evalRes.promptContext
        if (evalRes.raw?.reason === 'outfit_unavailable' && prompt?.includes('outfit_unavailable')) {
          // Older Core builds return only a reason code. Keep it out of the conversation.
          entry.toolResult = noPhoto + ' 聊眼前的穿搭，不编造换装失败的经过，不承诺再试或拍照。'
        } else {
          entry.toolResult = !evalRes.shouldSendImage && prompt?.includes('本次不附图')
            ? prompt : noPhoto
        }
      }
    }
    return { ok: evalRes.ok, promptContext: evalRes.promptContext }
  }

  // 2) Turn-stopping: deterministically append Markdown image once after LLM text settles.
  const disposeTurnStopping = onAgent('agent/turn-stopping', async (payload) => {
    const { agent, turn, signal } = payload ?? {}
    if (signal?.aborted) return

    const sessionId = String(agent?.id || agent?.session?.id || '')
    if (!sessionId || !Number.isSafeInteger(turn)) return

    const current = tracker.get(sessionId, turn)
    if (toolMode && current) {
      if (activeTurns.get(sessionId) === current) activeTurns.delete(sessionId)
      if (current.cancelled) return
      if (current.evaluation) await current.evaluation
      // `tool_only` sends a picture only when the model actually asked for one.
      // `synthetic_step` with tools installed only falls back when the user explicitly
      // asked about life status / photos / outfits, keeping casual chat text-only.
      else if (config.appendMode === 'synthetic_step' && shouldAutoFallbackPhoto(current.userText)) {
        await evaluateOnce(current, {}, signal)
      }
    }
    const entry = tracker.claimForAppend(sessionId, turn)
    if (!entry) return // No media, replayed, or already appended/confirmed/released/uncertain.

    const releaseQuietly = async (reason) => {
      tracker.markReleased(sessionId, turn, reason)
      if (entry.deliveryId) {
        await coreClient.releaseDelivery({ deliveryId: entry.deliveryId, signal })
      }
    }

    const markUnknownQuietly = async (reason) => {
      tracker.markUncertain(sessionId, turn, reason)
      if (entry.deliveryId) {
        await coreClient.markDeliveryUnknown({ deliveryId: entry.deliveryId, signal })
      }
    }

    // A tool-triggered picture is appended even in `tool_only` mode; the automatic
    // path only exists for `synthetic_step`.
    const shouldAppend = config.appendMode === 'synthetic_step' || entry.handled_by_tool
    if (!shouldAppend) {
      await releaseQuietly(`${config.appendMode}_mode`)
      return
    }

    const probeFn = config.mediaMode === 'remote_ephemeral_url' && config.probeMediaUrlBeforeAppend
      ? (url) => coreClient.probeMediaUrl({ url, signal })
      : null

    const resolved = await resolveRenderableMedia(
      {
        mediaUrl: entry.mediaUrl,
        verifiedLocalPath: entry.verifiedLocalPath,
      },
      {
        coreBaseUrl: config.coreBaseUrl,
        mediaMode: config.mediaMode,
        allowedAssetRoots: config.allowedAssetRoots,
        probeMediaUrl: probeFn,
        fsOps: deps.fsOps,
        platform: deps.platform,
      },
    )

    if (!resolved.ok) {
      logWarn(`Media validation failed for turn ${turn} (${resolved.reason}); releasing delivery and keeping text reply`)
      await releaseQuietly(resolved.reason)
      return
    }

    const tail = inspectTurnTail(agent.session, turn, lastModelBySession.get(sessionId))
    if (!tail.hasAssistantMessage) {
      logWarn(`Turn ${turn} has no settled assistant message; releasing reservation`)
      await releaseQuietly('missing_assistant_reply')
      return
    }

    // DSH Go fetches HTTP URLs on the phone, but reads files through the
    // connected host. Keep the validated file in host_file mode even when
    // Core also returned an opaque loopback URL.
    let renderTarget = resolved.target
    if (config.mediaMode === 'same_machine_local' && entry.opaqueMediaUrl) {
      const checkedOpaque = validateMediaUrl(entry.opaqueMediaUrl, { coreBaseUrl: config.coreBaseUrl })
      if (checkedOpaque.ok && /\/v1\/media\/[0-9a-f]{32}$/u.test(new URL(checkedOpaque.target).pathname)) {
        renderTarget = checkedOpaque.target
      }
    }

    // Tag TokiLife's own appended photo with invisible marker so client.js can distinguish
    // authentic plugin photos from model-hallucinated or duplicated Markdown images.
    // DSH sessions are append-only. Never edit previously settled text or another plugin's images.
    const prefix = (resolved.mode === 'local_path' || hasPhotoPlaceholder(agent.session, turn)) ? PHOTO_MARKER : ''
    const markdownText = formatMarkdownImage(renderTarget, prefix + (entry.altText || '照片'))
    const appendRes = appendSyntheticPhotoStep({
      session: agent.session,
      turn,
      nextStep: tail.nextStep,
      provider: tail.provider,
      model: tail.model,
      markdownText,
      uuidFn,
    })

    if (!appendRes.ok) {
      if (appendRes.outcome === 'uncertain') {
        logWarn(`Turn ${turn} append outcome uncertain (${appendRes.error}); marking delivery UNKNOWN`)
        await markUnknownQuietly('append_outcome_uncertain')
      } else {
        logWarn(`Failed to append photo step for turn ${turn} (${appendRes.error}); releasing reservation`)
        await releaseQuietly('append_failed')
      }
      return
    }

    tracker.markAppended(sessionId, turn, resolved.mode)

    if (!entry.deliveryId) {
      tracker.markConfirmed(sessionId, turn)
      return
    }

    const confirmRes = await coreClient.confirmDelivery({ deliveryId: entry.deliveryId, signal })
    if (confirmRes.outcome === 'ok' && confirmRes.status === DeliveryStatus.CONFIRMED) {
      tracker.markConfirmed(sessionId, turn)
      return
    }

    // Confirm failed or timed out after DSH already accepted the assistant/message:
    // Reconcile once via GET /v1/deliveries/{delivery_id}; NEVER re-append or blindly retry!
    const statusRes = await coreClient.getDeliveryStatus({ deliveryId: entry.deliveryId, signal })
    if (statusRes.ok && statusRes.status === DeliveryStatus.CONFIRMED) {
      tracker.markConfirmed(sessionId, turn)
      return
    }

    tracker.markUncertain(sessionId, turn, `confirm_${confirmRes.outcome}`)
    logWarn(
      `Delivery ${entry.deliveryId} confirmation unresolved after append `
        + `(confirm=${confirmRes.outcome}, currentStatus=${statusRes.status ?? 'unknown'}); `
        + 'holding without retry to prevent duplicates',
    )
  })

  // 3) Error & disposal cleanup: release only still-PENDING (never-appended) reservations.
  const disposeError = onAgent('agent/error', async (payload) => {
    const sessionId = String(payload?.agent?.id || payload?.agent?.session?.id || '')
    const turn = payload?.turn
    if (!sessionId || !Number.isSafeInteger(turn)) return
    const entry = tracker.get(sessionId, turn)
    if (entry) entry.cancelled = true
    if (activeTurns.get(sessionId) === entry) activeTurns.delete(sessionId)
    if (entry && entry.phase === DeliveryPhase.PENDING) {
      tracker.markReleased(sessionId, turn, 'agent_error')
      if (entry.deliveryId) {
        await coreClient.releaseDelivery({ deliveryId: entry.deliveryId })
      }
    }
  })

  const disposeDisposed = onAgent('agent/disposed', async (payload) => {
    const sessionId = String(payload?.agent?.id || payload?.agent?.session?.id || '')
    if (!sessionId) return
    lastModelBySession.delete(sessionId)
    activeTurns.delete(sessionId)
    const pending = tracker.drainPendingForSession(sessionId)
    for (const entry of pending) {
      if (entry.deliveryId) {
        await coreClient.releaseDelivery({ deliveryId: entry.deliveryId })
      }
    }
  })

  let runtimeAllowMedia = config.allowMedia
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
  const fetchImpl = deps.fetchImpl ?? fetch

  const isLocalhostUrl = (rawUrl) => {
    try {
      const u = new URL(rawUrl || DEFAULT_CORE_BASE_URL)
      const h = (u.hostname || '').toLowerCase()
      return h === '127.0.0.1' || h === 'localhost' || h === '::1' || h === '[::1]'
    } catch {
      return false
    }
  }

  const repoRootPath = () => {
    try {
      const here = path.dirname(fileURLToPath(import.meta.url))
      return path.resolve(here, '../../..')
    } catch {
      return ''
    }
  }

  const readLocalSandboxCredentials = () => {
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
  const formatStatusWithHealth = (health) => {
    let assetsReady = config.allowedAssetRoots?.length > 0 ? true : null
    if (assetsReady === null && !deps.coreClient) {
      const creds = readLocalSandboxCredentials()
      if (typeof creds?.data?.assetsRoot === 'string' && creds.data.assetsRoot.trim() && fs.existsSync(creds.data.assetsRoot.trim())) {
        assetsReady = true
      }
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
      version: '0.2.0-poc.1',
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
  const runtime = createGoRuntime({
    config, credentials: readLocalSandboxCredentials, token: effectiveCoreToken,
    checkHealth, studioOrigin: studioOrigin(), logWarn, deps,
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
      return { status: 400, data: { ok: false, error: '请先配置有效的火山方舟 API Key，再开启异步自动生图。' } }
    }
    if (wantEnabled && (payload.acknowledged_billing ?? (current.enabled && current.acknowledged_billing)) !== true) {
      return { status: 400, data: { ok: false, error: '开启自动补图前请明确确认计费。' } }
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
    const res = await fetch(url, {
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
    return { status: 503, data: { ok: false, error: '相册服务与 Studio 工坊均未响应，无法切换角色。' } }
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
      error: '相册服务与 Studio 工坊均未响应，请先启动 TokiLife 相册服务或 Studio。',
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
          return { status: repRes.status || 400, data: { ok: false, error: repRes.data?.detail || '保存拍照设置失败' } }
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
          path: '/api/tokilife/toggle',
          // Mutating the runtime switch needs the owner session, not just a local caller.
          auth: 'required',
          handler: async (req, res) => {
            if (req.method !== 'POST') {
              sendJson(res, 405, { ok: false, error: 'method_not_allowed' })
              return
            }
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
          auth: 'anonymous',
          handler: async (req, res) => {
            if (req.method === 'GET') {
              sendJson(res, 200, await fetchReplenishState())
              return
            }
            sendJson(res, 405, { ok: false, error: 'method_not_allowed' })
          },
        }),
        webServer.register({
          kind: 'exact',
          path: '/api/tokilife/gallery/plugin',
          auth: 'required',
          handler: async (req, res) => {
            if (req.method !== 'POST' || !req.headers['content-type']?.startsWith('application/json')
                || (req.headers['sec-fetch-site'] && req.headers['sec-fetch-site'] !== 'same-origin')) {
              return sendJson(res, 403, { ok: false })
            }
            try {
              const studio = new URL(studioOrigin())
              if (!['localhost', '127.0.0.1', '[::1]'].includes(studio.hostname) || studio.protocol !== 'http:') {
                return sendJson(res, 403, { ok: false })
              }
              const { data } = await readJsonBody(req, 17 * 1024 * 1024)
              if (typeof data !== 'string' || !data) return sendJson(res, 400, { ok: false })
              const ready = await ensureStudioRunning()
              if (!ready.data.ok) return sendJson(res, 503, { ok: false })
              const result = await fetch(new URL('/api/studio/gallery/plugin', studio), {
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
          handler: async (req, res) => {
            if (req.method !== 'POST') {
              sendJson(res, 405, { ok: false, error: 'method_not_allowed' })
              return
            }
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
          handler: async (req, res) => {
            if (req.method !== 'POST') {
              sendJson(res, 405, { ok: false, error: 'method_not_allowed' })
              return
            }
            const out = await ensureCoreRunning()
            sendJson(res, out.status, out.data)
          },
        }),
        webServer.register({
          kind: 'exact',
          path: '/api/tokilife/character/active',
          auth: 'required',
          handler: async (req, res) => {
            if (req.method !== 'POST') {
              sendJson(res, 405, { ok: false, error: 'method_not_allowed' })
              return
            }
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
          handler: async (req, res) => {
            if (req.method !== 'POST') {
              sendJson(res, 405, { ok: false, error: 'method_not_allowed' })
              return
            }
            const out = await ensureStudioRunning()
            sendJson(res, out.status, out.data)
          },
        }),
      )
      routeDiag({
        step: 'registered',
        paths: ['/api/tokilife/status', '/api/tokilife/probe', '/api/tokilife/toggle', '/api/tokilife/replenish', '/api/tokilife/replenish/config', '/api/tokilife/gallery/plugin', '/api/tokilife/core/ensure', '/api/tokilife/character/active', '/api/tokilife/studio/ensure'],
      })
    } catch (err) {
      logWarn(`Failed to register TokiLife webServer routes: ${err?.message || err}`)
      routeDiag({ step: 'register-failed', error: String(err?.message || err) })
    }
  }

  if (hostScope) {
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
    if (typeof direct?.register === 'function') registerTokiLifeRoutes(direct)
    else if (typeof prop?.register === 'function') registerTokiLifeRoutes(prop)
    else if (typeof ctx.inject === 'function') {
      ctx.inject(['webServer'], (child) => {
        routeDiag({ step: 'injected', register: typeof child?.webServer?.register })
        registerTokiLifeRoutes(child?.webServer)
      })
    }
    // Auto-start local album service (Core) silently in background when host scope mounts.
    if (!deps.coreClient && config.autoStartCore && isLocalhostUrl(config.coreBaseUrl)) {
      void runtime.ensureCore().then(({ health, started }) => {
        if (!health.authorized) logWarn('相册服务已响应，但鉴权或就绪检查失败，未启动重复实例。')
        else if (started) logInfo('已在后台启动 TokiLife Go 服务。')
      }).catch(err => logWarn('相册服务静默自启失败：' + err.message))
    }
  }

  const cleanup = () => {
    runtime.dispose()
    if (typeof unregister === 'function') unregister()
    for (const d of disposeRoutes) {
      if (typeof d === 'function') d()
      else d?.dispose?.()
    }
    activeTurns.clear()
    disposePreStep?.()
    disposePhotoFilter?.()
    disposeTurnStopping?.()
    disposeError?.()
    disposeDisposed?.()
    tracker.clearAll()
    lastModelBySession.clear()
  }

  if (typeof ctx.effect === 'function') {
    ctx.effect(() => cleanup, `${PLUGIN_NAME}: cleanup`)
  }

  logInfo(`mounted (core=${config.coreBaseUrl}, character=${config.characterId}, mediaMode=${config.mediaMode}, appendMode=${config.appendMode})`)
  return { config, tracker, coreClient, cleanup }
}
