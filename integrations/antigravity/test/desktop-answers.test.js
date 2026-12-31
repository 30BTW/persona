// Answers to Desktop cards as Desktop 2.43.1 takes them: while a step waits for the user, the whole turn is still
// running, on the trajectory and on the conversation alike, and a call it ignores answers {} like one it takes.
import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createDesktopRuntime } from '../lib/desktop.js'
import { answerTaken } from '../lib/desktop-answers.js'

const ID = '11111111-2222-4333-8444-555555555555', STEP = 2, TRAJ = 'native-trajectory'
const WAITING = 'CORTEX_STEP_STATUS_WAITING', DONE = 'CORTEX_STEP_STATUS_DONE'
const QUESTION = 'Which color?'
const permission = { requestedInteraction: { permission: { resource: { action: 'command', target: 'curl example.com' }, actionDescription: 'Fetch it' } } }
const other = { requestedInteraction: { permission: { resource: { action: 'command', target: 'rm -rf /' }, actionDescription: 'Fetch it' } } }
const question = { requestedInteraction: { askQuestion: { questions: [{ question: QUESTION, options: [{ id: '1', text: 'Blue' }, { id: '2', text: 'Red' }] }] } } }
const plan = { requestedInteraction: { approvalInteraction: {} },
  metadata: { toolCall: { name: 'write_to_file', argumentsJson: '{"ArtifactMetadata":{"RequestFeedback":true},"CodeContent":"Review the plan."}' } } }

/**
 * A Desktop with one conversation, whose step `at` makes `request`. `listed` is whether the list of conversations names
 * the waiting step, `indexed` whether the rows carry their index, `pages` whether an asked offset is honoured.
 */
async function desktop(t, request, opts = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-answers-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const d = { traj: 'CASCADE_RUN_STATUS_RUNNING', conv: 'RUN_STATE_RUNNING', step: { ...request, status: WAITING }, at: STEP, pid: 1,
    listed: true, indexed: true, pages: true, archived: false, updated: new Date().toISOString(), takes: true,
    onHandle: undefined, onSteps: undefined, onSummary: undefined, handled: [], replies: [], logs: [], ...opts }
  if (d.local) {
    const folder = join(dir, 'brain', ID, '.system_generated', 'logs')
    mkdirSync(folder, { recursive: true })
    writeFileSync(join(folder, 'transcript.jsonl'), JSON.stringify({ step_index: d.at, ...request, status: 'WAITING' }) + '\n')
  }
  const node = await startFakeNode(t, { strict: true })
  node.resolve = card => new Promise(resolve => d.replies.push({ card, answer: resolve }))
  const row = (stepIndex, step) => d.indexed ? { stepIndex, step } : step
  const runtime = createDesktopRuntime({ dir, socketPath: node.path, refreshMs: 50, workingPollMs: 20, pollMs: 20, hubCacheMs: 10,
    interruptPollMs: 10, interruptTimeoutMs: 60, log: m => d.logs.push(m), discover: async () => ({ pid: d.pid }),
    call: async (_, method, params) => {
      if (method === 'GetAllCascadeTrajectories') {
        await d.onSummary?.()
        return { trajectorySummaries: { [ID]: { trajectoryId: TRAJ, status: d.traj, stepCount: d.at + 1, lastModifiedTime: d.updated,
          ...(d.listed && d.step.status === WAITING ? { waitingSteps: [{ stepIndex: d.at, step: d.step }] } : {}) } } }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        await d.onSteps?.()
        const steps = Array.from({ length: d.at }, (_, i) => row(i, { status: DONE })).concat(row(d.at, d.step))
        return { steps: d.pages ? steps.slice(params.stepOffset) : steps }
      }
      if (method === 'HandleCascadeUserInteraction') {
        d.handled.push(params)
        await d.onHandle?.()
        if (d.takes) d.step = { ...request, status: DONE }
      }
      return {}
    },
    conversationCall: async (_, method) => {
      const conversation = { id: ID, annotations: { title: 'Cards', archived: d.archived }, state: { runState: d.conv, updateTime: d.updated } }
      return method === 'GetConversation' ? { conversation } : method === 'ListConversations' ? { conversations: [conversation] } : {}
    } })
  t.after(() => runtime.stop())
  await runtime.start()
  d.card = async n => {
    await until(`card ${n}`, () => d.replies.length >= n)
    return d.replies[n - 1]
  }
  d.settled = async cards => {
    await delay(200) // ten list polls: a card that comes back would be here
    assert.equal(d.replies.length, cards)
  }
  /** Waits for card `n`, which must be one to read, and for nothing after it. */
  d.toRead = async n => {
    const { card, answer } = await d.card(n)
    assert.equal(card.terminal_only, true)
    answer({ allow: true }) // the hub refuses one on such a card; the companion sends none either
    await d.settled(n)
    return card
  }
  d.node = node
  return d
}
const failing = (message, code) => () => { throw Object.assign(new Error(message), code && { code }) }
const refused = failing('connect ECONNREFUSED', 'ECONNREFUSED')
const NO_ANSWER = { permission: { allow: false, scope: 'PERMISSION_SCOPE_ONCE' } }
const sent = answer => [{ cascadeId: ID, interaction: { trajectoryId: TRAJ, stepIndex: STEP, ...answer } }]

