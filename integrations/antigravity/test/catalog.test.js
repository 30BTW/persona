import assert from 'node:assert/strict'
import { test } from 'node:test'
import { discoverModels, mapModels } from '../lib/models.js'

function discover(rows) {
  return discoverModels(process.execPath, { args: ['-e', 'process.stdout.write(' + JSON.stringify(rows.join('\r\n')) + ')'] })
}

test('catalog scales decimal windows exactly to whole tokens', async () => {
  const windows = [
    ['1.5M', 1500000], ['2.0m', 2000000], ['128.5k', 128500],
    ['context_window=1.5M tokens', 1500000], ['1.025K', 1025], ['0.00102400m', 1024],
    ['9_007_199_254.740991M', Number.MAX_SAFE_INTEGER], ['ctx: 1,024 tokens', 1024],
    ['1024.5'], ['1.023k'], ['1.0241k'], ['1.00000000000000001M'], ['1.5'],
    ['9007199254.740992M'], ['9007199254740993'], ['Infinity'], ['NaN'], ['1e6'],
  ]
  const models = await discover(windows.map(([value], i) => 'm' + i + '\tName\t' + value))
  assert.deepEqual(models.map(m => m.context_window), windows.map(([, expected]) => expected))
})

test('catalog strips terminal markup and distinguishes empty names from aligned names', async () => {
  const models = await discover([
    '\uFEFF\x1b[32mfirst\x1b[0m\t\x1b[1mFirst\x1b[0m\t1M',
    'second\t', 'third\t\t1M', 'fourth\t\tDisplay Name\t1M',
    'fifth\tDisplay Name\t1M', 'sixth\t\tDisplay Name', 'seventh\t\tcontext_window=1.5M tokens',
    'no-tab', 'invalid id\tName',
  ])
  assert.deepEqual(models.map(m => [m.id, m.name, m.context_window]), [
    ['first', 'First', 1000000], ['second', 'second', undefined], ['third', 'third', 1000000],
    ['fourth', 'Display Name', 1000000], ['fifth', 'Display Name', 1000000],
    ['sixth', 'Display Name', undefined], ['seventh', 'seventh', 1500000],
  ])
})

test('mapping only forwards safe integer context windows of at least 1024 tokens', () => {
  for (const context_window of [-1, 0, 1.5, 1023, 1024.5, Infinity, NaN, 2 ** 53, '2048', {}, null]) {
    assert.ok(!('context_window' in mapModels([{ id: 'model', context_window }])[0]), String(context_window))
  }
  for (const context_window of [1024, Number.MAX_SAFE_INTEGER]) {
    assert.equal(mapModels([{ id: 'model', context_window }])[0].context_window, context_window)
  }
})

test('mapping omits an empty orchestrator spec and retains either available role', () => {
  const model = { id: 'gemini-orchestrator' }
  assert.ok(!('orchestrator' in mapModels([model])[0]))
  for (const [role, id] of [['default_planner', 'gemini-4-carbon-high'], ['default_executor', 'gemini-4-hydrogen']]) {
    assert.deepEqual(mapModels([model, { id }])[0].orchestrator, { [role]: id })
  }
})
