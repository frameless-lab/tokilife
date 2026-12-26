import { spawn } from 'node:child_process'
import fs from 'node:fs'
import os from 'node:os'
import { randomBytes } from 'node:crypto'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { setTimeout as delay } from 'node:timers/promises'
import { buildCompactNoProxy, localFetch } from './local-fetch.js'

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
    v2_generation: {
      seedream_default: {
        base_url: 'https://ark.cn-beijing.volces.com/api/v3/images/generations',
        model: 'doubao-seedream-5-5-261028',
        api_key_env: 'ARK_API_KEY',
        unit_price_units: 2300,
        timeout_seconds: 90,
      },
    },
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
  const exe = config.tokilifePath || process.env.TOKILIFE_EXE || local.tokilifePath || (inRepo
    ? first(path.join(repo, binary), path.join(pluginDir, 'bin', binary))
    : first(path.join(pluginDir, 'bin', binary))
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

// The DSH plugin only holds host credentials and entry-handoff installation
// identity. Management bearer credentials are never read or injected here:
// the Core manages its own management auth assembly and the independent manage
// service loads its own credential file.

function stripManagerEnv(env) {
  for (const key of Object.keys(env)) {
    if (key.startsWith('FEIYU_V2_MANAGER_') || key.startsWith('TOKILIFE_V2_MANAGER_')) {
      delete env[key]
    }
  }
}

export function needsLocalBootstrap(config, paths) {
  if (!config || config.autoBootstrapLocal === false) return false
  const core = localEndpoint(config.coreBaseUrl)
  if (!core) return false
  const manageUrl = typeof config.manage?.serviceUrl === 'string' ? config.manage.serviceUrl.replace(/\/+$/u, '') : ''
  if (manageUrl && !localEndpoint(manageUrl)) return false
  const credsPath = config.credentialsFile || ''
  if (!credsPath || !fs.existsSync(credsPath)) return false
  const credsDir = path.dirname(path.resolve(credsPath))
  // Only auto-bootstrap when core_service.local.json is explicitly configured
  // or sits next to credentialsFile; never touch unrelated repo/sandbox configs.
  const explicitCoreCfg = config.coreConfigPath || ''
  const siblingCoreCfg = path.join(credsDir, 'core_service.local.json')
  const configPath = explicitCoreCfg && fs.existsSync(explicitCoreCfg)
    ? explicitCoreCfg
    : (fs.existsSync(siblingCoreCfg) ? siblingCoreCfg : '')
  if (!configPath) return false
  const cfgDir = path.dirname(path.resolve(configPath))
  const manageCfgPath = config.manage?.configPath || path.join(cfgDir, 'manage_service.local.json')
  const manageDir = path.dirname(path.resolve(manageCfgPath))
  const installsPath = path.join(manageDir, 'manage_installations.json')
  const pluginInstallPath = config.manage?.installFile || path.join(credsDir, 'manage_install.local.json')
  const managerFilePath = path.join(cfgDir, 'v2_manager.local.json')

  let coreCfg = null
  try {
    coreCfg = JSON.parse(fs.readFileSync(configPath, 'utf8').replace(/^\uFEFF/u, ''))
  } catch {
    // Corrupt JSON: let bootstrap-local run and fail-closed with a clear diagnostic.
    return true
  }
  const hasCoreLayout = Boolean(
    coreCfg && typeof coreCfg === 'object' &&
    typeof coreCfg.data_dir === 'string' && coreCfg.data_dir.trim() &&
    coreCfg.characters && typeof coreCfg.characters === 'object' && Object.keys(coreCfg.characters).length > 0 &&
    coreCfg.owners && typeof coreCfg.owners === 'object' && Object.keys(coreCfg.owners).length > 0
  )
  if (!hasCoreLayout) return false

  const hasManagers = Boolean(coreCfg.v2_managers && typeof coreCfg.v2_managers === 'object' && Object.keys(coreCfg.v2_managers).length > 0)
  const hasHosts = Boolean(coreCfg.v2_hosts && typeof coreCfg.v2_hosts === 'object' && Object.keys(coreCfg.v2_hosts).length > 0)
  const hasManageFiles = fs.existsSync(managerFilePath) && fs.existsSync(manageCfgPath) && fs.existsSync(installsPath) && fs.existsSync(pluginInstallPath)

  // Only skip when an explicit non-default custom space already has both
  // v2_managers and all manage files assembled (so default local-space
  // bootstrap never overwrites a custom space deployment). On local-space,
  // missing v2_hosts / v2HostToken / v2HostSubject MUST still trigger bootstrap.
  if (hasManagers && hasManageFiles && config.manage?.spaceId && config.manage.spaceId !== 'local-space') {
    return false
  }

  // Check existence of v2_manager.local.json without ever reading its contents.
  if (!hasManageFiles || !hasManagers || !hasHosts) return true

  try {
    const creds = JSON.parse(fs.readFileSync(credsPath, 'utf8').replace(/^\uFEFF/u, ''))
    const hasV2HostToken = typeof creds?.v2HostToken === 'string' && creds.v2HostToken.trim().length > 0
    const hasV2HostSubject = typeof creds?.v2HostSubject === 'string' && creds.v2HostSubject.trim().length > 0
    if (!hasV2HostToken || !hasV2HostSubject) return true
  } catch {
    return true
  }
  return false
}

export function createGoRuntime({ config, credentials, token, checkHealth, studioOrigin, logWarn, onBootstrapped, deps }) {
  const core = localEndpoint(config.coreBaseUrl)
  const studio = localEndpoint(studioOrigin)
  const manageUrl = typeof config.manage?.serviceUrl === 'string' ? config.manage.serviceUrl.replace(/\/+$/u, '') : ''
  const manageConfigPath = typeof config.manage?.configPath === 'string' ? config.manage.configPath : ''
  const fetchImpl = deps.fetchImpl ?? localFetch
  const spawnImpl = deps.spawnImpl ?? spawn
  const children = new Map()
  let disposed = false
  let startingCore, startingStudio, startingManage, bootstrapping

  function runBootstrapLocal() {
    if (disposed) return Promise.resolve({ skipped: true, reason: 'disposed' })
    const paths = runtimePaths(config)
    if (!needsLocalBootstrap(config, paths)) {
      return Promise.resolve({ skipped: true, status: 'already_ready' })
    }
    const { exe, configPath } = paths
    if (!exe || !path.isAbsolute(exe) || !fs.existsSync(exe)) {
      return Promise.reject(new Error('未找到 TokiLife Go 程序，请检查插件 bin 目录或 tokilifePath。'))
    }
    const credsPath = path.resolve(config.credentialsFile)
    const cfgDir = path.dirname(path.resolve(configPath))
    const credsDir = path.dirname(credsPath)
    const args = [
      'bootstrap-local',
      '--config', path.resolve(configPath),
      '--credentials', credsPath,
      '--core', `http://${core.host}:${core.port}`,
      '--manage-config', config.manage?.configPath ? path.resolve(config.manage.configPath) : path.join(cfgDir, 'manage_service.local.json'),
      '--plugin-install', config.manage?.installFile ? path.resolve(config.manage.installFile) : path.join(credsDir, 'manage_install.local.json'),
    ]
    const activeManageUrl = typeof config.manage?.serviceUrl === 'string' ? config.manage.serviceUrl.replace(/\/+$/u, '') : ''
    const parsedManage = activeManageUrl ? localEndpoint(activeManageUrl) : null
    if (parsedManage) {
      args.push('--listen', `${parsedManage.host}:${parsedManage.port}`)
    }
    const env = { ...process.env }
    stripManagerEnv(env)
    const noProxy = buildCompactNoProxy(env)
    env.NO_PROXY = env.no_proxy = noProxy
    return new Promise((resolve, reject) => {
      let stdout = ''
      let stderr = ''
      const child = spawnImpl(exe, args, {
        cwd: path.dirname(exe), detached: false, windowsHide: true,
        stdio: ['ignore', 'pipe', 'pipe'], env,
      })
      const timer = setTimeout(() => {
        try { child.kill() } catch {}
        reject(new Error('同机自愈引导超时，请检查本机配置与权限。'))
      }, deps.bootstrapTimeoutMs ?? 10000)
      timer.unref?.()
      child.stdout?.on('data', chunk => { stdout += chunk.toString() })
      child.stderr?.on('data', chunk => { stderr += chunk.toString() })
      child.on('error', err => {
        clearTimeout(timer)
        reject(new Error('无法执行同机自愈引导：' + (err.code || 'spawn error')))
      })
      child.on('exit', code => {
        clearTimeout(timer)
        if (code !== 0) {
          const hint = /conflict|invalid|revoked/i.test(stderr)
            ? '本机配置存在冲突或已损坏，已停止自动引导以保护原文件（请检查 .pre-v12.bak 备份）。'
            : '同机自愈引导失败，请检查本机配置与权限。'
          reject(new Error(hint))
          return
        }
        let summary = { status: 'bootstrapped', bootstrapped_items: [] }
        try {
          const parsed = JSON.parse(stdout.trim())
          if (parsed && typeof parsed === 'object') summary = parsed
        } catch {}
        if (typeof onBootstrapped === 'function') {
          try { onBootstrapped(summary) } catch {}
        }
        resolve(summary)
      })
    })
  }

  const ensureBootstrapLocal = () => {
    if (!bootstrapping) {
      bootstrapping = runBootstrapLocal().finally(() => { bootstrapping = null })
    }
    return bootstrapping
  }

  async function probeStudio() {
    try {
      const res = await fetchImpl(studioOrigin + '/api/settings', {
        signal: AbortSignal.timeout(1200), redirect: 'error',
      })
      await res.body?.cancel()
      return { reachable: true, ok: res.ok }
    } catch { return { reachable: false, ok: false } }
  }

  async function probeManage() {
    const activeUrl = (typeof config.manage?.serviceUrl === 'string' ? config.manage.serviceUrl.replace(/\/+$/u, '') : '') || manageUrl
    if (!activeUrl) return false
    try {
      const res = await fetchImpl(activeUrl + '/manage/healthz', {
        signal: AbortSignal.timeout(1200), redirect: 'error',
      })
      await res.body?.cancel()
      return res.ok === true
    } catch { return false }
  }

  function stop(child) {
    const entry = children.get(child)
    if (!entry || entry.stopping) return
    entry.stopping = true
    if (child.exitCode != null || child.signalCode) {
      children.delete(child)
      return
    }
    if (!child.stdin) {
      try { child.kill() } catch {}
      return
    }
    try { child.stdin.end() } catch {}
    const timer = setTimeout(() => {
      if (child.exitCode == null && !child.signalCode) {
        try { child.kill() } catch {}
      }
    }, deps.stopKillTimeoutMs ?? 12000)
    timer.unref?.()
    const clear = () => clearTimeout(timer)
    if (typeof child.once === 'function') {
      child.once('exit', clear)
      child.once('error', clear)
    }
  }

  function launch(mode) {
    const { exe, configPath, settings, work } = runtimePaths(config)
    if (!exe || !path.isAbsolute(exe) || !fs.existsSync(exe)) throw new Error('未找到 TokiLife Go 程序，请检查插件 bin 目录或 tokilifePath。')
    const env = { ...process.env }
    stripManagerEnv(env)
    const noProxy = buildCompactNoProxy(env)
    env.NO_PROXY = env.no_proxy = noProxy
    let args
    if (mode === 'manage') {
      const effectiveManageConfig = (typeof config.manage?.configPath === 'string' && config.manage.configPath) || manageConfigPath
      if (!effectiveManageConfig || !fs.existsSync(effectiveManageConfig)) {
        throw new Error('未找到本机管理服务配置，请核对安装授权。')
      }
      args = ['manage', '--watch-stdin', '--config', path.resolve(effectiveManageConfig)]
      // The management service loads its own manager credential file. Never
      // inject core owner/host/manager credentials into this child process.
      delete env.FEIYU_CORE_LOCAL_TOKEN
      delete env.FEIYU_CORE_MEDIA_SIGNING_KEY
      delete env.FEIYU_V2_HOST_LOCAL_TOKEN
      delete env.FEIYU_V2_HOST_LOCAL_SUBJECT
    } else {
      if (!configPath || !fs.existsSync(configPath)) throw new Error('未找到相册服务配置，请检查 coreConfigPath。')
      args = [mode, '--watch-stdin', '--host', (mode === 'studio' ? studio : core).host]
      if (mode !== 'studio') {
        args.push('--config', path.resolve(configPath), mode === 'serve' ? '--core-port' : '--port', core.port)
        const credsData = credentials()?.data || {}
        const signingKey = credsData.mediaSigningKey
        const bearer = token()
        if (bearer) env.FEIYU_CORE_LOCAL_TOKEN = bearer
        if (signingKey) env.FEIYU_CORE_MEDIA_SIGNING_KEY = signingKey
        const v2HostToken = typeof credsData.v2HostToken === 'string' && credsData.v2HostToken.trim()
          ? credsData.v2HostToken.trim()
          : (typeof config.v2HostToken === 'string' ? config.v2HostToken.trim() : '')
        const v2HostSubject = typeof credsData.v2HostSubject === 'string' && credsData.v2HostSubject.trim()
          ? credsData.v2HostSubject.trim()
          : (env.FEIYU_V2_HOST_LOCAL_SUBJECT || '')
        if (v2HostToken) env.FEIYU_V2_HOST_LOCAL_TOKEN = v2HostToken
        if (v2HostSubject) env.FEIYU_V2_HOST_LOCAL_SUBJECT = v2HostSubject
      }
      if (mode !== 'core') {
        args.push(mode === 'serve' ? '--studio-port' : '--port', studio.port)
        if (work) args.push('--work-dir', path.resolve(work))
      }
      if (settings) args.push('--settings', path.resolve(settings))
    }
    const child = spawnImpl(exe, args, {
      cwd: path.dirname(exe), detached: false, windowsHide: true,
      stdio: ['pipe', 'ignore', 'pipe'], env,
    })
    const entry = { mode, failure: '', stopping: false }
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
      const removed = children.get(child)
      children.delete(child)
      if (removed && !removed.stopping && !disposed) logWarn(entry.failure || 'Go 服务已退出，退出码 ' + code)
    })
    child.on('close', () => {
      children.delete(child)
    })
    return { child, entry }
  }

  // 'serve' is a combined Core + Studio process only; it never owns the
  // independent management service child.
  const owns = kind => [...children.values()].some(x => !x.stopping && (x.mode === kind || (x.mode === 'serve' && kind !== 'manage')))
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
    if (needsLocalBootstrap(config, runtimePaths(config))) {
      await ensureBootstrapLocal()
    }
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

  async function ensureManage() {
    if (disposed) throw new Error('插件已卸载。')
    if (needsLocalBootstrap(config, runtimePaths(config))) {
      await ensureBootstrapLocal()
    }
    const effectiveManageUrl = (typeof config.manage?.serviceUrl === 'string' ? config.manage.serviceUrl.replace(/\/+$/u, '') : '') || manageUrl
    const effectiveManageConfig = (typeof config.manage?.configPath === 'string' ? config.manage.configPath : '') || manageConfigPath
    if (await probeManage()) return { started: false }
    if (!effectiveManageUrl || !localEndpoint(effectiveManageUrl)) throw new Error('本机管理服务地址不可用，请核对安装授权。')
    if (!effectiveManageConfig || !fs.existsSync(effectiveManageConfig)) throw new Error('未找到本机管理服务配置，请核对安装授权。')
    if (owns('manage')) throw new Error('本机管理服务暂时无响应。')
    const { child, entry } = launch('manage')
    const deadline = Date.now() + (deps.coreStartTimeoutMs ?? 12000)
    while (!disposed && children.has(child) && Date.now() < deadline) {
      await delay(deps.corePollIntervalMs ?? 200)
      if (!children.has(child)) break
      if (await probeManage()) return { started: true }
    }
    stop(child)
    throw new Error(entry.failure || '本机管理服务未就绪，请核对安装授权与端口。')
  }

  return {
    ensureBootstrapLocal,
    ensureCore: () => startingCore ??= ensureCore().finally(() => { startingCore = null }),
    ensureStudio: () => startingStudio ??= ensureStudio().finally(() => { startingStudio = null }),
    ensureManage: () => startingManage ??= ensureManage().finally(() => { startingManage = null }),
    owns,
    probeManage,
    async stopOwned() {
      const running = [...children.keys()]
      for (const child of running) stop(child)
      const pollMs = deps.stopOwnedPollMs ?? 50
      const deadline = Date.now() + (deps.stopOwnedTimeoutMs ?? 5000)
      while (children.size > 0 && Date.now() < deadline) {
        for (const child of [...children.keys()]) {
          if (child.exitCode != null || child.signalCode) children.delete(child)
        }
        if (children.size === 0) break
        await delay(pollMs)
      }
      if (children.size > 0) {
        for (const child of [...children.keys()]) {
          if (child.exitCode == null && !child.signalCode) {
            try { child.kill() } catch {}
          } else {
            children.delete(child)
          }
        }
        const killDeadline = Date.now() + (deps.stopOwnedForceWaitMs ?? 1500)
        while (children.size > 0 && Date.now() < killDeadline) {
          for (const child of [...children.keys()]) {
            if (child.exitCode != null || child.signalCode) children.delete(child)
          }
          if (children.size === 0) break
          await delay(pollMs)
        }
        for (const child of [...children.keys()]) {
          children.delete(child)
        }
      }
    },
    dispose() {
      disposed = true
      for (const child of [...children.keys()]) stop(child)
    },
  }
}