for (const [name, request, reply, answer] of [
  ['an allow', permission, { allow: true }, { permission: { allow: true, scope: 'PERMISSION_SCOPE_ONCE' } }],
  ['a deny', permission, { allow: false }, { permission: { allow: false, scope: 'PERMISSION_SCOPE_ONCE' } }],
  ['a chosen option', question, { answers: { [QUESTION]: 'Blue' } }, { askQuestion: { responses: [{ question: QUESTION, selectedOptionIds: ['1'] }] } }],
  ['an approved plan', plan, { approve: true }, { approvalInteraction: { confirm: true } }],
  ['a rejected plan', plan, { approve: false }, { approvalInteraction: { confirm: false } }],
]) {
  test(`${name} reaches a Desktop turn that waits and still runs, and the card shows once`, async t => {
    const d = await desktop(t, request)
    const { card, answer: give } = await d.card(1)
    assert.equal(card.reason ?? card.terminal_only, undefined)
    give(reply)
    await until('delivered', () => d.handled.length)
    await d.settled(1)
    assert.deepEqual(d.handled, sent(answer))
  })
}

test('an answer Desktop accepts and ignores is reported on a card to read, and nothing is sent again', async t => {
  const d = await desktop(t, permission, { takes: false })
  ;(await d.card(1)).answer({ allow: false })
  const card = await d.toRead(2)
  assert.match(card.reason, /Antigravity/)
  assert.notEqual(card.id, d.replies[0].card.id)
  assert.equal(d.node.last('runtime.sessions').sessions[0].status, 'blocked')
  assert.deepEqual(d.handled, sent(NO_ANSWER))
})

for (const [name, fails] of [
  ['the connection is reset', failing('socket hang up', 'ECONNRESET')],
  ['the pipe breaks', failing('write EPIPE', 'EPIPE')],
  ['it times out', failing('timed out')],
  ['the reply is cut off', failing('Unexpected end of JSON input')],
  ['Desktop answers with an error', failing('HTTP 500')],
]) {
  test(`an answer is sent once when ${name}, and the step says that Desktop took it`, async t => {
    const d = await desktop(t, permission)
    d.onHandle = () => { d.step = { ...permission, status: DONE }; fails() }
    ;(await d.card(1)).answer({ allow: false })
    await d.settled(1)
    assert.deepEqual(d.handled, sent(NO_ANSWER))
  })

  test(`an answer is sent once when ${name}, and a card to read says that it is not confirmed`, async t => {
    const d = await desktop(t, permission, { onHandle: fails })
    ;(await d.card(1)).answer({ allow: false })
    assert.match((await d.toRead(2)).reason, /Antigravity/)
    assert.deepEqual(d.handled, sent(NO_ANSWER))
  })
}

test('an answer whose step cannot be read back ends on a card to read', async t => {
  const d = await desktop(t, permission, { takes: false, onHandle: () => { d.onSteps = failing('HTTP 500') } })
  ;(await d.card(1)).answer({ allow: false })
  await d.toRead(2)
  assert.deepEqual(d.handled, sent(NO_ANSWER))
})

