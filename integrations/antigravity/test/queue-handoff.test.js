import assert from 'node:assert/strict'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { toPersonaId } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

const FAKE_REWIND = fileURLToPath(new URL('./fake-acp-rewind.mjs', import.meta.url))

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
let nextPermId = 1
const openPerms = new Set()
let cancelled = false

setInterval(() => {
  let raw = ''
  try { raw = readFileSync(\`\${dir}/updates.jsonl\`, 'utf8') } catch { return }
  const lines = raw.split('\\n').filter(Boolean)
  for (const line of lines.slice(consumed)) {
    const { sessionId: target = sessionId, ...update } = JSON.parse(line)
    if (update.exit) process.exit(0)
    if (update.end && promptIds.length > 0) {
      cancelled = false
      openPerms.clear()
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
    const resolvedId = req.method === 'session/resume'
      ? (req.params?.sessionId || sessionId)
      : (ctrl.nextSessionId || sessionId)
    send({
      id: req.id,
      result: {
        sessionId: resolvedId,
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
  if (!req.method && req.id !== undefined) {
    if (openPerms.delete(req.id) && cancelled && openPerms.size === 0) {
      cancelled = false
      while (promptIds.length > 0) send({ id: promptIds.shift(), result: { stopReason: 'cancelled' } })
    }
    return
  }
  if (req.method === 'session/cancel') {
    cancelled = true
    if (openPerms.size === 0) {
      cancelled = false
      while (promptIds.length > 0) send({ id: promptIds.shift(), result: { stopReason: 'cancelled' } })
    }
    return
  }
  if (req.method === 'session/prompt') {
    promptIds.push(req.id)
    if (ctrl.askPermission) {
      const permId = \`perm-\${nextPermId++}\`
      openPerms.add(permId)
      send({
        id: permId,
        method: 'session/request_permission',
        params: {
          sessionId: req.params?.sessionId || sessionId,
          toolCall: { toolCallId: \`call-\${permId}\`, title: 'run_command', rawInput: { command: 'ls' } },
          options: [
            { optionId: 'allow', name: 'Allow', kind: 'allow_once' },
            { optionId: 'reject', name: 'Reject', kind: 'reject_once' },
          ],
        },
      })
    }
    return
  }
  if (req.method && req.id !== undefined) send({ id: req.id, result: {} })
})
`

async function startFixture(t, initialControl = {}, runtimeOpts = {}) {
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

  const n = await startFakeNode(t, { features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'assistant_pids', 'a2a_mcp'] })
  let a2aTokenRequests = 0
  n.a2aMcpToken = (id) => {
    a2aTokenRequests++
    return `agy:ticket-${id}`
  }
  const personadBin = join(dir, 'personad')
  writeFileSync(personadBin, '#!/bin/sh\nexit 0\n')
  chmodSync(personadBin, 0o755)
  const runtime = createAgyRuntime({
    agyBin,
    agyDir,
    personadBin,
    home: dir,
    socketPath: n.path,
    exportPollMs: 50,
    log: () => {},
    ...runtimeOpts,
  })
  t.after(() => runtime.stop())
  runtime.start()
  await n.ready

  const pid = toPersonaId(SESSION)
  const calls = () => readFileSync(join(dir, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const pushUpdate = (u) => appendJsonLine(join(dir, 'updates.jsonl'), u)
  const setControl = (c) => writeFileSync(join(dir, 'control.json'), JSON.stringify(c))
  const row = (id = pid) => n.last('runtime.sessions')?.sessions.find((s) => s.session_id === id)
  const pushedItems = () => n.all('session.items').flatMap((ev) => ev?.items ?? [])
  return { dir, agyBin, agyDir, personadBin, runtime, n, pid, calls, pushUpdate, setControl, row, pushedItems, a2aTokenRequests: () => a2aTokenRequests }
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

test('buffers steer: true arriving during runSetup and steers immediately once acp.prompt begins', async (t) => {
  const fx = await startFixture(t)
  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    assistant: true,
    permission_mode: 'default',
    model: 'test-model',
    effort: 'medium',
  })
  await fx.n.peer.call('session.watch', { session_id: fx.pid, since_seq: 0 })

  // Delay Turn 1's runSetup on a mode transition to 'plan' so steer arrives before runner.steer is armed.
  fx.setControl({ setModeDelayMs: 600 })
  const turn1Send = fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'long background turn',
    assistant: true,
    client_msg_id: 'cmsg-bg-1',
    mode: 'plan',
    model: 'test-model',
    effort: 'medium',
  })
  await until('turn 1 entered runSetup set_mode', () => fx.calls().some((c) => c.method === 'session/set_mode' && c.params?.modeId === 'plan'), SLOW)
  assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 0, 'turn 1 must still be in runSetup')

  const steerRes = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'urgent interject during setup',
    assistant: true,
    client_msg_id: 'cmsg-setup-steer',
    steer: true,
    mode: 'plan',
    model: 'test-model',
    effort: 'medium',
  })
  assert.equal(steerRes.queued, undefined, 'setup-window steer must buffer instead of queuing behind the whole turn')
  assert.equal(fx.row()?.queued?.length ?? 0, 0, 'buffered steer must not appear in queuedTurns')

  await turn1Send
  await until('both turn 1 and buffered steer session/prompt reach ACP immediately', () =>
    fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
  const prompts = fx.calls().filter((c) => c.method === 'session/prompt')
  assert.match(JSON.stringify(prompts[0].params.prompt), /long background turn/)
  assert.match(JSON.stringify(prompts[1].params.prompt), /urgent interject during setup/)

  const items = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  assert.ok(items.some((it) => it.role === 'user' && it.client_msg_id === 'cmsg-setup-steer' && it.text === 'urgent interject during setup'))

  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'handled interject' } })
  fx.pushUpdate({ end: true })
  await until('session settles cleanly', () => fx.row()?.status !== 'working', SLOW)
})

