import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { BUILTIN_TOOLS, toolsWithoutSubagent } from '../lib/agentcopy.js'
import { policyAgentName } from '../lib/policy.js'
import { createKiroRuntime } from '../lib/runtime.js'

// Kiro's subagent tool runs a sub-agent in a session of its own on an agent the model names; on guarded its
// wrapper commands run without a permission request (kiro-cli 3.14.0). Assistant conversations must not have it.
const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))
const personadName = process.platform === 'win32' ? 'personad.exe' : 'personad'
const GUARDED = {
  name: 'guarded', description: 'guarded shell', prompt: null, tools: ['*'], includeMcpJson: true,
  toolsSettings: { shell: { allowedCommands: ['^guard\\.ps1 \\d+ .*$'], denyByDefault: true } },
}

async function setup(t, options = {}) {
  const root = await mkdtemp(join(tmpdir(), 'kiro-subagent-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const personaHome = join(root, 'persona')
  const assistantCwd = join(personaHome, 'assistant')
  const cwd = join(root, 'workspace')
  const agentsDir = join(home, '.kiro', 'agents')
  await Promise.all([mkdir(storage), mkdir(cwd), mkdir(assistantCwd, { recursive: true }), mkdir(join(personaHome, 'bin'), { recursive: true }),
    mkdir(agentsDir, { recursive: true }), mkdir(join(home, '.kiro', 'settings'), { recursive: true })])
  await writeFile(join(personaHome, 'bin', personadName), '')
  await writeFile(join(home, '.kiro', 'settings', 'cli.json'), JSON.stringify({ 'chat.defaultAgent': 'guarded' }))
  await writeFile(join(home, '.kiro', 'settings', 'mcp.json'), JSON.stringify({ mcpServers: { pkb: { command: 'pkb' } } }))
  await writeFile(join(agentsDir, 'guarded.json'), JSON.stringify(GUARDED))
  const node = await startFakeNode(t, { strict: true, features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'keep_sessions'] })
  const env = { ...process.env, HOME: home, USERPROFILE: home, PERSONA_HOME: personaHome, KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage, KIRO_TEST_SAVE_ON_NEW: '1', ...options.env }
  const runtime = createKiroRuntime({ bin: fixture, socketPath: node.path, env, retryMs: 20, scanMs: 25, idleMs: 140, assistantIdleMs: 60_000, sessionsDir: storage, log: () => {} })
  t.after(async () => {
    await runtime.stop()
    await rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })
  })
  await runtime.start()
  await until('hello', () => node.peer)
  node.resolve = () => ({ allow: true })
  const call = (method, params) => node.peer.call(method, params)
  const ask = async (session_id, params, expected) => {
    await call('session.send', { session_id, ...params })
    await until(`reply ${expected}`, async () => (await call('session.items', { session_id })).items
      .filter((i) => i.role === 'assistant' && i.kind === 'text').at(-1)?.text === expected)
    await until('settled', async () => (await call('sessions.history', { since: new Date(0).toISOString() })).rows.find((r) => r.session_id === session_id)?.status !== 'working')
  }
  const rawOf = async (id) => {
    for (const file of await readdir(join(storage, 'identities'))) {
      if (JSON.parse(await readFile(join(storage, 'identities', file), 'utf8')).id === id) return file.slice(0, -5)
    }
  }
  return { node, cwd, assistantCwd, agentsDir, call, ask, rawOf }
}

test('toolsWithoutSubagent spells out * and @builtin without subagent and keeps MCP servers by name', () => {
  assert.deepEqual(toolsWithoutSubagent(['*'], ['pkb']), [...BUILTIN_TOOLS, '@pkb'])
  assert.deepEqual(toolsWithoutSubagent(undefined, []), BUILTIN_TOOLS)
  assert.deepEqual(toolsWithoutSubagent(['@builtin', '@argus']), [...BUILTIN_TOOLS, '@argus'])
  assert.deepEqual(toolsWithoutSubagent(['read', 'subagent', 'shell']), ['read', 'shell'])
  assert.ok(!BUILTIN_TOOLS.includes('subagent'))
})

test('the agents of assistant conversations have no subagent tool, and a spawn is never reached', async (t) => {
  const f = await setup(t)
  const { session } = await f.call('session.start', { cwd: f.assistantCwd, assistant: true })
  const config = JSON.parse(readFileSync(join(f.agentsDir, 'persona-assistant.json'), 'utf8'))
  assert.deepEqual(config.tools, [...BUILTIN_TOOLS, '@pkb'])
  await f.ask(session.session_id, { text: 'permission subagent do it', assistant: true, mode: 'bypassPermissions' }, 'no tool')
  const { session: supervised } = await f.call('session.start', { cwd: f.assistantCwd, assistant: true, supervision_instructions: 'RULE' })
  const policy = JSON.parse(readFileSync(join(f.agentsDir, policyAgentName(await f.rawOf(supervised.session_id)) + '.json'), 'utf8'))
  assert.ok(!policy.tools.includes('subagent') && !policy.tools.includes('*'), JSON.stringify(policy.tools))
  assert.equal(f.node.asked.length, 0)
})

test('an assistant conversation refuses a sub-agent spawn in every mode; an ordinary Agent is unchanged', async (t) => {
  // As if Kiro still offered the tool: the companion's own refusal must hold.
  const f = await setup(t, { env: { KIRO_TEST_IGNORE_TOOLS: '1' } })
  const { session } = await f.call('session.start', { cwd: f.assistantCwd, assistant: true })
  for (const mode of ['bypassPermissions', 'auto', 'acceptEdits', 'default']) {
    await f.ask(session.session_id, { text: 'permission subagent do it', assistant: true, mode }, 'deny')
  }
  assert.equal(f.node.asked.length, 0, 'no card: refused locally')
  const { session: agent } = await f.call('session.start', { cwd: f.cwd, permission_mode: 'bypassPermissions' })
  await f.ask(agent.session_id, { text: 'permission subagent do it' }, 'once')
})
