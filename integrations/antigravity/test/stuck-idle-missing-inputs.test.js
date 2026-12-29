import assert from 'node:assert/strict'
import { appendFileSync, chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, utimesSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { AgyAcpClient, isPidDead } from '../lib/acp.js'
import { createAgyRuntime } from './fast-timing.mjs'

const SLOW = 15_000
const RAW_A = '11111111-2222-4333-8444-aaaaaaaaaaaa'
const RAW_B = '11111111-2222-4333-8444-bbbbbbbbbbbb'
const RAW_C = '11111111-2222-4333-8444-cccccccccccc'
const RAW_D = '11111111-2222-4333-8444-dddddddddddd'
const SESSION_A = `agy-${RAW_A}`
const SESSION_B = `agy-${RAW_B}`
const SESSION_C = `agy-${RAW_C}`
const SESSION_D = `agy-${RAW_D}`

/**
 * Fake `agy` ACP worker driven by a JSON plan file per session (`plan-<rawId>.json`).
 * Each prompt consumes the next entry from `plan.prompts` (falling back to `{ reply: 'ok' }`),
 * and writes structured telemetry to `<home>/events.jsonl` including worker PID and `--log-file` path.
 */
function writeFakeAgy(home) {
  const script = join(home, 'fake-agy-stuck.mjs')
  writeFileSync(script, `
import { appendFileSync, existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { createInterface } from 'node:readline'

const home = process.argv[2]
if (process.argv.includes('models')) {
  console.log('test-model\\tTest Model')
  process.exit(0)
}
const logFlagIdx = process.argv.indexOf('--log-file')
const nativeLog = logFlagIdx >= 0 ? process.argv[logFlagIdx + 1] : ''
const eventsFile = join(home, 'events.jsonl')
const record = (obj) => appendFileSync(eventsFile, JSON.stringify({ pid: process.pid, nativeLog, ...obj }) + '\\n')
const send = (obj) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...obj }) + '\\n')

record({ event: 'started' })

const plans = new Map()
const held = new Map()

function nextStep(sessionId) {
  const counterFile = join(home, 'counter-' + sessionId + '.txt')
  let idx = 0
  if (existsSync(counterFile)) idx = Number(readFileSync(counterFile, 'utf8').trim()) || 0
  writeFileSync(counterFile, String(idx + 1))
  const planFile = join(home, 'plan-' + sessionId + '.json')
  if (!existsSync(planFile)) return { reply: 'Default reply ' + idx }
  const plan = JSON.parse(readFileSync(planFile, 'utf8'))
  plans.set(sessionId, plan)
  return plan.prompts?.[idx] ?? { reply: 'Recovered reply ' + idx }
}

function appendTranscript(sessionId, promptText, replyText, extraSteps = []) {
  const logsDir = join(home, 'config', 'brain', sessionId, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  const fullPath = join(logsDir, 'transcript_full.jsonl')
  const existing = existsSync(fullPath)
    ? readFileSync(fullPath, 'utf8').split('\\n').filter(Boolean).map(JSON.parse)
    : []
  let nextIdx = existing.length ? (existing.at(-1).step_index ?? existing.length - 1) + 1 : 0
  const now = new Date().toISOString()
  const added = [
    { step_index: nextIdx++, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: now, content: promptText },
    ...extraSteps.map((s) => ({ ...s, step_index: nextIdx++, created_at: s.created_at || now })),
  ]
  if (replyText) {
    added.push({ step_index: nextIdx++, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: now, content: replyText })
  }
  appendFileSync(fullPath, added.map((s) => JSON.stringify(s)).join('\\n') + '\\n')
  return nextIdx
}

createInterface({ input: process.stdin }).on('line', (line) => {
  if (!line.trim()) return
  const req = JSON.parse(line)
  record({ method: req.method, id: req.id, sessionId: req.params?.sessionId })

  if (req.method === 'initialize') {
    return send({
      id: req.id,
      result: {
        agentInfo: { version: '1.6.3' },
        agentCapabilities: { sessionCapabilities: {} },
      },
    })
  }
  if (req.method === 'session/resume' || req.method === 'session/new') {
    const sid = req.params?.sessionId || '${RAW_A}'
    return send({
      id: req.id,
      result: {
        sessionId: sid,
        modes: { currentModeId: 'default', availableModes: [{ id: 'default', name: 'Default' }] },
        models: { currentModelId: 'test-model', availableModels: [{ modelId: 'test-model', name: 'Test Model' }] },
      },
    })
  }
  if (req.method === 'session/cancel') {
    const sid = req.params?.sessionId
    const entry = held.get(sid)
    if (entry && !entry.ignoreCancel) {
      held.delete(sid)
      send({ id: entry.id, result: { stopReason: 'cancelled' } })
    }
    return
  }
  if (req.method === 'session/prompt') {
    const sid = req.params?.sessionId
    const text = (req.params?.prompt || []).filter((b) => b.type === 'text').map((b) => b.text).join('\\n')
    const step = nextStep(sid)
    record({ event: 'prompt_plan', sessionId: sid, text, step })

    if (step.streamThought) {
      send({
        method: 'session/update',
        params: { sessionId: sid, update: { sessionUpdate: 'agent_thought_chunk', content: { text: step.streamThought } } },
      })
    }
    if (step.streamToolCall) {
      send({
        method: 'session/update',
        params: {
          sessionId: sid,
          update: {
            sessionUpdate: 'tool_call',
            toolCallId: step.streamToolCall.id || 'tc-' + req.id,
            name: step.streamToolCall.name || 'persona_tool',
            status: 'in_progress',
            rawInput: step.streamToolCall.input || {},
          },
        },
      })
    }
    if (step.streamReply) {
      send({
        method: 'session/update',
        params: { sessionId: sid, update: { sessionUpdate: 'agent_message_chunk', content: { text: step.streamReply } } },
      })
    }
    if (step.exportReply !== undefined || step.extraSteps) {
      appendTranscript(sid, text, step.exportReply, step.extraSteps || [])
    }
    if (step.emitStuckLog) {
      const count = step.emitStuckLog.count ?? 2
      const line = step.emitStuckLog.line ??
        \`Session \${sid}: IDLE while 1 of the turn's 4 user inputs are still to arrive; waiting for the turn's run\`
      const target = step.emitStuckLog.stderr ? 'stderr' : 'log'
      const emit = () => {
        for (let i = 0; i < count; i++) {
          if (target === 'stderr') process.stderr.write(line + '\\n')
          else if (nativeLog) appendFileSync(nativeLog, line + '\\n')
        }
      }
      if (step.emitStuckLog.delayMs > 0) setTimeout(emit, step.emitStuckLog.delayMs)
      else emit()
    }
    if (step.progressAfterMs > 0) {
      setTimeout(() => {
        send({
          method: 'session/update',
          params: { sessionId: sid, update: { sessionUpdate: 'agent_thought_chunk', content: { text: 'Continuing...' } } },
        })
      }, step.progressAfterMs)
    }
    if (step.askPermission) {
      send({
        id: 'perm-' + req.id,
        method: 'session/request_permission',
        params: {
          sessionId: sid,
          toolCall: { toolCallId: 'tc-' + req.id, name: 'run_command', rawInput: { CommandLine: 'echo hi' } },
          options: [{ kind: 'allow_once', optionId: 'allow' }, { kind: 'reject_once', optionId: 'reject' }],
        },
      })
    }
    if (step.holdUntilFile) {
      held.set(sid, { id: req.id, ignoreCancel: !!step.ignoreCancel })
      const timer = setInterval(() => {
        if (existsSync(step.holdUntilFile)) {
          clearInterval(timer)
          if (held.get(sid)?.id === req.id) {
            held.delete(sid)
            if (step.finishReply) {
              send({
                method: 'session/update',
                params: { sessionId: sid, update: { sessionUpdate: 'agent_message_chunk', content: { text: step.finishReply } } },
              })
              appendTranscript(sid, text, step.finishReply)
            }
            send({ id: req.id, result: { stopReason: 'end_turn' } })
          }
        }
      }, 20)
      timer.unref()
      return
    }
    if (step.holdForever) {
      held.set(sid, { id: req.id, ignoreCancel: !!step.ignoreCancel })
      return
    }
    const reply = step.reply ?? 'Done'
    send({
      method: 'session/update',
      params: { sessionId: sid, update: { sessionUpdate: 'agent_message_chunk', content: { text: reply } } },
    })
    if (step.exportReply === undefined) appendTranscript(sid, text, reply)
    return send({ id: req.id, result: { stopReason: 'end_turn' } })
  }
  if (req.id !== undefined) send({ id: req.id, result: {} })
})
`)
  const win = process.platform === 'win32'
  const binary = join(home, 'agy')
  if (!win) {
    writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${script}' '${home}' "$@"\n`)
    chmodSync(binary, 0o700)
  }
  return win ? { agyBin: process.execPath, agyArgs: [script, home, 'acp'] } : { agyBin: binary }
}

async function setupHarness(t, { sessions = [RAW_A], runtimeOpts = {} } = {}) {
  const home = mkdtempSync(join(tmpdir(), 'agy-stuck-idle-'))
  const config = join(home, 'config')
  mkdirSync(config, { recursive: true })
  writeFileSync(join(home, 'events.jsonl'), '')

  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  const setSummary = (rawId, status, stepCount, { notFullyIdle = 0, modifiedAt = new Date().toISOString() } = {}) => {
    db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, ?, 0, ?, ?, ?, ?)')
      .run(rawId, status, notFullyIdle, stepCount, `Session ${rawId.slice(-4)}`, JSON.stringify([`file://${home}`]), modifiedAt)
  }

  for (const rawId of sessions) {
    const logs = join(config, 'brain', rawId, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    const oldAt = new Date(Date.now() - 60_000).toISOString()
    const seed = [
      { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: oldAt, content: 'Seed prompt' },
      { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: oldAt, content: 'Seed reply' },
    ]
    const fullPath = join(logs, 'transcript_full.jsonl')
    writeFileSync(fullPath, seed.map((r) => JSON.stringify(r)).join('\n') + '\n')
    const oldDate = new Date(Date.now() - 60_000)
    utimesSync(fullPath, oldDate, oldDate)
    setSummary(rawId, 'CASCADE_RUN_STATUS_IDLE', 2, { modifiedAt: oldAt })
  }

  const agyLaunch = writeFakeAgy(home)
  const node = await startFakeNode(t)
  const runtimeLogs = []
  const runtime = createAgyRuntime({
    home,
    agyDir: config,
    ...agyLaunch,
    socketPath: node.path,
    log: (line) => runtimeLogs.push(line),
    stuckIdleQuietMs: 120,
    stuckIdleCancelGraceMs: 100,
    stuckIdleMinRepeats: 2,
    ...runtimeOpts,
  })
  t.after(async () => {
    await runtime.stop()
    db.close()
    rmSync(home, { recursive: true, force: true })
  })
  runtime.start()
  await node.ready
  await until(
    'initial sessions listed',
    () => sessions.every((id) => node.last('runtime.sessions')?.sessions.some((s) => s.session_id === `agy-${id}`)),
    SLOW,
  )

  const setPlan = (rawId, plan) => writeFileSync(join(home, `plan-${rawId}.json`), JSON.stringify(plan))
  const events = () => readFileSync(join(home, 'events.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const row = (sessionId) => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === sessionId)
  const ageFiles = (rawId, agoMs = 60_000) => {
    const past = new Date(Date.now() - agoMs)
    const logsDir = join(config, 'brain', rawId, '.system_generated', 'logs')
    for (const name of ['transcript_full.jsonl', 'transcript.jsonl']) {
      const p = join(logsDir, name)
      if (existsSync(p)) utimesSync(p, past, past)
    }
    return past.toISOString()
  }

  return { home, config, db, node, runtime, runtimeLogs, agyLaunch, setSummary, setPlan, events, row, ageFiles }
}

test('AgyAcpClient incrementally parses stuck-idle missing-inputs lines from native.log and stderr and resets on progress', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-acp-stuck-unit-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const logFile = join(dir, 'native.log')
  writeFileSync(logFile, '')

  const client = new AgyAcpClient({ bin: process.execPath, args: ['-e', 'setInterval(() => {}, 1000)'] })
  const fakeChild = { pid: 12345 }
  client.proc = fakeChild
  client.startedAt = Date.now() - 10_000
  client.nativeLogs.set(fakeChild, { directory: dir, file: logFile })
  client.loadedSessions.set(RAW_A, { loadedAt: client.startedAt, inspectOnly: false })

  assert.equal(client.stuckIdleState(RAW_A, fakeChild), null)

  // Scoped session line in native.log (exact agy prompt.go:386 format).
  appendFileSync(
    logFile,
    `Session ${RAW_A}: IDLE while 1 of the turn's 4 user inputs are still to arrive; waiting for the turn's run\n`,
  )
  let state = client.stuckIdleState(RAW_A, fakeChild)
  assert.equal(state?.count, 1)
  assert.equal(state?.missing, 1)
  assert.equal(state?.total, 4)
  // Re-reading without new bytes must not double-count.
  assert.equal(client.stuckIdleState(RAW_A, fakeChild)?.count, 1)
  // Another session must not inherit RAW_A's scoped line.
  assert.equal(client.stuckIdleState(RAW_B, fakeChild), null)

  // Second occurrence via stderr + singular form.
  client._observeStuckIdleText(
    fakeChild,
    `Session ${RAW_A}: IDLE while 1 of the turn's 1 user input is still to arrive; waiting for the turn's run\n`,
    'stderr',
  )
  state = client.stuckIdleState(RAW_A, fakeChild)
  assert.equal(state?.count, 2)
  assert.equal(state?.missing, 1)
  assert.equal(state?.total, 1)

  // Real session progress clears stuck state and advances the scan offset past old lines.
  client.noteSessionProgress(RAW_A, fakeChild)
  assert.equal(client.stuckIdleState(RAW_A, fakeChild), null)

  // Unscoped line matches only when the session is the sole owned loaded session.
  appendFileSync(logFile, `IDLE while 2 of the turn's 4 user inputs are still to arrive; waiting for the turn's run\n`)
  assert.equal(client.stuckIdleState(RAW_A, fakeChild)?.count, 1)
  client.loadedSessions.set(RAW_B, { loadedAt: client.startedAt, inspectOnly: false })
  assert.equal(client.stuckIdleState(RAW_A, fakeChild), null, 'unscoped line must not match when multiple sessions are loaded')
})

test('stuck single-session assistant worker with settled turn, not_fully_idle=1, and queued messages recovers on send_now and replays queue in FIFO order', async (t) => {
  const fx = await setupHarness(t, {
    sessions: [RAW_A],
    runtimeOpts: { bgWaitGraceMs: 40, quietSettleMs: 60, stuckIdleQuietMs: 120, interruptSettleMs: 2_000 },
  })
  fx.setPlan(RAW_A, {
    prompts: [
      {
        streamReply: 'Turn 1 settled reply.',
        exportReply: 'Turn 1 settled reply.',
        holdForever: true,
        ignoreCancel: true,
      },
      { reply: 'Queued message 1 answered.' },
      { reply: 'Queued message 2 answered.' },
    ],
  })

  // Start Turn 1 on dedicated assistant worker, and queue two follow-up messages with a different mode so they
  // cannot be handed off onto the open PromptSession and stay queued in .persona-queue-*.json.
  await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Turn 1', assistant: true })
  await until('turn 1 reached worker', () => fx.events().some((e) => e.event === 'prompt_plan' && e.sessionId === RAW_A), SLOW)
  assert.equal((await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Queued 1', client_msg_id: 'q-1', assistant: true, mode: 'plan' }))?.queued, true)
  assert.equal((await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Queued 2', client_msg_id: 'q-2', assistant: true, mode: 'plan' }))?.queued, true)

  await until(
    'turn 1 foreground settled with .persona-turn-completion',
    () =>
      existsSync(join(fx.config, 'brain', RAW_A, '.persona-turn-completion')) &&
      readFileSync(join(fx.config, 'brain', RAW_A, '.persona-turn-completion'), 'utf8').trim() !== '' &&
      fx.row(SESSION_A)?.status === 'done',
    SLOW,
  )

  const acp = fx.runtime._debugAcp(RAW_A)
  const firstWorkerPid = acp?.proc?.pid
  const nativeLog = acp?.nativeLogs.get(acp.proc)?.file
  assert.ok(firstWorkerPid > 0 && nativeLog, 'assistant worker and native.log must exist')

  // DB holds IDLE + not_fully_idle=1 while transcript has stopped updating, and quiet window elapses.
  const oldIso = fx.ageFiles(RAW_A, 60_000)
  fx.setSummary(RAW_A, 'CASCADE_RUN_STATUS_IDLE', 4, { notFullyIdle: 1, modifiedAt: oldIso })
  await new Promise((r) => setTimeout(r, 150))

  // Now the wedged ACP worker logs repeated missing-user-inputs lines right before send_now arrives.
  appendFileSync(
    nativeLog,
    `Session ${RAW_A}: IDLE while 1 of the turn's 4 user inputs are still to arrive; waiting for the turn's run\n`.repeat(3),
  )

  // send_now must NOT fail with 409/busy; it must recycle ONLY the wedged ACP child and replay both queued messages.
  await fx.node.peer.call('session.queue.send_now', { session_id: SESSION_A })

  await until(
    'both queued messages delivered on replacement worker',
    () => {
      const prompts = fx.events().filter((e) => e.event === 'prompt_plan' && e.sessionId === RAW_A)
      return prompts.length === 3 && fx.runtime.idle() && fx.row(SESSION_A)?.last_text === 'Queued message 2 answered.'
    },
    SLOW,
  )

  const promptEvents = fx.events().filter((e) => e.event === 'prompt_plan' && e.sessionId === RAW_A)
  assert.deepEqual(
    promptEvents.map((e) => e.text),
    ['Turn 1', 'Queued 1', 'Queued 2'],
    'queue must replay in exact FIFO order without losing entries',
  )
  const secondWorkerPid = promptEvents[1].pid
  assert.notEqual(secondWorkerPid, firstWorkerPid, 'queued replay must run on a freshly spawned ACP worker')
  assert.equal(isPidDead(firstWorkerPid), true, 'old wedged ACP child must be terminated')
  assert.ok(
    fx.runtimeLogs.some((line) => line.includes('"event":"agy_stuck_idle_recovery"') && line.includes(`"session":"${RAW_A}"`)),
    'send_now recovery must emit structured agy_stuck_idle_recovery diagnostic log',
  )
})

test('stuck idle worker with no active runner, persisted queue, and not_fully_idle=1 unlocks send_now instead of throwing 409 agy_prompt_busy', async (t) => {
  const fx = await setupHarness(t, {
    sessions: [RAW_A],
    runtimeOpts: { bgWaitGraceMs: 40, quietSettleMs: 60, stuckIdleQuietMs: 120, interruptSettleMs: 80 },
  })
  fx.setPlan(RAW_A, {
    prompts: [
      { holdForever: true, ignoreCancel: false },
      { reply: 'Recovered queue head 1.' },
      { reply: 'Recovered queue head 2.' },
    ],
  })

  // Queue two follow-up messages behind an active turn, then restart companion so the queue restores from
  // .persona-queue-*.json as recovered entries with no active runner.
  await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Opening turn', model: 'test-model', assistant: true })
  await until('opening prompt active', () => fx.events().some((e) => e.event === 'prompt_plan' && e.sessionId === RAW_A), SLOW)
  assert.equal((await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Persisted 1', client_msg_id: 'pq-1', assistant: true }))?.queued, true)
  assert.equal((await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Persisted 2', client_msg_id: 'pq-2', assistant: true }))?.queued, true)
  await until('queued messages visible', () => fx.row(SESSION_A)?.queued?.length === 2, SLOW)

  await fx.runtime.stop()
  const beforeSessions = fx.node.all('runtime.sessions').length
  const restartedLogs = []
  const restarted = createAgyRuntime({
    home: fx.home,
    agyDir: fx.config,
    ...fx.agyLaunch,
    socketPath: fx.node.path,
    log: (line) => restartedLogs.push(line),
    stuckIdleQuietMs: 120,
    stuckIdleCancelGraceMs: 100,
    stuckIdleMinRepeats: 2,
  })
  t.after(async () => { await restarted.stop() })
  restarted.start()
  await until(
    'recovered queue visible after restart',
    () => fx.node.all('runtime.sessions').length > beforeSessions && fx.row(SESSION_A)?.queued?.length === 2,
    SLOW,
  )

  // Warm-load the session into an assistant ACP worker (via session.modes) while DB is IDLE, then wedge it:
  // DB has IDLE + not_fully_idle=1 and native.log repeats missing-user-inputs lines.
  await fx.node.peer.call('session.modes', { session_id: SESSION_A, model: 'test-model', assistant: true })
  const acp = restarted._debugAcp(RAW_A)
  const wedgedPid = acp?.proc?.pid
  const nativeLog = acp?.nativeLogs.get(acp.proc)?.file
  assert.ok(wedgedPid > 0 && nativeLog, 'warm assistant worker must be running')

  const oldIso = fx.ageFiles(RAW_A, 60_000)
  fx.setSummary(RAW_A, 'CASCADE_RUN_STATUS_IDLE', 4, { notFullyIdle: 1, modifiedAt: oldIso })
  await new Promise((r) => setTimeout(r, 150))
  appendFileSync(
    nativeLog,
    `Session ${RAW_A}: IDLE while 1 of the turn's 4 user inputs are still to arrive; waiting for the turn's run\n`.repeat(5),
  )

  // send_now on !runner with not_fully_idle=1 must recover instead of throwing 409/agy_prompt_busy.
  await fx.node.peer.call('session.queue.send_now', { session_id: SESSION_A })
  await until(
    'recovered queue drained on fresh ACP worker',
    () => {
      const prompts = fx.events().filter((e) => e.event === 'prompt_plan' && e.sessionId === RAW_A)
      return prompts.length === 3 && restarted.idle() && fx.row(SESSION_A)?.last_text === 'Recovered queue head 2.'
    },
    SLOW,
  )

  const promptEvents = fx.events().filter((e) => e.event === 'prompt_plan' && e.sessionId === RAW_A)
  assert.deepEqual(promptEvents.map((e) => e.text), ['Opening turn', 'Persisted 1', 'Persisted 2'])
  assert.notEqual(promptEvents[1].pid, wedgedPid)
  assert.equal(isPidDead(wedgedPid), true)
  assert.ok(restartedLogs.some((line) => line.includes('"event":"agy_stuck_idle_recovery"') && line.includes(`"session":"${RAW_A}"`)))
})

test('stuck idle worker with no active runner and not_fully_idle=1 unlocks send_now instead of throwing 409 agy_prompt_busy', async (t) => {
  const fx = await setupHarness(t, {
    sessions: [RAW_A],
    runtimeOpts: { bgWaitGraceMs: 40, quietSettleMs: 60, stuckIdleQuietMs: 120, interruptSettleMs: 80 },
  })
  fx.setPlan(RAW_A, {
    prompts: [
      { reply: 'Warm load done.' },
      { reply: 'Recovered from parked queue.' },
    ],
  })

  // Warm-load the dedicated assistant worker cleanly so acp.proc is alive with RAW_A loaded and no runner is active.
  await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Warm turn', assistant: true })
  await until('warm turn settled', () => fx.runtime.idle() && fx.row(SESSION_A)?.status === 'done', SLOW)

  const acp = fx.runtime._debugAcp(RAW_A)
  const wedgedPid = acp?.proc?.pid
  const nativeLog = acp?.nativeLogs.get(acp.proc)?.file
  assert.ok(wedgedPid > 0 && nativeLog, 'assistant ACP worker and native.log must exist')

  // Simulate post-turn wedge: native.log has repeated missing-user-inputs lines, DB is stuck at IDLE + not_fully_idle=1,
  // files stopped writing, and a message is parked in the queue (via a failing/busy state).
  const oldIso = fx.ageFiles(RAW_A, 60_000)
  fx.setSummary(RAW_A, 'CASCADE_RUN_STATUS_IDLE', 4, { notFullyIdle: 1, modifiedAt: oldIso })
  appendFileSync(
    nativeLog,
    `Session ${RAW_A}: IDLE while 1 of the turn's 4 user inputs are still to arrive; waiting for the turn's run\n`.repeat(5),
  )

  // Wait past stuckIdleQuietMs; without our fix, liveIdleWorker keeps isNativeBusy(RAW_A) true forever.
  await new Promise((r) => setTimeout(r, 180))

  // A send with restart_worker: true (which checks isNativeBusy) must recover cleanly instead of throwing busy.
  await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Send after wedge', assistant: true, restart_worker: true })
  await until(
    'send succeeds on fresh worker after recycling wedged worker',
    () => fx.runtime.idle() && fx.row(SESSION_A)?.last_text === 'Recovered from parked queue.',
    SLOW,
  )

  const promptEvents = fx.events().filter((e) => e.event === 'prompt_plan' && e.sessionId === RAW_A)
  assert.equal(promptEvents.length, 2)
  assert.notEqual(promptEvents[1].pid, wedgedPid)
  assert.equal(isPidDead(wedgedPid), true)
})

test('periodic reaper self-heals a wedged single-session worker (including stderr-reported stall) without manual RPCs', async (t) => {
  const fx = await setupHarness(t, {
    sessions: [RAW_A],
    runtimeOpts: { bgWaitGraceMs: 40, quietSettleMs: 60, stuckIdleQuietMs: 120 },
  })
  fx.setPlan(RAW_A, {
    prompts: [
      {
        streamReply: 'Finished reply.',
        exportReply: 'Finished reply.',
        holdForever: true,
        ignoreCancel: true,
        emitStuckLog: { count: 2, stderr: true },
      },
      { reply: 'Fresh worker reply.' },
    ],
  })

  await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Trigger stderr stall', assistant: true })
  await until('turn settled foreground', () => fx.row(SESSION_A)?.status === 'done', SLOW)
  const firstPid = fx.runtime._debugAcp(RAW_A)?.proc?.pid
  assert.ok(firstPid > 0)

  const oldIso = fx.ageFiles(RAW_A, 60_000)
  fx.setSummary(RAW_A, 'CASCADE_RUN_STATUS_IDLE', 4, { notFullyIdle: 1, modifiedAt: oldIso })

  // Without any manual RPC, the reaper / settled-poll detects the stderr stall and terminates ONLY that ACP child.
  await until(
    'wedged ACP worker automatically recycled',
    () => isPidDead(firstPid) && fx.runtime.idle(),
    SLOW,
  )
  assert.ok(
    fx.runtimeLogs.some((line) => line.includes('"event":"agy_stuck_idle_recovery"')),
    'automatic recovery must log agy_stuck_idle_recovery',
  )

  // Next send automatically spawns a fresh worker and completes cleanly.
  await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'After auto recovery', assistant: true })
  await until(
    'next send completes on fresh worker',
    () => fx.runtime.idle() && fx.row(SESSION_A)?.last_text === 'Fresh worker reply.',
    SLOW,
  )
  const prompts = fx.events().filter((e) => e.event === 'prompt_plan' && e.sessionId === RAW_A)
  assert.notEqual(prompts[1].pid, firstPid)
})

test('post-cancel unconfirmed stall recovers even on a single missing-inputs log line when session/cancel fails', async (t) => {
  const fx = await setupHarness(t, {
    sessions: [RAW_A],
    runtimeOpts: {
      bgWaitGraceMs: 60_000,
      quietSettleMs: 60_000,
      stuckIdleQuietMs: 60_000, // high normal quiet window proves post-cancel path triggered it
      stuckIdleCancelGraceMs: 80,
      interruptSettleMs: 100,
    },
  })
  fx.setPlan(RAW_A, {
    prompts: [
      {
        exportReply: '',
        holdForever: true,
        ignoreCancel: true,
        emitStuckLog: { count: 1 },
      },
      { reply: 'Recovered after failed cancel.' },
    ],
  })

  await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Stuck turn', assistant: true })
  await until('prompt reached worker', () => fx.events().some((e) => e.event === 'prompt_plan' && e.sessionId === RAW_A), SLOW)
  const firstPid = fx.runtime._debugAcp(RAW_A)?.proc?.pid
  assert.ok(firstPid > 0)

  const oldIso = fx.ageFiles(RAW_A, 60_000)
  fx.setSummary(RAW_A, 'CASCADE_RUN_STATUS_IDLE', 3, { notFullyIdle: 1, modifiedAt: oldIso })
  await new Promise((r) => setTimeout(r, 100))

  // session.interrupt sends session/cancel; fake ignores cancel, so post-cancel recovery terminates the wedged child.
  const res = await fx.node.peer.call('session.interrupt', { session_id: SESSION_A })
  assert.equal(res?.settled, true)
  await until('wedged child exited after unconfirmed cancel', () => isPidDead(firstPid) && fx.runtime.idle(), SLOW)

  await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Next turn', assistant: true })
  await until(
    'next turn succeeds on fresh worker',
    () => fx.runtime.idle() && fx.row(SESSION_A)?.last_text === 'Recovered after failed cancel.',
    SLOW,
  )
  const prompts = fx.events().filter((e) => e.event === 'prompt_plan' && e.sessionId === RAW_A)
  assert.notEqual(prompts[1].pid, firstPid)
})

test('recycling a wedged assistant session leaves sibling active assistant sessions untouched', async (t) => {
  const fx = await setupHarness(t, {
    sessions: [RAW_A, RAW_B],
    runtimeOpts: { bgWaitGraceMs: 40, quietSettleMs: 60, stuckIdleQuietMs: 120 },
  })
  const releaseB = join(fx.home, 'release-b')
  fx.setPlan(RAW_A, {
    prompts: [
      {
        streamReply: 'A settled.',
        exportReply: 'A settled.',
        holdForever: true,
        ignoreCancel: true,
        emitStuckLog: { count: 3 },
      },
      { reply: 'A recovered.' },
    ],
  })
  fx.setPlan(RAW_B, {
    prompts: [
      { holdUntilFile: releaseB, finishReply: 'B finished undisturbed.' },
    ],
  })

  await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Start A', assistant: true })
  await fx.node.peer.call('session.send', { session_id: SESSION_B, text: 'Start B', assistant: true })
  await until(
    'A settled and B active',
    () =>
      fx.row(SESSION_A)?.status === 'done' &&
      fx.events().some((e) => e.event === 'prompt_plan' && e.sessionId === RAW_B),
    SLOW,
  )

  const pidA = fx.runtime._debugAcp(RAW_A)?.proc?.pid
  const pidB = fx.runtime._debugAcp(RAW_B)?.proc?.pid
  assert.ok(pidA > 0 && pidB > 0 && pidA !== pidB)

  const oldIso = fx.ageFiles(RAW_A, 60_000)
  fx.setSummary(RAW_A, 'CASCADE_RUN_STATUS_IDLE', 4, { notFullyIdle: 1, modifiedAt: oldIso })

  // Wait for A's wedged worker to be recycled automatically while B is still actively running.
  await until('A wedged worker recycled', () => isPidDead(pidA), SLOW)
  assert.equal(isPidDead(pidB), false, 'sibling active assistant worker B must remain alive')
  assert.equal(fx.runtime._debugAcp(RAW_B)?.proc?.pid, pidB, 'sibling worker B must keep the same PID')

  // Let B finish and send a new message to A.
  writeFileSync(releaseB, 'go')
  await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Resume A', assistant: true })
  await until(
    'both A and B finish cleanly',
    () =>
      fx.runtime.idle() &&
      fx.row(SESSION_A)?.last_text === 'A recovered.' &&
      fx.row(SESSION_B)?.last_text === 'B finished undisturbed.',
    SLOW,
  )
  assert.equal(fx.runtime._debugAcp(RAW_B)?.proc?.pid, pidB, 'B never restarted')
})

test('shared pooled worker with another loaded session is NOT killed, while a sole-session pooled worker IS recycled', async (t) => {
  // 1. Shared pooled worker hosting BOTH RAW_C and RAW_D must NOT be killed when RAW_C logs stuck-idle.
  const sharedFx = await setupHarness(t, {
    sessions: [RAW_C, RAW_D],
    runtimeOpts: { bgWaitGraceMs: 40, quietSettleMs: 60, stuckIdleQuietMs: 100 },
  })
  const releaseD = join(sharedFx.home, 'release-d')
  sharedFx.setPlan(RAW_C, {
    prompts: [{ reply: 'C warm.' }],
  })
  sharedFx.setPlan(RAW_D, {
    prompts: [{ holdUntilFile: releaseD, finishReply: 'D active finish.' }],
  })

  await sharedFx.node.peer.call('session.send', { session_id: SESSION_C, text: 'Warm C' })
  await until('C warm done', () => sharedFx.runtime.idle(), SLOW)
  await sharedFx.node.peer.call('session.send', { session_id: SESSION_D, text: 'Run D' })
  await until('D active on shared worker', () => sharedFx.events().some((e) => e.event === 'prompt_plan' && e.sessionId === RAW_D), SLOW)

  const sharedAcp = sharedFx.runtime._debugAcp(RAW_C)
  assert.equal(sharedAcp, sharedFx.runtime._debugAcp(RAW_D), 'C and D must share the same pooled worker')
  const sharedPid = sharedAcp.proc.pid
  const sharedLog = sharedAcp.nativeLogs.get(sharedAcp.proc).file

  const oldIsoC = sharedFx.ageFiles(RAW_C, 60_000)
  sharedFx.setSummary(RAW_C, 'CASCADE_RUN_STATUS_IDLE', 4, { notFullyIdle: 1, modifiedAt: oldIsoC })
  appendFileSync(
    sharedLog,
    `Session ${RAW_C}: IDLE while 1 of the turn's 4 user inputs are still to arrive; waiting for the turn's run\n`.repeat(4),
  )

  await new Promise((r) => setTimeout(r, 220))
  assert.equal(isPidDead(sharedPid), false, 'shared worker with another active/loaded session must NOT be killed')
  assert.equal(sharedAcp.proc?.pid, sharedPid)

  writeFileSync(releaseD, 'go')
  await until('D completes undisturbed on shared worker', () => sharedFx.runtime.idle() && sharedFx.row(SESSION_D)?.last_text === 'D active finish.', SLOW)
  assert.equal(sharedAcp.proc?.pid, sharedPid)

  // 2. Sole-session pooled worker (only RAW_C loaded) IS safely recycled when wedged.
  const soloFx = await setupHarness(t, {
    sessions: [RAW_C],
    runtimeOpts: { bgWaitGraceMs: 40, quietSettleMs: 60, stuckIdleQuietMs: 100 },
  })
  soloFx.setPlan(RAW_C, {
    prompts: [
      {
        streamReply: 'Solo C settled.',
        exportReply: 'Solo C settled.',
        holdForever: true,
        ignoreCancel: true,
        emitStuckLog: { count: 3 },
      },
      { reply: 'Solo C recovered.' },
    ],
  })

  await soloFx.node.peer.call('session.send', { session_id: SESSION_C, text: 'Solo start' })
  await until('solo C settled', () => soloFx.row(SESSION_C)?.status === 'done', SLOW)
  const soloPid = soloFx.runtime._debugAcp(RAW_C)?.proc?.pid
  assert.ok(soloPid > 0)

  const oldSoloIso = soloFx.ageFiles(RAW_C, 60_000)
  soloFx.setSummary(RAW_C, 'CASCADE_RUN_STATUS_IDLE', 4, { notFullyIdle: 1, modifiedAt: oldSoloIso })

  await until('sole pooled worker recycled', () => isPidDead(soloPid) && soloFx.runtime.idle(), SLOW)
  await soloFx.node.peer.call('session.send', { session_id: SESSION_C, text: 'Solo follow-up' })
  await until('solo C completes on fresh pooled worker', () => soloFx.runtime.idle() && soloFx.row(SESSION_C)?.last_text === 'Solo C recovered.', SLOW)
  const soloPrompts = soloFx.events().filter((e) => e.event === 'prompt_plan' && e.sessionId === RAW_C)
  assert.notEqual(soloPrompts[1].pid, soloPid)
})

test('false-positive guards: transient steer with subsequent progress, pending permission, and fresh task log keep worker alive', async (t) => {
  // 1. Pending permission request must NOT recycle the worker even if stuck log lines appear.
  const permFx = await setupHarness(t, {
    sessions: [RAW_A],
    runtimeOpts: { bgWaitGraceMs: 60_000, quietSettleMs: 60_000, stuckIdleQuietMs: 100 },
  })
  permFx.node.resolve = () => new Promise(() => {}) // keep permission pending
  permFx.setPlan(RAW_A, {
    prompts: [
      {
        askPermission: true,
        holdForever: true,
        emitStuckLog: { count: 4 },
      },
    ],
  })

  await permFx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Need approval', assistant: true })
  await until('permission reached fake node', () => permFx.node.asked.length === 1, SLOW)
  const permPid = permFx.runtime._debugAcp(RAW_A)?.proc?.pid
  const oldPermIso = permFx.ageFiles(RAW_A, 60_000)
  permFx.setSummary(RAW_A, 'CASCADE_RUN_STATUS_IDLE', 4, { notFullyIdle: 1, modifiedAt: oldPermIso })

  await new Promise((r) => setTimeout(r, 220))
  assert.equal(isPidDead(permPid), false, 'worker with pending permission ask must never be recycled')

  // 2. Fresh background task log keeps the worker protected.
  const taskFx = await setupHarness(t, {
    sessions: [RAW_A],
    runtimeOpts: { bgWaitGraceMs: 40, quietSettleMs: 60, stuckIdleQuietMs: 150 },
  })
  taskFx.setPlan(RAW_A, {
    prompts: [
      {
        streamReply: 'Launched task.',
        exportReply: 'Launched task.',
        holdForever: true,
        emitStuckLog: { count: 4 },
      },
    ],
  })

  await taskFx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Run task', assistant: true })
  await until('task turn settled foreground', () => taskFx.row(SESSION_A)?.status === 'done', SLOW)
  const taskPid = taskFx.runtime._debugAcp(RAW_A)?.proc?.pid
  const oldTaskIso = taskFx.ageFiles(RAW_A, 60_000)
  taskFx.setSummary(RAW_A, 'CASCADE_RUN_STATUS_IDLE', 4, { notFullyIdle: 1, modifiedAt: oldTaskIso })

  const tasksDir = join(taskFx.config, 'brain', RAW_A, '.system_generated', 'tasks')
  mkdirSync(tasksDir, { recursive: true })
  const taskLog = join(tasksDir, 'bg-shell.log')
  // Keep refreshing the task log inside stuckIdleQuietMs.
  const refresher = setInterval(() => {
    try { writeFileSync(taskLog, `tick ${Date.now()}\n`) } catch {}
  }, 40)
  t.after(() => clearInterval(refresher))
  writeFileSync(taskLog, 'initial tick\n')

  await new Promise((r) => setTimeout(r, 240))
  assert.equal(isPidDead(taskPid), false, 'worker with actively updating task log must remain protected')
  clearInterval(refresher)

  // 3. Transient stuck line cleared by subsequent ACP thought/message progress must NOT recycle the worker.
  const transientFx = await setupHarness(t, {
    sessions: [RAW_A],
    runtimeOpts: { bgWaitGraceMs: 60_000, quietSettleMs: 60_000, stuckIdleQuietMs: 140 },
  })
  const releaseTransient = join(transientFx.home, 'release-transient')
  transientFx.setPlan(RAW_A, {
    prompts: [
      {
        holdUntilFile: releaseTransient,
        emitStuckLog: { count: 2 },
        progressAfterMs: 60,
        finishReply: 'Healthy steer finished.',
      },
    ],
  })

  await transientFx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Steer test', assistant: true })
  await until('transient prompt started', () => transientFx.events().some((e) => e.event === 'prompt_plan'), SLOW)
  const transientPid = transientFx.runtime._debugAcp(RAW_A)?.proc?.pid
  await new Promise((r) => setTimeout(r, 200))
  assert.equal(isPidDead(transientPid), false, 'ACP progress after transient missing-inputs log must clear stuck state')

  writeFileSync(releaseTransient, 'go')
  await until('healthy turn finishes cleanly', () => transientFx.runtime.idle() && transientFx.row(SESSION_A)?.last_text === 'Healthy steer finished.', SLOW)
  assert.equal(transientFx.runtime._debugAcp(RAW_A)?.proc?.pid, transientPid)
})

test('single missing-inputs log line with CASCADE_RUN_STATUS_IDLE recovers in 2x stuckIdleQuietMs before foreground deadline', async (t) => {
  const fx = await setupHarness(t, {
    sessions: [RAW_A],
    runtimeOpts: {
      bgWaitGraceMs: 60_000,
      quietSettleMs: 60_000,
      foregroundLimitMs: 60_000,
      staleNativeWorkingMs: 60_000,
      stuckIdleQuietMs: 120,
      stuckIdleMinRepeats: 2,
    },
  })
  fx.setPlan(RAW_A, {
    prompts: [
      {
        holdForever: true,
        ignoreCancel: true,
        emitStuckLog: { count: 1 },
      },
      { reply: 'Recovered from single-line wedge.' },
    ],
  })

  await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Relay during reconnect', assistant: true })
  await until('prompt reached worker', () => fx.events().some((e) => e.event === 'prompt_plan' && e.sessionId === RAW_A), SLOW)
  const firstPid = fx.runtime._debugAcp(RAW_A)?.proc?.pid
  assert.ok(firstPid > 0)

  const oldIso = fx.ageFiles(RAW_A, 60_000)
  fx.setSummary(RAW_A, 'CASCADE_RUN_STATUS_IDLE', 3, { notFullyIdle: 1, modifiedAt: oldIso })

  // Must self-heal well before the 60s foregroundLimitMs / staleNativeWorkingMs fallback.
  await until(
    'single-line stuck worker automatically recycled',
    () => isPidDead(firstPid) && fx.runtime.idle(),
    5_000,
  )
  assert.ok(
    fx.runtimeLogs.some((line) => line.includes('"event":"agy_stuck_idle_recovery"') && line.includes('"repeats":1')),
    'must log agy_stuck_idle_recovery with repeats=1',
  )
  assert.equal(
    fx.runtimeLogs.some((line) => line.includes('"event":"agy_foreground_deadline"')),
    false,
    'must recover before agy_foreground_deadline fires',
  )

  await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Follow-up after recovery', assistant: true })
  await until(
    'follow-up completes on fresh worker',
    () => fx.runtime.idle() && fx.row(SESSION_A)?.last_text === 'Recovered from single-line wedge.',
    SLOW,
  )
  const prompts = fx.events().filter((e) => e.event === 'prompt_plan' && e.sessionId === RAW_A)
  assert.notEqual(prompts[1].pid, firstPid)
})

test('unsettled turn with stale activeThoughtStep or unclosed RUNNING live tool_call recovers once DB is CASCADE_RUN_STATUS_IDLE, while RUNNING stays protected', async (t) => {
  for (const variant of [
    { name: 'stale activeThoughtStep', prompt: { streamThought: 'Thinking before wedge...', holdForever: true, ignoreCancel: true, emitStuckLog: { count: 2, delayMs: 20 } } },
    { name: 'unclosed RUNNING tool_call', prompt: { streamToolCall: { id: 'tc-relay', name: 'persona_status' }, holdForever: true, ignoreCancel: true, emitStuckLog: { count: 1, delayMs: 20 } } },
  ]) {
    await t.test(variant.name, async (st) => {
      const fx = await setupHarness(st, {
        sessions: [RAW_A],
        runtimeOpts: {
          bgWaitGraceMs: 60_000,
          quietSettleMs: 60_000,
          foregroundLimitMs: 60_000,
          staleNativeWorkingMs: 60_000,
          stuckIdleQuietMs: 120,
          stuckIdleMinRepeats: 2,
        },
      })
      fx.setPlan(RAW_A, {
        prompts: [
          variant.prompt,
          { reply: `Recovered (${variant.name}).` },
        ],
      })

      await fx.node.peer.call('session.send', { session_id: SESSION_A, text: `Start ${variant.name}`, assistant: true })
      await until('prompt reached worker', () => fx.events().some((e) => e.event === 'prompt_plan' && e.sessionId === RAW_A), SLOW)
      const firstPid = fx.runtime._debugAcp(RAW_A)?.proc?.pid
      assert.ok(firstPid > 0)

      // Wait briefly so the thought/tool_call update and subsequent stuck log line both land.
      await new Promise((r) => setTimeout(r, 60))
      const oldIso = fx.ageFiles(RAW_A, 60_000)
      fx.setSummary(RAW_A, 'CASCADE_RUN_STATUS_IDLE', 4, { notFullyIdle: 1, modifiedAt: oldIso })

      await until(
        `wedged worker with ${variant.name} recycled before foreground deadline`,
        () => isPidDead(firstPid) && fx.runtime.idle(),
        5_000,
      )
      assert.ok(
        fx.runtimeLogs.some((line) => line.includes('"event":"agy_stuck_idle_recovery"')),
        'must emit agy_stuck_idle_recovery',
      )
      assert.equal(
        fx.runtimeLogs.some((line) => line.includes('"event":"agy_foreground_deadline"')),
        false,
        'must not wait for agy_foreground_deadline',
      )

      await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'After recovery', assistant: true })
      await until(
        'subsequent turn succeeds on fresh worker',
        () => fx.runtime.idle() && fx.row(SESSION_A)?.last_text === `Recovered (${variant.name}).`,
        SLOW,
      )
    })
  }

  // False-positive guard: when summary DB still reports CASCADE_RUN_STATUS_RUNNING, active foreground
  // thought/tool work stays protected even if a stray missing-inputs line appeared.
  await t.test('CASCADE_RUN_STATUS_RUNNING with active live tool_call stays protected', async (st) => {
    const fx = await setupHarness(st, {
      sessions: [RAW_A],
      runtimeOpts: {
        bgWaitGraceMs: 60_000,
        quietSettleMs: 60_000,
        foregroundLimitMs: 60_000,
        staleNativeWorkingMs: 60_000,
        stuckIdleQuietMs: 100,
        stuckIdleMinRepeats: 2,
      },
    })
    const release = join(fx.home, 'release-running')
    fx.setPlan(RAW_A, {
      prompts: [
        {
          streamToolCall: { id: 'tc-active', name: 'persona_long_tool' },
          holdUntilFile: release,
          emitStuckLog: { count: 3, delayMs: 20 },
          finishReply: 'Active tool finished.',
        },
      ],
    })

    await fx.node.peer.call('session.send', { session_id: SESSION_A, text: 'Long tool turn', assistant: true })
    await until('prompt reached worker', () => fx.events().some((e) => e.event === 'prompt_plan' && e.sessionId === RAW_A), SLOW)
    const activePid = fx.runtime._debugAcp(RAW_A)?.proc?.pid
    assert.ok(activePid > 0)

    await new Promise((r) => setTimeout(r, 50))
    const oldIso = fx.ageFiles(RAW_A, 60_000)
    fx.setSummary(RAW_A, 'CASCADE_RUN_STATUS_RUNNING', 4, { notFullyIdle: 0, modifiedAt: oldIso })

    await new Promise((r) => setTimeout(r, 320))
    assert.equal(isPidDead(activePid), false, 'RUNNING foreground tool_call must not be killed')

    writeFileSync(release, 'go')
    await until(
      'active turn finishes on same worker',
      () => fx.runtime.idle() && fx.row(SESSION_A)?.last_text === 'Active tool finished.',
      SLOW,
    )
    assert.equal(fx.runtime._debugAcp(RAW_A)?.proc?.pid, activePid)
  })
})
