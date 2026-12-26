/**
 * @local/dsh-feiyu-virtual-life
 *
 * DSH Cordis plugin entry point.
 * FIX-01A: the default/upgraded composition mounts one host-scope row that
 * serves `/api/tokilife/*` settings routes and mounts the three album tools on
 * each bound session's online Agent context. Legacy `role: 'preset'` rows are
 * accepted for upgrade compatibility but remain inert (no persona/time/life
 * injection, no legacy model tool, no automatic photo entry).
 */
import {
  PLUGIN_NAME,
  mountFeiyuPlugin,
  sanitizeAssistantImageMarkdown,
  sanitizeMessagesForModel,
} from './src/plugin.js'
import { loadSchema } from './src/hostdeps.js'

export const name = PLUGIN_NAME
// Services are resolved lazily via ctx.get(...) inside the host manager, so no
// root-level Cordis service is hard-required at load time.
export const inject = []

// Config 让插件行有真正的配置页。schemastery 是 optional peer：拿不到时这里保持
// undefined，插件照常加载，只是没有配置页（见 src/hostdeps.js）。
const z = await loadSchema()

export const Config = !z ? undefined : z.object({
  /** host = 设置页路由 + 按会话绑定挂载工具；both 与旧配置兼容，按 host 处理；preset 已退役且不生效。 */
  role: z.union(['both', 'preset', 'host']).default('host').description('挂载角色：host 负责设置页路由与按会话绑定挂载相册工具；preset 为旧配置兼容字段但已停用；both 同 host。'),
  coreBaseUrl: z.string().default('http://127.0.0.1:7866').description('TokiLife 本地相册服务地址（默认 http://127.0.0.1:7866）。'),
  coreConfigPath: z.string().default('').description('可选：相册服务配置文件路径（留空则自动探测本地沙盒或仓内配置）。'),
  tokilifePath: z.string().default('').description('可选：TokiLife Go 程序绝对路径，默认从插件 bin 或开发仓库读取。'),
  settingsPath: z.string().default('').description('可选：Core 和 Studio 共用的本地设置文件。'),
  workDir: z.string().default('').description('可选：Studio 工作目录。'),
  autoStartCore: z.boolean().default(true).description('DSH 启动时是否在后台静默拉起本机相册服务（检测到已有外部服务则直接复用）。'),
  authToken: z.string().default('').role('secret').description('相册服务的 Bearer Token；建议改用 credential 引用或 credentialsFile 指到本地文件。'),
  v2HostToken: z.string().default('').role('secret').description('可选：V1.2 宿主适配专用凭据（与 v1 owner 凭据分离），用于相册查询、管理与设置页授权检查；建议通过 credentialsFile 提供。'),
  v2AlbumId: z.string().default('').description('已停用：相册改由「打开相册中心 → 聊天接入」按会话绑定；仅为旧配置兼容保留。'),
  sessionBindingsPath: z.string().default('').description('可选：会话与相册绑定文件路径。留空时与 shareStatePath 同目录保存 session-bindings.json。'),
  shareStatePath: z.string().default('').description('可选：album_share 持久防重账本路径。留空时随 credentialsFile/workDir 或用户 .tokilife 目录保存，跨重启保留 delivery_id 防重记录。'),
  shareMediaDir: z.string().default('').description('可选：album_share 经 R12 取回的原始图片字节落盘目录；留空时位于账本目录下的 share-media。'),
  credentialsFile: z.string().default('').description('可选：本机凭据 JSON（coreBaseUrl / bearerToken / v2HostToken / assetsRoot 等），用于避免把密钥写进配置。'),
  characterId: z.string().default('active').description('旧版 v1 配置兼容字段；新的会话绑定相册工具不依赖它。'),
  ownerId: z.string().default('').description('可选：向相册服务断言的主人 ID，留空则不传。'),
  allowMedia: z.boolean().default(true).description('是否允许 album_share 明确调用后的照片交付与附图；关闭后不追加照片。'),
  mediaMode: z.union(['same_machine_local', 'host_file', 'remote_ephemeral_url']).default('same_machine_local').description('同机默认优先使用相册链接。DSH Go 远程连接电脑时选 host_file，聊天记录会保存已校验的文件路径。临时签名 URL 默认 120 秒过期。'),
  allowedAssetRoots: z.array(z.string()).default([]).description('同机本地模式必填：允许出图的素材目录，图片必须落在这些目录内，否则会被校验拒绝。'),
  probeMediaUrlBeforeAppend: z.boolean().default(true).description('临时 URL 模式下，追加前先用无鉴权 GET 探活。'),
  evaluateTimeoutMs: z.natural().default(1500).description('相册工具与 album_share 请求的超时基准（毫秒）。'),
  deliveryTimeoutMs: z.natural().default(1500).description('旧 v1 投递确认/释放请求的超时兼容字段（毫秒）。'),
  mediaProbeTimeoutMs: z.natural().default(1000).description('图片探活超时兼容字段（毫秒）。'),
  appendMode: z.union(['synthetic_step', 'tool_only', 'prompt_hint_only']).default('synthetic_step').description('album_share 明确调用后的交付方式：synthetic_step 回复后追加以工具返回的照片；prompt_hint_only 不追图。旧自动补图入口已移除。'),
  injectContext: z.boolean().default(false).description('已停用：旧生活状态文字注入入口已移除；仅为旧配置兼容保留字段，不再生效。'),
  studioUrl: z.string().default('').description('Studio 工坊地址，本机默认 http://127.0.0.1:7865。'),
  manageInstallFile: z.string().default('').description('可选：本机管理入口安装授权文件路径（留空时优先查找凭据同目录 manage_install.local.json）。'),
  manageConfigPath: z.string().default('').description('可选：本机管理服务配置文件路径（留空时优先查找凭据同目录 manage_service.local.json）。'),
  manageServiceUrl: z.string().default('').description('可选：本机管理服务地址覆盖项（默认从安装授权或管理服务配置读取）。'),
  manageSpaceId: z.string().default('').description('可选：安装授权的管理空间 ID 覆盖项（默认从安装授权文件读取）。'),
  manageInstanceId: z.string().default('').description('可选：安装授权的 DSH 实例 ID 覆盖项（默认从安装授权文件读取）。'),
  manageInstanceSecret: z.string().default('').role('secret').description('可选：安装授权的实例密钥覆盖项（建议由安装授权文件提供）。'),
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
}
export { SessionBindingStore, BINDING_SCHEMA_VERSION } from './src/session-bindings.js'
export {
  CONTRACT_REVISION,
  CONTRACT_SHA256,
  CONTRACT_STATUS,
  CORE_ENDPOINTS,
  CoreHttpClient,
  DEFAULT_CORE_BASE_URL,
  DeliveryStatus,
  MockCoreClient,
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
export {
  ALBUM_SEARCH_PARAM_KEYS,
  AlbumSearchRefStore,
  buildSearchRequest,
  executeAlbumSearch,
  mapSearchDataToTool,
  resolveTrustedSessionKey,
  selectAuthorizedAlbum,
  validateAlbumSearchArgs,
} from './src/album-search.js'
export {
  ALBUM_SHARE_PARAM_KEYS,
  ShareLedger,
  buildOutcomeEvidence,
  executeAlbumShare,
  outcomeKeyFor,
  recoverAlbumShares,
  sessionRefFor,
  validateAlbumShareArgs,
} from './src/album-share.js'
