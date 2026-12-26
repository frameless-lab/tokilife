// V12-POLISH-04: Chat access preview cleaning/search/unbind details,
// album policy deduplication/toast/dimming/custom presets,
// and system settings jargon cleanup.
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import { jsonResponse, loadConsoleApp } from './ux01-console-harness.js'

const repoRoot = path.resolve(import.meta.dirname, '../../..')
const staticDir = path.join(repoRoot, 'internal', 'manage', 'webui', 'static')

function makeRoute({ sessions = [], bindings = [], policyConfigured = null, usage = null, apiKeyConfigured = true } = {}) {
  const chars = [{ character_id: 'c1', display_name: '大肥鱼', album_id: 'a1', mode: 'standalone', timezone: 'Asia/Shanghai', album_revision: 1 }]
  let rev = 1
  let savedSharing = policyConfigured?.sharing || { enabled: true, daily_limit: 12, daily_window_minutes: 60 }
  const savedGen = policyConfigured?.generation || { agent_enabled: false, preset: 'conservative', max_daily_count: 3, min_interval_minutes: 60, max_daily_units: 3 }
  return async (url, opts = {}) => {
    const u = String(url)
    const method = (opts.method || 'GET').toUpperCase()
    if (u === '/manage/api/me') {
      return jsonResponse(200, { ok: true, space_id: 'space_default', pending: null, bindings: { count: bindings.length }, characters: chars })
    }
    if (u.startsWith('/manage/api/legacy-album/probe')) {
      return jsonResponse(200, { ok: true, available: false, has_importable: false, plans: [] })
    }
    if (u === '/manage/api/settings') {
      return jsonResponse(200, {
        ok: true,
        api_key: { configured: apiKeyConfigured, source: apiKeyConfigured ? 'local_file' : 'none', masked: apiKeyConfigured ? 'ark-****0a03' : '' },
        reference_pack: { ready: true, missing_dirs: [] },
        directories: {},
      })
    }
    if (u === '/api/studio/refpack/status') {
      return jsonResponse(200, { ok: true, status: 'ready', references_ready: true, downloaded_bytes: 54, total_bytes: 54, progress: 100, target_dir: '/data/references' })
    }
    if (u.startsWith('/manage/api/authorization/status')) {
      return jsonResponse(200, {
        ok: true,
        album_id: 'a1',
        host_state: 'bound',
        action: 'already_granted',
        can_confirm: false,
        target: { album_id: 'a1', granted: true, scopes: ['read', 'deliver'], is_default: true },
        binding: { binding_id: 'b' + '1'.repeat(32), space_id: 'space_default', status: 'active', revision: 1, grants: [{ album_id: 'a1', scopes: ['read', 'deliver'], is_default: true }] },
      })
    }
    if (u.startsWith('/manage/api/sessions')) {
      return jsonResponse(200, { ok: true, sessions, bindings, has_more: false, total: sessions.length })
    }
    if (u.includes('/photos/search') && method === 'POST') {
      return jsonResponse(200, { data: { items: [], next_cursor: '', visible_count: 0, match: 'exact' } })
    }
    if (u.startsWith('/manage/api/characters/c1/album') && method === 'GET') {
      return jsonResponse(200, {
        data: {
          character_id: 'c1',
          album_id: 'a1',
          mode: 'standalone',
          timezone: 'Asia/Shanghai',
          revision: rev,
          configured: {
            sharing: savedSharing,
            generation: savedGen,
          },
          effective: {},
          usage: usage || {
            day: '2026-12-21',
            generation_count: 1,
            estimated_units: 2,
            share_windows: { daily: { used: 4, limit: savedSharing.daily_limit, window_minutes: savedSharing.daily_window_minutes } },
          },
          presets: [],
        },
      }, { ETag: `"${rev}"` })
    }
    if (u.startsWith('/manage/api/characters/c1/album') && method === 'PUT') {
      const body = opts.body ? JSON.parse(opts.body) : {}
      rev += 1
      if (body.sharing) savedSharing = { enabled: body.sharing.enabled ?? savedSharing.enabled, daily_limit: body.sharing.daily_limit ?? savedSharing.daily_limit, daily_window_minutes: body.sharing.daily_window_minutes ?? savedSharing.daily_window_minutes }
      return jsonResponse(200, {
        data: {
          character_id: 'c1',
          album_id: 'a1',
          mode: 'standalone',
          timezone: 'Asia/Shanghai',
          revision: rev,
          configured: {
            sharing: savedSharing,
            generation: savedGen,
          },
          effective: {},
          usage: usage || { day: '2026-12-21', generation_count: 1, estimated_units: 2, share_windows: { daily: { used: 4, limit: savedSharing.daily_limit, window_minutes: savedSharing.daily_window_minutes } } },
          presets: [],
        },
      }, { ETag: `"${rev}"` })
    }
    return jsonResponse(200, { ok: true, data: {} })
  }
}

