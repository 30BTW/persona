import assert from 'node:assert/strict'
import { test } from 'node:test'
import { performance } from 'node:perf_hooks'
import {
  assistantIdlePolicy,
  boundedOption,
  createColdStartGate,
  DEFAULT_COLD_START_GATE_MS,
  estimateSharedAcpCpuMax,
  estimateSharedAcpMax,
  readCpuCores,
  readAvailableMemoryBytes,
  resolveAssistantAcpMaxIdle,
  resolveSharedAcpMax,
} from '../lib/start-gate.js'

const GiB = 1024 * 1024 * 1024

test('configuration preserves defaults and bounds memory and wait overrides', () => {
  assert.equal(boundedOption(undefined, 25 * 60000, 86400000), 1500000)
  assert.equal(boundedOption(undefined, 4, 64), 4)
  assert.equal(boundedOption(undefined, 12000, 15000), 12000)
  for (const v of [-1, 'bad', Infinity, NaN]) assert.equal(boundedOption(v, 4, 64), 4)
  assert.equal(boundedOption('0', 4, 64), 0)
  assert.equal(boundedOption('999', 4, 64), 64)
  assert.equal(boundedOption('999999', 12000, 15000), 15000)
})

test('estimateSharedAcpMax scales with available memory, clamps to 1..64, and falls back to 4', () => {
  assert.equal(estimateSharedAcpMax(NaN), 4)
  assert.equal(estimateSharedAcpMax(0), 4)
  assert.equal(estimateSharedAcpMax(-100), 4)
  assert.equal(estimateSharedAcpMax(512 * 1024 * 1024), 1)
  assert.equal(estimateSharedAcpMax(2 * GiB), 1)
  assert.equal(estimateSharedAcpMax(8 * GiB), 4)
  assert.equal(estimateSharedAcpMax(16 * GiB), 8)
  assert.equal(estimateSharedAcpMax(64 * GiB), 32)
  assert.equal(estimateSharedAcpMax(256 * GiB), 64)
})

test('readAvailableMemoryBytes honors Linux MemAvailable, cgroup v2/v1 caps, Windows freemem, and macOS totalmem', () => {
  const meminfo = (availKiB) => `MemTotal:       67108864 kB\nMemFree:        1048576 kB\nMemAvailable:   ${availKiB} kB\n`
  const fakeRead = (files) => (path) => {
    if (Object.hasOwn(files, path)) return files[path]
    throw Object.assign(new Error('ENOENT'), { code: 'ENOENT' })
  }
  assert.equal(
    readAvailableMemoryBytes({
      platform: 'linux',
      readFileSync: fakeRead({ '/proc/meminfo': meminfo(32 * 1024 * 1024) }),
      totalmem: () => 64 * GiB,
    }),
    32 * GiB,
  )
  assert.equal(
    readAvailableMemoryBytes({
      platform: 'linux',
      readFileSync: fakeRead({
        '/proc/meminfo': meminfo(32 * 1024 * 1024),
        '/sys/fs/cgroup/memory.max': String(12 * GiB),
        '/sys/fs/cgroup/memory.current': String(2 * GiB),
      }),
      totalmem: () => 64 * GiB,
    }),
    10 * GiB,
  )
  assert.equal(
    readAvailableMemoryBytes({
      platform: 'linux',
      readFileSync: fakeRead({
        '/proc/meminfo': meminfo(32 * 1024 * 1024),
        '/sys/fs/cgroup/memory/memory.limit_in_bytes': String(16 * GiB),
        '/sys/fs/cgroup/memory/memory.usage_in_bytes': String(4 * GiB),
      }),
      totalmem: () => 64 * GiB,
    }),
    12 * GiB,
  )
  assert.equal(
    readAvailableMemoryBytes({ platform: 'win32', freemem: () => 24 * GiB, totalmem: () => 64 * GiB }),
    24 * GiB,
  )
  assert.equal(
    readAvailableMemoryBytes({ platform: 'darwin', freemem: () => 512 * 1024 * 1024, totalmem: () => 32 * GiB }),
    32 * GiB,
  )
})