test('deduplicates unchanged model, mode, effort, orchestrator, and a2aMcpToken setup RPCs across cold start and turns', async (t) => {
  const fx = await startFixture(t)
  const opts = {
    model: 'test-model',
    mode: 'plan',
    effort: 'high',
    orchestrator: { planner: 'test-model', executor: 'test-model' },
  }
  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    assistant: true,
    permission_mode: opts.mode,
    model: opts.model,
    effort: opts.effort,
    orchestrator: opts.orchestrator,
  })

  for (let i = 1; i <= 3; i++) {
    await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: `turn ${i}`,
      assistant: true,
      client_msg_id: `cmsg-dedup-${i}`,
      ...opts,
    })
    await until(`turn ${i} prompt reached ACP`, () => fx.calls().filter((c) => c.method === 'session/prompt').length === i, SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: `reply ${i}` } })
    fx.pushUpdate({ end: true })
    await until(`turn ${i} settled`, () => fx.row()?.status !== 'working', SLOW)
  }

  const allCalls = fx.calls()
  assert.equal(allCalls.filter((c) => c.method === 'session/set_model').length, 1, 'unchanged model must be sent once')
  assert.equal(allCalls.filter((c) => c.method === 'session/set_mode').length, 1, 'unchanged mode must be sent once')
  assert.equal(allCalls.filter((c) => c.method === 'session/set_config_option' && c.params?.configId === 'thought_level').length, 1, 'unchanged effort must be sent once')
  assert.equal(allCalls.filter((c) => c.method === 'session/set_config_option' && c.params?.configId === 'orchestrator.planner').length, 1, 'unchanged planner must be sent once')

  // Changing mode on turn 4 must still invoke session/set_mode immediately.
  await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'turn 4 switch mode',
    assistant: true,
    client_msg_id: 'cmsg-dedup-4',
    ...opts,
    mode: 'default',
  })
  await until('turn 4 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 4, SLOW)
  assert.equal(fx.calls().filter((c) => c.method === 'session/set_mode').length, 2, 'changed mode must invoke session/set_mode')
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'reply 4' } })
  fx.pushUpdate({ end: true })
  await until('turn 4 settled', () => fx.row()?.status !== 'working', SLOW)
})

