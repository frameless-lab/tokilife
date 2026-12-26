// FIX-01A test harness: real adapter mounted as a host-scope manager with a
// stand-in DSH host. Each Agent gets its own ctx.tools.register layer, and
// sessions are bound on demand to the album authorized for the requested
// character (resolved from the isolated test Core's /v2/me). This keeps the
// existing slice-5 channel tests exercising the real plugin paths while the
// production plugin only mounts tools on bound Agents.
import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'

// Mirror of real @deepseek-ai/dsh-system-prompt SECTION_ORDERS so offline tests
// validate tool.guidance against the same PromptSectionOrderName contract used
// by @deepseek-ai/dsh-tools -> systemPrompt.getSectionOrder(guidance.order).
export const DSH_SECTION_ORDERS = Object.freeze({
  HARNESS_IDENTITY: -1000,
  DEPLOYMENT_PERSONA_PREFIX: 0,
  PLAN_POLICY: 500,
  TEAM_POLICY: 600,
  PTC_ONLY: 800,
  FILE_REFERENCE: 900,
  TOOL_BASH: 1000,
  TOOL_PWSH: 1010,
  TOOL_READ: 1100,
  TOOL_WRITE: 1200,
  TOOL_EDIT: 1300,
  TOOL_APPLY_PATCH: 1350,
  TOOL_GLOB: 1400,
  TOOL_GREP: 1500,
  TOOL_JOBS: 1600,
  TOOL_PTY: 1700,
  TOOL_PTY_PANEL: 1710,
  TOOL_WEB_SEARCH: 2000,
  TOOL_WEB_FETCH: 2100,
  TOOL_LSP: 2200,
  TOOL_SESSION_QUERY: 2300,
  TOOL_GOAL: 2400,
  TOOL_SCHEDULE: 2500,
  TOOL_WORKFLOW: 2600,
  TOOL_RALPH: 2700,
  TOOL_SUBAGENT: 2800,
  TOOL_REPORT: 2900,
  TOOL_COMPUTER_USE: 3000,
  MCP_SERVERS: 3100,
  TOOLS_SDK: 5000,
  DELIVERABLE_FILE_REFERENCES: 9000,
  STRUCTURED_OUTPUT: 9900,
  HARNESS_SOURCE: 10000,
  WEB_SURFACE: 10100,
  DEPLOYMENT_PERSONA_SUFFIX: 10200,
})

/**
 * Validate tool.guidance against the real DSH SDK contract
 * (@deepseek-ai/dsh-tools ToolsService.register + @deepseek-ai/dsh-system-prompt SystemPrompt.section).
 * @param {any} spec
 * @returns {{ section: string, order: number } | null}
 */
export function assertValidDshToolGuidance(spec) {
  const guidance = spec?.guidance
  if (guidance === undefined) return null
  const fallbackSection = `tool:${spec?.name || ''}`
  if (!guidance || typeof guidance !== 'object' || Array.isArray(guidance)) {
    throw new TypeError(`prompt section "${fallbackSection}" order must be a finite number (guidance must be a ToolGuidance object)`)
  }
  const section = guidance.section ?? fallbackSection
  if (typeof section !== 'string' || section.trim().length === 0) {
    throw new TypeError(`prompt section "${fallbackSection}" name must be a non-empty string`)
  }
  const resolvedOrder = typeof guidance.order === 'string' && Object.hasOwn(DSH_SECTION_ORDERS, guidance.order)
    ? DSH_SECTION_ORDERS[guidance.order]
    : undefined
  if (!Number.isFinite(resolvedOrder)) {
    throw new TypeError(`prompt section "${section}" order must be a finite number`)
  }
  if (typeof guidance.text !== 'string' && typeof guidance.text !== 'function') {
    throw new TypeError(`prompt section "${section}" text must be a string or function`)
  }
  if (typeof guidance.text === 'string' && guidance.text.trim().length === 0) {
    throw new TypeError(`prompt section "${section}" text must be non-empty`)
  }
  if (guidance.retirement !== undefined && (typeof guidance.retirement !== 'string' || guidance.retirement.trim().length === 0)) {
    throw new TypeError(`retirement for prompt section "${section}" requires nonempty literal text`)
  }
  return { section, order: resolvedOrder }
}

