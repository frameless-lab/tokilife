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
      if (!res.ok) throw new Error('HTTP ' + res.status)
      return res.json()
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
        hint: '隐藏思考过程、上下文注入、工具调用与预览占位提示，只保留角色正文与照片。',
      },
      {
        id: 'inner_voice',
        label: '心声模式',
        hint: '隐藏上下文注入、工具调用与预览占位提示，仅保留可展开的角色第一人称心声。',
      },
      {
        id: 'debug',
        label: '调试模式',
        hint: '完整展示 DSH 原生思考过程、上下文注入与工具调用明细，便于排查。',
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

    function hideChatNode(el) {
      if (!el || el.nodeType !== 1 || el.getAttribute?.(CHAT_HIDDEN_ATTR) === '1') return
      el.setAttribute(CHAT_HIDDEN_ATTR, '1')
      el.style?.setProperty?.('display', 'none', 'important')
    }

    function restoreChatNodes(root) {
      if (!root?.querySelectorAll) return
      const hidden = root.querySelectorAll(`[${CHAT_HIDDEN_ATTR}="1"]`)
      for (const el of hidden) {
        el.removeAttribute(CHAT_HIDDEN_ATTR)
        el.style?.removeProperty?.('display')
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
      if (mode === 'debug') return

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
    function scheduleChatDisplaySync() {
      if (chatSyncRaf !== null) return
      const run = () => {
        chatSyncRaf = null
        if (document.body) applyChatDisplayMode(document.body)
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

    function PluginCamera({ theme, cardStyle, ghostBtnStyle }) {
      const [profiles, setProfiles] = React.useState(null)
      const [message, setMessage] = React.useState('')
      const [busy, setBusy] = React.useState(false)
      const [photo, setPhoto] = React.useState('')
      const check = async () => {
        setBusy(true)
        try {
          const available = await imageGen.profiles()
          setProfiles(available)
          setMessage(available.length ? '' : '请先在插件中配置支持参考图的模型。')
        } catch {
          setProfiles([])
          setMessage('未检测到可用的插件工作台，仍可使用内置服务。')
        } finally { setBusy(false) }
      }
      React.useEffect(() => { check() }, [])
      const save = async data => {
        setBusy(true)
        try {
          const result = await requestJson('/gallery/plugin', 'POST', { data })
          if (!result.ok) throw new Error('import_failed')
          setPhoto('')
          setMessage('已存入工坊默认画廊。打开或刷新工坊即可预览并加入相册。')
        } catch {
          setPhoto(data)
          setMessage('已生成，导入失败。请检查本机工坊，重试导入不会重新生成。')
        } finally { setBusy(false) }
      }
      const submit = async event => {
        event.preventDefault()
        if (busy || photo) return
        const form = new FormData(event.currentTarget)
        const profile = profiles[Number(form.get('service'))]
        const files = [form.get('character'), form.get('scene')]
        if (files.some(f => !f.size || f.size > 8 * 1024 * 1024 || !/^image\/(png|jpeg|webp)$/.test(f.type))) {
          return setMessage('请选择两张不超过 8 MB 的 PNG、JPEG 或 WebP 图片。')
        }
        if (!window.confirm('将角色图、场景图和描述发送给 ' + profile.label + '（' +
          (profile.editModel || profile.model) + '）生成一张照片。可能产生费用，不计入自动拍照预算。确认继续？')) return
        setBusy(true)
        setMessage('正在拍摄，请保持面板打开…')
        try {
          const data = await imageGen.shoot(profile, String(form.get('prompt')).trim(), files)
          await save(data)
        } catch {
          setMessage('未能取得照片。请先检查插件图库与账单，系统未重试或切换服务。')
          setBusy(false)
        }
      }
      const field = { ...ghostBtnStyle, maxWidth: '100%', whiteSpace: 'normal', cursor: 'auto' }
      return h('details', { style: cardStyle },
        h('summary', { style: { cursor: 'pointer', fontWeight: 600 } },
          '插件拍照 · 实验功能', h('small', { style: { marginLeft: 12, color: theme.muted } },
            profiles === null ? '检测中…' : profiles.length ? 'dsh-image-gen 可用' : '暂无可用模型')),
        h('p', { style: { color: theme.muted } }, '复用 dsh-image-gen 的配置，仅手动生成。自动拍照仍使用内置服务。'),
        profiles?.length > 0 && h('form', { onSubmit: submit, style: { display: 'grid', gap: 10 } },
          h('select', { name: 'service', style: field, 'aria-label': '插件生图服务' },
            ...profiles.map((p, i) => h('option', { key: i, value: i }, p.label + ' · ' + (p.editModel || p.model)))),
          ...['character', 'scene'].map((name, i) => h('label', { key: name }, i ? '场景图　' : '角色穿搭图　',
            h('input', { type: 'file', required: true, name, accept: 'image/png,image/jpeg,image/webp' }))),
          h('textarea', { required: true, name: 'prompt', style: field, 'aria-label': '照片描述',
            defaultValue: '保留图一的角色和穿搭，在图二的场景中拍一张自然的日常照片。' }),
          h('button', { style: ghostBtnStyle, type: 'submit', disabled: busy || !!photo }, '手动拍一张')),
        h('p', { role: 'status' }, message),
        photo ? h('button', { style: ghostBtnStyle, disabled: busy, onClick: () => save(photo) }, '重试导入')
          : h('button', { style: ghostBtnStyle, disabled: busy, onClick: check }, '重新检测'))
    }

    function ShotHistory({ rep, theme, refresh }) {
      const today = rep.today
      if (!today) return h('p', { style: { color: theme.muted } }, '相册服务连接后可查看拍照记录')
      const rows = [...(rep.recent_tasks || [])].reverse()
      const origins = { automatic: '自动拍摄', album: '基础相册', studio: '工坊制作', 'dsh-image-gen': '插件制作' }
      const scenes = { desk: '书桌旁', sofa: '沙发旁', balcony: '阳台', kitchen: '厨房', bed: '床边',
        bedroom: '卧室', mirror: '镜前', gaming: '游戏', chores: '家务', outdoor: '户外', window: '窗边', dining: '餐桌旁', bathroom: '浴室' }
      const reasons = { repeat_scene: '重复场景姐妹图', missing_scene: '缺图补拍', sister_refusal: '被你磨得没办法 · 偷偷现拍了一张' }
      const charNameById = Object.fromEntries((rep.characters || []).map(c => [c.id, c.name]).filter(([id, name]) => id && name))
      const formatReason = row => {
        if (row.reason_kind === 'sister_refusal') {
          const who = charNameById[row.character_id] || '她'
          return `被你磨得没办法 · ${who}偷偷现拍了一张`
        }
        return row.reason_label || reasons[row.reason_kind] || (row.mode === 'try_on' ? '试穿补拍' : '缺图补拍')
      }
      const when = today.earliest_at * 1000
      const time = value => new Date(value).toLocaleString('zh-CN', {
        month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit',
      })
      const states = { queued: '等待拍摄', running: '拍摄中', passed: '已入相册', failed: '拍摄失败', rejected: '未通过筛选', cancelled: '已取消', unknown: '结果未确认，已暂停自动拍摄，请核对账单' }
      const formatModel = row => {
        if (row.model_label) return row.model_label
        if (!row.model) return ''
        if (/flash/i.test(row.model)) return '5.0 Flash'
        return row.model.replace(/^doubao-seedream-(\d)-(\d)-.*/, 'Seedream $1.$2')
      }
      return h('details', { style: { marginTop: 10, fontSize: 12, color: theme.muted, lineHeight: 1.9 } },
        h('summary', { style: { cursor: 'pointer' } },
          `生图记录与消费明细 · 今日 ${today.count || 0} 张 · 预估 ¥${Number(today.spent_cny || 0).toFixed(2)} / ¥${rep.config.max_daily_cny}`),
        h('button', { type: 'button', onClick: refresh, style: { background: 'none', padding: 0,
          border: 0, color: theme.accent, cursor: 'pointer' } }, '刷新记录'),
        when ? h('div', null, when > Date.now() ? '最早可再次申请 ' + time(when) : '已过拍照间隔，仍需满足单张预算') : null,
        h('div', null, '申请时预留预算，包含失败及未入选的任务。实际费用以服务商账单为准。'),
        rep.recent_shares?.length > 0 && h('strong', null, '最近分享'),
        ...(rep.recent_shares || []).map((row, i) => h('div', { key: i },
          [time(row.at), origins[row.origin] || '历史照片', scenes[row.scene]].filter(Boolean).join(' · '))),
        h('strong', { style: { display: 'block', marginTop: 4 } }, '生图消费明细'),
        !rows.length && '暂无自动生图消费记录',
        ...rows.map(row => h('div', { key: row.task_id, style: { borderTop: '1px solid ' + theme.border, padding: '2px 0' } },
          [
            time(row.created_at),
            formatReason(row),
            scenes[row.scene_tag],
            formatModel(row),
            '¥' + Number(row.estimated_cny || 0).toFixed(2),
            states[row.status] || '状态未知',
          ].filter(Boolean).join(' · '))))
    }

    function Panel() {
      const isDark = useHostDarkMode()
      const theme = React.useMemo(() => getTheme(isDark), [isDark])

      const [status, setStatus] = React.useState({
        coreBaseUrl: 'http://127.0.0.1:7866',
        studioUrl: '',
        allowMedia: true,
        coreHealthy: null,
        coreAuth: null,
        assetsReady: null,
        version: '0.2.0-poc.1',
      })
      const [replenish, setReplenish] = React.useState({
        loaded: false,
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
        today: null,
      })
      const [showKeyForm, setShowKeyForm] = React.useState(false)
      const [showEnableConfirm, setShowEnableConfirm] = React.useState(false)
      const [apiKeyDraft, setApiKeyDraft] = React.useState('')
      const [savingRep, setSavingRep] = React.useState(false)
      const [launchingStudio, setLaunchingStudio] = React.useState(false)
      const [startingCore, setStartingCore] = React.useState(false)
      const [repMsg, setRepMsg] = React.useState('')
      const [probing, setProbing] = React.useState(false)
      const [msg, setMsg] = React.useState('')
      const [chatDisplayMode, setChatDisplayMode] = React.useState(readChatDisplayMode)

      const onChangeChatDisplayMode = (nextMode) => {
        const applied = writeChatDisplayMode(nextMode)
        setChatDisplayMode(applied)
      }

      const PRESET_MAP = {
        conservative: { label: '偶尔拍拍 · 2张/天', max_daily_count: 2, min_interval_minutes: 120, max_daily_cny: 1.0 },
        standard: { label: '日常记录 · 5张/天', max_daily_count: 5, min_interval_minutes: 60, max_daily_cny: 2.0 },
        frequent: { label: '爱分享 · 10张/天', max_daily_count: 10, min_interval_minutes: 30, max_daily_cny: 4.0 },
        custom: { label: '自定义' },
      }

      const loadStatus = React.useCallback(async () => {
        try {
          const data = await requestJson('/probe', 'POST', {})
          setStatus((prev) => ({ ...prev, ...data }))
        } catch {
          try {
            const data = await requestJson('/status')
            setStatus((prev) => ({ ...prev, ...data }))
          } catch (err) {
            setMsg('读取状态失败：' + (err?.message || err))
          }
        }
        try {
          const rep = await requestJson('/replenish')
          setReplenish((prev) => ({
            ...prev,
            loaded: true,
            has_api_key: Boolean(rep.has_api_key),
            api_key_masked: rep.api_key_masked || '',
            config: { ...prev.config, ...(rep.config || {}) },
            today: rep.today,
            recent_tasks: rep.recent_tasks || [],
            recent_shares: rep.recent_shares || [],
            active_character_id: rep.active_character_id || prev.active_character_id || '',
            characters: Array.isArray(rep.characters) ? rep.characters : (prev.characters || []),
          }))
        } catch {
          // Keep defaults if offline
        }
      }, [])

      React.useEffect(() => {
        loadStatus()
      }, [loadStatus])

      const saveReplenish = async (payload, successText) => {
        setSavingRep(true)
        setRepMsg('')
        try {
          const data = await requestJson('/replenish/config', 'POST', payload)
          if (!data.ok) {
            setRepMsg(data.error || '保存失败')
            return
          }
          setReplenish((prev) => ({
            ...prev,
            loaded: true,
            has_api_key: Boolean(data.has_api_key),
            api_key_masked: data.api_key_masked || '',
            config: { ...prev.config, ...(data.config || {}) },
            today: data.today,
            recent_tasks: data.recent_tasks || [],
            recent_shares: data.recent_shares || [],
          }))
          setRepMsg(successText || '已保存拍照设置')
        } catch (err) {
          setRepMsg('保存失败：' + (err?.message || err))
        } finally {
          setSavingRep(false)
        }
      }

      const commitReplenishToggle = async (next) => {
        setShowEnableConfirm(false)
        await saveReplenish(
          {
            enabled: next,
            preset: replenish.config.preset,
            max_daily_count: Number(replenish.config.max_daily_count) || 2,
            min_interval_minutes: Number(replenish.config.min_interval_minutes) || 120,
            max_daily_cny: Number(replenish.config.max_daily_cny) || 1.0,
            acknowledged_billing: next,
          },
          next ? '已开启自动拍照' : '已关闭自动拍照',
        )
      }

      const onToggleReplenish = async () => {
        if (!replenish.has_api_key) {
          setShowKeyForm(true)
          setRepMsg('请先配置有效的火山方舟 API Key')
          return
        }
        const next = !replenish.config.enabled
        if (next) {
          setShowEnableConfirm(true)
          return
        }
        await commitReplenishToggle(false)
      }

      const onSaveApiKey = async (clear = false) => {
        const keyVal = clear ? '' : apiKeyDraft.trim()
        if (!clear && !keyVal) {
          setRepMsg('请输入火山方舟 API Key，或点击「清空 Key」')
          return
        }
        await saveReplenish(
          { api_key: keyVal },
          clear ? '已清空本地 API Key（自动拍照已暂停）' : 'API Key 已保存至本机私有配置',
        )
        setApiKeyDraft('')
        if (!clear) setShowKeyForm(false)
      }

      const applyPreset = (presetKey) => {
        const vals = PRESET_MAP[presetKey]
        setReplenish((prev) => ({
          ...prev,
          config: {
            ...prev.config,
            preset: presetKey,
            ...(vals && presetKey !== 'custom'
              ? {
                  max_daily_count: vals.max_daily_count,
                  min_interval_minutes: vals.min_interval_minutes,
                  max_daily_cny: vals.max_daily_cny,
                }
              : {}),
          },
        }))
      }

      const onOpenStudio = async () => {
        const fallbackUrl = status.studioUrl || 'http://127.0.0.1:7865'
        setLaunchingStudio(true)
        setMsg('正在检查并静默启动 TokiLife Studio 工坊...')
        try {
          const data = await requestJson('/studio/ensure', 'POST', {})
          const targetUrl = data.url || fallbackUrl
          if (data.ok) {
            setMsg(data.started ? 'Studio 工坊已在后台静默启动' : 'Studio 工坊已就绪')
            window.open(targetUrl, '_blank', 'noopener,noreferrer')
          } else {
            setMsg(data.error || '未能自动启动 Studio 工坊')
          }
        } catch (err) {
          setMsg('自动启动失败（若刚更新插件请重启 DSH）：' + (err?.message || err))
          window.open(fallbackUrl, '_blank', 'noopener,noreferrer')
        } finally {
          setLaunchingStudio(false)
        }
      }

      const onToggle = async () => {
        const next = !status.allowMedia
        try {
          const data = await requestJson('/toggle', 'POST', { allowMedia: next })
          setStatus((prev) => ({ ...prev, allowMedia: Boolean(data.allowMedia) }))
          setMsg(next ? '已开启分享日常照片' : '已暂停分享日常照片（不影响对话与记忆）')
        } catch (err) {
          setMsg('切换失败：' + (err?.message || err))
        }
      }

      const onProbeOrStartAlbum = async () => {
        if (probing || startingCore) return
        if (status.coreHealthy === false) {
          setStartingCore(true)
          setMsg('正在后台静默启动相册服务...')
          try {
            const data = await requestJson('/core/ensure', 'POST', {})
            setStatus((prev) => ({ ...prev, ...data }))
            if (data.ok) {
              setMsg(data.started ? '相册服务已在后台静默启动' : '相册服务已就绪')
              loadStatus()
            } else {
              setMsg(data.error || '未能自动启动相册服务')
            }
          } catch (err) {
            setMsg('启动相册服务失败（若刚更新插件请重启 DSH）：' + (err?.message || err))
          } finally {
            setStartingCore(false)
          }
          return
        }
        setProbing(true)
        setMsg('')
        try {
          const data = await requestJson('/probe', 'POST', {})
          setStatus((prev) => ({ ...prev, ...data }))
          if (data.coreAuth === 'ok') {
            setMsg('相册服务连通正常')
          } else if (data.coreAuth === 'unauthorized') {
            setMsg('相册服务在线，但缺少授权凭据：请检查凭据或插件配置')
          } else if (data.coreHealthy) {
            setMsg('相册服务有响应但状态异常（HTTP ' + (data.coreStatus ?? '?') + '）')
          } else {
            setMsg('相册服务尚未启动，再次点击状态胶囊可在后台静默拉起')
          }
        } catch (err) {
          setMsg('检测失败：' + (err?.message || err))
        } finally {
          setProbing(false)
        }
      }

      const cardStyle = {
        padding: '16px 18px',
        borderRadius: '12px',
        border: `1px solid ${theme.border}`,
        background: theme.cardBg,
        marginBottom: '12px',
        transition: 'background 0.2s ease, border-color 0.2s ease',
      }

      const ghostBtnStyle = {
        padding: '5px 11px',
        borderRadius: '8px',
        fontSize: '12px',
        border: `1px solid ${theme.borderStrong}`,
        background: 'transparent',
        color: theme.text,
        cursor: 'pointer',
        textDecoration: 'none',
        display: 'inline-flex',
        alignItems: 'center',
        gap: '5px',
      }

      const metricBoxStyle = {
        display: 'flex',
        flexDirection: 'column',
        gap: '4px',
        padding: '8px 10px',
        borderRadius: '9px',
        border: `1px solid ${theme.border}`,
        background: theme.subBg,
        minWidth: '108px',
        flex: '1 1 110px',
      }

      const metricInputRowStyle = {
        display: 'flex',
        alignItems: 'center',
        gap: '5px',
      }

      const metricInputStyle = {
        width: '100%',
        minWidth: '42px',
        padding: '3px 6px',
        borderRadius: '6px',
        border: `1px solid ${theme.border}`,
        background: theme.inputBg,
        color: theme.text,
        fontSize: '13px',
        fontWeight: 600,
      }

      const albumServiceLabel = startingCore
        ? '相册服务启动中...'
        : probing
          ? '相册服务检测中...'
          : status.coreHealthy === true
            ? (status.coreAuth === 'unauthorized' ? '相册服务在线（待授权）' : '相册服务在线')
            : status.coreHealthy === false
              ? '相册服务未启动 · 点击启动'
              : '相册服务检测中...'

      const replenishOn = Boolean(replenish.has_api_key && replenish.config.enabled)

      const onSwitchCharacter = async (nextCid) => {
        if (!nextCid) return
        try {
          const data = await requestJson('/character/active', 'POST', { character_id: nextCid })
          if (data.ok) {
            setReplenish(prev => ({
              ...prev,
              active_character_id: data.active_character_id || nextCid,
              characters: Array.isArray(data.characters) ? data.characters : prev.characters,
            }))
            setMsg('已切换当前生效角色：' + (data.active_character_id || nextCid))
          } else {
            setMsg(data.error || data.detail || '切换角色失败')
          }
        } catch (err) {
          setMsg('切换角色失败：' + (err?.message || err))
        }
      }

      const activeCharList = Array.isArray(replenish.characters) ? replenish.characters : []
      const activeCharId = replenish.active_character_id || status.characterId || 'dafeyu'
      const activeCharRow = activeCharList.find(c => c.id === activeCharId)

      return h(
        'div',
        { style: { maxWidth: '720px', padding: '6px 4px 12px', lineHeight: 1.5, color: theme.text } },

        // 1. 品牌 Hero 卡（时眠猫 Logo + Studio 主按钮 + 内联状态栏）
        h(
          'div',
          { style: { ...cardStyle, background: theme.heroBg } },
          h(
            'div',
            {
              style: {
                display: 'flex',
                justifyContent: 'space-between',
                alignItems: 'center',
                gap: '14px',
                flexWrap: 'wrap',
              },
            },
            h(
              'div',
              { style: { display: 'flex', alignItems: 'center', gap: '12px' } },
              h(TokiLogo, { size: 44 }),
              h(
                'div',
                null,
                h(
                  'div',
                  { style: { display: 'flex', alignItems: 'baseline', gap: '6px', flexWrap: 'wrap' } },
                  h('span', { style: { fontSize: '17px', fontWeight: 700, letterSpacing: '-0.01em' } }, 'TokiLife'),
                  h('span', { style: { fontSize: '13px', fontWeight: 600, color: theme.warm } }, '· 朝夕见'),
                ),
                h(
                  'div',
                  { style: { fontSize: '12.5px', color: theme.muted, marginTop: '2px' } },
                  '让陪伴拥有自己的日常与相册',
                ),
              ),
            ),
            h(
              'button',
              {
                type: 'button',
                disabled: launchingStudio,
                onClick: onOpenStudio,
                style: {
                  display: 'inline-flex',
                  alignItems: 'center',
                  gap: '7px',
                  padding: '8px 15px',
                  borderRadius: '9px',
                  border: 'none',
                  background: theme.accentGrad,
                  color: '#ffffff',
                  fontWeight: 600,
                  fontSize: '13px',
                  cursor: launchingStudio ? 'wait' : 'pointer',
                  whiteSpace: 'nowrap',
                  boxShadow: theme.isDark ? '0 4px 14px rgba(59,130,246,0.32)' : '0 4px 12px rgba(37,99,235,0.22)',
                },
              },
              h(SparkleIcon, { size: 13, color: '#ffffff' }),
              launchingStudio ? '正在启动 Studio...' : '打开 Studio 工坊 ↗',
            ),
          ),
          h(
            'div',
            {
              style: {
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: '8px',
                flexWrap: 'wrap',
                marginTop: '14px',
                paddingTop: '12px',
                borderTop: `1px solid ${theme.divider}`,
              },
            },
            h(
              'div',
              { style: { display: 'flex', gap: '8px', flexWrap: 'wrap', alignItems: 'center' } },
              h(StatusBadge, {
                ok: status.coreHealthy === true && status.coreAuth === 'ok',
                label: albumServiceLabel,
                theme,
                onClick: onProbeOrStartAlbum,
                title: status.coreHealthy === false ? '点击在后台静默启动相册服务' : '点击重新检测相册服务状态',
              }),
              h(StatusBadge, {
                ok: status.assetsReady === true,
                label: status.assetsReady === true ? '基础图库就绪' : '图库待确认',
                theme,
              }),
              activeCharList.length > 1
                ? h(
                    'select',
                    {
                      value: activeCharId,
                      onChange: e => onSwitchCharacter(e.target.value),
                      'aria-label': '切换当前生效角色',
                      style: {
                        fontSize: '12px',
                        padding: '4px 10px',
                        borderRadius: '999px',
                        border: '1px solid ' + theme.border,
                        background: theme.pillBg,
                        color: theme.text,
                        cursor: 'pointer',
                      },
                    },
                    ...activeCharList.map(c =>
                      h('option', { key: c.id, value: c.id }, `${c.name || c.id}（${c.total_assets ?? 0}张）`),
                    ),
                  )
                : h(StatusBadge, {
                    ok: activeCharRow ? activeCharRow.ready !== false : true,
                    label: `当前角色：${activeCharRow?.name || activeCharId}`,
                    theme,
                    title: activeCharRow?.readiness_hint || '',
                  }),
            ),
            h('span', { style: { fontSize: '11.5px', color: theme.quiet } }, 'v' + (status.version || '0.2.0-poc.1')),
          ),
          msg
            ? h('div', { style: { fontSize: '12px', marginTop: '8px', color: theme.muted } }, msg)
            : null,
        ),

        h(PluginCamera, { theme, cardStyle, ghostBtnStyle }),

        // 2. 分享日常照片总开关
        h(
          'div',
          { style: cardStyle },
          h(
            'div',
            {
              style: {
                display: 'flex',
                justifyContent: 'space-between',
                alignItems: 'center',
                gap: '14px',
              },
            },
            h(
              'div',
              null,
              h('div', { style: { fontWeight: 600, fontSize: '14px' } }, '分享日常照片'),
              h(
                'div',
                { style: { fontSize: '12px', color: theme.muted, marginTop: '2px' } },
                '聊天时根据时间、穿搭和场景分享照片。关闭后仍可正常聊天，记忆不受影响。',
              ),
            ),
            h(SwitchToggle, {
              checked: status.allowMedia,
              onClick: onToggle,
              title: status.allowMedia ? '点击暂停分享日常照片' : '点击开启分享日常照片',
              theme,
              onLabel: '已开启',
              offLabel: '已暂停',
            }),
          ),
        ),

        // 2.5 聊天显示模式（沉浸 / 心声 / 调试）
        h(
          'div',
          { style: cardStyle },
          h(
            'div',
            {
              style: {
                display: 'flex',
                justifyContent: 'space-between',
                alignItems: 'center',
                gap: '12px',
                flexWrap: 'wrap',
              },
            },
            h(
              'div',
              null,
              h('div', { style: { fontWeight: 600, fontSize: '14px' } }, '聊天显示模式'),
              h(
                'div',
                { style: { fontSize: '12px', color: theme.muted, marginTop: '2px' } },
                (CHAT_DISPLAY_MODES.find(m => m.id === chatDisplayMode) || CHAT_DISPLAY_MODES[0]).hint,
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
                  borderRadius: '9px',
                  border: `1px solid ${theme.border}`,
                  background: theme.subBg,
                  gap: '3px',
                },
              },
              ...CHAT_DISPLAY_MODES.map((m) => {
                const active = chatDisplayMode === m.id
                return h(
                  'button',
                  {
                    key: m.id,
                    type: 'button',
                    role: 'radio',
                    'aria-checked': active,
                    onClick: () => onChangeChatDisplayMode(m.id),
                    style: {
                      padding: '5px 11px',
                      borderRadius: '7px',
                      border: 'none',
                      fontSize: '12px',
                      fontWeight: active ? 600 : 500,
                      cursor: 'pointer',
                      whiteSpace: 'nowrap',
                      background: active ? theme.accentGrad : 'transparent',
                      color: active ? '#ffffff' : theme.muted,
                      transition: 'all 0.15s ease',
                    },
                  },
                  m.label,
                )
              }),
            ),
          ),
        ),

        // 3. 自动记录新日常
        h(
          'div',
          { style: cardStyle },
          h(
            'div',
            {
              style: {
                display: 'flex',
                justifyContent: 'space-between',
                alignItems: 'center',
                gap: '14px',
              },
            },
            h(
              'div',
              null,
              h(
                'div',
                { style: { display: 'inline-flex', alignItems: 'center', gap: '6px', fontWeight: 600, fontSize: '14px' } },
                h(SparkleIcon, { size: 14, color: theme.accent }),
                '自动记录新日常',
              ),
              h(
                'div',
                { style: { fontSize: '12px', color: theme.muted, marginTop: '2px' } },
                '相册缺少合适的照片时，TA 会在后台拍摄，留到下次聊天时分享。',
              ),
            ),
            h(SwitchToggle, {
              checked: replenishOn,
              disabled: savingRep,
              onClick: onToggleReplenish,
              title: replenish.has_api_key
                ? (replenishOn ? '点击关闭自动拍照' : '点击开启自动拍照')
                : '请先配置内置生图服务',
              theme,
              onLabel: '已开启',
              offLabel: '已关闭',
            }),
          ),

          // 内嵌 API Key 状态条
          h(
            'div',
            {
              style: {
                display: 'flex',
                justifyContent: 'space-between',
                alignItems: 'center',
                gap: '8px',
                flexWrap: 'wrap',
                marginTop: '12px',
                padding: '9px 11px',
                borderRadius: '9px',
                border: `1px solid ${theme.border}`,
                background: theme.subBg,
              },
            },
            h(
              'div',
              { style: { display: 'flex', gap: '8px', flexWrap: 'wrap', alignItems: 'center' } },
              h(StatusBadge, {
                ok: replenish.has_api_key,
                label: replenish.has_api_key
                  ? `火山方舟 · 已配置 (${replenish.api_key_masked || '****'})`
                  : '火山方舟 · 未配置',
                theme,
              }),
              h(
                'span',
                { style: { fontSize: '12px', color: theme.muted } },
                replenish.today ? `今日已申请 ${replenish.today.count} / ${replenish.config.max_daily_count} 张` : "记录暂不可用",
              ),
            ),
            h(
              'button',
              {
                type: 'button',
                onClick: () => setShowKeyForm((v) => !v),
                style: ghostBtnStyle,
              },
              showKeyForm ? '收起' : (replenish.has_api_key ? '更换 / 清空 Key' : '配置 API Key'),
            ),
          ),

          h(ShotHistory, { rep: replenish, theme, refresh: async () => {
            try {
              const latest = await requestJson('/replenish')
              setReplenish(prev => ({ ...prev, today: latest.today, recent_shares: latest.recent_shares,
                recent_tasks: latest.recent_tasks }))
            } catch { setRepMsg('暂时无法更新拍照记录') }
          } }),
          showKeyForm
            ? h(
                'div',
                {
                  style: {
                    display: 'flex',
                    gap: '8px',
                    flexWrap: 'wrap',
                    marginTop: '8px',
                    padding: '10px',
                    borderRadius: '9px',
                    background: theme.subBg,
                    border: `1px solid ${theme.border}`,
                  },
                },
                h('input', {
                  type: 'password',
                  value: apiKeyDraft,
                  onChange: (e) => setApiKeyDraft(e.target.value),
                  placeholder: '粘贴火山方舟 ARK API Key（仅保存在本机私有配置）',
                  style: {
                    flex: '1 1 220px',
                    padding: '6px 10px',
                    borderRadius: '7px',
                    border: `1px solid ${theme.borderStrong}`,
                    background: theme.inputBg,
                    color: theme.text,
                    fontSize: '12px',
                  },
                }),
                h(
                  'button',
                  {
                    type: 'button',
                    disabled: savingRep,
                    onClick: () => onSaveApiKey(false),
                    style: {
                      padding: '6px 13px',
                      borderRadius: '7px',
                      border: 'none',
                      background: theme.accentGrad,
                      color: '#ffffff',
                      fontSize: '12px',
                      fontWeight: 600,
                      cursor: 'pointer',
                    },
                  },
                  '保存 Key',
                ),
                replenish.has_api_key
                  ? h(
                      'button',
                      {
                        type: 'button',
                        disabled: savingRep,
                        onClick: () => onSaveApiKey(true),
                        style: ghostBtnStyle,
                      },
                      '清空 Key',
                    )
                  : null,
              )
            : null,

          // 红字费用提醒
          h(
            'div',
            {
              style: {
                marginTop: '11px',
                padding: '8px 11px',
                borderRadius: '8px',
                background: theme.warnBg,
                border: `1px solid ${theme.warnBorder}`,
                fontSize: '12px',
                color: theme.warnText,
                lineHeight: 1.5,
              },
            },
            `自动拍照使用火山方舟，可能产生费用。每 30 分钟最多申请 2 张，达到频率或预估预算上限后仅使用已有照片。保存密钥不会开启自动拍照。`,
          ),

          // 频率档位胶囊
          h(
            'div',
            { style: { display: 'flex', gap: '6px', flexWrap: 'wrap', alignItems: 'center', marginTop: '12px' } },
            h('span', { style: { fontSize: '12px', color: theme.muted, marginRight: '2px' } }, '拍照节奏'),
            ...Object.entries(PRESET_MAP).map(([key, item]) => {
              const active = replenish.config.preset === key
              return h(
                'button',
                {
                  key,
                  type: 'button',
                  onClick: () => applyPreset(key),
                  style: {
                    padding: '4px 11px',
                    borderRadius: '999px',
                    fontSize: '12px',
                    cursor: 'pointer',
                    border: `1px solid ${active ? theme.accentBorder : theme.border}`,
                    background: active ? theme.accentBg : 'transparent',
                    color: active ? theme.accent : theme.muted,
                    fontWeight: active ? 600 : 400,
                    transition: 'all 0.15s ease',
                  },
                },
                item.label,
              )
            }),
          ),

          // 三格整齐数字仪表 + 保存按钮
          h(
            'div',
            { style: { display: 'flex', gap: '8px', flexWrap: 'wrap', alignItems: 'stretch', marginTop: '10px' } },
            h(
              'div',
              { style: metricBoxStyle },
              h('span', { style: { fontSize: '11px', color: theme.quiet } }, '每天最多拍'),
              h(
                'div',
                { style: metricInputRowStyle },
                h('input', {
                  type: 'number',
                  min: 1,
                  max: 50,
                  value: replenish.config.max_daily_count,
                  onChange: (e) =>
                    setReplenish((prev) => ({
                      ...prev,
                      config: { ...prev.config, preset: 'custom', max_daily_count: Number(e.target.value) || 1 },
                    })),
                  style: metricInputStyle,
                }),
                h('span', { style: { fontSize: '12px', color: theme.muted, whiteSpace: 'nowrap' } }, '张'),
              ),
            ),
            h(
              'div',
              { style: metricBoxStyle },
              h('span', { style: { fontSize: '11px', color: theme.quiet } }, '至少间隔'),
              h(
                'div',
                { style: metricInputRowStyle },
                h('input', {
                  type: 'number',
                  min: 5,
                  max: 1440,
                  value: replenish.config.min_interval_minutes,
                  onChange: (e) =>
                    setReplenish((prev) => ({
                      ...prev,
                      config: { ...prev.config, preset: 'custom', min_interval_minutes: Number(e.target.value) || 5 },
                    })),
                  style: metricInputStyle,
                }),
                h('span', { style: { fontSize: '12px', color: theme.muted, whiteSpace: 'nowrap' } }, '分钟'),
              ),
            ),
            h(
              'div',
              { style: metricBoxStyle },
              h('span', { style: { fontSize: '11px', color: theme.quiet } }, '每天预算上限'),
              h(
                'div',
                { style: metricInputRowStyle },
                h('span', { style: { fontSize: '12px', color: theme.muted } }, '¥'),
                h('input', {
                  type: 'number',
                  min: 0.1,
                  max: 100,
                  step: 0.1,
                  value: replenish.config.max_daily_cny,
                  onChange: (e) =>
                    setReplenish((prev) => ({
                      ...prev,
                      config: { ...prev.config, preset: 'custom', max_daily_cny: Number(e.target.value) || 0.1 },
                    })),
                  style: metricInputStyle,
                }),
              ),
            ),
            h(
              'button',
              {
                type: 'button',
                disabled: savingRep,
                onClick: () =>
                  saveReplenish(
                    {
                      preset: replenish.config.preset,
                      max_daily_count: Number(replenish.config.max_daily_count) || 2,
                      min_interval_minutes: Number(replenish.config.min_interval_minutes) || 120,
                      max_daily_cny: Number(replenish.config.max_daily_cny) || 1.0,
                    },
                    '已保存拍照频率设置',
                  ),
                style: {
                  padding: '8px 14px',
                  borderRadius: '9px',
                  border: `1px solid ${theme.borderStrong}`,
                  background: theme.pillBg,
                  color: theme.text,
                  fontSize: '12.5px',
                  fontWeight: 600,
                  cursor: savingRep ? 'wait' : 'pointer',
                  whiteSpace: 'nowrap',
                },
              },
              savingRep ? '保存中...' : '保存拍照频率',
            ),
          ),

          repMsg
            ? h('div', { style: { fontSize: '12px', marginTop: '9px', color: theme.muted } }, repMsg)
            : null,
        ),

        // 4. 清爽去边框页脚
        h(
          'div',
          {
            style: {
              padding: '6px 4px 0',
              fontSize: '12px',
              color: theme.quiet,
              display: 'flex',
              flexDirection: 'column',
              gap: '8px',
            },
          },
          h('div', null, '默认大肥鱼形象为社区共创免费演示素材（CC BY-NC-SA），支持在 Studio 工坊一键替换。'),
          h(
            'div',
            { style: { display: 'flex', gap: '8px', flexWrap: 'wrap' } },
            h('a', { href: 'https://github.com/minedalang/feiyu-virtual-life', target: '_blank', rel: 'noopener noreferrer', style: ghostBtnStyle }, '项目仓库 ↗'),
            h('a', { href: 'https://creativecommons.org/licenses/by-nc-sa/4.0/', target: '_blank', rel: 'noopener noreferrer', style: ghostBtnStyle }, '素材版权声明 ↗'),
            h('a', { href: 'https://github.com/minedalang', target: '_blank', rel: 'noopener noreferrer', style: ghostBtnStyle }, '作者主页 ↗'),
          ),
        ),

        // 5. 融入时眠猫 Logo 与星芒元素的双主题确认弹窗
        showEnableConfirm
          ? h(
              'div',
              {
                role: 'dialog',
                'aria-modal': 'true',
                onClick: (e) => {
                  if (e.target === e.currentTarget) setShowEnableConfirm(false)
                },
                style: {
                  position: 'fixed',
                  inset: 0,
                  zIndex: 9999,
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'center',
                  padding: '16px',
                  background: theme.modalVeil,
                  backdropFilter: 'blur(5px)',
                },
              },
              h(
                'div',
                {
                  style: {
                    width: '100%',
                    maxWidth: '430px',
                    padding: '20px',
                    borderRadius: '14px',
                    background: theme.modalBg,
                    border: `1px solid ${theme.borderStrong}`,
                    boxShadow: theme.modalShadow,
                    color: theme.text,
                  },
                },
                // 弹窗顶部：时眠猫 Logo + 标题 + 副标 + 关闭
                h(
                  'div',
                  { style: { display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', gap: '10px', marginBottom: '14px' } },
                  h(
                    'div',
                    { style: { display: 'flex', alignItems: 'center', gap: '11px' } },
                    h(TokiLogo, { size: 34 }),
                    h(
                      'div',
                      null,
                      h('div', { style: { fontSize: '15px', fontWeight: 700, lineHeight: 1.3 } }, '要开启后台自动拍日常照吗？'),
                      h('div', { style: { fontSize: '11.5px', color: theme.muted, marginTop: '2px' } }, 'TokiLife · 朝夕见 进阶体验'),
                    ),
                  ),
                  h(
                    'button',
                    {
                      type: 'button',
                      onClick: () => setShowEnableConfirm(false),
                      'aria-label': '关闭',
                      style: {
                        background: 'transparent',
                        border: 'none',
                        color: theme.quiet,
                        fontSize: '19px',
                        cursor: 'pointer',
                        lineHeight: 1,
                        padding: '2px 4px',
                      },
                    },
                    '×',
                  ),
                ),

                // 费用红字提示盒
                h(
                  'div',
                  {
                    style: {
                      padding: '10px 12px',
                      borderRadius: '9px',
                      background: theme.warnBg,
                      border: `1px solid ${theme.warnBorder}`,
                      color: theme.warnText,
                      fontSize: '12.5px',
                      lineHeight: 1.55,
                      marginBottom: '12px',
                    },
                  },
                  '开启后，当某个场景的照片都看过或还没有库存时，后台会自动使用你的火山方舟额度生成新照片，这会消耗你的 API 额度并产生费用。',
                ),

                // 三枚安全上限胶囊
                h(
                  'div',
                  { style: { display: 'flex', gap: '6px', flexWrap: 'wrap', marginBottom: '10px' } },
                  ...[
                    `最多 ${replenish.config.max_daily_count} 张/天`,
                    `间隔 ≥ ${replenish.config.min_interval_minutes} 分钟`,
                    `每日预估预算 ¥${replenish.config.max_daily_cny}`,
                  ].map((label) =>
                    h(
                      'span',
                      {
                        key: label,
                        style: {
                          padding: '3px 9px',
                          borderRadius: '999px',
                          fontSize: '11.5px',
                          fontWeight: 600,
                          background: theme.pillBg,
                          border: `1px solid ${theme.border}`,
                          color: theme.text,
                        },
                      },
                      label,
                    ),
                  ),
                ),

                h(
                  'div',
                  { style: { fontSize: '12px', color: theme.muted, lineHeight: 1.6, marginBottom: '18px' } },
                  '拍照在后台悄悄进行，不会让你等回复；拍得好才会收进相册，也不会上传你们的聊天记录。',
                ),

                // 弹窗底部操作按钮（带星芒元素）
                h(
                  'div',
                  { style: { display: 'flex', justifyContent: 'flex-end', gap: '8px' } },
                  h(
                    'button',
                    {
                      type: 'button',
                      onClick: () => setShowEnableConfirm(false),
                      style: { ...ghostBtnStyle, padding: '7px 14px', fontSize: '12.5px' },
                    },
                    '再想想',
                  ),
                  h(
                    'button',
                    {
                      type: 'button',
                      disabled: savingRep,
                      onClick: () => commitReplenishToggle(true),
                      style: {
                        display: 'inline-flex',
                        alignItems: 'center',
                        gap: '6px',
                        padding: '7px 15px',
                        borderRadius: '8px',
                        border: 'none',
                        background: theme.accentGrad,
                        color: '#ffffff',
                        fontSize: '12.5px',
                        fontWeight: 600,
                        cursor: savingRep ? 'wait' : 'pointer',
                        boxShadow: theme.isDark ? '0 4px 14px rgba(59,130,246,0.32)' : '0 4px 12px rgba(37,99,235,0.22)',
                      },
                    },
                    h(SparkleIcon, { size: 12, color: '#ffffff' }),
                    savingRep ? '开启中...' : '好的，开启',
                  ),
                ),
              ),
            )
          : null,
      )
    }

    return {
      inject: ['slots'],
      apply(ctx) {
        ctx.effect?.(() => {
          document.addEventListener('load', onPhotoLoad, true)
          document.addEventListener('error', onPhotoError, true)
          guardDomImages(document.body)
          applyChatDisplayMode(document.body)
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
              if (hasElementMutation) scheduleChatDisplaySync()
            })
            observer.observe(document.body, { childList: true, subtree: true })
          }
          return () => {
            document.removeEventListener('load', onPhotoLoad, true)
            document.removeEventListener('error', onPhotoError, true)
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
      },
    }
  },
})
