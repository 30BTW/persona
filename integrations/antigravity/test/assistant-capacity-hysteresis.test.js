import assert from 'node:assert/strict'
import { mkdtempSync, mkdirSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import {
  assistantIdlePolicy,
  createColdStartGate,
  DEFAULT_COLD_START_GATE_MS,
  resolveAssistantAcpMaxIdle,
} from '../lib/start-gate.js'
import { createAgyRuntime } from './fast-timing.mjs'

const fake = fileURLToPath(new URL('./fake-acp-policy.mjs', import.meta.url))
const GiB = 1024 * 1024 * 1024

async function makeFixture(t, options = {}) {
  const home = mkdtempSync(join(tmpdir(), 'agy-cap-hyst-'))
  const binary = join(home, 'agy')
  const record = join(home, 'requests.jsonl')
  const logs = []
  mkdirSync(join(home, '.persona', 'assistant'), { recursive: true })
  writeFileSync(record, '')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${fake}' --record '${record}' "$@"\n`, { mode: 0o700 })
  const node = await startFakeNode(t, { features: ['assistant_pids', 'inbox_policy'] })
  const runtime = createAgyRuntime({
    home,
    agyBin: binary,
    personadBin: binary,
    socketPath: node.path,
    log: (line) => logs.push(String(line)),
    coldStartGateMs: 0,
    ...options,
  })
  t.after(async () => {
    await runtime.stop()
    rmSync(home, { recursive: true, force: true })
  })
  await runtime.start()
  await node.ready
  const pids = () => node.last('runtime.assistant_pids')?.pids ?? {}
  const start = async (params = {}) => (await node.peer.call('session.start', { cwd: home, assistant: true, ...params })).session.session_id
  const call = (method, session_id, params = {}) => node.peer.call(`session.${method}`, { session_id, ...params })
  return { node, home, runtime, logs, pids, start, call }
}

test('auto-sized assistant pool preserves recently-idle burst within grace window, enforces hardCap immediately, and reaps to softCap after grace', { timeout: 25_000 }, async (t) => {
  // Linux 3 GiB available -> softCap = 2, hardCap = 4. Keep grace wide enough (2000ms) for 4 sequential ACP spawns
  // under loaded CI runners while still reaping promptly once the grace window elapses.
  const { start, pids, logs } = await makeFixture(t, {
    platform: 'linux',
    availableMemoryBytes: 3 * GiB,
    cpuCores: 8,
    assistantAcpIdleMs: 60_000,
    assistantAcpCapacityGraceMs: 2_000,
  })

  const s1 = await start({ prompt: 'turn 1' })
  const s2 = await start({ prompt: 'turn 2' })
  const s3 = await start({ prompt: 'turn 3' })
  const s4 = await start({ prompt: 'turn 4' })
  await until('four assistant workers resident inside burst hardCap', () => [s1, s2, s3, s4].every((id) => pids()[id] > 0), 5_000)

  // Starting a 5th worker exceeds hardCap (4), so the oldest worker is retired immediately even inside the grace window.
  const s5 = await start({ prompt: 'turn 5' })
  await until('hardCap evicts oldest worker while preserving 4 workers', () => pids()[s5] > 0 && !pids()[s1], 5_000)

  // After the 2000ms grace window elapses, workers above softCap (2) are reaped down to the 2 most recent.
  await until('post-grace reap trims back to softCap=2', () => {
    const active = [s1, s2, s3, s4, s5].filter((id) => pids()[id] > 0)
    return active.length === 2 && pids()[s4] > 0 && pids()[s5] > 0
  }, 8_000)
  assert.ok(logs.some((line) => line.includes('agy acp exited') && line.includes('reason=capacity')))
})

test('capacity eviction preserves watched foreground sessions over unwatched and isolated inbox sessions', { timeout: 20_000 }, async (t) => {
  const { start, call, pids } = await makeFixture(t, {
    assistantAcpMaxIdle: 2,
    assistantAcpIdleMs: 60_000,
    assistantAcpCapacityGraceMs: 0,
  })

  // Start s1 first (oldest lastUsed) and mark it watched (tier 2), then s2 ordinary (tier 1), then s3 inbox (tier 0).
  const s1 = await start({ prompt: 'foreground chat' })
  await until('s1 worker resident', () => pids()[s1] > 0, 5_000)
  await call('watch', s1, { watch: true })
  await delay(40)

  const s2 = await start({ prompt: 'ordinary chat' })
  await until('s2 worker resident', () => pids()[s2] > 0, 5_000)
  await delay(40)

  const s3 = await start({
    origin: 'inbox',
    origin_token: 'inbox-tier-test-token',
    inbox_policy: { deny_read_paths: [], forbid_elicitation: true, force_command_ask: true },
  })
  // Even though s3 is the newest, tier 0 (inbox) is evicted before tier 1 (ordinary) and tier 2 (watched).
  await until('watched s1 and ordinary s2 survive over newer inbox s3', () => pids()[s1] > 0 && pids()[s2] > 0 && !pids()[s3], 5_000)

  // Starting another ordinary session s4 (tier 1, newer than s2) evicts ordinary s2 while sparing older watched s1.
  const s4 = await start({ prompt: 'newer ordinary chat' })
  await until('watched s1 survives over older ordinary s2 when newer ordinary s4 arrives', () => pids()[s1] > 0 && pids()[s4] > 0 && !pids()[s2], 5_000)
  assert.ok(pids()[s1] > 0)
})

test('live low-memory pressure immediately sheds idle auto-sized workers to prevent OOM', { timeout: 20_000 }, async (t) => {
  let liveMem = 12 * GiB
  const { start, pids } = await makeFixture(t, {
    platform: 'linux',
    readAvailableMemoryBytes: () => liveMem,
    cpuCores: 8,
    assistantAcpIdleMs: 60_000,
    assistantAcpCapacityGraceMs: 300,
  })

  const s1 = await start({ prompt: 'w1' })
  const s2 = await start({ prompt: 'w2' })
  const s3 = await start({ prompt: 'w3' })
  await until('three idle workers resident while memory is plentiful', () => [s1, s2, s3].every((id) => pids()[id] > 0), 5_000)

  // Simulate host memory dropping below the 1 GiB safety floor.
  liveMem = 768 * 1024 * 1024
  await until('all idle workers shed under severe memory pressure', () => [s1, s2, s3].every((id) => !pids()[id]), 5_000)
})

test('idle-expired assistant workers above softCap are retired with reason=idle rather than reason=capacity', { timeout: 20_000 }, async (t) => {
  const { start, pids, logs } = await makeFixture(t, {
    assistantAcpMaxIdle: 1,
    assistantAcpIdleMs: 250,
    assistantAcpCapacityGraceMs: 600,
  })

  const s1 = await start({ prompt: 'expiring 1' })
  const s2 = await start({ prompt: 'expiring 2' })
  await until('both workers retired after idle expiry', () => !pids()[s1] && !pids()[s2], 5_000)
  await until('exit logs record reason=idle for both expired workers', () =>
    logs.filter((line) => line.includes('agy acp exited') && line.includes('reason=idle')).length >= 2, 5_000)
  assert.equal(logs.some((line) => line.includes('agy acp exited') && line.includes('reason=capacity')), false)
})

test('deterministic 14-session workload simulation compares before vs after capacity evictions and cold-start gate stall', async (t) => {
  // Deterministic PRNG (Mulberry32) so benchmark comparisons are reproducible across runs.
  const makeRng = (seed) => {
    let state = seed >>> 0
    return () => {
      state = (state + 0x6d2b79f5) >>> 0
      let t = Math.imul(state ^ (state >>> 15), 1 | state)
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296
    }
  }

  // Generate 800 sends across 14 active Assistant sessions (2 foreground watched, 10 ordinary, 2 inbox) over ~12h,
  // matching the observed production working-set profile (14 sessions active within 25m, sustained external work).
  const rng = makeRng(0x50090)
  const sessions = Array.from({ length: 14 }, (_, i) => ({
    id: `s${i}`,
    tier: i < 2 ? 2 : i >= 12 ? 0 : 1,
  }))
  const events = []
  let now = 0
  for (let i = 0; i < 800; i++) {
    // Bursty inter-arrival: 30% tight bursts (5-25s), 70% steady traffic (25-95s).
    now += rng() < 0.3 ? Math.round(5_000 + rng() * 20_000) : Math.round(25_000 + rng() * 70_000)
    // Weighted session selection: 2 hot watched sessions + 12 rotating background/ordinary sessions.
    const r = rng()
    const idx = r < 0.25 ? (r < 0.125 ? 0 : 1) : 2 + Math.floor(((r - 0.25) / 0.75) * 12)
    // Sustained external native work active during 55% of 40-minute blocks.
    const externalBusy = (Math.floor(now / (40 * 60_000)) % 2) === 0
    events.push({ at: now, session: sessions[idx], externalBusy })
  }

  async function simulate({ config, graceMs, idleMs, gateMs, maxCooldownMs }) {
    const residents = new Map() // id -> { tier, lastUsed }
    let clock = 0
    const gate = createColdStartGate({ cooldownMs: 60_000, maxCooldownMs, now: () => clock })
    let capacityEvictions = 0
    let idleEvictions = 0
    let coldStarts = 0
    let gateTimeouts = 0
    let gateStallTotalMs = 0
    const processDelays = []

    const reap = (ts) => {
      const policy = assistantIdlePolicy(config, { graceMs, idleMs, platform: 'linux' })
      const ordered = [...residents.entries()].sort((a, b) => b[1].tier - a[1].tier || b[1].lastUsed - a[1].lastUsed)
      let idleCount = 0
      for (const [id, rec] of ordered) {
        if (idleMs > 0 && ts - rec.lastUsed >= idleMs) {
          residents.delete(id)
          idleEvictions++
          continue
        }
        const nextIdle = idleCount + 1
        if (nextIdle > policy.hardCap || (nextIdle > policy.softCap && (policy.graceMs <= 0 || ts - rec.lastUsed >= policy.graceMs))) {
          residents.delete(id)
          capacityEvictions++
        } else {
          idleCount = nextIdle
        }
      }
    }

    let lastReap = 0
    for (const ev of events) {
      // Advance 5s reaper ticks up to the next event.
      for (let tick = lastReap + 5_000; tick <= ev.at; tick += 5_000) reap(tick)
      lastReap = ev.at
      clock = ev.at
      const hit = residents.has(ev.session.id)
      let stallMs = 0
      if (!hit) {
        coldStarts++
        if (ev.externalBusy) {
          // Simulate coldStartGate wait with virtual clock advancing on timeout.
          const before = clock
          let polls = 0
          const outcome = await gate.wait({
            busy: () => {
              if (++polls > 1) clock += gateMs
              return 'external_native_working'
            },
            maxMs: gateMs,
            pollMs: 1,
          })
          if (outcome === 'timeout') {
            gateTimeouts++
            stallMs = clock - before
            gateStallTotalMs += stallMs
          }
        } else {
          await gate.wait({ busy: () => false, maxMs: gateMs, pollMs: 1 })
        }
        processDelays.push(300 + stallMs)
      } else {
        processDelays.push(5)
      }
      residents.set(ev.session.id, { tier: ev.session.tier, lastUsed: clock })
    }
    processDelays.sort((a, b) => a - b)
    const p95 = processDelays[Math.floor(processDelays.length * 0.95)]
    return { capacityEvictions, idleEvictions, coldStarts, gateTimeouts, gateStallTotalMs, p95 }
  }

  const before = await simulate({
    config: resolveAssistantAcpMaxIdle({ option: 4 }),
    graceMs: 0,
    idleMs: 25 * 60_000,
    gateMs: 3_000,
    maxCooldownMs: 240_000,
  })
  const after = await simulate({
    config: resolveAssistantAcpMaxIdle({ platform: 'linux', availableBytes: 20 * GiB, cores: 32 }),
    graceMs: undefined,
    idleMs: 25 * 60_000,
    gateMs: DEFAULT_COLD_START_GATE_MS,
    maxCooldownMs: undefined,
  })

  t.diagnostic(`simulation before=${JSON.stringify(before)} after=${JSON.stringify(after)}`)
  assert.ok(before.capacityEvictions >= 200, `baseline should reproduce capacity storm, got ${before.capacityEvictions}`)
  assert.ok(after.capacityEvictions < before.capacityEvictions * 0.1, `optimized pool should slash capacity evictions >90%: ${after.capacityEvictions} vs ${before.capacityEvictions}`)
  assert.ok(after.coldStarts < before.coldStarts * 0.25, `coldStarts ${after.coldStarts} vs ${before.coldStarts}`)
  assert.ok(after.gateStallTotalMs < before.gateStallTotalMs * 0.25, `gateStallTotalMs ${after.gateStallTotalMs} vs ${before.gateStallTotalMs}`)
  assert.ok(after.p95 <= 500 && after.p95 < before.p95, `p95 process delay ${after.p95}ms vs ${before.p95}ms`)

  // Verify low-memory hosts remain strictly bounded and never overcommit.
  assert.equal(resolveAssistantAcpMaxIdle({ platform: 'linux', availableBytes: 4 * GiB, cores: 4 }).limit, 2)
  assert.equal(resolveAssistantAcpMaxIdle({ platform: 'linux', availableBytes: 8 * GiB, cores: 8 }).limit, 5)
  assert.equal(resolveAssistantAcpMaxIdle({ platform: 'darwin', availableBytes: 16 * GiB, cores: 10 }).limit, 5)
})
