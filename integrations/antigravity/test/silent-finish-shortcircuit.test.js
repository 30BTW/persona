import assert from 'node:assert/strict'
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { stepsToItems, toPersonaId, transcriptStateEvidence } from '../lib/map.js'

const SESSION = '0c7d2c4e-5b1a-4f3e-9a6d-2f8b1c3d4e5f'
const SLOW = 15_000

const receipt = (visibility, extra = '') =>
  `{"level":"triage","summary":"Checked quietly.","visibility":"${visibility}"${extra}}`

const silentFinishStep = (index, content) => ({
  step_index: index,
  type: 'PLANNER_RESPONSE',
  status: 'DONE',
  created_at: '2026-12-21T11:20:04Z',
  model: 'gemini-4-neon-medium',
  tool_calls: [{ name: 'mcp_persona_supervision_finish', args: { summary: 'All clear.', visibility: 'silent' } }],
})

const generationErrorStep = (index, at = '2026-12-21T11:20:09Z') => ({
  step_index: index,
  type: 'PLANNER_RESPONSE',
  status: 'ERROR',
  error: 'response encountered a generation error',
  created_at: at,
  thinking: 'Confirming completion.',
})

const explicitInput = (index, text, steered = false) => ({
  step_index: index,
  type: 'USER_INPUT',
  source: 'USER_EXPLICIT',
  created_at: '2026-12-21T11:20:03Z',
  content: text,
  ...(steered ? { steered: true } : {}),
})

const receiptStep = (index, body) => ({
  step_index: index,
  type: 'GENERIC',
  status: 'DONE',
  created_at: '2026-12-21T11:20:08Z',
  content: body,
})

test('stepsToItems and transcriptStateEvidence fold trailing generation errors after silent supervision_finish', () => {
  const steps = [
    explicitInput(0, 'supervision ping'),
    silentFinishStep(1),
    receiptStep(2, 'Created At: 2026-12-21T19:20:08+08:00\nCompleted At: 2026-12-21T19:20:09+08:00\n' + receipt('silent')),
    generationErrorStep(3),
    generationErrorStep(4, '2026-12-21T11:20:45Z'),
  ]

  const mapped = stepsToItems(steps)
  assert.equal(mapped.turnError, undefined)
  assert.equal(mapped.items.some((it) => typeof it.text === 'string' && it.text.includes('API Error')), false)

  const evidence = transcriptStateEvidence(steps)
  assert.equal(evidence.last?.failed, false)
})

test('stepsToItems preserves generation errors on ordinary or promoted turns', () => {
  const ordinary = [
    explicitInput(0, 'hello'),
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'ERROR', error: 'response encountered a generation error', created_at: '2026-12-21T11:20:09Z' },
  ]
  const ordinaryMapped = stepsToItems(ordinary)
  assert.equal(ordinaryMapped.turnError?.turn_error, 'response encountered a generation error')
  assert.equal(ordinaryMapped.items.some((it) => typeof it.text === 'string' && it.text.includes('API Error: response encountered a generation error')), true)
  assert.equal(transcriptStateEvidence(ordinary).last?.failed, true)

  const promoted = [
    explicitInput(0, 'supervision ping'),
    silentFinishStep(1),
    receiptStep(2, '{"ok":true,"noop":true,"downgraded":true,"visibility":"user","level":"user"}'),
    generationErrorStep(3),
  ]
  const promotedMapped = stepsToItems(promoted)
  assert.equal(promotedMapped.turnError?.turn_error, 'response encountered a generation error')
  assert.equal(transcriptStateEvidence(promoted).last?.failed, true)
})

