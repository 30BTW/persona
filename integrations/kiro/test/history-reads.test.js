import assert from 'node:assert/strict'
import { existsSync } from 'node:fs'
import { mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createKiroRuntime } from '../lib/runtime.js'

// After a companion restart the hub reads every conversation again, and each read starts a worker for
// session/load. Those workers are capped and retire like an ordinary Agent's, not like a chatting assistant's.
const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))
const personadName = process.platform === 'win32' ? 'personad.exe' : 'personad'
const removeRoot = (root) => rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })

async function setup(t, { idleMs = 140, assistantIdleMs = 60_000 } = {}) {
  const root = await mkdtemp(join(tmpdir(), 'kiro-reads-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const personaHome = join(root, 'persona')
  const assistantCwd = join(personaHome, 'assistant')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(storage), mkdir(cwd), mkdir(assistantCwd, { recursive: true }), mkdir(join(personaHome, 'bin'), { recursive: true }),
    mkdir(join(home, '.kiro', 'agents'), { recursive: true }), mkdir(join(home, '.kiro', 'settings'), { recursive: true })])
  await writeFile(join(personaHome, 'bin', personadName), '')
  const node = await startFakeNode(t, { strict: true, features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'keep_sessions'] })
  const env = { ...process.env, HOME: home, USERPROFILE: home, PERSONA_HOME: personaHome, KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage, KIRO_TEST_SAVE_ON_NEW: '1' }
  let runtime
  t.after(async () => {
    await runtime?.stop()
    await removeRoot(root)
  })
  const restart = async () => {
    await runtime?.stop()
    const previous = node.hellos
    runtime = createKiroRuntime({ bin: fixture, socketPath: node.path, env, retryMs: 20, scanMs: 60_000, idleMs, assistantIdleMs, sessionsDir: storage, log: () => {} })
    await runtime.start()
    await until('runtime hello', () => node.hellos > previous && node.peer)
  }
  await restart()
  const call = (method, params) => node.peer.call(method, params)
  const calls = async () => (await readFile(join(storage, 'acp-calls.jsonl'), 'utf8').catch(() => '')).trim().split('\n').filter(Boolean).map((l) => JSON.parse(l))
  const count = async (type) => (await calls()).filter((c) => c.type === type).length
  const ask = async (session_id, text, extra = {}) => {
    await call('session.send', { session_id, text, ...extra })
    await until(`reply to ${text}`, async () => (await call('session.items', { session_id })).items.some((i) => i.text === 'echo: ' + text))
    await until('settled', async () => (await call('sessions.history', { since: new Date(0).toISOString() })).rows.find((r) => r.session_id === session_id)?.status !== 'working')
  }
  const rawOf = async (id) => {
    for (const file of await readdir(join(storage, 'identities'))) {
      if (JSON.parse(await readFile(join(storage, 'identities', file), 'utf8')).id === id) return file.slice(0, -5)
    }
  }
  return { storage, cwd, assistantCwd, restart, call, count, ask, rawOf }
}

test('a worker started only to read an assistant conversation retires on the short idle time; one that ran a turn stays', async (t) => {
  const f = await setup(t, { idleMs: 140, assistantIdleMs: 60_000 })
  const { session } = await f.call('session.start', { cwd: f.assistantCwd, assistant: true })
  const id = session.session_id
  await f.ask(id, 'hello', { assistant: true })
  await f.restart()
  const loads = await f.count('load')
  await f.call('session.items', { session_id: id })
  assert.equal(await f.count('load'), loads + 1, 'the read loaded the session')
  await new Promise((r) => setTimeout(r, 600))
  await f.ask(id, 'after read', { assistant: true })
  assert.equal(await f.count('load'), loads + 2, 'the reading worker had retired, so the send loaded again')
  await new Promise((r) => setTimeout(r, 600))
  await f.ask(id, 'after turn', { assistant: true })
  assert.equal(await f.count('load'), loads + 2, 'the worker that ran a turn kept the assistant idle time')
})

test('reads load at most three sessions at once; the rest wait, and a send is never held back', async (t) => {
  const f = await setup(t, { idleMs: 60_000 })
  const ids = []
  for (let i = 0; i < 5; i++) {
    const { session } = await f.call('session.start', { cwd: f.cwd })
    await f.ask(session.session_id, 'hi ' + i)
    ids.push(session.session_id)
  }
  await f.restart()
  // Sessions 0-3 block in session/load while load-hold exists; session 4 loads at once.
  for (const id of ids.slice(0, 4)) {
    const file = join(f.storage, (await f.rawOf(id)) + '.json')
    const value = JSON.parse(await readFile(file, 'utf8'))
    value.holdLoad = true
    await writeFile(file, JSON.stringify(value))
  }
  await writeFile(join(f.storage, 'load-hold'), '')
  const reads = ids.map((session_id) => f.call('session.items', { session_id }))
  await until('three loads started', async () => (await f.count('load-wait')) >= 3)
  await new Promise((r) => setTimeout(r, 400))
  assert.equal(await f.count('load-wait'), 3, 'no fourth session loads while three are loading')
  assert.equal(await f.count('load'), 0)
  // A message to a session whose read is waiting goes ahead of the cap.
  await f.ask(ids[4], 'urgent')
  await rm(join(f.storage, 'load-hold'))
  const pages = await Promise.all(reads)
  assert.ok(pages.every((p) => p.items.length > 0), 'every waiting read was answered')
  assert.ok(!existsSync(join(f.storage, 'load-hold')))
})
