/**
 * @local/dsh-feiyu-virtual-life
 *
 * DSH Cordis plugin entry point for feiyu-virtual-life (V1-002-DSH, Core API v1-r2).
 * Two mount roles share this module: a Host-scope row (`role: 'host'`) serves the
 * browser-facing `/api/tokilife/*` routes, and a preset-scoped row (`role: 'preset'`)
 * injects the life context into its own agents only.
 */
import {
  PLUGIN_NAME,
  mountFeiyuPlugin,
  sanitizeAssistantImageMarkdown,
  sanitizeMessagesForModel,
  shouldAutoFallbackPhoto,
} from './src/plugin.js'
import { loadSchema } from './src/hostdeps.js'

export const name = PLUGIN_NAME
// Cordis 的 inject 只有两种形式：数组（依赖服务、等待可用）或对象（服务名 → 拦截配置）。
// 之前误写成 { optional: ['tools'] } 会被解析为「依赖名为 optional 的服务」，fiber 永远等待，
// 导致挂载本插件的 preset 全部「加载失败」。本插件用运行时守卫检测 ctx.tools（见 plugin.js
// 的 toolMode 判定），因此无需声明依赖。
export const inject = ['tools']

// Config 让插件行有真正的配置页。schemastery 是 optional peer：拿不到时这里保持
// undefined，插件照常加载，只是没有配置页（见 src/hostdeps.js）。
const z = await loadSchema()

export const Config = !z ? undefined : z.object({
  /** both = 路由 + 注入（旧配置兼容）；host = 只提供浏览器端 /api/tokilife/* 路由；preset = 只在所属 Preset 的会话里注入生活状态。 */
  role: z.union(['both', 'preset', 'host']).default('both').description('挂载角色：preset 负责会话内注入，host 负责设置页要用的本机路由，both 是旧配置的兼容行为。'),
  coreBaseUrl: z.string().default('http://127.0.0.1:7866').description('TokiLife 本地相册服务地址（默认 http://127.0.0.1:7866）。'),
  coreConfigPath: z.string().default('').description('可选：相册服务配置文件路径（留空则自动探测本地沙盒或仓内配置）。'),
  tokilifePath: z.string().default('').description('可选：TokiLife Go 程序绝对路径，默认从插件 bin 或开发仓库读取。'),
  settingsPath: z.string().default('').description('可选：Core 和 Studio 共用的本地设置文件。'),
  workDir: z.string().default('').description('可选：Studio 工作目录。'),
  autoStartCore: z.boolean().default(true).description('DSH 启动时是否在后台静默拉起本机相册服务（检测到已有外部服务则直接复用）。'),
  authToken: z.string().default('').role('secret').description('相册服务的 Bearer Token；建议改用 credential 引用或 credentialsFile 指到本地文件。'),
  credentialsFile: z.string().default('').description('可选：本机凭据 JSON（coreBaseUrl / characterId / bearerToken / assetsRoot），用于避免把密钥写进配置。'),
  characterId: z.string().default('active').description('角色 ID，例如 dafeyu。'),
  ownerId: z.string().default('').description('可选：向相册服务断言的主人 ID，留空则不传。'),
  allowMedia: z.boolean().default(true).description('是否允许追加生活照；关闭后只注入文字上下文。'),
  mediaMode: z.union(['same_machine_local', 'host_file', 'remote_ephemeral_url']).default('same_machine_local').description('同机默认优先使用相册链接。DSH Go 远程连接电脑时选 host_file，聊天记录会保存已校验的文件路径。临时签名 URL 默认 120 秒过期。'),
  allowedAssetRoots: z.array(z.string()).default([]).description('同机本地模式必填：允许出图的素材目录，图片必须落在这些目录内，否则会被校验拒绝。'),
  probeMediaUrlBeforeAppend: z.boolean().default(true).description('临时 URL 模式下，追加前先用无鉴权 GET 探活。'),
  evaluateTimeoutMs: z.natural().default(1500).description('每轮状态请求的超时（毫秒）。'),
  deliveryTimeoutMs: z.natural().default(1500).description('投递确认/释放请求的超时（毫秒）。'),
  mediaProbeTimeoutMs: z.natural().default(1000).description('图片探活超时（毫秒）。'),
  appendMode: z.union(['synthetic_step', 'tool_only', 'prompt_hint_only']).default('synthetic_step').description('synthetic_step 回复后自动追加一张；tool_only 只在模型调用工具时附图；prompt_hint_only 只注入文字、永不出图。'),
  injectContext: z.boolean().default(true).description('是否注入生活状态文字上下文。外置生活插件（如 dsh-dafeiyu-life）已经负责人格与状态时关掉它，本插件只提供按需出图。'),
  studioUrl: z.string().default('').description('Studio 工坊地址，本机默认 http://127.0.0.1:7865。'),
})

/**
 * Cordis plugin entry.
 * @param {import('@deepseek-ai/cordis').Context} ctx
 * @param {unknown} config
 */
export function apply(ctx, config) {
  mountFeiyuPlugin(ctx, config)
}

export {
  mountFeiyuPlugin,
  sanitizeAssistantImageMarkdown,
  sanitizeMessagesForModel,
  shouldAutoFallbackPhoto,
}
export {
  CONTRACT_REVISION,
  CONTRACT_SHA256,
  CONTRACT_STATUS,
  CORE_ENDPOINTS,
  CoreHttpClient,
  DEFAULT_CORE_BASE_URL,
  DeliveryStatus,
  MockCoreClient,
  normalizeEvaluateResponse,
  resolveSignedMediaUrl,
} from './src/core-client.js'
export { TurnDeliveryTracker, DeliveryPhase, makeRequestId, makeTurnKey } from './src/delivery-state.js'
export {
  ALLOWED_IMAGE_EXTS,
  formatMarkdownImage,
  isPathInsideRoot,
  resolveRenderableMedia,
  validateLocalMediaPath,
  validateMediaUrl,
} from './src/markdown-media.js'