for (const [position, steerIndex] of [['before', 1], ['during', 2], ['after', 3]]) {
  test(`steered user interjection ${position} the silent receipt keeps the trailing error visible and the input once`, () => {
    const steps = [
      explicitInput(0, 'supervision ping'),
      silentFinishStep(1),
      receiptStep(2, receipt('silent')),
      generationErrorStep(3),
    ]
    // Rebuild the ordering so the steer lands at the requested position.
    if (position === 'before') {
      steps.splice(1, 0, explicitInput(1, 'Interject before the call.', true))
      steps[2].step_index = 2
      steps[3].step_index = 3
      steps[4].step_index = 4
    } else if (position === 'during') {
      steps.splice(2, 0, explicitInput(2, 'Interject while the finish tool runs.', true))
      steps[3].step_index = 3
      steps[4].step_index = 4
    } else {
      steps.splice(3, 0, explicitInput(3, 'Interject after the receipt.', true))
      steps[4].step_index = 4
    }

    const mapped = stepsToItems(steps)
    assert.equal(
      mapped.turnError?.turn_error,
      'response encountered a generation error',
      `interjection ${position} must block silent tail-noise suppression`,
    )
    const steerText = `Interject ${position === 'before' ? 'before the call.' : position === 'during' ? 'while the finish tool runs.' : 'after the receipt.'}`
    const steerItems = mapped.items.filter((it) => typeof it.text === 'string' && it.text.includes(steerText))
    assert.equal(steerItems.length, 1, `interjection ${position} must project exactly once`)
    const errorItems = mapped.items.filter((it) => typeof it.text === 'string' && it.text.includes('generation error'))
    assert.equal(errorItems.length, 1, `interjection ${position} must keep exactly one error item`)
  })
}

test('noop and downgraded silent receipts do not suppress the trailing generation error', () => {
  for (const body of [
    receipt('silent', ',"noop":true'),
    receipt('silent', ',"downgraded":true'),
  ]) {
    const steps = [
      explicitInput(0, 'supervision ping'),
      silentFinishStep(1),
      receiptStep(2, body),
      generationErrorStep(3),
    ]
    const mapped = stepsToItems(steps)
    assert.equal(mapped.turnError?.turn_error, 'response encountered a generation error')
  }
})

test('an invalid noop receipt locks suppression even when a later receipt is valid', () => {
  const steps = [
    explicitInput(0, 'supervision ping'),
    silentFinishStep(1),
    receiptStep(2, receipt('silent', ',"noop":true')),
    silentFinishStep(3),
    receiptStep(4, receipt('silent')),
    generationErrorStep(5),
  ]
  const mapped = stepsToItems(steps)
  assert.equal(mapped.turnError?.turn_error, 'response encountered a generation error')
  assert.equal(transcriptStateEvidence(steps).last?.failed, true)
})

test('a sibling tool error or a later tool call invalidates silent tail-noise suppression', () => {
  const siblingError = [
    explicitInput(0, 'supervision ping'),
    {
      ...silentFinishStep(1),
      tool_calls: [
        { name: 'mcp_persona_supervision_finish', args: { summary: 'All clear.', visibility: 'silent' } },
        { name: 'mcp_persona_agent_send', args: { text: 'continue' } },
      ],
    },
    receiptStep(2, receipt('silent')),
    { step_index: 3, type: 'GENERIC', status: 'ERROR', error: 'tool failed', created_at: '2026-12-21T11:20:09Z' },
    generationErrorStep(4),
  ]
  assert.equal(stepsToItems(siblingError).turnError?.turn_error, 'response encountered a generation error')

  const laterCall = [
    explicitInput(0, 'supervision ping'),
    silentFinishStep(1),
    receiptStep(2, receipt('silent')),
    {
      step_index: 3, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-12-21T11:20:09Z',
      tool_calls: [{ name: 'mcp_persona_agent_send', args: { text: 'continue' } }],
    },
    generationErrorStep(4),
  ]
  assert.equal(stepsToItems(laterCall).turnError?.turn_error, 'response encountered a generation error')
})

