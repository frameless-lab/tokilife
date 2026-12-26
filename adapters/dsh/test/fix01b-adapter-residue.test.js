import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'

import * as indexExports from '../index.js'

// FIX-01B permanent regression: adapter must not keep retired v1 life-evaluate calls
// or simulated life-state prompts. Visual pictures only come from bound album tools.
test('FIX-01B adapter residue: no legacy life/evaluate client, mock life prompt, or persona injection', () => {
  const root = path.resolve(import.meta.dirname, '..')
  const coreClient = fs.readFileSync(path.join(root, 'src', 'core-client.js'), 'utf8')
  const plugin = fs.readFileSync(path.join(root, 'src', 'plugin.js'), 'utf8')
  const index = fs.readFileSync(path.join(root, 'index.js'), 'utf8')

  for (const [name, src] of [['core-client.js', coreClient], ['plugin.js', plugin], ['index.js', index]]) {
    assert.equal(src.includes('/v1/life/evaluate'), false, `${name} must not reference retired /v1/life/evaluate`)
    assert.equal(src.includes('normalizeEvaluateResponse'), false, `${name} must not retain legacy evaluate response normalizer`)
    assert.equal(src.includes('[当前生活状态]'), false, `${name} must not contain simulated life-state prompt`)
    assert.equal(src.includes('【当前虚拟生活状态】'), false, `${name} must not contain life-state injection text`)
  }
  assert.equal('normalizeEvaluateResponse' in indexExports, false)
  assert.equal('CORE_ENDPOINTS' in indexExports && 'evaluate' in indexExports.CORE_ENDPOINTS, false)

  const legacyScripts = ['live-core.mjs', 'dsh-real-poc.mjs']
  for (const file of legacyScripts) {
    assert.equal(fs.existsSync(path.join(root, 'test', file)), false, `retired v1 script ${file} must be removed`)
  }
})