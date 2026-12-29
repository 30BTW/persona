import assert from 'node:assert/strict'
import { linkSync, symlinkSync, existsSync, readFileSync, utimesSync } from 'node:fs'
import { mkdir, mkdtemp, readdir, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { ensureReadonlyAgent, READONLY_TOOLS, readonlyAgentName, removeReadonlyAgent, sweepReadonlyAgents } from '../lib/readonly.js'
import { createKiroRuntime } from '../lib/runtime.js'

const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))
const removeRoot = (root) => rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })
const GUARDED = {
  name: 'guarded', description: 'guarded shell', prompt: null, tools: ['*'], includeMcpJson: true,
  toolsSettings: { shell: { allowedCommands: ['^guard\\.ps1 \\d+ .*$'], denyByDefault: true } },
}

async function setup(t, options = {}) {
  const root = await mkdtemp(join(tmpdir(), 'kiro-readonly-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(storage), mkdir(cwd), mkdir(join(home, '.kiro', 'agents'), { recursive: true }), mkdir(join(home, '.kiro', 'settings'), { recursive: true })])
  await writeFile(join(home, '.kiro', 'settings', 'cli.json'), JSON.stringify({ 'chat.defaultAgent': 'guarded' }))
  await writeFile(join(home, '.kiro', 'agents', 'guarded.json'), JSON.stringify(GUARDED))
  const node = await startFakeNode(t, { strict: true, features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'keep_sessions'] })
  const env = {
    ...process.env, HOME: home, USERPROFILE: home, PERSONA_HOME: join(root, 'persona'),
    KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage, ...options.env,
  }
  let runtime
  t.after(async () => {
    await runtime?.stop()
    await removeRoot(root)
  })
  const restart = async () => {
    await runtime?.stop()
    const previous = node.hellos
    runtime = createKiroRuntime({ bin: fixture, socketPath: node.path, env, retryMs: 20, scanMs: 25, idleMs: 140, sessionsDir: storage, log: () => {} })
    await runtime.start()
    await until('runtime hello', () => node.hellos > previous && node.peer)
  }
  await restart()
  const call = (method, params) => node.peer.call(method, params)
  const calls = async () => {
    try {
      return (await readFile(join(storage, 'acp-calls.jsonl'), 'utf8')).trim().split('\n').filter(Boolean).map((l) => JSON.parse(l))
    } catch (error) {
      if (error.code === 'ENOENT') return []
      throw error
    }
  }
  const rows = async () => (await call('sessions.history', { since: new Date(0).toISOString() })).rows
  const ask = async (session_id, text, expected) => {
    const before = (await call('session.items', { session_id })).items.length
    await call('session.send', { session_id, text })
    await until(`reply ${expected}`, async () => {
      const items = (await call('session.items', { session_id })).items
      return items.length > before && items.filter((i) => i.role === 'assistant' && i.kind === 'text').at(-1)?.text === expected
    })
    await until('settled', async () => (await rows()).find((r) => r.session_id === session_id)?.status !== 'working')
  }
  const agentsDir = join(home, '.kiro', 'agents')
  return { root, home, storage, cwd, env, node, agentsDir, restart, call, calls, rows, ask }
}

const agentArg = (entry) => {
  const at = entry.args.indexOf('--agent')
  return at >= 0 ? entry.args[at + 1] : ''
}

async function startReadonly(f) {
  const { session } = await f.call('session.start', { cwd: f.cwd, permission_mode: 'plan' })
  return session
}

test('hello declares caps.readonly', async (t) => {
  const f = await setup(t)
  assert.equal(f.node.hello.caps.readonly, true)
})

test('a plan start runs on a read-only agent that has no writing tool', async (t) => {
  const f = await setup(t)
  const session = await startReadonly(f)
  assert.equal(session.permission_mode, 'plan')
  assert.deepEqual(session.capabilities.permission_modes, ['plan'])
  const name = readonlyAgentName(session.session_id)
  const config = JSON.parse(readFileSync(join(f.agentsDir, name + '.json'), 'utf8'))
  assert.deepEqual(config.tools, READONLY_TOOLS)
  assert.equal(config.includeMcpJson, false)
  assert.deepEqual(config.mcpServers, {})
  assert.deepEqual(config.allowedTools, [])
  assert.deepEqual(config.toolsSettings, {}, 'no local auto-approval rules are copied')
  const created = (await f.calls()).find((c) => c.type === 'new')
  assert.equal(agentArg(created), name)

  const id = session.session_id
  await f.ask(id, `permission kiro-write ${join(f.cwd, 'x.txt')}`, 'no tool')
  await f.ask(id, 'permission execute echo hi > x.txt', 'no tool')
  await f.ask(id, 'permission mcp pkb/pkb_boot', 'no tool')
  await f.ask(id, `permission read ${join(f.cwd, 'x.txt')}`, 'once')
  assert.equal(f.node.asked.length, 0, 'nothing reached the phone')
})

test('the companion refuses writes, shell and MCP in a read-only session even if Kiro asks for them', async (t) => {
  const f = await setup(t, { env: { KIRO_TEST_IGNORE_TOOLS: '1' } })
  const { session_id: id } = await startReadonly(f)
  await f.ask(id, `permission kiro-write ${join(f.cwd, 'x.txt')}`, 'deny')
  await f.ask(id, 'permission execute echo hi', 'deny')
  await f.ask(id, 'permission mcp pkb/pkb_boot', 'deny')
  await f.ask(id, 'permission search needle', 'once')
  assert.equal(f.node.asked.length, 0)
  const outcomes = (await f.calls()).filter((c) => c.type === 'permission').map((c) => c.result?.outcome?.optionId)
  assert.deepEqual(outcomes, ['deny', 'deny', 'deny', 'once'], 'never allow_always')
})

test('a plan start whose read-only agent Kiro does not load is refused before any prompt', async (t) => {
  const f = await setup(t, { env: { KIRO_TEST_IGNORE_AGENT: '1' } })
  await assert.rejects(f.call('session.start', { cwd: f.cwd, permission_mode: 'plan', prompt: 'hello' }), { code: 'readonly_unsupported' })
  assert.equal((await f.calls()).filter((c) => c.type === 'prompt').length, 0)
  assert.deepEqual((await readdir(f.agentsDir)).filter((n) => n.startsWith('persona-ro-')), [], 'no agent left behind')
  assert.equal((await f.rows()).length, 0)
})

test('a read-only session cannot leave plan mode', async (t) => {
  const f = await setup(t)
  const { session_id: id } = await startReadonly(f)
  await f.ask(id, 'hello', 'echo: hello')
  for (const permission_mode of ['default', 'bypassPermissions']) {
    await assert.rejects(f.call('session.modes', { session_id: id, permission_mode }), { code: 'unsupported' })
  }
  await f.call('session.modes', { session_id: id, permission_mode: 'plan' })
  assert.equal((await f.rows()).find((r) => r.session_id === id).permission_mode, 'plan')
})

test('a read-only session resumes read-only after a restart, a swept agent file and a lost identity record', async (t) => {
  const f = await setup(t)
  const { session_id: id } = await startReadonly(f)
  const name = readonlyAgentName(id)
  await f.ask(id, 'hello', 'echo: hello')
  await f.restart()
  await f.ask(id, `permission kiro-write ${join(f.cwd, 'x.txt')}`, 'no tool')
  let load = (await f.calls()).filter((c) => c.type === 'load').at(-1)
  assert.equal(agentArg(load), name)
  assert.equal(load.mode, name)

  // The sweep removed the agent; the next worker writes it again before loading.
  await rm(join(f.agentsDir, name + '.json'))
  await f.restart()
  await f.ask(id, 'permission execute echo hi', 'no tool')
  assert.ok(existsSync(join(f.agentsDir, name + '.json')))

  // Without the identity record the session comes back under its native id; Kiro's saved agent still
  // names the read-only agent, so it is resumed on it.
  await rm(join(f.storage, 'identities'), { recursive: true, force: true })
  await rm(join(f.agentsDir, name + '.json'))
  await f.restart()
  const row = (await f.rows()).find((r) => r.session_id !== id)
  assert.ok(row, 'the session is listed under its native id')
  await f.ask(row.session_id, 'permission mcp pkb/pkb_boot', 'no tool')
  load = (await f.calls()).filter((c) => c.type === 'load').at(-1)
  assert.equal(agentArg(load), name)
  assert.equal((await f.rows()).find((r) => r.session_id === row.session_id).permission_mode, 'plan')
})

test('an ordinary start is unchanged: default agent, writes asked on the phone', async (t) => {
  const f = await setup(t)
  const { session } = await f.call('session.start', { cwd: f.cwd })
  assert.equal(session.permission_mode, 'default')
  assert.equal(agentArg((await f.calls()).find((c) => c.type === 'new')), '')
  await f.ask(session.session_id, `permission kiro-write ${join(f.cwd, 'x.txt')}`, 'cancelled')
  assert.equal(f.node.asked.length, 1)
  assert.deepEqual((await readdir(f.agentsDir)).filter((n) => n.startsWith('persona-ro-')), [])
})

test('read-only agent names are checked and unused agents are swept', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-readonly-unit-'))
  t.after(() => removeRoot(root))
  const env = { HOME: root, USERPROFILE: root }
  for (const bad of ['persona-ro-../x', 'persona-ro-', 'guarded', 'persona-ro-a.b', 'persona-ro-a/b']) {
    assert.throws(() => ensureReadonlyAgent({ env, name: bad }), { code: 'readonly_unsupported' }, bad)
  }
  assert.throws(() => readonlyAgentName('../x'), { code: 'readonly_unsupported' })
  ensureReadonlyAgent({ env, name: 'persona-ro-old' })
  ensureReadonlyAgent({ env, name: 'persona-ro-live' })
  ensureReadonlyAgent({ env, name: 'persona-ro-fresh' })
  const dir = join(root, '.kiro', 'agents')
  const old = (Date.now() - 40 * 24 * 60 * 60_000) / 1000
  utimesSync(join(dir, 'persona-ro-old.json'), old, old)
  utimesSync(join(dir, 'persona-ro-live.json'), old, old)
  await writeFile(join(dir, 'guarded.json'), '{}')
  utimesSync(join(dir, 'guarded.json'), old, old)
  assert.deepEqual(sweepReadonlyAgents({ env, activeNames: new Set(['persona-ro-live']) }), ['persona-ro-old'])
  assert.deepEqual((await readdir(dir)).sort(), ['guarded.json', 'persona-ro-fresh.json', 'persona-ro-live.json'])
})