export function createHostMock(logs = []) {
  const listeners = new Map()
  const specs = new Map()
  const disposers = []
  const agents = new Map()
  const ctx = {
    logger: { info() {}, warn(msg) { logs.push(String(msg)) } },
    on(event, handler) {
      const list = listeners.get(event) || []
      list.push(handler)
      listeners.set(event, list)
      return () => {
        const arr = listeners.get(event) || []
        const idx = arr.indexOf(handler)
        if (idx >= 0) arr.splice(idx, 1)
      }
    },
    effect(fn) {
      const d = fn()
      if (typeof d === 'function') disposers.push(d)
    },
    get(name) {
      if (name === 'agents') {
        return {
          get(id) { return agents.get(id) || null },
          list() { return [...agents.values()] },
        }
      }
      if (name === 'webServer') return { register() { return () => {} } }
      return undefined
    },
    webServer: { register() { return () => {} } },
  }
  return { ctx, listeners, specs, logs, disposers, agents }
}

export function createHarnessConfig(shareStatePath) {
  const dir = shareStatePath ? path.dirname(shareStatePath) : os.tmpdir()
  const sessionBindingsPath = shareStatePath
    ? `${shareStatePath}.session-bindings.json`
    : path.join(dir, `session-bindings-${process.pid}-${Date.now()}-${Math.random().toString(36).slice(2)}.json`)
  return { sessionBindingsPath }
}

export function attachSessionHarness({ mock, mounted, baseUrl, hostToken, fetchImpl = fetch }) {
  const charToAlbum = new Map()
  const albumToCharacter = new Map()
  let defaultAlbum = ''
  let defaultCharacter = ''
  let mePromise = null

  const loadMe = async () => {
    if (mePromise) return mePromise
    mePromise = (async () => {
      try {
        const base = String(baseUrl || '').replace(/\/+$/u, '')
        const res = await fetchImpl(`${base}/v2/me`, {
          headers: { Authorization: `Bearer ${hostToken}` },
        })
        let json = null
        if (typeof res?.json === 'function') json = await res.json()
        else if (typeof res?.text === 'function') {
          const text = await res.text()
          json = text ? JSON.parse(text) : null
        }
        for (const row of json?.data?.characters || []) {
          if (!row?.character_id || !row?.album_id) continue
          if (!charToAlbum.has(row.character_id)) charToAlbum.set(row.character_id, row.album_id)
          if (!albumToCharacter.has(row.album_id)) albumToCharacter.set(row.album_id, row.character_id)
          if (!defaultAlbum || row.is_default === true) {
            defaultAlbum = row.album_id
            defaultCharacter = row.character_id
          }
        }
      } catch {
        // Callers assert the resulting behavior; unresolved Core fails closed.
      }
      return { charToAlbum, defaultAlbum }
    })()
    return mePromise
  }

  const saveBinding = (binding) => {
    const store = mounted.bindingStore
    if (!store) throw new Error('mounted plugin did not expose bindingStore')
    if (!store.get(binding.sessionId)) {
      store.add(binding)
    } else {
      store.updateAlbum(binding.sessionId, {
        albumId: binding.albumId,
        characterId: binding.characterId,
        characterName: binding.characterName,
        albumName: binding.albumName,
        sessionTitle: binding.sessionTitle,
        workspaceLabel: binding.workspaceLabel,
      })
    }
    if (!store.save()) throw new Error('failed to persist harness session binding')
    return store.get(binding.sessionId)
  }

  const prepareAgent = (agent) => {
    if (!agent || typeof agent !== 'object') return null
    const sessionId = agent.session?.id
    if (typeof sessionId !== 'string' || !sessionId) return null
    if (!agent.__harnessTools) agent.__harnessTools = new Map()
    if (!agent.ctx?.tools?.register) {
      const toolsMap = agent.__harnessTools
      agent.ctx = {
        ...(agent.ctx || {}),
        tools: {
          register(spec) {
            assertValidDshToolGuidance(spec)
            toolsMap.set(spec.name, spec)
            mock.specs.set(spec.name, spec)
            return () => {
              toolsMap.delete(spec.name)
              if (mock.specs.get(spec.name) === spec) mock.specs.delete(spec.name)
            }
          },
        },
      }
    }
    mock.agents.set(sessionId, agent)
    return sessionId
  }

  const bindAgent = async (agent, albumId, characterId = '') => {
    const sessionId = prepareAgent(agent)
    if (!sessionId) return null
    await loadMe()
    let targetAlbum = albumId
    let targetCharacter = characterId
    if (!targetAlbum) {
      const existing = mounted.bindingStore.get(sessionId)
      if (existing) {
        targetAlbum = existing.albumId
        targetCharacter = existing.characterId || ''
      } else {
        targetAlbum = defaultAlbum
        targetCharacter = defaultCharacter
      }
    }
    if (!targetAlbum) throw new Error('harness could not resolve an authorized album for the session')
    if (!targetCharacter) targetCharacter = albumToCharacter.get(targetAlbum) || ''
    saveBinding({
      sessionId,
      albumId: targetAlbum,
      characterId: targetCharacter,
      characterName: '测试角色',
      albumName: '测试相册',
      sessionTitle: `测试会话 ${sessionId}`,
      workspaceLabel: '测试工作区',
    })
    mounted.ensureSessionMounted(sessionId)
    return agent.__harnessTools
  }

  const ensureAgent = async (agent, args = {}) => {
    const sessionId = prepareAgent(agent)
    if (!sessionId) return null
    await loadMe()
    const existing = mounted.bindingStore.get(sessionId)
    let targetAlbum = ''
    let targetCharacter = ''
    const requestedCharacter = typeof args?.character_id === 'string' ? args.character_id : ''
    if (requestedCharacter && charToAlbum.has(requestedCharacter)) {
      targetCharacter = requestedCharacter
      targetAlbum = charToAlbum.get(requestedCharacter)
    } else if (existing) {
      targetAlbum = existing.albumId
      targetCharacter = existing.characterId || ''
    } else if (defaultAlbum) {
      targetAlbum = defaultAlbum
      targetCharacter = defaultCharacter
    }
    if (!targetAlbum) return agent.__harnessTools
    if (!existing || existing.albumId !== targetAlbum) {
      saveBinding({
        sessionId,
        albumId: targetAlbum,
        characterId: targetCharacter,
        characterName: existing?.characterName || '测试角色',
        albumName: existing?.albumName || '测试相册',
        sessionTitle: existing?.sessionTitle || `测试会话 ${sessionId}`,
        workspaceLabel: existing?.workspaceLabel || '测试工作区',
      })
    }
    mounted.ensureSessionMounted(sessionId)
    return agent.__harnessTools
  }

  const ensureTool = async (agent, name, args) => {
    const tools = await ensureAgent(agent, args)
    if (!tools) return null
    let tool = tools.get(name)
    if (!tool) {
      const sid = agent.session?.id
      if (sid) mounted.ensureSessionMounted(sid)
      tool = tools.get(name)
    }
    return tool || null
  }

  return { loadMe, bindAgent, ensureAgent, ensureTool, get charToAlbum() { return charToAlbum } }
}

