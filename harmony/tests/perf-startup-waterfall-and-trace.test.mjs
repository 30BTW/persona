import './support/client-model-host.mjs';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { localStoreDatabase } from './support/local-store-sqlite.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers } from './support/test-resources.mjs';

import {
  PERSONA_PERF_TAG,
  DEFAULT_SCROLL_JANK_THRESHOLD_MS,
  DEFAULT_SCROLL_FROZEN_THRESHOLD_MS,
  ColdStartTrace,
  SwitchCommitTracker,
  ScrollFrameTrace,
  sanitizePerfSpaceTag,
  sanitizePerfListTag,
  formatColdTtiTrace,
  formatSwitchCommitTrace,
  formatScrollPerfTrace
} from '../entry/src/main/ets/core/PerfTrace.ts';

// Exact regexes copied verbatim from run_perf_bench.py:84-108 so hilog parsing stays 100% locked.
const COLD_TTI_RE = /PersonaPerf[^\n]*?coldTti\s+create_to_window=(?<create_to_window>[0-9]+(?:\.[0-9]+)?)(?:ms)?\s+window_to_paint=(?<window_to_paint>[0-9]+(?:\.[0-9]+)?)(?:ms)?\s+paint_to_interactive=(?<paint_to_interactive>[0-9]+(?:\.[0-9]+)?)(?:ms)?\s+tti=(?<tti>[0-9]+(?:\.[0-9]+)?)(?:ms)?/;
const SWITCH_COMMIT_RE = /PersonaPerf[^\n]*?switch\s+from=(?<from>[^\s]+)\s+to=(?<to>[^\s]+)\s+commit_ms=(?<commit_ms>[0-9]+(?:\.[0-9]+)?)/;
const SCROLL_PERF_RE = /PersonaPerf[^\n]*?scroll\s+list=(?<list>[^\s]+)\s+frames=(?<frames>\d+)\s+fps=(?<fps>[0-9]+(?:\.[0-9]+)?)\s+mean_ms=(?<mean_ms>[0-9]+(?:\.[0-9]+)?)\s+p95_ms=(?<p95_ms>[0-9]+(?:\.[0-9]+)?)\s+p99_ms=(?<p99_ms>[0-9]+(?:\.[0-9]+)?)\s+jank=(?<jank>\d+)\s+frozen=(?<frozen>\d+)\s+hitch_ratio=(?<hitch_ratio>[0-9]+(?:\.[0-9]+)?)/;

