import { test } from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { homedir, tmpdir } from 'node:os'
import { join } from 'node:path'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { agentDir, ompConfigPath, oneShot } from '../lib/compat.js'
import { host, options } from '../lib/host.js'

// ompDir is an agent directory with Persona's settings in it.
function ompDir(t, config) {
  const dir = mkdtempSync(join(tmpdir(), 'omp-agent-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  if (config) writeFileSync(ompConfigPath(dir), JSON.stringify(config))
  return dir
}

function clearSlots() {
  delete globalThis.__personaOmp
  delete globalThis.__personaOmpAskUser
  delete globalThis.__personaPi
}

function deps() {
  return { SessionManager: { listAll: async () => [], open: () => ({}) }, pid: 4242, log: () => {} }
}

test('the agent directory is omp\'s own unless PI_CODING_AGENT_DIR names one', () => {
  assert.equal(agentDir({}), join(homedir(), '.omp', 'agent'))
  assert.equal(agentDir({ PI_CODING_AGENT_DIR: '/somewhere/agent' }), '/somewhere/agent')
  assert.equal(agentDir({ PI_CODING_AGENT_DIR: '~' }), homedir())
  assert.equal(agentDir({ PI_CODING_AGENT_DIR: '  ~/custom-omp  ' }), join(homedir(), 'custom-omp'))
  assert.equal(agentDir({ PI_CODING_AGENT_DIR: '~\\custom-omp' }), join(homedir(), 'custom-omp'))
  assert.equal(agentDir({ PI_CODING_AGENT_DIR: '  ' }), join(homedir(), '.omp', 'agent'))
  assert.equal(ompConfigPath('/a'), join('/a', 'persona.json'))
})

test('a one-shot run is left alone', () => {
  for (const argv of [
    ['omp', '-p', 'hi'],
    ['omp', '--print'],
    ['omp', '--print=true', 'hi'],
    ['omp', '--print=false', 'hi'],
    ['omp', '--mode', 'json'],
    ['omp', '--mode=json'],
  ]) {
    assert.equal(oneShot(argv), true, argv.join(' '))
  }
  for (const argv of [
    ['omp'],
    ['omp', 'hi'],
    ['omp', 'explain this json'],
    ['omp', '--', '-p'],
    ['omp', '--', '--print'],
    ['omp', '--', '--mode', 'json'],
    ['omp', '--', '--mode=json'],
  ]) assert.equal(oneShot(argv), false, argv.join(' '))
})

test('settings are the pi extension\'s, read from omp\'s own directory', (t) => {
  const dir = ompDir(t, { approve: ['bash', 7, 'write'], answerFirst: 'phone', askUser: false, socket: '/r.sock' })
  const o = options({ PI_CODING_AGENT_DIR: dir }, 4242)
  assert.deepEqual(o.approve, ['bash', 'write'])
  assert.equal(o.answerFirst, 'phone')
  assert.equal(o.askUser, false)
  assert.equal(o.socketPath, '/r.sock')
  assert.equal(o.agent, 'omp')
  assert.equal(o.name, 'omp')
  assert.equal(o.instance, 'omp-4242')
  assert.equal(o.interactionPrefix, 'omp')
  assert.deepEqual(o.resumeCommand, ['omp', '--resume'])
  assert.deepEqual(o.settleEvents, ['agent_end'], 'omp dispatches no agent_settled; a turn ends with agent_end')

  const d = options({ PI_CODING_AGENT_DIR: ompDir(t, null) }, 1)
  assert.deepEqual(d.approve, [])
  assert.equal(d.answerFirst, 'auto')
  assert.equal(d.askUser, true)
  assert.equal(d.socketPath, undefined)
})

test('the process connects to the node as omp, in the omp slot', async (t) => {
  clearSlots()
  t.after(clearSlots)
  const n = await startFakeNode(t)
  const dir = ompDir(t, { socket: n.path })
  const env = { PI_CODING_AGENT_DIR: dir }
  const a = host(deps(), env)
  t.after(() => a.stop())
  a.start() // omp calls register per session; a process with no session open still connects
  await n.ready
  assert.equal(n.hello.runtime, 'omp-4242')
  assert.equal(n.hello.agent, 'omp')
  assert.equal(n.hello.name, 'omp')
  assert.equal(n.hello.instance, 'omp-4242')
  assert.equal(n.hello.launcher, undefined, 'a terminal omp starts no sessions')

  const piSlot = { host: { stop() {} } }
  globalThis.__personaPi = piSlot
  const b = host(deps(), env)
  assert.equal(b, a, 'one host per process')
  assert.equal(globalThis.__personaPi, piSlot, 'the pi slot is untouched')
})

test('a session the host serves stops listing as working when its turn ends (omp dispatches no agent_settled)', async (t) => {
  clearSlots()
  t.after(clearSlots)
  const n = await startFakeNode(t)
  const a = host(deps(), { PI_CODING_AGENT_DIR: ompDir(t, { socket: n.path }) })
  t.after(() => a.stop())
  const handlers = new Map()
  const entries = [
    { type: 'message', id: 'u1', parentId: null, message: { role: 'user', content: 'one' } },
    { type: 'message', id: 'a1', parentId: 'u1', message: { role: 'assistant', content: [{ type: 'text', text: 'done' }] } },
  ]
  const sm = {
    entries, leaf: 'a1',
    getSessionId: () => 's-end', getCwd: () => '/w/app', getSessionName: () => '', getEntries: () => entries,
    getBranch: () => entries,
  }
  const ctx = { sessionManager: sm, mode: 'tui' }
  const pi = { on: (e, fn) => (handlers.get(e) ?? handlers.set(e, []).get(e)).push(fn) }
  a.register(pi)
  const fire = (e) => { for (const fn of handlers.get(e) ?? []) fn({}, ctx) }
  fire('session_start')
  await n.ready
  const status = () => n.last('runtime.sessions')?.sessions.find((s) => s.session_id === 's-end')?.status
  await until('listed done', () => status() === 'done')
  fire('agent_start')
  await until('working', () => status() === 'working')
  fire('agent_end')
  await until('back to done', () => status() === 'done')
})

test('non-object persona.json, blank socket/approve entries, nested tilde paths, and reused host askUser are handled safely', (t) => {
  assert.equal(agentDir({ PI_CODING_AGENT_DIR: '~\\nested\\omp-agent' }), join(homedir(), 'nested', 'omp-agent'))

  for (const raw of ['null', '[]', '42', '"hello"', 'true']) {
    const dir = mkdtempSync(join(tmpdir(), 'omp-raw-'))
    t.after(() => rmSync(dir, { recursive: true, force: true }))
    writeFileSync(ompConfigPath(dir), raw)
    const o = options({ PI_CODING_AGENT_DIR: dir }, 7)
    assert.deepEqual(o.approve, [])
    assert.equal(o.answerFirst, 'auto')
    assert.equal(o.askUser, true)
    assert.equal(o.socketPath, undefined)
  }

  const trimmedDir = ompDir(t, { approve: ['', '  ', ' bash ', 'write'], socket: '   ' })
  const trimmed = options({ PI_CODING_AGENT_DIR: trimmedDir }, 9)
  assert.deepEqual(trimmed.approve, ['bash', 'write'])
  assert.equal(trimmed.socketPath, undefined)

  const spacedSocketDir = ompDir(t, { socket: '  /tmp/omp.sock  ' })
  assert.equal(options({ PI_CODING_AGENT_DIR: spacedSocketDir }, 9).socketPath, '/tmp/omp.sock')

  clearSlots()
  t.after(clearSlots)
  const env = { PI_CODING_AGENT_DIR: ompDir(t, { askUser: true, socket: '/tmp/unused.sock' }) }
  const first = host(deps(), env)
  t.after(() => first.stop())
  assert.equal(globalThis.__personaOmpAskUser, true)
  delete globalThis.__personaOmpAskUser
  const reused = host(deps(), env)
  assert.equal(reused, first)
  assert.equal(globalThis.__personaOmpAskUser, true)
})

test('hot-reloaded host module stops and replaces a stale global host even if old stop() throws', async (t) => {
  clearSlots()
  t.after(clearSlots)
  const dir = ompDir(t, { askUser: false, socket: '/tmp/unused.sock' })
  const env = { PI_CODING_AGENT_DIR: dir }

  let staleStops = 0
  globalThis.__personaOmp = {
    host: {
      stop() {
        staleStops++
        throw new Error('stale stop failed')
      },
    },
  }

  const mod1 = await import('../lib/host.js?hot_reload=1')
  const h1 = mod1.host(deps(), env)
  t.after(() => { try { h1.stop() } catch {} })
  assert.equal(staleStops, 1, 'unmarked stale host must be stopped and replaced')
  assert.equal(globalThis.__personaOmpAskUser, false)

  // Same module instance reuses the host.
  assert.equal(mod1.host(deps(), env), h1)

  // Hot-reloaded module instance stops h1 and installs a fresh host.
  let h1Stops = 0
  const origStop = h1.stop.bind(h1)
  h1.stop = () => { h1Stops++; origStop() }
  const mod2 = await import('../lib/host.js?hot_reload=2')
  const h2 = mod2.host(deps(), env)
  t.after(() => { try { h2.stop() } catch {} })
  assert.equal(h1Stops, 1, 'previous module host must be stopped on reload')
  assert.notEqual(h2, h1)
})

test('index.js reload stops previous entry host and failed host creation never resurrects a stopped host', async (t) => {
  clearSlots()
  const dir = ompDir(t, { askUser: true, socket: '/tmp/unused.sock' })
  const prevDir = process.env.PI_CODING_AGENT_DIR
  process.env.PI_CODING_AGENT_DIR = dir

  const typeboxStubUrl = new URL('../../pi/test/typebox-stub.js', import.meta.url).href
  const indexUrl = new URL('../index.js', import.meta.url).href
  const hostUrl = new URL('../lib/host.js', import.meta.url).href
  let createCalls = 0
  let createImpl = () => { throw new Error('unconfigured') }
  globalThis.__testOmpCreatePiHost = (...args) => {
    createCalls++
    return createImpl(...args)
  }

  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      if (specifier === '@earendil-works/pi-coding-agent') {
        return { shortCircuit: true, url: 'data:text/javascript,export const SessionManager = {};' }
      }
      if (specifier === 'typebox') {
        return { shortCircuit: true, url: typeboxStubUrl }
      }
      if (specifier === '../pi/lib/pi.js' && context.parentURL?.startsWith(indexUrl)) {
        return { shortCircuit: true, url: 'data:text/javascript,export const herdrPaneOf = () => undefined;' }
      }
      if (specifier === './lib/host.js' && context.parentURL?.startsWith(indexUrl)) {
        return { shortCircuit: true, url: `${hostUrl}?mock_pi=1` }
      }
      if (specifier === '../../pi/lib/pi.js' && context.parentURL?.startsWith(`${hostUrl}?mock_pi=1`)) {
        return {
          shortCircuit: true,
          url: 'data:text/javascript,export function createPiHost(...args) { return globalThis.__testOmpCreatePiHost(...args); }',
        }
      }
      return nextResolve(specifier, context)
    },
  })

  t.after(() => {
    hooks.deregister()
    delete globalThis.__testOmpCreatePiHost
    if (prevDir === undefined) delete process.env.PI_CODING_AGENT_DIR
    else process.env.PI_CODING_AGENT_DIR = prevDir
    clearSlots()
  })

  let host1Stops = 0
  let host1Regs = 0
  const host1 = { stop() { host1Stops++ }, register() { host1Regs++ } }
  let host2Regs = 0
  const host2 = { stop() {}, register() { host2Regs++ } }

  createImpl = () => host1
  const entry1 = await import(`${indexUrl}?entry_reload=1`)
  entry1.default({})
  assert.equal(host1Regs, 1)
  assert.equal(createCalls, 1)

  // Reloading index.js must replace host1 even when lib/host.js is shared in cache;
  // if createPiHost throws on the first attempt, host1 must stay cleared and not be resurrected.
  let attempts = 0
  createImpl = () => {
    if (++attempts === 1) throw new Error('transient createPiHost failure')
    return host2
  }
  const entry2 = await import(`${indexUrl}?entry_reload=2`)
  assert.throws(() => entry2.default({}), /transient createPiHost failure/)
  assert.equal(host1Stops, 1)
  assert.equal(host1Regs, 1)

  entry2.default({})
  assert.equal(host1Regs, 1, 'stopped host from prior reload must not be resurrected')
  assert.equal(host2Regs, 1, 'retry after failed reload must construct and register fresh host')
  assert.equal(createCalls, 3)
})
