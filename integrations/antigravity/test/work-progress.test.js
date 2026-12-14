import assert from 'node:assert/strict'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { extractBackground } from '../lib/background.js'
import { createWorkProgress, exportProgress, ownedTasks, unknownOutcomeText } from '../lib/work-progress.js'

const SESSION = '11111111-2222-4333-8444-555555555555'

test('recovery guidance uses the companion locale', () => {
  assert.equal(unknownOutcomeText('en-US'), 'Result unconfirmed. Check the conversation before retrying.')
  assert.equal(unknownOutcomeText('zh-Hans'), '结果尚未确认。请先查看对话，再重试。')
  assert.equal(unknownOutcomeText('ja-JP'), '結果を確認できません。再試行の前に会話を確認してください。')
})

test('worker protection considers owned tasks beyond the display limit', () => {
  const now = Date.now()
  const steps = Array.from({ length: 70 }, (_, i) => ({
    type: 'GENERIC', step_index: i, status: 'RUNNING',
    created_at: new Date(i === 69 ? now : now - 60_000).toISOString(),
    content: 'Tool is running as a background task with task id: ' + SESSION + '/task-' + (i + 1),
  }))
  const tasks = extractBackground(steps, SESSION, now)
  const worker = { proc: {}, startedAt: now, loadedSessions: new Map(), isSessionLoaded: id => id === SESSION }
  assert.equal(tasks.running.length, 50)
  assert.equal(tasks.runningAll.length, 70)
  assert.deepEqual(ownedTasks(worker, SESSION, tasks).map(task => task.id), [SESSION + '/task-70'])
})

test('foreground evidence reads only the current suffix of a 130,000-step export', () => {
  const base = 129_999
  const steps = Array(base + 1)
  steps[base] = { step_index: base, type: 'SYSTEM_MESSAGE' }
  steps.push(
    { step_index: base + 1, type: 'USER_INPUT', source: 'USER_EXPLICIT' },
    { step_index: base + 2, type: 'PLANNER_RESPONSE', status: 'DONE',
      created_at: '2026-12-01T00:00:05Z', tool_calls: [{ name: 'swarm_wait' }] },
  )
  const guarded = new Proxy(steps, { get(target, key) {
    if (typeof key === 'string' && /^\d+$/.test(key)) assert.ok(Number(key) >= base, 'older prefix was scanned')
    return Reflect.get(target, key)
  } })
  const turn = {
    exportedBaseMax: base, exportBranch: '', inputCount: 10_001,
    foregroundAt: 0, wakeCheckedMax: base, wakeScan: { exportedInputs: 10_001 },
  }
  const exportView = { branch: '', steps: guarded }
  const epoch = Date.parse('2026-12-01T00:00:00Z')
  // A newer steer was written but has no matching input in this export.
  assert.equal(exportProgress({ ...turn, inputCount: 10_002 }, exportView, 30_000, epoch), undefined)
  assert.equal(exportProgress(turn, exportView, 30_000, epoch), 5_000)
  assert.equal(exportProgress(turn, exportView, 70_000, epoch), undefined)
})

test('an attributable native subagent protects its worker across the foreground boundary', (t) => {
  const now = Date.now()
  const child = '22222222-3333-4444-8555-666666666666'
  const other = '12345678-1234-4234-8234-123456789012'
  const dir = mkdtempSync(join(tmpdir(), 'agy-progress-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const work = createWorkProgress(dir, state => state?.status === 'RUNNING', {}, () => {})
  const worker = { proc: {}, startedAt: now, loadedSessions: new Map(), isSessionLoaded: id => id === SESSION }
  const at = new Date(now).toISOString()
  const old = new Date(now - 60_000).toISOString()
  const inventory = { runningAll: [], invokedSubagents: new Map([[child, at]]) }
  assert.equal(work.protectsWorker(worker, SESSION, new Map([[child, { status: 'RUNNING' }]]), inventory, true), true)
  assert.equal(work.protectsWorker(worker, SESSION, new Map([[other, { status: 'RUNNING' }]]), inventory, true), false)
  inventory.invokedSubagents.set(child, old)
  assert.equal(work.protectsWorker(worker, SESSION, new Map([[child, { status: 'RUNNING' }]]), inventory, true), false)
})

test('read-only inspectOnly sessions never own tasks or protect workers', (t) => {
  const now = Date.now()
  const child = '22222222-3333-4444-8555-666666666666'
  const dir = mkdtempSync(join(tmpdir(), 'agy-progress-inspect-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const work = createWorkProgress(dir, state => state?.status === 'RUNNING', {}, () => {})
  const at = new Date(now).toISOString()
  const steps = [{
    type: 'GENERIC', step_index: 0, status: 'RUNNING',
    created_at: at,
    content: 'Tool is running as a background task with task id: ' + SESSION + '/task-1',
  }]
  const tasks = extractBackground(steps, SESSION, now)
  const inventory = { ...tasks, invokedSubagents: new Map([[child, at]]) }
  const inspectWorker = {
    proc: {},
    startedAt: now,
    loadedSessions: new Map([[SESSION, { loadedAt: now, inspectOnly: true }]]),
    isSessionLoaded: () => true,
  }
  assert.deepEqual(ownedTasks(inspectWorker, SESSION, inventory), [])
  assert.equal(work.protectsWorker(inspectWorker, SESSION, new Map([[child, { status: 'RUNNING' }]]), inventory, true), false)
})
