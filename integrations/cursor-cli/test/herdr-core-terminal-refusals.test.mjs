import assert from 'node:assert/strict'
import { randomBytes } from 'node:crypto'
import { once } from 'node:events'
import { mkdtemp, rm } from 'node:fs/promises'
import { createServer } from 'node:net'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { Peer, RpcError } from '../../runtime-sdk/index.js'
import { cursorCoreLabel, cursorHerdrCoreTerminal } from '../herdr-core-terminal.mjs'

const nativeId = '11111111-1111-4111-8111-111111111111'
const readyScreen = {
  how: 'screen',
  text: 'Assistant output\n\n → Add a follow-up\nAgent (shift+tab to cycle)\n',
}

async function createCoreFixture(t) {
  const root = await mkdtemp(join(tmpdir(), 'pcc-refusal-'))
  const path = process.platform === 'win32'
    ? `\\\\.\\pipe\\pcc-refusal-${randomBytes(6).toString('hex')}`
    : join(root, 'h.sock')
  const current = {
    address: 't1',
    state: 'live',
    created_ms: 100,
    pid: 200,
    keep: false,
    title: 'Session - Ready',
    foreground: { name: 'node', argv: ['/bin/cursor-agent'], pid: 200, cwd: '/work/project' },
    status: null,
    labels: { [cursorCoreLabel]: `${nativeId}:100:200` },
  }
  let onDiscover = async () => ({
    methods: [{ name: 'terminal.send', errors: [{ data: { kind: 'cancelled' } }] }],
  })
  let onRead = async () => readyScreen
  let onSend = async () => {}
  const server = createServer(socket => new Peer(socket, {
    async onRequest(method, params) {
      switch (method) {
      case 'terminal.list': return { terminals: [current] }
      case 'terminal.get': return current
      case 'rpc.discover': return onDiscover(params)
      case 'terminal.read': return onRead(params)
      case 'terminal.send': return onSend(params, socket)
      default: throw new Error(`Unexpected method ${method}`)
      }
    },
  }))
  server.listen(path)
  await once(server, 'listening')
  t.after(async () => {
    await new Promise(resolve => server.close(resolve))
    await rm(root, { recursive: true, force: true })
  })
  return {
    path,
    current,
    target: { address: 't1', nativeId, createdMs: 100, pid: 200 },
    setDiscover: fn => { onDiscover = fn },
    setRead: fn => { onRead = fn },
    setSend: fn => { onSend = fn },
  }
}

test('pre-send rpc.discover and terminal.read failures return classified delivered:none refusals', async t => {
  const f = await createCoreFixture(t)
  const terminal = cursorHerdrCoreTerminal(f.path)
  const neverSubmitted = () => assert.fail('must not submit before readiness succeeds')

  f.setDiscover(async () => { throw new RpcError('discover unavailable', 'internal') })
  await assert.rejects(terminal.send(f.target, 'hello', neverSubmitted), {
    code: 'cursor_terminal_unavailable',
    data: { delivered: 'none' },
  })

  f.setDiscover(async () => ({
    methods: [{ name: 'terminal.send', errors: [{ data: { kind: 'cancelled' } }] }],
  }))
  f.setRead(async () => { throw new RpcError('screen read failed', 'internal') })
  await assert.rejects(terminal.send(f.target, 'hello', neverSubmitted), {
    code: 'cursor_terminal_unavailable',
    data: { delivered: 'none' },
  })
})

test('sendFromComposer preserves definitive Core refusals even under concurrent watcher abort (32-seed interleaving)', async t => {
  const f = await createCoreFixture(t)
  const terminal = cursorHerdrCoreTerminal(f.path)
  const refusalKinds = ['blocked', 'status_mismatch', 'not_found', 'finished', 'cancelled']
  let seed = 0x51a7f203
  const nextRand = () => {
    seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0
    return seed
  }

  for (let trial = 0; trial < 32; trial++) {
    const kind = refusalKinds[trial % refusalKinds.length]
    const triggerWatcherChange = (nextRand() & 1) === 1
    const delayMs = nextRand() % 8
    f.current.title = 'Session - Ready'
    f.setRead(async () => readyScreen)

    let submitted = false
    f.setSend(async () => {
      if (triggerWatcherChange) {
        f.current.title = 'Session - Busy'
      }
      if (delayMs > 0) {
        await new Promise(resolve => setTimeout(resolve, delayMs))
      }
      throw new RpcError(`core refused (${kind})`, 'core', { kind })
    })

    await assert.rejects(
      terminal.send(f.target, `trial-${trial}`, () => { submitted = true }),
      { code: 'cursor_terminal_blocked', data: { delivered: 'none' } },
      `trial ${trial} (${kind}) must propagate definitive Core refusal`,
    )
    assert.equal(submitted, true)
  }

  // Deterministic race where watcher aborts first BEFORE Core reply arrives on the same turn:
  // force watcher abort synchronously by making terminal.read return dirty draft on the 2nd call
  // and throwing Core refusal immediately as the watcher aborts.
  f.current.title = 'Session - Ready'
  let readCalls = 0
  let sendGate
  f.setRead(async () => {
    readCalls += 1
    if (readCalls === 1) return readyScreen
    sendGate?.()
    return { how: 'screen', text: '→ local draft\nAgent (shift+tab to cycle)\n' }
  })
  f.setSend(async () => {
    await new Promise(resolve => { sendGate = resolve })
    throw new RpcError('cancelled before submit', 'core', { kind: 'cancelled' })
  })
  await assert.rejects(
    terminal.send(f.target, 'race-cancel', () => {}),
    { code: 'cursor_terminal_blocked', data: { delivered: 'none' } },
  )
})