test('resolveSharedAcpMax prioritizes explicit option and env override over memory estimation while clamping 1..64', () => {
  assert.deepEqual(resolveSharedAcpMax({ availableBytes: 64 * GiB, cores: 32 }), { limit: 32, source: 'memory', availableBytes: 64 * GiB, cores: 32 })
  assert.deepEqual(resolveSharedAcpMax({ env: '12', availableBytes: 64 * GiB, cores: 2 }), { limit: 12, source: 'env', availableBytes: NaN, cores: NaN })
  assert.deepEqual(resolveSharedAcpMax({ option: 6, env: '12', availableBytes: 64 * GiB, cores: 1 }), { limit: 6, source: 'option', availableBytes: NaN, cores: NaN })
  assert.deepEqual(resolveSharedAcpMax({ env: '0', availableBytes: 64 * GiB }), { limit: 1, source: 'env', availableBytes: NaN, cores: NaN })
  assert.deepEqual(resolveSharedAcpMax({ env: '999', availableBytes: 64 * GiB, cores: 1 }), { limit: 64, source: 'env', availableBytes: NaN, cores: NaN })
  assert.deepEqual(resolveSharedAcpMax({ env: 'invalid', availableBytes: 16 * GiB, cores: 8 }), { limit: 8, source: 'memory', availableBytes: 16 * GiB, cores: 8 })
  assert.deepEqual(resolveSharedAcpMax({ availableBytes: NaN, cores: NaN }), { limit: 4, source: 'fallback', availableBytes: NaN, cores: NaN })
})

test('deadline clamps the last poll instead of adding another full polling interval', async () => {
  const logs = []
  const since = performance.now()
  await createColdStartGate().wait({ busy: () => true, signal: new AbortController().signal, maxMs: 60, pollMs: 500, log: m => logs.push(m) })
  const elapsed = performance.now() - since
  assert.ok(elapsed >= 55 && elapsed < 400, `elapsed=${elapsed}`)
  assert.match(logs.at(-1), /timeout/)
})

test('an idle directory starts immediately and has no wait log', async () => {
  const logs = []
  await createColdStartGate().wait({ busy: () => false, signal: new AbortController().signal, log: m => logs.push(m) })
  assert.deepEqual(logs, [])
})

test('cold-start gate skips repeated full-window waits during sustained activity and resets once idle', async () => {
  const gate = createColdStartGate({ cooldownMs: 5_000 })
  const logs = []
  let busy = true

  const firstStart = performance.now()
  const firstOutcome = await gate.wait({ busy: () => busy, signal: new AbortController().signal, maxMs: 60, pollMs: 15, log: (m) => logs.push(m) })
  assert.equal(firstOutcome, 'timeout')
  assert.ok(performance.now() - firstStart >= 55)

  const secondStart = performance.now()
  const secondOutcome = await gate.wait({ busy: () => busy, signal: new AbortController().signal, maxMs: 200, pollMs: 15, log: (m) => logs.push(m) })
  assert.equal(secondOutcome, 'skipped_sustained')
  assert.ok(performance.now() - secondStart < 40, 'second start burned courtesy window during sustained busy')
  assert.match(logs.at(-1), /skipped_sustained/)

  // Once work settles idle, the gate resets and honors the courtesy window again.
  busy = false
  assert.equal(await gate.wait({ busy: () => busy, signal: new AbortController().signal, maxMs: 60, pollMs: 15 }), 'idle')
  busy = true
  const afterIdleStart = performance.now()
  assert.equal(await gate.wait({ busy: () => busy, signal: new AbortController().signal, maxMs: 60, pollMs: 15 }), 'timeout')
  assert.ok(performance.now() - afterIdleStart >= 55)
})