test('caches deterministic a2aMcpToken per non-assistant Agent session across turns', async (t) => {
  const fx = await startFixture(t)
  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    assistant: false,
    permission_mode: 'default',
    model: 'test-model',
  })
  for (let i = 1; i <= 3; i++) {
    await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: `agent turn ${i}`,
      assistant: false,
      client_msg_id: `cmsg-a2a-${i}`,
      mode: 'default',
      model: 'test-model',
    })
    await until(`agent turn ${i} prompt reached ACP`, () => fx.calls().filter((c) => c.method === 'session/prompt').length === i, SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: `agent reply ${i}` } })
    fx.pushUpdate({ end: true })
    await until(`agent turn ${i} settled`, () => fx.row()?.status !== 'working', SLOW)
  }
  assert.equal(fx.a2aTokenRequests(), 1, 'a2aMcpToken must be requested once per session instead of every turn')
  assert.equal(fx.calls().filter((c) => c.method === 'session/resume').length, 1, 'cached a2aMcpToken must avoid redundant session/resume')
})

test('preserves accepted setup-window steer when acpFor throws before runTurn enters its inner try', async (t) => {
  const savedChannel = { id: 'custom-provider', auth_mode: 'oauth', rev: 'r1', env: { EXAMPLE_EXTENSION_CREDENTIAL: 'example-credential' } }
  const warmupRaw = '33333333-4444-4444-8555-777777777777'
  const warmupPid = toPersonaId(warmupRaw)

  // First runtime: prepare SESSION with a saved non-default channel, then stop to simulate companion restart.
  const first = await startFixture(t)
  await first.n.peer.call('session.start', {
    cwd: first.dir,
    assistant: true,
    channel: savedChannel,
  })
  await first.runtime.stop()

  // Second runtime on the same agyDir with a controllable credential-stamp gate so we deterministically pause
  // inside checkCredentials() before acpFor() runs.
  mkdirSync(join(first.agyDir, 'brain', warmupRaw, '.system_generated', 'logs'), { recursive: true })
  let blockStamp = false
  let stampEnteredResolve
  let releaseStamp
  let stampEntered = new Promise((r) => { stampEnteredResolve = r })
  const n2 = await startFakeNode(t, { features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'assistant_pids', 'a2a_mcp'] })
  const rt2 = createAgyRuntime({
    agyBin: first.agyBin,
    agyDir: first.agyDir,
    personadBin: first.personadBin,
    home: first.dir,
    socketPath: n2.path,
    exportPollMs: 50,
    readCredentialStamp: async () => {
      if (!blockStamp) return 'stamp-1'
      stampEnteredResolve?.()
      await new Promise((r) => { releaseStamp = r })
      return 'stamp-1'
    },
    log: () => {},
  })
  t.after(() => rt2.stop())
  rt2.start()
  await n2.ready

  // Start a separate default-OAuth session so checkCredentials() has a live OAuth ACP process and awaits readCredentialStamp().
  first.setControl({ nextSessionId: warmupRaw })
  await n2.peer.call('session.start', { cwd: first.dir, assistant: false, prompt: 'warm up oauth worker' })
  await until('warmup prompt reached ACP', () => first.calls().some((c) => c.method === 'session/prompt' && c.params?.sessionId === warmupRaw), SLOW)
  first.pushUpdate({ sessionId: warmupRaw, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'warmed' } })
  first.pushUpdate({ sessionId: warmupRaw, end: true })
  await until('warmup settled', () => n2.last('runtime.sessions')?.sessions.find((s) => s.session_id === warmupPid)?.status !== 'working', SLOW)

  // Case 1: send #1 omits required channel and pauses in checkCredentials(); matching steer #2 supplies the channel
  // and is accepted into runner.pendingSteers before acpFor throws channel_required. Steer #2 must be requeued and
  // delivered exactly once instead of vanishing silently.
  blockStamp = true
  const credGate1 = rt2._checkCredentials(true)
  await stampEntered
  const send1 = n2.peer.call('session.send', {
    session_id: first.pid,
    text: 'turn 1 missing channel',
    assistant: true,
    client_msg_id: 'cmsg-acpfor-1',
  })
  const steerRes = await n2.peer.call('session.send', {
    session_id: first.pid,
    text: 'steered before acpFor throws',
    assistant: true,
    steer: true,
    channel: savedChannel,
    client_msg_id: 'cmsg-acpfor-steer',
  })
  assert.equal(steerRes?.queued, undefined, 'setup-window steer must be accepted into pendingSteers')

  blockStamp = false
  releaseStamp()
  await credGate1
  await assert.rejects(send1, (err) => err?.code === 'channel_required')

  await until('requeued steer prompt reached ACP', () =>
    first.calls().some((c) => c.method === 'session/prompt' && c.params?.sessionId === SESSION && JSON.stringify(c.params?.prompt).includes('steered before acpFor throws')), SLOW)
  first.pushUpdate({ sessionId: SESSION, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'steer delivered' } })
  first.pushUpdate({ sessionId: SESSION, end: true })
  await until('requeued steer settled', () => n2.last('runtime.sessions')?.sessions.find((s) => s.session_id === first.pid)?.status !== 'working', SLOW)

  const deliveredSteers = first.calls().filter((c) =>
    c.method === 'session/prompt' && c.params?.sessionId === SESSION && JSON.stringify(c.params?.prompt).includes('steered before acpFor throws'))
  assert.equal(deliveredSteers.length, 1, 'requeued setup-window steer must be delivered exactly once')

  // Case 2: if the requeued steer also fails acpFor (both omit required channel), it must surface an explicit turn_error
  // instead of silently disappearing.
  await rt2.stop()
  let blockStamp2 = false
  let stampEntered2Resolve
  let releaseStamp2
  const stampEntered2 = new Promise((r) => { stampEntered2Resolve = r })
  const n3 = await startFakeNode(t, { features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'assistant_pids', 'a2a_mcp'] })
  const rt3 = createAgyRuntime({
    agyBin: first.agyBin,
    agyDir: first.agyDir,
    personadBin: first.personadBin,
    home: first.dir,
    socketPath: n3.path,
    exportPollMs: 50,
    readCredentialStamp: async () => {
      if (!blockStamp2) return 'stamp-1'
      stampEntered2Resolve?.()
      await new Promise((r) => { releaseStamp2 = r })
      return 'stamp-1'
    },
    log: () => {},
  })
  t.after(() => rt3.stop())
  rt3.start()
  await n3.ready

  first.setControl({ nextSessionId: warmupRaw })
  await n3.peer.call('session.start', { cwd: first.dir, assistant: false, prompt: 'warm up oauth worker 2' })
  await until('warmup 2 prompt reached ACP', () => first.calls().filter((c) => c.method === 'session/prompt' && c.params?.sessionId === warmupRaw).length >= 2, SLOW)
  first.pushUpdate({ sessionId: warmupRaw, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'warmed 2' } })
  first.pushUpdate({ sessionId: warmupRaw, end: true })
  await until('warmup 2 settled', () => n3.last('runtime.sessions')?.sessions.find((s) => s.session_id === warmupPid)?.status !== 'working', SLOW)

  blockStamp2 = true
  const credGate2 = rt3._checkCredentials(true)
  await stampEntered2
  const sendBad1 = n3.peer.call('session.send', {
    session_id: first.pid,
    text: 'bad turn 1 missing channel',
    assistant: true,
    client_msg_id: 'cmsg-acpfor-bad-1',
  })
  const steerBadRes = await n3.peer.call('session.send', {
    session_id: first.pid,
    text: 'bad steer also missing channel',
    assistant: true,
    steer: true,
    client_msg_id: 'cmsg-acpfor-bad-steer',
  })
  assert.equal(steerBadRes?.queued, undefined)

  blockStamp2 = false
  releaseStamp2()
  await credGate2
  await assert.rejects(sendBad1, (err) => err?.code === 'channel_required')
  await until('requeued failing steer surfaces explicit turn_error', () => {
    const row = n3.last('runtime.sessions')?.sessions.find((s) => s.session_id === first.pid)
    return row && row.status !== 'working' && /channel/i.test(row.turn_error || '')
  }, SLOW)
})

