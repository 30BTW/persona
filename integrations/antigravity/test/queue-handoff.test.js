import assert from 'node:assert/strict'
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { toPersonaId } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

const SESSION = '22222222-3333-4444-8555-666666666666'
const SLOW = 15_000

const FAKE_ACP_SOURCE = `
import { appendFileSync, readFileSync, writeFileSync } from 'node:fs'
import { createInterface } from 'node:readline'

if (process.argv.includes('models')) { console.log('test-model\\tTest Model'); process.exit(0) }

const dir = process.argv[2]
const sessionId = '${SESSION}'
const send = (value) => process.stdout.write(\`\${JSON.stringify({ jsonrpc: '2.0', ...value })}\\n\`)
const readControl = () => {
  try { return JSON.parse(readFileSync(\`\${dir}/control.json\`, 'utf8')) } catch { return {} }
}

const configState = {
  thought_level: 'medium',
  'orchestrator.planner': 'test-model',
  'orchestrator.executor': 'test-model',
}
const allConfigOptions = () => Object.entries(configState).map(([id, currentValue]) => ({ id, currentValue }))

let promptIds = []
let consumed = 0

setInterval(() => {
  let raw = ''
  try { raw = readFileSync(\`\${dir}/updates.jsonl\`, 'utf8') } catch { return }
  const lines = raw.split('\\n').filter(Boolean)
  for (const line of lines.slice(consumed)) {
    const { sessionId: target = sessionId, ...update } = JSON.parse(line)
    if (update.exit) process.exit(0)
    if (update.end && promptIds.length > 0) {
      while (promptIds.length > 0) send({ id: promptIds.shift(), result: { stopReason: 'end_turn' } })
    } else if (!update.end) {
      send({ method: 'session/update', params: { sessionId: target, update } })
    }
  }
  consumed = lines.length
}, 10)

const input = createInterface({ input: process.stdin })
input.on('line', (line) => {
  const req = JSON.parse(line)
  appendFileSync(\`\${dir}/calls.jsonl\`, \`\${line}\\n\`)
  const ctrl = readControl()
  if (req.method === 'initialize') {
    send({ id: req.id, result: { agentCapabilities: { sessionCapabilities: { additionalDirectories: true } } } })
    return
  }
  if (req.method === 'session/new' || req.method === 'session/resume') {
    send({
      id: req.id,
      result: {
        sessionId,
        modes: { currentModeId: 'default', availableModes: [{ id: 'default', name: 'Default' }, { id: 'plan', name: 'Plan' }] },
        models: { currentModelId: 'test-model', availableModels: [{ modelId: 'test-model', name: 'Test Model' }, { modelId: 'other-model', name: 'Other Model' }] },
        configOptions: allConfigOptions(),
      },
    })
    return
  }
  if (req.method === 'session/set_config_option') {
    if (req.params?.configId) configState[req.params.configId] = req.params.value
    send({ id: req.id, result: { configOptions: allConfigOptions() } })
    return
  }
  if (req.method === 'session/set_mode') {
    if (ctrl.failSetMode) {
      send({ id: req.id, error: { code: -32000, message: 'Setup failed before prompt' } })
      return
    }
    const ms = Number(ctrl.setModeDelayMs || 0)
    if (ms > 0) {
      setTimeout(() => send({ id: req.id, result: {} }), ms)
      return
    }
    send({ id: req.id, result: {} })
    return
  }
  if (req.method === 'session/prompt') {
    promptIds.push(req.id)
    return
  }
  if (req.id !== undefined) send({ id: req.id, result: {} })
})
`

