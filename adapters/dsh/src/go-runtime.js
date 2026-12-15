import { spawn } from 'node:child_process'
import fs from 'node:fs'
import os from 'node:os'
import { randomBytes } from 'node:crypto'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { setTimeout as delay } from 'node:timers/promises'

const pluginDir = fileURLToPath(new URL('../', import.meta.url))
const repo = path.resolve(pluginDir, '../..')
const inRepo = fs.existsSync(path.join(repo, 'cmd', 'tokilife', 'main.go'))
const binary = process.platform === 'win32' ? 'tokilife.exe' : 'tokilife'
const SAMPLE_MEDIA_RE = /\.(?:png|jpe?g|webp|gif|bmp|avif)$/iu

function containsMedia(dir) {
  let entries
  try { entries = fs.readdirSync(dir, { withFileTypes: true }) } catch { return false }
  for (const entry of entries) {
    if (entry.isDirectory()) {
      if (containsMedia(path.join(dir, entry.name))) return true
    } else if (SAMPLE_MEDIA_RE.test(entry.name)) {
      return true
    }
  }
  return false
}

function manifestHasEntries(file) {
  try {
    const data = JSON.parse(fs.readFileSync(file, 'utf8'))
    return (Array.isArray(data.items) && data.items.length > 0) ||
      (Array.isArray(data.try_on_items) && data.try_on_items.length > 0)
  } catch {
    // Preserve an unreadable or customized manifest instead of overwriting it.
    return true
  }
}

function seedSampleAlbum(assetsRoot, sampleDir) {
  if (containsMedia(assetsRoot)) return
  const manifestPath = path.join(assetsRoot, 'manifest.json')
  if (fs.existsSync(manifestPath) && manifestHasEntries(manifestPath)) return
  if (!fs.existsSync(path.join(sampleDir, 'manifest.json'))) return
  try {
    fs.cpSync(sampleDir, assetsRoot, {
      recursive: true,
      force: true,
      filter: source => path.basename(source) !== '.gitkeep',
    })
  } catch {
    // Core can still start with the empty gallery created below.
  }
}

// A linked development checkout may deploy its binary outside the source tree.
// Never discover executables next to user-selected credentials or asset folders.
function developmentPaths() {
  const file = path.join(repo, 'config/dsh_runtime.local.json')
  if (!inRepo || !fs.existsSync(file)) return {}
  try {
    const data = JSON.parse(fs.readFileSync(file, 'utf8'))
    return data && typeof data === 'object' ? data : {}
  } catch {
    throw new Error('无法读取 config/dsh_runtime.local.json。')
  }
}

export function localEndpoint(raw) {
  try {
    const u = new URL(raw)
    if (u.protocol !== 'http:' || u.username || u.password || u.search || u.hash || u.pathname !== '/') return null
    if (!['127.0.0.1', 'localhost', '[::1]'].includes(u.hostname)) return null
    const host = u.hostname === 'localhost' ? '127.0.0.1' : u.hostname
    return { host, port: u.port || '80' }
  } catch { return null }
}

// Installed copies share one private profile between the Host and Preset.
// Never replace an existing library, token, or explicit server configuration.
export function firstRunConfig(
  raw = {},
  root = path.join(os.homedir(), '.tokilife'),
  sampleDir = path.join(pluginDir, 'assets-sample'),
) {
  if (raw.credentialsFile || raw.coreConfigPath || process.env.TOKILIFE_CONFIG ||
      raw.autoStartCore === false || (raw.authToken && !raw.authToken.startsWith('${credential:')) ||
      (raw.coreBaseUrl && raw.coreBaseUrl !== 'http://127.0.0.1:7866')) return raw
  const assetsRoot = path.join(root, 'assets')
  const credentialsFile = path.join(root, 'credentials.local.json')
  const coreConfigPath = path.join(root, 'core_service.local.json')
  const state = path.join(root, 'state')
  const generatedRoot = path.join(state, 'generated')
  for (const dir of [root, assetsRoot, state, generatedRoot]) fs.mkdirSync(dir, { recursive: true, mode: 0o700 })
  function create(file, data) {
    if (fs.existsSync(file)) return
    try {
      fs.writeFileSync(file, JSON.stringify(data, null, 2) + '\n', { mode: 0o600, flag: 'wx' })
    } catch (err) {
      if (err.code !== 'EEXIST') throw err
    }
  }
  const manifestPath = path.join(assetsRoot, 'manifest.json')
  if (!fs.existsSync(path.join(assetsRoot, 'album_manifest.json'))) {
    seedSampleAlbum(assetsRoot, sampleDir)
    create(manifestPath, { version: '1.0', items: [] })
  }
  create(coreConfigPath, {
    data_dir: './state',
    characters: { dafeyu: { assets_dir: './assets', timezone: 'Asia/Shanghai' } },
    owners: { 'local-owner': { token_env: 'FEIYU_CORE_LOCAL_TOKEN', character_ids: ['dafeyu'], trusted_local_paths: true } },
  })
  create(credentialsFile, {
    bearerToken: randomBytes(32).toString('hex'), mediaSigningKey: randomBytes(32).toString('hex'),
    assetsRoot, generatedRoot,
  })
  if (!raw.settingsPath && !process.env.TOKILIFE_SETTINGS_PATH) {
    create(path.join(state, '.local_settings.json'), { library_paths: { target_assets_dir: assetsRoot } })
  }
  return { ...raw, coreConfigPath, credentialsFile }
}