test('ensureReadonlyAgent, removeReadonlyAgent, and sweepReadonlyAgents refuse symlinked .kiro/agents dirs and hardlinks', {
  skip: process.platform === 'win32',
}, async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-readonly-sym-'))
  t.after(() => removeRoot(root))

  // 1. Symlinked .kiro directory must block ensureReadonlyAgent, removeReadonlyAgent, and sweepReadonlyAgents.
  const homeA = join(root, 'homeA')
  const victimA = join(root, 'victimA')
  await mkdir(homeA, { recursive: true })
  await mkdir(join(victimA, 'agents'), { recursive: true })
  const victimFileA = join(victimA, 'agents', 'persona-ro-escape.json')
  await writeFile(victimFileA, '{"keep":true}')
  const old = (Date.now() - 40 * 24 * 60 * 60_000) / 1000
  utimesSync(victimFileA, old, old)
  symlinkSync(victimA, join(homeA, '.kiro'))
  const envA = { HOME: homeA, USERPROFILE: homeA }

  assert.throws(
    () => ensureReadonlyAgent({ env: envA, name: 'persona-ro-new' }),
    { code: 'readonly_unsupported' },
  )
  assert.equal(existsSync(join(victimA, 'agents', 'persona-ro-new.json')), false)

  removeReadonlyAgent({ env: envA, name: 'persona-ro-escape' })
  assert.equal(existsSync(victimFileA), true, 'removeReadonlyAgent must not delete through symlinked .kiro')

  assert.deepEqual(sweepReadonlyAgents({ env: envA }), [])
  assert.equal(existsSync(victimFileA), true, 'sweepReadonlyAgents must not delete through symlinked .kiro')

  // 2. Symlinked .kiro/agents directory must block removeReadonlyAgent.
  const homeB = join(root, 'homeB')
  const victimB = join(root, 'victimB')
  await mkdir(join(homeB, '.kiro'), { recursive: true })
  await mkdir(victimB, { recursive: true })
  const victimFileB = join(victimB, 'persona-ro-escape.json')
  await writeFile(victimFileB, '{"keep":true}')
  symlinkSync(victimB, join(homeB, '.kiro', 'agents'))
  const envB = { HOME: homeB, USERPROFILE: homeB }

  removeReadonlyAgent({ env: envB, name: 'persona-ro-escape' })
  assert.equal(existsSync(victimFileB), true, 'removeReadonlyAgent must not delete through symlinked agents dir')

  // 3. Hardlinked agent config file must be rejected by ensureReadonlyAgent.
  const homeC = join(root, 'homeC')
  const dirC = join(homeC, '.kiro', 'agents')
  await mkdir(dirC, { recursive: true })
  const outside = join(root, 'outside.json')
  await writeFile(outside, '{"shared":true}')
  linkSync(outside, join(dirC, 'persona-ro-hard.json'))
  const envC = { HOME: homeC, USERPROFILE: homeC }

  assert.throws(
    () => ensureReadonlyAgent({ env: envC, name: 'persona-ro-hard' }),
    { code: 'readonly_unsupported' },
  )
})