test('V12-030: cleans local image paths in session previews, filters recent sessions, removes redundant 未绑定 badge, concise host status', async () => {
  const sessions = [
    {
      id: 'sess-alpha-11112222',
      short_id: 'alpha111',
      title: '日常闲聊',
      workspace: 'WS-A',
      preview: '给你看 ![照片](C:/Users/demo/secret/pic.png) 还有 [自拍](file:///C:/Users/demo/a.jpg) 今天真开心',
      online: true,
      updated_at: '2026-12-21T10:00:00Z',
    },
    {
      id: 'sess-beta-33334444',
      short_id: 'beta2222',
      title: '工作讨论',
      workspace: 'WS-B',
      preview: '明天下午开会',
      online: false,
      updated_at: '2026-12-21T09:00:00Z',
    },
  ]
  const bindings = [
    { binding_id: 'bind-1', session_id: 'sess-alpha-11112222', album_id: 'a1', album_name: '大肥鱼', status: 'mounted', revision: 1, updated_at: '2026-12-21T10:00:00Z' },
  ]
  const { app, nodes } = loadConsoleApp({ route: makeRoute({ sessions, bindings }) })
  await app.bootConsole()
  app.switchNav('access')
  await app.loadSessions(5)
  app.renderAll()

  const html = nodes.get('view-access').innerHTML
  assert.ok(!html.includes('C:/Users/demo'), 'local Windows path must be stripped from preview')
  assert.ok(!html.includes('file:///'), 'file:// URI must be stripped from preview')
  assert.ok(html.includes('[图片]'), 'stripped image markdown must be replaced with [图片]')
  assert.ok(html.includes('今天真开心'), 'surrounding text in preview must be preserved')
  assert.ok(html.includes('#alpha111') && html.includes('#beta2222'), 'short session IDs must distinguish sessions')
  assert.ok(!html.includes('>未绑定</span>'), 'redundant 未绑定 badge must be removed')
  assert.ok(!html.includes('DSH 在线，已读取当前聊天权限'), 'verbose host status text must be simplified')
  assert.ok(html.includes('在线'), 'concise host status must appear')
  assert.ok(html.includes('id="sessionsSearchInput"'), 'recent sessions search input must exist')

  // Live keyword search filters list
  nodes.get('sessionsSearchInput').oninput({ target: { value: '工作' } })
  const filteredHtml = nodes.get('recentSessionsBody').innerHTML
  assert.ok(filteredHtml.includes('工作讨论'))
  assert.ok(!filteredHtml.includes('日常闲聊'))
})

test('V12-031: deduplicates usage cards, toast save feedback, dimmed gen card keeps draft editable without auto-enable, custom preset badge', async () => {
  const { app, nodes } = loadConsoleApp({ route: makeRoute() })
  await app.bootConsole()
  app.switchNav('settings')
  await app.loadPolicy('a1')
  app.renderSettings()

  const html = nodes.get('view-settings').innerHTML
  assert.ok(!html.includes('分享窗口已用</span>'), 'duplicate share usage metric box must be removed from card 1')
  assert.ok(html.includes('当前窗口已用 4 / 12 张'), 'share usage must remain in card 2')
  assert.ok(html.includes('开启自动补图后以下限额生效'), 'dimmed hint must appear when auto-replenishment is off')
  assert.ok(html.includes('id="sharingResetBtn"') && html.includes('>还原修改</button>'), 'reset button label unified to 还原修改')
  assert.ok(!html.includes('已拆分为独立卡片'), 'legacy migration note must be removed')
  assert.ok(!html.includes('已移至系统设置') && !html.includes('已移至 '), 'legacy moved note must be removed')

  // Editing number input to non-preset value keeps agent_enabled=false and marks custom
  app.state.policy.draft.sharing_daily_limit = 7
  app.state.policy.draft.max_daily_count = 9
  app.renderSettings()
  assert.equal(app.state.policy.draft.agent_enabled, false, 'editing limits must NOT auto-enable paid switch')
  assert.ok(!nodes.get('view-settings').innerHTML.includes('id="sharingCustomBadge" class="badge hidden"'), 'sharing custom badge must be visible')
  assert.ok(nodes.get('view-settings').innerHTML.includes('id="genCustomBadge"'), 'generation custom badge must exist')

  // Saving shows toast and keeps persistent message empty (and preserves dirty generation draft)
  await nodes.get('sharingSaveBtn').onclick()
  await new Promise((r) => setTimeout(r, 30))
  assert.equal(app.state.policy.message, '', 'save success must not persist inline message box')
  assert.ok(nodes.get('toast').textContent.includes('免费分享设置已更新'), 'save success must show lightweight toast')
  assert.equal(app.state.policy.draft.max_daily_count, 9, 'unsaved generation draft must be preserved')
})

test('V12-032: removes developer jargon from system settings & album policy and refines sidebar active bar', async () => {
  const { app, nodes } = loadConsoleApp({ route: makeRoute() })
  await app.bootConsole()
  app.switchNav('system')
  app.state.system.refpack = { ok: true, status: 'ready', references_ready: true, downloaded_bytes: 54, total_bytes: 54, progress: 100, target_dir: '/data/references' }
  app.state.system.refpackError = ''
  app.renderSystem()

  const html = nodes.get('view-system').innerHTML
  for (const jargon of ['Intl.DateTimeFormat', 'SHA-256', 'references_ready', 'feiyu-studio-theme', 'ARK_API_KEY', '（候选项）']) {
    assert.ok(!html.includes(jargon), `system settings must not expose developer term: ${jargon}`)
  }
  assert.ok(html.includes('参考图已校验完成，可直接使用。'), 'concise ready summary must be rendered')
  assert.ok(html.includes('默认时区'), 'streamlined timezone card heading must be rendered')
  assert.ok(html.includes('ark-****0a03'), 'masked API key must remain visible')

  const css = fs.readFileSync(path.join(staticDir, 'styles.css'), 'utf8')
  const active = css.match(/\.nav-item\.active\s*\{([^}]+)\}/)[1]
  assert.match(active, /background: var\(--sel\)/)
  assert.doesNotMatch(active, /box-shadow|border-left/)
})