// Load real HarmonyPerfMonitor.ets alongside real ClientModel / LocalStore.
registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/HarmonyPerfMonitor.ets') || context.parentURL?.endsWith('/NativeMemoryOptimizer.ets')) {
      if (specifier.startsWith('@kit.')) return { url: 'perf-trace-kit:' + specifier, shortCircuit: true };
      if (specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('perf-trace-kit:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const AbilityConstant = {}, appMemoryOptimizer = {}, systemDateTime = {};
          export class FrameCallback {}
          export const UIContext = {}, window = {}, displaySync = {};
          export const taskpool = { Task: class { constructor(fn) { this.fn = fn; } }, execute: task => task.fn() };
          export const hidebug = {}, hiAppEvent = {};
          export const hilog = { info(...args) { globalThis.__perfTraceHilog?.push(args); } };
        `
      };
    }
    if (url.endsWith('/HarmonyPerfMonitor.ets') || url.endsWith('/NativeMemoryOptimizer.ets')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8').replace('@Concurrent', ''))
      };
    }
    return next(url, context);
  }
});

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HarmonyPerfMonitor } = await import('../entry/src/main/ets/platform/HarmonyPerfMonitor.ets');
const { NativeMemoryOptimizer } = await import('../entry/src/main/ets/platform/NativeMemoryOptimizer.ets');

const settle = () => new Promise(resolve => setImmediate(resolve));

function mulberry32(seed) {
  let s = seed >>> 0;
  return () => {
    s = (s + 0x6D2B79F5) >>> 0;
    let r = Math.imul(s ^ (s >>> 15), 1 | s);
    r = (r + Math.imul(r ^ (r >>> 7), 61 | r)) ^ r;
    return ((r ^ (r >>> 14)) >>> 0) / 4294967296;
  };
}

function makeProfile(id, name = id, manager = 'work', baseUrl = `https://${id}.example.com:18662/`) {
  const p = new HubProfile(id, name, baseUrl);
  p.hubId = id;
  p.manager = manager;
  p.pin = 'A'.repeat(43);
  return p;
}

// ---------------------------------------------------------------------------
// 1. PerfTrace.ts: exact regex parity, monotonicity, scroll stats & privacy
// ---------------------------------------------------------------------------

test('PerfTrace ColdStartTrace emits one-shot regex-matched coldTti with monotonic clamping and interruption fencing', () => {
  const trace = new ColdStartTrace();
  assert.equal(trace.markInteractive(100), undefined, 'cannot fire before earlier milestones');
  trace.markAbilityCreate(1000);
  trace.markAbilityCreate(9999); // duplicate ignored
  trace.markWindowStageCreate(1080.5);
  trace.markFirstPaint(1050); // clock skew backwards -> clamped to 1080.5 (window_to_paint=0)
  const line = trace.markInteractive(1412.75);
  assert.ok(line, 'first markInteractive must emit line');
  assert.equal(trace.isEmitted(), true);
  assert.equal(trace.markInteractive(2000), undefined, 'second markInteractive must be one-shot no-op');

  const m = COLD_TTI_RE.exec(line);
  assert.ok(m, `line must match run_perf_bench.py:_COLD_TTI_RE: ${line}`);
  assert.equal(Number(m.groups.create_to_window), 80.5);
  assert.equal(Number(m.groups.window_to_paint), 0);
  assert.equal(Number(m.groups.paint_to_interactive), 332.3);
  assert.equal(Number(m.groups.tti), 412.8);

  // Interruption before interactive suppresses emission completely.
  const aborted = new ColdStartTrace();
  aborted.markAbilityCreate(10);
  aborted.markWindowStageCreate(30);
  aborted.markInterrupted();
  aborted.markFirstPaint(50);
  assert.equal(aborted.markInteractive(100), undefined);
  assert.equal(aborted.isInterrupted(), true);
  assert.equal(aborted.isEmitted(), false);

  // Invalid / unavailable timestamp cancels launch trace cleanly.
  const badClock = new ColdStartTrace();
  badClock.markAbilityCreate(10);
  badClock.markWindowStageCreate(undefined);
  badClock.markFirstPaint(40);
  assert.equal(badClock.markInteractive(80), undefined);
});

test('PerfTrace SwitchCommitTracker matches run_perf_bench.py regex, fences superseded tokens, and strips sensitive tags', () => {
  const tracker = new SwitchCommitTracker();
  const tok1 = tracker.beginSwitch('Agents', 'Knowledge', 100);
  const tok2 = tracker.beginSwitch('https://secret.hub.local/token=abc123', 'todo', 110);
  assert.equal(tracker.commitSwitch(tok1, 150), undefined, 'superseded switch token must be dropped');
  const line = tracker.commitSwitch(tok2, 134.6);
  assert.ok(line);
  assert.equal(tracker.commitSwitch(tok2, 160), undefined, 'double commit must not emit twice');

  const m = SWITCH_COMMIT_RE.exec(line);
  assert.ok(m, `line must match run_perf_bench.py:_SWITCH_COMMIT_RE: ${line}`);
  assert.equal(m.groups.from, 'other', 'arbitrary URL/secret must collapse to other');
  assert.equal(m.groups.to, 'todo');
  assert.equal(Number(m.groups.commit_ms), 24.6);
  assert.equal(line.includes('secret'), false);
  assert.equal(line.includes('token'), false);

  // Known spaces pass cleanly; unknown/PII collapse to other.
  assert.equal(sanitizePerfSpaceTag('  Inbox '), 'inbox');
  assert.equal(sanitizePerfSpaceTag('My Private Chat #42'), 'other');
  assert.equal(sanitizePerfListTag('meeting_transcript'), 'meeting_transcript');
  assert.equal(sanitizePerfListTag('user@private.example.com'), 'other');

  // Extreme numbers never format into scientific notation that would break the regex.
  const extreme = formatColdTtiTrace({
    createToWindowMs: 1e25,
    windowToPaintMs: -5,
    paintToInteractiveMs: Number.NaN,
    ttiMs: Number.POSITIVE_INFINITY
  });
  assert.match(extreme, COLD_TTI_RE);
  assert.equal(extreme.includes('e+'), false);
});

test('PerfTrace ScrollFrameTrace computes exact mean, p95, p99, jank, frozen, hitch_ratio and matches regex', () => {
  const scroll = new ScrollFrameTrace(DEFAULT_SCROLL_JANK_THRESHOLD_MS, DEFAULT_SCROLL_FROZEN_THRESHOLD_MS, 200);
  scroll.begin('agents');
  assert.equal(scroll.finish(), undefined, 'empty scroll emits nothing');

  scroll.begin('meeting_transcript');
  // 18 nominal 8ms frames, 1 jank 25ms frame, 1 frozen 720ms frame => 20 frames total.
  const samples = [...Array(18).fill(8), 25, 720];
  let tsNs = 1_000_000_000;
  scroll.recordFrameTimestampNs(tsNs);
  for (const ms of samples) {
    tsNs += Math.round(ms * 1e6);
    scroll.recordFrameTimestampNs(tsNs);
  }
  // Duplicate / backwards / invalid timestamps must be ignored.
  scroll.recordFrameTimestampNs(tsNs);
  scroll.recordFrameTimestampNs(tsNs - 10_000_000);
  scroll.recordFrameTimestampNs(Number.NaN);

  const report = scroll.finish();
  assert.ok(report);
  assert.equal(report.list, 'meeting_transcript');
  assert.equal(report.frames, 20);
  const expectedTotal = 18 * 8 + 25 + 720; // 889 ms
  assert.ok(Math.abs(report.meanMs - expectedTotal / 20) < 1e-6);
  assert.ok(Math.abs(report.fps - (20000 / expectedTotal)) < 1e-6);
  assert.equal(report.p95Ms, 25); // ceil(20 * 0.95) - 1 = 18 -> 25ms
  assert.equal(report.p99Ms, 720); // ceil(20 * 0.99) - 1 = 19 -> 720ms
  assert.equal(report.jank, 2);
  assert.equal(report.frozen, 1);
  const expectedHitch = ((25 - 16.67) + (720 - 16.67)) / expectedTotal;
  assert.ok(Math.abs(report.hitchRatio - expectedHitch) < 1e-6);

  const line = formatScrollPerfTrace(report);
  const m = SCROLL_PERF_RE.exec(line);
  assert.ok(m, `line must match run_perf_bench.py:_SCROLL_PERF_RE: ${line}`);
  assert.equal(m.groups.list, 'meeting_transcript');
  assert.equal(Number(m.groups.frames), 20);
  assert.equal(Number(m.groups.jank), 2);
  assert.equal(Number(m.groups.frozen), 1);

  // Sample buffer is strictly bounded.
  const bounded = new ScrollFrameTrace(16.67, 700, 5);
  bounded.begin('secret_user_list_name');
  for (let i = 0; i < 25; i++) bounded.recordFrameDurationMs(10);
  const boundedTrace = bounded.finishTrace();
  const bm = SCROLL_PERF_RE.exec(boundedTrace);
  assert.ok(bm);
  assert.equal(bm.groups.list, 'other');
  assert.equal(Number(bm.groups.frames), 5);
});

// ---------------------------------------------------------------------------
// 2. HarmonyPerfMonitor one-shot PersonaPerf coldTti hilog integration
// ---------------------------------------------------------------------------

test('HarmonyPerfMonitor emits one-shot PersonaPerf coldTti on both ready-first and paint-first cold starts', () => {
  let now = 500;
  const logged = [];
  const callbacks = [];
  const uiContext = { postFrameCallback: cb => callbacks.push(cb) };
  const stage = { getMainWindowSync: () => ({ getUIContext: () => uiContext }) };

  const monitor = new HarmonyPerfMonitor({
    nowMs: () => now,
    readMemory: atMs => ({ atMs, vmHeapUsedKb: 100, vmHeapTotalKb: 200, rssKb: 400, nativeHeapKb: 50 }),
    logPerf: line => logged.push(line)
  }, new NativeMemoryOptimizer());

  // Path A (paint-first): paint happens before model is ready -> emits once after onModelReady render.
  monitor.markAbilityCreate();
  now = 540;
  monitor.markWindowStageCreate();
  now = 610;
  monitor.onContentLoaded(uiContext, false);
  callbacks.shift().onIdle(0);
  assert.equal(logged.length, 0, 'first paint alone must not emit coldTti before interactive');

  now = 790;
  monitor.onModelReady(stage);
  callbacks.shift().onIdle(0);
  assert.equal(logged.length, 1, 'coldTti must emit once when interactive');
  const m1 = COLD_TTI_RE.exec(logged[0]);
  assert.ok(m1, `emitted coldTti must match run_perf_bench.py: ${logged[0]}`);
  assert.equal(Number(m1.groups.create_to_window), 40);
  assert.equal(Number(m1.groups.window_to_paint), 70);
  assert.equal(Number(m1.groups.paint_to_interactive), 180);
  assert.equal(Number(m1.groups.tti), 290);

  // Subsequent markInteractive / foreground cycles must NOT emit duplicate coldTti.
  now = 900;
  monitor.markInteractive();
  assert.equal(logged.length, 1);

  // Path B (ready-first): dispose resets one-shot guard; onContentLoaded(uiContext, true) emits once on first idle!
  monitor.dispose();
  logged.length = 0;
  callbacks.length = 0;
  now = 2000;
  monitor.markAbilityCreate();
  now = 2035;
  monitor.markWindowStageCreate();
  now = 2125;
  monitor.onContentLoaded(uiContext, true);
  callbacks.shift().onIdle(0);
  assert.equal(logged.length, 1, 'ready-first cold start must emit coldTti on first paint idle');
  const m2 = COLD_TTI_RE.exec(logged[0]);
  assert.ok(m2, `ready-first coldTti must match run_perf_bench.py: ${logged[0]}`);
  assert.equal(Number(m2.groups.create_to_window), 35);
  assert.equal(Number(m2.groups.window_to_paint), 90);
  assert.equal(Number(m2.groups.paint_to_interactive), 0);
  assert.equal(Number(m2.groups.tti), 125);
  now = 2200;
  monitor.onModelReady(stage);
  while (callbacks.length) callbacks.shift().onIdle(0);
  assert.equal(logged.length, 1, 'late onModelReady after ready-first coldTti must not double-emit');

  // Switch and scroll helpers emit sanitized PersonaPerf lines.
  const sw = monitor.recordSpaceSwitchCommit('agents', 'https://private.url', 42.5);
  assert.match(sw, SWITCH_COMMIT_RE);
  assert.equal(sw.includes('private.url'), false);

  // Path C (interrupted launch): background before interactive emits zero coldTti lines.
  monitor.dispose();
  logged.length = 0;
  callbacks.length = 0;
  now = 3000;
  monitor.markAbilityCreate();
  monitor.onForeground();
  now = 3050;
  monitor.markWindowStageCreate();
  monitor.onBackground();
  monitor.onContentLoaded(uiContext, true);
  while (callbacks.length) callbacks.shift().onIdle(0);
  assert.equal(logged.length, 0, 'background-interrupted launch must not emit coldTti');
  monitor.dispose();
});

// ---------------------------------------------------------------------------
// 3. Real SQLite LocalStore.getMany() batching, chunk-2 retirement, close safety
//    and profilesWriteRevision() / hasPendingProfilesWrite()
// ---------------------------------------------------------------------------

test('LocalStore.getMany batches >200 keys, revalidates chunk-1 keys on chunk-2 hub retirement, and survives mid-query close', async t => {
  const openLocal = localStoreDatabase(t);
  const local = await openLocal('perf_getmany_test.db');

  assert.equal(local.profilesWriteRevision(), 0);
  assert.equal(local.hasPendingProfilesWrite(), false);
  await local.put('preferences', '{"theme":"dark"}');
  assert.equal(local.profilesWriteRevision(), 0, 'unrelated key write must not bump profilesWriteRevision');
  await local.put('profiles', '{"profiles":[],"active":""}');
  assert.equal(local.profilesWriteRevision(), 2, 'profiles put bumps +1 on enqueue and +1 on commit');
  await local.remove('profiles');
  assert.equal(local.profilesWriteRevision(), 4, 'profiles remove bumps +1 on enqueue and +1 on commit');

  // Populate 225 keys across 2 chunks (>200) with hubA in chunk 1 (index 0) and hubB in chunk 2 (index 226).
  const expectedKeys = [];
  await local.put('xiaoyi:["hubA",""]:hub-modules', '{"hasMarker":true,"published":["module.todos"]}');
  for (let i = 0; i < 225; i++) {
    const k = `bench.key.${i}`;
    expectedKeys.push(k);
    await local.put(k, `val-${i}`);
  }
  await local.put('xiaoyi:["hubB",""]:hub-modules', '{"hasMarker":true,"published":["module.mail"]}');

  // Batch with duplicates and missing keys.
  const allKeys = ['xiaoyi:["hubA",""]:hub-modules', ...expectedKeys, 'bench.key.0', 'missing.key', 'xiaoyi:["hubB",""]:hub-modules'];
  const res = await local.getMany(allKeys);
  assert.equal(res.size, 227);
  assert.equal(res.get('bench.key.0'), 'val-0');
  assert.equal(res.get('bench.key.224'), 'val-224');
  assert.equal(res.has('missing.key'), false);

  // P1 #4: Retire hubA DURING chunk 2 -> hubA key already read in chunk 1 MUST be evicted before returning!
  const storeRef = local.store;
  const origQuerySql = storeRef.querySql.bind(storeRef);
  let chunkQueryCount = 0;
  storeRef.querySql = async (sql, args) => {
    const result = origQuerySql(sql, args);
    if (sql.includes('WHERE key IN')) {
      chunkQueryCount++;
      if (chunkQueryCount === 2) {
        await local.purgeHub('hubA');
      }
    }
    return result;
  };
  const fenced = await local.getMany(['xiaoyi:["hubA",""]:hub-modules', ...expectedKeys, 'xiaoyi:["hubB",""]:hub-modules']);
  assert.equal(chunkQueryCount, 2, 'must execute 2 chunks for 227 keys');
  assert.equal(fenced.has('xiaoyi:["hubA",""]:hub-modules'), false, 'chunk-1 hubA key must be evicted when hubA retires during chunk 2');
  assert.equal(fenced.get('xiaoyi:["hubB",""]:hub-modules'), '{"hasMarker":true,"published":["module.mail"]}');
  storeRef.querySql = origQuerySql;

  // Mid-chunk close() must return empty Map cleanly without null deref.
  const local2 = await openLocal('perf_getmany_close_test.db');
  await local2.put('bench.k1', 'v1');
  for (let i = 0; i < 205; i++) await local2.put(`bench.c.${i}`, `v-${i}`);
  const s2 = local2.store;
  const origQ2 = s2.querySql.bind(s2);
  let closedMidQuery = false;
  s2.querySql = async (sql, args) => {
    const rs = origQ2(sql, args);
    if (!closedMidQuery && sql.includes('WHERE key IN')) {
      closedMidQuery = true;
      await local2.close();
    }
    return rs;
  };
  const afterClose = await local2.getMany(['bench.k1', ...Array.from({ length: 205 }, (_, i) => `bench.c.${i}`)]);
  assert.equal(afterClose.size, 0, 'mid-query close must safely abort and return empty map');
});

// ---------------------------------------------------------------------------
// 4. Deterministic saveProfiles dedup (incl. queued external write P1 #3),
//    real hello /api/v1/managers dedup (P1 #1), and slow machines + concurrent
//    refreshManagerRoster protection (P1 #2)
// ---------------------------------------------------------------------------

test('saveProfiles skips canonical no-op writes, survives failed writes, detects queued external writes, and honors closed handles', async t => {
  const openLocal = localStoreDatabase(t);
  const local = await openLocal('perf_saveprofiles_dedup.db');
  const p1 = makeProfile('hub-1', 'Primary', 'work');

  // First boot writes canonical payload once.
  const m1 = new ClientModel(local);
  t.after(() => stopClientTimers(m1));
  m1.profiles = [p1];
  m1.profile = p1;
  m1.ready = true;
  await m1.saveProfiles();
  const canonicalDisk = await local.get('profiles');
  assert.ok(canonicalDisk.includes('"active":"hub-1"'));

  // Fresh cold-start ClientModel reading canonical payload seeds cache -> no-op saveProfiles skips SQLite write!
  let putCalls = 0;
  let failNextPut = false;
  const origPut = local.put.bind(local);
  local.put = async (key, value, expectedEpoch) => {
    if (key === 'profiles') putCalls++;
    if (key === 'profiles' && failNextPut) {
      failNextPut = false;
      throw new Error('injected_disk_full');
    }
    return origPut(key, value, expectedEpoch);
  };

  const m2 = new ClientModel(local);
  t.after(() => stopClientTimers(m2));
  m2.foreground = false;
  await m2.initialize({});
  assert.equal(m2.profiles.length, 1);
  assert.equal(putCalls, 0);

  // Steady-state saveProfiles (same active/profiles) MUST skip write!
  await m2.saveProfiles();
  assert.equal(putCalls, 0, 'canonical unchanged profiles after initialize must skip redundant SQLite write');

  // Mutate profile name + inject failure -> MUST throw AND NOT poison cache -> retry MUST write!
  m2.profiles[0].name = 'Primary Renamed';
  failNextPut = true;
  await assert.rejects(() => m2.saveProfiles(), /injected_disk_full/);
  assert.equal(putCalls, 1);

  // Retry with the exact same payload MUST actually write because failed write cleared cache!
  await m2.saveProfiles();
  assert.equal(putCalls, 2, 'retry after failed write must not be skipped');
  assert.ok((await local.get('profiles')).includes('Primary Renamed'));

  // Subsequent identical saveProfiles is now deduplicated again.
  await m2.saveProfiles();
  assert.equal(putCalls, 2);

  // P1 #3: Queue a blocking unrelated write, then enqueue an external `profiles` write behind it.
  // While the external write is STILL queued (not yet committed), m2.saveProfiles() MUST NOT skip!
  const blockerGate = Promise.withResolvers();
  const storeRef = local.store;
  const origInsert = storeRef.insert.bind(storeRef);
  storeRef.insert = async (table, row, conflict) => {
    if (row.key === 'queue-blocker') await blockerGate.promise;
    return origInsert(table, row, conflict);
  };
  const blockingWrite = origPut('queue-blocker', 'hold');
  await settle();
  const queuedExternal = origPut('profiles', '{"profiles":[],"active":"external-queued"}');
  assert.equal(local.hasPendingProfilesWrite(), true, 'queued external profiles write must mark pending synchronously');
  const saveDuringQueued = m2.saveProfiles();
  await settle();
  blockerGate.resolve();
  await Promise.all([blockingWrite, queuedExternal, saveDuringQueued]);
  storeRef.insert = origInsert;
  assert.equal(putCalls, 3, 'queued external profiles write must prevent saveProfiles from skipping');
  assert.ok((await local.get('profiles')).includes('Primary Renamed'), 'm2 payload must win over earlier queued external write');

  // Closed LocalStore handle must NOT skip write (preserves storage_unavailable error).
  await local.close();
  await assert.rejects(() => m2.saveProfiles(), /storage_unavailable/);
});

test('P1 #1 real selectProfile -> hello -> hydration executes exactly 1 /api/v1/managers call, while reconnect clears probe', async t => {
  const openLocal = localStoreDatabase(t);
  const local = await openLocal('perf_real_hello_probe.db');
  const model = new ClientModel(local);
  t.after(() => stopClientTimers(model));

  const profile = makeProfile('hub-hello', 'Hello Hub', 'work');
  model.profiles = [profile];
  model.profile = profile;
  model.ready = true;
  model.foreground = true;
  model.refreshPhoneList = model.refreshAgentsDisplay = model.refreshTurnChangesSettings =
    model.refreshTodayTokens = model.refreshNavigation = async () => {};
  model.readInteractionSnapshot = async () => [];
  model.failure = err => { throw err; };
  model.connection.vault = {
    async get(_id, onAccess) { onAccess?.(undefined); return 'device-token-1'; }
  };
  model.ssh.bind = async () => {};
  model.ssh.acquire = async () => undefined;

  const paths = [];
  globalThis.clientTestRequest = async path => {
    paths.push(path);
    if (path === '/api/v1/managers') {
      return JSON.stringify({ default: 'work', managers: [{ id: 'work', name: 'Work', modules: ['todos'] }] });
    }
    if (path.startsWith('/api/v1/sessions')) return JSON.stringify({ sessions: [] });
    if (path === '/api/v1/assistant') return JSON.stringify({ conversations: [] });
    if (path === '/api/v1/machines') return JSON.stringify({ machines: [{ id: 'm1', name: 'Mac' }] });
    return '{}';
  };
  t.after(() => { delete globalThis.clientTestRequest; });

  // Capture connectHubSocket to wire a real hello frame directly on the admitted socket!
  model.connection.host.connectHubSocket = async (socket) => {
    socket.hello = () => true;
    return true;
  };

  await model.selectProfile(profile);
  assert.equal(paths.filter(p => p === '/api/v1/managers').length, 1, 'selectProfile probes /api/v1/managers once');

  // Fire REAL hello frame through ClientConnectionController -> resetRefreshThrottles -> hydrateSessionListAfterHello -> refreshCurrent!
  model.event(JSON.stringify({
    type: 'hello',
    hub_id: 'hub-hello',
    server_version: '1.3.0',
    features: ['managers']
  }));
  // Wait for reconcileWrites -> hydrateSessionListAfterHello -> refreshCurrent to complete.
  for (let i = 0; i < 15 && (!model.sessionsReady || model.busy); i++) await settle();
  assert.equal(model.sessionsReady, true, 'real hello path must complete initial hydration');
  assert.equal(paths.filter(p => p === '/api/v1/managers').length, 1,
    'P1 #1: real hello resetRefreshThrottles must preserve matching probe so total /api/v1/managers calls stay 1 (NOT 2)');
  assert.ok(paths.includes('/api/v1/machines'), 'machines still fetched during initial hydration');

  // A reconnect replacing the transport on the SAME generation and firing a new hello MUST fetch fresh /api/v1/managers!
  const replacedTransport = {
    hello() { return true; },
    close() {},
    send() { return true; },
    async request(path) { return globalThis.clientTestRequest(path); }
  };
  model.sessionStore.recordManagersProbe(model.connectionGeneration(), model.scope(), model.repository.transport, Date.now());
  model.repository.replaceTransport(replacedTransport);
  model.event(JSON.stringify({
    type: 'hello',
    hub_id: 'hub-hello',
    server_version: '1.3.0',
    features: ['managers']
  }));
  for (let i = 0; i < 20 && (paths.filter(p => p === '/api/v1/managers').length < 2 || model.busy); i++) await settle();
  assert.equal(paths.filter(p => p === '/api/v1/managers').length, 2,
    'hello on a replaced transport must invalidate previous transport probe and fetch fresh /api/v1/managers');
});

test('P1 #2 slow machines must not let an older parallel managers response overwrite a newer refreshManagerRoster()', async t => {
  const openLocal = localStoreDatabase(t);
  const local = await openLocal('perf_slow_machines_managers.db');
  const model = new ClientModel(local);
  t.after(() => stopClientTimers(model));

  const profile = makeProfile('hub-race', 'Race Hub', 'work');
  model.profile = profile;
  model.profiles = [profile];
  model.connected = true;
  model.features = ['managers'];
  model.managers = [ResourceRow.from({ id: 'work', name: 'Work Initial' }, 'manager')];
  model.rosterDefaultId = 'work';

  const machinesGate = Promise.withResolvers();
  let managerReqCount = 0;
  const transport = {
    close() {},
    send() { return true; },
    async request(path) {
      if (path.startsWith('/api/v1/sessions')) return JSON.stringify({ sessions: [] });
      if (path === '/api/v1/assistant') return JSON.stringify({ conversations: [] });
      if (path === '/api/v1/machines') return JSON.stringify(await machinesGate.promise);
      if (path === '/api/v1/managers') {
        managerReqCount++;
        if (managerReqCount === 1) {
          // Older managers response inside refreshCurrent resolves IMMEDIATELY while machines is slow!
          return JSON.stringify({ default: 'stale-mgr', managers: [{ id: 'stale-mgr', name: 'Stale' }] });
        }
        // Newer refreshManagerRoster() response arrives while machines is still blocked!
        return JSON.stringify({
          default: 'newer-mgr',
          managers: [{ id: 'newer-mgr', name: 'Newer' }, { id: 'extra-mgr', name: 'Extra' }]
        });
      }
      return '{}';
    }
  };

  model.repository = new HubRepository({ hubId: 'hub-race', managerId: 'work' }, undefined, () => {}, 'work', transport);
  model.failure = err => { throw err; };
  model.refreshPhoneList = model.refreshAgentsDisplay = model.refreshTurnChangesSettings =
    model.refreshTodayTokens = model.refreshNavigation = async () => {};
  model.readInteractionSnapshot = async () => [];

  const refreshJob = model.refresh();
  await settle();
  assert.equal(managerReqCount, 1, 'refreshCurrent launched parallel managers read alongside slow machines');

  // While machines is STILL pending, run real refreshManagerRoster() and let it publish newer state!
  await model.refreshManagerRoster();
  assert.equal(managerReqCount, 2);
  assert.equal(model.rosterDefaultId, 'newer-mgr');
  assert.deepEqual(model.managers.map(r => r.id), ['newer-mgr', 'extra-mgr']);

  // Now unblock slow machines -> refreshCurrent finishes and MUST NOT overwrite newer-mgr with stale-mgr!
  machinesGate.resolve({ machines: [{ id: 'm1', name: 'Studio' }] });
  await refreshJob;
  assert.equal(model.rosterDefaultId, 'newer-mgr', 'forward race: slow machines must not let older managers roll back newer refreshManagerRoster');
  assert.deepEqual(model.managers.map(r => r.id), ['newer-mgr', 'extra-mgr']);
  assert.equal(model.machines.length, 1);
});

test('P1 #1 reverse managers race: older in-flight refreshManagerRoster publishing during slow machines must NOT beat newer refreshCurrent', async t => {
  const openLocal = localStoreDatabase(t);
  const local = await openLocal('perf_reverse_managers_race.db');
  const model = new ClientModel(local);
  t.after(() => stopClientTimers(model));

  const profile = makeProfile('hub-rev-race', 'Rev Race Hub', 'work');
  model.profile = profile;
  model.profiles = [profile];
  model.connected = true;
  model.features = ['managers'];
  model.managers = [ResourceRow.from({ id: 'work', name: 'Work Initial' }, 'manager')];
  model.rosterDefaultId = 'work';

  const olderRosterGate = Promise.withResolvers();
  const machinesGate = Promise.withResolvers();
  let managerReqSeq = 0;
  const transport = {
    close() {},
    send() { return true; },
    async request(path) {
      if (path.startsWith('/api/v1/sessions')) return JSON.stringify({ sessions: [] });
      if (path === '/api/v1/assistant') return JSON.stringify({ conversations: [] });
      if (path === '/api/v1/machines') return JSON.stringify(await machinesGate.promise);
      if (path === '/api/v1/managers') {
        managerReqSeq++;
        if (managerReqSeq === 1) {
          // Older refreshManagerRoster() started FIRST and is held in flight.
          return JSON.stringify(await olderRosterGate.promise);
        }
        // Newer refreshCurrent() started SECOND and returns fresher roster immediately!
        return JSON.stringify({
          default: 'fresher-from-refresh',
          managers: [{ id: 'fresher-from-refresh', name: 'Fresher' }, { id: 'm2', name: 'M2' }]
        });
      }
      return '{}';
    }
  };

  model.repository = new HubRepository({ hubId: 'hub-rev-race', managerId: 'work' }, undefined, () => {}, 'work', transport);
  model.failure = err => { throw err; };
  model.refreshPhoneList = model.refreshAgentsDisplay = model.refreshTurnChangesSettings =
    model.refreshTodayTokens = model.refreshNavigation = async () => {};
  model.readInteractionSnapshot = async () => [];

  // 1. Start older refreshManagerRoster() FIRST (seq = 1).
  const olderRosterJob = model.refreshManagerRoster();
  await settle();
  assert.equal(managerReqSeq, 1);

  // 2. Start newer refreshCurrent() SECOND (seq = 2); its managers resolves immediately while machines stays slow!
  const newerRefreshJob = model.refresh();
  await settle();
  assert.equal(managerReqSeq, 2);

  // 3. Older refreshManagerRoster() (seq = 1) lands while newer refreshCurrent() is STILL waiting on slow machines!
  olderRosterGate.resolve({ default: 'older-from-roster', managers: [{ id: 'older-from-roster', name: 'Older' }] });
  await olderRosterJob;
  assert.equal(model.rosterDefaultId, 'older-from-roster', 'older roster publishes transiently before newer refresh commits');

  // 4. Slow machines now finishes -> newer refreshCurrent() (seq = 2 > 1) MUST win and overwrite older-from-roster!
  machinesGate.resolve({ machines: [{ id: 'mac-1', name: 'Studio' }] });
  await newerRefreshJob;
  assert.equal(model.rosterDefaultId, 'fresher-from-refresh',
    'reverse race: newer refreshCurrent (seq=2) must NOT be discarded by older in-flight refreshManagerRoster (seq=1)');
  assert.deepEqual(model.managers.map(r => r.id), ['fresher-from-refresh', 'm2']);

  // 5. Reverse race variant 2: older refreshManagerRoster() finishing AFTER newer refreshCurrent() already committed is dropped!
  const lateRosterGate = Promise.withResolvers();
  let phase2Seq = 0;
  model.repository.replaceTransport({
    close() {},
    send() { return true; },
    async request(path) {
      if (path.startsWith('/api/v1/sessions')) return JSON.stringify({ sessions: [] });
      if (path === '/api/v1/assistant') return JSON.stringify({ conversations: [] });
      if (path === '/api/v1/machines') return JSON.stringify({ machines: [{ id: 'mac-1', name: 'Studio' }] });
      if (path === '/api/v1/managers') {
        phase2Seq++;
        if (phase2Seq === 1) return JSON.stringify(await lateRosterGate.promise);
        return JSON.stringify({ default: 'committed-newer', managers: [{ id: 'committed-newer', name: 'Newer' }] });
      }
      return '{}';
    }
  });
  const lateRoster = model.refreshManagerRoster();
  await settle();
  await model.refresh();
  assert.equal(model.rosterDefaultId, 'committed-newer');
  lateRosterGate.resolve({ default: 'late-stale-roster', managers: [{ id: 'late-stale-roster', name: 'Late Stale' }] });
  await lateRoster;
  assert.equal(model.rosterDefaultId, 'committed-newer', 'late older refreshManagerRoster must be dropped after newer commit');
});

// ---------------------------------------------------------------------------
// 5. Bounded 64-seed randomized startup-waterfall concurrency model (REVIEW.md:56-61)
//    - Real `hello` frame path (zero manual recordManagersProbe injection!)
//    - Strict per-selection vault/getMany overlap tracking
//    - No swallowed unexpected errors
//    - Exercises queued external profiles writes, slow machines vs refreshManagerRoster,
//      and chunk-2 getMany hub retirement
// ---------------------------------------------------------------------------

test('64-seed randomized startup-waterfall concurrency model: real hello path, queued external writes, slow machines & chunk-2 retirement', async t => {
  const openLocal = localStoreDatabase(t);
  const coverage = {
    noopSaveSkipped: 0,
    mutatedSaveWritten: 0,
    failedSaveRetried: 0,
    queuedExternalWriteProtected: 0,
    vaultOverlappedWithReads: 0,
    restoreSshOverlapped: 0,
    staleSelectAborted: 0,
    realHelloProbeReused: 0,
    staleProbeRejected: 0,
    parallelMachinesManagersOverlap: 0,
    slowMachinesManagerPreserved: 0,
    reverseOrderRefreshWins: 0,
    chunk2RetiredGetManyDropped: 0
  };
  const oracleViolations = [];

  for (let seed = 1; seed <= 64; seed++) {
    const rng = mulberry32(seed * 7919 + 31);
    const local = await openLocal(`waterfall_seed_${seed}.db`);
    const pA = makeProfile('hub-a', 'Hub A', 'work');
    const pB = makeProfile('hub-b', 'Hub B', 'home');

    // Seed initial canonical state + hub metadata keys.
    const seeder = new ClientModel(local);
    seeder.profiles = [pA, pB];
    seeder.profile = pA;
    seeder.ready = true;
    await seeder.saveProfiles();
    await local.put('xiaoyi:["hub-a",""]:hub-modules', JSON.stringify({ hasMarker: true, published: ['module.todos'] }));
    await local.put('xiaoyi:["hub-b",""]:hub-modules', JSON.stringify({ hasMarker: true, published: ['module.knowledge'] }));
    await local.put('agents-introduced-unread-hint-dismissed', '1');
    stopClientTimers(seeder);

    let diskProfilePuts = 0;
    let injectNextPutFailure = false;
    const activeGetManyGates = [];
    const activeVaultProfiles = new Set();
    const origPut = local.put.bind(local);
    const origGetMany = local.getMany.bind(local);

    local.put = async (key, value, expectedEpoch) => {
      if (key === 'profiles') {
        diskProfilePuts++;
        if (injectNextPutFailure) {
          injectNextPutFailure = false;
          throw new Error(`seed_${seed}_disk_busy`);
        }
      }
      return origPut(key, value, expectedEpoch);
    };
    local.getMany = async keys => {
      const ownerMatch = keys.find(k => k.startsWith('xiaoyi:["'));
      const ownerId = ownerMatch ? JSON.parse(ownerMatch.slice('xiaoyi:'.length, ownerMatch.lastIndexOf(':')))[0] : '';
      // Per-selection overlap check: verify THAT SAME selection's vaultPrefetch is already in flight
      // when its LocalStore.getMany() starts!
      if (ownerId && activeVaultProfiles.has(ownerId)) {
        coverage.vaultOverlappedWithReads++;
      }
      const gate = Promise.withResolvers();
      const entry = { ownerId, keys, gate, active: true };
      activeGetManyGates.push(entry);
      try {
        await gate.promise;
        return await origGetMany(keys);
      } finally {
        entry.active = false;
      }
    };

    const model = new ClientModel(local);
    model.foreground = false;
    model.refreshPhoneList = model.refreshAgentsDisplay = model.refreshTurnChangesSettings =
      model.refreshTodayTokens = model.refreshNavigation = async () => {};
    model.readInteractionSnapshot = async () => [];
    model.failure = err => oracleViolations.push(`seed ${seed}: unexpected model.failure(${err?.message || err})`);

    await model.initialize({});
    model.foreground = true;

    // 5A: Canonical no-op saveProfiles must skip SQLite write.
    const beforeNoopPuts = diskProfilePuts;
    await model.saveProfiles();
    if (diskProfilePuts === beforeNoopPuts) coverage.noopSaveSkipped++;
    else oracleViolations.push(`seed ${seed}: canonical no-op saveProfiles unexpectedly wrote to SQLite`);

    // 5B: Mutated write + failed-write non-poisoning + queued external profiles write protection (P1 #3).
    const mutateName = `Hub A s${seed}`;
    model.profiles[0].name = mutateName;
    if (rng() < 0.65) {
      injectNextPutFailure = true;
      let threw = false;
      try { await model.saveProfiles(); } catch (_) { threw = true; }
      if (!threw) oracleViolations.push(`seed ${seed}: injected put failure did not reject`);
      const beforeRetry = diskProfilePuts;
      await model.saveProfiles();
      if (diskProfilePuts === beforeRetry + 1) coverage.failedSaveRetried++;
      else oracleViolations.push(`seed ${seed}: failed saveProfiles poisoned cache and skipped retry`);
    } else {
      const beforeMut = diskProfilePuts;
      await model.saveProfiles();
      if (diskProfilePuts === beforeMut + 1) coverage.mutatedSaveWritten++;
    }

    if (seed % 2 === 0) {
      // Queue a blocking write, enqueue external profiles write behind it, then call saveProfiles while STILL queued!
      const blocker = Promise.withResolvers();
      const storeRef = local.store;
      const origInsert = storeRef.insert.bind(storeRef);
      storeRef.insert = async (table, row, conflict) => {
        if (row.key === `seed-block-${seed}`) await blocker.promise;
        return origInsert(table, row, conflict);
      };
      const holdJob = origPut(`seed-block-${seed}`, '1');
      await settle();
      const extJob = origPut('profiles', JSON.stringify({ profiles: [], active: 'external-queued' }));
      const beforeQueuedSave = diskProfilePuts;
      const saveJob = model.saveProfiles();
      await settle();
      blocker.resolve();
      await Promise.all([holdJob, extJob, saveJob]);
      storeRef.insert = origInsert;
      if (diskProfilePuts === beforeQueuedSave + 1) coverage.queuedExternalWriteProtected++;
      else oracleViolations.push(`seed ${seed}: queued external write failed to prevent no-op skip`);
    }
    const persisted = JSON.parse(await local.get('profiles'));
    if (persisted.profiles[0]?.name !== mutateName) {
      oracleViolations.push(`seed ${seed}: final disk profiles lost name ${mutateName}`);
    }

    // 5C: Real selectProfile -> real hello -> real hydrateSessionListAfterHello!
    // Track vault/getMany overlap strictly per-selection (same profileId active in getMany).
    const vaultGates = [];
    const restoreGates = [];
    const sshBindGates = [];
    const activeRestoreProfiles = new Set();

    model.connection.vault = {
      async get(profileId, onAccess) {
        activeVaultProfiles.add(profileId);
        const gate = Promise.withResolvers();
        vaultGates.push({ profileId, gate, onAccess });
        try {
          const val = await gate.promise;
          onAccess?.(undefined);
          return val;
        } finally {
          activeVaultProfiles.delete(profileId);
        }
      }
    };
    const origRestore = model.connection.host.restoreSnapshot.bind(model.connection.host);
    model.connection.host.restoreSnapshot = async (gen, scope) => {
      const profileId = JSON.parse(scope)[0];
      activeRestoreProfiles.add(profileId);
      const gate = Promise.withResolvers();
      restoreGates.push({ profileId, gate });
      try {
        await gate.promise;
        return await origRestore(gen, scope);
      } finally {
        activeRestoreProfiles.delete(profileId);
      }
    };
    model.ssh.bind = async client => {
      const profileId = client.profile.id;
      if (activeRestoreProfiles.has(profileId)) coverage.restoreSshOverlapped++;
      const gate = Promise.withResolvers();
      sshBindGates.push(gate);
      await gate.promise;
    };
    model.ssh.acquire = async () => undefined;
    model.connection.host.connectHubSocket = async socket => {
      socket.hello = () => true;
      return true;
    };

    const switchMidFlight = rng() < 0.6;
    const inflightHttp = [];
    const reqCounts = { probeManagers: 0, refreshManagers: 0, sessions: 0, assistant: 0, machines: 0 };
    let inHelloPhase = false;
    let managerReplySeq = 0;

    globalThis.clientTestRequest = async path => {
      if (!inHelloPhase) {
        if (path === '/api/v1/managers') {
          reqCounts.probeManagers++;
          const cur = model.profile;
          return JSON.stringify({
            default: cur.manager,
            managers: [{ id: cur.manager, name: cur.id }]
          });
        }
        return '{}';
      }
      const gate = Promise.withResolvers();
      let kind = 'other';
      if (path.startsWith('/api/v1/sessions')) { kind = 'sessions'; reqCounts.sessions++; }
      else if (path === '/api/v1/assistant') { kind = 'assistant'; reqCounts.assistant++; }
      else if (path === '/api/v1/machines') { kind = 'machines'; reqCounts.machines++; }
      else if (path === '/api/v1/managers') { kind = 'managers'; reqCounts.refreshManagers++; }
      inflightHttp.push({ kind, gate, seq: kind === 'managers' ? ++managerReplySeq : 0 });
      return JSON.stringify(await gate.promise);
    };

    let doneA = false, doneB = false;
    const jobA = model.selectProfile(model.profiles[0]).catch(err => {
      if (err?.message !== 'stale_vault_cancelled') {
        oracleViolations.push(`seed ${seed}: unexpected selectProfile(A) error: ${err?.message || err}`);
      }
    }).finally(() => { doneA = true; });
    await settle();

    let jobB = Promise.resolve();
    if (switchMidFlight) {
      if (rng() < 0.5 && activeGetManyGates.length > 0) {
        activeGetManyGates.shift().gate.resolve();
        await settle();
      }
      jobB = model.selectProfile(model.profiles[1]).catch(err => {
        oracleViolations.push(`seed ${seed}: unexpected selectProfile(B) error: ${err?.message || err}`);
      }).finally(() => { doneB = true; });
      await settle();
    } else {
      doneB = true;
    }

    let drainSteps = 0;
    while (!doneA || !doneB || activeGetManyGates.length > 0 || vaultGates.length > 0 || restoreGates.length > 0 || sshBindGates.length > 0) {
      if (++drainSteps > 200) throw new Error(`seed ${seed}: startup drain deadlocked`);
      const pools = [];
      if (activeGetManyGates.length > 0) pools.push('getMany');
      if (vaultGates.length > 0) pools.push('vault');
      if (restoreGates.length > 0) pools.push('restore');
      if (sshBindGates.length > 0) pools.push('ssh');
      if (pools.length === 0) { await settle(); continue; }
      const pick = pools[Math.floor(rng() * pools.length)];
      if (pick === 'getMany') {
        activeGetManyGates.splice(Math.floor(rng() * activeGetManyGates.length), 1)[0].gate.resolve();
      } else if (pick === 'vault') {
        const item = vaultGates.splice(Math.floor(rng() * vaultGates.length), 1)[0];
        if (switchMidFlight && item.profileId === 'hub-a' && rng() < 0.35) {
          item.gate.reject(new Error('stale_vault_cancelled'));
        } else {
          item.gate.resolve(`token-${item.profileId}`);
        }
      } else if (pick === 'restore') {
        restoreGates.splice(Math.floor(rng() * restoreGates.length), 1)[0].gate.resolve();
      } else if (pick === 'ssh') {
        sshBindGates.splice(Math.floor(rng() * sshBindGates.length), 1)[0].resolve();
      }
      await settle();
    }
    await Promise.allSettled([jobA, jobB]);

    const expectedProfile = switchMidFlight ? 'hub-b' : 'hub-a';
    const expectedModule = switchMidFlight ? 'module.knowledge' : 'module.todos';
    if (switchMidFlight && reqCounts.probeManagers === 1) coverage.staleSelectAborted++;
    if (model.profile.id !== expectedProfile) {
      oracleViolations.push(`seed ${seed}: expected active profile ${expectedProfile}, got ${model.profile.id}`);
    }
    if (!(model.rememberedHubModules || []).includes(expectedModule)) {
      oracleViolations.push(`seed ${seed}: rememberedHubModules drifted for ${expectedProfile}`);
    }

    // 5D: Trigger REAL `hello` frame -> real `resetRefreshThrottles(gen, scope, admitted)` -> `hydrateSessionListAfterHello`!
    inHelloPhase = true;
    // 0: real hello reuses selectProfile probe
    // 1: replaceTransport invalidates probe
    // 2: forward race — slow machines + newer refreshManagerRoster() wins over older refreshCurrent()
    // 3: reverse race — older in-flight refreshManagerRoster() publishes during slow machines, newer refreshCurrent() wins!
    const scenario = seed % 4;
    let olderReverseRosterJob = Promise.resolve();
    let olderReverseReq = null;
    if (scenario === 1) {
      // Simulate reconnect transport handoff before hello arrives -> probe MUST be invalidated!
      model.repository.replaceTransport({
        hello() { return true; },
        close() {},
        send() { return true; },
        async request(path) { return globalThis.clientTestRequest(path); }
      });
    } else if (scenario === 2) {
      // Clear probe via markRosterRefreshDirty so hello runs parallel machines + managers, then race newer refreshManagerRoster!
      model.sessionStore.markRosterRefreshDirty();
    } else if (scenario === 3) {
      // Clear probe and start an OLDER refreshManagerRoster() BEFORE hello's refreshCurrent() starts!
      model.sessionStore.markRosterRefreshDirty();
      model.connected = true;
      olderReverseRosterJob = model.refreshManagerRoster();
      await settle();
      const idx = inflightHttp.findIndex(r => r.kind === 'managers');
      if (idx >= 0) olderReverseReq = inflightHttp.splice(idx, 1)[0];
    }

    model.event(JSON.stringify({
      type: 'hello',
      hub_id: model.profile.hubId,
      server_version: '1.3.0',
      features: ['managers']
    }));

    let phase2Observed = false;
    let rosterRaceTriggered = false;
    let rosterRaceJob = Promise.resolve();
    let expectedRosterDefault = scenario === 3 ? `fresher-rev-${seed}` : model.profile.manager;
    let helloDrain = 0;

    while ((!model.sessionsReady || model.busy || inflightHttp.length > 0) && ++helloDrain <= 120) {
      if (inflightHttp.length === 0) { await settle(); continue; }
      if (!phase2Observed && reqCounts.machines === 1) {
        phase2Observed = true;
        const expectedRefreshMgrCount = scenario === 3 ? 2 : 1;
        if (scenario === 0) {
          if (reqCounts.refreshManagers === 0) coverage.realHelloProbeReused++;
          else oracleViolations.push(`seed ${seed}: real hello failed to reuse fresh selectProfile managers probe`);
        } else if (scenario === 1) {
          if (reqCounts.refreshManagers === 1) {
            coverage.staleProbeRejected++;
            coverage.parallelMachinesManagersOverlap++;
          } else {
            oracleViolations.push(`seed ${seed}: replaced transport hello wrongly reused old managers probe`);
          }
        } else if (scenario === 2 || scenario === 3) {
          if (reqCounts.refreshManagers === expectedRefreshMgrCount) {
            coverage.parallelMachinesManagersOverlap++;
          } else {
            oracleViolations.push(`seed ${seed} scenario ${scenario}: expected ${expectedRefreshMgrCount} managers reqs alongside machines, got ${reqCounts.refreshManagers}`);
          }
        }
      }

      // Scenario 2 (forward race): resolve refreshCurrent's older managers FIRST while holding machines, then run newer refreshManagerRoster()!
      if (scenario === 2 && phase2Observed && !rosterRaceTriggered) {
        const mgrIdx = inflightHttp.findIndex(r => r.kind === 'managers');
        if (mgrIdx >= 0) {
          rosterRaceTriggered = true;
          const staleMgrReq = inflightHttp.splice(mgrIdx, 1)[0];
          staleMgrReq.gate.resolve({ default: 'stale-parallel', managers: [{ id: 'stale-parallel', name: 'Stale' }] });
          await settle();
          expectedRosterDefault = `newer-race-${seed}`;
          rosterRaceJob = model.refreshManagerRoster();
          await settle();
          const freshMgrIdx = inflightHttp.findIndex(r => r.kind === 'managers');
          if (freshMgrIdx >= 0) {
            const freshMgrReq = inflightHttp.splice(freshMgrIdx, 1)[0];
            freshMgrReq.gate.resolve({ default: expectedRosterDefault, managers: [{ id: expectedRosterDefault, name: 'Newer' }] });
          }
          await rosterRaceJob;
          continue;
        }
      }

      // Scenario 3 (reverse race): resolve older in-flight refreshManagerRoster() while newer refreshCurrent() awaits slow machines!
      if (scenario === 3 && phase2Observed && !rosterRaceTriggered && olderReverseReq) {
        const newerMgrIdx = inflightHttp.findIndex(r => r.kind === 'managers');
        if (newerMgrIdx >= 0) {
          rosterRaceTriggered = true;
          // Resolve newer refreshCurrent's managers first (still waiting on slow machines), THEN publish older refreshManagerRoster!
          const newerMgrReq = inflightHttp.splice(newerMgrIdx, 1)[0];
          newerMgrReq.gate.resolve({ default: expectedRosterDefault, managers: [{ id: expectedRosterDefault, name: 'Fresher' }] });
          await settle();
          olderReverseReq.gate.resolve({ default: `older-rev-${seed}`, managers: [{ id: `older-rev-${seed}`, name: 'Older' }] });
          olderReverseReq = null;
          await olderReverseRosterJob;
          continue;
        }
      }

      const idx = Math.floor(rng() * inflightHttp.length);
      const req = inflightHttp.splice(idx, 1)[0];
      if (req.kind === 'sessions') req.gate.resolve({ sessions: [] });
      else if (req.kind === 'assistant') req.gate.resolve({ conversations: [] });
      else if (req.kind === 'machines') req.gate.resolve({ machines: [{ id: `mac-${seed}`, name: 'Studio' }] });
      else if (req.kind === 'managers') req.gate.resolve({ default: expectedRosterDefault, managers: [{ id: expectedRosterDefault, name: 'Fresh' }] });
      else req.gate.resolve({});
      await settle();
    }
    if (olderReverseReq) {
      olderReverseReq.gate.resolve({ default: `older-rev-${seed}`, managers: [{ id: `older-rev-${seed}`, name: 'Older' }] });
      olderReverseReq = null;
    }
    await Promise.all([rosterRaceJob, olderReverseRosterJob]);

    // P1 #2: Strict quiescence & hydration oracle assertions (never silently expire the drain!).
    if (helloDrain > 120) oracleViolations.push(`seed ${seed}: hello drain hit step limit (>120)`);
    if (inflightHttp.length !== 0) oracleViolations.push(`seed ${seed}: ${inflightHttp.length} pending HTTP request(s) left after drain`);
    if (!model.sessionsReady) oracleViolations.push(`seed ${seed}: active online session failed to hydrate (sessionsReady=false)`);
    if (model.busy) oracleViolations.push(`seed ${seed}: model.busy stuck true after quiescence`);
    if (!phase2Observed) oracleViolations.push(`seed ${seed}: hello hydration never reached Phase 2`);

    if (scenario === 2) {
      if (model.rosterDefaultId === expectedRosterDefault) coverage.slowMachinesManagerPreserved++;
      else oracleViolations.push(`seed ${seed}: forward race let stale managers overwrite ${expectedRosterDefault} with ${model.rosterDefaultId}`);
    } else if (scenario === 3) {
      if (model.rosterDefaultId === expectedRosterDefault) coverage.reverseOrderRefreshWins++;
      else oracleViolations.push(`seed ${seed}: reverse race let older refreshManagerRoster beat newer refreshCurrent (${expectedRosterDefault} vs ${model.rosterDefaultId})`);
    }

    // 5E: Exercise multi-chunk (>200 keys) getMany with hub retirement during chunk 2 on every 16th seed!
    if (seed % 16 === 0) {
      const hubTag = `retire-c2-${seed}`;
      const retiredKey = `xiaoyi:[${JSON.stringify(hubTag)},""]:hub-modules`;
      await origPut(retiredKey, '{"hasMarker":true,"published":["module.old"]}');
      const fillerKeys = [];
      for (let k = 0; k < 205; k++) {
        const fk = `c2.${seed}.${k}`;
        fillerKeys.push(fk);
        await origPut(fk, `v${k}`);
      }
      const storeRef = local.store;
      const realQ = storeRef.querySql.bind(storeRef);
      let chunkNum = 0;
      storeRef.querySql = async (sql, args) => {
        const rs = realQ(sql, args);
        if (sql.includes('WHERE key IN')) {
          chunkNum++;
          if (chunkNum === 2) await local.purgeHub(hubTag);
        }
        return rs;
      };
      try {
        const got = await origGetMany([retiredKey, ...fillerKeys, 'agents-introduced-unread-hint-dismissed']);
        if (chunkNum === 2 && !got.has(retiredKey) && got.get('agents-introduced-unread-hint-dismissed') === '1') {
          coverage.chunk2RetiredGetManyDropped++;
        } else {
          oracleViolations.push(`seed ${seed}: chunk-1 key ${retiredKey} leaked after chunk-2 retirement`);
        }
      } finally {
        storeRef.querySql = realQ;
      }
    }

    stopClientTimers(model);
  }

  delete globalThis.clientTestRequest;
  assert.deepEqual(oracleViolations, [], `oracle violations:\n${oracleViolations.join('\n')}`);
  for (const [metric, count] of Object.entries(coverage)) {
    assert.ok(count > 0, `anti-vacuity: expected ${metric} > 0 across 64 seeds, got ${count}`);
  }
});

// ---------------------------------------------------------------------------
// 6. Static contracts & governance guardrails
// ---------------------------------------------------------------------------

test('PR-P2B-2a static contracts: pure PerfTrace, named Kit imports, zero sync fileIo, ClientModel < 6000', () => {
  const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
  const perfTraceSrc = readFileSync(new URL('core/PerfTrace.ts', etsRoot), 'utf8');
  assert.equal(/^\s*import\b.*['"]@(kit|ohos)\./m.test(perfTraceSrc), false, 'PerfTrace.ts must stay pure TS with zero @kit/@ohos imports');
  assert.equal(/\b:\s*(any|unknown)\b/.test(perfTraceSrc), false, 'PerfTrace.ts must not use any/unknown');

  const monitorSrc = readFileSync(new URL('platform/HarmonyPerfMonitor.ets', etsRoot), 'utf8');
  assert.equal(/import\s+\*\s+as\s+\w+\s+from\s+['"]@kit\./.test(monitorSrc), false,
    'P0: HarmonyPerfMonitor.ets must NEVER use namespace import for @kit.* modules');

  for (const rel of [
    'core/PerfTrace.ts',
    'platform/LocalStore.ets',
    'platform/HarmonyPerfMonitor.ets',
    'models/ClientConnectionController.ets',
    'models/ClientSessionStore.ets'
  ]) {
    const src = readFileSync(new URL(rel, etsRoot), 'utf8');
    assert.equal(/fileIo\.\w+Sync\b/.test(src), false, `${rel} must contain zero fileIo.*Sync calls`);
  }

  const clientModelLines = readFileSync(new URL('models/ClientModel.ets', etsRoot), 'utf8').split('\n').length;
  assert.ok(clientModelLines < 6000, `ClientModel.ets must remain < 6000 lines (got ${clientModelLines})`);
});