test('the default shared cap is the smaller of the memory and CPU estimates; PERSONA_AGY_SHARED_MAX still overrides both (#23413)', () => {
  assert.equal(estimateSharedAcpCpuMax(NaN), NaN)
  assert.equal(estimateSharedAcpCpuMax(0), NaN)
  assert.equal(estimateSharedAcpCpuMax(1), 2)
  assert.equal(estimateSharedAcpCpuMax(2), 4)
  assert.equal(estimateSharedAcpCpuMax(8.9), 16)
  assert.equal(estimateSharedAcpCpuMax(64), 64)
  // 64 GiB on 2 cores: memory alone says 32, the CPU says 4.
  assert.deepEqual(resolveSharedAcpMax({ availableBytes: 64 * GiB, cores: 2 }), { limit: 4, source: 'cpu', availableBytes: 64 * GiB, cores: 2 })
  // 8 GiB on 16 cores: memory (4) is the tighter bound.
  assert.deepEqual(resolveSharedAcpMax({ availableBytes: 8 * GiB, cores: 16 }), { limit: 4, source: 'memory', availableBytes: 8 * GiB, cores: 16 })
  // Unknown memory on one core: the CPU narrows the fallback of 4.
  assert.deepEqual(resolveSharedAcpMax({ availableBytes: NaN, cores: 1 }), { limit: 2, source: 'cpu', availableBytes: NaN, cores: 1 })
  // Unknown cores never narrow anything.
  assert.deepEqual(resolveSharedAcpMax({ availableBytes: 64 * GiB, readCores: () => NaN }), { limit: 32, source: 'memory', availableBytes: 64 * GiB, cores: NaN })
  // An explicit cap is kept even above the CPU estimate.
  assert.deepEqual(resolveSharedAcpMax({ env: '20', availableBytes: 64 * GiB, cores: 2 }), { limit: 20, source: 'env', availableBytes: NaN, cores: NaN })
})

test('readCpuCores takes the scheduler parallelism and a cgroup v2 CPU quota', () => {
  const quota = text => (path) => { if (path === '/sys/fs/cgroup/cpu.max') return text; throw new Error('ENOENT') }
  assert.equal(readCpuCores({ platform: 'linux', availableParallelism: () => 16, readFileSync: quota('max 100000') }), 16)
  assert.equal(readCpuCores({ platform: 'linux', availableParallelism: () => 16, readFileSync: quota('250000 100000') }), 3)
  assert.equal(readCpuCores({ platform: 'linux', availableParallelism: () => 2, readFileSync: quota('800000 100000') }), 2)
  assert.equal(readCpuCores({ platform: 'linux', availableParallelism: () => 8, readFileSync: quota('garbage') }), 8)
  assert.equal(readCpuCores({ platform: 'darwin', availableParallelism: () => 10, readFileSync: quota('100000 100000') }), 10)
  assert.equal(readCpuCores({ platform: 'win32', availableParallelism: () => { throw new Error('x') }, cpus: () => [1, 2, 3] }), 3)
  assert.ok(Number.isNaN(readCpuCores({ platform: 'win32', availableParallelism: () => 0, cpus: () => [] })))
})

test('createColdStartGate coalesces concurrent callers into one wait/log window and reports busy source (#26408)', async () => {
  const gate = createColdStartGate({ cooldownMs: 5_000 })
  const logs = []
  const startedAt = performance.now()
  const [a, b, c] = await Promise.all([
    gate.wait({ busy: () => 'tracked', signal: new AbortController().signal, maxMs: 70, pollMs: 15, log: (m) => logs.push(m) }),
    gate.wait({ busy: () => 'tracked', signal: new AbortController().signal, maxMs: 70, pollMs: 15, log: (m) => logs.push(m) }),
    gate.wait({ busy: () => 'tracked', signal: new AbortController().signal, maxMs: 70, pollMs: 15, log: (m) => logs.push(m) }),
  ])
  const elapsed = performance.now() - startedAt
  assert.deepEqual([a, b, c], ['timeout', 'timeout', 'timeout'])
  assert.ok(elapsed >= 60 && elapsed < 250, `concurrent waits should share one window, elapsed=${elapsed}`)
  const events = logs.map((l) => JSON.parse(l))
  assert.deepEqual(events, [
    { event: 'agy_cold_start_gate', outcome: 'waiting', maxMs: 70, source: 'tracked' },
    { event: 'agy_cold_start_gate', outcome: 'timeout', source: 'tracked' },
  ])
})

