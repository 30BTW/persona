import assert from 'node:assert/strict'
import { EventEmitter } from 'node:events'
import { mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { Peer } from '../../runtime-sdk/index.js'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { parseConfig } from '../lib/config.js'
import { createManagedAgentsRuntime } from '../lib/runtime.js'
import { startFakeMA } from '../testing/fake-ma.mjs'

function deferred() {
  let resolve
  let reject
  const promise = new Promise((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

function mulberry32(seed) {
  let a = seed >>> 0
  return () => {
    a = (a + 0x6d2b79f5) >>> 0
    let t = Math.imul(a ^ (a >>> 15), 1 | a)
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
}

async function flushMicrotasks(turns = 12) {
  for (let i = 0; i < turns; i++) await Promise.resolve()
}

function trackIntervals(t) {
  const active = new Set()
  const realSetInterval = globalThis.setInterval
  const realClearInterval = globalThis.clearInterval
  globalThis.setInterval = (fn, ms, ...args) => {
    const handle = realSetInterval(fn, ms, ...args)
    active.add(handle)
    return handle
  }
  globalThis.clearInterval = (handle) => {
    active.delete(handle)
    return realClearInterval(handle)
  }
  t.after(() => {
    for (const h of active) realClearInterval(h)
    active.clear()
    globalThis.setInterval = realSetInterval
    globalThis.clearInterval = realClearInterval
  })
  return { active }
}

/** In-memory duplex socket + Peer harness for deterministic, zero-socket seeded interleaving tests. */
function createMemoryNode() {
  const events = []
  let peer
  let hellos = 0

  function makeEndpoint() {
    const sock = new EventEmitter()
    sock.destroyed = false
    sock.setEncoding = () => {}
    sock.destroy = () => {
      if (sock.destroyed) return
      sock.destroyed = true
      queueMicrotask(() => sock.emit('close'))
      if (sock._peer && !sock._peer.destroyed) {
        sock._peer.destroyed = true
        queueMicrotask(() => sock._peer.emit('close'))
      }
    }
    sock.write = (chunk) => {
      if (sock.destroyed || sock._peer?.destroyed) return false
      const text = String(chunk)
      queueMicrotask(() => {
        if (!sock._peer.destroyed) sock._peer.emit('data', text)
      })
      return true
    }
    return sock
  }

  function connect() {
    const client = makeEndpoint()
    const server = makeEndpoint()
    client._peer = server
    server._peer = client
    const p = new Peer(server, {
      prefix: 'm',
      onRequest: async (method) => {
        if (method === 'runtime.hello') {
          hellos++
          peer = p
          return { protocol: 1, node_version: 'mem', hub: true, features: ['prefer_running'] }
        }
        return { ok: true }
      },
      onEvent: (event, params) => {
        events.push({ event, params })
      },
    })
    server.on('close', () => {
      if (peer === p) peer = undefined
    })
    queueMicrotask(() => {
      if (!client.destroyed) client.emit('connect')
    })
    return client
  }

  return {
    connect,
    events,
    get peer() { return peer && !peer.closed ? peer : undefined },
    get hellos() { return hellos },
    deltas: () => events.filter((e) => e.event === 'session.delta').map((e) => e.params),
  }
}

function jsonResponse(body, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

function profileConfig(baseUrl, { rev = 'v1', stream = false, pollSeconds = 60, extraProfiles = [] } = {}) {
  return parseConfig({
    profiles: [
      {
        id: 'cloud',
        mode: 'self',
        base_url: baseUrl,
        api_key: 'env:MA_KEY',
        headers: { 'X-Cfg-Ver': rev },
        poll_seconds: pollSeconds,
        stream,
      },
      ...extraProfiles,
    ],
  })
}

test('stop() -> start() and concurrent start() fence stale startups, preserve startupReconcile, and never duplicate timers', async (t) => {
  const ma = await startFakeMA()
  t.after(() => ma.close())
  const s = ma.create({ title: 'Warm session' })
  ma.emit(s.id, { type: 'user.message', content: [{ type: 'text', text: 'hi' }] })
  ma.emit(s.id, { type: 'session.status_running' })

  const intervals = trackIntervals(t)
  const mem = createMemoryNode()
  const dir = await mkdtemp(join(tmpdir(), 'ma-epoch-start-'))
  t.after(() => rm(dir, { recursive: true, force: true }))
  const statePath = join(dir, 'state.json')

  const stateReads = []
  const listCalls = []
  const eventCalls = []

  const rt = createManagedAgentsRuntime({
    config: profileConfig(ma.url, { rev: 'v1', stream: false, pollSeconds: 60 }),
    statePath,
    env: { MA_KEY: ma.key },
    pollScale: 1,
    readFile: () => {
      const d = deferred()
      stateReads.push(d)
      return d.promise
    },
    fetch: async (url, init) => {
      const u = String(url)
      if (u.includes('/events')) {
        const d = deferred()
        eventCalls.push({ d, url, init })
        await d.promise
        return fetch(url, init)
      }
      if (u.includes('/sessions') && !u.includes('/sessions/')) {
        const d = deferred()
        listCalls.push({ d, url, init })
        await d.promise
        return fetch(url, init)
      }
      return fetch(url, init)
    },
    runtimeOptions: { socketPath: '/nonexistent-mem.sock', connect: mem.connect, refreshMs: 0, retryMs: 60_000, pushDelayMs: 5 },
  })
  t.after(() => rt.stop())

  // Case 1: start #1 enters startupReconcile (blocked on refreshList), then stop() -> start #2 also enters startupReconcile.
  const start1 = rt.start()
  await flushMicrotasks()
  assert.equal(stateReads.length, 1)
  stateReads[0].resolve(JSON.stringify({ started: [] }))
  await until('start #1 issued listSessions', () => listCalls.length === 1, 2000)

  await rt.stop()
  const start2 = rt.start()
  await flushMicrotasks()
  assert.equal(stateReads.length, 2)
  stateReads[1].resolve(JSON.stringify({ started: [] }))
  await until('start #2 issued listSessions', () => listCalls.length === 2, 2000)

  // Spy on start #2's runtime.sessionsChanged while start #2 is inside startupReconcile.
  let sessionsChangedCalls = 0
  const origSessionsChanged = rt.runtime.sessionsChanged
  rt.runtime.sessionsChanged = (delay) => {
    sessionsChangedCalls++
    return origSessionsChanged(delay)
  }

  // Let start #2 finish refreshList and block in poll's listEvents so startupReconcile stays true.
  listCalls[1].d.resolve()
  await until('start #2 entered poll listEvents', () => eventCalls.length === 1, 2000)
  assert.equal(sessionsChangedCalls, 0, 'refreshList during start #2 startupReconcile must not push early')

  // Now complete stale start #1's listSessions: its finally MUST NOT clear start #2's startupReconcile,
  // and start #1 must exit without arming timers or starting an old runtime.
  listCalls[0].d.resolve()
  await start1
  await flushMicrotasks()
  assert.equal(intervals.active.size, 0, 'stale start #1 must not arm timers')

  // Prove startupReconcile is still true for start #2: completing start #2's syncNow inside poll must still be suppressed.
  eventCalls[0].d.resolve()
  await start2
  assert.equal(sessionsChangedCalls, 0, 'stale start #1 finally must not clear start #2 startupReconcile prematurely')
  // Inline config creates 1 refreshList loop timer + 1 profile poll timer = 2 intervals.
  assert.equal(intervals.active.size, 2, 'active start #2 must hold exactly one loop timer set')

  // Case 2: concurrent start #3 + start #4 without an intervening stop() cleans up prior timers and fences start #3.
  const start3 = rt.start()
  await flushMicrotasks()
  assert.equal(intervals.active.size, 0, 're-entering start() must clear existing timers immediately')
  const start4 = rt.start()
  await flushMicrotasks()

  // Complete start #4 first, then complete stale start #3's state read.
  const read3 = stateReads[2]
  const read4 = stateReads[3]
  read4.resolve(JSON.stringify({ started: [] }))
  await until('start #4 listSessions', () => listCalls.length === 3, 2000)
  listCalls[2].d.resolve()
  await until('start #4 listEvents', () => eventCalls.length === 2, 2000)
  eventCalls[1].d.resolve()
  await start4
  assert.equal(intervals.active.size, 2, 'start #4 must have exactly one timer set')

  read3.resolve(JSON.stringify({ started: [{ profile: 'cloud', id: 'stale-state' }] }))
  await start3
  await flushMicrotasks()
  assert.equal(intervals.active.size, 2, 'stale start #3 finishing later must not duplicate timers')
  assert.equal(listCalls.length, 3, 'stale start #3 must not issue remote requests after epoch change')
})

test('overlapping reloadConfig() serializes single-flight with coalesced trailing rerun and fences across stop() -> start()', async (t) => {
  const ma = await startFakeMA()
  t.after(() => ma.close())
  const mem = createMemoryNode()
  const dir = await mkdtemp(join(tmpdir(), 'ma-epoch-reload-'))
  t.after(() => rm(dir, { recursive: true, force: true }))
  const configPath = join(dir, 'managed-agents.json')
  const statePath = join(dir, 'state.json')

  let diskVer = 0
  const loadGates = []
  let loadCalls = 0

  const rt = createManagedAgentsRuntime({
    configPath,
    statePath,
    env: { MA_KEY: ma.key },
    pollScale: 1,
    stat: async () => ({ ino: 1n, mtimeNs: BigInt(diskVer), size: BigInt(100 + diskVer) }),
    loadConfig: async () => {
      loadCalls++
      const snapVer = diskVer
      const gate = deferred()
      loadGates.push({ snapVer, gate })
      await gate.promise
      return profileConfig(ma.url, { rev: `v${snapVer}`, stream: false })
    },
    runtimeOptions: { socketPath: '/nonexistent-mem.sock', connect: mem.connect, refreshMs: 0, retryMs: 60_000, pushDelayMs: 5 },
  })
  t.after(() => rt.stop())

  // Initial start loads v0.
  const starting = rt.start()
  await until('initial loadConfig called', () => loadGates.length === 1, 2000)
  loadGates[0].gate.resolve()
  await starting
  assert.equal(rt.profiles.get('cloud')?.profile.headers['X-Cfg-Ver'], 'v0')

  // Part A: overlapping reloads within the same epoch coalesce into single-flight + 1 trailing rerun.
  diskVer = 1
  const r1 = rt.reload()
  await until('v1 loadConfig in flight', () => loadGates.length === 2, 2000)

  diskVer = 2
  const r2 = rt.reload()
  diskVer = 3
  const r3 = rt.reload()
  await flushMicrotasks()
  assert.equal(loadCalls, 2, 'concurrent reloadConfig calls must stay single-flight while v1 is loading')

  // Release v1; trailing rerun should coalesce r2 + r3 into one load reading v3.
  loadGates[1].gate.resolve()
  await r1
  await until('coalesced trailing rerun started', () => loadGates.length === 3, 2000)
  assert.equal(loadGates[2].snapVer, 3, 'trailing rerun must observe the latest config v3')
  loadGates[2].gate.resolve()
  await Promise.all([r2, r3])
  assert.equal(loadCalls, 3, 'r2 and r3 must coalesce into a single trailing rerun')
  assert.equal(rt.profiles.get('cloud')?.profile.headers['X-Cfg-Ver'], 'v3', 'config must settle on v3 without rolling back to v1')

  // Part B: reloadConfig started before stop() -> start() must neither block nor roll back the restarted instance.
  diskVer = 4
  const staleReload = rt.reload()
  await until('pre-stop v4 loadConfig in flight', () => loadGates.length === 4, 2000)
  assert.equal(loadGates[3].snapVer, 4)

  await rt.stop()
  diskVer = 5
  const restartPromise = rt.start()
  await until('post-restart v5 loadConfig started without blocking on stale v4', () => loadGates.length === 5, 2000)
  assert.equal(loadGates[4].snapVer, 5)
  loadGates[4].gate.resolve()
  await restartPromise
  assert.equal(rt.profiles.get('cloud')?.profile.headers['X-Cfg-Ver'], 'v5')
  const liveRuntime = rt.runtime

  // Now resolve the pre-stop v4 loadConfig: it must be completely fenced off.
  loadGates[3].gate.resolve()
  await staleReload
  await flushMicrotasks()
  assert.equal(rt.profiles.get('cloud')?.profile.headers['X-Cfg-Ver'], 'v5', 'stale pre-restart reloadConfig must not roll back v5 to v4')
  assert.equal(rt.runtime, liveRuntime, 'stale pre-restart reloadConfig must not replace the new runtime')
})

test('stale refreshList, historyProfileCatalog/listHistory, and queued syncSessions callbacks are fenced across restart on reused profile objects', async (t) => {
  const node = await startFakeNode(t, { strict: true })
  const dir = await mkdtemp(join(tmpdir(), 'ma-epoch-sync-'))
  t.after(() => rm(dir, { recursive: true, force: true }))
  const baseUrl = 'http://127.0.0.1:19999'

  let listGen = 1
  const listGates = []
  const eventGates = []
  const eventUrls = []
  let holdLists = false
  let holdEvents = false
  const sessionTime = new Date(Date.now() - 60_000).toISOString()

  const customFetch = async (url) => {
    const u = String(url)
    if (u.includes('/events')) {
      eventUrls.push(u)
      if (holdEvents) {
        const d = deferred()
        eventGates.push({ url: u, d })
        return d.promise
      }
      return jsonResponse({ data: [] })
    }
    if (u.includes('/sessions')) {
      const snapGen = listGen
      if (holdLists) {
        const d = deferred()
        listGates.push({ snapGen, url: u, d })
        return d.promise
      }
      return jsonResponse({
        data: [
          { id: `s-${snapGen}-a`, title: `Gen ${snapGen} A`, status: 'running', updated_at: sessionTime },
          { id: `s-${snapGen}-b`, title: `Gen ${snapGen} B`, status: 'running', updated_at: sessionTime },
        ],
        has_more: false,
      })
    }
    return jsonResponse({}, 404)
  }

  const config = profileConfig(baseUrl, { rev: 'same', stream: false, pollSeconds: 60 })
  const rt = createManagedAgentsRuntime({
    config,
    statePath: join(dir, 'state.json'),
    env: { MA_KEY: 'test-key' },
    fetch: customFetch,
    syncConcurrency: 1,
    pollScale: 1,
    runtimeOptions: { socketPath: node.path, refreshMs: 0, retryMs: 50, pushDelayMs: 5 },
  })
  t.after(() => rt.stop())

  await rt.start()
  await node.ready
  const reusedPr = rt.profiles.get('cloud')
  assert.ok(reusedPr)

  // Hold epoch-1 refreshList, listHistory (historyProfileCatalog), and bounded syncSessions (1 active + 1 queued).
  const since = new Date(Date.now() - 86_400_000).toISOString()
  holdLists = true
  holdEvents = true
  const staleRefresh = rt.refresh()
  const staleHistory = node.peer.call('sessions.history', { since, limit: 20 }).catch(() => {})
  const stalePoll = rt.poll()

  await until('stale refresh, history, and first sync are in flight', () => listGates.length === 2 && eventGates.length === 1, 2000)
  const queuedBeforeRestart = eventUrls.length

  // Restart with the exact same profile config so applyConfig reuses the same pr object.
  listGen = 2
  holdLists = false
  holdEvents = false
  await rt.stop()
  await rt.start()
  await until('restarted runtime connected', () => node.hellos >= 2, 2000)
  assert.equal(rt.profiles.get('cloud'), reusedPr, 'same profile config must reuse the pr object to exercise the bug class')
  assert.deepEqual([...reusedPr.rows.keys()].sort(), ['s-2-a', 's-2-b'])

  const eventCountAfterRestart = eventUrls.length

  // Release epoch-1's stale listSessions (refreshList) and listAllSessions (historyProfileCatalog).
  for (const g of listGates) {
    g.d.resolve(jsonResponse({
      data: [{ id: 's-1-stale', title: 'Stale Gen 1', status: 'running', updated_at: sessionTime }],
      has_more: false,
    }))
  }
  await staleRefresh
  await staleHistory

  assert.deepEqual(
    [...reusedPr.rows.keys()].sort(),
    ['s-2-a', 's-2-b'],
    'stale refreshList must not overwrite reused pr.rows with pre-restart snapshot',
  )

  // Confirm historyCatalogs was not poisoned by the stale historyProfileCatalog.
  const freshHistory = await node.peer.call('sessions.history', { since, limit: 20 })
  const freshIds = (freshHistory.rows ?? []).map((r) => r.session_id).sort()
  assert.deepEqual(freshIds, ['cloud.s-2-a', 'cloud.s-2-b'], 'stale historyProfileCatalog must not poison historyCatalogs cache')

  // Release epoch-1's first in-flight sync with 404: it must not drop any session in epoch-2,
  // and the queued second sync callback from epoch-1 must be skipped without issuing a new /events request.
  eventGates[0].d.resolve(jsonResponse({ error: { message: 'missing' } }, 404))
  await stalePoll
  await flushMicrotasks()
  assert.equal(
    eventUrls.length,
    eventCountAfterRestart,
    `queued epoch-1 syncSessions callback must not issue /events after restart (before=${queuedBeforeRestart})`,
  )
  assert.equal(rt.sessions.has('cloud.s-2-a'), true, 'epoch-2 sessions must remain intact')
})

test('openStream fences onFrame and catch paths after stream abort, replacement, or epoch change', async (t) => {
  const ma = await startFakeMA()
  t.after(() => ma.close())
  const s = ma.create({ title: 'Stream fence' })
  ma.emit(s.id, { type: 'session.status_running' })
  const node = await startFakeNode(t, { strict: true })
  const dir = await mkdtemp(join(tmpdir(), 'ma-epoch-stream-'))
  t.after(() => rm(dir, { recursive: true, force: true }))
  const configPath = join(dir, 'managed-agents.json')

  const writeCfg = (rev) => writeFile(configPath, JSON.stringify({
    profiles: [{ id: 'cloud', mode: 'self', base_url: ma.url, api_key: 'env:MA_KEY', headers: { 'X-Rev': rev }, poll_seconds: 60, stream: true }],
  }), { mode: 0o600 })
  await writeCfg('v1')

  const logs = []
  const streamFetches = []
  const customFetch = async (url, init) => {
    if (String(url).includes('/events/stream')) {
      const gate = deferred()
      streamFetches.push({ headers: init?.headers, signal: init?.signal, gate })
      return gate.promise
    }
    return fetch(url, init)
  }

  const rt = createManagedAgentsRuntime({
    configPath,
    statePath: join(dir, 'state.json'),
    env: { MA_KEY: ma.key },
    fetch: customFetch,
    log: (m) => logs.push(m),
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, refreshMs: 0, retryMs: 50, pushDelayMs: 5 },
  })
  t.after(() => rt.stop())
  await rt.start()
  await node.ready

  const sid = `cloud.${s.id}`
  await until('session listed', () => node.last('runtime.sessions')?.sessions?.some((r) => r.session_id === sid), 2000)
  await node.peer.call('session.watch', { session_id: sid, since_seq: 0 })
  await until('first stream fetch pending', () => streamFetches.length === 1, 2000)

  // Replace the stream via config reload while stream #1's fetch is still pending.
  await writeCfg('v2')
  await rt.reload()
  await until('replacement stream fetch pending', () => streamFetches.length === 2, 2000)
  assert.equal(streamFetches[0].signal.aborted, true)

  // Resolve the replaced stream #1 with HTTP 404 (client.js throws ApiError into openStream's catch).
  // The catch fence must drop it without logging a false "no event stream (404)" warning or disturbing stream #2.
  streamFetches[0].gate.resolve(new Response('not found', { status: 404 }))
  await flushMicrotasks()
  assert.equal(logs.some((m) => m.includes('no event stream') || m.includes('stream: 404')), false, 'replaced stream 404 must not log or disable streaming')
  assert.equal(streamFetches.length, 2, 'replaced stream error must not trigger extra reconnects')

  // Open stream #2 with a controllable SSE body and verify onFrame fence when s.stream is superseded without aborting.
  let push2
  const body2 = new ReadableStream({
    start(controller) {
      push2 = (obj) => controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(obj)}\n\n`))
      streamFetches[1].signal?.addEventListener('abort', () => { try { controller.close() } catch {} }, { once: true })
    },
  })
  streamFetches[1].gate.resolve(new Response(body2, { status: 200, headers: { 'Content-Type': 'text/event-stream' } }))
  await until('stream #2 controller ready', () => typeof push2 === 'function', 2000)

  push2({ type: 'event_delta', event_id: 'ev-live-1', delta: { text: 'Live text' } })
  await until('live delta delivered', () => node.all('session.delta').some((d) => d.session_id === sid && d.text === 'Live text'), 2000)

  // Simulate stream #2 becoming superseded (s.stream !== ctl) while its transport still delivers a buffered frame.
  const sess = rt.sessions.get(sid)
  const fakeReplacement = new AbortController()
  sess.stream = fakeReplacement
  sess.deltas.clear()
  const reqCountBefore = ma.requests.length

  push2({ type: 'event_delta', event_id: 'ev-stale-delta', delta: { text: 'GHOST-DELTA' } })
  push2({ type: 'agent.message', id: 'ev-stale-msg' })
  await new Promise((r) => setTimeout(r, 40))

  assert.equal(sess.deltas.has('ev-stale-delta'), false, 'superseded stream onFrame must not write to s.deltas')
  assert.equal(node.all('session.delta').some((d) => d.text?.includes('GHOST-DELTA')), false, 'superseded stream onFrame must not publish live delta')
  assert.equal(ma.requests.length, reqCountBefore, 'superseded stream onFrame must not trigger sync()')
  assert.equal(sess.stream, fakeReplacement, 'superseded stream must not clear replacement ctl')

  // Clean up fake replacement and test cross-epoch catch fence (stop() -> start() while stream #3 returns 500).
  sess.stream = undefined
  await writeCfg('v3')
  await rt.reload()
  await until('stream #3 fetch pending', () => streamFetches.length === 3, 2000)
  await rt.stop()
  await rt.start()
  streamFetches[2].gate.resolve(new Response('boom', { status: 500 }))
  await flushMicrotasks()
  assert.equal(logs.some((m) => m.includes('stream: 500')), false, 'cross-epoch aborted stream 500 must not log streamerr')
})

test('bounded seeded interleaving model: 120 deterministic seeds preserve lifecycle epoch, single-flight reload, timer, and stream invariants', async (t) => {
  const intervals = trackIntervals(t)
  const dir = await mkdtemp(join(tmpdir(), 'ma-seeded-fsm-'))
  t.after(() => rm(dir, { recursive: true, force: true }))

  // Anti-vacuity coverage counters across all seeds (REVIEW.md:56-61).
  const coverage = {
    staleStartAborted: 0,
    staleStartDuringNewReconcile: 0,
    overlappingReloadCoalesced: 0,
    staleReloadDropped: 0,
    staleRefreshDropped: 0,
    staleHistoryDropped: 0,
    staleQueuedSyncSkipped: 0,
    staleStreamIgnored: 0,
  }

  const SEEDS = 120
  const STEPS_PER_SEED = 40
  const baseUrl = 'http://127.0.0.1:19876'

  for (let seed = 1; seed <= SEEDS; seed++) {
    const rng = mulberry32(seed * 2654435761 + 17)
    const mem = createMemoryNode()
    const logs = []
    const configPath = join(dir, `cfg-${seed}.json`)
    const statePath = join(dir, `state-${seed}.json`)

    let modelEpoch = 0
    let modelStopped = false
    let draining = false
    let postStopControlCalls = 0
    let diskVer = 1
    let maxAppliedVer = 0
    let listGen = 1
    let activeStartEpoch = 0
    let stateLoadedEpoch = 0
    let inStartupReconcileEpoch = 0
    let reconcileSessionsChanged = 0

    const pendingState = []
    const pendingStats = []
    const pendingLoads = []
    const pendingLists = []
    const pendingSyncs = []
    const pendingStreams = []
    const inFlightStarts = []
    const inFlightReloads = []
    const inFlightOthers = []
    const activeLoadsByEpoch = new Map()
    const historySince = new Date(Date.now() - 86_400_000).toISOString()
    const pinnedUpdatedAt = new Date(Date.now() - 60_000).toISOString()

    const rt = createManagedAgentsRuntime({
      configPath,
      statePath,
      env: { MA_KEY: `key-${seed}` },
      log: (m) => logs.push(m),
      syncConcurrency: 1,
      pollScale: 1,
      readFile: () => {
        if (draining) { postStopControlCalls++; return Promise.resolve(JSON.stringify({ started: [] })) }
        const d = deferred()
        pendingState.push({ d, epoch: modelEpoch })
        return d.promise
      },
      stat: () => {
        if (draining) { postStopControlCalls++; return Promise.resolve({ ino: 1n, mtimeNs: BigInt(diskVer), size: BigInt(100 + diskVer) }) }
        const d = deferred()
        pendingStats.push({ d, epoch: modelEpoch, ver: diskVer })
        return d.promise
      },
      loadConfig: () => {
        if (draining) { postStopControlCalls++; return Promise.resolve(profileConfig(baseUrl, { rev: `v${diskVer}`, stream: false })) }
        const ep = modelEpoch
        const cur = (activeLoadsByEpoch.get(ep) ?? 0) + 1
        activeLoadsByEpoch.set(ep, cur)
        assert.equal(cur, 1, `seed=${seed}: reloadConfig violated single-flight within epoch ${ep} (concurrent=${cur})`)
        const d = deferred()
        const entry = { d, epoch: ep, ver: diskVer }
        pendingLoads.push(entry)
        return d.promise.finally(() => {
          activeLoadsByEpoch.set(ep, (activeLoadsByEpoch.get(ep) ?? 1) - 1)
        })
      },
      fetch: (url, init) => {
        // A request that already entered client.headers() before stop() may reach fetch() one microtask later;
        // resolve it immediately during drain so Promise.allSettled finishes and the epoch fence discards its body.
        if (draining) return Promise.resolve(jsonResponse({ data: [], has_more: false }))
        const u = String(url)
        if (u.includes('/events/stream')) {
          const d = deferred()
          pendingStreams.push({ d, epoch: modelEpoch, signal: init?.signal, opened: false, push: null, closed: false, id: pendingStreams.length + 1 })
          return d.promise
        }
        if (u.includes('/events')) {
          const d = deferred()
          pendingSyncs.push({ d, epoch: modelEpoch, url: u })
          return d.promise
        }
        if (u.includes('/sessions')) {
          const d = deferred()
          const isHistory = u.includes('limit=100')
          pendingLists.push({ d, epoch: modelEpoch, gen: listGen, isHistory })
          return d.promise
        }
        return Promise.resolve(jsonResponse({}, 404))
      },
      runtimeOptions: { socketPath: '/nonexistent-mem.sock', connect: mem.connect, refreshMs: 0, retryMs: 60_000, pushDelayMs: 5 },
    })

    const attachSessionsChangedSpy = () => {
      const target = rt.runtime
      if (!target || target._spied) return
      const orig = target.sessionsChanged
      target._spied = true
      target.sessionsChanged = (delay) => {
        if (inStartupReconcileEpoch === modelEpoch && !modelStopped) reconcileSessionsChanged++
        return orig(delay)
      }
    }

    const syncReconcileWindow = () => {
      attachSessionsChangedSpy()
      if (
        !modelStopped &&
        activeStartEpoch === modelEpoch &&
        stateLoadedEpoch === modelEpoch &&
        inStartupReconcileEpoch !== modelEpoch &&
        !pendingState.some((x) => x.epoch === modelEpoch) &&
        !pendingStats.some((x) => x.epoch === modelEpoch) &&
        !pendingLoads.some((x) => x.epoch === modelEpoch) &&
        pendingLists.some((x) => x.epoch === modelEpoch && !x.isHistory)
      ) {
        inStartupReconcileEpoch = modelEpoch
        reconcileSessionsChanged = 0
      }
    }

    const appliedVersion = () => {
      const raw = rt.profiles.get('cloud')?.profile?.headers?.['X-Cfg-Ver']
      return raw ? Number(raw.slice(1)) : 0
    }

    const assertStepInvariants = (where) => {
      const curVer = appliedVersion()
      assert.ok(
        curVer >= maxAppliedVer,
        `seed=${seed} (${where}): config rolled back from v${maxAppliedVer} to v${curVer}`,
      )
      maxAppliedVer = curVer

      if (modelStopped) {
        assert.equal(intervals.active.size, 0, `seed=${seed} (${where}): stopped runtime must hold 0 intervals`)
      } else {
        const maxAllowed = 2 + rt.profiles.size
        assert.ok(
          intervals.active.size <= maxAllowed,
          `seed=${seed} (${where}): duplicate intervals detected (${intervals.active.size} > ${maxAllowed})`,
        )
      }
      assert.equal(
        reconcileSessionsChanged,
        0,
        `seed=${seed} (${where}): sessionsChanged fired while active start() was still inside startupReconcile`,
      )
      assert.equal(
        mem.deltas().some((d) => typeof d.text === 'string' && d.text.includes('STALE-FRAME-')),
        false,
        `seed=${seed} (${where}): stale SSE frame leaked to node`,
      )
      assert.equal(
        logs.some((m) => m.includes('STALE-STREAM-ERR')),
        false,
        `seed=${seed} (${where}): stale SSE error leaked into logs`,
      )
    }

    const startNewEpoch = () => {
      modelEpoch++
      modelStopped = false
      const myEpoch = modelEpoch
      activeStartEpoch = myEpoch
      inStartupReconcileEpoch = 0
      const p = rt.start().then(() => {
        if (myEpoch !== modelEpoch) {
          coverage.staleStartAborted++
          if (inStartupReconcileEpoch === modelEpoch && !modelStopped) {
            coverage.staleStartDuringNewReconcile++
            assert.equal(reconcileSessionsChanged, 0, `seed=${seed}: stale start finally cleared new start startupReconcile`)
          }
        } else {
          if (inStartupReconcileEpoch === myEpoch) inStartupReconcileEpoch = 0
          if (activeStartEpoch === myEpoch) activeStartEpoch = 0
        }
      })
      inFlightStarts.push({ p, epoch: myEpoch })
    }

    // Half of the seeds start from cold startup (stressing startup/reconcile races); the other half
    // settle an initial start first so live RPCs (sessions.history, watch/stream, poll, reload) interleave heavily.
    startNewEpoch()
    await flushMicrotasks()
    if (seed % 2 === 0) {
      while (pendingState.length || pendingStats.length || pendingLoads.length || pendingLists.length || pendingSyncs.length) {
        while (pendingState.length) pendingState.shift().d.resolve(JSON.stringify({ started: [] }))
        while (pendingStats.length) {
          const it = pendingStats.shift()
          it.d.resolve({ ino: 1n, mtimeNs: BigInt(it.ver), size: BigInt(100 + it.ver) })
        }
        while (pendingLoads.length) {
          const it = pendingLoads.shift()
          it.d.resolve(profileConfig(baseUrl, { rev: `v${it.ver}`, stream: true }))
        }
        while (pendingLists.length) {
          const it = pendingLists.shift()
          it.d.resolve(jsonResponse({
            data: [
              { id: `sesn-init-${seed}-a`, title: 'Init A', status: 'running', updated_at: pinnedUpdatedAt },
              { id: `sesn-init-${seed}-b`, title: 'Init B', status: 'running', updated_at: pinnedUpdatedAt },
            ],
            has_more: false,
          }))
        }
        while (pendingSyncs.length) pendingSyncs.shift().d.resolve(jsonResponse({ data: [] }))
        await flushMicrotasks(10)
      }
      assertStepInvariants('warm-init')
    }

    for (let step = 0; step < STEPS_PER_SEED; step++) {
      const roll = rng()
      if (roll < 0.08) {
        // Concurrent or post-stop start().
        startNewEpoch()
      } else if (roll < 0.16) {
        // stop().
        modelStopped = true
        modelEpoch++
        inStartupReconcileEpoch = 0
        await rt.stop()
      } else if (roll < 0.30) {
        // Mutate config version and issue 1 or 2 overlapping reloadConfig() calls.
        diskVer++
        const r1 = rt.reload()
        inFlightReloads.push(r1)
        if (!modelStopped && rng() < 0.7) {
          diskVer++
          const r2 = rt.reload()
          inFlightReloads.push(r2)
          coverage.overlappingReloadCoalesced++
        }
      } else if (roll < 0.42) {
        // Trigger refreshList() or poll() with a fresh remote generation.
        listGen++
        if (rng() < 0.5) inFlightOthers.push(rt.refresh())
        else inFlightOthers.push(rt.poll())
      } else if (roll < 0.58 && mem.peer && !modelStopped) {
        // Trigger sessions.history (exercises listHistory + historyProfileCatalog) or watch/unwatch (openStream).
        if (rng() < 0.55) {
          listGen++
          const callEpoch = modelEpoch
          inFlightOthers.push(
            mem.peer.call('sessions.history', { since: historySince, limit: 20 })
              .then((res) => {
                if (callEpoch === modelEpoch && !modelStopped) {
                  for (const row of res?.rows ?? []) {
                    assert.equal(
                      row.session_id.includes('stale-hist-'),
                      false,
                      `seed=${seed}: live sessions.history observed poisoned stale history row ${row.session_id}`,
                    )
                  }
                }
              })
              .catch(() => {}),
          )
        } else {
          const rows = [...(rt.profiles.get('cloud')?.rows.keys() ?? [])]
          if (rows.length > 0) {
            const sid = `cloud.${rows[0]}`
            const method = rng() < 0.65 ? 'session.watch' : 'session.unwatch'
            inFlightOthers.push(mem.peer.call(method, { session_id: sid, since_seq: 0 }).catch(() => {}))
          }
        }
      } else {
        // Advance one randomly chosen in-flight async operation out of order.
        const buckets = []
        if (pendingState.length > 0) buckets.push('state')
        if (pendingStats.length > 0) buckets.push('stat')
        if (pendingLoads.length > 0) buckets.push('load')
        if (pendingLists.length > 0) buckets.push('list')
        if (pendingSyncs.length > 0) buckets.push('sync')
        if (pendingStreams.length > 0) buckets.push('stream')
        const pick = buckets.length > 0 ? buckets[Math.floor(rng() * buckets.length)] : null

        if (pick === 'state') {
          const idx = Math.floor(rng() * pendingState.length)
          const [item] = pendingState.splice(idx, 1)
          item.d.resolve(JSON.stringify({ started: [] }))
          await flushMicrotasks()
          if (!modelStopped && item.epoch === modelEpoch) stateLoadedEpoch = item.epoch
          syncReconcileWindow()
        } else if (pick === 'stat') {
          const idx = Math.floor(rng() * pendingStats.length)
          const [item] = pendingStats.splice(idx, 1)
          item.d.resolve({ ino: 1n, mtimeNs: BigInt(item.ver), size: BigInt(100 + item.ver) })
          await flushMicrotasks()
          syncReconcileWindow()
        } else if (pick === 'load') {
          const idx = Math.floor(rng() * pendingLoads.length)
          const [item] = pendingLoads.splice(idx, 1)
          const isStale = modelStopped || item.epoch !== modelEpoch
          if (isStale) coverage.staleReloadDropped++
          item.d.resolve(profileConfig(baseUrl, { rev: `v${item.ver}`, stream: item.ver % 5 !== 0 }))
          await flushMicrotasks()
          syncReconcileWindow()
        } else if (pick === 'list') {
          const idx = Math.floor(rng() * pendingLists.length)
          const [item] = pendingLists.splice(idx, 1)
          const isStale = modelStopped || item.epoch !== modelEpoch
          const sid = isStale && item.isHistory
            ? `stale-hist-e${item.epoch}-g${item.gen}`
            : `sesn-e${item.epoch}-g${item.gen}`
          const hadRowsBefore = [...(rt.profiles.get('cloud')?.rows.keys() ?? [])]
          item.d.resolve(jsonResponse({
            data: [
              { id: `${sid}-a`, title: sid, status: 'running', updated_at: pinnedUpdatedAt },
              { id: `${sid}-b`, title: sid, status: 'running', updated_at: pinnedUpdatedAt },
            ],
            has_more: false,
          }))
          await flushMicrotasks()
          if (isStale) {
            if (item.isHistory) {
              coverage.staleHistoryDropped++
            } else {
              coverage.staleRefreshDropped++
              const rowsAfter = [...(rt.profiles.get('cloud')?.rows.keys() ?? [])]
              assert.deepEqual(rowsAfter, hadRowsBefore, `seed=${seed}: stale refreshList overwrote pr.rows`)
            }
          }
        } else if (pick === 'sync') {
          const idx = Math.floor(rng() * pendingSyncs.length)
          const [item] = pendingSyncs.splice(idx, 1)
          const isStale = modelStopped || item.epoch !== modelEpoch
          const syncsBefore = pendingSyncs.length
          item.d.resolve(jsonResponse({ data: [] }))
          await flushMicrotasks()
          if (isStale && pendingSyncs.length === syncsBefore) {
            coverage.staleQueuedSyncSkipped++
          }
        } else if (pick === 'stream') {
          const idx = Math.floor(rng() * pendingStreams.length)
          const st = pendingStreams[idx]
          const isStale = st.signal?.aborted || modelStopped || st.epoch !== modelEpoch
          if (!st.opened) {
            st.opened = true
            if (isStale && rng() < 0.5) {
              coverage.staleStreamIgnored++
              st.closed = true
              pendingStreams.splice(idx, 1)
              st.d.resolve(new Response('STALE-STREAM-ERR', { status: 500 }))
            } else {
              let pushFn
              let closeFn
              const body = new ReadableStream({
                start(controller) {
                  pushFn = (obj) => {
                    try { controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(obj)}\n\n`)) } catch {}
                  }
                  closeFn = () => { try { controller.close() } catch {} }
                  st.signal?.addEventListener('abort', closeFn, { once: true })
                },
              })
              st.push = pushFn
              st.close = closeFn
              st.d.resolve(new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } }))
            }
          } else if (!st.closed) {
            if (isStale) {
              coverage.staleStreamIgnored++
              st.push?.({ type: 'event_delta', event_id: `stale-${st.id}`, delta: { text: `STALE-FRAME-${st.id}` } })
              st.close?.()
              st.closed = true
              pendingStreams.splice(idx, 1)
            } else if (rng() < 0.6) {
              st.push?.({ type: 'event_delta', event_id: `live-${st.id}-${step}`, delta: { text: `ok-${step}` } })
            } else {
              st.close?.()
              st.closed = true
              pendingStreams.splice(idx, 1)
            }
          }
        }
      }

      await flushMicrotasks()
      assertStepInvariants(`step=${step}`)
    }

    // Drain every remaining pending promise cleanly and stop the runtime for this seed.
    modelStopped = true
    modelEpoch++
    inStartupReconcileEpoch = 0
    draining = true
    await rt.stop()
    while (
      pendingState.length || pendingStats.length || pendingLoads.length ||
      pendingLists.length || pendingSyncs.length || pendingStreams.length
    ) {
      while (pendingState.length) pendingState.shift().d.resolve(JSON.stringify({ started: [] }))
      while (pendingStats.length) {
        const it = pendingStats.shift()
        it.d.resolve({ ino: 1n, mtimeNs: BigInt(it.ver), size: BigInt(100 + it.ver) })
      }
      while (pendingLoads.length) {
        const it = pendingLoads.shift()
        it.d.resolve(profileConfig(baseUrl, { rev: `v${it.ver}`, stream: false }))
      }
      while (pendingLists.length) pendingLists.shift().d.resolve(jsonResponse({ data: [], has_more: false }))
      while (pendingSyncs.length) pendingSyncs.shift().d.resolve(jsonResponse({ data: [] }))
      while (pendingStreams.length) {
        const st = pendingStreams.shift()
        if (!st.opened) st.d.resolve(new Response('STALE-STREAM-ERR', { status: 500 }))
        else st.close?.()
      }
      await flushMicrotasks(10)
    }
    await Promise.allSettled([
      ...inFlightStarts.map((x) => x.p),
      ...inFlightReloads,
      ...inFlightOthers,
    ])
    assert.equal(postStopControlCalls, 0, `seed=${seed}: stopped runtime must not start new state/config reads while draining`)
    assert.equal(rt.sessions.size, 0, `seed=${seed}: stopped runtime must have zero lingering sessions after drain`)
    assertStepInvariants('drain')
    assert.equal(intervals.active.size, 0, `seed=${seed}: all intervals must be cleared after final stop()`)
  }

  // Non-vacuity assertions: every modeled race transition must actually have been exercised.
  t.diagnostic(`seeded coverage (${SEEDS} seeds x ${STEPS_PER_SEED} steps): ${JSON.stringify(coverage)}`)
  for (const [metric, count] of Object.entries(coverage)) {
    assert.ok(count > 0, `seeded model anti-vacuity failure: ${metric} was never exercised (count=${count})`)
  }
})
