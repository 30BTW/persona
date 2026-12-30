// A conversation has its tools before its first message and keeps them while it runs. Against a stand-in for OpenCode, or
// the real one scripts/ci/opencode-contract.mjs names, with a local model.
import assert from 'node:assert/strict'
import { chmodSync, copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { OpencodeAcpClient } from '../lib/acp.js'
import { createOpencodeCompanion } from '../lib/companion.js'
import { environment, fakeModel } from './real-acp-fixture.mjs'

const real = process.env.OPENCODE_CONTRACT_BIN
const here = (name) => fileURLToPath(new URL(name, import.meta.url))
const probe = { name: 'probe', description: 'Return the test conversation identity', input_schema: { type: 'object', properties: {} } }

async function fixture(t, platform = process.platform, { keep = false } = {}) {
  const home = mkdtempSync(join(tmpdir(), 'opencode-tools-')), cwd = join(home, 'work'), record = join(home, 'record')
  mkdirSync(cwd); writeFileSync(record, '')
  const env = { ...(real ? environment(home, (await fakeModel(t)).url) : process.env), HOME: home, FAKE_OPENCODE_RECORD: record }
  delete env.PERSONA_HOME
  delete env.JARVIS_HOME
  const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running', 'visitor_run'], tools: [probe] }), program = join(home, 'persona.mjs')
  node.visitorRun = (id) => { fronts.push(id); return ['/usr/bin/env'] }
  const fronts = [] // the conversations whose program is asked what goes in front
  const loads = [] // the tools each load of a conversation names
  const assistantAcpFactory = (config) => {
    const client = new OpencodeAcpClient(config), { resumeSession } = client
    client.resumeSession = (params) => { loads.push(params.mcpServers[0]); return resumeSession.call(client, params) }
    return client
  }
  const actual = Object.getOwnPropertyDescriptor(process, 'platform')
  t.after(() => Object.defineProperty(process, 'platform', actual))
  Object.defineProperty(process, 'platform', { ...actual, value: platform })
  const make = () => createOpencodeCompanion({ home, env, assistantAcpFactory, personadBin: program, socketPath: node.path, retryMs: 20, pushDelayMs: 5,
    ...(real ? { bin: real } : { bin: process.execPath, args: [here('./fake-acp-worker.mjs')] }),
    ...(keep ? { dbPath: join(home, 'data', 'opencode', 'opencode.db') } : { openDb: async () => ({ all: () => [], close() {} }) }), discoverModels: async () => [{ providerID: 'test', id: 'test-model', name: 'Test Model' }] })
  let companion = make()
  t.after(async () => { await companion.stop(); rmSync(home, { recursive: true, force: true }) })
  await companion.start(); await node.ready
  const restart = async () => { await companion.stop(); companion = make(); const { hellos } = node; await companion.start(); await until('it is back', () => node.hellos > hellos) }
  // Who a tool call of the conversation acted as, and by which process: its own ('process') or the companion's.
  const own = () => readFileSync(record, 'utf8').split('\n').filter(Boolean).map((line) => JSON.parse(line)).filter((r) => r.tool)
  const used = async (id) => {
    const before = [own().length, node.toolCalls.length], s = companion.live.get(id)
    await node.peer.call('session.send', { session_id: id, text: real ? `PROBE_IDENTITY ${before}` : 'probe' })
    await until('the turn', () => !s.running && !s.queued, 40_000)
    assert.equal(s.turnError, '')
    return [...own().slice(before[0]).map((r) => ['process', r.session === id && r.above.includes(s.worker.acp.pid)]),
      ...node.toolCalls.slice(before[1]).map((r) => ['companion', r.session_id === id && r.assistant])]
  }
  const start = async (params) => (await node.peer.call('session.start', { cwd, assistant: true, ...params })).session.session_id
  const write = (text) => { writeFileSync(program, text); chmodSync(program, 0o755) }
  const says = (text) => write(`#!${process.execPath}\nprocess.env.FAKE_PERSONA = ${JSON.stringify(text)}\nimport(${JSON.stringify(here('./fake-persona.mjs'))})\n`)
  const works = () => { copyFileSync(here('./fake-persona.mjs'), program); chmodSync(program, 0o755) }
  return { home, env, node, program, get companion() { return companion }, restart, fronts, loads, own, used, start, write, says, works }
}

// Returns a live PID that cannot be signalled by this user (EPERM), or 0 when none is visible (e.g. root or a
// single-user container PID namespace where PID 1 belongs to this same UID).
function otherUserPid() {
  if (!process.getuid?.()) return 0
  try { process.kill(1, 0); return 0 } catch (err) { return err?.code === 'EPERM' ? 1 : 0 }
}

// Programs that do not run a conversation's tools.
function broken(f) {
  const foreignPid = otherUserPid()
  return {
    missing: () => {},
    'cannot be run': () => { f.write('#!/bin/sh\n'); chmodSync(f.program, 0o644) },
    'exits at once': () => f.write('#!/bin/sh\nexit 1\n'),
    'older than the plain list': () => f.says(''),
    'cut short in what it says': () => f.says(String(process.pid)),
    ...(foreignPid ? { 'not this user\'s': () => f.says(`${foreignPid}\n`) } : {}),
    'a directory': () => { rmSync(f.program, { force: true }); mkdirSync(f.program) },
  }
}

test('a conversation has its tools whatever the program on this computer is', { timeout: 200_000 }, async (t) => {
  const f = await fixture(t)
  for (const [what, make] of Object.entries(broken(f))) {
    make()
    const id = await f.start()
    assert.deepEqual(await f.used(id), [['companion', true]], what)
    assert.deepEqual(await f.used(id), [['companion', true]], `${what}, again`)
  }
  rmSync(f.program, { recursive: true })
  f.works()
  assert.deepEqual(await f.used(await f.start()), [['process', true]], 'this one')
})

test('a conversation whose tools end gets them back with its next message', { timeout: 200_000 }, async (t) => {
  const f = await fixture(t)
  f.works()
  const id = await f.start(), s = f.companion.live.get(id), worker = s.worker.acp.pid
  assert.deepEqual(await f.used(id), [['process', true]])
  for (const still of ['process', 'process', 'companion']) {
    if (still === 'companion') rmSync(f.program)
    const { pid } = f.own().at(-1)
    process.kill(pid, 'SIGKILL')
    await until('the tools end', () => { try { process.kill(pid, 0) } catch { return true } })
    assert.deepEqual(await f.used(id), [[still, true]])
  }
  assert.equal(s.worker.acp.pid, worker, 'the conversation itself runs on')
})

test('a conversation has its tools where no temporary file can be made', { timeout: 200_000 }, async (t) => {
  const f = await fixture(t), { TMPDIR } = process.env
  t.after(() => { if (TMPDIR === undefined) delete process.env.TMPDIR; else process.env.TMPDIR = TMPDIR })
  f.works()
  delete f.env.TMPDIR
  process.env.TMPDIR = join(f.home, 'gone')
  const id = await f.start()
  assert.deepEqual(await f.used(id), [['companion', true]])
  f.env.TMPDIR = f.home // the companion's own setting
  await f.companion.assistantWorkers.discard(f.companion.live.get(id).worker)
  assert.deepEqual(await f.used(id), [['process', true]])
})

test('a message and a change of mode at once load a conversation once', { timeout: 200_000 }, async (t) => {
  const f = await fixture(t)
  for (const [by, make, loads] of [['process', f.works, 1], ['companion', () => rmSync(f.program), 2]]) {
    make()
    const id = await f.start(), s = f.companion.live.get(id)
    await f.companion.assistantWorkers.discard(s.worker)
    f.loads.length = 0
    const [used] = await Promise.all([f.used(id), f.node.peer.call('session.modes', { session_id: id, permission_mode: 'acceptEdits' })])
    assert.deepEqual(used, [[by, true]])
    assert.equal(f.loads.length, loads, `${by}: a second load found the first`)
    await f.companion.assistantWorkers.discard(s.worker)
    for (const { url, headers } of f.loads.filter((tools) => tools.url)) {
      assert.equal((await fetch(url, { method: 'POST', headers: Object.fromEntries(headers.map((h) => [h.name, h.value])), body: '{}' })).status, 404)
    }
  }
})

test('where a caller cannot be told, a resumed conversation gets a new address and the old one stays closed', { timeout: 200_000 }, async (t) => {
  const f = await fixture(t, 'win32'), id = await f.start(), s = f.companion.live.get(id), old = []
  for (let i = 0; i < 3; i++) {
    assert.deepEqual(await f.used(id), [['companion', true]])
    old.push(s.mcpRoute)
    await f.companion.assistantWorkers.discard(s.worker)
  }
  assert.deepEqual(await f.used(id), [['companion', true]])
  for (const { url, headersObject } of old) assert.equal((await fetch(url, { method: 'POST', headers: headersObject, body: '{}' })).status, 404)
})

// A visitor's conversation is the one that is given its id.
const given = 'opencode-01a20000-0000-7000-8000-0000000000a3'
const refused = (error) => error.code === 'visitor_unsupported' && error.data?.delivered === 'none' && !/\/|persona-/.test(error.message)

test("a visitor's conversation runs under the id it is given, with its tools in its own process", { timeout: 200_000 }, async (t) => {
  const f = await fixture(t, process.platform, { keep: Boolean(real) })
  f.works()
  assert.equal(await f.start({ session_id: given }), given)
  const owners = await f.start(), pids = f.node.last('runtime.session_pids').pids, row = () => f.node.last('runtime.sessions').sessions.find((s) => s.session_id === given)
  assert.deepEqual([pids[given], pids[owners]], [given, owners].map((id) => f.companion.live.get(id).worker.acp.pid))
  assert.deepEqual(f.fronts, [given], 'what goes in front is asked for the visitor alone')
  assert.deepEqual(await f.used(given), [['process', true]])
  await f.companion.assistantWorkers.discard(f.companion.live.get(given).worker)
  await until('it runs nowhere', () => row()?.status === 'offline' && !f.node.last('runtime.session_pids').pids[given])
  assert.deepEqual(await f.used(given), [['process', true]])
  assert.deepEqual(f.loads.filter((tools) => tools.url), [], 'no address of the companion')
  if (!real) return // the stand-in keeps no conversations
  await f.restart()
  await until('it is listed', () => row())
  assert.equal(f.node.last('runtime.sessions').sessions.filter((s) => s.title === row().title && s.session_id !== owners).length, 1, 'once')
  const { items } = await f.node.peer.call('session.items', { session_id: given })
  assert.ok(items.some((i) => /PROBE_IDENTITY/.test(i.text)), 'what was said is kept')
  await f.node.peer.call('session.send', { session_id: given, text: 'PROBE_IDENTITY later' })
  await until('the turn', () => f.own().length === 3 && !f.companion.live.get(given).running, 40_000)
  assert.equal(f.own().at(-1).session, given)
})

test("a visitor's conversation without tools of its own is refused, and OpenCode is sent nothing", { timeout: 200_000 }, async (t) => {
  const f = await fixture(t), { TMPDIR } = process.env, asked = () => readFileSync(join(f.home, 'record'), 'utf8').split('\n').filter((l) => /session\/prompt/.test(l)).length
  t.after(() => { if (TMPDIR === undefined) delete process.env.TMPDIR; else process.env.TMPDIR = TMPDIR })
  const no = async (what, promise) => { await assert.rejects(promise, refused, what); assert.equal(f.companion.live.has(given), false, what) }
  for (const [what, make] of Object.entries(broken(f))) { make(); await no(what, f.start({ session_id: given })) }
  rmSync(f.program, { recursive: true })
  f.works()
  await no('an Agent', f.start({ session_id: given, assistant: false, prompt: 'probe' }))
  delete f.env.TMPDIR
  process.env.TMPDIR = join(f.home, 'gone')
  await no('no temporary file', f.start({ session_id: given }))
  f.env.TMPDIR = f.home
  assert.equal(await f.start({ session_id: given }), given)
  assert.deepEqual(await f.used(given), [['process', true]])

  const before = asked(), { pid } = f.own().at(-1)
  rmSync(f.program)
  process.kill(pid, 'SIGKILL')
  await until('its tools end', () => { try { process.kill(pid, 0) } catch { return true } })
  for (let i = 0; i < 2; i++) await assert.rejects(f.node.peer.call('session.send', { session_id: given, text: 'probe' }), refused, 'they cannot be had again')
  assert.deepEqual([asked(), f.own().length, f.node.toolCalls.length, f.loads.filter((tools) => tools.url).length], [before, 1, 0, 0])
  f.works()
  assert.deepEqual(await f.used(given), [['process', true]], 'once they can')
})

test("a visitor's conversation asked for before the node has answered hello runs behind what the node says", { timeout: 200_000 }, async (t) => {
  const f = await fixture(t), { node } = f
  f.works()
  // The node comes back: its requests arrive before its answer to hello.
  const again = async (method, params) => {
    const hello = Promise.withResolvers(), { hellos, peer } = node
    node.holdHello = hello.promise
    peer.close()
    await until('its hello', () => node.hellos > hellos)
    const p = [...node.peers].find((p) => !p.closed), done = p.call(method, { cwd: join(f.home, 'work'), session_id: given, ...params })
    done.catch(() => {})
    await new Promise((resolve) => setTimeout(resolve, 150))
    return { p, done, hello }
  }
  const gone = await again('session.start', { assistant: true })
  gone.p.close()
  await assert.rejects(gone.done)
  gone.hello.resolve()
  await until('it is back', () => node.peer && !node.peer.closed)
  assert.deepEqual([f.fronts, f.loads, f.companion.live.has(given)], [[], [], false], 'a node that goes before it answers')
  for (const [method, params] of [['session.start', { assistant: true }], ['session.send', { text: 'probe' }]]) {
    f.fronts.length = 0
    const { done, hello } = await again(method, params)
    assert.deepEqual(f.fronts, [])
    hello.resolve()
    await done
    const s = f.companion.live.get(given)
    await until('the turn', () => !s.running && !s.queued, 40_000)
    assert.deepEqual(f.fronts, [given], method)
    await f.companion.assistantWorkers.discard(s.worker)
  }
  if (process.platform !== 'linux') return
  node.visitorRun = () => []
  await assert.rejects(node.peer.call('session.send', { session_id: given, text: 'probe' }), refused, 'nothing to run it behind')
})

test("messages of a visitor whose tools have ended are each refused, also while the conversation loads", { timeout: 200_000 }, async (t) => {
  const f = await fixture(t), call = (method, params) => f.node.peer.call(method, { session_id: given, ...params })
  const asked = () => readFileSync(join(f.home, 'record'), 'utf8').split('\n').filter((l) => /session\/prompt/.test(l)).length
  f.works()
  await f.start({ session_id: given })
  const s = f.companion.live.get(given)
  const ended = async () => {
    rmSync(f.program)
    const { toolsPid } = s
    process.kill(toolsPid, 'SIGKILL')
    await until('its tools end', () => { try { process.kill(toolsPid, 0) } catch { return true } })
  }
  // Holds the next call of name to OpenCode until let go.
  const hold = (name) => {
    const { acp } = s.worker, was = acp[name], entered = Promise.withResolvers(), go = Promise.withResolvers()
    acp[name] = async (...args) => { acp[name] = was; entered.resolve(); await go.promise; return was.apply(acp, args) }
    return { entered: entered.promise, go: go.resolve }
  }
  await ended()
  let held = hold('resumeSession')
  const both = [call('session.send', { text: 'probe' }).catch((e) => e)]
  await held.entered
  both.push(call('session.send', { text: 'probe' }).catch((e) => e))
  await new Promise((resolve) => setTimeout(resolve, 100))
  held.go()
  for (const error of await Promise.all(both)) assert.ok(refused(error), String(error?.code))

  f.works()
  await f.companion.assistantWorkers.discard(s.worker)
  const { acquire } = f.companion.assistantWorkers
  let modes
  f.companion.assistantWorkers.acquire = async (...args) => { const worker = await acquire(...args); modes ??= hold('setConfigOption'); return worker }
  const changed = call('session.modes', { permission_mode: 'default' })
  await until('its load', () => modes)
  await modes.entered
  await ended()
  const later = call('session.send', { text: 'probe' }).catch((e) => e)
  await new Promise((resolve) => setTimeout(resolve, 100))
  modes.go()
  await changed
  assert.ok(refused(await later), 'a load under way does not hide it')
  assert.deepEqual([asked(), f.node.toolCalls.length], [0, 0])
})

test('where a caller cannot be told, a visitor is refused', { timeout: 60_000 }, async (t) => {
  const f = await fixture(t, 'win32')
  f.works()
  await assert.rejects(f.start({ session_id: given }), refused)
  assert.deepEqual(f.loads, [])
})
