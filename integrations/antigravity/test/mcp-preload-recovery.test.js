import assert from 'node:assert/strict'
import { appendFileSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import { AgyAcpClient } from '../lib/acp.js'

const TIMEOUT = { timeout: 15_000 }
const PRELOAD_WARN =
  "W1205 02:10:30.355213 120 session_handlers.go:401] Failed to preload the session's MCP servers: context deadline exceeded\n"

function makeFakeAgyScript(dir) {
  const scriptPath = join(dir, 'fake-agy-preload.mjs')
  writeFileSync(
    scriptPath,
    `#!/usr/bin/env node
import { appendFileSync, readFileSync } from 'node:fs'
import { createInterface } from 'node:readline'

const args = process.argv.slice(2)
const logIdx = args.indexOf('--log-file')
const logFile = logIdx >= 0 ? args[logIdx + 1] : ''
const cfgPath = process.env.FAKE_AGY_CFG
const callsPath = process.env.FAKE_AGY_CALLS

let resumeCount = 0
let newCount = 0

function cfg() {
  try { return JSON.parse(readFileSync(cfgPath, 'utf8')) } catch { return {} }
}
function record(entry) {
  if (callsPath) appendFileSync(callsPath, JSON.stringify(entry) + '\\n')
}
function send(msg) {
  process.stdout.write(JSON.stringify(msg) + '\\n')
}

createInterface({ input: process.stdin, crlfDelay: Infinity }).on('line', (line) => {
  const trimmed = line.trim()
  if (!trimmed) return
  const msg = JSON.parse(trimmed)
  record({ method: msg.method, params: msg.params })
  const c = cfg()
  if (msg.method === 'initialize') {
    send({ jsonrpc: '2.0', id: msg.id, result: { protocolVersion: 1, agentInfo: { version: '1.5.20' }, authMethods: [] } })
    return
  }
  if (msg.method === 'session/new') {
    newCount++
    const delayMs = Number(c.newDelayMs || 0)
    setTimeout(() => {
      if (logFile && c.warnOnNew) appendFileSync(logFile, ${JSON.stringify(PRELOAD_WARN)})
      send({
        jsonrpc: '2.0',
        id: msg.id,
        result: { sessionId: c.sessionId || ('sess-new-' + newCount), models: { availableModels: [{ id: 'm-new' }] } },
      })
    }, delayMs)
    return
  }
  if (msg.method === 'session/resume') {
    resumeCount++
    const warnCount = Number(c.warnOnResumeCount || 0)
    const delayMs = Number((Array.isArray(c.resumeDelays) ? c.resumeDelays[resumeCount - 1] : c.resumeDelayMs) || 0)
    setTimeout(() => {
      if (logFile && resumeCount <= warnCount) appendFileSync(logFile, ${JSON.stringify(PRELOAD_WARN)})
      send({
        jsonrpc: '2.0',
        id: msg.id,
        result: { models: { availableModels: [{ id: 'm-resume-' + resumeCount }] } },
      })
    }, delayMs)
    return
  }
  if (msg.id !== undefined) send({ jsonrpc: '2.0', id: msg.id, result: {} })
})
`,
    { mode: 0o755 },
  )
  return scriptPath
}

function makeHarness(t, cfg, clientOpts = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-preload-test-'))
  const scriptPath = makeFakeAgyScript(dir)
  const cfgPath = join(dir, 'cfg.json')
  const callsPath = join(dir, 'calls.jsonl')
  writeFileSync(cfgPath, JSON.stringify(cfg))
  writeFileSync(callsPath, '')
  const logs = []
  const client = new AgyAcpClient({
    bin: process.execPath,
    args: [scriptPath, 'acp'],
    env: { FAKE_AGY_CFG: cfgPath, FAKE_AGY_CALLS: callsPath },
    log: (m) => logs.push(m),
    ...clientOpts,
  })
  const calls = () =>
    readFileSync(callsPath, 'utf8')
      .split('\n')
      .filter(Boolean)
      .map((l) => JSON.parse(l))
  t.after(async () => {
    await client.stop()
    rmSync(dir, { recursive: true, force: true })
  })
  return { dir, client, logs, calls, setCfg: (next) => writeFileSync(cfgPath, JSON.stringify(next)) }
}

const MCP_SERVERS = [{ name: 'persona', command: 'node', args: ['mcp.mjs'], env: [] }]

describe('agy acp MCP preload timeout detection and recovery', () => {
  it('takes zero-overhead fast path when no preload timeout is logged and ignores earlier log entries', TIMEOUT, async (t) => {
    const { dir, client, logs, calls } = makeHarness(t, { warnOnResumeCount: 0 })
    await client.ensureStarted()
    // Seed a stale preload timeout warning in native.log BEFORE session/resume runs.
    const logFile = client.nativeLogs.get(client.proc).file
    appendFileSync(logFile, PRELOAD_WARN)

    await client.ensureSessionLoaded('s-fast', dir, MCP_SERVERS)
    const resumes = calls().filter((c) => c.method === 'session/resume')
    assert.equal(resumes.length, 1, 'stale native.log warning before offset must not trigger retry')
    assert.equal(client.loadedSessions.get('s-fast')?.mcpKey, JSON.stringify(MCP_SERVERS))
    assert.equal(logs.some((l) => l.includes('MCP preload timed out')), false)

    // Subsequent call with identical mcpServers hits loadedSessions cache without another RPC.
    await client.ensureSessionLoaded('s-fast', dir, MCP_SERVERS)
    assert.equal(calls().filter((c) => c.method === 'session/resume').length, 1)
  })

  it('skips preload timeout inspection when mcpServers is empty', TIMEOUT, async (t) => {
    const { dir, client, calls } = makeHarness(t, { warnOnResumeCount: 5 })
    await client.ensureSessionLoaded('s-nomcp', dir, [])
    assert.equal(calls().filter((c) => c.method === 'session/resume').length, 1)
  })

  it('detects preload timeout during session/resume and recovers on bounded retry', TIMEOUT, async (t) => {
    const { dir, client, logs, calls } = makeHarness(t, { warnOnResumeCount: 1 })
    const res = await client.ensureSessionLoaded('s-recover', dir, MCP_SERVERS)
    const resumes = calls().filter((c) => c.method === 'session/resume')
    assert.equal(resumes.length, 2, 'should retry session/resume once after preload timeout')
    assert.deepEqual(resumes[1].params.mcpServers, MCP_SERVERS)
    assert.equal(res?.models?.availableModels?.[0]?.id, 'm-resume-2')
    assert.equal(client.loadedSessions.get('s-recover')?.mcpKey, JSON.stringify(MCP_SERVERS))
    assert.ok(logs.some((l) => l.includes('MCP preload timed out during session/resume')))
    assert.ok(logs.some((l) => l.includes('MCP preload recovered for s-recover on retry 1/2')))
  })

  it('detects preload timeout during session/new with mcpServers and recovers via session/resume while preserving sessionId', TIMEOUT, async (t) => {
    const { dir, client, logs, calls } = makeHarness(t, { warnOnNew: true, warnOnResumeCount: 0, sessionId: 'sess-fresh-1' })
    const res = await client.newSession({ cwd: dir, mcpServers: MCP_SERVERS })
    assert.equal(res.sessionId, 'sess-fresh-1')
    const resumes = calls().filter((c) => c.method === 'session/resume')
    assert.equal(resumes.length, 1, 'should recover session/new preload timeout with session/resume')
    assert.equal(resumes[0].params.sessionId, 'sess-fresh-1')
    assert.deepEqual(resumes[0].params.mcpServers, MCP_SERVERS)
    assert.equal(client.loadedSessions.get('sess-fresh-1')?.mcpKey, JSON.stringify(MCP_SERVERS))
    assert.equal(client.availableModels?.[0]?.id, 'm-resume-1')
    assert.ok(logs.some((l) => l.includes('MCP preload timed out during session/new')))
    assert.ok(logs.some((l) => l.includes('MCP preload recovered for sess-fresh-1 on retry 1/2')))
  })

  it('stops after bounded retry limit and leaves mcpKey uncached so the next turn retries', TIMEOUT, async (t) => {
    const { dir, client, logs, calls, setCfg } = makeHarness(
      t,
      { warnOnResumeCount: 10 },
      { mcpPreloadRetryLimit: 2 },
    )
    await client.ensureSessionLoaded('s-exhaust', dir, MCP_SERVERS)
    assert.equal(calls().filter((c) => c.method === 'session/resume').length, 3, 'initial + 2 bounded retries')
    assert.notEqual(client.loadedSessions.get('s-exhaust')?.mcpKey, JSON.stringify(MCP_SERVERS))
    assert.ok(logs.some((l) => l.includes('still timed out for s-exhaust after 2/2 retries')))

    // Once MCP recovers, the next ensureSessionLoaded is not skipped and succeeds cleanly.
    setCfg({ warnOnResumeCount: 0 })
    await client.ensureSessionLoaded('s-exhaust', dir, MCP_SERVERS)
    assert.equal(calls().filter((c) => c.method === 'session/resume').length, 4)
    assert.equal(client.loadedSessions.get('s-exhaust')?.mcpKey, JSON.stringify(MCP_SERVERS))
  })

  it('respects abort signal during preload timeout recovery and rolls back newSession on abort', TIMEOUT, async (t) => {
    const { dir, client, calls } = makeHarness(t, {
      warnOnNew: true,
      warnOnResumeCount: 0,
      resumeDelayMs: 500,
      sessionId: 'sess-abort-1',
    })
    const ac = new AbortController()
    const lateRollbacks = []
    const p = client.newSession(
      { cwd: dir, mcpServers: MCP_SERVERS },
      { signal: ac.signal, onLateSession: (id) => lateRollbacks.push(id) },
    )
    // Wait until recovery session/resume is dispatched, then abort.
    const deadline = Date.now() + 5_000
    while (!calls().some((c) => c.method === 'session/resume')) {
      if (Date.now() > deadline) throw new Error('recovery session/resume did not start')
      await new Promise((r) => setTimeout(r, 15))
    }
    ac.abort(new Error('caller cancelled'))
    await assert.rejects(p, /caller cancelled/)
    assert.deepEqual(lateRollbacks, ['sess-abort-1'])
    assert.equal(client.loadedSessions.has('sess-abort-1'), false)
  })

  it('bounds recovery within mcpPreloadRecoveryBudgetMs without throwing an unhandled timeout', TIMEOUT, async (t) => {
    const { dir, client, logs, calls } = makeHarness(
      t,
      { warnOnResumeCount: 5, resumeDelays: [0, 800] },
      { mcpPreloadRetryLimit: 2, mcpPreloadRecoveryBudgetMs: 120 },
    )
    await client.ensureSessionLoaded('s-budget', dir, MCP_SERVERS)
    assert.equal(calls().filter((c) => c.method === 'session/resume').length, 2)
    assert.notEqual(client.loadedSessions.get('s-budget')?.mcpKey, JSON.stringify(MCP_SERVERS))
    assert.ok(logs.some((l) => l.includes('MCP preload recovery timed out for s-budget')))
  })

  it('resets appliedModel/appliedMode/appliedEffort/appliedOrch after session/resume in ensureSessionLoaded and newSession recovery', TIMEOUT, async (t) => {
    const { dir, client } = makeHarness(
      t,
      { warnOnNew: true, warnOnResumeCount: 0, sessionId: 'sess-reset-new' },
      { mcpPreloadRetryLimit: 1 },
    )
    await client.ensureStarted()

    // Case 1: ensureSessionLoaded succeeds (mcpLoaded === true) after a prior session entry had cached applied options.
    client.loadedSessions.set('s-reset-ok', {
      mcpKey: 'stale-mcp',
      extraDirsKey: '[]',
      appliedModel: 'm-old',
      appliedMode: 'default',
      appliedEffort: 'high',
      appliedOrch: '{"x":1}',
    })
    await client.ensureSessionLoaded('s-reset-ok', dir, MCP_SERVERS)
    const okEntry = client.loadedSessions.get('s-reset-ok')
    assert.equal(okEntry?.mcpKey, JSON.stringify(MCP_SERVERS))
    assert.equal(okEntry?.appliedModel, undefined)
    assert.equal(okEntry?.appliedMode, undefined)
    assert.equal(okEntry?.appliedEffort, undefined)
    assert.equal(okEntry?.appliedOrch, undefined)

    // Case 2: ensureSessionLoaded exhausts retries (mcpLoaded === false) with an existing loadedSessions entry.
    const { dir: dir2, client: client2 } = makeHarness(
      t,
      { warnOnResumeCount: 5 },
      { mcpPreloadRetryLimit: 1 },
    )
    await client2.ensureStarted()
    client2.loadedSessions.set('s-reset-fail', {
      mcpKey: 'stale-mcp',
      extraDirsKey: '[]',
      appliedModel: 'm-old',
      appliedMode: 'default',
      appliedEffort: 'high',
      appliedOrch: '{"x":1}',
    })
    await client2.ensureSessionLoaded('s-reset-fail', dir2, MCP_SERVERS)
    const failEntry = client2.loadedSessions.get('s-reset-fail')
    assert.equal(failEntry?.mcpKey, '')
    assert.equal(failEntry?.appliedModel, undefined)
    assert.equal(failEntry?.appliedMode, undefined)
    assert.equal(failEntry?.appliedEffort, undefined)
    assert.equal(failEntry?.appliedOrch, undefined)

    // Case 3: newSession preload recovery runs session/resume and resets applied* fields.
    await client.newSession({ cwd: dir, mcpServers: MCP_SERVERS })
    const newEntry = client.loadedSessions.get('sess-reset-new')
    assert.equal(newEntry?.mcpKey, JSON.stringify(MCP_SERVERS))
    assert.equal(newEntry?.appliedModel, undefined)
    assert.equal(newEntry?.appliedMode, undefined)
    assert.equal(newEntry?.appliedEffort, undefined)
    assert.equal(newEntry?.appliedOrch, undefined)
  })
})