test('unresolved sibling tool in the same planner batch keeps trailing generation errors visible', () => {
  const unresolvedPlannerErr = [
    explicitInput(0, 'supervision ping'),
    {
      ...silentFinishStep(1),
      tool_calls: [
        { name: 'mcp_persona_supervision_finish', args: { summary: 'All clear.', visibility: 'silent' } },
        { name: 'mcp_persona_agent_send', args: { text: 'continue' } },
      ],
    },
    receiptStep(2, receipt('silent')),
    generationErrorStep(3),
    generationErrorStep(4, '2026-12-21T11:20:10Z'),
  ]
  const mappedPlanner = stepsToItems(unresolvedPlannerErr)
  assert.equal(mappedPlanner.turnError?.turn_error, 'response encountered a generation error')
  assert.equal(mappedPlanner.items.some((it) => typeof it.text === 'string' && it.text.includes('API Error: response encountered a generation error')), true)
  assert.equal(transcriptStateEvidence(unresolvedPlannerErr).last?.failed, true)

  const unresolvedErrorMsg = [
    explicitInput(0, 'supervision ping'),
    {
      ...silentFinishStep(1),
      tool_calls: [
        { name: 'mcp_persona_supervision_finish', args: { summary: 'All clear.', visibility: 'silent' } },
        { name: 'mcp_persona_agent_send', args: { text: 'continue' } },
      ],
    },
    receiptStep(2, receipt('silent')),
    { step_index: 3, type: 'ERROR_MESSAGE', status: 'DONE', error: 'response encountered a generation error', created_at: '2026-12-21T11:20:09Z' },
  ]
  const mappedErrMsg = stepsToItems(unresolvedErrorMsg)
  assert.equal(mappedErrMsg.turnError?.turn_error, 'response encountered a generation error')
  assert.equal(transcriptStateEvidence(unresolvedErrorMsg).last?.failed, true)

  // When the sibling tool resolves cleanly, trailing generation error noise still folds.
  const resolvedSibling = [
    explicitInput(0, 'supervision ping'),
    {
      ...silentFinishStep(1),
      tool_calls: [
        { name: 'mcp_persona_supervision_finish', args: { summary: 'All clear.', visibility: 'silent' } },
        { name: 'mcp_persona_agent_send', args: { text: 'continue' } },
      ],
    },
    receiptStep(2, receipt('silent')),
    receiptStep(3, '{"ok":true}'),
    generationErrorStep(4),
  ]
  const mappedResolved = stepsToItems(resolvedSibling)
  assert.equal(mappedResolved.turnError, undefined)
  assert.equal(mappedResolved.items.some((it) => typeof it.text === 'string' && it.text.includes('API Error')), false)
  assert.equal(transcriptStateEvidence(resolvedSibling).last?.failed, false)
})

test('quota and other model errors after a silent receipt stay visible', () => {
  const quota = [
    explicitInput(0, 'supervision ping'),
    silentFinishStep(1),
    receiptStep(2, receipt('silent')),
    { step_index: 3, type: 'PLANNER_RESPONSE', status: 'ERROR', error: 'quota_exhausted: usage limit reached', created_at: '2026-12-21T11:20:09Z' },
  ]
  const mapped = stepsToItems(quota)
  assert.equal(mapped.turnError?.turn_error, 'quota_exhausted: usage limit reached')
  assert.equal(transcriptStateEvidence(quota).last?.failed, true)
})