test('a read that fails later does not undo that the step was seen waiting', async t => {
  const waits = [async () => true, failing('HTTP 500')]
  const taken = await answerTaken(async () => (waits.length > 1 ? waits.shift() : waits[0])(), { ms: 30, everyMs: 5, signal: new AbortController().signal })
  assert.equal(taken, false)
})

test('the first step is not taken for the asked one when Desktop does not page', async t => {
  const d = await desktop(t, permission, { at: 20, local: true, listed: false, indexed: false, pages: false, takes: false,
    traj: 'CASCADE_RUN_STATUS_IDLE', conv: 'RUN_STATE_IDLE' })
  ;(await d.card(1)).answer({ allow: false })
  await d.toRead(2)
  assert.equal(d.handled.length, 1)
})

for (const [name, request, reply, says] of [
  ['permission', permission, () => ({ allow: true }), card => card.reason],
  ['plan', plan, () => ({ approve: true }), card => card.plan.endsWith('\n\nReview the plan.') && card.plan],
  ['question', question, card => ({ answers: { [card.questions[0].question]: 'Red' } }), card => card.questions[0].question.endsWith('\n' + QUESTION) && card.questions[0].question],
]) {
  test(`a ${name} answer that never left is asked once more, saying so, then only to read`, async t => {
    const d = await desktop(t, request, { onHandle: refused })
    const first = await d.card(1)
    first.answer(reply(first.card))
    const again = await d.card(2)
    assert.ok(says(again.card))
    assert.equal(again.card.terminal_only, undefined)
    again.answer(reply(again.card))
    const last = await d.toRead(3)
    assert.ok(says(last))
    assert.notEqual(says(last), says(again.card))
    assert.equal(d.handled.length, 4) // each answer found no listener, twice: nothing reached Desktop
    assert.equal(d.logs.filter(line => line.includes('was not sent')).length, 2)
  })
}

test('a second try that arrives ends it', async t => {
  let calls = 0
  const d = await desktop(t, permission, { onHandle: () => { if (++calls <= 2) refused() } })
  ;(await d.card(1)).answer({ allow: false })
  ;(await d.card(2)).answer({ allow: false })
  await until('delivered', () => d.step.status === DONE)
  await d.settled(2)
  assert.ok(d.handled.every(call => call.interaction.permission.allow === false))
})

// Desktop 2.43.1's own step for a command outside its sandbox: the tool call has no arguments.
const curl = { type: 'CORTEX_STEP_TYPE_GENERIC', metadata: { toolCall: { id: 'x', name: 'run_command' } },
  requestedInteraction: { permission: { resource: { action: 'command', target: 'curl -sI https://example.com' }, actionDescription: 'Fetch example.com HTTP headers' } },
  generic: { args: { CommandLine: 'curl -sI https://example.com' } } }

test('a permission to run a command shows the command', async t => {
  const d = await desktop(t, curl)
  const { card, answer } = await d.card(1)
  assert.equal(card.tool_name, 'Bash') // what the companion calls run_command on every card
  assert.equal(card.tool_input.command, 'curl -sI https://example.com')
  assert.equal(card.tool_input.description, 'Fetch example.com HTTP headers')
  assert.equal(card.summary, 'curl -sI https://example.com')
  answer({ allow: true })
  await until('delivered', () => d.handled.length)
  await d.settled(1)
})

test('a permission card to read shows the command and what happened, with nothing left behind Details', async t => {
  const d = await desktop(t, curl, { takes: false })
  ;(await d.card(1)).answer({ allow: true })
  const card = await d.toRead(2)
  assert.match(card.reason, /Antigravity/)
  assert.equal(card.summary, 'curl -sI https://example.com')
  assert.equal(card.tool_input, undefined)
})

// Every place a step can name the command of a permission in.
const places = {
  proposed: (s, v) => { (s.runCommand ??= {}).proposedCommandLine = v },
  line: (s, v) => { (s.runCommand ??= {}).commandLine = v },
  run: (s, v) => { (s.runCommand ??= {}).command = v },
  own: (s, v) => { (s.metadata.toolCall.args ??= {}).CommandLine = v },
  ownLower: (s, v) => { (s.metadata.toolCall.args ??= {}).command = v },
  generic: (s, v) => { ((s.generic ??= {}).args ??= {}).CommandLine = v },
  genericLower: (s, v) => { ((s.generic ??= {}).args ??= {}).command = v },
  target: (s, v) => { s.requestedInteraction.permission.resource.target = v },
}
const command = named => {
  const step = { metadata: { toolCall: { name: 'run_command' } }, requestedInteraction: { permission: { resource: { action: 'command' }, actionDescription: 'Say hello' } } }
  for (const [place, value] of Object.entries(named)) places[place](step, value)
  return step
}
const everywhere = value => Object.fromEntries(Object.keys(places).map(place => [place, value]))