test('steered mid-turn USER_INPUT persists .persona-steered-inputs before brain dir exists and keeps queued:true across settle and cold restart', async (t) => {
  const fx = await startFixture(t)
  // Delete brain/<rawId> beforehand to verify persistSteeredInputs creates it when steering a brand-new conversation.
  rmSync(join(fx.agyDir, 'brain', SESSION), { recursive: true, force: true })

  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    prompt: 'First turn',
    assistant: true,
    client_msg_id: 'cmsg-open',
  })
  await fx.n.peer.call('session.watch', { session_id: fx.pid, since_seq: 0 })
  await until('opening prompt reached ACP', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Before steer.' } })
  await until('live delta arrived', () => fx.n.all('session.delta').some((d) => String(d?.text || '').includes('Before steer.')), SLOW)

  const steerRes = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'Steered mid-turn',
    steer: true,
    assistant: true,
    client_msg_id: 'cmsg-steer',
  })
  assert.deepEqual(steerRes, { ok: true })
  await until('steered prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)

  const liveItems = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  const liveUsers = liveItems.filter((it) => it.role === 'user')
  assert.deepEqual(liveUsers.map((u) => [u.text, u.queued === true]), [
    ['First turn', false],
    ['Steered mid-turn', true],
  ])

  const steerFile = join(fx.agyDir, 'brain', SESSION, '.persona-steered-inputs')
  assert.equal(existsSync(steerFile), true, 'steered input must persist even before agy creates brain/<rawId>')

  // Export persisted steps without step.steered or client_msg_id to exercise .persona-steered-inputs on settle and cold restart.
  const at = '2026-12-05T14:00:00Z'
  mkdirSync(join(fx.agyDir, 'brain', SESSION, '.system_generated', 'logs'), { recursive: true })
  writeFileSync(join(fx.agyDir, 'brain', SESSION, '.system_generated', 'logs', 'transcript_full.jsonl'), [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'First turn' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: at, content: 'Before steer.' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'Steered mid-turn' },
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: at, content: 'After steer.' },
  ].map((s) => JSON.stringify(s)).join('\n') + '\n')
  const db = new DatabaseSync(join(fx.agyDir, 'conversation_summaries.db'))
  t.after(() => db.close())
  db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, 4, ?, ?, ?)').run(SESSION, 'CASCADE_RUN_STATUS_IDLE', 'Steered chat', JSON.stringify([`file://${fx.dir}`]), new Date().toISOString())

  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'After steer.' } })
  fx.pushUpdate({ end: true })
  await until('settled after steer', () => {
    const r = fx.row()
    return r && r.status !== 'working' && String(r.last_text || '').includes('After steer.')
  }, SLOW)

  const settledItems = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  const settledUsers = settledItems.filter((it) => it.role === 'user')
  assert.deepEqual(settledUsers.map((u) => [u.text, u.queued === true]), [
    ['First turn', false],
    ['Steered mid-turn', true],
  ])
  const settledTds = settledItems.filter((it) => it.kind === 'turn_duration')
  assert.equal(settledTds.length, 1)
  assert.equal(settledTds[0].turn_duration.user_item_id, settledUsers[0].id)

  // Cold restart with the same agyDir must preserve queued:true and opening user_item_id from .persona-steered-inputs.
  await fx.runtime.stop()
  const beforeRestart = fx.n.all('runtime.sessions').length
  const rt2 = createAgyRuntime({
    agyBin: fx.agyBin,
    agyDir: fx.agyDir,
    personadBin: fx.personadBin,
    home: fx.dir,
    socketPath: fx.n.path,
    exportPollMs: 50,
    log: () => {},
  })
  t.after(() => rt2.stop())
  rt2.start()
  await until('cold restarted inventory includes steered session', () => fx.n.all('runtime.sessions').length > beforeRestart && Boolean(fx.row()), SLOW)

  const coldItems = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  const coldUsers = coldItems.filter((it) => it.role === 'user')
  assert.deepEqual(coldUsers.map((u) => [u.text, u.queued === true]), [
    ['First turn', false],
    ['Steered mid-turn', true],
  ])
  const coldTds = coldItems.filter((it) => it.kind === 'turn_duration')
  assert.equal(coldTds.length, 1)
  assert.equal(coldTds[0].turn_duration.user_item_id, coldUsers[0].id)
})