const FAKE_SCRIPT = `
import { appendFileSync, existsSync } from 'node:fs'
import { createInterface } from 'node:readline'

const args = process.argv.slice(2)
const record = args[args.indexOf('--record') + 1]
const log = (obj) => appendFileSync(record, JSON.stringify(obj) + '\\n')
const send = (obj) => process.stdout.write(JSON.stringify(obj) + '\\n')
const SESSION = '${SESSION}'
let promptId = null

log({ started: process.pid })

const rl = createInterface({ input: process.stdin })
rl.on('line', (line) => {
  if (!line.trim()) return
  const msg = JSON.parse(line)
  log(msg)
  if (msg.method === 'initialize') {
    send({ jsonrpc: '2.0', id: msg.id, result: { protocolVersion: 1, agentCapabilities: { loadSession: true } } })
    return
  }
  if (msg.method === 'session/new' || msg.method === 'session/load') {
    send({ jsonrpc: '2.0', id: msg.id, result: { sessionId: SESSION } })
    return
  }
  if (msg.method === 'session/set_mode' || msg.method === 'session/set_model' || msg.method === 'session/set_config_option') {
    send({ jsonrpc: '2.0', id: msg.id, result: {} })
    return
  }
  if (msg.method === 'session/cancel') {
    // The native-settlement runtime must never send this path after a silent finish.
    if (promptId !== null) {
      const id = promptId
      promptId = null
      send({ jsonrpc: '2.0', id, result: { stopReason: 'cancelled' } })
    }
    return
  }
  if (msg.method === 'session/prompt') {
    const text = (msg.params?.prompt || []).map((b) => b.text || '').join('')
    const deferredKind = ['DEFERRED_SILENT_TAIL', 'DEFERRED_SILENT_QUOTA'].find((marker) => text.includes(marker))
    if (deferredKind) {
      promptId = msg.id
      const resumeFlag = record + '.resume'
      const waitResume = setInterval(() => {
        if (!existsSync(resumeFlag)) return
        clearInterval(waitResume)
        send({
          jsonrpc: '2.0',
          method: 'session/update',
          params: {
            sessionId: SESSION,
            update: {
              sessionUpdate: 'tool_call',
              toolCallId: 'tc-sf-deferred',
              name: 'mcp_persona_supervision_finish',
              status: 'in_progress',
              rawInput: { visibility: 'silent', summary: 'Checked quietly.' },
            },
          },
        })
        setTimeout(() => {
          send({
            jsonrpc: '2.0',
            method: 'session/update',
            params: {
              sessionId: SESSION,
              update: {
                sessionUpdate: 'tool_call_update',
                toolCallId: 'tc-sf-deferred',
                status: 'completed',
                content: [{ type: 'content', content: { type: 'text', text: '{"level":"triage","summary":"Checked quietly.","visibility":"silent"}' } }],
              },
            },
          })
          setTimeout(() => {
            const message = deferredKind === 'DEFERRED_SILENT_TAIL'
              ? 'response encountered a generation error'
              : 'quota_exhausted: usage limit reached'
            send({ jsonrpc: '2.0', id: msg.id, error: { code: -32603, message } })
          }, 30)
        }, 20)
      }, 20)
      return
    }
    const silentKind = ['SILENT_CLEAN', 'SILENT_TAIL', 'SILENT_PROMOTED', 'SILENT_NOOP', 'SILENT_QUOTA', 'PARALLEL_TOOLS']
      .find((marker) => text.includes(marker))
    if (silentKind) {
      promptId = msg.id
      const finishName = 'mcp_persona_supervision_finish'
      send({
        jsonrpc: '2.0',
        method: 'session/update',
        params: {
          sessionId: SESSION,
          update: {
            sessionUpdate: 'tool_call',
            toolCallId: 'tc-sf-1',
            name: finishName,
            status: 'in_progress',
            rawInput: { visibility: 'silent', summary: 'Checked quietly.' },
          },
        },
      })
      let receiptText = '{"level":"triage","summary":"Checked quietly.","visibility":"silent"}'
      if (silentKind === 'SILENT_PROMOTED') receiptText = '{"visibility":"user","summary":"Visible."}'
      if (silentKind === 'SILENT_NOOP') receiptText = '{"visibility":"silent","noop":true,"downgraded":true,"summary":"No-op."}'
      const finish = () => send({
        jsonrpc: '2.0',
        method: 'session/update',
        params: {
          sessionId: SESSION,
          update: {
            sessionUpdate: 'tool_call_update',
            toolCallId: 'tc-sf-1',
            status: 'completed',
            content: [{ type: 'content', content: { type: 'text', text: receiptText } }],
          },
        },
      })
      if (silentKind === 'PARALLEL_TOOLS') {
        send({
          jsonrpc: '2.0',
          method: 'session/update',
          params: { sessionId: SESSION, update: {
            sessionUpdate: 'tool_call', toolCallId: 'tc-work-1', name: 'mcp_persona_agent_send',
            status: 'in_progress', rawInput: { text: 'continue' } } },
        })
      }
      setTimeout(finish, 20)
      if (silentKind === 'PARALLEL_TOOLS') {
        setTimeout(() => send({
          jsonrpc: '2.0',
          method: 'session/update',
          params: { sessionId: SESSION, update: {
            sessionUpdate: 'tool_call_update', toolCallId: 'tc-work-1', status: 'completed',
            content: [{ type: 'content', content: { type: 'text', text: 'Sent ok.' } }] } },
        }), 120)
      }
      setTimeout(() => {
        if (silentKind === 'SILENT_TAIL') {
          send({ jsonrpc: '2.0', id: msg.id, error: { code: -32603, message: 'response encountered a generation error' } })
        } else if (silentKind === 'SILENT_QUOTA') {
          send({ jsonrpc: '2.0', id: msg.id, error: { code: -32603, message: 'quota_exhausted: usage limit reached' } })
        } else if (silentKind === 'SILENT_PROMOTED' || silentKind === 'SILENT_NOOP') {
          send({ jsonrpc: '2.0', id: msg.id, error: { code: -32603, message: 'response encountered a generation error' } })
        } else {
          send({
            jsonrpc: '2.0',
            method: 'session/update',
            params: { sessionId: SESSION, update: {
              sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Closing sentence.' } } },
          })
          send({ jsonrpc: '2.0', id: msg.id, result: { stopReason: 'end_turn' } })
        }
      }, silentKind === 'PARALLEL_TOOLS' ? 180 : 60)
      return
    }
    send({
      jsonrpc: '2.0',
      method: 'session/update',
      params: {
        sessionId: SESSION,
        update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Next turn reply.' } },
      },
    })
    send({ jsonrpc: '2.0', id: msg.id, result: { stopReason: 'end_turn' } })
  }
})
`