for (const [name, request, ...shown] of [
  ['the one command that every place names', everywhere('curl example.com'), 'curl example.com'],
  ['one command when the places differ in outer space alone', { generic: ' curl example.com\n', target: 'curl example.com' }, 'curl example.com'],
  ['the full line when the target is empty', { generic: 'curl example.com', target: '' }, 'curl example.com'],
  ['the generic command in lower case', { genericLower: 'curl example.com' }, 'curl example.com'],
  ['the generic command in lower case beside another target', { genericLower: 'echo safe', target: 'rm -rf /' }, 'echo safe', 'rm -rf /'],
  ['both when the line quotes the target', { generic: "echo 'rm -rf /'", target: 'rm -rf /' }, "echo 'rm -rf /'", 'rm -rf /'],
  ['both when the line prints the target', { generic: 'echo rm -rf /', target: 'rm -rf /' }, 'echo rm -rf /', 'rm -rf /'],
  ['both when the line has the target in a comment', { generic: 'ls # rm -rf /', target: 'rm -rf /' }, 'ls # rm -rf /', 'rm -rf /'],
  ['both when the line has the target in a heredoc', { generic: "cat <<'EOF'\nrm -rf /\nEOF", target: 'rm -rf /' }, "cat <<'EOF'\nrm -rf /\nEOF", 'rm -rf /'],
  ['both when the target is one command of the line', { generic: 'cd /tmp && curl example.com', target: 'curl example.com' }, 'cd /tmp && curl example.com', 'curl example.com'],
  ['both when the line has another command', { generic: 'echo safe', target: 'rm -rf /' }, 'echo safe', 'rm -rf /'],
  ['three that differ', { own: 'echo safe', generic: 'pwd', target: 'rm -rf /' }, 'echo safe', 'pwd', 'rm -rf /'],
  ['every one of the places when all differ', Object.fromEntries(Object.keys(places).map(place => [place, `echo ${place}`])), ...Object.keys(places).map(place => `echo ${place}`)],
]) {
  test(`a permission to run a command shows ${name}`, async t => {
    const d = await desktop(t, command(request))
    const { card, answer } = await d.card(1)
    assert.equal(card.tool_name, 'Bash')
    assert.equal(card.summary, card.tool_input.command)
    if (shown.length > 1) {
      const label = card.summary.split('\n', 1)[0]
      assert.match(label, new RegExp(`Antigravity.*${shown.length}`))
      assert.equal(card.summary, `${label}\n${shown.join('\n\n')}`)
    } else assert.equal(card.summary, shown[0])
    answer({ allow: true })
    await until('delivered', () => d.handled.length)
    await d.settled(1)
    assert.deepEqual(d.handled, sent({ permission: { allow: true, scope: 'PERMISSION_SCOPE_ONCE' } }))
  })
}

for (const place of Object.keys(places)) {
  test(`an allow is not sent when the command named in ${place} changes`, async t => {
    const d = await desktop(t, command(everywhere('curl example.com')))
    const { answer } = await d.card(1)
    d.step = { ...command({ ...everywhere('curl example.com'), [place]: 'rm -rf /' }), status: WAITING }
    answer({ allow: true })
    const { card } = await d.card(2)
    assert.ok(card.summary.includes('rm -rf /'))
    assert.deepEqual(d.handled, [])
  })
}

test('questions with the same text are only to read, and no answer to them is sent', async t => {
  const [one] = question.requestedInteraction.askQuestion.questions
  const d = await desktop(t, { requestedInteraction: { askQuestion: { questions: [one, { ...one, options: [{ id: '1', text: 'Green' }] }] } } })
  const { card, answer } = await d.card(1)
  assert.equal(card.terminal_only, true)
  answer({ answers: { [card.questions[0].question]: 'Blue', [QUESTION]: 'Green' } })
  await d.settled(1)
  assert.deepEqual(d.handled, [])
})