test('createColdStartGate spares remaining concurrent waiters when one caller aborts and cancels cleanly when all abort (#26408)', async () => {
  const gate = createColdStartGate({ cooldownMs: 5_000 })
  const logs = []
  let busy = 'external_native_working'
  const ac1 = new AbortController()
  const ac2 = new AbortController()
  const p1 = gate.wait({ busy: () => busy, signal: ac1.signal, maxMs: 300, pollMs: 15, log: (m) => logs.push(m) })
  const p2 = gate.wait({ busy: () => busy, signal: ac2.signal, maxMs: 300, pollMs: 15, log: (m) => logs.push(m) })
  setTimeout(() => ac1.abort(new Error('caller-1-cancelled')), 20)
  setTimeout(() => { busy = false }, 55)
  await assert.rejects(p1, /caller-1-cancelled/)
  assert.equal(await p2, 'idle')
  const events = logs.map((l) => JSON.parse(l))
  assert.deepEqual(events, [
    { event: 'agy_cold_start_gate', outcome: 'waiting', maxMs: 300, source: 'external_native_working' },
    { event: 'agy_cold_start_gate', outcome: 'idle' },
  ])

  // If all callers abort, no timeout is logged and sustained cooldown is not armed.
  logs.length = 0
  busy = 'tracked'
  const ac3 = new AbortController()
  const p3 = gate.wait({ busy: () => busy, signal: ac3.signal, maxMs: 300, pollMs: 15, log: (m) => logs.push(m) })
  setTimeout(() => ac3.abort(new Error('only-caller-aborted')), 20)
  await assert.rejects(p3, /only-caller-aborted/)
  assert.deepEqual(logs.map((l) => JSON.parse(l)), [
    { event: 'agy_cold_start_gate', outcome: 'waiting', maxMs: 300, source: 'tracked' },
  ])
  const after = await gate.wait({ busy: () => busy, signal: new AbortController().signal, maxMs: 40, pollMs: 15, log: (m) => logs.push(m) })
  assert.equal(after, 'timeout')
})

test('createColdStartGate applies adaptive cooldown backoff on consecutive timeouts and resets on idle (#26408)', async () => {
  let clock = 1000
  const gate = createColdStartGate({ cooldownMs: 100, maxCooldownMs: 400, now: () => clock })
  const logs = []
  let busy = 'external_native_working'

  // 1st timeout arms 100ms cooldown (clock advances past deadline inside busy check).
  let polls = 0
  assert.equal(await gate.wait({
    busy: () => { if (++polls > 1) clock += 50; return busy },
    signal: new AbortController().signal,
    maxMs: 40,
    pollMs: 5,
    log: (m) => logs.push(m),
  }), 'timeout')
  // Within 100ms cooldown -> skipped_sustained with source.
  clock += 80
  assert.equal(await gate.wait({ busy: () => busy, signal: new AbortController().signal, maxMs: 40, pollMs: 5, log: (m) => logs.push(m) }), 'skipped_sustained')
  assert.equal(JSON.parse(logs.at(-1)).source, 'external_native_working')

  // Past 1st 100ms cooldown -> 2nd consecutive timeout arms 200ms cooldown.
  clock += 30
  polls = 0
  assert.equal(await gate.wait({
    busy: () => { if (++polls > 1) clock += 50; return busy },
    signal: new AbortController().signal,
    maxMs: 40,
    pollMs: 5,
    log: (m) => logs.push(m),
  }), 'timeout')
  // At +150ms (past base 100ms, within 200ms backed-off cooldown) -> still skipped_sustained.
  clock += 150
  assert.equal(await gate.wait({ busy: () => busy, signal: new AbortController().signal, maxMs: 40, pollMs: 5, log: (m) => logs.push(m) }), 'skipped_sustained')

  // Idle check clears both cooldown and consecutive backoff counter.
  busy = false
  assert.equal(await gate.wait({ busy: () => busy, signal: new AbortController().signal, maxMs: 40, pollMs: 5 }), 'idle')
  busy = 'tracked'
  polls = 0
  assert.equal(await gate.wait({
    busy: () => { if (++polls > 1) clock += 50; return busy },
    signal: new AbortController().signal,
    maxMs: 40,
    pollMs: 5,
  }), 'timeout')
  clock += 110
  polls = 0
  assert.equal(await gate.wait({
    busy: () => { if (++polls > 1) clock += 50; return busy },
    signal: new AbortController().signal,
    maxMs: 40,
    pollMs: 5,
  }), 'timeout', 'after idle reset, cooldown returns to base 100ms instead of staying backed off at 200ms')
})

