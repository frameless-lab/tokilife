/**
 * @local/dsh-feiyu-virtual-life —— 浏览器半端（「设置」左侧 TokiLife 面板）
 * 融入 TokiLife · 朝夕见「时眠猫」视觉标识，自动跟随 DSH 深色 / 浅色 / 跟随系统主题。
 */
window.__ModuleLoader__.load({
  id: '@local/dsh-feiyu-virtual-life',
  factory: (require) => {
    const React = require('react')
    const h = React.createElement

    const API = '/api/tokilife'

    async function requestJson(path, method = 'GET', body) {
      const res = await fetch(API + path, {
        method,
        credentials: 'same-origin',
        referrerPolicy: 'no-referrer',
        headers: body ? { 'content-type': 'application/json' } : undefined,
        body: body ? JSON.stringify(body) : undefined,
      })
      let data = null
      try {
        data = await res.json()
      } catch {}
      if (!res.ok) {
        const message = data?.error || data?.detail || ('HTTP ' + res.status)
        const error = new Error(message)
        error.status = res.status
        error.code = data?.code || ''
        error.data = data
        throw error
      }
      return data ?? {}
    }

    // Filled by apply(ctx); only a hint for ordering/marking the current
    // session. Binding operations always validate and pass the full id.
    let currentSessionProvider = () => ''

    // -------------------------------------------------------------------------
    // Sidebar session badge (sidebar.session.row.trailing)
    // One shared in-memory snapshot feeds every session row; polling only runs
    // while a session row or active chat is subscribed.
    // -------------------------------------------------------------------------
    const BINDING_MARKS_POLL_MS = 4000
    const SESSION_MARK_LABEL = '已接入 TokiLife 相册'
    const SIDEBAR_MARK_STORAGE_KEY = 'tokilife:sidebar-mark-enabled'
    const PROJECT_LINKS = [
      { id: 'repo', label: 'GitHub 仓库 ↗', href: 'https://github.com/frameless-lab/tokilife' },
      { id: 'docs', label: '使用文档 ↗', href: 'https://github.com/frameless-lab/tokilife#readme' },
      { id: 'issues', label: '问题反馈 ↗', href: 'https://github.com/frameless-lab/tokilife/issues' },
      { id: 'license', label: 'MIT 许可证 ↗', href: 'https://github.com/frameless-lab/tokilife/blob/main/LICENSE' },
    ]
    const sidebarMarkPrefListeners = new Set()

    function readSidebarMarkEnabled() {
      try {
        const raw = window.localStorage?.getItem?.(SIDEBAR_MARK_STORAGE_KEY)
        if (raw === '0' || raw === 'false') return false
      } catch {}
      return true
    }

    function writeSidebarMarkEnabled(enabled) {
      const next = Boolean(enabled)
      try {
        window.localStorage?.setItem?.(SIDEBAR_MARK_STORAGE_KEY, next ? '1' : '0')
      } catch {}
      for (const listener of [...sidebarMarkPrefListeners]) {
        try { listener(next) } catch {}
      }
      return next
    }

    function subscribeSidebarMarkPref(listener) {
      if (typeof listener !== 'function') return () => {}
      sidebarMarkPrefListeners.add(listener)
      return () => { sidebarMarkPrefListeners.delete(listener) }
    }
    // Same geometry and palette as adapters/dsh/icon.svg, rendered as inline
    // React SVG elements (no data: URL image, so Electron CSP cannot block it).
    const SESSION_MARK_ICON_PATHS = {
      ring: 'M19 57a51 51 0 1 1 51 51C51 108 44 103 45 94S58 80 72 86',
      cat: 'M46 106C19 104-1 84 9 66Q8 56 11 48Q14 44 23 57Q31 54 40 58Q52 43 53 52Q55 61 52 69',
      face: 'M16 79Q20 85 25 79M35 80Q39 86 44 80M54 39L71 53L93 36',
      spark: 'M14 15Q15 23 23 24Q15 25 14 33Q13 25 5 24Q13 23 14 15Z',
    }

    const bindingMarkListeners = new Set()
    let bindingMarkSnapshot = { ids: new Set(), loaded: false }
    let bindingMarkTimer = null
    let bindingMarkAbort = null
    let bindingMarkRequest = null

    function sessionMarkKeys(sessionId) {
      const raw = typeof sessionId === 'string' ? sessionId.trim() : ''
      if (!raw) return []
      const bare = raw.startsWith('session-') ? raw.slice('session-'.length) : ''
      return bare && bare !== raw ? [raw, bare] : [raw]
    }

    function normalizeBindingMarks(sessionIds) {
      const marks = new Set()
      if (!Array.isArray(sessionIds)) return marks
      for (const sessionId of sessionIds) {
        for (const key of sessionMarkKeys(sessionId)) marks.add(key)
      }
      return marks
    }

    function hasBindingMark(ids, sessionId) {
      if (!ids || ids.size === 0) return false
      for (const key of sessionMarkKeys(sessionId)) {
        if (ids.has(key)) return true
      }
      return false
    }

    function getBindingMarkSnapshot() {
      return bindingMarkSnapshot
    }

    function refreshBindingMarks() {
      if (bindingMarkListeners.size === 0) return Promise.resolve(bindingMarkSnapshot)
      if (bindingMarkRequest) return bindingMarkRequest
      const controller = typeof AbortController === 'function' ? new AbortController() : null
      bindingMarkAbort = controller
      const request = Promise.resolve().then(async () => {
        try {
          const res = await fetch(API + '/binding-marks', {
            method: 'GET',
            credentials: 'same-origin',
            cache: 'no-store',
            headers: { accept: 'application/json' },
            referrerPolicy: 'no-referrer',
            signal: controller?.signal,
          })
          if (controller?.signal?.aborted) return getBindingMarkSnapshot()
          let data = null
          try { data = await res.json() } catch {}
          if (controller?.signal?.aborted || !res.ok || data?.ok !== true) return getBindingMarkSnapshot()
          const next = { ids: normalizeBindingMarks(data.sessionIds), fullIds: new Set(data.sessionIds || []), loaded: true }
          bindingMarkSnapshot = next
          for (const listener of [...bindingMarkListeners]) {
            try { listener() } catch {}
          }
          return next
        } catch {
          return getBindingMarkSnapshot()
        }
      }).finally(() => {
        if (bindingMarkRequest === request) bindingMarkRequest = null
        if (bindingMarkAbort === controller) bindingMarkAbort = null
      })
      bindingMarkRequest = request
      return request
    }

    function stopBindingMarkPolling() {
      if (bindingMarkTimer !== null) {
        clearInterval(bindingMarkTimer)
        bindingMarkTimer = null
      }
      bindingMarkSnapshot = { ids: new Set(), loaded: false }
      const controller = bindingMarkAbort
      bindingMarkAbort = null
      bindingMarkRequest = null
      if (controller) {
        try { controller.abort() } catch {}
      }
    }

    function startBindingMarkPolling() {
      if (bindingMarkTimer !== null) return
      refreshBindingMarks()
      bindingMarkTimer = setInterval(() => {
        refreshBindingMarks()
      }, BINDING_MARKS_POLL_MS)
    }

    function subscribeBindingMarks(listener) {
      if (typeof listener !== 'function') return () => {}
      const wasIdle = bindingMarkListeners.size === 0
      bindingMarkListeners.add(listener)
      if (wasIdle) startBindingMarkPolling()
      return () => {
        if (!bindingMarkListeners.delete(listener)) return
        if (bindingMarkListeners.size === 0) stopBindingMarkPolling()
      }
    }

    function useBindingMarks() {
      const [snapshot, setSnapshot] = React.useState(getBindingMarkSnapshot)
      React.useEffect(
        () => subscribeBindingMarks(() => setSnapshot(getBindingMarkSnapshot())),
        [],
      )
      return snapshot
    }

    function SessionMark({ sessionId }) {
      const snapshot = useBindingMarks()
      const [markEnabled, setMarkEnabled] = React.useState(readSidebarMarkEnabled)
      React.useEffect(() => subscribeSidebarMarkPref(setMarkEnabled), [])
      if (!markEnabled || !hasBindingMark(snapshot.ids, sessionId)) return null
      return h(
        'span',
        {
          'data-tokilife-session-mark': '1',
          role: 'img',
          title: SESSION_MARK_LABEL,
          'aria-label': SESSION_MARK_LABEL,
          style: {
            display: 'inline-flex',
            alignItems: 'center',
            justifyContent: 'center',
            width: '22px',
            height: '22px',
            flexShrink: 0,
            borderRadius: '6px',
            overflow: 'hidden',
            verticalAlign: 'middle',
            cursor: 'default',
            userSelect: 'none',
          },
        },
        h(
          'svg',
          {
            'data-tokilife-session-mark-icon': '1',
            viewBox: '0 0 128 128',
            width: 20,
            height: 20,
            'aria-hidden': 'true',
            focusable: 'false',
            style: {
              width: '20px',
              height: '20px',
              display: 'block',
              borderRadius: '5px',
              flexShrink: 0,
            },
          },
          h('rect', { key: 'bg', width: 128, height: 128, rx: 28, fill: '#0d1018' }),
          h(
            'g',
            { key: 'art', transform: 'translate(0, 6)' },
            h(
              'g',
              {
                key: 'lines',
                fill: 'none',
                stroke: '#f7f8fc',
                strokeWidth: 5.2,
                strokeLinecap: 'round',
                strokeLinejoin: 'round',
              },
              h('path', { key: 'ring', d: SESSION_MARK_ICON_PATHS.ring }),
              h('path', { key: 'cat', d: SESSION_MARK_ICON_PATHS.cat }),
              h('path', { key: 'face', d: SESSION_MARK_ICON_PATHS.face }),
            ),
            h('circle', { key: 'eye', cx: 71, cy: 53, r: 4.7, fill: '#ffbc5a' }),
            h('path', {
              key: 'spark',
              d: SESSION_MARK_ICON_PATHS.spark,
              fill: '#62baff',
              stroke: '#62baff',
              strokeLinejoin: 'round',
              strokeWidth: 1.8,
            }),
          ),
        ),
      )
    }

    const BINDING_STATUS_META = {
      mounted: { label: '已生效', tone: 'ok', hint: '这个会话已经可以查看和分享相册里的照片。' },
      saved_pending: { label: '下次对话生效', tone: 'idle', hint: '绑定已保存，下次对话开始时会自动生效。' },
      offline_waiting: { label: '离线等待', tone: 'idle', hint: '会话当前离线，重新打开后会自动生效，不用重复绑定。' },
      auth_expired: { label: '授权失效', tone: 'warn', hint: '对应相册还没有开启聊天权限，或权限已失效，需要重新保存权限后刷新。' },
      mount_failed: { label: '接入失败', tone: 'warn', hint: '这次没能接入相册，请稍后重试或重新绑定。' },
    }

    function bindingStatusMeta(status) {
      return BINDING_STATUS_META[status] || { label: status || '状态未知', tone: 'idle', hint: '' }
    }

    function BindingStatusBadge({ status, theme, title }) {
      const meta = bindingStatusMeta(status)
      const warn = meta.tone === 'warn'
      const ok = meta.tone === 'ok'
      return h(
        'span',
        {
          'data-binding-status': status || '',
          title: title || meta.hint,
          style: {
            display: 'inline-flex',
            alignItems: 'center',
            gap: '6px',
            padding: '3px 10px',
            borderRadius: '999px',
            fontSize: '12px',
            fontWeight: 600,
            border: `1px solid ${warn ? theme.warnBorder : ok ? (theme.isDark ? 'rgba(74,222,128,0.28)' : 'rgba(22,163,74,0.24)') : theme.border}`,
            background: warn ? theme.warnBg : ok ? theme.pillOkBg : theme.pillBg,
            color: warn ? theme.warnText : ok ? theme.pillOkText : theme.muted,
            whiteSpace: 'nowrap',
          },
        },
        h('span', {
          style: {
            width: '6px',
            height: '6px',
            borderRadius: '50%',
            background: warn ? theme.warnText : ok ? theme.pillOkDot : theme.pillIdleDot,
          },
        }),
        meta.label,
      )
    }

    const TOKILIFE_PHOTO_MARKER = '\u2063\u2060\u2063'
    const TOKILIFE_MEDIA_SRC_RE = /\/v1\/(?:media\/[0-9a-f]{32}|characters\/[^/\s]+\/(?:owners\/[^/\s]+\/)?media\/)|\/api\/file\?path=.*(?:tokilife-local-sandbox|feiyu-virtual-life|(?:%2f|%5c|\/|\\)(?:assets|try_on)(?:%2f|%5c|\/|\\))/iu

    function isAuthenticTokiLifePhoto(img) {
      return img?.tagName === 'IMG' && typeof img.alt === 'string' && img.alt.startsWith(TOKILIFE_PHOTO_MARKER)
    }

    function isUnmarkedModelPhoto(img) {
      if (img?.tagName !== 'IMG' || isAuthenticTokiLifePhoto(img)) return false
      if (img.closest?.('pre,code,[data-tokilife-panel]')) return false
      const src = String(img.getAttribute?.('src') || img.src || '')
      return Boolean(src && TOKILIFE_MEDIA_SRC_RE.test(src))
    }

    function suppressUnmarkedPhoto(img) {
      if (!img) return
      img.hidden = true
      if (img.style) img.style.display = 'none'
      const parent = img.parentElement
      if (parent && parent.tagName === 'P' && !String(parent.textContent || '').trim()) {
        const imgs = parent.querySelectorAll?.('img')
        if (imgs && Array.from(imgs).every(node => node.hidden)) {
          parent.hidden = true
          if (parent.style) parent.style.display = 'none'
        }
      }
    }

    function guardDomImages(root) {
      if (!root) return
      if (root.tagName === 'IMG') {
        if (isUnmarkedModelPhoto(root)) suppressUnmarkedPhoto(root)
        return
      }
      const imgs = root.querySelectorAll?.('img')
      if (!imgs) return
      for (const img of imgs) {
        if (isUnmarkedModelPhoto(img)) suppressUnmarkedPhoto(img)
      }
    }

    // DSH renders a rejected Markdown image as a short italic fallback. Hide preceding
    // fallbacks and any unmarked model-written duplicate images once the TokiLife photo loads.
    function onPhotoLoad(event) {
      const img = event?.target
      if (img?.tagName !== 'IMG') return
      if (isUnmarkedModelPhoto(img)) {
        suppressUnmarkedPhoto(img)
        return
      }
      if (!isAuthenticTokiLifePhoto(img) || !img.naturalWidth) return
      let node = img
      for (let depth = 0; node && depth < 5; depth++, node = node.parentElement) {
        let previous = node.previousElementSibling
        let handled = false
        while (previous) {
          const hint = previous.matches?.('em,i') ? previous : previous.querySelector?.('em:last-child,i:last-child')
          if (hint && /^图片无法预览(?:\s*[·：:]|$)/u.test(hint.textContent.trim())) {
            if (!hint.closest?.('pre,code,blockquote') && !hint.querySelector?.('img,a')) {
              hint.hidden = true
              handled = true
            }
            previous = previous.previousElementSibling
            continue
          }
          const prevImgs = previous.tagName === 'IMG' ? [previous] : Array.from(previous.querySelectorAll?.('img') || [])
          let hidPrevImg = false
          for (const prevImg of prevImgs) {
            if (isUnmarkedModelPhoto(prevImg) || (!isAuthenticTokiLifePhoto(prevImg) && img.src && prevImg.src === img.src)) {
              suppressUnmarkedPhoto(prevImg)
              hidPrevImg = true
              handled = true
            }
          }
          if (hidPrevImg) {
            previous = previous.previousElementSibling
            continue
          }
          break
        }
        if (handled) return
      }
    }

    function onPhotoError(event) {
      const img = event?.target
      if (isUnmarkedModelPhoto(img)) suppressUnmarkedPhoto(img)
    }

    // -------------------------------------------------------------------------
    // 聊天沉浸显示模式（immersive / inner_voice / debug）
    // - immersive（默认）：收起 Agent 追踪区（上下文注入/思考/工具调用）及「图片无法预览」占位提示
    // - inner_voice：仅收起技术性上下文注入/工具调用与占位提示，保留可展开的角色心声思考
    // - debug：完整展示所有 DSH 原生思考、上下文注入与工具调用明细
    // -------------------------------------------------------------------------
    const CHAT_DISPLAY_MODE_KEY = 'tokilife.chatDisplayMode'
    const CHAT_DISPLAY_MODES = [
      {
        id: 'immersive',
        label: '沉浸模式',
        hint: '只保留角色正文和照片，收起思考过程与工具细节。',
      },
      {
        id: 'inner_voice',
        label: '心声模式',
        hint: '只保留角色正文、照片和可展开的角色心声。',
      },
      {
        id: 'debug',
        label: '调试模式',
        hint: '完整显示思考过程和工具细节，方便排查问题。',
      },
    ]
    const CHAT_HIDDEN_ATTR = 'data-tokilife-chat-hidden'
    const OUTER_TRACE_RE = /^(?:已完成(?:分析(?:\s*[\d.]+\s*[秒s分m])?|[，,]?\s*用时\s*[\d.]+\s*[秒s分m](?:\s*[\d.]+\s*[秒s])?)|思考中\.{0,3}|正在思考\.{0,3}|已思考(?:\s*[\d.]+\s*[秒s分m]?)?|Thinking\.{0,3}|Completed\s+in\s+[\d.]+\s*[smh]\w*|Analysis\s+completed?|Finished\s+analysis)$/iu
    const TECH_HEADER_ONLY_RE = /^(?:已调用工具|Tools?\s+Used)$/iu
    const TECH_ITEM_RE = /^(?:已注入上下文(?:\s*(?:\(\d+\)|\d+))?|(?:已重试|正在重试)模型请求(?:\s*\(\d+\/\d+\))?(?:\s*[\d.]+\s*(?:毫秒|ms|[秒s分m]))?\.{0,3}|(?:上下文注入|工具调用)\s*[·•:：]\s*\S+(?:\s+\S+){0,4}|Context\s+Injected(?:\s*\(\d+\))?|Injected\s+Context(?:\s*\(\d+\))?|Context\s+Injection\s*[·•:：]\s*\S+(?:\s+\S+){0,4}|Retr(?:ied|ying)\s+model\s+request(?:\s*\(\d+\/\d+\))?(?:\s*[\d.]+\s*(?:ms|[sm]))?\.{0,3}|Tool\s+Call\s*[·•:：]\s*\S+(?:\s+\S+){0,4})$/iu
    const THINKING_LABEL_RE = /^(?:思考|Thinking)(?:\s*[\d.]+\s*[秒s分m])?$/iu
    const PREVIEW_FALLBACK_RE = /^图片无法预览(?:\s*[·：:]|$)/u

    function normalizeUiText(text) {
      return String(text || '').replace(/\s+/gu, ' ').trim()
    }

    function readChatDisplayMode() {
      try {
        const saved = window.localStorage?.getItem(CHAT_DISPLAY_MODE_KEY)
        if (saved === 'immersive' || saved === 'inner_voice' || saved === 'debug') return saved
      } catch {}
      return 'immersive'
    }

    function isProtectedContainer(el) {
      if (!el || el.nodeType !== 1) return true
      const tag = el.tagName
      if (tag === 'BODY' || tag === 'HTML' || tag === 'MAIN' || tag === 'NAV' || tag === 'ASIDE' || tag === 'HEADER' || tag === 'FORM') {
        return true
      }
      if (el.closest?.('[data-tokilife-panel],pre,code,blockquote,nav,aside,header')) return true
      if (el.querySelector?.('[data-tokilife-panel],img,textarea,input')) return true
      return false
    }

    const previousDisplay = new WeakMap()
    function hideChatNode(el) {
      if (!el || el.nodeType !== 1 || el.getAttribute?.(CHAT_HIDDEN_ATTR) === '1') return
      // Never hide another mounted session or a wrapper containing session panes.
      const owner = el.closest?.('[data-session-id]')
      if (owner && owner.getAttribute('data-session-id') !== currentSessionProvider()) return
      if (el.querySelector?.('[data-session-id]')) return
      previousDisplay.set(el, [el.style?.getPropertyValue?.('display'), el.style?.getPropertyPriority?.('display')])
      el.setAttribute(CHAT_HIDDEN_ATTR, '1')
      el.style?.setProperty?.('display', 'none', 'important')
    }

    function restoreChatNodes(root) {
      if (!root?.querySelectorAll) return
      const hidden = root.querySelectorAll(`[${CHAT_HIDDEN_ATTR}="1"]`)
      for (const el of hidden) {
        el.removeAttribute(CHAT_HIDDEN_ATTR)
        const [value, priority] = previousDisplay.get(el) || []
        previousDisplay.delete(el)
        if (value) el.style?.setProperty?.('display', value, priority)
        else el.style?.removeProperty?.('display')
      }
    }

    function climbSingleChildHeader(trigger) {
      let current = trigger
      const baseText = normalizeUiText(trigger?.textContent)
      for (let depth = 0; depth < 3 && current?.parentElement; depth++) {
        const parent = current.parentElement
        if (parent.tagName === 'DETAILS' || isProtectedContainer(parent)) break
        const siblings = Array.from(parent.children || [])
        if (siblings.length !== 1) break
        if (normalizeUiText(parent.textContent) !== baseText) break
        current = parent
      }
      return current
    }

    function isCollapsedTrigger(el) {
      return el?.getAttribute?.('aria-expanded') === 'false'
    }

    function findSafeTraceWrapper(trigger, { avoidThinking = false } = {}) {
      if (!trigger) return null
      if (trigger.tagName === 'SUMMARY' && trigger.parentElement?.tagName === 'DETAILS') {
        const det = trigger.parentElement
        if (!isProtectedContainer(det)) return det
      }
      const header = climbSingleChildHeader(trigger)
      if (isCollapsedTrigger(trigger)) {
        return isProtectedContainer(header) ? null : header
      }
      const parent = header.parentElement
      if (parent && !isProtectedContainer(parent)) {
        const siblings = Array.from(parent.children || [])
        const parentText = normalizeUiText(parent.textContent)
        const hasThinking = parentText.includes('思考') || /\bThinking\b/i.test(parentText)
        // Only hide parent when it wraps strictly the header (plus at most 1 collapsible body),
        // never a shared message bubble that also holds assistant prose siblings.
        if (siblings.length <= 2 && parentText.length <= 20000 && (!avoidThinking || !hasThinking)) {
          const hasArticle = siblings.some(c => c.tagName === 'ARTICLE')
          const otherTextSibling = siblings.find(c => c !== header && c.tagName === 'P')
          if (!hasArticle && !otherTextSibling) return parent
        }
      }
      return isProtectedContainer(header) ? null : header
    }

    function hideTraceTrigger(trigger, { avoidThinking = false } = {}) {
      const wrapper = findSafeTraceWrapper(trigger, { avoidThinking })
      if (!wrapper) return
      hideChatNode(wrapper)
      // If wrapper was only the header/trigger itself and it is not collapsed,
      // also hide its immediate collapsible panel sibling when safe.
      if (!isCollapsedTrigger(trigger) && (wrapper === trigger || wrapper.contains?.(trigger))) {
        const header = climbSingleChildHeader(trigger)
        if (wrapper === trigger || wrapper === header) {
          const next = wrapper.nextElementSibling
          const nextText = next ? normalizeUiText(next.textContent) : ''
          const nextHasThinking = nextText.includes('思考') || /\bThinking\b/i.test(nextText)
          if (
            next &&
            !isProtectedContainer(next) &&
            !next.querySelector?.('article') &&
            (!avoidThinking || !nextHasThinking)
          ) {
            hideChatNode(next)
          }
        }
      }
    }

    function applyChatDisplayMode(root, mode = readChatDisplayMode()) {
      if (!root?.querySelectorAll) return
      restoreChatNodes(root)
      const sessionId = currentSessionProvider()
      if (mode === 'debug' || !sessionId || !bindingMarkSnapshot.fullIds?.has(sessionId)) return

      // 1. Hide preview fallback captions ("图片无法预览 · ...") in both immersive & inner_voice modes,
      // regardless of whether DSH renders them inside <em>/<i> or plain <p>/<span>/<div>.
      const fallbackNodes = root.querySelectorAll('em,i,p,span,div')
      for (const node of fallbackNodes) {
        if (node.children?.length > 2) continue
        if (node.closest?.('[data-tokilife-panel],pre,code,blockquote,nav,aside,header')) continue
        if (node.closest?.(`[${CHAT_HIDDEN_ATTR}="1"]`)) continue
        if (node.querySelector?.('img,a,button,[role="button"],summary')) continue
        const nodeText = normalizeUiText(node.textContent)
        if (!nodeText || nodeText.length > 240) continue
        if (!PREVIEW_FALLBACK_RE.test(nodeText)) continue
        hideChatNode(node)
        const p = node.parentElement
        if (p && p.tagName === 'P' && !isProtectedContainer(p)) {
          if (normalizeUiText(p.textContent) === nodeText) hideChatNode(p)
        }
      }

      // 2. Scan collapsible trace triggers (outer summaries, thinking rows, and technical rows).
      const triggers = root.querySelectorAll('button,[role="button"],summary')
      for (const trigger of triggers) {
        if (trigger.closest?.('[data-tokilife-panel],pre,code,blockquote,nav,aside,header')) continue
        if (trigger.closest?.(`[${CHAT_HIDDEN_ATTR}="1"]`)) continue
        const text = normalizeUiText(trigger.textContent)
        if (!text || text.length > 140) continue

        if (mode === 'immersive' && (OUTER_TRACE_RE.test(text) || THINKING_LABEL_RE.test(text))) {
          hideTraceTrigger(trigger)
          continue
        }

        if (TECH_HEADER_ONLY_RE.test(text)) {
          if (!isProtectedContainer(trigger)) hideChatNode(trigger)
          continue
        }

        if (TECH_ITEM_RE.test(text)) {
          hideTraceTrigger(trigger, { avoidThinking: mode === 'inner_voice' })
        }
      }

      // 3. Also catch non-button static/clickable headers in detailed DSH views.
      const labels = root.querySelectorAll('div,span,p')
      for (const node of labels) {
        if (node.children?.length > 6) continue
        if (node.closest?.('[data-tokilife-panel],pre,code,blockquote,nav,aside,header')) continue
        if (node.closest?.(`[${CHAT_HIDDEN_ATTR}="1"]`)) continue
        if (node.querySelector?.(`[${CHAT_HIDDEN_ATTR}="1"],button,[role="button"],summary`)) continue
        const text = normalizeUiText(node.textContent)
        if (!text || text.length > 140) continue

        if (mode === 'immersive' && (OUTER_TRACE_RE.test(text) || THINKING_LABEL_RE.test(text))) {
          hideTraceTrigger(node)
        } else if (TECH_HEADER_ONLY_RE.test(text)) {
          if (!isProtectedContainer(node)) hideChatNode(node)
        } else if (TECH_ITEM_RE.test(text)) {
          hideTraceTrigger(node, { avoidThinking: mode === 'inner_voice' })
        }
      }
    }

    let chatSyncRaf = null
    function scheduleChatDisplaySync(syncMode) {
      if (chatSyncRaf !== null) return
      const run = () => {
        chatSyncRaf = null
        if (document.body) syncMode()
      }
      if (typeof window.requestAnimationFrame === 'function') {
        chatSyncRaf = window.requestAnimationFrame(run)
      } else {
        chatSyncRaf = setTimeout(run, 16)
      }
    }

    function writeChatDisplayMode(mode) {
      const next = mode === 'inner_voice' || mode === 'debug' ? mode : 'immersive'
      try {
        window.localStorage?.setItem(CHAT_DISPLAY_MODE_KEY, next)
      } catch {}
      if (document.body) applyChatDisplayMode(document.body, next)
      return next
    }

    function detectHostDark() {
      try {
        const html = document.documentElement
        const body = document.body
        const explicit = (
          html?.getAttribute('data-theme') ||
          body?.getAttribute('data-theme') ||
          html?.dataset?.theme ||
          body?.dataset?.theme ||
          ''
        ).toLowerCase()
        if (explicit.includes('light')) return false
        if (explicit.includes('dark')) return true

        const classes = `${html?.className || ''} ${body?.className || ''}`.toLowerCase()
        if (/\blight\b/.test(classes)) return false
        if (/\bdark\b/.test(classes)) return true

        const probeEl = body || html
        if (probeEl && typeof window.getComputedStyle === 'function') {
          const bg = window.getComputedStyle(probeEl).backgroundColor || ''
          const m = bg.match(/rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)(?:\s*,\s*([\d.]+))?\s*\)/)
          if (m && (m[4] === undefined || Number(m[4]) > 0.1)) {
            const lum = (Number(m[1]) * 299 + Number(m[2]) * 587 + Number(m[3]) * 114) / 1000
            return lum < 128
          }
        }
        return window.matchMedia?.('(prefers-color-scheme: dark)')?.matches ?? true
      } catch {
        return true
      }
    }

    function useHostDarkMode() {
      const [isDark, setIsDark] = React.useState(detectHostDark)
      React.useEffect(() => {
        const sync = () => setIsDark(detectHostDark())
        sync()
        const obs = new MutationObserver(sync)
        if (document.documentElement) {
          obs.observe(document.documentElement, { attributes: true, attributeFilter: ['class', 'style', 'data-theme'] })
        }
        if (document.body) {
          obs.observe(document.body, { attributes: true, attributeFilter: ['class', 'style', 'data-theme'] })
        }
        const mq = window.matchMedia?.('(prefers-color-scheme: dark)')
        mq?.addEventListener?.('change', sync)
        return () => {
          obs.disconnect()
          mq?.removeEventListener?.('change', sync)
        }
      }, [])
      return isDark
    }

    function getTheme(isDark) {
      if (isDark) {
        return {
          isDark: true,
          text: '#f3f4f6',
          muted: 'rgba(243, 244, 246, 0.68)',
          quiet: 'rgba(243, 244, 246, 0.48)',
          cardBg: 'rgba(255, 255, 255, 0.035)',
          heroBg: 'linear-gradient(135deg, rgba(98, 186, 255, 0.09) 0%, rgba(255, 188, 90, 0.05) 55%, rgba(255, 255, 255, 0.02) 100%)',
          subBg: 'rgba(0, 0, 0, 0.22)',
          inputBg: 'rgba(0, 0, 0, 0.28)',
          border: 'rgba(255, 255, 255, 0.11)',
          borderStrong: 'rgba(255, 255, 255, 0.2)',
          divider: 'rgba(255, 255, 255, 0.08)',
          pillBg: 'rgba(255, 255, 255, 0.06)',
          pillOkBg: 'rgba(34, 197, 94, 0.14)',
          pillOkText: '#4ade80',
          pillOkDot: '#22c55e',
          pillIdleDot: '#94a3b8',
          accent: '#62baff',
          accentGrad: 'linear-gradient(135deg, #3b82f6 0%, #52a8ff 100%)',
          accentBg: 'rgba(98, 186, 255, 0.16)',
          accentBorder: 'rgba(98, 186, 255, 0.55)',
          warm: '#ffbc5a',
          warnText: '#fca5a5',
          warnBg: 'rgba(248, 113, 113, 0.10)',
          warnBorder: 'rgba(248, 113, 113, 0.28)',
          switchOffBg: 'rgba(148, 163, 184, 0.35)',
          switchTrackOff: 'rgba(148, 163, 184, 0.14)',
          switchTrackOn: 'rgba(34, 197, 94, 0.16)',
          modalVeil: 'rgba(0, 0, 0, 0.64)',
          modalBg: '#1c1f26',
          modalShadow: '0 24px 60px rgba(0, 0, 0, 0.58)',
        }
      }
      return {
        isDark: false,
        text: '#0f172a',
        muted: '#475569',
        quiet: '#64748b',
        cardBg: '#ffffff',
        heroBg: 'linear-gradient(135deg, rgba(59, 130, 246, 0.08) 0%, rgba(255, 188, 90, 0.09) 55%, #ffffff 100%)',
        subBg: '#f8fafc',
        inputBg: '#ffffff',
        border: 'rgba(15, 23, 42, 0.11)',
        borderStrong: 'rgba(15, 23, 42, 0.20)',
        divider: 'rgba(15, 23, 42, 0.08)',
        pillBg: 'rgba(15, 23, 42, 0.05)',
        pillOkBg: 'rgba(22, 163, 74, 0.10)',
        pillOkText: '#15803d',
        pillOkDot: '#16a34a',
        pillIdleDot: '#94a3b8',
        accent: '#2563eb',
        accentGrad: 'linear-gradient(135deg, #2563eb 0%, #3b82f6 100%)',
        accentBg: 'rgba(37, 99, 235, 0.10)',
        accentBorder: 'rgba(37, 99, 235, 0.45)',
        warm: '#d97706',
        warnText: '#b91c1c',
        warnBg: 'rgba(220, 38, 38, 0.06)',
        warnBorder: 'rgba(220, 38, 38, 0.22)',
        switchOffBg: 'rgba(100, 116, 139, 0.35)',
        switchTrackOff: 'rgba(15, 23, 42, 0.05)',
        switchTrackOn: 'rgba(22, 163, 74, 0.12)',
        modalVeil: 'rgba(15, 23, 42, 0.42)',
        modalBg: '#ffffff',
        modalShadow: '0 24px 60px rgba(15, 23, 42, 0.22)',
      }
    }

    function SettingsSectionIcon({ size = 16 }) {
      const px = Math.max(14, Math.min(24, Number(size) || 16))
      return h(
        'svg',
        {
          'data-tokilife-settings-icon': '1',
          viewBox: '0 0 128 128',
          width: px,
          height: px,
          'aria-hidden': 'true',
          focusable: 'false',
          style: {
            width: px + 'px',
            height: px + 'px',
            display: 'block',
            borderRadius: Math.max(3, Math.round(px * 0.24)) + 'px',
            flexShrink: 0,
          },
        },
        h('rect', { key: 'bg', width: 128, height: 128, rx: 28, fill: '#181818', stroke: '#404040', strokeWidth: 4 }),
        h(
          'g',
          { key: 'art', transform: 'translate(0, 6)' },
          h(
            'g',
            {
              key: 'lines',
              fill: 'none',
              stroke: '#f4f4f4',
              strokeWidth: 5.2,
              strokeLinecap: 'round',
              strokeLinejoin: 'round',
            },
            h('path', { key: 'ring', d: SESSION_MARK_ICON_PATHS.ring }),
            h('path', { key: 'cat', d: SESSION_MARK_ICON_PATHS.cat }),
            h('path', { key: 'face', d: SESSION_MARK_ICON_PATHS.face }),
          ),
          h('circle', { key: 'eye', cx: 71, cy: 53, r: 4.7, fill: '#d4d4d4' }),
          h('path', {
            key: 'spark',
            d: SESSION_MARK_ICON_PATHS.spark,
            fill: '#a3a3a3',
            stroke: '#a3a3a3',
            strokeLinejoin: 'round',
            strokeWidth: 1.8,
          }),
        ),
      )
    }

    function TokiLogo({ size = 40 }) {
      const height = Math.round((size * 116) / 128)
      return h(
        'svg',
        {
          xmlns: 'http://www.w3.org/2000/svg',
          viewBox: '0 0 128 116',
          width: size,
          height,
          role: 'img',
          'aria-label': 'TokiLife 时眠猫',
          style: { flex: 'none', display: 'block', borderRadius: Math.max(8, Math.round(size * 0.22)) + 'px' },
        },
        h('rect', { width: 128, height: 116, rx: 24, fill: '#0d1018' }),
        h(
          'g',
          { fill: 'none', stroke: '#f7f8fc', strokeWidth: 5.2, strokeLinecap: 'round', strokeLinejoin: 'round' },
          h('path', { d: 'M19 57a51 51 0 1 1 51 51C51 108 44 103 45 94S58 80 72 86' }),
          h('path', { d: 'M46 106C19 104-1 84 9 66Q8 56 11 48Q14 44 23 57Q31 54 40 58Q52 43 53 52Q55 61 52 69' }),
          h('path', { d: 'M16 79Q20 85 25 79M35 80Q39 86 44 80M54 39L71 53L93 36' }),
        ),
        h('circle', { cx: 71, cy: 53, r: 4.7, fill: '#ffbc5a' }),
        h('path', {
          d: 'M14 15Q15 23 23 24Q15 25 14 33Q13 25 5 24Q13 23 14 15Z',
          fill: '#62baff',
          stroke: '#62baff',
          strokeLinejoin: 'round',
          strokeWidth: 1.8,
        }),
      )
    }

    function SparkleIcon({ size = 14, color = '#62baff' }) {
      return h(
        'svg',
        {
          viewBox: '0 0 24 24',
          width: size,
          height: size,
          'aria-hidden': 'true',
          style: { flex: 'none', display: 'inline-block' },
        },
        h('path', {
          d: 'M12 2Q13.5 10.5 22 12Q13.5 13.5 12 22Q10.5 13.5 2 12Q10.5 10.5 12 2Z',
          fill: color,
        }),
      )
    }

    function SwitchToggle({ checked, disabled, onClick, title, theme, onLabel = '已开启', offLabel = '已关闭' }) {
      return h(
        'button',
        {
          type: 'button',
          role: 'switch',
          'aria-checked': Boolean(checked),
          disabled: Boolean(disabled),
          onClick,
          title,
          style: {
            display: 'inline-flex',
            alignItems: 'center',
            gap: '8px',
            padding: '4px 11px 4px 6px',
            borderRadius: '999px',
            border: `1px solid ${checked ? (theme.isDark ? 'rgba(74, 222, 128, 0.35)' : 'rgba(22, 163, 74, 0.32)') : theme.border}`,
            cursor: disabled ? 'wait' : 'pointer',
            background: checked ? theme.switchTrackOn : theme.switchTrackOff,
            color: checked ? theme.pillOkText : theme.muted,
            fontSize: '12px',
            fontWeight: 600,
            whiteSpace: 'nowrap',
            transition: 'background 0.18s ease, border-color 0.18s ease',
          },
        },
        h(
          'span',
          {
            style: {
              position: 'relative',
              display: 'inline-block',
              width: '32px',
              height: '18px',
              borderRadius: '999px',
              background: checked ? '#22c55e' : theme.switchOffBg,
              transition: 'background 0.18s ease',
            },
          },
          h('span', {
            style: {
              position: 'absolute',
              top: '2px',
              left: checked ? '16px' : '2px',
              width: '14px',
              height: '14px',
              borderRadius: '50%',
              background: '#ffffff',
              boxShadow: '0 1px 3px rgba(0,0,0,0.28)',
              transition: 'left 0.18s ease',
            },
          }),
        ),
        h('span', null, checked ? onLabel : offLabel),
      )
    }

    function StatusBadge({ ok, label, theme, onClick, title }) {
      const Tag = onClick ? 'button' : 'span'
      return h(
        Tag,
        {
          type: onClick ? 'button' : undefined,
          onClick,
          title,
          style: {
            display: 'inline-flex',
            alignItems: 'center',
            gap: '6px',
            padding: '3px 10px',
            borderRadius: '999px',
            fontSize: '12px',
            border: `1px solid ${ok ? (theme.isDark ? 'rgba(74,222,128,0.28)' : 'rgba(22,163,74,0.24)') : theme.border}`,
            background: ok ? theme.pillOkBg : theme.pillBg,
            color: ok ? theme.pillOkText : theme.muted,
            cursor: onClick ? 'pointer' : 'default',
            fontFamily: 'inherit',
          },
        },
        h('span', {
          style: {
            width: '6px',
            height: '6px',
            borderRadius: '50%',
            background: ok ? theme.pillOkDot : theme.pillIdleDot,
          },
        }),
        label,
      )
    }

    // Use only the host's same-origin workbench. No credential transfer or automatic retry.
    const pluginPath = route => new URL('plugins/dsh-image-gen/' + route, document.baseURI).pathname
    const fileData = file => new Promise((resolve, reject) => {
      const reader = new FileReader()
      reader.onload = () => resolve(reader.result.split(',')[1])
      reader.onerror = reject
      reader.readAsDataURL(file)
    })

    const imageGen = {
      async profiles() {
        const res = await fetch(pluginPath('studio'), { redirect: 'error', cache: 'no-store', signal: AbortSignal.timeout(5000) })
        if (!res.ok) throw new Error('unavailable')
        const { providers } = await res.json()
        return providers.filter(p => p.configured && p.supportsEditing && p.defaultRatio && p.defaultQuality)
      },
      async shoot(profile, prompt, files) {
        const references = await Promise.all(files.map(async file => ({
          mediaType: file.type, data: await fileData(file),
        })))
        const res = await fetch(pluginPath('studio'), {
          signal: AbortSignal.timeout(600000),
          method: 'POST', redirect: 'error', headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            mode: 'edit', count: 1, provider: profile.provider, channel: profile.channel,
            model: profile.editModel || profile.model, ratio: profile.defaultRatio,
            quality: profile.defaultQuality, prompt, references,
          }),
        })
        const result = await res.json()
        if (!res.ok || result.error || !result.attachment) throw new Error('no_result')
        const bytes = new TextEncoder().encode(JSON.stringify(result.attachment))
        const ref = btoa(Array.from(bytes, x => String.fromCharCode(x)).join(''))
          .replaceAll('+', '-').replaceAll('/', '_').replace(/=+$/, '')
        const photo = await fetch(pluginPath('image') + '?ref=' + ref, { redirect: 'error' })
        if (!photo.ok) throw new Error('missing_attachment')
        const blob = await photo.blob()
        if (blob.size > 12 * 1024 * 1024 || !/^image\/(png|jpeg|webp)$/.test(blob.type)) throw new Error('unsupported_image')
        return fileData(blob)
      },
    }

    function StatusPill({ label, tone = 'idle', theme, testId }) {
      const ok = tone === 'ok'
      const warn = tone === 'warn'
      return h(
        'span',
        {
          'data-tokilife-badge': testId || '',
          style: {
            display: 'inline-flex',
            alignItems: 'center',
            gap: '6px',
            padding: '4px 10px',
            borderRadius: '999px',
            fontSize: '12px',
            fontWeight: 600,
            border: `1px solid ${warn ? theme.warnBorder : ok ? (theme.isDark ? 'rgba(74,222,128,0.28)' : 'rgba(22,163,74,0.24)') : theme.border}`,
            background: warn ? theme.warnBg : ok ? theme.pillOkBg : theme.pillBg,
            color: warn ? theme.warnText : ok ? theme.pillOkText : theme.muted,
            whiteSpace: 'nowrap',
          },
        },
        h('span', {
          style: {
            width: '6px',
            height: '6px',
            borderRadius: '50%',
            background: warn ? theme.warnText : ok ? theme.pillOkDot : theme.pillIdleDot,
          },
        }),
        label,
      )
    }

    function Panel() {
      const isDark = useHostDarkMode()
      const theme = React.useMemo(() => getTheme(isDark), [isDark])

      const [status, setStatus] = React.useState({
        coreHealthy: null,
        coreAuth: null,
        manageReady: null,
        hasV2Credential: null,
        boundSessionCount: 0,
        expiredBindingCount: 0,
        version: '',
      })
      const [statusLoaded, setStatusLoaded] = React.useState(false)
      const [statusError, setStatusError] = React.useState('')
      const [openingManage, setOpeningManage] = React.useState(false)
      const [restartingService, setRestartingService] = React.useState(false)
      const [manageError, setManageError] = React.useState('')
      const [manageNotice, setManageNotice] = React.useState('')
      const [chatMode, setChatMode] = React.useState(readChatDisplayMode)
      const [sidebarMarkEnabled, setSidebarMarkEnabled] = React.useState(readSidebarMarkEnabled)

      const applyStatusPayload = React.useCallback((data) => {
        setStatus({
          coreHealthy: data.coreHealthy ?? null,
          coreAuth: data.coreAuth ?? null,
          manageReady: data.manageReady ?? null,
          hasV2Credential: data.hasV2Credential ?? null,
          boundSessionCount: Number.isFinite(Number(data.boundSessionCount)) ? Number(data.boundSessionCount) : 0,
          expiredBindingCount: Number.isFinite(Number(data.expiredBindingCount)) ? Number(data.expiredBindingCount) : 0,
          version: typeof data.version === 'string' ? data.version.trim() : '',
        })
      }, [])

      const loadStatus = React.useCallback(async () => {
        setStatusError('')
        try {
          const data = await requestJson('/probe', 'POST')
          applyStatusPayload(data)
          setStatusLoaded(true)
        } catch (err) {
          setStatusError(err?.message || '读取状态失败，请稍后重试。')
          setStatusLoaded(true)
        }
      }, [applyStatusPayload])

      React.useEffect(() => {
        loadStatus()
      }, [loadStatus])

      const handleRestartService = async () => {
        if (restartingService) return
        setRestartingService(true)
        setStatusError('')
        setManageError('')
        setManageNotice('')
        try {
          const data = await requestJson('/service/restart', 'POST')
          applyStatusPayload(data)
          setStatusLoaded(true)
          setManageNotice('本地相册服务已重启。')
        } catch (err) {
          setManageError(err?.message || '重启本地服务失败，请稍后重试。')
        } finally {
          setRestartingService(false)
        }
      }

      const handleOpenManage = async () => {
        if (openingManage) return
        setOpeningManage(true)
        setManageError('')
        setManageNotice('')
        try {
          const data = await requestJson('/manage/entry', 'POST')
          const url = typeof data?.url === 'string' ? data.url.trim() : ''
          if (!url) throw new Error('相册中心没有返回有效地址，请稍后重试。')
          let opened = null
          try {
            opened = window.open?.(url, '_blank', 'noopener,noreferrer')
          } catch {
            opened = null
          }
          if (!opened) {
            setManageNotice('已准备好相册中心入口，如果浏览器没有自动打开，请允许弹窗后再试一次。')
          }
        } catch (err) {
          setManageError(err?.message || '相册中心暂时打不开，请稍后重试。')
        } finally {
          setOpeningManage(false)
        }
      }

      const handleChatModeChange = (nextMode) => {
        const saved = writeChatDisplayMode(nextMode)
        setChatMode(saved)
      }

      const handleSidebarMarkChange = (nextEnabled) => {
        const saved = writeSidebarMarkEnabled(nextEnabled)
        setSidebarMarkEnabled(saved)
      }

      const coreBadgeTone = !statusLoaded
        ? 'idle'
        : status.coreHealthy === true
          ? 'ok'
          : status.coreHealthy === false
            ? 'warn'
            : 'idle'
      const coreBadgeLabel = !statusLoaded
        ? '相册服务检测中'
        : status.coreHealthy === true
          ? '相册服务在线'
          : status.coreHealthy === false
            ? '相册服务离线'
            : '相册服务待探测'

      const manageBadgeTone = status.manageReady === true ? 'ok' : status.manageReady === false ? 'idle' : 'idle'
      const manageBadgeLabel = status.manageReady === true ? '相册中心就绪' : '相册中心待启动'

      const boundLabel = status.expiredBindingCount > 0
        ? `已接入会话 ${status.boundSessionCount}（${status.expiredBindingCount} 条失效）`
        : `已接入会话 ${status.boundSessionCount}`

      return h(
        'div',
        {
          'data-tokilife-panel': '1',
          style: {
            maxWidth: '720px',
            borderRadius: '16px',
            border: `1px solid ${theme.border}`,
            background: theme.cardBg,
            color: theme.text,
            padding: '20px 22px',
            boxShadow: theme.isDark ? '0 10px 30px rgba(0,0,0,0.28)' : '0 8px 24px rgba(15,23,42,0.06)',
          },
        },
        // 顶部：Logo + 标题 + 唯一主按钮「打开相册中心 ↗」
        h(
          'div',
          {
            style: {
              display: 'flex',
              alignItems: 'flex-start',
              justifyContent: 'space-between',
              gap: '16px',
              flexWrap: 'wrap',
            },
          },
          h(
            'div',
            { style: { display: 'flex', alignItems: 'center', gap: '12px', minWidth: 0 } },
            h(TokiLogo, { size: 40 }),
            h(
              'div',
              { style: { minWidth: 0 } },
              h(
                'div',
                { style: { display: 'flex', alignItems: 'center', gap: '8px', flexWrap: 'wrap' } },
                h('span', { style: { fontSize: '16px', fontWeight: 700, letterSpacing: '0.01em' } }, 'TokiLife · 朝夕见'),
                status.version
                  ? h(
                      'span',
                      {
                        'data-tokilife-version': status.version,
                        style: {
                          fontSize: '11px',
                          fontWeight: 600,
                          padding: '2px 7px',
                          borderRadius: '999px',
                          border: `1px solid ${theme.border}`,
                          background: theme.subBg,
                          color: theme.muted,
                        },
                      },
                      `v${status.version}`,
                    )
                  : null,
              ),
              h('div', { style: { fontSize: '12.5px', color: theme.muted, marginTop: '2px' } }, '角色相册、聊天接入、生图工坊与设置统一在相册中心完成。'),
            ),
          ),
          h(
            'button',
            {
              type: 'button',
              'data-action': 'open-manage-console',
              disabled: openingManage,
              onClick: handleOpenManage,
              style: {
                display: 'inline-flex',
                alignItems: 'center',
                gap: '6px',
                padding: '9px 16px',
                borderRadius: '10px',
                border: 'none',
                background: theme.accentGrad,
                color: '#ffffff',
                fontSize: '13px',
                fontWeight: 600,
                cursor: openingManage ? 'wait' : 'pointer',
                whiteSpace: 'nowrap',
                boxShadow: theme.isDark ? '0 6px 16px rgba(59,130,246,0.32)' : '0 6px 14px rgba(37,99,235,0.22)',
              },
            },
            openingManage ? '正在打开...' : '打开相册中心 ↗',
          ),
        ),

        // 状态徽标行 + 轻量重启服务按钮
        h(
          'div',
          {
            style: {
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              flexWrap: 'wrap',
              gap: '8px',
              marginTop: '14px',
            },
          },
          h(
            'div',
            { style: { display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: '8px' } },
            h(StatusPill, { label: coreBadgeLabel, tone: coreBadgeTone, theme, testId: 'core' }),
            h(StatusPill, { label: manageBadgeLabel, tone: manageBadgeTone, theme, testId: 'manage' }),
            h(StatusPill, { label: boundLabel, tone: status.boundSessionCount > 0 ? 'ok' : 'idle', theme, testId: 'sessions' }),
          ),
          h(
            'button',
            {
              type: 'button',
              'data-action': 'restart-service',
              disabled: restartingService,
              onClick: handleRestartService,
              style: {
                padding: '4px 10px',
                borderRadius: '8px',
                border: `1px solid ${theme.border}`,
                background: theme.subBg,
                color: theme.muted,
                fontSize: '12px',
                fontWeight: 500,
                cursor: restartingService ? 'wait' : 'pointer',
                whiteSpace: 'nowrap',
              },
            },
            restartingService ? '重启中...' : '重启服务',
          ),
        ),

        // 三步上手小指引
        h(
          'div',
          {
            style: {
              marginTop: '10px',
              fontSize: '12px',
              color: theme.muted,
              lineHeight: 1.5,
            },
          },
          '① 打开相册中心建角或导入照片 → ② 聊天接入开启权限并绑定会话 → ③ 在聊天里直接让 TA 发照片',
        ),

        statusError
          ? h(
              'div',
              {
                role: 'alert',
                style: {
                  marginTop: '12px',
                  padding: '9px 12px',
                  borderRadius: '10px',
                  border: `1px solid ${theme.warnBorder}`,
                  background: theme.warnBg,
                  color: theme.warnText,
                  fontSize: '12.5px',
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'space-between',
                  gap: '10px',
                },
              },
              h('span', null, statusError),
              h(
                'button',
                {
                  type: 'button',
                  onClick: loadStatus,
                  style: {
                    padding: '4px 10px',
                    borderRadius: '7px',
                    border: `1px solid ${theme.warnBorder}`,
                    background: 'transparent',
                    color: theme.warnText,
                    fontSize: '12px',
                    cursor: 'pointer',
                  },
                },
                '重试',
              ),
            )
          : null,

        manageError
          ? h(
              'div',
              {
                role: 'alert',
                style: {
                  marginTop: '12px',
                  padding: '9px 12px',
                  borderRadius: '10px',
                  border: `1px solid ${theme.warnBorder}`,
                  background: theme.warnBg,
                  color: theme.warnText,
                  fontSize: '12.5px',
                },
              },
              manageError,
            )
          : null,

        manageNotice
          ? h(
              'div',
              {
                style: {
                  marginTop: '12px',
                  padding: '9px 12px',
                  borderRadius: '10px',
                  border: `1px solid ${theme.accentBorder}`,
                  background: theme.accentBg,
                  color: theme.text,
                  fontSize: '12.5px',
                },
              },
              manageNotice,
            )
          : null,

        // 底部分隔线 + 聊天显示模式快捷设置（immersive / inner_voice / debug）
        h(
          'div',
          {
            style: {
              marginTop: '16px',
              paddingTop: '14px',
              borderTop: `1px solid ${theme.divider}`,
            },
          },
          h(
            'div',
            {
              style: {
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: '12px',
                flexWrap: 'wrap',
              },
            },
            h(
              'div',
              null,
              h('div', { style: { fontSize: '13.5px', fontWeight: 600 } }, '聊天显示模式'),
              h(
                'div',
                { style: { fontSize: '12px', color: theme.muted, marginTop: '2px' } },
                CHAT_DISPLAY_MODES.find(m => m.id === chatMode)?.hint || '',
              ),
            ),
            h(
              'div',
              {
                role: 'radiogroup',
                'aria-label': '聊天显示模式',
                style: {
                  display: 'inline-flex',
                  padding: '3px',
                  borderRadius: '10px',
                  background: theme.subBg,
                  border: `1px solid ${theme.border}`,
                  gap: '2px',
                },
              },
              ...CHAT_DISPLAY_MODES.map((item) => {
                const active = chatMode === item.id
                return h(
                  'button',
                  {
                    key: item.id,
                    type: 'button',
                    role: 'radio',
                    'aria-checked': active,
                    'data-chat-display-mode': item.id,
                    onClick: () => handleChatModeChange(item.id),
                    style: {
                      padding: '5px 11px',
                      borderRadius: '7px',
                      border: 'none',
                      background: active ? theme.accentGrad : 'transparent',
                      color: active ? '#ffffff' : theme.muted,
                      fontSize: '12px',
                      fontWeight: active ? 600 : 500,
                      cursor: 'pointer',
                      whiteSpace: 'nowrap',
                    },
                  },
                  item.label,
                )
              }),
            ),
          ),

          // 侧边栏绑定图标显示开关
          h(
            'div',
            {
              style: {
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: '12px',
                flexWrap: 'wrap',
                marginTop: '14px',
                paddingTop: '12px',
                borderTop: `1px solid ${theme.divider}`,
              },
            },
            h(
              'div',
              null,
              h('div', { style: { fontSize: '13.5px', fontWeight: 600 } }, '侧边栏绑定图标'),
              h(
                'div',
                { style: { fontSize: '12px', color: theme.muted, marginTop: '2px' } },
                sidebarMarkEnabled ? '在左侧会话列表显示已接入相册的小图标。' : '已隐藏左侧会话列表中的相册小图标，不影响聊天发图。',
              ),
            ),
            h(
              'div',
              {
                role: 'radiogroup',
                'aria-label': '侧边栏绑定图标',
                style: {
                  display: 'inline-flex',
                  padding: '3px',
                  borderRadius: '10px',
                  background: theme.subBg,
                  border: `1px solid ${theme.border}`,
                  gap: '2px',
                },
              },
              ...[
                { id: 'show', label: '显示', value: true },
                { id: 'hide', label: '隐藏', value: false },
              ].map((opt) => {
                const active = sidebarMarkEnabled === opt.value
                return h(
                  'button',
                  {
                    key: opt.id,
                    type: 'button',
                    role: 'radio',
                    'aria-checked': active,
                    'data-sidebar-mark': opt.id,
                    onClick: () => handleSidebarMarkChange(opt.value),
                    style: {
                      padding: '5px 11px',
                      borderRadius: '7px',
                      border: 'none',
                      background: active ? theme.accentGrad : 'transparent',
                      color: active ? '#ffffff' : theme.muted,
                      fontSize: '12px',
                      fontWeight: active ? 600 : 500,
                      cursor: 'pointer',
                      whiteSpace: 'nowrap',
                    },
                  },
                  opt.label,
                )
              }),
            ),
          ),
        ),

        // 底部：关于与开源信息
        h(
          'div',
          {
            'data-tokilife-about': '1',
            style: {
              marginTop: '16px',
              paddingTop: '14px',
              borderTop: `1px solid ${theme.divider}`,
            },
          },
          h('div', { style: { fontSize: '13px', fontWeight: 600 } }, '关于与开源'),
          h(
            'div',
            {
              style: {
                fontSize: '12px',
                color: theme.muted,
                marginTop: '4px',
                lineHeight: 1.6,
              },
            },
            'TokiLife（朝夕见）是一款本地优先的 AI 角色视觉相册插件，照片与数据均保存在本机；人格、记忆与生活状态由宿主或上游插件管理。基于 MIT 协议开源。',
          ),
          h(
            'div',
            {
              style: {
                display: 'flex',
                alignItems: 'center',
                flexWrap: 'wrap',
                gap: '8px',
                marginTop: '10px',
              },
            },
            ...PROJECT_LINKS.map((link) =>
              h(
                'a',
                {
                  key: link.id,
                  href: link.href,
                  target: '_blank',
                  rel: 'noopener noreferrer',
                  'data-tokilife-link': link.id,
                  style: {
                    display: 'inline-flex',
                    alignItems: 'center',
                    padding: '5px 11px',
                    borderRadius: '8px',
                    border: `1px solid ${theme.border}`,
                    background: theme.subBg,
                    color: theme.text,
                    fontSize: '12px',
                    fontWeight: 500,
                    textDecoration: 'none',
                    whiteSpace: 'nowrap',
                  },
                },
                link.label,
              ),
            ),
          ),
        ),
      )
    }


    return {
      inject: ['slots'],
      apply(ctx) {
        currentSessionProvider = () => {
          try {
            const uiWorkspace = typeof ctx.get === 'function' ? ctx.get('uiWorkspace') : null
            const selected = uiWorkspace?.selection?.getSnapshot?.()
            if (!uiWorkspace?.selection?.getSnapshot) return uiWorkspace?.mainReference?.sessionId || ''
            if (selected && typeof selected.sessionId === 'string' && selected.sessionId && selected.subagentAddress === undefined) {
              return selected.sessionId
            }
          } catch {}
          return ''
        }
        ctx.effect?.(() => {
          document.addEventListener('load', onPhotoLoad, true)
          document.addEventListener('error', onPhotoError, true)
          guardDomImages(document.body)
          let unsubscribeMarks = null
          const syncMode = () => {
            if (currentSessionProvider()) {
              if (!unsubscribeMarks) unsubscribeMarks = subscribeBindingMarks(syncMode)
            } else if (unsubscribeMarks) {
              unsubscribeMarks()
              unsubscribeMarks = null
            }
            applyChatDisplayMode(document.body)
          }
          let unsubscribeSelection
          try {
            unsubscribeSelection = ctx.get?.('uiWorkspace')?.selection?.subscribe?.(syncMode)
          } catch {}
          syncMode()
          let observer = null
          if (typeof MutationObserver === 'function' && document.body) {
            observer = new MutationObserver((mutations) => {
              let hasElementMutation = false
              for (const m of mutations) {
                for (const added of m.addedNodes || []) {
                  if (added && added.nodeType === 1) {
                    guardDomImages(added)
                    hasElementMutation = true
                  }
                }
              }
              if (hasElementMutation || mutations.some(m => m.removedNodes?.length)) scheduleChatDisplaySync(syncMode)
            })
            observer.observe(document.body, { childList: true, subtree: true })
          }
          return () => {
            document.removeEventListener('load', onPhotoLoad, true)
            document.removeEventListener('error', onPhotoError, true)
            unsubscribeMarks?.()
            if (typeof unsubscribeSelection === "function") unsubscribeSelection()
            observer?.disconnect()
            if (chatSyncRaf !== null) {
              if (typeof window.cancelAnimationFrame === 'function') window.cancelAnimationFrame(chatSyncRaf)
              else clearTimeout(chatSyncRaf)
              chatSyncRaf = null
            }
            restoreChatNodes(document.body)
          }
        })
        const slots = ctx.get('slots')
        if (!slots) return
        slots.inject('settings.section', () =>
          slots.register(
            { name: 'settings.section', id: 'tokilife-virtual-life', order: 29, label: 'TokiLife' },
            () => h(Panel),
          ),
        )
        try {
          slots.inject('settings.section.icon', () =>
            slots.register(
              { name: 'settings.section.icon', id: 'tokilife-virtual-life' },
              (owner = {}) => h(SettingsSectionIcon, { size: owner?.size ?? 16 }),
            ),
          )
        } catch {}
        slots.inject('sidebar.session.row.trailing', () =>
          slots.register(
            { name: 'sidebar.session.row.trailing', id: 'tokilife.session-mark', order: 51 },
            SessionMark,
          ),
        )
      },
    }
  },
})
