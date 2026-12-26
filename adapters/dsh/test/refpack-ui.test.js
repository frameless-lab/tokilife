import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import vm from 'node:vm'

test('V12-001..004 showcase, original fallback and truthful progress', () => {
  const src = fs.readFileSync(new URL('../../../internal/studio/webui/static/app.js', import.meta.url), 'utf8')
  const nodes = {}
  const element = () => ({
    style: {}, classList: { add() {}, remove() {}, toggle() {} },
    append() {}, appendChild(child) { this.last = child },
    addEventListener(name, cb) { this[name] = cb },
    showModal() {}, getAttribute(name) { return this[name] }
  })
  const $ = id => nodes[id] ||= element()
  const state = { library: { outfits: Array(18), scenes: Array(24) },
    refThumbs: { outfits: [{ rel_path: 'outfits/a.png', thumb_url: '/small' }] } }
  const notified = []
  const ctx = { state, $, document: { createElement: element }, media: url => url, onRefPackChange: st => notified.push(st) }
  for (const name of ['isRefPackReady','updateOnboardingUI','renderRefShowcase','renderRefPackStatus']) {
    const start = src.indexOf('function ' + name + '(')
    vm.runInNewContext(src.slice(start, src.indexOf('\n  }', start) + 4), ctx)
  }
  const render = fields => ctx.renderRefPackStatus({ status: 'ready', ...fields })
  render({ references_ready: false })
  assert.equal(ctx.isRefPackReady(), false)
  assert.equal($('refPackDownloadBtn').textContent, '开始下载高清资源包')
  $('refShowcaseGrid').last.click()
  assert.equal($('lbImg').src, '/small')
  assert.match($('lbTitle').textContent, /缩略预览（未安装高清包）/)
  render({ references_ready: true, progress: 100, downloaded_bytes: 0 })
  assert.equal($('refPackDownloadBtn').textContent, '重新下载/校验')
  assert.equal($('refPackProgressPct').textContent, '0%')
  assert.match($('refPackFeedback').textContent, /已有本地资源可用.*穿搭 0 套，空镜 0 张/)
  render({ references_ready: true, progress: 100, downloaded_bytes: 100, total_bytes: 100 })
  assert.match($('refPackFeedback').textContent, /本次下载完成/)
  notified.length = 0
  $('refShowcaseGrid').last.click()
  assert.match($('lbImg').src, /original\?path=outfits%2Fa.png/)
  $('lbImg').onerror()
  assert.equal($('lbImg').src, '/small')
  assert.equal(ctx.isRefPackReady(), false)
  assert.match($('lbTitle').textContent, /原图缺失，已回退缩略预览/)
  assert.equal($('refShowcaseBadge').textContent, '(高清原图缺失，已回退预览)')
  assert.match($('refShowcaseHint').textContent, /高清原图缺失，已回退缩略预览/)
  assert.equal(notified.length, 1)
  assert.equal(notified[0].references_ready, false)
  assert.equal(notified[0].partial_missing, true)
  // Re-downloading / re-verifying successfully clears partial_missing and restores HD ready state
  render({ references_ready: true, progress: 100, downloaded_bytes: 100, total_bytes: 100 })
  assert.equal(ctx.isRefPackReady(), true)
  assert.equal(state.refpack.partial_missing, undefined)
  assert.equal($('refShowcaseBadge').textContent, '(高清已解锁 18+24)')
  assert.equal(notified.length, 2)
  assert.equal(notified[1].references_ready, true)
  assert.equal(notified[1].partial_missing, undefined)
})