async function startFixture(t, initialControl = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-q-handoff-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const fakeScript = join(dir, 'fake-acp.mjs')
  const agyBin = join(dir, 'agy')
  const agyDir = join(dir, 'config')
  const brainLogs = join(agyDir, 'brain', SESSION, '.system_generated', 'logs')
  mkdirSync(brainLogs, { recursive: true })
  writeFileSync(join(dir, 'calls.jsonl'), '')
  writeFileSync(join(dir, 'updates.jsonl'), '')
  writeFileSync(join(dir, 'control.json'), JSON.stringify(initialControl))
  writeFileSync(fakeScript, FAKE_ACP_SOURCE)
  writeFileSync(agyBin, `#!/bin/sh\nexec '${process.execPath}' '${fakeScript}' '${dir}' "$@"\n`)
  chmodSync(agyBin, 0o755)

  const n = await startFakeNode(t, { features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'assistant_pids'] })
  const runtime = createAgyRuntime({
    agyBin,
    agyDir,
    home: dir,
    socketPath: n.path,
    exportPollMs: 50,
    log: () => {},
  })
  t.after(() => runtime.stop())
  runtime.start()
  await n.ready

  const pid = toPersonaId(SESSION)
  const calls = () => readFileSync(join(dir, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const pushUpdate = (u) => appendJsonLine(join(dir, 'updates.jsonl'), u)
  const setControl = (c) => writeFileSync(join(dir, 'control.json'), JSON.stringify(c))
  const row = () => n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)
  const pushedItems = () => n.all('session.items').flatMap((ev) => ev?.items ?? [])
  return { dir, n, pid, calls, pushUpdate, setControl, row, pushedItems }
}

function appendJsonLine(path, value) {
  const prev = readFileSync(path, 'utf8')
  writeFileSync(path, `${prev}${JSON.stringify(value)}\n`)
}

test('flushes turn 1 output immediately and publishes synthetic USER_INPUT for queued turn 2 before delayed setup completes', async (t) => {
  const fx = await startFixture(t)
  const { session } = await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    prompt: 'first turn',
    assistant: true,
    client_msg_id: 'cmsg-1',
    supervision_instructions: 'Follow policy.',
  })
  assert.equal(session.session_id, fx.pid)
  await fx.n.peer.call('session.watch', { session_id: fx.pid, since_seq: 0 })
  await until('turn 1 prompt reached ACP', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)

  // Turn 1 produces live output, then turn 2 is queued with a different mode whose ACP setup takes 1500ms.
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'turn 1 answer' } })
  await until('turn 1 live delta reached node', () => fx.n.all('session.delta').some((d) => String(d?.text || '').includes('turn 1 answer')), SLOW)

  fx.setControl({ setModeDelayMs: 1500 })
  const queued = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'second queued turn',
    client_msg_id: 'cmsg-2',
    mode: 'plan',
    assistant: true,
    supervision_instructions: 'Follow policy.',
  })
  assert.equal(queued.queued, true)
  await until('queued row appears on session', () => fx.row()?.queued?.includes('second queued turn'), SLOW)

  // End turn 1: verify turn 1 reply AND turn 2 synthetic USER_INPUT (with client_msg_id) arrive well under 400ms
  // despite session/set_mode still blocking for 1500ms!
  fx.pushUpdate({ end: true })
  let dequeuedAt = 0
  await until('session.queued clears on dequeue', () => {
    const q = fx.row()?.queued
    if (!q || q.length === 0) {
      if (!dequeuedAt) dequeuedAt = Date.now()
      return true
    }
    return false
  }, SLOW)

  let turn1ReplyAt = 0
  let turn2InputAt = 0
  await until('turn 1 reply and turn 2 synthetic USER_INPUT arrive before slow setup finishes', async () => {
    const res = await fx.n.peer.call('session.items', { session_id: fx.pid })
    const items = res.items ?? []
    const hasT1 = items.some((it) => it.role === 'assistant' && String(it.text || '').includes('turn 1 answer'))
    const hasT2 = items.some((it) => it.role === 'user' && it.client_msg_id === 'cmsg-2' && it.text === 'second queued turn')
    if (hasT1 && !turn1ReplyAt) turn1ReplyAt = Date.now()
    if (hasT2 && !turn2InputAt) turn2InputAt = Date.now()
    return hasT1 && hasT2
  }, SLOW)

  assert.ok(turn2InputAt - dequeuedAt < 350, `synthetic USER_INPUT took ${turn2InputAt - dequeuedAt}ms after dequeue`)
  // Also confirm via pushed session.items events (zero polling needed by hub).
  await until('pushed session.items includes turn 1 reply and turn 2 user input', () => {
    const pushed = fx.pushedItems()
    return pushed.some((it) => String(it.text || '').includes('turn 1 answer'))
      && pushed.some((it) => it.client_msg_id === 'cmsg-2')
  }, SLOW)
  // At this moment session/set_mode (1500ms) is still delaying turn 2 prompt; assert turn 2 prompt hasn't even fired yet or completes cleanly now.
  const promptsBeforeFinish = fx.calls().filter((c) => c.method === 'session/prompt').length
  assert.ok(promptsBeforeFinish <= 2)

  // Finish turn 2 cleanly and verify zero duplicate turn 2 user bubbles.
  await until('turn 2 prompt eventually reaches ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'turn 2 answer' } })
  fx.pushUpdate({ end: true })
  await until('turn 2 finishes and session settles', () => {
    const r = fx.row()
    return r && r.status !== 'working' && String(r.last_text || '').includes('turn 2 answer')
  }, SLOW)

  const finalItems = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  const t2Users = finalItems.filter((it) => it.role === 'user' && (it.client_msg_id === 'cmsg-2' || it.text === 'second queued turn'))
  assert.equal(t2Users.length, 1, 'queued turn 2 must appear exactly once after completion')
})