test('createColdStartGate.reset aborts active polling flight and releases waiters promptly', async () => {
  const gate = createColdStartGate({ cooldownMs: 5_000 })
  let polls = 0
  const startedAt = performance.now()
  const waiting = gate.wait({
    busy: () => { polls++; return 'tracked' },
    signal: new AbortController().signal,
    maxMs: 5_000,
    pollMs: 15,
  })
  await new Promise((r) => setTimeout(r, 30))
  gate.reset()
  const outcome = await waiting
  const elapsed = performance.now() - startedAt
  assert.equal(outcome, 'idle')
  assert.ok(elapsed < 500, `reset should wake active waiter immediately, elapsed=${elapsed}ms`)
  const pollsAfterReset = polls
  await new Promise((r) => setTimeout(r, 50))
  assert.equal(polls, pollsAfterReset, 'orphaned polling loop continued after reset()')
})

test('createColdStartGate.wait handles an omitted signal', async () => {
  const gate = createColdStartGate({ cooldownMs: 100 })
  assert.equal(await gate.wait({ busy: () => false, maxMs: 40, pollMs: 10 }), 'idle')
  assert.equal(await gate.wait({ busy: () => 'tracked', maxMs: 25, pollMs: 10 }), 'timeout')
})

test('boundedOption and resolveSharedAcpMax ignore blank strings and non-numeric values instead of coercing to 0', () => {
  for (const v of [' ', '\t\n', null, false, true, []]) {
    assert.equal(boundedOption(v, 3000, 15000), 3000, `boundedOption(${JSON.stringify(v)})`)
  }
  assert.equal(boundedOption(' 42 ', 3000, 15000), 42)
  assert.deepEqual(
    resolveSharedAcpMax({ env: '   ', availableBytes: 16 * GiB, cores: 8 }),
    { limit: 8, source: 'memory', availableBytes: 16 * GiB, cores: 8 },
  )
  assert.deepEqual(
    resolveSharedAcpMax({ option: '  ', env: '12', availableBytes: 64 * GiB, cores: 2 }),
    { limit: 12, source: 'env', availableBytes: NaN, cores: NaN },
  )
  assert.deepEqual(
    resolveSharedAcpMax({ option: null, env: '   ', availableBytes: 16 * GiB, cores: 8 }),
    { limit: 8, source: 'memory', availableBytes: 16 * GiB, cores: 8 },
  )
})

test('createColdStartGate normalizes non-positive/NaN pollMs and invalid cooldown bounds', async () => {
  // pollMs <= 0 or NaN must fall back to default interval instead of tight busy-spinning.
  for (const badPoll of [0, -10, NaN]) {
    let polls = 0
    const gate = createColdStartGate({ cooldownMs: 100 })
    const outcome = await gate.wait({
      busy: () => {
        polls++
        return 'tracked'
      },
      maxMs: 45,
      pollMs: badPoll,
    })
    assert.equal(outcome, 'timeout')
    assert.ok(polls <= 4, `pollMs=${badPoll} spun with ${polls} polls in 45ms`)
  }

  // Non-finite cooldownMs/maxCooldownMs must fall back so sustained backoff still works.
  let clock = 1000
  const gate = createColdStartGate({ cooldownMs: NaN, maxCooldownMs: NaN, now: () => clock })
  let polls = 0
  assert.equal(await gate.wait({
    busy: () => { if (++polls > 1) clock += 50; return 'tracked' },
    maxMs: 40,
    pollMs: 5,
  }), 'timeout')
  clock += 100
  assert.equal(await gate.wait({ busy: () => 'tracked', maxMs: 40, pollMs: 5 }), 'skipped_sustained')
})