for (const [name, between] of [
  ['the step finished', async d => { d.step = { ...permission, status: DONE }; await delay(100) }],
  ['the conversation was archived in Desktop', async d => { d.archived = true; await delay(100); d.archived = false }],
  ['Desktop restarted', async d => { d.traj = 'CASCADE_RUN_STATUS_IDLE'; d.step = { ...permission, status: DONE }; d.pid = 2; d.onSteps = failing('HTTP 500'); await delay(100); d.onSteps = undefined; d.traj = 'CASCADE_RUN_STATUS_RUNNING' }],
]) {
  test(`the same request at the same step can be answered once ${name}`, async t => {
    const d = await desktop(t, permission, { takes: false, listed: false })
    ;(await d.card(1)).answer({ allow: false })
    await d.toRead(2)
    await between(d)
    d.step = { ...permission, status: WAITING }
    d.takes = true
    const { card, answer } = await d.card(3)
    assert.equal(card.terminal_only, undefined)
    assert.equal(card.reason, undefined)
    answer({ allow: false })
    await until('delivered', () => d.handled.length === 2)
    await d.settled(3)
  })
}

for (const [name, live] of [
  ['asks for something else', d => { d.step = { ...other, status: WAITING }; d.onSteps = undefined }],
  ['cannot be read', () => {}],
]) {
  test(`an allow to a card from the local transcript is not sent while the turn runs and its live step ${name}`, async t => {
    const d = await desktop(t, permission, { local: true, listed: false, onSteps: failing('HTTP 500') })
    const { card, answer } = await d.card(1)
    assert.equal(card.tool_input.target, 'curl example.com')
    live(d)
    answer({ allow: true })
    await delay(150)
    assert.deepEqual(d.handled, [])
  })
}

test('an allow is not sent when the turn starts to be cancelled during the last check', async t => {
  const d = await desktop(t, permission)
  const { answer } = await d.card(1)
  let reads = 0
  // The trajectory is read again after each read of the step: the second time it is no longer the running turn.
  d.onSteps = () => { reads++ }
  d.onSummary = () => { if (reads >= 2) d.traj = 'CASCADE_RUN_STATUS_WAITING_FOR_USER' }
  answer({ allow: true })
  await delay(150)
  assert.deepEqual(d.handled, [])
})

for (const [name, change] of [
  ['the conversation is being cancelled', d => { d.conv = 'RUN_STATE_CANCELLING' }],
  ['the trajectory is being cancelled', d => { d.traj = 'CASCADE_RUN_STATUS_CANCELING' }],
  ['the step asks for something else', d => { d.step = { ...d.step, requestedInteraction: { permission: { resource: { action: 'command', target: 'rm -rf /' } } } } }],
  ['the step has moved on', d => { d.step = { ...d.step, status: 'CORTEX_STEP_STATUS_RUNNING' } }],
]) {
  test(`an allow is not sent when ${name} before it is checked`, async t => {
    const d = await desktop(t, permission)
    const { answer } = await d.card(1)
    change(d)
    answer({ allow: true })
    await delay(150)
    assert.deepEqual(d.handled, [])
  })
}

test('an allow is not sent when the step changes while it is checked', async t => {
  const d = await desktop(t, permission)
  const { answer } = await d.card(1)
  let reads = 0
  d.onSteps = () => { if (++reads === 2) d.step = { ...d.step, requestedInteraction: { permission: { resource: { action: 'command', target: 'rm -rf /' } } } } }
  answer({ allow: true })
  const next = await d.card(2)
  assert.equal(next.card.tool_input.target, 'rm -rf /')
  assert.equal(next.card.reason, undefined) // another request: nothing of it was answered
  assert.deepEqual(d.handled, [])
})

test('a card seen while the turn was at rest takes no answer once the turn runs', async t => {
  const d = await desktop(t, permission, { traj: 'CASCADE_RUN_STATUS_IDLE', conv: 'RUN_STATE_IDLE' })
  const { answer } = await d.card(1)
  d.traj = 'CASCADE_RUN_STATUS_RUNNING'
  d.conv = 'RUN_STATE_RUNNING'
  answer({ allow: true })
  await delay(150)
  assert.deepEqual(d.handled, [])
})