async function startRuntime(t, runtimeOptions = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-silent-native-'))
  const record = join(dir, 'record.jsonl')
  const fakePath = join(dir, 'fake-acp.mjs')
  const agyBin = join(dir, 'agy')
  const agyDir = join(dir, 'config')
  writeFileSync(record, '')
  writeFileSync(fakePath, FAKE_SCRIPT)
  writeFileSync(agyBin, `#!/bin/sh\nexec '${process.execPath}' '${fakePath}' --record '${record}' "$@"\n`)
  chmodSync(agyBin, 0o755)
  mkdirSync(join(agyDir, 'brain', SESSION), { recursive: true })
  const logs = []
  const received = () => readFileSync(record, 'utf8').split('\n').filter(Boolean).map((line) => JSON.parse(line))
  t.after(() => {
    for (const m of received()) {
      if (m.started) {
        try { process.kill(m.started, 'SIGKILL') } catch {}
      }
    }
    rmSync(dir, { recursive: true, force: true })
  })

  const n = await startFakeNode(t)
  const runtime = createAgyRuntime({ agyBin, agyDir, home: dir, socketPath: n.path, log: (line) => logs.push(String(line)), ...runtimeOptions })
  t.after(() => runtime.stop())
  runtime.start()
  await n.ready
  return { n, runtime, received, logs, resume: () => writeFileSync(record + '.resume', '') }
}

const sessionRow = (n, pid) =>
  n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)

for (const [marker, { expectError, label }] of [
  ['SILENT_CLEAN', { expectError: false, label: 'native end_turn' }],
  ['SILENT_TAIL', { expectError: false, label: 'tail generation error settles as noise' }],
  ['PARALLEL_TOOLS', { expectError: false, label: 'parallel sibling tools finish natively' }],
  ['SILENT_PROMOTED', { expectError: true, label: 'promoted receipt keeps the error' }],
  ['SILENT_NOOP', { expectError: true, label: 'noop receipt keeps the error' }],
  ['SILENT_QUOTA', { expectError: true, label: 'quota error is never swallowed' }],
]) {
  test(`runtime settles ${label} without a silent_finish cancel and the next prompt is clean`, async (t) => {
    const { n, runtime, received, logs } = await startRuntime(t)
    const { session } = await n.peer.call('session.start', { cwd: tmpdir(), prompt: marker, assistant: true })
    const pid = session.session_id
    assert.equal(pid, toPersonaId(SESSION))

    await until('turn settled idle', () => runtime.idle(), SLOW)
    assert.equal(received().filter((m) => m.method === 'session/cancel').length, 0,
      'native silent finish must not send session/cancel')
    assert.equal(logs.some((line) => line.includes('path=silent_finish')), false,
      'no path=silent_finish cancel may be logged')

    const row = await until('sessions row reflects the outcome', () => {
      const current = sessionRow(n, pid)
      if (!current) return false
      const settled = expectError ? String(current.turn_error || '').length > 0 : !current.turn_error
      return settled ? current : false
    }, SLOW)
    if (expectError) {
      assert.ok(String(row.turn_error || '').length > 0, `${marker} must surface its error, got ${JSON.stringify(row.turn_error)}`)
    } else {
      assert.equal(row.turn_error || '', '', `${marker} must settle without a turn error`)
    }

    // The first prompt is settled exactly once: no hidden replay/retry.
    const promptsBefore = received().filter((m) => m.method === 'session/prompt').length
    assert.equal(promptsBefore, 1)

    // A follow-up message executes cleanly with no stale cancel or dirty queue.
    await n.peer.call('session.send', { session_id: pid, text: 'NEXT_TURN', assistant: true })
    await until('follow-up prompt settled cleanly', () => {
      const prompts = received().filter((m) => m.method === 'session/prompt')
      return prompts.length === 2 && runtime.idle()
    }, SLOW)
    assert.equal(received().filter((m) => m.method === 'session/cancel').length, 0)
  })
}