export function installedConfig(raw) {
  if (inRepo || !fs.existsSync(path.join(pluginDir, 'bin', binary))) return raw
  return firstRunConfig(raw)
}

export function runtimePaths(config) {
  const local = developmentPaths()
  const sibling = config.credentialsFile && path.dirname(path.resolve(config.credentialsFile))
  const tools = path.join(path.dirname(repo), 'AI-Tools')
  const sandbox = path.join(tools, 'tokilife-local-sandbox')
  const first = (...paths) => paths.find(p => p && fs.existsSync(p)) || ''
  const configPath = config.coreConfigPath || process.env.TOKILIFE_CONFIG || first(
    sibling && path.join(sibling, 'core_service.sandbox.json'),
    sibling && path.join(sibling, 'core_service.local.json'),
    inRepo && path.join(sandbox, 'core_service.sandbox.json'),
    inRepo && path.join(repo, 'config/core_service.local.json'),
  )
  const exe = config.tokilifePath || process.env.TOKILIFE_EXE || local.tokilifePath || first(
    path.join(pluginDir, 'bin', binary), inRepo && path.join(repo, binary),
  )
  let dataDir = ''
  if (configPath) {
    try {
      const cfg = JSON.parse(fs.readFileSync(configPath, 'utf8'))
      if (cfg.data_dir) dataDir = path.resolve(path.dirname(configPath), cfg.data_dir)
    } catch { /* Core reports invalid configuration at startup. */ }
  }
  const settings = config.settingsPath || process.env.TOKILIFE_SETTINGS_PATH || local.settingsPath ||
    (dataDir && path.join(dataDir, '.local_settings.json'))
  const work = config.workDir || process.env.TOKILIFE_WORK_DIR || local.workDir ||
    (dataDir && path.join(dataDir, 'studio-out'))
  return { exe, configPath, settings, work }
}

