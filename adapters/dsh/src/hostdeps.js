/**
 * Resolve `@deepseek-ai/schemastery` without a hard import.
 *
 * A plain `import z from '@deepseek-ai/schemastery'` stops the whole plugin from
 * activating when the profile never installed the optional peer. This helper
 * tries the host's own copy first, then the plugin's own dependency, and returns
 * `null` when neither is reachable — the plugin then simply has no Config page.
 */
import { existsSync, readFileSync, readdirSync } from 'node:fs'
import { join, dirname } from 'node:path'
import { homedir } from 'node:os'
import { fileURLToPath, pathToFileURL } from 'node:url'

const SELF = join(dirname(fileURLToPath(import.meta.url)), '..', 'node_modules', '@deepseek-ai')

/** Directories that may hold a host copy of `@deepseek-ai/*`. */
function candidateRoots() {
  const out = []
  const push = (p) => { if (p && !out.includes(p)) out.push(p) }

  push(process.env.DSH_HOST_MODULES)

  // Desktop: <install>/resources/app.asar/dsh/node_modules/@deepseek-ai
  try {
    const exeDir = dirname(process.execPath)
    push(join(exeDir, 'resources', 'app.asar', 'dsh', 'node_modules', '@deepseek-ai'))
    push(join(exeDir, 'resources', 'runtime', 'primary-runtime', 'node_modules', '@deepseek-ai'))
  } catch { /* not an Electron host */ }

  try {
    const dshHome = process.env.DSH_HOME || join(homedir(), '.dsh')
    for (const profile of readdirSync(join(dshHome, 'profiles'))) {
      push(join(dshHome, 'profiles', profile, 'node_modules', '@deepseek-ai'))
    }
  } catch { /* no profiles */ }

  push(SELF)
  return out
}

/** Resolve one package's `exports['.']` entry inside `root`, as a file URL. */
function entryUrlFor(root, name) {
  try {
    const dir = join(root, name)
    const pkgFile = join(dir, 'package.json')
    if (!existsSync(pkgFile)) return null
    const pkg = JSON.parse(readFileSync(pkgFile, 'utf8'))
    const dot = pkg.exports?.['.']
    const rel = typeof dot === 'string' ? dot : (dot?.import || dot?.default || pkg.module || pkg.main)
    if (!rel) return null
    const file = join(dir, String(rel).replace(/^\.\//u, ''))
    return existsSync(file) ? pathToFileURL(file).href : null
  } catch {
    return null
  }
}

/**
 * @param {string} name bare `@deepseek-ai/*` package name
 * @returns {Promise<any | null>}
 */
export async function loadHostPackage(name) {
  for (const root of candidateRoots()) {
    const url = entryUrlFor(root, name)
    if (!url) continue
    try {
      return await import(url)
    } catch { /* try the next root */ }
  }
  try {
    return await import(name)
  } catch {
    return null
  }
}

/** @returns {Promise<any | null>} schemastery `Schema`, or null when unavailable. */
export async function loadSchema() {
  const mod = await loadHostPackage('schemastery')
  return mod?.default ?? mod ?? null
}
