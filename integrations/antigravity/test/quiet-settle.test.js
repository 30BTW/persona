import assert from 'node:assert/strict'
import { chmodSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'

// #28809: agy keeps a session/prompt open while it owns background work, and #28628 settles such a turn once its reply
// streamed and only background work is left. A turn whose final reply is exported, with no open ask and nothing new for
// quietSettleMs, settles the same way when that check cannot tell. Each fake below holds its prompt open until
// `<transcript>.release` exists, as agy does.

const RAW = '11111111-2222-4333-8444-555555555555'
const SESSION = `agy-${RAW}`
const AT = '2026-11-27T01:00:00Z'
const AT2 = '2026-11-27T01:15:00Z'
const AT3 = '2026-11-27T01:15:10Z'

async function setupRuntime(t, { summaryStepCount = 2, promptHandler, options = {} }) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-quiet-settle-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const agyDir = join(dir, 'agy')
  const cwd = join(dir, 'work')
  const logsDir = join(agyDir, 'brain', RAW, '.system_generated', 'logs')
  const cacheDir = join(agyDir, 'cache')
  mkdirSync(logsDir, { recursive: true })
  mkdirSync(cacheDir, { recursive: true })
  mkdirSync(cwd, { recursive: true })

  const transcriptPath = join(logsDir, 'transcript_full.jsonl')
  const initialSteps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content: '<USER_REQUEST>\nhi\n</USER_REQUEST>' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT, content: 'Earlier reply.', input_tokens: 4000, cache_read_tokens: 246000, output_tokens: 100 },
  ]
  writeFileSync(transcriptPath, initialSteps.map((s) => JSON.stringify(s)).join('\n') + '\n')

  const dbPath = join(agyDir, 'conversation_summaries.db')
  const db = new DatabaseSync(dbPath)
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle NUMERIC, killed NUMERIC, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)').run(RAW, 'CASCADE_RUN_STATUS_IDLE', summaryStepCount, 'Quiet Test', JSON.stringify([`file://${cwd}`]), AT)
  db.close()

  writeFileSync(join(cacheDir, 'conversation_metadata.json'), JSON.stringify({
    conversations: { [RAW]: { title: 'Quiet Test', workspace: cwd, last_modified: AT } },
  }))

  const fakeScriptPath = join(dir, 'fake-agy.mjs')
  const fakeBin = join(dir, 'fake-agy')
  const fakeScript = `import { appendFileSync, existsSync } from 'node:fs'
import { createInterface } from 'node:readline'
import { DatabaseSync } from 'node:sqlite'

if (process.argv.includes('models')) { console.log('test-model\\tTest Model'); process.exit(0) }
const send = (msg) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...msg }) + '\\n')
const rl = createInterface({ input: process.stdin })
let promptIndex = 0
const ctx = { rawId: ${JSON.stringify(RAW)}, transcriptPath: ${JSON.stringify(transcriptPath)}, dbPath: ${JSON.stringify(dbPath)}, at2: ${JSON.stringify(AT2)}, at3: ${JSON.stringify(AT3)}, appendFileSync, DatabaseSync,
  waitForRelease: (reply) => {
    const check = setInterval(() => {
      if (!existsSync(ctx.transcriptPath + '.release')) return
      clearInterval(check)
      reply()
    }, 20)
  },
}
rl.on('line', (line) => {
  if (!line.trim()) return
  const msg = JSON.parse(line)
  if (msg.method === 'initialize') return send({ id: msg.id, result: { protocolVersion: 1 } })
  if (msg.method === 'session/load') return send({ id: msg.id, result: { currentModeId: 'bypassPermissions' } })
  if (msg.method === 'session/prompt') {
    const idx = promptIndex++
    const text = (msg.params?.prompt || []).map((b) => b.text || '').join('\\n').trim()
    const handle = ${promptHandler.toString()}
    return handle({ msg, idx, text, send, ctx })
  }
  send({ id: msg.id, result: {} })
})
`
  writeFileSync(fakeScriptPath, fakeScript)
  writeFileSync(fakeBin, `#!/bin/sh\nexec "${process.execPath}" "${fakeScriptPath}" "$@"\n`)
  chmodSync(fakeBin, 0o755)

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home: dir,
    agyDir,
    agyBin: fakeBin,
    socketPath: node.path,
    exportPollMs: 20,
    transient401RetryDelayMs: 20,
    retryMs: 50,
    promptInactivityMs: 600_000,
    ...options,
  })
  runtime.start()
  t.after(async () => { await runtime.stop() })
  await node.ready
  const row = () => node.last('runtime.sessions')?.sessions?.find((s) => s.session_id === SESSION)
  await until('runtime registered', () => !!row())
  return { node, runtime, row, transcriptPath, release: () => writeFileSync(transcriptPath + '.release', '') }
}