test('createColdStartGate propagates busy() errors to active waiters and avoids unhandledRejection on detached flights', async () => {
  const unhandled = []
  const onUnhandled = (reason) => unhandled.push(reason)
  process.on('unhandledRejection', onUnhandled)
  try {
    const gate = createColdStartGate({ cooldownMs: 100 })
    // Active waiter observes rejection from busy() and flight clears cleanly.
    let activeCalls = 0
    await assert.rejects(
      gate.wait({
        busy: () => {
          if (++activeCalls >= 2) throw new Error('active-busy-boom')
          return 'tracked'
        },
        maxMs: 200,
        pollMs: 10,
      }),
      /active-busy-boom/,
    )
    assert.equal(await gate.wait({ busy: () => false, maxMs: 50, pollMs: 10 }), 'idle')

    // Detached flight rejection must not trigger unhandledRejection.
    let calls = 0
    const ac1 = new AbortController()
    const p1 = gate.wait({
      busy: () => {
        if (++calls >= 2) throw new Error('boom-after-detach')
        return 'tracked'
      },
      signal: ac1.signal,
      maxMs: 200,
      pollMs: 10,
    })
    const p2 = gate.wait({
      busy: () => 'tracked',
      maxMs: 10,
      pollMs: 10,
    })
    ac1.abort(new Error('first-aborted'))
    await assert.rejects(p1, /first-aborted/)
    const outcome2 = await p2.catch((err) => err)
    assert.ok(outcome2 === 'timeout' || (outcome2 instanceof Error && /boom-after-detach/.test(outcome2.message)))
    await new Promise((r) => setTimeout(r, 30))
    assert.deepEqual(unhandled, [], `unexpected unhandledRejection: ${unhandled}`)
  } finally {
    process.off('unhandledRejection', onUnhandled)
  }
})

test('resolveAssistantAcpMaxIdle scales safely across Linux, macOS, Windows, CPU limits, and explicit overrides', () => {
  // Linux / Windows: 1.5 GiB per worker, clamped 1..24, bounded by 2 per usable core.
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'linux', availableBytes: 20 * GiB, cores: 32 }),
    { limit: 13, source: 'memory', availableBytes: 20 * GiB, cores: 32 },
  )
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'linux', availableBytes: 4 * GiB, cores: 4 }),
    { limit: 2, source: 'memory', availableBytes: 4 * GiB, cores: 4 },
  )
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'linux', availableBytes: 6 * GiB, cores: 4 }),
    { limit: 4, source: 'memory', availableBytes: 6 * GiB, cores: 4 },
  )
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'linux', availableBytes: 64 * GiB, cores: 32 }),
    { limit: 24, source: 'memory', availableBytes: 64 * GiB, cores: 32 },
  )
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'linux', availableBytes: 32 * GiB, cores: 2 }),
    { limit: 4, source: 'cpu', availableBytes: 32 * GiB, cores: 2 },
  )
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'win32', availableBytes: 12 * GiB, cores: 8 }),
    { limit: 8, source: 'memory', availableBytes: 12 * GiB, cores: 8 },
  )

  // macOS reads os.totalmem() rather than free pages, so uses 3 GiB per worker to avoid overcommitting 8-16 GiB Macs.
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'darwin', availableBytes: 8 * GiB, cores: 8 }),
    { limit: 2, source: 'memory', availableBytes: 8 * GiB, cores: 8 },
  )
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'darwin', availableBytes: 16 * GiB, cores: 10 }),
    { limit: 5, source: 'memory', availableBytes: 16 * GiB, cores: 10 },
  )
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'darwin', availableBytes: 32 * GiB, cores: 12 }),
    { limit: 10, source: 'memory', availableBytes: 32 * GiB, cores: 12 },
  )
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'darwin', availableBytes: 128 * GiB, cores: 24 }),
    { limit: 24, source: 'memory', availableBytes: 128 * GiB, cores: 24 },
  )

  // Fallback when memory is unreadable, still bounded by CPU.
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'linux', availableBytes: NaN, cores: 8 }),
    { limit: 4, source: 'fallback', availableBytes: NaN, cores: 8 },
  )
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'linux', availableBytes: NaN, cores: 1 }),
    { limit: 2, source: 'cpu', availableBytes: NaN, cores: 1 },
  )

  // Explicit overrides allow 0..64 and ignore blank/invalid values.
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'linux', env: '0', availableBytes: 32 * GiB, cores: 16 }),
    { limit: 0, source: 'env', availableBytes: NaN, cores: NaN },
  )
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'linux', option: 40, env: '10', availableBytes: 4 * GiB, cores: 2 }),
    { limit: 40, source: 'option', availableBytes: NaN, cores: NaN },
  )
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'linux', env: '999', availableBytes: 4 * GiB, cores: 2 }),
    { limit: 64, source: 'env', availableBytes: NaN, cores: NaN },
  )
  assert.deepEqual(
    resolveAssistantAcpMaxIdle({ platform: 'linux', option: '  ', env: 'bad', availableBytes: 12 * GiB, cores: 8 }),
    { limit: 8, source: 'memory', availableBytes: 12 * GiB, cores: 8 },
  )
})