test('unsteered follow-up turn after an empty tool-only turn is never marked queued', async (t) => {
  const fx = await startFixture(t)
  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    prompt: 'Run tool without prose',
    assistant: true,
    client_msg_id: 'cmsg-empty-1',
  })
  await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
  fx.pushUpdate({ sessionUpdate: 'tool_call', toolCallId: 'tc-1', title: 'run_command', kind: 'execute', status: 'completed', rawInput: { command: 'true' }, content: [{ type: 'text', text: 'ok' }] })
  fx.pushUpdate({ end: true })
  await until('turn 1 settled empty', () => fx.row() && fx.row().status !== 'working', SLOW)

  await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'Ordinary second turn',
    assistant: true,
    client_msg_id: 'cmsg-next-2',
  })
  await until('turn 2 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Second turn reply' } })
  fx.pushUpdate({ end: true })
  await until('turn 2 settled', () => fx.row() && fx.row().status !== 'working' && String(fx.row()?.last_text || '').includes('Second turn reply'), SLOW)

  const items = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  const users = items.filter((it) => it.role === 'user' && it.kind === 'text')
  assert.deepEqual(users.map((u) => [u.text, u.queued === true]), [
    ['Run tool without prose', false],
    ['Ordinary second turn', false],
  ])
})

test('session.rewind prunes .persona-steered-inputs entries past the retained prompt count', async (t) => {
  const rawId = '33333333-4444-4555-8666-777777777777'
  const sessionId = toPersonaId(rawId)
  const at = '2026-01-01T00:00:00Z'
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'P1' },
    { step_index: 1, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'S2' },
    { step_index: 2, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: at, content: 'Reply 1' },
    { step_index: 3, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'P3' },
    { step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'S4' },
    { step_index: 5, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: at, content: 'Reply 2' },
  ]
  const nativeStep = (step) => ({
    type: `CORTEX_STEP_TYPE_${step.type}`,
    metadata: { source: step.type === 'USER_INPUT' ? 'CORTEX_STEP_SOURCE_USER_EXPLICIT' : 'MODEL', createdAt: step.created_at },
    ...(step.type === 'USER_INPUT' ? { userInput: { items: [{ text: step.content }] } } : {}),
    ...(step.type === 'PLANNER_RESPONSE' ? { plannerResponse: { response: step.content } } : {}),
  })

  const home = mkdtempSync(join(tmpdir(), 'agy-steer-rewind-'))
  const config = join(home, 'config')
  const brainDir = join(config, 'brain', rawId)
  mkdirSync(join(brainDir, '.system_generated', 'logs'), { recursive: true })
  writeFileSync(join(brainDir, '.system_generated', 'logs', 'transcript_full.jsonl'), steps.map((s) => JSON.stringify(s)).join('\n') + '\n')
  const steerPath = join(brainDir, '.persona-steered-inputs')
  writeFileSync(steerPath, JSON.stringify([{ ordinal: 2, text: 'S2' }, { ordinal: 4, text: 'S4' }]) + '\n')
  writeFileSync(join(home, 'calls.jsonl'), '')
  writeFileSync(join(home, 'trajectory.json'), JSON.stringify({
    status: 'CASCADE_RUN_STATUS_IDLE',
    trajectory: { cascadeId: rawId, steps: steps.map(nativeStep) },
  }))
  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)').run(rawId, 'CASCADE_RUN_STATUS_IDLE', steps.length, 'Steer rewind', JSON.stringify([`file://${home}`]), new Date().toISOString())
  const binary = join(home, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE_REWIND}' '${home}' "$@"\n`)
  chmodSync(binary, 0o700)
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({ home, agyDir: config, agyBin: binary, socketPath: node.path, log: () => {} })
  t.after(async () => { await runtime.stop(); db.close(); rmSync(home, { recursive: true, force: true }) })
  runtime.start()
  await node.ready
  await until('rewind inventory loaded', () => node.last('runtime.sessions')?.sessions.length, SLOW)

  const before = (await node.peer.call('session.items', { session_id: sessionId })).items ?? []
  assert.deepEqual(before.filter((it) => it.role === 'user').map((u) => [u.text, u.queued === true]), [
    ['P1', false],
    ['S2', true],
    ['P3', false],
    ['S4', true],
  ])

  await node.peer.call('session.rewind', { session_id: sessionId, prompt: 'P3', occurrence: 1, prompts_after: 1, restore: 'conversation' })
  const keptSteers = JSON.parse(readFileSync(steerPath, 'utf8'))
  assert.deepEqual(keptSteers, [{ ordinal: 2, text: 'S2' }], 'entries past retained prompt count must be pruned on rewind')

  const after = (await node.peer.call('session.items', { session_id: sessionId })).items ?? []
  assert.deepEqual(after.filter((it) => it.role === 'user').map((u) => [u.text, u.queued === true]), [
    ['P1', false],
    ['S2', true],
  ])
  const afterTds = after.filter((it) => it.kind === 'turn_duration')
  assert.equal(afterTds.length, 1)
  assert.equal(afterTds[0].turn_duration.user_item_id, after.find((it) => it.role === 'user').id)
})