export function attachHarnessToMock(mock, harness) {
  mock.harness = harness
  mock.specs.__harness = harness
  return mock
}

export async function harnessCallModelTool(specs, name, args, agent, turn) {
  const harness = specs?.__harness
  let tool = null
  if (harness) tool = await harness.ensureTool(agent, name, args)
  else tool = specs.get(name)
  assert.ok(tool, `${name} tool must be registered`)
  const signal = new AbortController().signal
  return JSON.parse(await tool.execute(args, { agent, turn, signal }))
}

export async function harnessFireTurnStopping(mock, agent, turn) {
  if (mock.specs?.__harness) await mock.specs.__harness.ensureAgent(agent, {})
  const signal = new AbortController().signal
  const handlers = mock.listeners.get('agent/turn-stopping') || []
  for (const handler of handlers) {
    await handler({ agent, turn, signal })
  }
}

export async function harnessRunPreStep(plugin, agent, turn, text) {
  if (plugin.specs?.__harness) await plugin.specs.__harness.ensureAgent(agent, {})
  const fns = [...(plugin.listeners.get('agent/pre-step') || [])]
  const payload = {
    agent, turn, step: 1, signal: new AbortController().signal,
    messages: [{
      id: `u-${turn}-${Math.random()}`, role: 'user',
      content: [{ type: 'text', text }], source: { kind: 'user' },
    }],
  }
  const baseDecision = { kind: 'enter', messages: [...payload.messages] }
  let idx = 0
  const next = async () => (idx >= fns.length ? baseDecision : await fns[idx++](payload, next))
  return await next()
}