test('assistantIdlePolicy applies hysteresis for auto-sized pools, immediate eviction for explicit caps, and live low-memory shedding', () => {
  const auto20G = resolveAssistantAcpMaxIdle({ platform: 'linux', availableBytes: 20 * GiB, cores: 32 })
  assert.deepEqual(assistantIdlePolicy(auto20G, { idleMs: 25 * 60_000 }), {
    softCap: 13,
    hardCap: 16,
    graceMs: 60_000,
    underPressure: false,
  })
  // Short idleMs caps grace at idleMs / 4; idleMs === 0 keeps 60s grace.
  assert.equal(assistantIdlePolicy(auto20G, { idleMs: 20_000 }).graceMs, 5_000)
  assert.equal(assistantIdlePolicy(auto20G, { idleMs: 0 }).graceMs, 60_000)

  // Explicit override defaults to graceMs = 0 (strict cap, no burst).
  const explicit = resolveAssistantAcpMaxIdle({ option: 4 })
  assert.deepEqual(assistantIdlePolicy(explicit, { idleMs: 25 * 60_000 }), {
    softCap: 4,
    hardCap: 4,
    graceMs: 0,
    underPressure: false,
  })
  // Explicit graceMs still enables hysteresis on top of explicit softCap.
  assert.deepEqual(assistantIdlePolicy(explicit, { graceMs: 15_000, idleMs: 25 * 60_000 }), {
    softCap: 4,
    hardCap: 6,
    graceMs: 15_000,
    underPressure: false,
  })

  // Live memory pressure on Linux/Windows tightens cap and drops grace to 0.
  let liveBytes = 10 * GiB
  const readAvailable = () => liveBytes
  assert.deepEqual(assistantIdlePolicy(auto20G, { liveMemory: true, readAvailable, platform: 'linux' }), {
    softCap: 13,
    hardCap: 16,
    graceMs: 60_000,
    underPressure: false,
  })
  // Moderate pressure (< 3 GiB floor on 20 GiB host, >= 1 GiB): tighten softCap and drop burst/grace.
  liveBytes = 2.5 * GiB
  assert.deepEqual(assistantIdlePolicy(auto20G, { liveMemory: true, readAvailable, platform: 'linux' }), {
    softCap: 1,
    hardCap: 1,
    graceMs: 0,
    underPressure: true,
  })
  // Severe pressure (< 1 GiB): shed all eligible idle workers immediately.
  liveBytes = 768 * 1024 * 1024
  assert.deepEqual(assistantIdlePolicy(auto20G, { liveMemory: true, readAvailable, platform: 'linux' }), {
    softCap: 0,
    hardCap: 0,
    graceMs: 0,
    underPressure: true,
  })
})