test('session.queue.send_now steers head queued item without cancelling active turn and preserves remaining FIFO queue', async (t) => {
  const fx = await startFixture(t)
  await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: 'Turn 1', assistant: true, client_msg_id: 'cmsg-1' })
  await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Working...' } })

  assert.equal((await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'Queued first', assistant: true, client_msg_id: 'cmsg-q1' })).queued, true)
  assert.equal((await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'Queued second', assistant: true, client_msg_id: 'cmsg-q2' })).queued, true)
  await until('both queued visible', () => fx.row()?.queued?.length === 2, SLOW)

  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
  await until('head queued item steered via session/prompt', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
  assert.equal(fx.calls().filter((c) => c.method === 'session/cancel').length, 0, 'eligible send_now must steer without session/cancel')
  await until('only head item leaves queuedTurns in FIFO order', () => {
    const q = fx.row()?.queued
    return Array.isArray(q) && q.length === 1 && q[0] === 'Queued second'
  }, SLOW)

  await until('steered head item marked queued in live session.items', async () => {
    const items = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
    return items.some((it) => it.client_msg_id === 'cmsg-q1' && it.queued === true)
  }, SLOW)

  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'After q1' } })
  fx.pushUpdate({ end: true })
  await until('remaining queued second auto-starts turn 2', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 3, SLOW)
  const at = '2026-12-05T14:10:00Z'
  writeFileSync(join(fx.agyDir, 'brain', SESSION, '.system_generated', 'logs', 'transcript_full.jsonl'), [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'Turn 1' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: at, content: 'Working...' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'Queued first' },
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: at, content: 'After q1' },
    { step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'Queued second' },
    { step_index: 5, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: at, content: 'After q2' },
  ].map((s) => JSON.stringify(s)).join('\n') + '\n')
  const db = new DatabaseSync(join(fx.agyDir, 'conversation_summaries.db'))
  t.after(() => db.close())
  db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, 6, ?, ?, ?)').run(SESSION, 'CASCADE_RUN_STATUS_IDLE', 'FIFO send_now', JSON.stringify([`file://${fx.dir}`]), new Date().toISOString())

  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'After q2' } })
  fx.pushUpdate({ end: true })
  await until('turn 2 finishes', () => fx.row() && fx.row().status !== 'working' && String(fx.row()?.last_text || '').includes('After q2'), SLOW)

  const items = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  const users = items.filter((it) => it.role === 'user')
  assert.deepEqual(users.map((u) => [u.text, u.queued === true]), [
    ['Turn 1', false],
    ['Queued first', true],
    ['Queued second', false],
  ])
  assert.equal(items.filter((it) => it.kind === 'turn_duration').length, 2)
})