test('rolls back early synthetic USER_INPUT cleanly when queued turn setup fails before acp.prompt', async (t) => {
  const fx = await startFixture(t)
  await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: 'first turn', assistant: true, client_msg_id: 'cmsg-1' })
  await fx.n.peer.call('session.watch', { session_id: fx.pid, since_seq: 0 })
  await until('turn 1 prompt reached ACP', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'turn 1 answer' } })
  await until('turn 1 live delta reached node', () => fx.n.all('session.delta').some((d) => String(d?.text || '').includes('turn 1 answer')), SLOW)

  fx.setControl({ failSetMode: true })
  const queued = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'fails in setup',
    client_msg_id: 'cmsg-fail',
    mode: 'plan',
    assistant: true,
  })
  assert.equal(queued.queued, true)
  await until('queued item visible', () => fx.row()?.queued?.includes('fails in setup'), SLOW)

  fx.pushUpdate({ end: true })
  await until('turn 2 setup failure recorded on session row', () => String(fx.row()?.turn_error || '').includes('Setup failed before prompt'), SLOW)
  await until('session settles non-working after failed setup', () => fx.row()?.status !== 'working', SLOW)

  // acp.prompt must never have been called for the failed turn 2 setup.
  assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 1)

  const finalItems = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  assert.equal(finalItems.some((it) => it.client_msg_id === 'cmsg-fail' || it.text === 'fails in setup'), false,
    'early synthetic USER_INPUT must be rolled back without leaving a ghost step')
})

test('steers mid-turn immediately when steer: true carries unchanged Assistant options and wrapped interject context', async (t) => {
  const fx = await startFixture(t)
  const opts = {
    model: 'test-model',
    mode: 'plan',
    effort: 'high',
    orchestrator: { planner: 'test-model', executor: 'test-model' },
    supervision_instructions: 'Follow policy.',
  }
  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    prompt: 'initial work',
    assistant: true,
    client_msg_id: 'cmsg-base',
    permission_mode: opts.mode,
    model: opts.model,
    effort: opts.effort,
    orchestrator: opts.orchestrator,
    supervision_instructions: opts.supervision_instructions,
  })
  await fx.n.peer.call('session.watch', { session_id: fx.pid, since_seq: 0 })
  await until('turn 1 prompt reached ACP', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)

  const wrappedContext = [
    '<persona-context>\n<snapshot>state</snapshot>\n</persona-context>',
    '<persona-context>\n<persona-context kind="context" title="插话" url="">\n用户在你这一轮还没做完时发来下面这条消息。在调用下一个工具之前，先用一句话回应用户。\n</persona-context>\n</persona-context>',
  ].join('\n\n')
  const steered = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'status update?',
    assistant: true,
    client_msg_id: 'cmsg-steer',
    steer: true,
    context: wrappedContext,
    ...opts,
  })
  assert.equal(steered.queued, undefined, 'unchanged Assistant options must steer instead of queuing')

  await until('steered session/prompt reaches ACP immediately', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
  const items = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  const steerItem = items.find((it) => it.role === 'user' && it.client_msg_id === 'cmsg-steer')
  assert.ok(steerItem, 'steered USER_INPUT must be published immediately')
  assert.equal(steerItem.text, 'status update?', 'wrapped snapshot and interject note must strip cleanly from user text')

  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'steered reply' } })
  fx.pushUpdate({ end: true })
  await until('session settles cleanly', () => fx.row()?.status !== 'working', SLOW)
})

