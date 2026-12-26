import http from 'node:http'
import { Readable } from 'node:stream'

const LOOPBACK_HOSTS = new Set(['127.0.0.1', 'localhost', '::1', '[::1]'])
const NULL_BODY_STATUSES = new Set([101, 103, 204, 205, 304])
const REDIRECT_STATUSES = new Set([301, 302, 303, 307, 308])
const MAX_REDIRECTS = 5
const DEFAULT_NO_PROXY_HOSTS = [
  'localhost',
  '127.0.0.1',
  '::1',
  'ark.cn-beijing.volces.com',
  'api.minimax.chat',
]

export function isLoopbackUrl(input) {
  try {
    const u = input instanceof URL ? input : new URL(String(input))
    if (u.protocol !== 'http:') return false
    return LOOPBACK_HOSTS.has((u.hostname || '').toLowerCase())
  } catch {
    return false
  }
}

export function buildCompactNoProxy(env = {}) {
  const seen = new Set()
  const items = []
  const addRaw = (raw) => {
    if (typeof raw !== 'string') return
    for (const part of raw.split(',')) {
      const cleaned = part.trim()
      if (!cleaned) continue
      const key = cleaned.toLowerCase()
      if (seen.has(key)) continue
      seen.add(key)
      items.push(cleaned)
    }
  }
  addRaw(env.NO_PROXY)
  addRaw(env.no_proxy)
  for (const host of DEFAULT_NO_PROXY_HOSTS) addRaw(host)
  return items.join(',')
}

function normalizeHeaders(input) {
  const out = {}
  if (!input) return out
  if (typeof Headers !== 'undefined' && input instanceof Headers) {
    for (const [k, v] of input.entries()) out[k.toLowerCase()] = v
    return out
  }
  if (Array.isArray(input)) {
    for (const pair of input) {
      if (Array.isArray(pair) && pair.length >= 2) {
        out[String(pair[0]).toLowerCase()] = String(pair[1])
      }
    }
    return out
  }
  if (typeof input === 'object') {
    for (const [k, v] of Object.entries(input)) {
      if (v === undefined || v === null) continue
      out[k.toLowerCase()] = Array.isArray(v) ? v.join(', ') : String(v)
    }
  }
  return out
}

function normalizeBody(body, headers) {
  if (body === undefined || body === null) return null
  if (typeof body === 'string') return Buffer.from(body, 'utf8')
  if (Buffer.isBuffer(body)) return body
  if (body instanceof Uint8Array) return Buffer.from(body.buffer, body.byteOffset, body.byteLength)
  if (body instanceof ArrayBuffer) return Buffer.from(body)
  if (body instanceof URLSearchParams) {
    if (!headers['content-type']) headers['content-type'] = 'application/x-www-form-urlencoded;charset=UTF-8'
    return Buffer.from(body.toString(), 'utf8')
  }
  return Buffer.from(String(body), 'utf8')
}

function makeAbortError(signal) {
  if (signal && signal.reason !== undefined) return signal.reason
  if (typeof DOMException === 'function') {
    return new DOMException('The operation was aborted.', 'AbortError')
  }
  const err = new Error('The operation was aborted.')
  err.name = 'AbortError'
  return err
}

function responseHeadersFromNode(rawHeaders) {
  const h = new Headers()
  if (!rawHeaders || typeof rawHeaders !== 'object') return h
  for (const [key, value] of Object.entries(rawHeaders)) {
    if (value === undefined) continue
    if (Array.isArray(value)) {
      for (const v of value) h.append(key, String(v))
    } else {
      h.set(key, String(value))
    }
  }
  return h
}

