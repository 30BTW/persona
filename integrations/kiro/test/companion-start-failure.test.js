import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { mkdir, mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { startFakeNode } from '../../runtime-sdk/testing/fake-node.js'

const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))
const companion = fileURLToPath(new URL('../companion.mjs', import.meta.url))

// The node starts the companion with --parent-stdin and keeps stdin open until the process exits, then starts it
// again. A failed startup (here the first session scan) must therefore exit with 1 instead of waiting on stdin.
test('a companion whose startup fails exits with 1 while the node still holds stdin open', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-companion-fail-'))
  const storage = join(root, 'state')
  await mkdir(storage)
  const node = await startFakeNode(t, { strict: true })
  const child = spawn(process.execPath, [companion, '--socket', node.path, '--kiro-bin', fixture, '--parent-stdin'], {
    env: { ...process.env, KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage, KIRO_TEST_LIST_FAIL: '1' },
    stdio: ['pipe', 'ignore', 'pipe'],
  })
  let stderr = ''
  child.stderr.on('data', (chunk) => { stderr += chunk })
  // `close` fires once the process has exited and its stderr has been read to the end.
  const closed = new Promise((resolve) => child.once('close', (code) => resolve(code)))
  let watchdog
  t.after(async () => {
    clearTimeout(watchdog)
    if (child.exitCode === null && child.signalCode === null) child.kill('SIGKILL')
    await Promise.race([closed, new Promise((resolve) => setTimeout(resolve, 5_000).unref())])
    await rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })
  })
  const code = await Promise.race([closed, new Promise((resolve) => { watchdog = setTimeout(resolve, 10_000, 'still running') })])
  clearTimeout(watchdog)
  assert.equal(code, 1, stderr)
  assert.match(stderr, /persona-kiro: Kiro CLI could not list sessions/)
  assert.equal(node.hellos, 0)
})