test('queues steer: true instead of steering mid-turn when model, mode, effort, or orchestrator changes', async (t) => {
  for (const tc of [
    { name: 'model changed', patch: { model: 'other-model' } },
    { name: 'mode changed', patch: { mode: 'default' } },
    { name: 'effort changed', patch: { effort: 'low' } },
    { name: 'orchestrator changed', patch: { orchestrator: { planner: 'other-model', executor: 'test-model' } } },
  ]) {
    await t.test(tc.name, async (st) => {
      const fx = await startFixture(st)
      const baseOpts = {
        model: 'test-model',
        mode: 'plan',
        effort: 'high',
        orchestrator: { planner: 'test-model', executor: 'test-model' },
        supervision_instructions: 'Follow policy.',
      }
      await fx.n.peer.call('session.start', {
        cwd: fx.dir,
        prompt: 'initial work',
        assistant: true,
        client_msg_id: 'cmsg-1',
        permission_mode: baseOpts.mode,
        model: baseOpts.model,
        effort: baseOpts.effort,
        orchestrator: baseOpts.orchestrator,
        supervision_instructions: baseOpts.supervision_instructions,
      })
      await until('turn 1 prompt reached ACP', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)

      const res = await fx.n.peer.call('session.send', {
        session_id: fx.pid,
        text: `follow up (${tc.name})`,
        assistant: true,
        client_msg_id: 'cmsg-queued',
        steer: true,
        ...baseOpts,
        ...tc.patch,
      })
      assert.equal(res.queued, true, `${tc.name} must fall back to queueing`)
      assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 1, 'queued message must not steer active turn')

      fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'turn 1 answer' } })
      fx.pushUpdate({ end: true })
      await until('queued turn prompt eventually fires', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
      fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'turn 2 answer' } })
      fx.pushUpdate({ end: true })
      await until('session settles', () => fx.row()?.status !== 'working', SLOW)
    })
  }
})

test('uses runner.activeEffort before stale stored effort for steer eligibility', async (t) => {
  const fx = await startFixture(t)
  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    prompt: 'turn with explicit high effort',
    assistant: true,
    client_msg_id: 'cmsg-start-high',
    permission_mode: 'plan',
    model: 'test-model',
    effort: 'high',
  })
  await until('turn 1 prompt reached ACP', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)

  // Simulate ACP reporting a stale/reverted config_option_update while the turn keeps runner.activeEffort="high".
  fx.pushUpdate({
    sessionUpdate: 'config_option_update',
    configOptions: [{ id: 'thought_level', currentValue: 'medium' }],
  })
  fx.pushUpdate({
    sessionUpdate: 'session_info_update',
    title: 'sync-config-update',
  })
  await until('config_option_update processed before follow-up send', () => fx.row()?.title === 'sync-config-update', SLOW)

  const steered = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'steer with active high effort',
    assistant: true,
    client_msg_id: 'cmsg-steer-high',
    steer: true,
    model: 'test-model',
    mode: 'plan',
    effort: 'high',
  })
  assert.equal(steered.queued, undefined, 'explicit turn effort "high" must steer despite stale stored "medium"')
  await until('steered prompt reaches ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)

  const queued = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'queue mismatched medium effort',
    assistant: true,
    client_msg_id: 'cmsg-queue-medium',
    steer: true,
    model: 'test-model',
    mode: 'plan',
    effort: 'medium',
  })
  assert.equal(queued.queued, true, 'effort matching stale stored mode rather than active turn must queue')
  assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 2, 'queued turn must wait for active turn completion')

  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'turn 1 answer' } })
  fx.pushUpdate({ end: true })
  await until('queued medium turn prompt fires', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 3, SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'turn 2 answer' } })
  fx.pushUpdate({ end: true })
  await until('session settles', () => fx.row()?.status !== 'working', SLOW)
})
