import assert from 'node:assert/strict'
import { appendFileSync, chmodSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, renameSync, rmSync, statSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { AgyAcpClient } from '../lib/acp.js'
import { toPersonaId } from '../lib/map.js'
import { createQueuedInputs } from '../lib/queued-inputs.js'
import { PromptSession } from '../lib/prompt-session.js'
import { createAgyRuntime } from '../lib/runtime.js'

const FAKE_REWIND = fileURLToPath(new URL('./fake-acp-rewind.mjs', import.meta.url))

const SESSION = '22222222-3333-4444-8555-666666666666'
const SLOW = 15_000
const BACKGROUND_BUSY = { code: 'busy', data: { delivered: 'none', reason: 'background_tasks', retryable: true } }

const FAKE_ACP_SOURCE = `
import { appendFileSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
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
    const { sessionId: target = sessionId, worker_pid, ...update } = JSON.parse(line)
    if (worker_pid !== undefined && worker_pid !== process.pid) continue
    if (update.exit) process.exit(0)
    if (update.end && promptIds.length > 0) {
      cancelled = false
      openPerms.clear()
      while (promptIds.length > 0) send({ id: promptIds.shift(), result: { stopReason: 'end_turn' } })
    } else if (update.replyTo !== undefined) {
      const id = update.replyTo
      promptIds = promptIds.filter(pending => pending !== id)
      send(update.error ? { id, error: update.error } : { id, result: { stopReason: 'end_turn' } })
    } else if (!update.end) {
      send({ method: 'session/update', params: { sessionId: target, update } })
    }
  }
  consumed = lines.length
}, 10)

const input = createInterface({ input: process.stdin })
input.on('line', (line) => {
  const req = JSON.parse(line)
  appendFileSync(\`\${dir}/calls.jsonl\`, JSON.stringify({ ...req, worker_pid: process.pid, receiptDir: process.env.PERSONA_AGY_RECEIPT_DIR }) + '\\n')
  const ctrl = readControl()
  if (req.method === 'initialize') {
    send({ id: req.id, result: { agentCapabilities: { sessionCapabilities: { additionalDirectories: true } } } })
    return
  }
  if (req.method === 'session/new' || req.method === 'session/resume') {
    const resolvedId = req.method === 'session/resume'
      ? (req.params?.sessionId || sessionId)
      : (ctrl.nextSessionId || sessionId)
    // Stand in for the live mcp-proxy: write this worker's pid into the receipt the runtime hands us.
    if (ctrl.confirmMcp) {
      for (const server of req.params?.mcpServers || []) {
        const args = server?.args || []
        const receiptAt = args.indexOf('--receipt')
        if (receiptAt >= 0 && args[receiptAt + 1]) {
          writeFileSync(join(process.env.PERSONA_AGY_RECEIPT_DIR, args[receiptAt + 1]), ctrl.badMcp ? 'proxy_exited' : String(process.pid))
        }
      }
    }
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
      if (ctrl.cancelFirstOnly && promptIds.length > 0) {
        send({ id: promptIds.shift(), result: { stopReason: 'cancelled' } })
      } else {
        while (promptIds.length > 0) send({ id: promptIds.shift(), result: { stopReason: 'cancelled' } })
      }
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
  const makeRuntime = () => createAgyRuntime({
    agyBin,
    agyDir,
    personadBin,
    home: dir,
    socketPath: n.path,
    exportPollMs: 50,
    log: () => {},
    ...runtimeOpts,
  })
  let runtime = makeRuntime()
  t.after(() => runtime.stop())
  runtime.start()
  await n.ready

  const pid = toPersonaId(SESSION)
  const calls = () => readFileSync(join(dir, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const pushUpdate = (update) => {
    const rawId = update.sessionId ?? SESSION
    const request = calls().findLast(call => call.method === 'session/prompt' && call.params.sessionId === rawId)
    appendJsonLine(join(dir, 'updates.jsonl'), { worker_pid: request?.worker_pid, ...update })
  }
  const setControl = (c) => writeFileSync(join(dir, 'control.json'), JSON.stringify(c))
  const row = (id = pid) => n.last('runtime.sessions')?.sessions.find((s) => s.session_id === id)
  const pushedItems = () => n.all('session.items').flatMap((ev) => ev?.items ?? [])
  const restart = async () => {
    const previous = n.peer
    await runtime.stop()
    await previous.done // Drain the old socket before observing the next inventory.
    const before = n.all('runtime.sessions').length
    runtime = makeRuntime()
    runtime.start()
    await until('inventory from the new companion', () => n.all('runtime.sessions').length > before && row(), SLOW)
  }
  return { dir, agyBin, agyDir, personadBin, get runtime() { return runtime }, restart, n, pid, calls, pushUpdate, setControl, row, pushedItems, a2aTokenRequests: () => a2aTokenRequests }
}

function appendJsonLine(path, value) {
  appendFileSync(path, JSON.stringify(value) + '\n')
}

function receiptPaths(fx) {
  return fx.calls().flatMap((call) => {
    if (call.method !== 'session/resume' && call.method !== 'session/new') return []
    return (call.params?.mcpServers || []).flatMap((server) => {
      const args = server?.args || []
      const at = args.indexOf('--receipt')
      return at >= 0 && args[at + 1] ? [join(call.receiptDir, args[at + 1])] : []
    })
  })
}

function removeAllReceipts(fx) {
  for (const path of receiptPaths(fx)) rmSync(path, { force: true })
}

function heldPromptExport(fx) {
  const brain = join(fx.agyDir, 'brain', SESSION)
  const log = join(brain, '.system_generated', 'logs', 'transcript_full.jsonl')
  const marker = join(brain, '.persona-turn-completion')
  let stepIndex = 0
  const step = (type, source, content, client_msg_id, media) => appendJsonLine(log, {
    step_index: stepIndex++, type, source, content, status: 'DONE', created_at: new Date().toISOString(),
    client_msg_id: typeof client_msg_id === 'string' ? client_msg_id : undefined, media,
  })
  const promptRequests = () => fx.calls().filter(call => call.method === 'session/prompt')
  writeFileSync(log, '')
  return {
    marker: () => readFileSync(marker, 'utf8').trim(),
    input: (text, id, media) => step('USER_INPUT', 'USER_EXPLICIT', text, id, media),
    reply: text => step('PLANNER_RESPONSE', 'MODEL', text),
    checkpoint: () => step('CHECKPOINT', 'SYSTEM', '# Resuming from compaction'),
    prompts: () => promptRequests().map(call => call.params.prompt[0].text),
    respond: (index, error) => {
      const { id, worker_pid } = promptRequests()[index]
      fx.pushUpdate({ replyTo: id, worker_pid, error })
    },
  }
}

async function heldQueue(t) {
  const fx = await startFixture(t)
  const history = heldPromptExport(fx)
  const call = (method, params) => fx.n.peer.call(method, { session_id: fx.pid, ...params })
  const queue = async (text, id, options) => {
    const response = await call('session.send', { assistant: true, text, client_msg_id: id, ...options })
    assert.deepEqual(response, { ok: true, queued: true })
  }
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Opening turn', client_msg_id: 'open' })
  await until('first prompt held by ACP', () => history.prompts().length === 1, SLOW)
  history.input('Opening turn')
  const brain = join(fx.agyDir, 'brain', SESSION)
  const journal = () => join(brain, readdirSync(brain).find(name => name.startsWith('.persona-queue-')))
  const blockWrites = () => {
    const path = journal()
    renameSync(path, path + '.saved')
    mkdirSync(path) // Force rename to fail even under a privileged test runner.
    return () => {
      rmSync(path, { recursive: true })
      renameSync(path + '.saved', path)
    }
  }
  return { fx, history, call, queue, journal, blockWrites }
}

test('cold queue retains both acknowledged follow-ups and resumes them once in FIFO order', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  await queue('First follow-up', 'one')
  await queue('Second follow-up', 'two')
  await until('both queued before shutdown', () => fx.row()?.queued?.length === 2)
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['First follow-up', 'Second follow-up'])
  assert.deepEqual(history.prompts(), ['Opening turn'])
  assert.deepEqual((await call('session.items')).items.filter(i => i.role === 'user').map(i => i.text), ['Opening turn'])

  await queue('First follow-up', 'one')
  await call('session.queue.send_now')
  await until('resumed first head', () => history.prompts().length === 2, SLOW)
  history.input('First follow-up')
  history.reply('First reply')
  history.respond(1)
  await until('resumed second head', () => history.prompts().length === 3, SLOW)
  history.input('Second follow-up')
  history.reply('Second reply')
  history.respond(2)
  await until('queue drained', () => fx.runtime.idle())
  await fx.restart()
  assert.equal(fx.row().queued, undefined)
  const users = (await call('session.items')).items.filter(i => i.role === 'user')
  assert.deepEqual(users.slice(1).map(i => [i.text, i.client_msg_id]), [['First follow-up', 'one'], ['Second follow-up', 'two']])
  await call('session.send', { assistant: true, text: 'First follow-up', client_msg_id: 'one' })
  assert.deepEqual(history.prompts(), ['Opening turn', 'First follow-up', 'Second follow-up'])
})

test('a rewritten native history does not inherit a receipt for identical input at the old position', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  await queue('Same body', 'original')
  history.reply('Ready')
  history.respond(0)
  await until('queued input sent', () => history.prompts().length === 2, SLOW)
  history.input('Same body')
  history.reply('Done')
  history.respond(1)
  await until('settled', () => fx.runtime.idle(), SLOW)
  await fx.restart()
  const users = async () => (await call('session.items')).items.filter(item => item.role === 'user')
  assert.equal((await users()).at(-1).client_msg_id, 'original')

  // After a native rewind the same words can occupy the same input ordinal and step index.
  const path = join(fx.agyDir, 'brain', SESSION, '.system_generated', 'logs', 'transcript_full.jsonl')
  const steps = readFileSync(path, 'utf8').trim().split('\n').map(JSON.parse)
  for (const step of steps.slice(2)) step.created_at = new Date(Date.parse(step.created_at) + 60_000).toISOString()
  writeFileSync(path, steps.map(step => JSON.stringify(step) + '\n').join(''))
  await fx.restart()
  const replacement = (await users()).at(-1)
  assert.equal(replacement.text, 'Same body')
  assert.equal(replacement.client_msg_id, undefined)
})

test('cold queue retains edits, equal text with distinct IDs and photo-only input, then honors interrupt', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  const image = { mime: 'image/png', data: 'aW1hZ2U=' }
  await queue('Withdraw me', 'drop')
  await queue('Same text', 'a')
  await queue('Same text', 'b')
  await queue('', 'photo', { images: [image] })
  await call('session.queue.edit', { keep: [2, 3, 1] })
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['Same text', '', 'Same text'])
  await assert.rejects(call('session.send', { text: 'Withdraw me', client_msg_id: 'drop' }), { code: 'cancelled' })
  await queue('Same text', 'b')
  const edited = await call('session.queue.edit', { keep: [1, 2] })
  assert.deepEqual(edited, { queue: ['Same text', '', 'Same text'], images: [null, [image], null] })
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['', 'Same text'])
  await call('session.interrupt')
  await fx.restart()
  assert.equal(fx.row().queued, undefined)
  await assert.rejects(call('session.send', { text: 'Same text', client_msg_id: 'a' }), { code: 'cancelled' })
  assert.deepEqual(history.prompts(), ['Opening turn'])
})

// Baseline JPEG with a quantization table, frame and scan.
const jpeg = Buffer.from('ffd8ffdb0043' + '00'.repeat(65) + 'ffc0000b' + '00'.repeat(9) +
  'ffda000a' + '00'.repeat(8) + '12ff0034ffd9', 'hex')
const photo = { mime: 'image/jpeg', data: jpeg.toString('base64') }

test('native image receipts require the cursor, caption and every image in order, including late files', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'queue-media-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const q = createQueuedInputs(dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
  const second = { ...photo, data: Buffer.concat([jpeg, Buffer.from('two')]).toString('base64') }
  const input = { text: 'Compare', images: [photo, second], clientMsgId: 'photos' }
  q.replace(SESSION, [], [input])
  q.dispatch(SESSION, input, 1, 10)
  const media = input.images.map(({ mime, data }) => ({ mime_type: mime, data }))
  const step = { type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: input.text, media,
    step_index: 11, created_at: new Date(Math.floor(input.dispatch.at / 1000) * 1000).toISOString() }
  const check = steps => q.reconcile(SESSION, steps, () => false)
  for (const change of [{ status: 'RUNNING' }, { step_index: 10 }, { created_at: new Date(0).toISOString() },
    { source: 'MODEL' }, { content: '' }, { media: [] }, { media: media.slice(1) }, { media: media.toReversed() },
    { client_msg_id: 'other' }]) {
    assert.equal(await check([{ ...step, ...change }]), undefined)
  }
  assert.equal(await check([{ ...step, content: 'Earlier' }, step]), undefined)
  const late = [{ ...step, media: [media[0], { mime_type: photo.mime, uri: 'late.jpg' }] }]
  assert.equal(await check(late), undefined)
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'uncertain')
  writeFileSync(join(dir, 'brain', SESSION, 'late.jpg'), Buffer.from(second.data, 'base64'))
  assert.deepEqual(await check(late), [])
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'confirmed')
})

function nativeQueue(t, text) {
  const dir = mkdtempSync(join(tmpdir(), 'queue-text-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const q = createQueuedInputs(dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
  const input = { text, images: [], clientMsgId: 'relay' }
  q.replace(SESSION, [], [input])
  q.dispatch(SESSION, input, 1, 10)
  const step = { type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: text,
    step_index: 11, created_at: new Date(Math.floor(input.dispatch.at / 1000) * 1000).toISOString() }
  const logs = join(dir, 'brain', SESSION, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  return { q, input, step, logs, check: steps => q.reconcile(SESSION, steps, () => false) }
}

test('a whole-file snapshot echo confirms exactly the queued text', async t => {
  const { q, input, step, check } = nativeQueue(t, 'Review @[report.pdf]')
  const refs = '@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]'
  const content = `<USER_REQUEST>\n${input.text}${refs}\n</USER_REQUEST>\n<ADDITIONAL_METADATA>live</ADDITIONAL_METADATA>`
  assert.deepEqual(await check([{ ...step, content }]), [])
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'confirmed')
})

test('a native echo without an ID confirms delivery despite an injected compaction recovery block', async t => {
  const { q, input, step, check } = nativeQueue(t, 'Check progress on the release')
  const recovery = '<persona-context kind="compaction-recovery" checkpoint="cp-1">\nEarlier work, summarized\n</persona-context>'
  assert.equal(await check([{ ...step, content: `Check progress on the release, then stop\n\n${recovery}` }]), undefined)
  assert.equal(await check([{ ...step, content: recovery }]), undefined)
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'uncertain')
  assert.deepEqual(await check([{ ...step, content: `${input.text}\n\n${recovery}` }]), [])
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'confirmed')
})

test('a truncated compact echo confirms a long prompt only from the matching full export step', async t => {
  const text = 'Plan the trip. ' + 'Compare every option in detail. '.repeat(400)
  const { q, input, step, logs, check } = nativeQueue(t, text)
  const compact = { ...step, content: `${text.slice(0, 200)}<truncated ${Buffer.byteLength(text) - 400} bytes>${text.slice(-200)}`,
    truncated_fields: ['content'] }
  const full = join(logs, 'transcript_full.jsonl')
  writeFileSync(full, JSON.stringify({ ...step, content: text.replace('Plan the trip.', 'Plan the move, too.') }) + '\n')
  assert.equal(await check([compact]), undefined)
  writeFileSync(full, JSON.stringify({ ...step, step_index: 112, content: text }) + '\n')
  assert.equal(await check([compact]), undefined)
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'uncertain')
  writeFileSync(full, JSON.stringify({ ...step, content: text }) + '\n')
  assert.deepEqual(await check([compact]), [])
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'confirmed')
})

test('cold queue reconciles supervision and native JPEG echoes without IDs and preserves the unsent photo', async t => {
  const { fx, history, call, queue, journal } = await heldQueue(t)
  const path = join(fx.agyDir, 'brain', SESSION, 'photo one.jpg')
  writeFileSync(path, jpeg)
  const media = [{ mime_type: photo.mime, uri: pathToFileURL(path).href }]
  await queue('Check progress', 'supervision', { context: 'Supervision update' })
  await queue('Compare this', 'caption', { images: [photo] })
  await queue('', 'fresh', { images: [photo] })
  await call('session.queue.send_now')
  await until('supervision sent', () => history.prompts().length === 2, SLOW)
  await call('session.queue.send_now')
  await until('caption sent', () => history.prompts().length === 3, SLOW)
  await fx.runtime.stop()
  history.input('Check progress')
  history.input('Compare this', undefined, media)
  history.reply('Compared')
  await fx.restart()
  assert.deepEqual(fx.row().queued, [''])
  assert.equal(fx.row().turn_error, undefined)
  const snapshot = () => JSON.parse(readFileSync(journal(), 'utf8'))
  assert.deepEqual(snapshot().inputs.map(i => [i.clientMsgId, i.images, i.dispatch]), [['fresh', [photo], undefined]])
  assert.deepEqual(snapshot().receipts.map(r => r.clientMsgId), ['supervision', 'caption'])
  await call('session.queue.send_now')
  await until('photo-only input written', () => history.prompts().length === 4, SLOW)
  assert.deepEqual(fx.calls().filter(c => c.method === 'session/prompt').at(-1).params.prompt,
    [{ type: 'image', mimeType: photo.mime, data: photo.data }])
  await fx.runtime.stop()
  history.input('', undefined, [{ ...media[0], uri: 'photo one.jpg' }])
  history.reply('Received')
  await fx.restart()
  assert.equal(fx.row().queued, undefined)
  assert.deepEqual(snapshot().receipts.map(r => r.clientMsgId), ['supervision', 'caption', 'fresh'])
  await call('session.send', { text: '', client_msg_id: 'fresh', images: [photo] })
  assert.equal(history.prompts().length, 4)
})

test('mismatched native bytes require review while a fresh row can resume and steer independently', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  await queue('Review', 'old', { images: [photo], context: 'Private context' })
  await queue('Resume', 'next')
  await call('session.queue.send_now')
  await until('first steer written', () => history.prompts().length === 2, SLOW)
  const other = Buffer.concat([jpeg, Buffer.from('different')])
  history.input('Review', undefined, [{ mime_type: photo.mime, data: other.toString('base64') }])
  await fx.restart()
  assert.deepEqual(fx.row().queued_unconfirmed, [0])
  assert.equal(fx.row().turn_error, undefined)
  await call('session.queue.send_now')
  await until('next input resumed', () => history.prompts().length === 3, SLOW)
  await queue('Steer', 'steer')
  await call('session.queue.send_now')
  await until('fresh steer written', () => history.prompts().length === 4, SLOW)
  await until('only unknown remains', () => fx.row()?.queued?.length === 1)
  assert.deepEqual(fx.row().queued, ['Review'])
  await assert.rejects(call('session.queue.send_now'), { code: 'echo_unconfirmed' })
  await assert.rejects(call('session.send', { text: 'Review', client_msg_id: 'old' }), { code: 'echo_unconfirmed' })
  await queue('Retained', 'tail', { images: [photo] })
  const expected_queue = ['Review', 'Retained']
  await assert.rejects(call('session.queue.edit', { keep: [1], expected_queue, expected_unconfirmed: [1] }), { code: 'queue_changed' })
  assert.deepEqual(await call('session.queue.edit', { keep: [1], expected_queue, expected_unconfirmed: [0] }), {
    queue: ['Review', 'Retained'], images: [[photo], [photo]],
  })
  history.input('Resume', 'next')
  history.input('Steer', 'steer')
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['Retained'])
  assert.equal(fx.row().queued_unconfirmed, undefined)
  await assert.rejects(call('session.send', { text: 'Review', client_msg_id: 'old' }), { code: 'cancelled' })
  assert.deepEqual(history.prompts(), ['Opening turn', 'Review', 'Resume', 'Steer'])
})

test('cold queue isolates uncertain dispatch until a matching native export arrives', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  await queue('Opening turn', 'repeat')
  await queue('Do this later', 'later')
  history.reply('Ready')
  history.respond(0)
  await until('head written without native echo', () => history.prompts().length === 2, SLOW)
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['Opening turn', 'Do this later'])
  assert.equal(fx.row().turn_error, undefined)
  assert.deepEqual(fx.row().queued_unconfirmed, [0])
  // Prime the rolling history cache before the late native append.
  assert.equal((await call('session.items')).items.filter(item => item.role === 'user').length, 1)
  await assert.rejects(call('session.send', { text: 'Opening turn', client_msg_id: 'repeat' }),
    { code: 'echo_unconfirmed', data: { delivered: 'unknown' } })
  await queue('Do this last', 'last')
  assert.deepEqual(history.prompts(), ['Opening turn', 'Opening turn'])
  history.input('Opening turn', 'repeat')
  await call('session.items')
  await until('late export reconciled without another restart', () => fx.row()?.queued?.[0] === 'Do this later', SLOW)
  await assert.rejects(call('session.queue.edit', {
    keep: [1, 2], expected_queue: ['Opening turn', 'Do this later', 'Do this last'], expected_unconfirmed: [0],
  }), { code: 'queue_changed' })
  await call('session.send_unseen', { text: 'Opening turn', client_msg_id: 'repeat' })
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['Do this later', 'Do this last'])
  assert.deepEqual(history.prompts(), ['Opening turn', 'Opening turn'])
})

test('cold queue refuses to replay a steered prompt when a different ID echoes the same text', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  await queue('Same text', 'steered')
  await call('session.queue.send_now')
  await until('steer written', () => history.prompts().length === 2, SLOW)
  history.input('Same text', 'different')
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['Same text'])
  await assert.rejects(call('session.queue.send_now'), { code: 'echo_unconfirmed' })
  assert.deepEqual(history.prompts(), ['Opening turn', 'Same text'])
})

for (const path of ['steer', 'handoff']) {
  test(`a lost ${path} write receipt cannot dispatch the same head again`, async t => {
    const { fx, history, call, queue } = await heldQueue(t)
    await queue('Do once', 'once')
    const write = AgyAcpClient.prototype._send
    let lose = true
    t.mock.method(AgyAcpClient.prototype, '_send', function (request) {
      const result = write.call(this, request)
      if (request.method === 'session/prompt' && lose) {
        lose = false
        throw new Error('Lost the write receipt')
      }
      return result
    })
    if (path === 'steer') {
      await call('session.queue.send_now')
      await until('steered head reached ACP', () => history.prompts().length === 2, SLOW)
    }
    history.reply('Done')
    history.respond(0)
    // The companion can go idle before the child reads the last write from the pipe.
    await until('handoff or duplicate', () => {
      const count = history.prompts().length
      return count > 2 || count === 2 && fx.runtime.idle()
    }, SLOW)
    assert.deepEqual(history.prompts(), ['Opening turn', 'Do once'])
    await assert.rejects(call('session.queue.send_now'), { code: 'echo_unconfirmed' })
    history.input('Do once', 'once')
    await call('session.items')
    await until('late input confirmed', () => !fx.row()?.queued, SLOW)
  })
}

test('cold queue preserves input for editing without serializing the original execution context', async t => {
  const { fx, history, call, queue, journal } = await heldQueue(t)
  const image = { mime: 'image/png', data: 'aW1hZ2U=' }
  await queue('Plain head', 'plain')
  await queue('Keep the input', 'private', {
    env: { EXAMPLE: 'ephemeral-value' }, context: 'ephemeral-context', images: [image],
  })
  assert.equal(statSync(journal()).mode & 0o777, 0o600)
  assert.doesNotMatch(readFileSync(journal(), 'utf8'), /ephemeral/)
  await fx.restart()
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_changed', data: { delivered: 'none' } })
  assert.deepEqual(await call('session.queue.edit', { keep: [] }), {
    queue: ['Plain head', 'Keep the input'], images: [null, [image]],
  })
  await fx.restart()
  assert.equal(fx.row().queued, undefined)
  assert.deepEqual(history.prompts(), ['Opening turn'])
})

test('cold queue returns main Assistant inputs for a fresh node request in order', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  // The node includes its write policy even when the boundary is currently disabled.
  const policy = { assistant_write_boundary: false, assistant_write_generation: 1 }
  await queue('First task', 'one', policy)
  await queue('Second task', 'two', policy)
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['First task', 'Second task'])
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_changed' })
  // Edit returns one input to the composer at a time. The first refreshed input must wait
  // behind the second until both requests have current authority.
  const fresh = { ...policy, assistant_write_generation: 2 }
  const first = (await call('session.queue.edit', { keep: [1] })).queue[0]
  await queue(first, 'fresh-one', fresh)
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_changed' })
  const second = (await call('session.queue.edit', { keep: [1] })).queue[0]
  await queue(second, 'fresh-two', fresh)
  assert.deepEqual(history.prompts(), ['Opening turn'])
  await call('session.queue.send_now')
  await until('first fresh request', () => history.prompts().length === 2, SLOW)
  history.input(first, 'fresh-one')
  history.reply('Done')
  history.respond(1)
  await until('second fresh request', () => history.prompts().length === 3, SLOW)
  history.input(second, 'fresh-two')
  history.reply('Done')
  history.respond(2)
  await until('both requests settled', () => fx.runtime.idle(), SLOW)
  await fx.restart()
  assert.deepEqual(history.prompts(), ['Opening turn', 'First task', 'Second task'])
  assert.equal(fx.row().queued, undefined)
  const users = (await call('session.items')).items.filter(item => item.role === 'user')
  assert.deepEqual(users.slice(1).map(item => [item.text, item.client_msg_id]),
    [['First task', 'fresh-one'], ['Second task', 'fresh-two']])
})

test('cold queue never acknowledges a failed write, edits only after commit and checks storage before ACP', async t => {
  const { fx, history, call, queue, blockWrites } = await heldQueue(t)
  await queue('Keep the head', 'first')
  await queue('Keep the tail', 'second')
  const restore = blockWrites()
  const failure = { code: 'queue_unavailable', data: { delivered: 'none' } }
  await assert.rejects(call('session.send', { text: 'No receipt', client_msg_id: 'failed' }), failure)
  await assert.rejects(call('session.queue.edit', { keep: [1] }), failure)
  history.reply('Done')
  history.respond(0)
  await until('failed head stopped without draining the tail', () => fx.runtime.idle() && fx.row()?.turn_error, SLOW)
  assert.deepEqual(fx.row().queued, ['Keep the head', 'Keep the tail'])
  assert.deepEqual((await call('session.items')).items.filter(i => i.role === 'user').map(i => i.text), ['Opening turn'])
  restore()
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['Keep the head', 'Keep the tail'])
  assert.deepEqual(history.prompts(), ['Opening turn'])
})

test('a failed queue clear still cancels the active prompt and parks the remaining input', async t => {
  const { fx, history, call, queue, blockWrites } = await heldQueue(t)
  await queue('Keep pending', 'pending')
  const restore = blockWrites()
  await assert.rejects(call('session.interrupt'), { code: 'queue_unavailable' })
  await until('ACP cancellation requested', () => fx.calls().some(c => c.method === 'session/cancel'), SLOW)
  await until('paused with the pending input', () => fx.runtime.idle() && fx.row()?.queued?.[0] === 'Keep pending', SLOW)
  restore()
  await call('session.interrupt')
  await fx.restart()
  assert.equal(fx.row().queued, undefined)
  assert.deepEqual(history.prompts(), ['Opening turn'])
})

test('cold queue rejects a symlink even if the target contains a valid backup', { skip: process.platform === 'win32' }, async t => {
  const { fx, call, queue, journal } = await heldQueue(t)
  await queue('Keep this input', 'one')
  const path = journal()
  const backup = join(fx.dir, 'backup')
  renameSync(path, backup)
  symlinkSync(backup, path)
  await fx.restart()
  assert.equal(fx.row().queued, undefined)
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_unavailable' })
  await assert.rejects(call('session.send', { text: 'A new request' }), { code: 'queue_unavailable' })
  assert.match(readFileSync(backup, 'utf8'), /Keep this input/)
})

test('cold queue never overwrites a journal it cannot read', async t => {
  const { fx, history, call, queue, journal } = await heldQueue(t)
  await queue('Unrecoverable', 'saved')
  const path = journal()
  const original = readFileSync(path, 'utf8')
  const future = JSON.stringify({ ...JSON.parse(original), version: 42 })
  writeFileSync(path, future)
  await fx.restart()
  assert.ok(fx.row().turn_error)
  await assert.rejects(call('session.send', { text: 'Do not overwrite' }), { code: 'queue_unavailable' })
  assert.equal(readFileSync(path, 'utf8'), future)
  // A compatible backup can be restored without restarting or resubmitting from the client.
  writeFileSync(path, original)
  assert.deepEqual(await call('session.queue.edit', { keep: [] }), { queue: ['Unrecoverable'] })
  await until('storage error cleared', () => !fx.row()?.turn_error, SLOW)
  assert.deepEqual(history.prompts(), ['Opening turn'])
})

test('settling successive foregrounds retains one passive ACP request for the session', async () => {
  const client = new AgyAcpClient()
  const writes = []
  const proc = client.proc = {}
  client.ready = true
  client._send = request => writes.push(request)
  const session = new PromptSession(client, SESSION)
  const run = continuing => session.run([], {
    cancelled: () => false, continuing,
    startSteering: send => {
      send([], { onSent() {} })
      send([], { onSent() {} })
    },
    stopSteering() {},
    drain: () => false,
  })

  for (const continuing of [false, true, true]) {
    const result = run(continuing)
    session.settle()
    assert.deepEqual(await result, { semantic: true })
    assert.deepEqual([...client.pending.keys()], [writes[0].id])
  }
  client._onMessage({ id: writes[0].id, result: { stopReason: 'end_turn' } }, proc)
  await until('the passive request retires', () => !session.open)
  assert.equal(client.pending.size, 0)
})

test('a late reply to the held first ACP prompt cannot settle or displace the handed-off queue head', async (t) => {
  const fx = await startFixture(t, {}, { promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20 })
  const history = heldPromptExport(fx)
  const send = (text, steer) => fx.n.peer.call('session.send', {
    session_id: fx.pid, assistant: true, text, steer, client_msg_id: text,
  })
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Initial request' })
  await until('initial request written', () => history.prompts().length === 1)
  await send('First interjection', true)
  await send('Second interjection', true)
  await until('both interjections written', () => history.prompts().length === 3)
  assert.equal((await send('First queued message')).queued, true)
  assert.equal((await send('Second queued message')).queued, true)

  const initial = ['Initial request', 'First interjection', 'Second interjection']
  initial.forEach(history.input)
  history.reply('Reply after the interjections.')
  await until('semantic completion hands off the first head', () => history.prompts().length === 4)
  assert.deepEqual(history.prompts(), [...initial, 'First queued message'])

  history.input('First queued message')
  history.reply('Reply to the first head.')
  history.respond(3)
  await until('its own reply hands off the next head with the first ACP request still open', () => history.prompts().length === 5)
  const ordered = [...initial, 'First queued message', 'Second queued message']
  assert.deepEqual(history.prompts(), ordered)

  history.respond(0, { code: -32000, message: 'Invalid session for the initial request' })
  fx.pushUpdate({ sessionUpdate: 'session_info_update', title: 'Reply barrier' })
  await until('the worker processed the late reply', () => fx.row()?.title === 'Reply barrier')
  assert.equal(fx.row().status, 'working')
  assert.equal(fx.row().turn_error, undefined)
  assert.equal(fx.row().queued, undefined)
  assert.deepEqual(history.prompts(), ordered)
  await assert.rejects(fx.n.peer.call('session.queue.send_now', { session_id: fx.pid }), { code: 'nothing_queued' })

  history.input('Second queued message')
  history.reply('Reply to the second head.')
  await until('the second head settles', () => fx.row()?.status === 'done' && history.marker())
  const items = (await fx.n.peer.call('session.items', { session_id: fx.pid, limit: 50 })).items
  for (const text of ordered.slice(1)) {
    assert.deepEqual(items.filter(item => item.role === 'user' && item.text === text).map(item => item.client_msg_id), [text])
  }
  assert.equal(fx.calls().filter(call => call.method === 'initialize').length, 1)
  assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)
})

// #32474: background work holds the native request open and the message cannot join it. The refusal says so
// (reason background_tasks, which the node words with the session's background tasks) and is not a failed turn, and
// the Persona message leaves the queue: the hub keeps it and sends it again once the work ends.
test('incompatible queue heads are refused for background work and left to the hub while the native prompt stays open', async (t) => {
  for (const [boundary, change, rpc] of [
    ['model', { model: 'other-model' }, 'session/set_model'],
    ['permission mode', { mode: 'plan' }, 'session/set_mode'],
    ['guest permission scope', { guest_policy: { kind: 'guest_chat', tools: ['read_note'] }, guest_token: 'guest-example' }, 'session/resume'],
    ['origin', { origin: 'inbox', origin_token: 'inbox-example', inbox_policy: { deny_read_paths: [] } }, 'session/resume'],
  ]) {
    await t.test(boundary, async (t) => {
      const fx = await startFixture(t, {}, {
        promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120,
      })
      const history = heldPromptExport(fx)
      await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Hold the native request' })
      await until('initial prompt written', () => history.prompts().length === 1)
      history.input('Hold the native request')
      history.reply('The foreground reply is complete.')
      await until('foreground releases before the native reply', () => fx.row()?.status === 'done' && history.marker())
      const original = history.marker()
      const writes = fx.calls().filter(call => call.method === rpc).length
      const text = 'Keep this message for safe delivery.'
      const params = { session_id: fx.pid, assistant: true, text, client_msg_id: 'queued-example', ...change }
      await assert.rejects(fx.n.peer.call('session.send', params), BACKGROUND_BUSY)
      await until('the refused message leaves the queue', () => fx.row()?.status === 'done' && !fx.row().queued)
      assert.equal(fx.row().turn_error, undefined, 'waiting for background work is not a failed model request')
      assert.equal(fx.calls().filter(call => call.method === rpc).length, writes)
      assert.deepEqual(history.prompts(), ['Hold the native request'])
      assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)

      history.respond(0)
      await until('the native request ends', () => fx.runtime.idle(), SLOW)
      const sent = fx.n.peer.call('session.send', params)
      await until('the kept message enters as a new turn', () => history.prompts().length === 2, SLOW)
      await sent
      assert.deepEqual(history.prompts(), ['Hold the native request', text])
      assert.ok(fx.calls().filter(call => call.method === rpc).length > writes, 'the new configuration is applied before delivery')
      history.input(text)
      history.reply('Safe delivery finished.')
      await until('retained message settles', () => fx.row()?.status === 'done' && history.marker() && history.marker() !== original)
      const items = (await fx.n.peer.call('session.items', { session_id: fx.pid, limit: 20 })).items
      assert.deepEqual(items.filter(item => item.text === text).map(item => item.client_msg_id), ['queued-example'])
      assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)
    })
  }
})

// A message already answered queued stays queued behind the background work. Send now says why and changes nothing
// (the owner may decline); Stop background tasks and send ends the held request, and the head goes in as a new turn.
test('Send now behind background work is refused with its reason; stop_background ends the held request and sends the head', async (t) => {
  for (const stop of [false, true]) {
    await t.test(stop ? 'stop and send' : 'decline and wait', async (t) => {
      const fx = await startFixture(t, {}, {
        promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120,
      })
      const history = heldPromptExport(fx)
      await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Start background work' })
      await until('initial prompt written', () => history.prompts().length === 1)
      const text = 'Use the other model next.'
      const queued = await fx.n.peer.call('session.send', { session_id: fx.pid, assistant: true, text, client_msg_id: 'q-other', model: 'other-model' })
      assert.equal(queued.queued, true)
      history.input('Start background work')
      history.reply('Started; it keeps running in the background.')
      await until('foreground releases with the head waiting', () => fx.row()?.status === 'done' && fx.row().queued?.[0] === text && history.marker())
      await new Promise(resolve => setTimeout(resolve, 200)) // past the settle window: the head cannot join
      assert.equal(fx.row().turn_error, undefined)
      await assert.rejects(fx.n.peer.call('session.queue.send_now', { session_id: fx.pid }), BACKGROUND_BUSY)
      assert.equal(fx.row().queued?.[0], text, 'a refused Send now keeps the message queued')
      assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)

      if (stop) await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid, stop_background: true })
      else history.respond(0)
      await until('the head enters as a new turn', () => history.prompts().length === 2, SLOW)
      assert.deepEqual(history.prompts(), ['Start background work', text])
      assert.equal(fx.calls().filter(call => call.method === 'session/cancel').length, stop ? 1 : 0)
      assert.ok(fx.calls().some(call => call.method === 'session/set_model'), 'the head runs on its own model')
      history.input(text, 'q-other')
      history.reply('Now on the other model.')
      await until('the new turn settles', () => fx.row()?.status === 'done' && !fx.row().queued && !fx.row().turn_error, SLOW)
    })
  }
})

// The hub keeps a refused Persona message, so the runtime's queue can be empty when the owner stops the background
// work: stop_background still ends the held request, and the message the hub sends again starts a new turn.
test('stop_background with nothing queued ends the held request so the kept message goes in next', async (t) => {
  const fx = await startFixture(t, {}, {
    promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120,
  })
  const history = heldPromptExport(fx)
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Hold the native request' })
  await until('initial prompt written', () => history.prompts().length === 1)
  history.input('Hold the native request')
  history.reply('Done in the foreground.')
  await until('foreground releases', () => fx.row()?.status === 'done' && history.marker())
  const params = { session_id: fx.pid, assistant: true, text: 'Kept by the hub', client_msg_id: 'kept-1', mode: 'plan' }
  await assert.rejects(fx.n.peer.call('session.send', params), BACKGROUND_BUSY)
  await until('nothing stays queued', () => !fx.row()?.queued)

  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid, stop_background: true })
  await until('the held request ends', () => fx.runtime.idle(), SLOW)
  assert.equal(fx.calls().filter(call => call.method === 'session/cancel').length, 1)
  const sent = fx.n.peer.call('session.send', params)
  await until('the kept message starts a new turn', () => history.prompts().length === 2, SLOW)
  await sent
  assert.deepEqual(history.prompts(), ['Hold the native request', 'Kept by the hub'])
  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid, stop_background: true })
  assert.equal(fx.calls().filter(call => call.method === 'session/cancel').length, 1, 'a turn that runs is not stopped this way')
})

test('compaction checkpoint with an open native prompt keeps the queued continuation on the live MCP receipt and resumes only on the first independent turn', async (t) => {
  const fx = await startFixture(t, { confirmMcp: true }, {
    verifyPersonaMcp: true, promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120,
  })
  const history = heldPromptExport(fx)
  const send = (text, id) => fx.n.peer.call('session.send', { session_id: fx.pid, assistant: true, text, client_msg_id: id })
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Open background work' })
  await until('turn 1 prompt held by ACP', () => history.prompts().length === 1, SLOW)
  await until('initial MCP receipt is live', () => receiptPaths(fx).some(p => existsSync(p)), SLOW)

  // Turn 1 exports a compaction checkpoint and its foreground reply releases while the ACP prompt stays held.
  history.input('Open background work')
  history.reply('Foreground answer.')
  history.checkpoint()
  await until('turn 1 releases while the native prompt stays open', () => fx.row()?.status === 'done' && history.marker(), SLOW)
  // Let the scheduler park on the open PromptSession with the deferred finish pending.
  await new Promise((resolve) => setTimeout(resolve, 60))

  // Queue turn 2 after release: native.next admits it as a continuation before the deferred finish() runs,
  // which is exactly the ordering that used to delete the live receipt and poison the head.
  const turn2Sent = send('Queued continuation', 'q-cont')
  await until('queued turn 2 is sent as a continuation', () => history.prompts().length === 2, SLOW)
  assert.equal(history.prompts()[1], 'Queued continuation')
  await turn2Sent
  assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)
  assert.equal((fx.row()?.turn_error || '').includes('Persona tools'), false)

  // Complete turn 2's own request; the held first request (the background keepalive) still keeps native open.
  history.input('Queued continuation')
  history.reply('Continuation answer.')
  history.respond(1)
  await new Promise((resolve) => setTimeout(resolve, 120))

  // Closing the held native prompt flushes the deferred invalidation; the next message is an independent turn.
  const resumesBeforeClose = fx.calls().filter(call => call.method === 'session/resume').length
  history.respond(0)
  await until('runner drains after the native prompt closes', () => fx.runtime.idle(), SLOW)
  const resumesAtClose = fx.calls().filter(call => call.method === 'session/resume').length
  assert.ok(resumesAtClose >= resumesBeforeClose)

  const turn3 = send('Independent after close', 'q-indep')
  await until('independent turn 3 is sent', () => history.prompts().length === 3, SLOW)
  await turn3
  assert.ok(
    fx.calls().filter(call => call.method === 'session/resume').length > resumesAtClose,
    'the first independent turn must session/resume to reconfirm MCP',
  )
  assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)
  assert.equal((fx.row()?.turn_error || '').includes('Persona tools'), false)

  history.input('Independent after close')
  history.reply('Recovered answer.')
  history.respond(2)
  await until('independent turn settles', () => fx.runtime.idle(), SLOW)
})

test('a compaction checkpoint with no queued turn invalidates after the native prompt closes and the next message resumes MCP', async (t) => {
  const fx = await startFixture(t, { confirmMcp: true }, {
    verifyPersonaMcp: true, promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120,
  })
  const history = heldPromptExport(fx)
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Compact then idle' })
  await until('turn 1 prompt held by ACP', () => history.prompts().length === 1, SLOW)
  await until('initial MCP receipt is live', () => receiptPaths(fx).some(p => existsSync(p)), SLOW)

  history.input('Compact then idle')
  history.reply('Answer before compaction.')
  history.checkpoint()
  await until('turn 1 releases with a checkpoint', () => fx.row()?.status === 'done' && history.marker(), SLOW)

  const resumesBeforeClose = fx.calls().filter(call => call.method === 'session/resume').length
  history.respond(0)
  await until('runner drains after close', () => fx.runtime.idle(), SLOW)

  await fx.n.peer.call('session.send', { session_id: fx.pid, assistant: true, text: 'Next message', client_msg_id: 'next-1' })
  await until('next turn is sent', () => history.prompts().length === 2, SLOW)
  assert.ok(
    fx.calls().filter(call => call.method === 'session/resume').length > resumesBeforeClose,
    'the next independent turn must session/resume to reconfirm MCP',
  )
  assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)

  history.input('Next message')
  history.reply('Next answer.')
  history.respond(1)
  await until('next turn settles', () => fx.runtime.idle(), SLOW)
})

test('a dead MCP receipt while the native prompt is open returns retryable busy instead of poisoning a continuation, then resumes after close', async (t) => {
  const fx = await startFixture(t, { confirmMcp: true }, {
    verifyPersonaMcp: true, promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120,
  })
  const history = heldPromptExport(fx)
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Hold with a failing proxy' })
  await until('turn 1 prompt held by ACP', () => history.prompts().length === 1, SLOW)
  await until('initial MCP receipt is live', () => receiptPaths(fx).some(p => existsSync(p)), SLOW)

  history.input('Hold with a failing proxy')
  history.reply('Foreground answer.')
  await until('turn 1 releases while the native prompt stays open', () => fx.row()?.status === 'done' && history.marker(), SLOW)

  // The proxy dies / its receipt is invalid while the session is still open.
  fx.setControl({ confirmMcp: true, badMcp: true })
  for (const path of receiptPaths(fx)) writeFileSync(path, 'proxy_exited')

  const params = { session_id: fx.pid, assistant: true, text: 'Deliver despite the proxy', client_msg_id: 'dead-receipt' }
  const busyStarted = Date.now()
  await assert.rejects(fx.n.peer.call('session.send', params), BACKGROUND_BUSY)
  const busyElapsed = Date.now() - busyStarted
  // The eligibility gate must hold the head for the settle window and only then return the retryable busy,
  // rather than wrongly dispatching a continuation that fails verifyMcp and poisons steerFailed.
  assert.ok(busyElapsed >= 90, `expected the scheduler settle delay (~120ms), got ${busyElapsed}ms`)
  await until('the refused message is left to the hub that keeps it (#32474)', () => !fx.row()?.queued, SLOW)
  assert.equal(history.prompts().length, 1, 'the head must never be sent as a doomed continuation')
  assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)

  // Restore a healthy proxy for the resume that follows the native prompt closing.
  fx.setControl({ confirmMcp: true })
  const resumesBeforeClose = fx.calls().filter(call => call.method === 'session/resume').length
  history.respond(0)
  await until('the native prompt closes', () => fx.runtime.idle(), SLOW)
  const sent = fx.n.peer.call('session.send', params)
  await until('the kept message is delivered as an independent turn', () => history.prompts().length === 2, SLOW)
  await sent
  assert.ok(
    fx.calls().filter(call => call.method === 'session/resume').length > resumesBeforeClose,
    'closing the native prompt must resume and reconfirm MCP',
  )
  assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)

  history.input('Deliver despite the proxy')
  history.reply('Recovered delivery.')
  history.respond(1)
  await until('recovered turn settles', () => fx.runtime.idle(), SLOW)
  assert.equal((fx.row()?.turn_error || '').includes('Persona tools'), false)
})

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
  assert.deepEqual(fx.row().queued, ['fails in setup'])
  fx.setControl({})
  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
  await until('explicit retry after setup was repaired', () =>
    fx.calls().filter(c => c.method === 'session/prompt').length === 2, SLOW)
  assert.match(JSON.stringify(fx.calls().findLast(c => c.method === 'session/prompt').params.prompt), /fails in setup/)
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

test('keeps steering after a foreground reply settles while a background command runs', { timeout: 20_000 }, async (t) => {
  const fx = await startFixture(t, {}, { bgWaitGraceMs: 0, exportPollMs: 20 })
  const request = 'Start a background check.'
  const reply = 'The check has started.'
  const opts = { model: 'test-model', effort: 'high', assistant: true }
  await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: request, ...opts })
  await fx.n.peer.call('session.watch', { session_id: fx.pid, since_seq: 0 })
  const prompts = () => fx.calls().filter((call) => call.method === 'session/prompt')
  await until('first prompt reached ACP', () => prompts().length === 1)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: reply } })
  await until('the foreground reply is streaming', () => fx.n.last('session.delta')?.text === reply)

  const brain = join(fx.agyDir, 'brain', SESSION)
  const marker = join(brain, '.persona-turn-completion')
  const at = new Date().toISOString()
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: request, created_at: at },
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', tool_calls: [{ name: 'run_command' }], created_at: at },
    { step_index: 2, type: 'GENERIC', status: 'RUNNING', content: 'Tool is running as a background task with task id: ' + SESSION + '/task-1', created_at: at },
    { step_index: 3, type: 'PLANNER_RESPONSE', status: 'DONE', content: reply, created_at: at },
  ]
  const exportSteps = () => {
    for (const file of ['transcript.jsonl', 'transcript_full.jsonl']) {
      writeFileSync(join(brain, '.system_generated', 'logs', file), steps.map((step) => JSON.stringify(step)).join('\n') + '\n')
    }
  }
  exportSteps()
  await until('the foreground reply settled', () => readFileSync(marker, 'utf8').trim())
  assert.equal(fx.runtime.idle(), false, 'the ACP prompt is still pending')
  const firstSettlement = readFileSync(marker, 'utf8')

  const sendSteer = (text) => fx.n.peer.call('session.send', { session_id: fx.pid, text, steer: true, ...opts })
  const first = 'Tell me the next step.'
  assert.deepEqual(await sendSteer(first), { ok: true })
  await until('first steer reached ACP', () => prompts().length === 2)
  assert.equal(readFileSync(marker, 'utf8').trim(), '', 'the old reply must stop settling the resumed turn')
  const resumedReply = 'Review the output.'
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: resumedReply } })
  await until('the resumed reply is streaming', () => fx.n.last('session.delta')?.text === resumedReply)
  assert.ok(fx.n.last('session.live')?.live, 'the settled live tracker must resume with the prompt')

  const second = 'Summarize it too.'
  assert.deepEqual(await sendSteer(second), { ok: true })
  await until('second steer reached the same ACP worker', () => prompts().length === 3)
  assert.equal(fx.row()?.queued, undefined)
  assert.equal(fx.calls().filter((call) => call.method === 'session/cancel').length, 0)
  assert.deepEqual(prompts().map((call) => call.params.prompt[0].text), [request, first, second])

  steps.push(
    { ...steps[0], step_index: 4, content: first },
    { ...steps[3], step_index: 5, content: resumedReply },
    { ...steps[0], step_index: 6, content: second },
    { ...steps[3], step_index: 7, content: 'The output is clear.' },
  )
  exportSteps()
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'The output is clear.' } })
  fx.pushUpdate({ end: true })
  await until('the new reply settles', () => fx.runtime.idle() && readFileSync(marker, 'utf8').trim() && readFileSync(marker, 'utf8') !== firstSettlement)
})

test('publishes foreground completion after repeated background task wakes and accepts a relay', async (t) => {
  const fx = await startFixture(t, {}, { bgWaitGraceMs: 0, exportPollMs: 20 })
  const opts = { model: 'test-model', effort: 'high', assistant: true }
  const request = 'Run the checks.'
  await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: request, ...opts })
  const prompts = () => fx.calls().filter((call) => call.method === 'session/prompt')
  await until('the prompt reached ACP', () => prompts().length === 1)
  const brain = join(fx.agyDir, 'brain', SESSION)
  const marker = join(brain, '.persona-turn-completion')
  const steps = []
  const step = (type, fields = {}) => steps.push({
    step_index: steps.length, type, status: 'DONE', created_at: new Date().toISOString(), ...fields,
  })
  const exportSteps = () => {
    const content = steps.map((s) => JSON.stringify(s)).join('\n') + '\n'
    for (const file of ['transcript.jsonl', 'transcript_full.jsonl']) {
      writeFileSync(join(brain, '.system_generated', 'logs', file), content)
    }
  }
  const startShell = (description) => {
    const id = `${SESSION}/task-${steps.length + 1}`
    const at = new Date().toISOString()
    step('PLANNER_RESPONSE', { tool_calls: [{ name: 'run_command', args: { CommandLine: 'example-check' } }] })
    step('GENERIC', {
      status: 'RUNNING', created_at: at,
      content: `Created At: ${at}\nTool is running as a background task with task id: ${id}\nTask Description: ${description}`,
    })
    return id
  }
  const finishShell = (id) => {
    const at = new Date().toISOString()
    step('SYSTEM_MESSAGE', { created_at: at,
      content: `<SYSTEM_MESSAGE>\n[Message] timestamp=${at} sender=${id} priority=MESSAGE_PRIORITY_HIGH content=Task id "${id}" finished with result: OK\n</SYSTEM_MESSAGE>`,
    })
    exportSteps()
  }
  const reply = (content) => {
    step('PLANNER_RESPONSE', { content })
    exportSteps()
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: content } })
  }
  const running = () => fx.row()?.background?.map(({ id }) => id) ?? []
  const ended = () => fx.row()?.background_ended?.map(({ id }) => id) ?? []

  step('USER_INPUT', { content: request, source: 'USER_EXPLICIT' })
  const long = startShell('Keep the watcher running')
  const first = startShell('Check the first report')
  reply('The checks have started.')
  await until('the first reply was recorded', () => readFileSync(marker, 'utf8').trim())
  await until('the first foreground reply releases Working', () => fx.row()?.status === 'done', 2500)
  assert.deepEqual(running(), [long, first])
  const worker = fx.row().agy_acp_pid
  assert.ok(Number.isInteger(worker) && worker > 0)

  finishShell(first)
  await until('the first report is visible', () => ended().includes(first))
  assert.equal(fx.row()?.status, 'done')
  fx.pushUpdate({ sessionUpdate: 'agent_thought_chunk', content: { text: 'Reviewing the first report.' } })
  await until('model work wakes the foreground', () => fx.row()?.status === 'working')
  const second = startShell('Check the second report')
  reply('The first report is ready.')
  await until('the second foreground reply settles', () => fx.row()?.status === 'done' && running().includes(second))
  assert.deepEqual(running(), [long, second])
  assert.deepEqual(ended(), [first])

  finishShell(second)
  await until('the second report is visible', () => ended().includes(second))
  assert.equal(fx.row()?.status, 'done')
  fx.pushUpdate({ sessionUpdate: 'agent_thought_chunk', content: { text: 'Reviewing the second report.' } })
  await until('model work wakes the foreground again', () => fx.row()?.status === 'working')
  reply('Both reports are ready.')
  await until('the final foreground reply settles', () => fx.row()?.status === 'done')
  assert.deepEqual(running(), [long])
  assert.deepEqual(ended(), [first, second])
  assert.equal(fx.row().agy_acp_pid, worker)
  assert.equal(fx.runtime.idle(), false, 'the ACP request still owns the background command')

  const relay = 'Please summarize both reports.'
  assert.deepEqual(await fx.n.peer.call('session.send', {
    session_id: fx.pid, text: relay, client_msg_id: 'relay-example', ...opts,
  }), { ok: true })
  await until('the relay reaches the same ACP as the first prompt', () => prompts().length === 2)
  const queued = ['Compare the reports.', 'List any follow-up actions.']
  for (const text of queued) {
    assert.deepEqual(await fx.n.peer.call('session.send', {
      session_id: fx.pid, text, ...opts,
    }), { ok: true, queued: true })
  }
  await until('both messages are queued', () => fx.row()?.queued?.length === 2)
  step('USER_INPUT', { content: relay, source: 'USER_EXPLICIT' })
  reply('Here is a summary.')
  await until('the first queued message reaches ACP', () => prompts().length === 3)
  assert.deepEqual(prompts().map((call) => call.params.prompt[0].text), [request, relay, queued[0]])
  await until('the second queued message stays queued', () => fx.row()?.queued?.length === 1)
  assert.deepEqual(fx.row().queued, [queued[1]])
  step('USER_INPUT', { content: queued[0], source: 'USER_EXPLICIT' })
  reply('Here is the comparison.')
  await until('the second queued message reaches ACP after the comparison', () => prompts().length === 4)
  assert.deepEqual(prompts().map((call) => call.params.prompt[0].text), [request, relay, ...queued])
  assert.equal(fx.calls().some((call) => call.method === 'session/cancel'), false)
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

  const steerFile = join(fx.agyDir, 'brain', SESSION, '.persona-steered-inputs')
  assert.equal(existsSync(steerFile), true, 'steered input must persist even before agy creates brain/<rawId>')

  // Export persisted steps without step.steered or client_msg_id to exercise .persona-steered-inputs on settle and cold restart.
  const at = '2026-12-05T14:00:00Z'
  mkdirSync(join(fx.agyDir, 'brain', SESSION, '.system_generated', 'logs'), { recursive: true })
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'First turn' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: at, content: 'Before steer.' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'Steered mid-turn' },
  ]
  const transcript = join(fx.agyDir, 'brain', SESSION, '.system_generated', 'logs', 'transcript_full.jsonl')
  writeFileSync(transcript, steps.map((s) => JSON.stringify(s)).join('\n') + '\n')
  const liveUsers = await until('the confirmed steer appears in the live transcript', async () => {
    const { items } = await fx.n.peer.call('session.items', { session_id: fx.pid })
    const users = items.filter((it) => it.role === 'user')
    return users.length === 2 && users
  }, SLOW)
  assert.deepEqual(liveUsers.map((u) => [u.text, u.queued === true]), [
    ['First turn', false],
    ['Steered mid-turn', true],
  ])
  appendJsonLine(transcript, { ...steps[1], step_index: 3, content: 'After steer.' })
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

  const at = '2026-12-05T14:10:00Z'
  const transcript = join(fx.agyDir, 'brain', SESSION, '.system_generated', 'logs', 'transcript_full.jsonl')
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'Turn 1' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: at, content: 'Working...' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'Queued first' },
  ]
  writeFileSync(transcript, steps.map((step) => JSON.stringify(step)).join('\n') + '\n')
  await until('steered head item marked queued in live session.items', async () => {
    const items = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
    return items.some((it) => it.client_msg_id === 'cmsg-q1' && it.queued === true)
  }, SLOW)

  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'After q1' } })
  fx.pushUpdate({ end: true })
  await until('remaining queued second auto-starts turn 2', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 3, SLOW)
  writeFileSync(transcript, [
    ...steps,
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

test('queues steer: true and cancels on send_now when channel changes instead of steering into stale worker', async (t) => {
  const fx = await startFixture(t)
  const channelA = { id: 'prov-a', auth_mode: 'oauth', rev: 'r1', env: { EXAMPLE_CRED: 'a' } }
  const channelB = { id: 'prov-b', auth_mode: 'oauth', rev: 'r1', env: { EXAMPLE_CRED: 'b' } }

  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    prompt: 'turn on channel A',
    assistant: true,
    channel: channelA,
    client_msg_id: 'cmsg-ch-1',
  })
  await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
  const initsBefore = fx.calls().filter((c) => c.method === 'initialize').length

  // Same channel still steers immediately.
  const sameRes = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'same channel steer',
    assistant: true,
    channel: channelA,
    steer: true,
    client_msg_id: 'cmsg-ch-same',
  })
  assert.equal(sameRes.queued, undefined, 'unchanged channel must still steer mid-turn')
  await until('same-channel steer reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)

  // Different channel must queue instead of steering into channelA's worker.
  const changedRes = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'switch to channel B',
    assistant: true,
    channel: channelB,
    steer: true,
    client_msg_id: 'cmsg-ch-b',
  })
  assert.equal(changedRes.queued, true, 'changed channel must queue instead of steering into active worker')
  assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 2, 'channel change must not steer into active turn')

  // send_now must cancel the active turn and rotate to a fresh worker for channelB.
  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
  await until('send_now cancels turn 1 and starts channel B on a new worker', () =>
    fx.calls().filter((c) => c.method === 'session/cancel').length === 1 &&
    fx.calls().filter((c) => c.method === 'initialize').length > initsBefore &&
    fx.calls().filter((c) => c.method === 'session/prompt').length === 3, SLOW)
  const prompts = fx.calls().filter((c) => c.method === 'session/prompt')
  assert.match(JSON.stringify(prompts[2].params.prompt), /switch to channel B/)

  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'channel B reply' } })
  fx.pushUpdate({ end: true })
  await until('channel B turn settles', () => fx.row()?.status !== 'working', SLOW)
})

test('queues steer: true and rotates attested worker when guest_policy or inbox_policy changes mid-turn', async (t) => {
  await t.test('guest_policy change', async (st) => {
    const fx = await startFixture(st)
    const policyWide = { kind: 'guest_chat', tools: ['read_note', 'write_note'], cwd: fx.dir }
    const policyNarrow = { kind: 'guest_chat', tools: ['read_note'], cwd: fx.dir }

    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      prompt: 'guest turn 1',
      assistant: true,
      guest_policy: policyWide,
      guest_token: 'guest-tok-1',
      client_msg_id: 'cmsg-guest-1',
    })
    await until('guest turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
    assert.equal(fx.n.guestAttestations.length, 1)

    // Identical guest_policy still steers cleanly.
    const sameRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'same guest policy steer',
      assistant: true,
      guest_policy: { kind: 'guest_chat', tools: ['write_note', 'read_note'], cwd: fx.dir },
      guest_token: 'guest-tok-same',
      steer: true,
      client_msg_id: 'cmsg-guest-same',
    })
    assert.equal(sameRes.queued, undefined, 'equivalent guest_policy must still steer')
    await until('same guest policy steer reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)

    // Narrower guest_policy must NOT steer into the wider guest worker.
    const changedRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'narrower guest turn',
      assistant: true,
      guest_policy: policyNarrow,
      guest_token: 'guest-tok-2',
      steer: true,
      client_msg_id: 'cmsg-guest-2',
    })
    assert.equal(changedRes.queued, true, 'changed guest_policy must queue instead of steering')
    assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 2)

    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('send_now cancels turn 1 and attests fresh guest worker with narrower policy', () =>
      fx.calls().filter((c) => c.method === 'session/cancel').length === 1 &&
      fx.n.guestAttestations.length === 2 &&
      fx.calls().filter((c) => c.method === 'session/prompt').length === 3, SLOW)
    assert.deepEqual(fx.n.guestAttestations[1].tools, ['read_note'])
    assert.notEqual(fx.n.guestAttestations[1].worker_pid, fx.n.guestAttestations[0].worker_pid)

    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'guest narrowed reply' } })
    fx.pushUpdate({ end: true })
    await until('guest turn settles', () => fx.row()?.status !== 'working', SLOW)
  })

  await t.test('inbox_policy change', async (st) => {
    const fx = await startFixture(st)
    const secretA = join(fx.dir, 'secret-a.txt')
    const secretB = join(fx.dir, 'secret-b.txt')
    const policyA = { deny_read_paths: [secretA] }
    const policyB = { deny_read_paths: [secretA, secretB] }

    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      prompt: 'inbox turn 1',
      assistant: true,
      origin: 'inbox',
      origin_token: 'inbox-tok-1',
      inbox_policy: policyA,
      client_msg_id: 'cmsg-inbox-1',
    })
    await until('inbox turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
    assert.equal(fx.n.attestations.length, 1)

    // Identical inbox_policy still steers cleanly.
    const sameRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'same inbox policy steer',
      assistant: true,
      origin: 'inbox',
      origin_token: 'inbox-tok-same',
      inbox_policy: policyA,
      steer: true,
      client_msg_id: 'cmsg-inbox-same',
    })
    assert.equal(sameRes.queued, undefined, 'equivalent inbox_policy must still steer')
    await until('same inbox policy steer reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)

    // Stricter inbox_policy must NOT steer into the old inbox worker.
    const changedRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'stricter inbox turn',
      assistant: true,
      origin: 'inbox',
      origin_token: 'inbox-tok-2',
      inbox_policy: policyB,
      steer: true,
      client_msg_id: 'cmsg-inbox-2',
    })
    assert.equal(changedRes.queued, true, 'changed inbox_policy must queue instead of steering')
    assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 2)

    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('send_now cancels turn 1 and attests fresh inbox worker', () =>
      fx.calls().filter((c) => c.method === 'session/cancel').length === 1 &&
      fx.n.attestations.length === 2 &&
      fx.calls().filter((c) => c.method === 'session/prompt').length === 3, SLOW)
    assert.notEqual(fx.n.attestations[1].worker_pid, fx.n.attestations[0].worker_pid)

    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'inbox stricter reply' } })
    fx.pushUpdate({ end: true })
    await until('inbox turn settles', () => fx.row()?.status !== 'working', SLOW)
  })
})

test('preserves buffered pendingSteers when send_now cancels setupPending turn, while explicit interrupt discards them', async (t) => {
  await t.test('send_now during setupPending preserves accepted pendingSteers ahead of queued turns', async (st) => {
    const fx = await startFixture(st)
    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      assistant: true,
      permission_mode: 'default',
      model: 'test-model',
      effort: 'medium',
    })

    // Hold Turn 1 inside runSetup (set_mode delay) so steer buffers in runner.pendingSteers.
    fx.setControl({ setModeDelayMs: 600 })
    const turn1 = fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'turn 1 delayed setup',
      assistant: true,
      mode: 'plan',
      model: 'test-model',
      effort: 'medium',
      client_msg_id: 'cmsg-setup-1',
    })
    await until('turn 1 entered runSetup set_mode', () => fx.calls().some((c) => c.method === 'session/set_mode' && c.params?.modeId === 'plan'), SLOW)
    assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 0)

    const steerRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'buffered steer during setup',
      assistant: true,
      steer: true,
      mode: 'plan',
      model: 'test-model',
      effort: 'medium',
      client_msg_id: 'cmsg-buffered-steer',
    })
    assert.equal(steerRes.queued, undefined, 'matching steer during setupPending must be accepted into pendingSteers')

    // Queue a second message with a mode change, then trigger send_now while Turn 1 is still in setupPending.
    const queuedRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'queued follow-up after steer',
      assistant: true,
      mode: 'default',
      model: 'test-model',
      effort: 'medium',
      client_msg_id: 'cmsg-queued-after',
    })
    assert.equal(queuedRes.queued, true)

    fx.setControl({ setModeDelayMs: 0 })
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await turn1

    // First delivered prompt must be the preserved pendingSteers entry, not silently dropped.
    await until('preserved pendingSteers prompt reaches ACP first', () =>
      fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
    assert.match(JSON.stringify(fx.calls().filter((c) => c.method === 'session/prompt')[0].params.prompt), /buffered steer during setup/)

    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'steer reply' } })
    fx.pushUpdate({ end: true })

    // Second delivered prompt must be the queued follow-up.
    await until('queued follow-up prompt reaches ACP second', () =>
      fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
    assert.match(JSON.stringify(fx.calls().filter((c) => c.method === 'session/prompt')[1].params.prompt), /queued follow-up after steer/)

    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'follow-up reply' } })
    fx.pushUpdate({ end: true })
    await until('session settles cleanly', () => fx.row()?.status !== 'working', SLOW)
  })

  await t.test('explicit session.interrupt during setupPending still discards pendingSteers', async (st) => {
    const fx = await startFixture(st)
    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      assistant: true,
      permission_mode: 'default',
      model: 'test-model',
      effort: 'medium',
    })

    fx.setControl({ setModeDelayMs: 600 })
    const turn1 = fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'turn 1 interrupted in setup',
      assistant: true,
      mode: 'plan',
      model: 'test-model',
      effort: 'medium',
      client_msg_id: 'cmsg-int-1',
    })
    await until('turn 1 entered runSetup set_mode', () => fx.calls().some((c) => c.method === 'session/set_mode' && c.params?.modeId === 'plan'), SLOW)

    const steerRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'steer discarded by interrupt',
      assistant: true,
      steer: true,
      mode: 'plan',
      model: 'test-model',
      effort: 'medium',
      client_msg_id: 'cmsg-int-steer',
    })
    assert.equal(steerRes.queued, undefined)

    await fx.n.peer.call('session.interrupt', { session_id: fx.pid })
    await turn1
    await until('session settles idle after interrupt', () => fx.row()?.status !== 'working', SLOW)
    assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 0, 'explicit interrupt must discard buffered pendingSteers')
  })
})

test('hardens steer drain bounds, microtask ordering, non-assistant channel switches, and checkCredentials send_now', async (t) => {
  await t.test('non-assistant channel rev bump and switch back to native queue instead of steering', async (st) => {
    const fx = await startFixture(st)
    const chR1 = { id: 'prov-non-asst', auth_mode: 'oauth', rev: 'r1', env: { EXAMPLE_CRED: 'r1' } }
    const chR2 = { id: 'prov-non-asst', auth_mode: 'oauth', rev: 'r2', env: { EXAMPLE_CRED: 'r2' } }
    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      prompt: 'agent turn on r1',
      assistant: false,
      channel: chR1,
      client_msg_id: 'cmsg-na-1',
    })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
    const inits1 = fx.calls().filter((c) => c.method === 'initialize').length

    // Same channel rev steers.
    const sameRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'same rev steer',
      assistant: false,
      channel: chR1,
      steer: true,
    })
    assert.equal(sameRes.queued, undefined)
    await until('same rev steer reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)

    // Bumped rev must queue, not steer.
    const r2Res = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'switch to r2',
      assistant: false,
      channel: chR2,
      steer: true,
    })
    assert.equal(r2Res.queued, true)
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('r2 starts on fresh pooled worker', () =>
      fx.calls().filter((c) => c.method === 'initialize').length > inits1 &&
      fx.calls().filter((c) => c.method === 'session/prompt').length === 3, SLOW)
    const inits2 = fx.calls().filter((c) => c.method === 'initialize').length

    // Explicit switch back to native channel must also queue, not steer.
    const nativeRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'switch back to native',
      assistant: false,
      channel: { id: 'native' },
      steer: true,
    })
    assert.equal(nativeRes.queued, true)
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('native switch starts on native pooled worker', () =>
      fx.calls().filter((c) => c.method === 'initialize').length > inits2 &&
      fx.calls().filter((c) => c.method === 'session/prompt').length === 4, SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'native reply' } })
    fx.pushUpdate({ end: true })
    await until('native turn settles', () => fx.row()?.status !== 'working', SLOW)
  })

  await t.test('channel change during setupPending queues instead of buffering in pendingSteers', async (st) => {
    const fx = await startFixture(st)
    const chA = { id: 'prov-setup-a', auth_mode: 'oauth', rev: 'r1' }
    const chB = { id: 'prov-setup-b', auth_mode: 'oauth', rev: 'r1' }
    await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, channel: chA, permission_mode: 'default' })
    fx.setControl({ setModeDelayMs: 600 })
    const t1 = fx.n.peer.call('session.send', { session_id: fx.pid, text: 'setup turn A', assistant: true, channel: chA, mode: 'plan' })
    await until('entered set_mode', () => fx.calls().some((c) => c.method === 'session/set_mode' && c.params?.modeId === 'plan'), SLOW)

    const changed = await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'setup turn B', assistant: true, channel: chB, mode: 'plan', steer: true })
    assert.equal(changed.queued, true, 'channel change during setupPending must queue, not buffer into pendingSteers')

    fx.setControl({ setModeDelayMs: 0 })
    await t1
    await until('turn A prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'A done' } })
    fx.pushUpdate({ end: true })
    await until('turn B prompt reached ACP after A', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'B done' } })
    fx.pushUpdate({ end: true })
    await until('setupPending channel test settles', () => fx.row()?.status !== 'working', SLOW)
  })

  await t.test('bounded steeredPromises drain never deadlocks with promptInactivityMs=0 when ACP ignores cancelled steer', async (st) => {
    const fx = await startFixture(st, { cancelFirstOnly: true }, { promptInactivityMs: 0, interruptSettleMs: 250 })
    const policyWide = { kind: 'guest_chat', tools: ['read_note', 'write_note'], cwd: fx.dir }
    const policyNarrow = { kind: 'guest_chat', tools: ['read_note'], cwd: fx.dir }
    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      prompt: 'guest base',
      assistant: true,
      guest_policy: policyWide,
      guest_token: 'gt-1',
    })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
    assert.equal((await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'unanswered steer',
      assistant: true,
      guest_policy: policyWide,
      steer: true,
    })).queued, undefined)
    await until('steer prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)

    assert.equal((await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'narrow guest turn',
      assistant: true,
      guest_policy: policyNarrow,
      guest_token: 'gt-2',
      steer: true,
    })).queued, true)

    const startedAt = Date.now()
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('bounded drain aborts stuck steer and rotates guest worker', () =>
      fx.n.guestAttestations.length === 2 &&
      fx.calls().filter((c) => c.method === 'session/prompt').length === 3, SLOW)
    assert.ok(Date.now() - startedAt < 5000, 'bounded drain must not hang indefinitely')
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'rotated ok' } })
    fx.pushUpdate({ end: true })
    await until('rotated guest settles', () => fx.row()?.status !== 'working', SLOW)
  })

  await t.test('pipelined steer + interrupt writes session/prompt before session/cancel on warm worker', async (st) => {
    const fx = await startFixture(st, {}, { interruptSettleMs: 1000 })
    await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: 'warm turn', assistant: true })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)

    await Promise.all([
      fx.n.peer.call('session.send', { session_id: fx.pid, text: 'pipelined steer', assistant: true, steer: true }),
      fx.n.peer.call('session.interrupt', { session_id: fx.pid }),
    ])
    await until('session settles after pipelined interrupt', () => fx.row()?.status !== 'working', SLOW)

    const methods = fx.calls().map((c) => c.method)
    const cancelIdx = methods.lastIndexOf('session/cancel')
    const lastPromptIdx = methods.lastIndexOf('session/prompt')
    assert.ok(cancelIdx >= 0, 'session/cancel must be sent')
    assert.ok(lastPromptIdx < cancelIdx, `session/prompt (idx ${lastPromptIdx}) must never be sent after session/cancel (idx ${cancelIdx}): ${JSON.stringify(methods)}`)
  })

  await t.test('nativeProxy steer cancelled before _send leaves no phantom USER_INPUT or .persona-steered-inputs and never respawns on crash', async (st) => {
    let holdProxy = false
    let proxyEnteredResolve
    let releaseProxy
    let proxyEntered = new Promise((r) => { proxyEnteredResolve = r })
    const nativeProxy = {
      async check() {
        if (!holdProxy) return
        proxyEnteredResolve?.()
        await new Promise((r) => { releaseProxy = r })
      },
      command: (bin, args, env) => ({ bin, args, env }),
    }
    const fx = await startFixture(st, {}, { nativeProxy, interruptSettleMs: 1000 })
    await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: 'proxy base turn', assistant: true, client_msg_id: 'cmsg-px-1' })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)

    // Hold proxy.check() on the steered prompt, then interrupt before proxy.check() resolves.
    holdProxy = true
    const steerRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'cancelled before proxy check',
      assistant: true,
      steer: true,
      client_msg_id: 'cmsg-px-phantom',
    })
    assert.equal(steerRes.queued, undefined)
    await proxyEntered

    const interruptDone = fx.n.peer.call('session.interrupt', { session_id: fx.pid })
    await until('session/cancel arrived before proxy.check resolves', () => fx.calls().some((c) => c.method === 'session/cancel'), SLOW)
    holdProxy = false
    releaseProxy()
    await interruptDone
    await until('session settles after proxy-cancelled steer', () => fx.row()?.status !== 'working', SLOW)

    assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 1, 'cancelled steer must never write session/prompt after proxy.check()')
    assert.equal(existsSync(join(fx.agyDir, 'brain', SESSION, '.persona-steered-inputs')), false, 'unsent steer must not pollute .persona-steered-inputs')
    const items = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
    assert.equal(items.some((it) => it.client_msg_id === 'cmsg-px-phantom' || it.text === 'cancelled before proxy check'), false, 'unsent steer must not leave phantom USER_INPUT')

    // Crash during proxy.check() on steer must NOT respawn an unconfigured ACP worker.
    await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'turn 2 before crash', assistant: true, client_msg_id: 'cmsg-px-2' })
    await until('turn 2 is working and its prompt reached ACP', () =>
      fx.row()?.status === 'working' && fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
    const initsBeforeCrash = fx.calls().filter((c) => c.method === 'initialize').length

    proxyEntered = new Promise((r) => { proxyEnteredResolve = r })
    holdProxy = true
    await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'steer during crash', assistant: true, steer: true, client_msg_id: 'cmsg-px-crash' })
    await proxyEntered
    fx.pushUpdate({ exit: true })
    await until('turn 2 exits on crash', () => fx.row()?.status !== 'working', SLOW)
    holdProxy = false
    releaseProxy()
    await new Promise((r) => setTimeout(r, 150))
    assert.equal(fx.calls().filter((c) => c.method === 'initialize').length, initsBeforeCrash, 'steered prompt must never respawn an unconfigured ACP process after worker exit')
    assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 2)
  })

  await t.test('send_now cancelling during checkCredentials clears cancelling and preserves pendingSteers', async (st) => {
    const warmupRaw = '44444444-5555-4666-8777-888888888888'
    const warmupPid = toPersonaId(warmupRaw)
    let blockStamp = false
    let stampEnteredResolve
    let releaseStamp
    const stampEntered = new Promise((r) => { stampEnteredResolve = r })
    const fx = await startFixture(st, {}, {
      readCredentialStamp: async () => {
        if (!blockStamp) return 'stamp-1'
        stampEnteredResolve?.()
        await new Promise((r) => { releaseStamp = r })
        return 'stamp-1'
      },
    })
    mkdirSync(join(fx.agyDir, 'brain', warmupRaw, '.system_generated', 'logs'), { recursive: true })
    fx.setControl({ nextSessionId: warmupRaw })
    await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: false, prompt: 'warm up oauth' })
    await until('warmup prompt', () => fx.calls().some((c) => c.method === 'session/prompt' && c.params?.sessionId === warmupRaw), SLOW)
    fx.pushUpdate({ sessionId: warmupRaw, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'warm' } })
    fx.pushUpdate({ sessionId: warmupRaw, end: true })
    await until('warmup idle', () => fx.row(warmupPid)?.status !== 'working', SLOW)

    fx.setControl({ nextSessionId: SESSION })
    await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true })

    blockStamp = true
    const credGate = fx.runtime._checkCredentials(true)
    await stampEntered
    const send1 = fx.n.peer.call('session.send', { session_id: fx.pid, text: 'turn 1 in checkCredentials', assistant: true })
    const steerRes = await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'steer in checkCredentials', assistant: true, steer: true })
    assert.equal(steerRes.queued, undefined)
    const queuedRes = await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'queued after checkCredentials', assistant: true, mode: 'plan' })
    assert.equal(queuedRes.queued, true)

    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    blockStamp = false
    releaseStamp()
    await credGate
    await send1

    await until('preserved steer runs after checkCredentials cancel', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && c.params?.sessionId === SESSION && JSON.stringify(c.params?.prompt).includes('steer in checkCredentials')), SLOW)
    fx.pushUpdate({ sessionId: SESSION, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done 1' } })
    fx.pushUpdate({ sessionId: SESSION, end: true })

    await until('queued plan turn runs second', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && c.params?.sessionId === SESSION && JSON.stringify(c.params?.prompt).includes('queued after checkCredentials')), SLOW)
    // Verify cancelling was cleared: with queuedTurns now empty, steering onto the active turn must succeed.
    const nextSteer = await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'steer after cleared cancelling', assistant: true, mode: 'plan', steer: true })
    assert.equal(nextSteer.queued, undefined, 'cancelling must be cleared after early checkCredentials exit')
    await until('steer after cleared cancelling reached ACP', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && c.params?.sessionId === SESSION && JSON.stringify(c.params?.prompt).includes('steer after cleared cancelling')), SLOW)
    fx.pushUpdate({ sessionId: SESSION, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done 2' } })
    fx.pushUpdate({ sessionId: SESSION, end: true })
    await until('checkCredentials send_now settles', () => fx.row()?.status !== 'working', SLOW)
  })
})

test('mid-turn session.modes keeps active turn steer options in sync', async (t) => {
  await t.test('mid-turn session.modes permission_mode updates steer matching in both directions', async (st) => {
    const fx = await startFixture(st)
    await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: 'Turn 1 default', assistant: true })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)

    await fx.n.peer.call('session.modes', { session_id: fx.pid, permission_mode: 'plan', assistant: true })
    assert.equal((await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'Matches updated plan mode', mode: 'plan', assistant: true })).queued, true)
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })

    await until('plan-mode prompt steered without cancelling', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && JSON.stringify(c.params?.prompt).includes('Matches updated plan mode')), SLOW)
    assert.equal(fx.calls().filter((c) => c.method === 'session/cancel').length, 0, 'send_now matching updated plan mode must steer without session/cancel')

    // A queued prompt requesting the old default mode must NOT steer into the plan-mode turn.
    assert.equal((await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'Needs old default mode', mode: 'default', assistant: true })).queued, true)
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('stale default-mode prompt triggers session/cancel', () => fx.calls().filter((c) => c.method === 'session/cancel').length === 1, SLOW)
    await until('default-mode turn starts after cancel', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && JSON.stringify(c.params?.prompt).includes('Needs old default mode')), SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done' } })
    fx.pushUpdate({ end: true })
    await until('turn settles', () => fx.row()?.status !== 'working', SLOW)
  })

  await t.test('mid-turn session.modes effort updates steer matching in both directions', async (st) => {
    const fx = await startFixture(st)
    await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: 'Turn 1 medium', effort: 'medium', assistant: true })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)

    await fx.n.peer.call('session.modes', { session_id: fx.pid, effort: 'high', assistant: true })
    const steerRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'Steer with updated high effort',
      effort: 'high',
      steer: true,
      assistant: true,
    })
    assert.equal(steerRes.queued, undefined, 'steer matching updated high effort must not queue')
    await until('high-effort steer reached ACP', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && JSON.stringify(c.params?.prompt).includes('Steer with updated high effort')), SLOW)
    assert.equal(fx.calls().filter((c) => c.method === 'session/cancel').length, 0)

    // A queued prompt requesting old medium effort must cancel instead of steering into high effort.
    assert.equal((await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'Needs old medium effort', effort: 'medium', assistant: true })).queued, true)
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('stale medium-effort prompt triggers session/cancel', () => fx.calls().filter((c) => c.method === 'session/cancel').length === 1, SLOW)
    await until('medium-effort turn starts after cancel', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && JSON.stringify(c.params?.prompt).includes('Needs old medium effort')), SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done' } })
    fx.pushUpdate({ end: true })
    await until('turn settles', () => fx.row()?.status !== 'working', SLOW)
  })

  await t.test('mid-turn permission_mode change preserves activeEffort after a stale config_option_update', async (st) => {
    const fx = await startFixture(st)
    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      prompt: 'Turn 1 explicit high effort',
      effort: 'high',
      permission_mode: 'default',
      assistant: true,
    })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)

    // Stale ACP config_option_update reverts stored thought_level to medium while the turn stays on high.
    fx.pushUpdate({ sessionUpdate: 'config_option_update', configOptions: [{ id: 'thought_level', currentValue: 'medium' }] })
    fx.pushUpdate({ sessionUpdate: 'session_info_update', title: 'stale-effort-echo' })
    await until('stale update processed', () => fx.row()?.title === 'stale-effort-echo', SLOW)

    await fx.n.peer.call('session.modes', { session_id: fx.pid, permission_mode: 'plan', assistant: true })
    const steerRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'Steer with updated plan mode and original high effort',
      mode: 'plan',
      effort: 'high',
      steer: true,
      assistant: true,
    })
    assert.equal(steerRes.queued, undefined, 'permission_mode update must sync activeMode without overwriting activeEffort with stale stored value')
    await until('steered prompt reached ACP', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && JSON.stringify(c.params?.prompt).includes('Steer with updated plan mode and original high effort')), SLOW)
    assert.equal(fx.calls().filter((c) => c.method === 'session/cancel').length, 0)

    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done' } })
    fx.pushUpdate({ end: true })
    await until('turn settles', () => fx.row()?.status !== 'working', SLOW)
  })

  await t.test('mid-turn session.modes orchestrator updates steer matching in both directions', async (st) => {
    const fx = await startFixture(st)
    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      prompt: 'Turn 1 orchestrator',
      orchestrator: { planner: 'test-model', executor: 'test-model' },
      assistant: true,
    })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)

    await fx.n.peer.call('session.modes', {
      session_id: fx.pid,
      orchestrator: { planner: 'other-model' },
      assistant: true,
    })
    const steerRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'Steer matching updated orchestrator',
      orchestrator: { planner: 'other-model', executor: 'test-model' },
      steer: true,
      assistant: true,
    })
    assert.equal(steerRes.queued, undefined, 'steer matching merged orchestrator update must not queue')
    await until('updated orchestrator steer reached ACP', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && JSON.stringify(c.params?.prompt).includes('Steer matching updated orchestrator')), SLOW)
    assert.equal(fx.calls().filter((c) => c.method === 'session/cancel').length, 0)

    assert.equal((await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'Needs old orchestrator planner',
      orchestrator: { planner: 'test-model', executor: 'test-model' },
      assistant: true,
    })).queued, true)
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('stale orchestrator triggers session/cancel', () => fx.calls().filter((c) => c.method === 'session/cancel').length === 1, SLOW)
    await until('old orchestrator turn starts after cancel', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && JSON.stringify(c.params?.prompt).includes('Needs old orchestrator planner')), SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done' } })
    fx.pushUpdate({ end: true })
    await until('turn settles', () => fx.row()?.status !== 'working', SLOW)
  })
})

