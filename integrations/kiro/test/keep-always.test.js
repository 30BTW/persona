import assert from 'node:assert/strict'
import { mkdir, mkdtemp, readFile, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { withFilePath } from '../lib/items.js'
import { createKiroRuntime } from '../lib/runtime.js'

const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))

async function setup(t) {
  const root = await mkdtemp(join(tmpdir(), 'kiro-keep-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(storage), mkdir(home), mkdir(cwd)])
  const node = await startFakeNode(t, { strict: true, features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'keep_sessions'] })
  const env = { ...process.env, HOME: home, USERPROFILE: home, PERSONA_HOME: join(root, 'persona'), KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage }
  const runtime = createKiroRuntime({ bin: fixture, socketPath: node.path, env, retryMs: 20, scanMs: 25, idleMs: 140, sessionsDir: storage, log: () => {} })
  t.after(async () => {
    await runtime.stop()
    await rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })
  })
  await runtime.start()
  await until('hello', () => node.peer)
  const call = (method, params) => node.peer.call(method, params)
  const ask = async (session_id, text, expected) => {
    const before = (await call('session.items', { session_id })).items.length
    await call('session.send', { session_id, text })
    await until(`reply ${expected}`, async () => {
      const items = (await call('session.items', { session_id })).items
      return items.length > before && items.filter((i) => i.role === 'assistant' && i.kind === 'text').at(-1)?.text === expected
    })
    await until('settled', async () => (await call('sessions.history', { since: new Date(0).toISOString() })).rows.find((r) => r.session_id === session_id)?.status !== 'working')
  }
  const outcomes = async () => (await readFile(join(storage, 'acp-calls.jsonl'), 'utf8')).trim().split('\n').map((l) => JSON.parse(l))
    .filter((c) => c.type === 'permission').map((c) => c.result?.outcome?.optionId)
  return { node, cwd, call, ask, outcomes }
}

test('hello declares caps.keep_always', async (t) => {
  const f = await setup(t)
  assert.equal(f.node.hello.caps.keep_always, true)
})

test('a write card carries the file as file_path; Kiro is only ever answered Allow once', async (t) => {
  const f = await setup(t)
  // The hub remembers "always"; the companion still answers Kiro once.
  f.node.resolve = () => ({ allow: true, always: true })
  const { session } = await f.call('session.start', { cwd: f.cwd })
  const id = session.session_id
  const file = join(f.cwd, 'notes.txt')
  await f.ask(id, `permission kiro-write ${file}`, 'once')
  await f.ask(id, 'permission kiro-write notes.txt', 'once')
  await f.ask(id, 'permission execute echo hi', 'once')
  await f.ask(id, 'permission mcp pkb/pkb_boot', 'once')
  const [abs, rel, shell, mcp] = f.node.asked
  assert.equal(abs.tool_name, 'Edit')
  assert.equal(abs.tool_input.file_path, file)
  assert.equal(abs.tool_input.path, file, 'the original field stays')
  assert.equal(rel.tool_input.file_path, undefined, 'a relative path gets no file scope')
  assert.equal(shell.tool_name, 'Bash')
  assert.equal(shell.tool_input.file_path, undefined)
  assert.equal(mcp.tool_input.file_path, undefined)
  for (const ix of f.node.asked) {
    assert.equal(ix.always_label, undefined, 'the companion never offers a whole-tool Always')
    assert.equal(ix.always_keys, undefined)
  }
  assert.deepEqual(await f.outcomes(), ['once', 'once', 'once', 'once'])
})

test('withFilePath scopes only a single absolute write path', () => {
  const abs = process.platform === 'win32' ? 'C:\\work\\a.txt' : '/work/a.txt'
  assert.deepEqual(withFilePath({ command: 'create', path: abs }, 'edit'), { command: 'create', path: abs, file_path: abs })
  assert.equal(withFilePath({ path: abs }, 'write').file_path, abs)
  for (const [input, kind] of [
    [{ path: abs }, 'read'], [{ path: abs }, 'execute'], [{ path: abs }, undefined],
    [{ path: 'a.txt' }, 'edit'], [{ path: ` ${abs}` }, 'edit'], [{ path: abs + '*' }, 'edit'],
    [{ path: abs, patch: '*** Update File: /etc/x' }, 'edit'],
    [{ path: abs, operations: [] }, 'edit'], [{ path: abs, destination: '/x' }, 'edit'], [{ path: 3 }, 'edit'],
    [{ file_path: abs }, 'edit'], [{ file_path: abs, path: abs }, 'write'], [{ file_path: abs, patch: 'x' }, 'read'],
  ]) {
    assert.equal(withFilePath(input, kind), input, JSON.stringify({ input, kind }))
  }
  assert.equal(withFilePath(null, 'edit'), null)
})

// #39856 review: a request's own file_path next to another path or a patch would let the node scope an
// "Always allow" to one file of several, so it is dropped.
test('withFilePath drops a file_path that sits next to other paths or a patch', () => {
  const abs = process.platform === 'win32' ? 'C:\\work\\a.txt' : '/work/a.txt'
  const other = process.platform === 'win32' ? 'C:\\work\\b.txt' : '/work/b.txt'
  for (const input of [
    { file_path: abs, patch: '*** Update File: ' + other }, { file_path: abs, paths: [abs, other] },
    { file_path: abs, path: other }, { file_path: abs, notebook_path: other }, { notebook_path: abs, edits: [] },
  ]) {
    const out = withFilePath(input, 'edit')
    assert.equal(out.file_path, undefined, JSON.stringify(input))
    assert.equal(out.notebook_path, undefined, JSON.stringify(input))
    for (const key of Object.keys(input)) if (key !== 'file_path' && key !== 'notebook_path') assert.deepEqual(out[key], input[key])
  }
})