test('session.queue.send_now falls back to session/cancel on option change or open permission ask', async (t) => {
  const fx = await startFixture(t)
  await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: 'Base turn', assistant: true })
  await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)

  // Option change (mode: plan) must cancel the running prompt rather than steering.
  assert.equal((await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'Plan turn', mode: 'plan', assistant: true })).queued, true)
  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
  await until('option change triggers session/cancel and restarts', () =>
    fx.calls().filter((c) => c.method === 'session/cancel').length === 1 &&
    fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Plan done' } })
  fx.pushUpdate({ end: true })
  await until('plan turn settles', () => fx.row() && fx.row().status !== 'working', SLOW)

  // Open permission ask must also fall back to session/cancel rather than steering.
  fx.n.resolve = () => new Promise(() => {})
  fx.setControl({ askPermission: true })
  await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'Ask turn', mode: 'plan', assistant: true })
  await until('permission card raised', () => fx.n.asked.length === 1, SLOW)
  fx.setControl({ askPermission: false })
  assert.equal((await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'After ask', mode: 'plan', assistant: true })).queued, true)
  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
  await until('open permission ask falls back to session/cancel and starts queued follow-up', () =>
    fx.calls().filter((c) => c.method === 'session/cancel').length === 2 &&
    fx.calls().filter((c) => c.method === 'session/prompt').length === 4, SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'After ask done' } })
  fx.pushUpdate({ end: true })
  await until('ask follow-up settles', () => fx.row() && fx.row().status !== 'working', SLOW)
})