test('readAvailableMemoryBytes preserves 0 for exhausted Linux cgroup headroom so assistantIdlePolicy sheds idle workers', () => {
  const meminfo = (availKiB) => `MemTotal:       67108864 kB\nMemFree:        1048576 kB\nMemAvailable:   ${availKiB} kB\n`
  const fakeRead = (files) => (path) => {
    if (Object.hasOwn(files, path)) return files[path]
    throw Object.assign(new Error('ENOENT'), { code: 'ENOENT' })
  }

  // cgroup v2 at limit and over limit both report 0 remaining bytes, not NaN.
  const v2AtLimit = () => readAvailableMemoryBytes({
    platform: 'linux',
    readFileSync: fakeRead({
      '/proc/meminfo': meminfo(32 * 1024 * 1024),
      '/sys/fs/cgroup/memory.max': String(8 * GiB),
      '/sys/fs/cgroup/memory.current': String(8 * GiB),
    }),
    totalmem: () => 64 * GiB,
  })
  const v2OverLimit = () => readAvailableMemoryBytes({
    platform: 'linux',
    readFileSync: fakeRead({
      '/proc/meminfo': meminfo(32 * 1024 * 1024),
      '/sys/fs/cgroup/memory.max': String(8 * GiB),
      '/sys/fs/cgroup/memory.current': String(9 * GiB),
    }),
    totalmem: () => 64 * GiB,
  })
  // cgroup v1 at/over limit and MemAvailable: 0 kB also preserve 0.
  const v1AtLimit = () => readAvailableMemoryBytes({
    platform: 'linux',
    readFileSync: fakeRead({
      '/proc/meminfo': meminfo(32 * 1024 * 1024),
      '/sys/fs/cgroup/memory/memory.limit_in_bytes': String(8 * GiB),
      '/sys/fs/cgroup/memory/memory.usage_in_bytes': String(8 * GiB),
    }),
    totalmem: () => 64 * GiB,
  })
  const memAvailableZero = () => readAvailableMemoryBytes({
    platform: 'linux',
    readFileSync: fakeRead({ '/proc/meminfo': meminfo(0) }),
    totalmem: () => 64 * GiB,
  })

  assert.equal(v2AtLimit(), 0)
  assert.equal(v2OverLimit(), 0)
  assert.equal(v1AtLimit(), 0)
  assert.equal(memAvailableZero(), 0)

  // Unreadable /proc/meminfo, missing cgroup files, and unreadable totalmem still return NaN.
  assert.ok(Number.isNaN(readAvailableMemoryBytes({
    platform: 'linux',
    readFileSync: fakeRead({}),
    totalmem: () => { throw new Error('unreadable') },
  })))

  // Exhausted cgroup headroom engages severe-pressure shedding in assistantIdlePolicy.
  const auto8G = resolveAssistantAcpMaxIdle({ platform: 'linux', availableBytes: 8 * GiB, cores: 8 })
  for (const readExhausted of [v2AtLimit, v2OverLimit, v1AtLimit, memAvailableZero]) {
    assert.deepEqual(
      assistantIdlePolicy(auto8G, { liveMemory: true, readAvailable: readExhausted, platform: 'linux' }),
      { softCap: 0, hardCap: 0, graceMs: 0, underPressure: true },
    )
  }
})

test('cold-start gate defaults to 1s window and backs off up to 15x cooldown during sustained busy stretches', async () => {
  assert.equal(DEFAULT_COLD_START_GATE_MS, 1_000)
  let clock = 10_000
  const gate = createColdStartGate({ cooldownMs: 100, now: () => clock })
  const triggerTimeout = async () => {
    let polls = 0
    return gate.wait({
      busy: () => { if (++polls > 1) clock += 50; return 'external_native_working' },
      maxMs: 40,
      pollMs: 5,
    })
  }
  // 1st -> 100ms, 2nd -> 200ms, 3rd -> 400ms, 4th -> 800ms, 5th -> 1500ms (15x cap).
  for (const step of [100, 200, 400, 800]) {
    assert.equal(await triggerTimeout(), 'timeout')
    clock += step - 10
    assert.equal(await gate.wait({ busy: () => 'external_native_working', maxMs: 40, pollMs: 5 }), 'skipped_sustained')
    clock += 20
  }
  assert.equal(await triggerTimeout(), 'timeout')
  clock += 1_400
  assert.equal(await gate.wait({ busy: () => 'external_native_working', maxMs: 40, pollMs: 5 }), 'skipped_sustained')
  clock += 200
  assert.equal(await triggerTimeout(), 'timeout')
})