function loopbackRequestOnce(url, init = {}) {
  const method = String(init.method || 'GET').toUpperCase()
  const headers = normalizeHeaders(init.headers)
  const bodyBuf = normalizeBody(init.body, headers)
  const signal = init.signal
  if (signal?.aborted) {
    return Promise.reject(makeAbortError(signal))
  }
  if (bodyBuf !== null && headers['content-length'] === undefined && headers['transfer-encoding'] === undefined) {
    headers['content-length'] = String(bodyBuf.byteLength)
  }
  const hostname = url.hostname.startsWith('[') && url.hostname.endsWith(']')
    ? url.hostname.slice(1, -1)
    : url.hostname
  const port = url.port ? Number(url.port) : 80
  const reqPath = `${url.pathname || '/'}${url.search || ''}`

  return new Promise((resolve, reject) => {
    let settled = false
    let req = null
    const cleanupAbort = () => {
      if (signal) signal.removeEventListener('abort', onAbort)
    }
    const fail = (err) => {
      if (settled) return
      settled = true
      cleanupAbort()
      reject(err)
    }
    const onAbort = () => {
      const err = makeAbortError(signal)
      try { req?.destroy(err) } catch {}
      fail(err)
    }
    if (signal) signal.addEventListener('abort', onAbort, { once: true })

    req = http.request({
      protocol: 'http:',
      hostname,
      port,
      method,
      path: reqPath,
      headers,
      agent: false,
    }, (res) => {
      if (settled) {
        res.resume()
        return
      }
      settled = true
      const status = res.statusCode || 200
      const statusText = res.statusMessage || ''
      const resHeaders = responseHeadersFromNode(res.headers)
      res.on('error', () => {})
      res.once('end', cleanupAbort)
      res.once('close', cleanupAbort)
      if (NULL_BODY_STATUSES.has(status) || method === 'HEAD') {
        res.resume()
        cleanupAbort()
        resolve(new Response(null, { status, statusText, headers: resHeaders }))
        return
      }
      const webBody = Readable.toWeb(res)
      resolve(new Response(webBody, { status, statusText, headers: resHeaders }))
    })

    req.on('error', fail)
    if (bodyBuf !== null) req.write(bodyBuf)
    req.end()
  })
}

/**
 * Direct loopback HTTP transport that bypasses Node 24's NODE_USE_ENV_PROXY /
 * HTTP_PROXY / HTTPS_PROXY interception for 127.0.0.1, localhost, and ::1.
 * Non-loopback or non-HTTP requests delegate to globalThis.fetch.
 */
export async function localFetch(input, init = {}) {
  if (!isLoopbackUrl(input)) {
    return globalThis.fetch(input, init)
  }
  const redirectMode = init?.redirect || 'follow'
  let currentUrl = input instanceof URL ? input : new URL(String(input))
  let currentInit = init

  for (let hop = 0; hop <= MAX_REDIRECTS; hop += 1) {
    const res = await loopbackRequestOnce(currentUrl, currentInit)
    if (!REDIRECT_STATUSES.has(res.status)) return res
    const location = res.headers.get('location')
    if (!location) return res
    if (redirectMode === 'manual') return res
    if (redirectMode === 'error') {
      await res.body?.cancel?.().catch(() => {})
      throw new TypeError(`Redirect is not allowed: ${currentUrl.href}`)
    }
    await res.body?.cancel?.().catch(() => {})
    if (hop === MAX_REDIRECTS) {
      throw new TypeError(`Too many redirects: ${currentUrl.href}`)
    }
    const nextUrl = new URL(location, currentUrl)
    const nextMethod = res.status === 303 || ((res.status === 301 || res.status === 302) && String(currentInit?.method || 'GET').toUpperCase() === 'POST')
      ? 'GET'
      : (currentInit?.method || 'GET')
    const nextInit = {
      ...currentInit,
      method: nextMethod,
      ...(nextMethod === 'GET' ? { body: undefined } : {}),
    }
    if (!isLoopbackUrl(nextUrl)) {
      return globalThis.fetch(nextUrl, nextInit)
    }
    currentUrl = nextUrl
    currentInit = nextInit
  }
  throw new TypeError(`Too many redirects: ${currentUrl.href}`)
}