// The final reply is exported but never streamed: nothing tells the background-only check the reply is over.
function replyWithoutStream({ msg, idx, send, ctx }) {
  const at = new Date().toISOString()
  const step = (s) => ctx.appendFileSync(ctx.transcriptPath, JSON.stringify({ created_at: at, ...s }) + '\n')
  if (idx === 0) {
    step({ step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: '<USER_REQUEST>\ncheck\n</USER_REQUEST>' })
    step({ step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'All checks passed.' })
    return ctx.waitForRelease(() => send({ id: msg.id, result: { stopReason: 'end_turn' } }))
  }
  send({ id: msg.id, result: { stopReason: 'end_turn' } })
}

// A permission ask is open (the node never answers it), and the final reply is exported after it.
function replyAfterOpenAsk({ msg, idx, send, ctx }) {
  const at = new Date().toISOString()
  const step = (s) => ctx.appendFileSync(ctx.transcriptPath, JSON.stringify({ created_at: at, ...s }) + '\n')
  if (idx === 0) {
    step({ step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: '<USER_REQUEST>\ncheck\n</USER_REQUEST>' })
    send({ id: 'perm-1', method: 'session/request_permission', params: {
      sessionId: msg.params.sessionId,
      toolCall: { toolCallId: 'call-1', title: 'Read notes', kind: 'read', rawInput: { path: 'notes.txt' } },
      options: [{ optionId: 'allow', kind: 'allow_once', name: 'Allow' }, { optionId: 'reject', kind: 'reject_once', name: 'Reject' }],
    } })
    step({ step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Waiting for your answer.' })
    return ctx.waitForRelease(() => send({ id: msg.id, result: { stopReason: 'end_turn' } }))
  }
  send({ id: msg.id, result: { stopReason: 'end_turn' } })
}

// The first turn starts a background command and ends; the second streams its reply while that command still runs.
function backgroundFromEarlierTurn({ msg, idx, send, ctx }) {
  const at = new Date().toISOString()
  const step = (s) => ctx.appendFileSync(ctx.transcriptPath, JSON.stringify({ created_at: at, ...s }) + '\n')
  const chunk = (text) => send({ method: 'session/update', params: { sessionId: msg.params.sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text } } } })
  if (idx === 0) {
    step({ step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: '<USER_REQUEST>\nstart the build\n</USER_REQUEST>' })
    step({ step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', tool_calls: [{ name: 'run_command', args: { CommandLine: 'make build' } }] })
    step({ step_index: 4, type: 'GENERIC', source: 'MODEL', status: 'RUNNING', content: `Created At: ${at}\nTool is running as a background task with task id: ${ctx.rawId}/task-4\nTask Description: build` })
    chunk('The build is running.')
    step({ step_index: 5, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'The build is running.' })
    return send({ id: msg.id, result: { stopReason: 'end_turn' } })
  }
  if (idx === 1) {
    step({ step_index: 6, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: '<USER_REQUEST>\nanything else?\n</USER_REQUEST>' })
    chunk('Nothing else for now.')
    step({ step_index: 7, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Nothing else for now.' })
    return ctx.waitForRelease(() => send({ id: msg.id, result: { stopReason: 'end_turn' } }))
  }
  send({ id: msg.id, result: { stopReason: 'end_turn' } })
}

test('a turn whose final reply never streamed settles after the quiet period while agy keeps the prompt open', { timeout: 20_000 }, async (t) => {
  const logs = []
  const { node, row, release } = await setupRuntime(t, { promptHandler: replyWithoutStream, options: { quietSettleMs: 400, log: (line) => logs.push(line) } })
  await node.peer.call('session.send', { session_id: SESSION, text: 'check' })
  await until('turn running', () => row()?.status === 'working')
  await until('quiet turn settled', () => row()?.status === 'done', 5_000)
  assert.ok(logs.some((line) => line.includes('settled a turn 400ms after its final reply')), logs.join('\n'))
  release()
})

test('an open ask keeps a quiet turn from settling', { timeout: 20_000 }, async (t) => {
  const { node, row, release } = await setupRuntime(t, { promptHandler: replyAfterOpenAsk, options: { quietSettleMs: 300 } })
  node.resolve = () => new Promise(() => {})
  await node.peer.call('session.send', { session_id: SESSION, text: 'check' })
  await until('the ask reached the node', () => node.asked.length > 0)
  await new Promise((resolve) => setTimeout(resolve, 1_500))
  // Still waiting on the owner (blocked), not settled as done, five quiet periods later.
  assert.equal(row()?.status, 'blocked')
  release()
})

test('a background command left by an earlier turn lets the next turn settle within the background grace', { timeout: 20_000 }, async (t) => {
  const { node, row, release } = await setupRuntime(t, { promptHandler: backgroundFromEarlierTurn, options: { bgWaitGraceMs: 100 } })
  await node.peer.call('session.send', { session_id: SESSION, text: 'start the build' })
  await until('first turn over', () => row()?.status !== 'working' && row()?.last_text === 'The build is running.')
  await node.peer.call('session.send', { session_id: SESSION, text: 'anything else?' })
  await until('second turn running', () => row()?.status === 'working')
  // quietSettleMs is the default ten minutes: only the background-only settle can end this turn here.
  await until('second turn settled on the earlier background command', () => row()?.status === 'done', 5_000)
  assert.deepEqual(row()?.background?.map((task) => task.id), [`${RAW}/task-4`])
  release()
})