export function createGoRuntime({ config, credentials, token, checkHealth, studioOrigin, logWarn, deps }) {
  const core = localEndpoint(config.coreBaseUrl)
  const studio = localEndpoint(studioOrigin)
  const fetchImpl = deps.fetchImpl ?? fetch
  const spawnImpl = deps.spawnImpl ?? spawn
  const children = new Map()
  let disposed = false
  let startingCore, startingStudio

  async function probeStudio() {
    try {
      const res = await fetchImpl(studioOrigin + '/api/settings', {
        signal: AbortSignal.timeout(1200), redirect: 'error',
      })
      await res.body?.cancel()
      return { reachable: true, ok: res.ok }
    } catch { return { reachable: false, ok: false } }
  }

  function stop(child) {
    if (!children.delete(child)) return
    if (!child.stdin) return child.kill()
    child.stdin.end()
    const timer = setTimeout(() => {
      if (child.exitCode == null && !child.signalCode) child.kill()
    }, 12000)
    timer.unref()
    child.once('exit', () => clearTimeout(timer))
  }

  function launch(mode) {
    const { exe, configPath, settings, work } = runtimePaths(config)
    if (!exe || !path.isAbsolute(exe) || !fs.existsSync(exe)) throw new Error('未找到 TokiLife Go 程序，请检查插件 bin 目录或 tokilifePath。')
    if (mode !== 'studio' && (!configPath || !fs.existsSync(configPath))) throw new Error('未找到相册服务配置，请检查 coreConfigPath。')
    const args = [mode, '--watch-stdin', '--host', (mode === 'studio' ? studio : core).host]
    const env = { ...process.env }
    const noProxy = [env.NO_PROXY, env.no_proxy, 'localhost,127.0.0.1,::1,ark.cn-beijing.volces.com,api.minimax.chat'].filter(Boolean).join(',')
    env.NO_PROXY = env.no_proxy = noProxy
    if (mode !== 'studio') {
      args.push('--config', path.resolve(configPath), mode === 'serve' ? '--core-port' : '--port', core.port)
      const signingKey = credentials()?.data?.mediaSigningKey
      const bearer = token()
      if (bearer) env.FEIYU_CORE_LOCAL_TOKEN = bearer
      if (signingKey) env.FEIYU_CORE_MEDIA_SIGNING_KEY = signingKey
    }
    if (mode !== 'core') {
      args.push(mode === 'serve' ? '--studio-port' : '--port', studio.port)
      if (work) args.push('--work-dir', path.resolve(work))
    }
    if (settings) args.push('--settings', path.resolve(settings))
    const child = spawnImpl(exe, args, {
      cwd: path.dirname(exe), detached: false, windowsHide: true,
      stdio: ['pipe', 'ignore', 'pipe'], env,
    })
    const entry = { mode, failure: '' }
    children.set(child, entry)
    // Do not expose command lines, keys, file contents or raw stderr via web routes.
    child.stderr?.on('data', data => {
      const line = data.toString()
      if (/access is denied|permission denied|拒绝访问/i.test(line)) entry.failure = '服务没有写入权限，请检查状态目录和工作目录。'
      else if (/active writer|address already in use|Only one usage/i.test(line)) entry.failure = '服务端口或状态目录已被占用。'
      else if (/load config|init server|signing key/i.test(line)) entry.failure = '请检查服务配置、身份凭据和媒体签名密钥。'
    })
    child.stdin?.on('error', () => {}) // EOF during early process exit
    child.on('error', err => {
      entry.failure = '无法启动 Go 服务：' + (err.code || 'spawn error')
      children.delete(child)
    })
    child.on('exit', code => {
      if (children.delete(child) && !disposed) logWarn(entry.failure || 'Go 服务已退出，退出码 ' + code)
    })
    return { child, entry }
  }

  const owns = kind => [...children.values()].some(x => x.mode === 'serve' || x.mode === kind)
  async function start(mode) {
    if (disposed) throw new Error('插件已卸载。')
    const { child, entry } = launch(mode)
    const deadline = Date.now() + (deps.coreStartTimeoutMs ?? 12000)
    while (!disposed && children.has(child) && Date.now() < deadline) {
      await delay(deps.corePollIntervalMs ?? 200)
      if (!children.has(child)) break
      const health = mode === 'studio' ? null : await checkHealth()
      const ui = mode === 'core' ? null : await probeStudio()
      if (!children.has(child)) break
      if ((!health || health.authorized) && (!ui || ui.ok)) return health
      if (health?.status === 401) {
        entry.failure = 'Core 身份验证失败，请检查相册凭据。'
        break
      }
    }
    stop(child)
    throw new Error(entry.failure || 'Go 服务未就绪，请检查版本、端口和本地配置。')
  }

  async function ensureCore() {
    const health = await checkHealth()
    if (health.reachable) return { health, started: false }
    if (!core) throw new Error('仅支持自动启动本机 HTTP 相册服务。')
    if (owns('core')) throw new Error('托管相册暂时无响应。')
    const combined = studio && studio.host === core.host && studio.port !== core.port &&
      !owns('studio') && !(await probeStudio()).reachable
    return { health: await start(combined ? 'serve' : 'core'), started: true }
  }

  async function ensureStudio() {
    if (startingCore) await startingCore.catch(() => {})
    const initial = await probeStudio()
    if (initial.ok) return false
    if (!studio || !core || initial.reachable || studio.port === core.port || owns('studio')) {
      throw new Error('Studio 地址不可用，请检查本机地址和端口。')
    }
    await start('studio')
    return true
  }

  return {
    ensureCore: () => startingCore ??= ensureCore().finally(() => { startingCore = null }),
    ensureStudio: () => startingStudio ??= ensureStudio().finally(() => { startingStudio = null }),
    owns,
    dispose() {
      disposed = true
      for (const child of children.keys()) stop(child)
    },
  }
}