for (const [marker, { expectError, label }] of [
  ['DEFERRED_SILENT_TAIL', { expectError: false, label: 'tail generation error after deferred finishPending settles quietly' }],
  ['DEFERRED_SILENT_QUOTA', { expectError: true, label: 'quota error after deferred finishPending stays visible' }],
]) {
  test(`deferred finishPending: ${label} (#50484)`, { timeout: 10_000 }, async (t) => {
    const { n, runtime, received, resume } = await startRuntime(t, {
      foregroundLimitMs: 100,
      promptInactivityMs: 0,
      exportPollMs: 20,
    })
    const { session } = await n.peer.call('session.start', { cwd: tmpdir(), prompt: marker, assistant: true })
    const pid = session.session_id
    await until('foreground yielded before silent_finish', () => sessionRow(n, pid)?.turn_error_code === 'foreground_unconfirmed', SLOW)
    const beforeResume = n.all('runtime.sessions').length
    resume()
    await until('deferred turn settled idle', () => runtime.idle(), SLOW)
    const row = await until('post-idle sessions row reflects deferred outcome', () => {
      const current = sessionRow(n, pid)
      if (!current || n.all('runtime.sessions').length <= beforeResume || current.status === 'working' || current.turn_error_code === 'foreground_unconfirmed') {
        return false
      }
      return expectError ? (String(current.turn_error || '').length > 0 ? current : false) : current
    }, SLOW)
    if (expectError) {
      assert.match(String(row.turn_error || ''), /quota_exhausted/)
    } else {
      assert.equal(row.turn_error || '', '')
    }
    assert.equal(received().filter((m) => m.method === 'session/cancel').length, 0)
  })
}

test('stepsToItems and transcriptStateEvidence fold trailing generation errors after atomic silent interaction_answer and preserve fail-visible boundaries', () => {
  const answerCall = {
    step_index: 1,
    type: 'PLANNER_RESPONSE',
    status: 'DONE',
    created_at: '2026-12-21T11:20:04Z',
    model: 'gemini-4-neon-medium',
    tool_calls: [{ name: 'mcp_persona_interaction_answer', args: { interaction_id: 'ix1', allow: true, reason: 'Safe.', finish_silent: true } }],
  }
  const silentSteps = [
    explicitInput(0, 'routed card'),
    answerCall,
    receiptStep(2, '{"level":"triage","result":"Allowed.","summary":"Safe.","visibility":"silent"}'),
    generationErrorStep(3),
  ]
  const mappedSilent = stepsToItems(silentSteps)
  assert.equal(mappedSilent.turnError, undefined)
  assert.equal(mappedSilent.items.some((it) => typeof it.text === 'string' && it.text.includes('API Error')), false)
  assert.equal(transcriptStateEvidence(silentSteps).last?.failed, false)

  for (const [label, body] of [
    ['promoted', '{"downgraded":true,"level":"user","noop":true,"result":"Allowed.","visibility":"user"}'],
    ['noop', '{"noop":true,"ok":true,"result":"Allowed."}'],
    ['finish_error', '{"finish_error":"hold expired","noop":true,"ok":true,"result":"Allowed."}'],
    ['plain_text', 'Allowed; delivered.'],
  ]) {
    const steps = [explicitInput(0, 'routed card'), answerCall, receiptStep(2, body), generationErrorStep(3)]
    const mapped = stepsToItems(steps)
    assert.match(String(mapped.turnError?.turn_error || ''), /generation error/, `${label} must preserve trailing generation error`)
    assert.equal(transcriptStateEvidence(steps).last?.failed, true, `${label} must stay failed`)
  }
})
