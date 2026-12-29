import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { DatabaseSync } from 'node:sqlite';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
const readEts = (rel) => readFileSync(new URL(rel, etsRoot), 'utf8');

// Pure-TS core modules
const { SharedMinuteTicker } = await import('../entry/src/main/ets/core/SharedMinuteTicker.ts');
const { deviceLookPalette } = await import('../entry/src/main/ets/core/DeviceLook.ts');

// Shared test hooks for loading real .ets / .ts platform & model modules with minimal SDK stubs
let mockFileIo = {};
let mockBundleManager = {
  BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0, GET_BUNDLE_INFO_WITH_APPLICATION: 1 },
  getBundleInfoForSelfSync: () => ({ name: 'com.test.app', versionName: '1.0.0', versionCode: 100, appInfo: { debug: false } }),
  getBundleInfoForSelf: async () => ({ name: 'com.test.app', versionName: '1.0.0', versionCode: 100, appInfo: { debug: false } })
};
let mockPreferences = {};
let mockAudio = {};

globalThis.__p1Test = {
  get fileIo() { return mockFileIo; },
  get bundleManager() { return mockBundleManager; },
  get preferences() { return mockPreferences; },
  get audio() { return mockAudio; }
};

let rLookCount = 0;
globalThis.$r = (name) => {
  rLookCount++;
  return { resource: name };
};

const hooks = registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'p1-kit:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/LookTheme.ets') && specifier === '../models/DeviceLook') {
      return { url: 'p1-stub:DeviceLookModel', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/ActiveRecordingsStore.ets') && specifier === '../platform/HubTransport') {
      return { url: 'p1-stub:HubTransport', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/NativeRecording.ets') && specifier === './MeetingAudioNetwork') {
      return { url: 'p1-stub:MeetingAudioNetwork', shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'p1-stub:DeviceLookModel') {
      return { format: 'module', shortCircuit: true, source: 'export class DeviceLook {}' };
    }
    if (url === 'p1-stub:HubTransport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export class HttpFailure extends Error { constructor(status = 0, code = "") { super(code); this.status = status; this.code = code; } }'
      };
    }
    if (url === 'p1-stub:MeetingAudioNetwork') {
      return { format: 'module', shortCircuit: true, source: 'export const meetingAudioNetwork = {};' };
    }
    if (url.startsWith('p1-kit:')) {
      const kit = url.slice('p1-kit:'.length);
      if (kit === '@kit.CoreFileKit') {
        return { format: 'module', shortCircuit: true, source: 'export const fileIo = new Proxy({}, { get(_, k) { return globalThis.__p1Test.fileIo[k]; } });' };
      }
      if (kit === '@kit.AbilityKit') {
        return {
          format: 'module',
          shortCircuit: true,
          source: `
            export const common = {};
            export const abilityAccessCtrl = {};
            export const Permissions = {};
            export const AbilityConstant = {};
            export const appMemoryOptimizer = {};
            export const bundleManager = new Proxy({}, { get(_, k) { return globalThis.__p1Test.bundleManager[k]; } });
          `
        };
      }
      if (kit === '@kit.ArkData') {
        return {
          format: 'module',
          shortCircuit: true,
          source: `
            export const relationalStore = { SecurityLevel: { S3: 3 } };
            export const preferences = new Proxy({}, { get(_, k) { return globalThis.__p1Test.preferences[k]; } });
          `
        };
      }
      if (kit === '@kit.AudioKit') {
        return { format: 'module', shortCircuit: true, source: 'export const audio = new Proxy({}, { get(_, k) { return globalThis.__p1Test.audio[k]; } });' };
      }
      if (kit === '@kit.CoreSpeechKit') {
        return { format: 'module', shortCircuit: true, source: 'export const speechRecognizer = {}; export const textToSpeech = {};' };
      }
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class FrameCallback {}
          export const UIContext = {}, window = {}, displaySync = {}, hiAppEvent = {}, hidebug = {}, hilog = { info() {}, warn() {}, error() {}, debug() {} };
          export const systemDateTime = {}, taskpool = { Task: class { constructor(fn){ this.fn = fn; } }, execute: t => t.fn() };
          export const util = { generateRandomUUID: () => 'uuid-1' };
        `
      };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '')
        .replace(/@Concurrent\s*/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const bootstrap = await import('../entry/src/main/ets/models/ClientBootstrap.ets');
const { IndexedArchiveStore, setIndexedArchiveRdbFactoryForTest } = await import('../entry/src/main/ets/platform/IndexedArchiveStore.ets');
const { HarmonyPerfMonitor, DEFAULT_FRAME_WINDOW_IDLE_MS } = await import('../entry/src/main/ets/platform/HarmonyPerfMonitor.ets');
const { NativeMemoryOptimizer } = await import('../entry/src/main/ets/platform/NativeMemoryOptimizer.ets');
const { nativeLookTheme, nativeMessageTheme, systemLookTheme, clearLookThemeCachesForTest } = await import('../entry/src/main/ets/design/LookTheme.ets');
const { ActiveRecordingsStore } = await import('../entry/src/main/ets/models/ActiveRecordingsStore.ets');
const { NativeRecording } = await import('../entry/src/main/ets/platform/NativeRecording.ets');
const { sandboxShareSize, validHandoffFiles } = await import('../entry/src/main/ets/platform/ShareFileAccess.ets');
const bundleCache = await import('../entry/src/main/ets/platform/BundleInfoCache.ts');
const { NativeTemplateStore } = await import('../entry/src/main/ets/platform/NativeTemplateStore.ets');
const { Wire, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
hooks.deregister();

function createSqliteAdapter(db, counters = { closes: 0, creates: 0 }) {
  return {
    async executeSql(sql, bindArgs = []) {
      if (/^CREATE\s+(TABLE|INDEX|VIRTUAL)/i.test(sql.trim())) counters.creates++;
      if (!bindArgs || bindArgs.length === 0) {
        db.exec(sql);
        return;
      }
      db.prepare(sql).run(...bindArgs);
    },
    async querySql(sql, bindArgs = []) {
      const rows = db.prepare(sql).all(...(bindArgs || []));
      let index = -1;
      const valuesAt = (row) => (row ? Object.values(row) : []);
      return {
        goToFirstRow() {
          if (rows.length === 0) return false;
          index = 0;
          return true;
        },
        goToNextRow() {
          if (index + 1 >= rows.length) return false;
          index += 1;
          return true;
        },
        getString(col) {
          const v = valuesAt(rows[index])[col];
          return v === null || v === undefined ? '' : String(v);
        },
        getLong(col) {
          const v = valuesAt(rows[index])[col];
          return typeof v === 'number' ? Math.trunc(v) : Number(v || 0);
        },
        close() {}
      };
    },
    beginTransaction() { db.exec('BEGIN IMMEDIATE'); },
    commit() { db.exec('COMMIT'); },
    rollBack() { db.exec('ROLLBACK'); },
    async close() { counters.closes++; }
  };
}

// ============================================================================
// 1. IndexedArchiveStore lazy open/close races & schema-version DDL skip
// ============================================================================

test('IndexedArchiveStore coalesces concurrent ensureOpen, lazily opens on search/index, and fences open vs close races', async (t) => {
  const db = new DatabaseSync(':memory:');
  const counters = { closes: 0, creates: 0, factoryCalls: 0 };
  let openGate = Promise.withResolvers();
  t.after(() => {
    setIndexedArchiveRdbFactoryForTest(undefined);
    db.close();
  });

  setIndexedArchiveRdbFactoryForTest(async () => {
    counters.factoryCalls++;
    await openGate.promise;
    return createSqliteAdapter(db, counters);
  });

  const store = new IndexedArchiveStore('test_lazy_open.db');
  assert.equal(store.isOpen(), false);
  assert.equal(store.canOpen(), true);

  // Concurrent ensureOpen() calls coalesce into a single DB open.
  const p1 = store.ensureOpen();
  const p2 = store.ensureOpen();
  openGate.resolve();
  assert.deepEqual(await Promise.all([p1, p2]), [true, true]);
  assert.equal(counters.factoryCalls, 1);
  assert.equal(store.isOpen(), true);
  assert.ok(counters.creates >= 7, 'first open creates tables, indexes, and FTS5');

  const scope = store.scopeFor('hub-lazy', 'mgr');
  await store.indexConversations(scope, [
    { id: 'c1', title: 'Cold start telemetry', summary: 'Deferred archive DB', updatedAt: 1000 }
  ]);
  await store.close();
  assert.equal(store.isOpen(), false);
  assert.equal(store.isClosed(), true);
  assert.equal(counters.closes, 1);

  // Closed fence (P1): after explicit close(), lazy ensureOpen()/search() MUST NOT reopen DB!
  assert.equal(await store.ensureOpen(), false, 'ensureOpen must fail closed after close()');
  assert.equal(store.isOpen(), false);
  assert.deepEqual(await store.search(scope, 'Cold start'), []);

  // Explicit open() re-arms the store; PRAGMA user_version = 1 + schema check skips redundant DDL.
  counters.creates = 0;
  openGate = Promise.withResolvers();
  openGate.resolve();
  await store.open();
  assert.equal(store.isOpen(), true);
  assert.equal(store.isClosed(), false);
  assert.equal(counters.creates, 0, 'reopening initialized DB must skip redundant DDL');
  const hits = await store.search(scope, 'Cold start');
  assert.equal(hits.length, 1);
  assert.equal(hits[0].refId, 'c1');

  // Race 1: close() called while open() is still awaiting DB creation must close the orphaned handle
  // and leave store closed.
  await store.close();
  const closesBeforeRace = counters.closes;
  openGate = Promise.withResolvers();
  const racingOpen = store.open();
  const closing = store.close();
  openGate.resolve();
  await Promise.all([racingOpen, closing]);
  assert.equal(store.isOpen(), false, 'store must remain closed when close() races in-flight open()');
  assert.equal(counters.closes, closesBeforeRace + 1, 'orphaned DB handle from cancelled open must be closed');

  // Race 2 (P2): close() awaiting an older pendingOpen must NOT close a newer db2 started by a concurrent open().
  const gate1 = Promise.withResolvers();
  const gate2 = Promise.withResolvers();
  let callNum = 0;
  const closedInstances = [];
  setIndexedArchiveRdbFactoryForTest(async () => {
    const id = ++callNum;
    if (id === 1) await gate1.promise;
    else await gate2.promise;
    const adapter = createSqliteAdapter(db, counters);
    const origClose = adapter.close.bind(adapter);
    adapter.close = async () => { closedInstances.push(id); await origClose(); };
    return adapter;
  });
  const open1 = store.open();
  const close1 = store.close();
  const open2 = store.open();
  gate2.resolve();
  await open2;
  assert.equal(store.isOpen(), true, 'concurrent open2 must succeed');
  gate1.resolve();
  await Promise.all([open1, close1]);
  assert.equal(store.isOpen(), true, 'close1 awaiting stale open1 must NOT close newly opened db2');
  assert.deepEqual(closedInstances, [1], 'only stale db1 must be closed');
  await store.close();
});

test('Astra R3 P1 repro: purgeHub during deferred cold start opens archive on demand before shutdown and fails closed if archive cannot open', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const db = new DatabaseSync(':memory:');
  t.after(() => {
    setIndexedArchiveRdbFactoryForTest(undefined);
    db.close();
  });

  // 1. Seed persona_archive.db with archived data for forgotten hub and an unrelated hub.
  setIndexedArchiveRdbFactoryForTest(async () => createSqliteAdapter(db));
  const seed = new IndexedArchiveStore('persona_archive.db');
  await seed.open();
  const hubScope = seed.scopeFor('hub-forgotten', 'mgr');
  const keepScope = seed.scopeFor('hub-keep', 'mgr');
  await seed.indexConversations(hubScope, [
    { id: 'secret-1', title: 'Forgotten Hub Secret', summary: 'Must vanish before 1500ms shutdown', updatedAt: 1000 }
  ]);
  await seed.indexConversations(keepScope, [
    { id: 'keep-1', title: 'Active Hub Notes', summary: 'Stays intact', updatedAt: 1001 }
  ]);
  await seed.close();

  // 2. Simulate cold start with hub-cleanup pending and archiveStore.open deferred by 1500ms.
  const localKv = new Map([['hub-cleanup', JSON.stringify([{ id: 'hub-forgotten', hubId: 'hub-forgotten' }])]]);
  const archive = new IndexedArchiveStore('persona_archive.db');
  archive.bindContext({});
  let deferredOpenFired = 0;

  const phase = await bootstrap.executeColdStartStages({
    openStore: async () => {},
    readQuestionCardHeight: async () => '',
    readPreferences: async () => '{}',
    readProfiles: async () => '{}',
    restoreCleanup: async () => {},
    initializeNotifications: async () => {},
    warmBackgroundCaches: () => {},
    openArchiveStore: async () => {
      deferredOpenFired++;
      await archive.open({});
    }
  });

  // retryCleanup runs immediately (< 1500ms) while deferred archive open has NOT fired yet.
  assert.equal(deferredOpenFired, 0);
  const cleanupList = JSON.parse(localKv.get('hub-cleanup'));
  for (const item of cleanupList) {
    await archive.purgeHub(item.hubId);
  }
  localKv.set('hub-cleanup', JSON.stringify([]));

  // Immediately shutdown BEFORE the 1500ms deferred open timer fires (cancelling deferred open).
  phase.cancelDeferred();
  await archive.close();
  t.mock.timers.tick(5000);
  assert.equal(deferredOpenFired, 0, 'deferred 1500ms archive open timer must stay cancelled after shutdown');

  // 3. Reopen a fresh IndexedArchiveStore after restart and assert 0 rows & 0 search hits remain.
  const restarted = new IndexedArchiveStore('persona_archive.db');
  await restarted.open();
  const rowsAfterRestart = db.prepare("SELECT COUNT(*) AS n FROM archive_conversations WHERE id = 'secret-1'").get().n;
  const ftsAfterRestart = db.prepare("SELECT COUNT(*) AS n FROM archive_fts WHERE ref_id = 'secret-1'").get().n;
  const searchHitsAfterRestart = await restarted.search(hubScope, 'Forgotten Hub Secret');
  const keepHits = await restarted.search(keepScope, 'Active Hub Notes');
  assert.equal(rowsAfterRestart, 0, 'forgotten hub SQLite rows must be purged before early shutdown');
  assert.equal(ftsAfterRestart, 0, 'forgotten hub FTS rows must be purged before early shutdown');
  assert.equal(searchHitsAfterRestart.length, 0, 'forgotten hub must return 0 search hits after restart');
  assert.equal(keepHits.length, 1, 'unrelated hub must stay searchable');
  await restarted.close();

  // 4. Sub-case 2: if ensureOpen() fails during purgeHub(), purgeHub MUST reject so hub-cleanup is retained for retry.
  setIndexedArchiveRdbFactoryForTest(async () => { throw new Error('disk_locked'); });
  const failingArchive = new IndexedArchiveStore('persona_archive.db');
  failingArchive.bindContext({});
  const retryKv = new Map([['hub-cleanup', JSON.stringify([{ id: 'hub-keep', hubId: 'hub-keep' }])]]);
  let cleanupFailed = false;
  try {
    await failingArchive.purgeHub('hub-keep');
  } catch (err) {
    cleanupFailed = true;
    assert.match(String(err), /archive_unavailable/);
  }
  assert.equal(cleanupFailed, true, 'purgeHub must fail closed when boundContext is set and archive cannot open');
  if (!cleanupFailed) retryKv.set('hub-cleanup', JSON.stringify([]));
  assert.equal(JSON.parse(retryKv.get('hub-cleanup')).length, 1, 'hub-cleanup must be retained for retry on archive failure');
});

test('ClientBootstrap defers non-critical archive/notification/cache tasks and cancelDeferred cancels pending timers on shutdown', async (t) => {
  const scheduled = [];
  let archiveCalls = 0;
  let notifCalls = 0;
  let warmCalls = 0;
  const result = await bootstrap.executeColdStartStages({
    openStore: async () => {},
    readQuestionCardHeight: async () => '0.4',
    readPreferences: async () => '{"style":"glass"}',
    readProfiles: async () => '{"active":"p1"}',
    restoreCleanup: async () => {},
    initializeNotifications: async () => { notifCalls++; throw new Error('notif_late_fail'); },
    warmBackgroundCaches: () => { warmCalls++; throw new Error('warm_late_fail'); },
    openArchiveStore: async () => { archiveCalls++; throw new Error('archive_late_fail'); },
    scheduleDeferred: (task, delayMs, taskName) => scheduled.push({ task, delayMs, taskName })
  });
  assert.equal(result.questionCardHeight, '0.4');
  assert.equal(result.failedTasks.length, 0);
  assert.equal(archiveCalls, 0);
  assert.deepEqual(scheduled.map((s) => s.taskName), ['notifications', 'warmBackgroundCaches', 'archiveStore']);
  assert.equal(typeof result.cancelDeferred, 'function');
  // Firing deferred tasks swallows rejections cleanly and reports failed task names via deferredDone.
  for (const item of scheduled) item.task();
  const deferredFailed = await result.deferredDone;
  assert.equal(archiveCalls, 1);
  assert.equal(notifCalls, 1);
  assert.equal(warmCalls, 1);
  assert.deepEqual(deferredFailed.sort(), ['archiveStore', 'notifications', 'warmBackgroundCaches']);

  // P1 Helium regression: cancelling deferred timers before they fire prevents notifications,
  // cache warming, and archive DB open from ever running after shutdown/teardown and resolves deferredDone.
  t.mock.timers.enable({ apis: ['setTimeout'] });
  let afterCancelCalls = 0;
  const cancelledPhase = await bootstrap.executeColdStartStages({
    openStore: async () => {},
    readQuestionCardHeight: async () => '',
    readPreferences: async () => '{}',
    readProfiles: async () => '{}',
    restoreCleanup: async () => {},
    initializeNotifications: async () => { afterCancelCalls++; },
    warmBackgroundCaches: () => { afterCancelCalls++; },
    openArchiveStore: async () => { afterCancelCalls++; }
  });
  cancelledPhase.cancelDeferred();
  assert.deepEqual(await cancelledPhase.deferredDone, [], 'cancelled deferred tasks must resolve deferredDone without hanging');
  t.mock.timers.tick(5000);
  assert.equal(afterCancelCalls, 0, 'cancelled cold-start timers must never fire after teardown');

  // P2 regression: async rejecting warmBackgroundCaches must be recorded in deferredDone with 0 unhandled rejections.
  const unhandled = [];
  const onUnhandled = (err) => unhandled.push(err);
  process.on('unhandledRejection', onUnhandled);
  t.after(() => process.off('unhandledRejection', onUnhandled));
  const asyncScheduled = [];
  const asyncPhase = await bootstrap.executeColdStartStages({
    openStore: async () => {},
    readQuestionCardHeight: async () => '',
    readPreferences: async () => '{}',
    readProfiles: async () => '{}',
    restoreCleanup: async () => {},
    initializeNotifications: async () => {},
    warmBackgroundCaches: async () => {
      await Promise.resolve();
      throw new Error('warm_async_boom');
    },
    scheduleDeferred: (task) => asyncScheduled.push(task)
  });
  for (const run of asyncScheduled) run();
  const asyncFailed = await asyncPhase.deferredDone;
  assert.deepEqual(asyncFailed, ['warmBackgroundCaches']);
  await new Promise((r) => setImmediate(r));
  assert.equal(unhandled.length, 0, 'async warmBackgroundCaches rejection must not escape unhandled');

  // Verify ohosTest Wave35MegaE2E awaits deferredDone and NativeMeetingAudio awaits all async NativeRecording calls.
  const wave35Src = readFileSync(new URL('../entry/src/ohosTest/ets/test/Wave35MegaE2E.test.ets', import.meta.url), 'utf8');
  assert.match(wave35Src, /await\s+bootPhase\.deferredDone/);
  const meetingAudioTestSrc = readFileSync(new URL('../entry/src/ohosTest/ets/test/NativeMeetingAudio.test.ets', import.meta.url), 'utf8');
  assert.match(meetingAudioTestSrc, /await\s+recorder\.saveMeetingConsent\(/);
  assert.match(meetingAudioTestSrc, /await\s+recorder\.meetingConsent\(id\)/);
  assert.match(meetingAudioTestSrc, /await\s+recorder\.clearMeetingConsent\(id\)/);
  assert.match(meetingAudioTestSrc, /await\s+recorder\.saveRoom\(room\)/);
  assert.match(meetingAudioTestSrc, /await\s+recorder\.loadRoom\(id,/);
});

// ============================================================================
// 2. HarmonyPerfMonitor idle DisplaySync stop, window start/stop & auto-detach
// ============================================================================

test('HarmonyPerfMonitor keeps DisplaySync and 30s PSS polling off while idle and auto-detaches active windows', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout', 'setInterval'] });
  let now = 1000;
  let frameStarts = 0;
  let frameStops = 0;
  let pssCalls = 0;
  let frameCb = null;

  const optimizer = new NativeMemoryOptimizer({ canUseCapability: () => false });
  const monitor = new HarmonyPerfMonitor({
    nowMs: () => now,
    readMemory: (atMs) => ({ atMs, vmHeapUsedKb: 250, vmHeapTotalKb: 1000, rssKb: 800, nativeHeapKb: 100 }),
    readPssKb: async () => { pssCalls++; return 4000; },
    startFrames: (cb) => {
      frameStarts++;
      frameCb = cb;
      return () => { frameStops++; frameCb = null; };
    },
    watchEvents: () => () => {}
  }, optimizer);
  t.after(() => monitor.dispose());

  monitor.markAbilityCreate();
  monitor.markWindowStageCreate();
  monitor.onForeground();

  // Idle foreground must NOT attach DisplaySync or start 30s TaskPool PSS polling.
  assert.equal(frameStarts, 0);
  assert.equal(monitor.isFrameSamplingActive(), false);
  assert.equal(monitor.isMemoryPollingActive(), false);
  t.mock.timers.tick(90000);
  assert.equal(pssCalls, 0, 'idle foreground must not dispatch 30s TaskPool PSS polling');

  // On-demand sampling still reads PSS cleanly.
  const onDemand = await monitor.sampleMemoryNow();
  assert.equal(onDemand.pssKb, 4000);
  assert.equal(pssCalls, 1);

  // Nested windows ref-count cleanly and detach after idle timeout.
  const tok1 = monitor.beginWindow(DEFAULT_FRAME_WINDOW_IDLE_MS);
  const tok2 = monitor.beginWindow(DEFAULT_FRAME_WINDOW_IDLE_MS);
  assert.equal(frameStarts, 1);
  assert.equal(monitor.isFrameSamplingActive(), true);
  frameCb(1000_000_000, 1016_666_667);
  frameCb(1016_000_000, 1032_666_667);

  monitor.endWindow(tok1);
  assert.equal(monitor.isFrameSamplingActive(), true, 'nested window token keeps DisplaySync alive');
  const staleFrameCb = frameCb;
  monitor.endWindow(tok2);
  assert.equal(monitor.isFrameSamplingActive(), false, 'ending final window detaches DisplaySync immediately');
  assert.equal(frameStops, 1);

  // P1 Astra exact repro: late queued frame callback firing AFTER endWindow() must be ignored
  // so the next beginWindow() after an 11s idle gap reports 0 frozen frames!
  staleFrameCb(1_016_000_000, 1_032_666_667);

  // Starting a fresh window after a long 11s idle gap must NOT count the idle gap as a frozen frame.
  const tok3 = monitor.beginWindow(500);
  assert.equal(frameStarts, 2);
  frameCb(12_000_000_000, 12_016_666_667);
  frameCb(12_015_000_000, 12_031_666_667);
  assert.equal(monitor.snapshot().frames.frozenFrames, 0, 'late callback after endWindow must never create false frozen frame');

  // Touching the window extends auto-idle detach; once idle exceeds timeout, DisplaySync stops automatically.
  t.mock.timers.tick(400);
  assert.equal(monitor.isFrameSamplingActive(), true);
  monitor.touchWindow(500);
  t.mock.timers.tick(400);
  assert.equal(monitor.isFrameSamplingActive(), true);
  t.mock.timers.tick(150);
  assert.equal(monitor.isFrameSamplingActive(), false, 'DisplaySync must auto-detach after idle timeout');
  assert.equal(frameStops, 2);
  assert.ok(tok3 > 0);

  // Opt-in continuous mode enables both DisplaySync and 30s polling, and cleans up on disable/dispose.
  monitor.setContinuousSamplingEnabled(true);
  assert.equal(monitor.isFrameSamplingActive(), true);
  assert.equal(monitor.isMemoryPollingActive(), true);
  monitor.setContinuousSamplingEnabled(false);
  assert.equal(monitor.isFrameSamplingActive(), false);
  assert.equal(monitor.isMemoryPollingActive(), false);

  monitor.dispose();
  assert.equal(monitor.activeHandleCount, 0);
});

// ============================================================================
// 3. LookTheme memoization & ConversationMessageRow zero per-row WithTheme
// ============================================================================

test('LookTheme memoizes systemLookTheme, nativeLookTheme, and nativeMessageTheme without repeat allocations', () => {
  clearLookThemeCachesForTest();
  rLookCount = 0;

  const sys1 = systemLookTheme();
  const sys2 = systemLookTheme();
  assert.equal(sys1, sys2, 'systemLookTheme must return memoized singleton');
  const rAfterSys = rLookCount;
  assert.ok(rAfterSys > 0);

  const paletteLight = deviceLookPalette('blue', 'system', undefined);
  const look = { accentId: 'blue', palette: () => paletteLight };
  const msgAssist1 = nativeMessageTheme(look, 'system', false, false);
  const msgAssist2 = nativeMessageTheme(look, 'system', false, true);
  assert.equal(msgAssist1, sys1);
  assert.equal(msgAssist2, sys1);
  assert.equal(rLookCount, rAfterSys, 'non-own message theme must incur zero additional $r() lookups');

  const msgOwnLight1 = nativeMessageTheme(look, 'system', true, false);
  const rAfterOwnLight = rLookCount;
  const msgOwnLight2 = nativeMessageTheme(look, 'system', true, false);
  assert.equal(msgOwnLight1, msgOwnLight2, 'repeat own light nativeMessageTheme must return cached reference');
  assert.equal(rLookCount, rAfterOwnLight, 'cached own theme hit must do zero $r() lookups');

  const msgOwnDark = nativeMessageTheme(look, 'system', true, true);
  assert.notEqual(msgOwnDark, msgOwnLight1, 'dark mode must resolve its own cached theme entry');
  assert.equal(msgOwnDark, nativeMessageTheme(look, 'system', true, true));

  const lookTheme1 = nativeLookTheme(look, 'system', false);
  const lookTheme2 = nativeLookTheme(look, 'system', false);
  assert.equal(lookTheme1, lookTheme2);
  assert.notEqual(lookTheme1, nativeLookTheme(look, 'system', true));

  // Verify ConversationMessageRow eliminates per-row WithTheme scopes completely.
  const rowSrc = readEts('components/ConversationMessageRow.ets');
  assert.doesNotMatch(rowSrc, /\bWithTheme\s*\(/, 'ConversationMessageRow must not wrap message rows in WithTheme');
  assert.match(rowSrc, /ownFill:\s*this\.line\.message!\.role === 'user'/);
  assert.match(rowSrc, /messageCodeFill:/);
  assert.match(rowSrc, /messageLinkInk:/);
});

// ============================================================================
// 4. ShellRoutes.savePath debounce, flush, dedup & scope/owner fencing
// ============================================================================

test('ShellRoutes.savePath coalesces rapid space switches, flushes on teardown/background, and fences across scope/owner changes', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const src = readEts('models/ShellRoutes.ets');
  const start = src.indexOf('export class ShellRoutes');
  const sectionLine = src.match(/^const sectionSpaces:.*;$/m)[0];
  const classCode = src.slice(start)
    .replace(/@ObservedV2\s*/g, '')
    .replace(/@Trace\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/^export class /, 'class ');

  class NavPathStack {
    rows = [];
    size() { return this.rows.length; }
    clear() { this.rows = []; }
    pushPath(row) { this.rows.push(row); }
    getAllPathName() { return this.rows.map((r) => r.name); }
    getParamByIndex(i) { return this.rows[i]?.param; }
  }

  const makeOwner = (id) => {
    const flushHooks = new Set();
    const owner = {
      profile: { id, manager: 'm1' },
      section: 0,
      generation: 1,
      sessions: [],
      conversations: [],
      saved: [],
      error: '',
      scope() { return `${this.profile.id}:${this.profile.manager}`; },
      connectionGeneration() { return this.generation; },
      owns(g, s) { return g === this.generation && s === this.scope(); },
      hideConversation() {},
      releaseTerminal() {},
      listResources() {},
      registerNavigationFlushHook(fn) {
        flushHooks.add(fn);
        return () => flushHooks.delete(fn);
      },
      flushPendingNavigation() {
        for (const fn of flushHooks) fn();
      },
      async saveView(key, val) {
        this.saved.push([key, val]);
      },
      async loadView() { return '{}'; }
    };
    return owner;
  };

  const pendingFlushers = new Set();
  const transitionWindows = [];
  const MockNavigationContext = {
    destination: (r) => r.kind,
    rowFrom: (p) => ResourceRow.from(Wire.parse(p), 'conversation'),
    registerPendingFlush: (fn) => pendingFlushers.add(fn),
    unregisterPendingFlush: (fn) => pendingFlushers.delete(fn),
    flushPendingSaves: () => { for (const fn of Array.from(pendingFlushers)) fn(); },
    notifyTransitionActivity: (ms) => transitionWindows.push(ms)
  };

  const ShellRoutes = new Function(
    'Wire', 'ResourceRow', 'NavPathStack', 'client', 'nativeMeetingServices',
    'ExtensionNavigation', 'InboxSourcesNavigation', 'ProjectCatalog', 'AgentWorkspace',
    'NavigationContext', 'SideLandingTarget', 'util',
    stripTypeScriptTypes(sectionLine + '\n' + classCode, { mode: 'transform' }) + '\nreturn ShellRoutes;'
  )(
    Wire, ResourceRow, NavPathStack, { windowModel: () => makeOwner('init') }, {},
    class {}, class {}, class {}, class {},
    MockNavigationContext,
    class {}, { generateRandomUUID: () => 'u1' }
  );

  let currentOwner = makeOwner('hub-a');
  const routes = new ShellRoutes({ model: () => currentOwner, wide: () => false });
  t.after(() => routes.disposeSavedPathTimer());
  routes.activeScope = currentOwner.scope();
  routes.navigationRestoredScope = currentOwner.scope();

  // Rapid 10x section switches coalesce to 0 immediate writes and 1 trailing write after 350ms,
  // while opening DisplaySync frame telemetry windows for real switch transitions.
  for (let i = 0; i < 10; i++) {
    routes.changeSection(i % 4);
  }
  assert.equal(transitionWindows.length, 10, 'changeSection must trigger frame telemetry window');
  assert.equal(transitionWindows[0], 1500);
  assert.equal(currentOwner.saved.length, 0, 'rapid switches must not hit SQLite synchronously');
  t.mock.timers.tick(349);
  assert.equal(currentOwner.saved.length, 0);
  t.mock.timers.tick(2);
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(currentOwner.saved.length, 1, '10 rapid switches must coalesce into 1 single saveView write');
  assert.equal(JSON.parse(currentOwner.saved[0][1]).section, 1);

  // Identical payload dedup: calling savePath() with unchanged routes writes 0 extra times.
  routes.savePath();
  t.mock.timers.tick(400);
  await Promise.resolve();
  assert.equal(currentOwner.saved.length, 1, 'identical navigation payload must be deduplicated');

  // Background/teardown hook flushes immediately without waiting 350ms.
  routes.changeSection(2);
  assert.equal(currentOwner.saved.length, 1);
  MockNavigationContext.flushPendingSaves();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(currentOwner.saved.length, 2, 'background/teardown flush must persist pending navigation immediately');
  assert.equal(JSON.parse(currentOwner.saved[1][1]).section, 2);

  // Generation/owner fence: pending debounced write is dropped if connectionGeneration advances or owner swaps.
  routes.changeSection(3);
  currentOwner.generation++;
  t.mock.timers.tick(400);
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(currentOwner.saved.length, 2, 'stale generation must not write navigation');

  const ownerA = currentOwner;
  routes.changeSection(0);
  currentOwner = makeOwner('hub-b');
  t.mock.timers.tick(400);
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(ownerA.saved.length, 2, 'owner swap must prevent stale debounced write to previous owner');
  assert.equal(currentOwner.saved.length, 0, 'owner A pending navigation must never write into owner B');
});

test('ShellRoutes flushes pending debounced navigation to oldScope via ClientViewLease on rapid hub switch, while blocking forgotten hubs', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const src = readEts('models/ShellRoutes.ets');
  const start = src.indexOf('export class ShellRoutes');
  const sectionLine = src.match(/^const sectionSpaces:.*;$/m)[0];
  const classCode = src.slice(start)
    .replace(/@ObservedV2\s*/g, '')
    .replace(/@Trace\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/^export class /, 'class ');

  class NavPathStack {
    rows = [];
    size() { return this.rows.length; }
    clear() { this.rows = []; }
    pushPath(row) { this.rows.push(row); }
    getAllPathName() { return this.rows.map((r) => r.name); }
    getParamByIndex(i) { return this.rows[i]?.param; }
  }

  // Simulated LocalStore with per-hub forget epochs matching production LocalStore.revision/accepts/put.
  const storeKv = new Map();
  const hubEpochs = new Map();
  const retiredHubs = new Set();
  const hubOfKey = (key) => {
    const m = /^view:([^:]+):/.exec(key);
    return m ? m[1] : '';
  };
  const local = {
    revision: (key) => hubEpochs.get(hubOfKey(key)) || 0,
    accepts: (key, epoch) => !retiredHubs.has(hubOfKey(key)) && (hubEpochs.get(hubOfKey(key)) || 0) === epoch,
    async put(key, value, epoch) {
      if (!this.accepts(key, epoch)) throw new Error('scope_retired');
      storeKv.set(key, value);
    },
    async get(key) { return storeKv.get(key) || ''; },
    purgeHub(hubId) {
      retiredHubs.add(hubId);
      hubEpochs.set(hubId, (hubEpochs.get(hubId) || 0) + 1);
      for (const key of Array.from(storeKv.keys())) {
        if (hubOfKey(key) === hubId) storeKv.delete(key);
      }
    }
  };

  const makeScopedOwner = (hubId, manager) => {
    const owner = {
      profile: { id: hubId, manager },
      section: 0,
      generation: 1,
      sessions: [],
      conversations: [],
      error: '',
      ready: true,
      demo: false,
      startPageKey: '',
      sidebarConfig: '',
      notificationTarget: '',
      pairingLink: '',
      projectsRequested: false,
      pendingXiaoYiRoute: '',
      pendingContinuation: '',
      scope() { return `${this.profile.id}:${this.profile.manager}`; },
      viewKey(key) { return `view:${this.scope()}:${key}`; },
      connectionGeneration() { return this.generation; },
      owns(g, s) { return g === this.generation && s === this.scope(); },
      inboxPageVisible() { return true; },
      todosPageVisible() { return true; },
      knowledgePageVisible() { return true; },
      sidebarPagesConfig() { return {}; },
      hideConversation() {},
      releaseTerminal() {},
      listResources() {},
      captureView(key) {
        const path = this.viewKey(key);
        const epoch = local.revision(path);
        const valid = () => local.accepts(path, epoch);
        return {
          storageKey: path,
          epoch,
          valid,
          write: async (value) => {
            if (!valid()) throw new Error('request_updated');
            await local.put(path, value, epoch);
          }
        };
      },
      async saveView(key, val) { await local.put(this.viewKey(key), val, local.revision(this.viewKey(key))); },
      async loadView(key) { return local.get(this.viewKey(key)); }
    };
    return owner;
  };

  const MockNavigationContext = {
    destination: (r) => r.kind,
    rowFrom: (p) => ResourceRow.from(Wire.parse(p), 'conversation'),
    registerPendingFlush: () => {},
    unregisterPendingFlush: () => {},
    notifyTransitionActivity: () => {}
  };

  const ShellRoutes = new Function(
    'Wire', 'ResourceRow', 'NavPathStack', 'client', 'nativeMeetingServices',
    'ExtensionNavigation', 'InboxSourcesNavigation', 'ProjectCatalog', 'AgentWorkspace',
    'NavigationContext', 'SideLandingTarget', 'util',
    stripTypeScriptTypes(sectionLine + '\n' + classCode, { mode: 'transform' }) + '\nreturn ShellRoutes;'
  )(
    Wire, ResourceRow, NavPathStack, { windowModel: () => makeScopedOwner('init', 'm0') }, { pendingOpen: false },
    class {}, class {}, class { refresh() {} }, class {},
    MockNavigationContext,
    class {}, { generateRandomUUID: () => 'u1' }
  );

  const owner = makeScopedOwner('hub-a', 'm1');
  const routes = new ShellRoutes({ model: () => owner, wide: () => false });
  t.after(() => routes.disposeSavedPathTimer());
  routes.activeScope = owner.scope();
  routes.navigationRestoredScope = owner.scope();

  // 1. Navigate to a route on Hub A within the 350ms debounce window (not written yet).
  routes.changeSection(2);
  routes.stack.pushPath({ name: 'todo', param: 'item-42' });
  routes.savePath();
  assert.equal(storeKv.has('view:hub-a:m1:navigation'), false, 'pending save must still be debounced before switch');

  // 2. Rapid Hub switch within 350ms: profile monitor updates scope() AND advances connectionGeneration BEFORE restoreScope() runs!
  owner.profile = { id: 'hub-b', manager: 'm2' };
  owner.generation++;
  await routes.restoreScope();
  await Promise.resolve();

  // Old-scope route MUST be persisted to Hub A's key and NEVER written to Hub B's key.
  assert.equal(storeKv.has('view:hub-a:m1:navigation'), true, 'rapid hub switch must flush oldScope pending route to oldScope');
  assert.equal(storeKv.has('view:hub-b:m2:navigation'), false, 'oldScope flush must never write to newScope');
  const savedHubA = JSON.parse(storeKv.get('view:hub-a:m1:navigation'));
  assert.equal(savedHubA.section, 2);
  assert.deepEqual(savedHubA.tabs[2].routes, [{ name: 'todo', param: 'item-42' }]);

  // Restarting a fresh ShellRoutes back on Hub A restores section 2 and route item-42.
  const restartedOwner = makeScopedOwner('hub-a', 'm1');
  const restartedRoutes = new ShellRoutes({ model: () => restartedOwner, wide: () => false });
  t.after(() => restartedRoutes.disposeSavedPathTimer());
  await restartedRoutes.restoreScope();
  assert.equal(restartedOwner.section, 2);
  assert.equal(restartedRoutes.stack.getParamByIndex(0), 'item-42');

  // 3. Forgotten/wiped profile fence: pending route on Hub B MUST be dropped if Hub B is forgotten before flush!
  routes.changeSection(3);
  routes.stack.pushPath({ name: 'settings', param: 'about' });
  routes.savePath();
  local.purgeHub('hub-b');
  owner.profile = { id: 'hub-c', manager: 'm3' };
  owner.generation++;
  await routes.restoreScope();
  t.mock.timers.tick(500);
  await Promise.resolve();

  assert.equal(storeKv.has('view:hub-b:m2:navigation'), false, 'forgotten hub pending navigation must NEVER be revived');
  assert.equal(storeKv.has('view:hub-c:m3:navigation'), false);

  // 4. P1 regression: rapid A -> B -> A with delayed async write for A must await A's in-flight write before loading A!
  storeKv.set('view:hub-a:m1:navigation', JSON.stringify({ section: 1, tabs: [] }));
  const abaOwner = makeScopedOwner('hub-a', 'm1');
  const abaRoutes = new ShellRoutes({ model: () => abaOwner, wide: () => false });
  t.after(() => abaRoutes.disposeSavedPathTimer());
  await abaRoutes.restoreScope();
  assert.equal(abaOwner.section, 1);

  let delayedWriteGate = null;
  let delayedWriteEntered = null;
  const origPut = local.put.bind(local);
  local.put = async (key, value, epoch) => {
    if (key === 'view:hub-a:m1:navigation' && delayedWriteGate) {
      const gate = delayedWriteGate;
      delayedWriteGate = null;
      delayedWriteEntered?.resolve();
      await gate.promise;
    }
    return origPut(key, value, epoch);
  };

  // Navigate to section 2 on A (debounced), then rapidly switch A -> B -> A while A's flushed write is still in flight.
  abaRoutes.changeSection(2);
  const writeGate = Promise.withResolvers();
  delayedWriteGate = writeGate;
  delayedWriteEntered = Promise.withResolvers();
  abaOwner.profile = { id: 'hub-b', manager: 'm2' };
  abaOwner.generation++;
  await abaRoutes.restoreScope();
  await delayedWriteEntered.promise;
  assert.equal(abaOwner.section, 0, 'B has no saved view so section resets to 0');

  // Switch back B -> A BEFORE delayed A write commits!
  abaOwner.profile = { id: 'hub-a', manager: 'm1' };
  abaOwner.generation++;
  let restoreADone = false;
  const restoreAPromise = abaRoutes.restoreScope().then(() => { restoreADone = true; });
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(restoreADone, false, 'restoreScope(A) must wait for A in-flight navigation write before loadView');

  writeGate.resolve();
  await restoreAPromise;
  assert.equal(abaOwner.section, 2, 'rapid A -> B -> A must restore freshly flushed section 2, never stale section 1');

  // 5. P2 regression: dedup must not survive same-scope purge/forget -> reopen with an identical payload!
  local.put = origPut;
  // First populate lastSavedByScope with epoch 0's lease via an immediate save, then verify dedup skips repeat save.
  let putCalls = 0;
  local.put = async (key, value, epoch) => { putCalls++; return origPut(key, value, epoch); };
  abaRoutes.savePath(true);
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(putCalls, 1);
  abaRoutes.savePath(true);
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(putCalls, 1, 'identical payload on same valid lease must still deduplicate');
  // Now purge hub-a (invalidating the cached lease), reopen hub-a on same scope with new epoch, and save identical payload.
  local.purgeHub('hub-a');
  retiredHubs.delete('hub-a');
  assert.equal(storeKv.has('view:hub-a:m1:navigation'), false);
  abaRoutes.savePath(true);
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(putCalls, 2, 'purge/reopen must invalidate cached lease dedup and persist identical payload');
  assert.equal(storeKv.has('view:hub-a:m1:navigation'), true);
  assert.equal(JSON.parse(storeKv.get('view:hub-a:m1:navigation')).section, 2);
});

test('ShellRoutes defers JSON serialization until flush, recovers same-scope reconnect mid-await, and passes 32-seed interleaving model', async () => {
  const src = readEts('models/ShellRoutes.ets');
  const sectionLine = src.match(/^const sectionSpaces:.*;$/m)[0];
  const classStart = src.indexOf('export class ShellRoutes');
  const classCode = src.slice(classStart)
    .replace(/@ObservedV2\s*/g, '')
    .replace(/@Trace\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/^export class /, 'class ');

  const Wire = {
    payload(keys, vals) { const o = {}; keys.forEach((k, i) => { o[k] = vals[i]; }); return o; },
    parse(raw) { try { return raw ? JSON.parse(raw) : {}; } catch { return {}; } },
    number(o, k) { return Number(o?.[k] ?? 0); },
    rows(o, k) { return Array.isArray(o?.[k]) ? o[k] : []; },
    text(o, k) { return String(o?.[k] ?? ''); },
    bool(o, k) { return Boolean(o?.[k]); }
  };
  const ResourceRow = { from: () => ({ key: () => 'r1', kind: 'conversation', raw: '{}', data: () => ({}), readData: () => ({}) }) };
  class NavPathStack {
    constructor() { this.items = []; }
    size() { return this.items.length; }
    getAllPathName() { return this.items.map((x) => x.name); }
    getParamByIndex(i) { return this.items[i]?.param ?? ''; }
    pushPath(entry) { this.items.push({ name: entry.name, param: entry.param ?? '' }); }
    clear() { this.items = []; }
  }

  function createHarness() {
    const storeKv = new Map();
    const hubEpochs = new Map();
    const retiredHubs = new Set();
    const hubFromKey = (path) => {
      const m = /^view:([^:]+):/.exec(path);
      return m ? m[1] : '';
    };
    let delayPuts = false;
    let delayGets = false;
    const pendingAsyncOps = [];
    const activePutsPerPath = new Map();
    let maxConcurrentPutsOnSamePath = 0;
    const putSectionsByPath = new Map();
    const local = {
      revision(path) { return hubEpochs.get(hubFromKey(path)) ?? 0; },
      accepts(path, epoch) {
        const hub = hubFromKey(path);
        return !retiredHubs.has(hub) && (hubEpochs.get(hub) ?? 0) === epoch;
      },
      put(path, value, epoch) {
        const exec = () => {
          if (!local.accepts(path, epoch)) return;
          storeKv.set(path, value);
          const list = putSectionsByPath.get(path) || [];
          list.push(JSON.parse(value).section);
          putSectionsByPath.set(path, list);
        };
        if (!delayPuts) {
          exec();
          return Promise.resolve();
        }
        const concurrent = (activePutsPerPath.get(path) ?? 0) + 1;
        activePutsPerPath.set(path, concurrent);
        if (concurrent > maxConcurrentPutsOnSamePath) maxConcurrentPutsOnSamePath = concurrent;
        const gate = Promise.withResolvers();
        pendingAsyncOps.push({
          kind: 'put',
          path,
          resolve: () => {
            activePutsPerPath.set(path, Math.max(0, (activePutsPerPath.get(path) ?? 1) - 1));
            exec();
            gate.resolve();
          }
        });
        return gate.promise;
      },
      get(path) {
        if (!delayGets) return Promise.resolve(storeKv.get(path) || '');
        const gate = Promise.withResolvers();
        pendingAsyncOps.push({
          kind: 'get',
          path,
          resolve: () => gate.resolve(storeKv.get(path) || '')
        });
        return gate.promise;
      },
      purgeHub(hubId) {
        retiredHubs.add(hubId);
        hubEpochs.set(hubId, (hubEpochs.get(hubId) ?? 0) + 1);
        for (const k of Array.from(storeKv.keys())) {
          if (k.startsWith(`view:${hubId}:`)) storeKv.delete(k);
        }
      }
    };

    let nextTimerId = 1;
    const allTimerCallbacks = [];
    const activeTimers = new Map();
    const fakeSetTimeout = (fn) => {
      const id = nextTimerId++;
      activeTimers.set(id, fn);
      allTimerCallbacks.push({ id, fn });
      return id;
    };
    const fakeClearTimeout = (id) => {
      activeTimers.delete(id);
    };

    const makeScopedOwner = (hubId, manager) => {
      const owner = {
        profile: { id: hubId, manager },
        section: 0,
        ready: false,
        connected: false,
        error: '',
        startPageKey: 'persona',
        sidebarConfig: '',
        demo: false,
        generation: 1,
        selected: { key: () => '' },
        sessions: [],
        conversations: [],
        scope() { return `${this.profile.id}:${this.profile.manager}`; },
        viewKey(key) { return `view:${this.scope()}:${key}`; },
        connectionGeneration() { return this.generation; },
        owns(gen, scope) { return gen === this.generation && scope === this.scope(); },
        inboxPageVisible() { return true; },
        todosPageVisible() { return true; },
        knowledgePageVisible() { return true; },
        sidebarPagesConfig() { return {}; },
        hideConversation() {},
        releaseTerminal() {},
        listResources() {},
        captureView(key) {
          const path = this.viewKey(key);
          const epoch = local.revision(path);
          const valid = () => local.accepts(path, epoch);
          return {
            storageKey: path,
            epoch,
            valid,
            write: async (value) => {
              if (!valid()) throw new Error('request_updated');
              await local.put(path, value, epoch);
            }
          };
        },
        async saveView(key, val) { await local.put(this.viewKey(key), val, local.revision(this.viewKey(key))); },
        async loadView(key) { return local.get(this.viewKey(key)); }
      };
      return owner;
    };

    const MockNavigationContext = {
      destination: (r) => r.kind,
      rowFrom: (p) => ResourceRow.from(Wire.parse(p), 'conversation'),
      registerPendingFlush: () => {},
      unregisterPendingFlush: () => {},
      notifyTransitionActivity: () => {}
    };

    const ShellRoutes = new Function(
      'Wire', 'ResourceRow', 'NavPathStack', 'client', 'nativeMeetingServices',
      'ExtensionNavigation', 'InboxSourcesNavigation', 'ProjectCatalog', 'AgentWorkspace',
      'NavigationContext', 'SideLandingTarget', 'util', 'setTimeout', 'clearTimeout',
      stripTypeScriptTypes(sectionLine + '\n' + classCode, { mode: 'transform' }) + '\nreturn ShellRoutes;'
    )(
      Wire, ResourceRow, NavPathStack, { windowModel: () => makeScopedOwner('init', 'm0') }, { pendingOpen: false },
      class {}, class {}, class { refresh() {} }, class {},
      MockNavigationContext,
      class {}, { generateRandomUUID: () => 'u1' }, fakeSetTimeout, fakeClearTimeout
    );

    let currentOwner = makeScopedOwner('hub-a', 'm1');
    const routes = new ShellRoutes({ model: () => currentOwner, wide: () => false });
    let serializeCount = 0;
    let validFlushCount = 0;
    const lastCommittedSectionByScope = new Map();
    const origBuild = routes.buildNavigationPayload.bind(routes);
    routes.buildNavigationPayload = (scope, section) => {
      serializeCount++;
      lastCommittedSectionByScope.set(scope, section);
      return origBuild(scope, section);
    };
    const origCommit = routes.commitNavigationPayload.bind(routes);
    routes.commitNavigationPayload = (ownerArg, scopeArg, sectionArg, genArg, leaseValidArg, leaseWriteArg) => {
      const sameOwner = routes.model === ownerArg;
      const sameScopeAndGen = routes.navigationRestoredScope === scopeArg &&
        ownerArg.scope() === scopeArg &&
        ownerArg.owns(genArg, scopeArg);
      const willSerialize = sameOwner && (
        sameScopeAndGen
          ? (!leaseValidArg || leaseValidArg())
          : Boolean(leaseValidArg && leaseWriteArg && leaseValidArg())
      );
      if (willSerialize) validFlushCount++;
      return origCommit(ownerArg, scopeArg, sectionArg, genArg, leaseValidArg, leaseWriteArg);
    };
    return {
      storeKv,
      retiredHubs,
      local,
      pendingAsyncOps,
      putSectionsByPath,
      lastCommittedSectionByScope,
      allTimerCallbacks,
      activeTimers,
      get owner() { return currentOwner; },
      setOwner: (next) => { currentOwner = next; },
      routes,
      makeScopedOwner,
      ShellRoutes,
      getSerializeCount: () => serializeCount,
      getValidFlushCount: () => validFlushCount,
      getMaxConcurrentPutsOnSamePath: () => maxConcurrentPutsOnSamePath,
      resetSerializeCount: () => { serializeCount = 0; validFlushCount = 0; },
      setDelays: (puts, gets) => { delayPuts = puts; delayGets = gets; }
    };
  }

  // Part A: Deferred JSON serialization (0 serializations on coalesced taps, 1 on flush, 0 on purged hub).
  {
    const h = createHarness();
    await h.routes.restoreScope();
    h.resetSerializeCount();

    h.routes.changeSection(1);
    h.routes.changeSection(2);
    h.routes.changeSection(3);
    h.routes.changeSection(4);
    assert.equal(h.getSerializeCount(), 0, 'debounced savePath() taps must perform ZERO JSON serializations');
    assert.equal(h.storeKv.size, 0);

    // Fire the active timer -> exactly 1 serialization and 1 write for section 4.
    const activeEntries = Array.from(h.activeTimers.entries());
    assert.equal(activeEntries.length, 1);
    const [activeId, activeFn] = activeEntries[0];
    h.activeTimers.delete(activeId);
    activeFn();
    await Promise.resolve();
    assert.equal(h.getSerializeCount(), 1, 'flush must serialize exactly once across 4 coalesced taps');
    assert.equal(JSON.parse(h.storeKv.get('view:hub-a:m1:navigation')).section, 4);

    // Stale timer callback from an earlier superseded tap must be completely ignored.
    h.routes.changeSection(1);
    const staleEntry = h.allTimerCallbacks[0];
    staleEntry.fn();
    assert.equal(h.getSerializeCount(), 1, 'stale timer callback must not prematurely flush newer pending save');

    // Purging hub before flush must skip serialization completely (0 serializations).
    h.local.purgeHub('hub-a');
    h.routes.flushSavedPath();
    assert.equal(h.getSerializeCount(), 1, 'flushing a purged hub must skip serialization and write');
    h.routes.disposeSavedPathTimer();
  }

  // Part B: Same-scope reconnect during await pendingWrite must NOT strand navigationRestoredScope.
  {
    const h = createHarness();
    h.storeKv.set('view:hub-a:m1:navigation', JSON.stringify({ section: 1, tabs: [] }));
    await h.routes.restoreScope();
    assert.equal(h.owner.section, 1);

    // Navigate to section 2 on A (debounced), then switch A -> B with delayed put for A.
    h.routes.changeSection(2);
    h.setDelays(true, false);
    h.owner.profile = { id: 'hub-b', manager: 'm2' };
    h.owner.generation++;
    await h.routes.restoreScope();
    assert.equal(h.pendingAsyncOps.length, 1, 'A write should be in flight');

    // Rapidly switch B -> A while A write is in flight, then advance connectionGeneration on SAME scope A!
    h.owner.profile = { id: 'hub-a', manager: 'm1' };
    h.owner.generation++;
    const restorePromise = h.routes.restoreScope();
    await Promise.resolve();
    h.owner.generation++; // Same-scope reconnect mid-await pendingWrite!

    // Complete A's delayed write -> restoreScope(A) must re-bind generation and converge cleanly!
    h.pendingAsyncOps.shift().resolve();
    await restorePromise;
    assert.equal(h.routes.activeScope, 'hub-a:m1');
    assert.equal(h.routes.navigationRestoredScope, 'hub-a:m1', 'same-scope reconnect mid-await must never strand navigationRestoredScope');
    assert.equal(h.owner.section, 2, 'must restore freshly flushed section 2 after same-scope reconnect');
    assert.equal(h.ShellRoutes.inFlightNavWrites.size, 0);
    h.routes.disposeSavedPathTimer();
  }

  // Part B2: Strict per-scope write serialization (A1 delayed -> A2 queued -> A -> B -> A always persists A2, never stale A1).
  {
    const h = createHarness();
    await h.routes.restoreScope();
    h.setDelays(true, false);

    // Enqueue A1 (section 1, delayed) and then A2 (section 3) while A1 is still in flight.
    h.routes.changeSection(1);
    h.routes.flushSavedPath();
    assert.equal(h.pendingAsyncOps.length, 1, 'A1 put must be in flight');

    h.routes.changeSection(3);
    h.routes.flushSavedPath();
    assert.equal(h.pendingAsyncOps.length, 1, 'A2 must queue strictly behind A1 rather than running concurrently');
    assert.equal(h.getMaxConcurrentPutsOnSamePath(), 1, 'never more than 1 concurrent put per scope');

    // Switch A -> B -> A while A1 is still pending (A2 queued behind A1).
    h.owner.profile = { id: 'hub-b', manager: 'm2' };
    h.owner.generation++;
    await h.routes.restoreScope();
    assert.equal(h.owner.section, 0);

    h.owner.profile = { id: 'hub-a', manager: 'm1' };
    h.owner.generation++;
    let restoreDone = false;
    const restoreAPromise = h.routes.restoreScope().then(() => { restoreDone = true; });
    await Promise.resolve();
    assert.equal(restoreDone, false, 'restoreScope(A) must wait for full A1 -> A2 queue');

    // Finish A1 -> A2 starts strictly after A1 -> finish A2 -> restoreScope(A) reads A2 (section 3)!
    h.pendingAsyncOps.shift().resolve();
    for (let i = 0; i < 6; i++) await Promise.resolve();
    assert.equal(h.pendingAsyncOps.length, 1, 'A2 put must begin once A1 settles');
    assert.equal(restoreDone, false, 'restoreScope(A) must still wait for A2');
    h.pendingAsyncOps.shift().resolve();
    await restoreAPromise;

    assert.equal(h.getMaxConcurrentPutsOnSamePath(), 1);
    assert.deepEqual(h.putSectionsByPath.get('view:hub-a:m1:navigation'), [1, 3], 'per-scope writes must commit strictly in FIFO order');
    assert.equal(JSON.parse(h.storeKv.get('view:hub-a:m1:navigation')).section, 3, 'A2 must win over delayed A1');
    assert.equal(h.owner.section, 3, 'returning A -> B -> A must restore A2 (section 3), never stale A1 (section 1)');
    h.routes.disposeSavedPathTimer();
  }

  // Part B3: Same-scope owner replacement mid-restoreScope() must never strand restoration or drop saves.
  {
    const h = createHarness();
    h.storeKv.set('view:hub-a:m1:navigation', JSON.stringify({ section: 4, tabs: [] }));
    h.setDelays(false, true);

    // Subcase 1: owner1 pauses on loadView -> replaced by owner2 (SAME scope!) -> owner1 finishes first.
    const p1 = h.routes.restoreScope();
    assert.equal(h.pendingAsyncOps.length, 1);
    const owner2 = h.makeScopedOwner('hub-a', 'm1');
    h.setOwner(owner2);
    h.pendingAsyncOps.shift().resolve();
    await p1;
    assert.equal(h.routes.activeScope, '', 'stale owner1 exit must clear activeScope so same-scope owner2 is not stranded');
    assert.equal(h.routes.navigationRestoredScope, '');

    // Now owner2 restores cleanly and saves a new section.
    const p2 = h.routes.restoreScope();
    assert.equal(h.pendingAsyncOps.length, 1);
    h.pendingAsyncOps.shift().resolve();
    await p2;
    assert.equal(h.routes.activeScope, 'hub-a:m1');
    assert.equal(h.routes.navigationRestoredScope, 'hub-a:m1');
    assert.equal(owner2.section, 4);
    h.routes.changeSection(2);
    h.routes.flushSavedPath();
    await Promise.resolve();
    assert.equal(JSON.parse(h.storeKv.get('view:hub-a:m1:navigation')).section, 2, 'replacement owner2 must save cleanly');

    // Subcase 2: owner2 is replaced by owner3 (SAME scope!) who immediately calls restoreScope() before anything clears activeScope.
    const owner3 = h.makeScopedOwner('hub-a', 'm1');
    h.setOwner(owner3);
    const p3 = h.routes.restoreScope();
    for (let i = 0; i < 4; i++) await Promise.resolve();
    assert.equal(h.pendingAsyncOps.length, 1, 'same-scope owner3 must not be skipped by owner2 activeScope');
    h.pendingAsyncOps.shift().resolve();
    await p3;
    assert.equal(h.routes.navigationRestoredScope, 'hub-a:m1');
    assert.equal(owner3.section, 2);
    h.routes.changeSection(5);
    h.routes.flushSavedPath();
    await Promise.resolve();
    assert.equal(JSON.parse(h.storeKv.get('view:hub-a:m1:navigation')).section, 5, 'owner3 must save cleanly');
    h.routes.disposeSavedPathTimer();
  }

  // Part B4: Replacement ShellRoutes instance awaits predecessor instance's delayed write and strictly serializes saves.
  {
    const h = createHarness();
    h.storeKv.set('view:hub-a:m1:navigation', JSON.stringify({ section: 1, tabs: [] }));
    await h.routes.restoreScope();
    h.setDelays(true, false);

    // Predecessor routes1 flushes a delayed write for scope A (section 2).
    h.routes.changeSection(2);
    h.routes.flushSavedPath();
    assert.equal(h.pendingAsyncOps.length, 1, 'routes1 write (section 2) must be in flight');

    // BEFORE draining routes1's write, a replacement routes2 restores scope A -> must wait for routes1's write!
    const owner2 = h.makeScopedOwner('hub-a', 'm1');
    const routes2 = new h.ShellRoutes({ model: () => owner2, wide: () => false });
    let routes2Restored = false;
    const restore2P = routes2.restoreScope().then(() => { routes2Restored = true; });
    for (let i = 0; i < 4; i++) await Promise.resolve();
    assert.equal(routes2Restored, false, 'replacement routes2 must wait for predecessor routes1 in-flight write');

    // Drain routes1's write -> routes2 restores section 2 (not stale section 1).
    h.pendingAsyncOps.shift().resolve();
    await restore2P;
    assert.equal(owner2.section, 2, 'routes2 must restore section 2 written by routes1');

    // Also test direct cross-instance overlapping writes: routes1 queues delayed write (section 3),
    // and BEFORE routes1's write finishes, routes2 saves section 4 -> routes2 queues strictly behind routes1 so routes1 never overwrites routes2!
    h.routes.changeSection(3);
    h.routes.flushSavedPath();
    assert.equal(h.pendingAsyncOps.length, 1, 'routes1 write (section 3) must be in flight');

    routes2.changeSection(4);
    routes2.flushSavedPath();
    assert.equal(h.pendingAsyncOps.length, 1, 'routes2 write (section 4) must serialize behind routes1 write');
    assert.equal(h.getMaxConcurrentPutsOnSamePath(), 1, 'cross-instance writes to same scope must never overlap');

    h.pendingAsyncOps.shift().resolve();
    for (let i = 0; i < 6; i++) await Promise.resolve();
    assert.equal(h.pendingAsyncOps.length, 1, 'routes2 write (section 4) must start once routes1 write settles');
    h.pendingAsyncOps.shift().resolve();
    for (let i = 0; i < 6; i++) await Promise.resolve();

    assert.equal(h.getMaxConcurrentPutsOnSamePath(), 1);
    assert.deepEqual(h.putSectionsByPath.get('view:hub-a:m1:navigation'), [2, 3, 4], 'cross-instance writes must commit strictly in FIFO order');
    assert.equal(JSON.parse(h.storeKv.get('view:hub-a:m1:navigation')).section, 4, 'routes1 delayed write must NEVER overwrite routes2 newer state');
    assert.equal(h.ShellRoutes.inFlightNavWrites.size, 0);
    routes2.disposeSavedPathTimer();
    h.routes.disposeSavedPathTimer();
  }

  // Part C: Deterministic 32-seed randomized interleaving model across rapid switches, same-scope
  // reconnects, delayed puts/gets, stale timer firings, purgeHub/reopen, and O(1) debounce checks.
  const scopes = [
    { id: 'hub-a', manager: 'm1', key: 'hub-a:m1' },
    { id: 'hub-b', manager: 'm2', key: 'hub-b:m2' },
    { id: 'hub-c', manager: 'm3', key: 'hub-c:m3' }
  ];
  const makeRng = (seed) => {
    let s = seed >>> 0;
    return () => {
      s = (s + 0x6D2B79F5) >>> 0;
      let t = Math.imul(s ^ (s >>> 15), 1 | s);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  };
  const nextInt = (rng, max) => Math.floor(rng() * max);

  for (let seed = 1; seed <= 32; seed++) {
    const rng = makeRng(seed * 2654435761);
    const h = createHarness();
    h.setDelays(true, true);
    const inFlightRestores = [];
    const startRestore = () => {
      const p = h.routes.restoreScope();
      inFlightRestores.push(p);
      return p;
    };
    const drainMicrotasks = async () => {
      for (let i = 0; i < 6; i++) await Promise.resolve();
    };

    // Initial restore for hub-a
    const initP = startRestore();
    while (h.pendingAsyncOps.length > 0) h.pendingAsyncOps.shift().resolve();
    await initP;
    h.resetSerializeCount();

    for (let step = 0; step < 28; step++) {
      const op = nextInt(rng, 7);
      if (op === 0 || op === 1) {
        // Coalesced rapid section taps on current scope: ZERO serializations during debounced taps!
        const tapCount = 1 + nextInt(rng, 4);
        const before = h.getSerializeCount();
        for (let k = 0; k < tapCount; k++) {
          const targetSection = nextInt(rng, 6);
          // Only tap when activeScope === owner.scope() so changeSection doesn't synchronously trigger restoreScope() flush.
          if (h.routes.activeScope === h.owner.scope()) {
            h.routes.changeSection(targetSection);
          }
        }
        assert.equal(h.getSerializeCount(), before, `seed ${seed} step ${step}: debounced taps must not serialize`);
      } else if (op === 2) {
        // Rapid hub switch (A -> B / B -> A / etc.)
        const next = scopes[nextInt(rng, scopes.length)];
        const hadPendingValid = Boolean(
          h.routes.pendingSaveOwner &&
          h.routes.pendingSaveScope &&
          h.routes.activeScope !== next.key &&
          h.routes.pendingSaveValid &&
          h.routes.pendingSaveValid()
        );
        h.owner.profile = { id: next.id, manager: next.manager };
        h.owner.generation++;
        const beforeSer = h.getSerializeCount();
        startRestore();
        const afterSer = h.getSerializeCount();
        if (hadPendingValid) {
          assert.equal(afterSer - beforeSer, 1, `seed ${seed} step ${step}: valid scope-switch flush serializes once`);
        } else {
          assert.equal(afterSer - beforeSer, 0, `seed ${seed} step ${step}: no valid pending save -> 0 serializations`);
        }
      } else if (op === 3) {
        // Same-scope reconnect advancing connectionGeneration mid-await!
        h.owner.generation++;
      } else if (op === 4) {
        // Fire a stale timer callback (or active timer callback)
        if (h.allTimerCallbacks.length > 0 && rng() < 0.6) {
          const idx = nextInt(rng, h.allTimerCallbacks.length);
          const cb = h.allTimerCallbacks[idx];
          if (!h.activeTimers.has(cb.id)) {
            const before = h.getSerializeCount();
            cb.fn();
            assert.equal(h.getSerializeCount(), before, `seed ${seed} step ${step}: stale timer must never flush/serialize`);
          }
        } else if (h.activeTimers.size > 0) {
          const [id, fn] = h.activeTimers.entries().next().value;
          h.activeTimers.delete(id);
          fn();
        }
      } else if (op === 5) {
        // Resolve a random in-flight async put or get out of order
        if (h.pendingAsyncOps.length > 0) {
          const idx = nextInt(rng, h.pendingAsyncOps.length);
          const [item] = h.pendingAsyncOps.splice(idx, 1);
          item.resolve();
          await drainMicrotasks();
        }
      } else if (op === 6) {
        // Purge a hub mid-flight, and half the time reopen it immediately to test dedup invalidation
        const target = scopes[nextInt(rng, scopes.length)];
        h.local.purgeHub(target.id);
        h.lastCommittedSectionByScope.delete(target.key);
        if (rng() < 0.5) {
          h.retiredHubs.delete(target.id);
        }
      }
    }

    // Quiesce all pending async ops, timers, and in-flight restoreScope() promises for this seed.
    let guard = 0;
    while ((h.pendingAsyncOps.length > 0 || h.activeTimers.size > 0) && guard++ < 500) {
      if (h.activeTimers.size > 0) {
        const [id, fn] = h.activeTimers.entries().next().value;
        h.activeTimers.delete(id);
        fn();
      }
      if (h.pendingAsyncOps.length > 0) {
        h.pendingAsyncOps.shift().resolve();
      }
      await drainMicrotasks();
    }
    await Promise.all(inFlightRestores);
    await drainMicrotasks();

    // Verify invariants after quiescing (BEFORE any post-quiesce overwrite!):
    // 1. Strict per-scope write serialization held throughout every step.
    assert.ok(h.getMaxConcurrentPutsOnSamePath() <= 1, `seed ${seed}: concurrent puts on same scope must never exceed 1`);
    // 2. For every non-retired scope that committed a write after its last purge, storage holds the EXACT latest committed section (never clobbered by an older delayed write!).
    for (const sc of scopes) {
      if (!h.retiredHubs.has(sc.id) && h.lastCommittedSectionByScope.has(sc.key)) {
        const raw = h.storeKv.get(`view:${sc.key}:navigation`);
        assert.ok(raw, `seed ${seed}: expected persisted navigation for non-retired ${sc.key}`);
        assert.equal(
          JSON.parse(raw).section,
          h.lastCommittedSectionByScope.get(sc.key),
          `seed ${seed}: ${sc.key} must persist latest committed section, never an older delayed write`
        );
      }
    }
    // 3. No stranded restoreScope on the active scope.
    assert.equal(h.routes.activeScope, h.owner.scope(), `seed ${seed}: activeScope must match owner.scope()`);
    assert.equal(h.routes.navigationRestoredScope, h.owner.scope(), `seed ${seed}: navigationRestoredScope must converge and never strand`);
    // 4. No leaked inFlightNavWrites.
    assert.equal(h.ShellRoutes.inFlightNavWrites.size, 0, `seed ${seed}: inFlightNavWrites must drain cleanly`);
    // 5. No retired hub has any persisted navigation record in KV.
    for (const retired of h.retiredHubs) {
      for (const k of h.storeKv.keys()) {
        assert.equal(k.startsWith(`view:${retired}:`), false, `seed ${seed}: retired hub ${retired} must never be resurrected in storeKv`);
      }
    }
    // 6. Total serializations match exact valid flush count (zero extra serialization on intermediate taps).
    assert.equal(h.getSerializeCount(), h.getValidFlushCount(), `seed ${seed}: serialization count must equal valid flush count`);
    // 5. On an active non-retired scope, navigating -> flush -> restart converges cleanly to latest section
    //    (even when repeating an identical payload after a prior purge/reopen!).
    h.retiredHubs.delete(h.owner.profile.id);
    const finalSection = (h.owner.section + 1) % 6;
    const preTapSer = h.getSerializeCount();
    h.routes.changeSection(finalSection);
    assert.equal(h.getSerializeCount(), preTapSer, `seed ${seed}: final debounced tap must not serialize`);
    h.routes.flushSavedPath();
    while (h.pendingAsyncOps.length > 0) {
      h.pendingAsyncOps.shift().resolve();
      await drainMicrotasks();
    }
    const persisted = JSON.parse(h.storeKv.get(h.owner.viewKey('navigation')));
    assert.equal(persisted.section, finalSection, `seed ${seed}: persisted section must match flushed final section`);

    // 6. Purge + reopen on the active scope followed by saving the IDENTICAL payload must bypass stale dedup and persist.
    h.local.purgeHub(h.owner.profile.id);
    h.retiredHubs.delete(h.owner.profile.id);
    assert.equal(h.storeKv.has(h.owner.viewKey('navigation')), false);
    h.routes.savePath(true);
    while (h.pendingAsyncOps.length > 0) {
      h.pendingAsyncOps.shift().resolve();
      await drainMicrotasks();
    }
    assert.equal(h.storeKv.has(h.owner.viewKey('navigation')), true, `seed ${seed}: identical payload after purge/reopen must persist`);
    assert.equal(JSON.parse(h.storeKv.get(h.owner.viewKey('navigation'))).section, finalSection);

    const restartOwner = h.makeScopedOwner(h.owner.profile.id, h.owner.profile.manager);
    const restartRoutes = new h.ShellRoutes({ model: () => restartOwner, wide: () => false });
    const restartP = restartRoutes.restoreScope();
    while (h.pendingAsyncOps.length > 0) {
      h.pendingAsyncOps.shift().resolve();
      await drainMicrotasks();
    }
    await restartP;
    assert.equal(restartOwner.section, finalSection, `seed ${seed}: restarted ShellRoutes must restore exact final section`);
    assert.equal(restartRoutes.navigationRestoredScope, restartOwner.scope());

    restartRoutes.disposeSavedPathTimer();
    h.routes.disposeSavedPathTimer();
  }
});

// ============================================================================
// 5. NativeRecording & ShareFileAccess async I/O races
// ============================================================================

test('NativeRecording serializes concurrent async room/consent writes, cleans up on error, and prefetches playback asynchronously', async (t) => {
  const files = new Map();
  let writeGate = null;
  let failWriteOnce = false;
  let failCloseOnce = false;
  let closedFds = 0;
  let unlinkedTmps = 0;

  mockFileIo = {
    OpenMode: { READ_ONLY: 0, CREATE: 1, WRITE_ONLY: 2, TRUNC: 4 },
    async stat(p) {
      if (p.endsWith('/knowledge-recordings')) return { size: 0 };
      const buf = files.get(p);
      if (!buf) throw new Error('enoent');
      return { size: buf.byteLength ?? buf.length };
    },
    async mkdir() {},
    async access(p) { return files.has(p); },
    async readText(p) {
      const val = files.get(p);
      if (val === undefined) throw new Error('enoent');
      return String(val);
    },
    async open(p, mode) {
      if (mode !== 0) files.set(p, '');
      return { fd: p };
    },
    async write(fd, content) {
      if (writeGate) {
        const g = writeGate;
        writeGate = null;
        await g.promise;
      }
      if (failWriteOnce) {
        failWriteOnce = false;
        throw new Error('disk_full');
      }
      files.set(fd, content);
      return Buffer.byteLength(content, 'utf8');
    },
    async fsync() {},
    async close() {
      closedFds++;
      if (failCloseOnce) {
        failCloseOnce = false;
        throw new Error('close_failed');
      }
    },
    async rename(from, to) {
      files.set(to, files.get(from));
      files.delete(from);
    },
    async unlink(p) {
      if (p.endsWith('.tmp')) unlinkedTmps++;
      files.delete(p);
    }
  };

  const rec = new NativeRecording();
  await rec.initialize({ filesDir: '/sandbox' });
  const id = '11111111-1111-4111-8111-111111111111';
  const makeJournal = (next) => ({
    id, profileId: 'p1', hubId: 'h1', managerId: 'm1',
    role: 'listener', transcription: 'device', effectiveTranscription: 'device',
    lines: ['a', 'b'], asks: [], next
  });

  // Concurrent saveRoom calls serialize without .tmp clobbering, and loadRoom awaits in-flight save.
  writeGate = Promise.withResolvers();
  const w1 = rec.saveRoom(makeJournal(1));
  const w2 = rec.saveRoom(makeJournal(2));
  const readDuringWrite = rec.loadRoom(id, 'p1', 'h1', 'm1');
  writeGate.resolve();
  await Promise.all([w1, w2]);
  const loaded = await readDuringWrite;
  assert.equal(loaded.next, 2, 'loadRoom must see the latest serialized saveRoom');

  // Write failure closes fd (isolating close error) and cleans up .tmp without corrupting committed file.
  failWriteOnce = true;
  failCloseOnce = true;
  const closedBefore = closedFds;
  await assert.rejects(rec.saveRoom(makeJournal(0)), /disk_full/);
  assert.equal(closedFds, closedBefore + 1);
  assert.equal(unlinkedTmps, 1);
  assert.equal((await rec.loadRoom(id, 'p1', 'h1', 'm1')).next, 2, 'failed write must preserve previous committed file');

  // Consent save -> read -> clear serializes cleanly.
  const grant = {
    id, profileId: 'p1', hubId: 'h1', managerId: 'm1',
    endpoint: 'https://hub.test', pin: 'pin', serviceRef: 'svc', serviceName: 'Svc',
    wifiOnly: true, credentialKey: 'A'.repeat(43)
  };
  await rec.saveMeetingConsent(grant);
  assert.equal((await rec.meetingConsent(id))?.serviceRef, 'svc');
  await rec.clearMeetingConsent(id);
  assert.equal(await rec.meetingConsent(id), undefined);

  // P2 regression: remove() enqueues unlinks inside docQueues so a concurrent saveRoom
  // completes before remove() unlinks and cannot leave stale files or collide on .tmp.
  writeGate = Promise.withResolvers();
  const savingBeforeRemove = rec.saveRoom(makeJournal(9));
  const removing = rec.remove(id);
  writeGate.resolve();
  await Promise.all([savingBeforeRemove, removing]);
  assert.equal(await rec.loadRoom(id, 'p1', 'h1', 'm1'), undefined, 'remove() queued after saveRoom must leave room deleted');
});

test('ShareFileAccess async validation rejects symlinks/oversized files and always closes provider fds on error', async (t) => {
  const prevCanIUse = globalThis.canIUse;
  globalThis.canIUse = () => true;
  t.after(() => { globalThis.canIUse = prevCanIUse; });

  let openedFds = 0;
  let closedFds = 0;
  let failStat = false;
  let failClose = false;
  let symlinkPath = '';
  let fileSize = 256;

  mockFileIo = {
    OpenMode: { READ_ONLY: 0, NOFOLLOW: 1 },
    async lstat(p) {
      return {
        isSymbolicLink: () => p === symlinkPath,
        isDirectory: () => !p.endsWith('.png'),
        isFile: () => p.endsWith('.png'),
        size: fileSize
      };
    },
    async open(uri, mode) {
      assert.equal(mode, 1, 'provider open must pass READ_ONLY | NOFOLLOW');
      openedFds++;
      return { fd: openedFds };
    },
    async stat() {
      if (failStat) throw new Error('grant_revoked');
      return { isFile: () => true, size: fileSize };
    },
    async close() {
      closedFds++;
      if (failClose) throw new Error('close_boom');
    }
  };

  const sandboxUri = 'file://org.test.app/data/storage/el2/base/files/share/doc.png';
  assert.equal(await sandboxShareSize(sandboxUri, 'org.test.app', ['/data/storage/el2/base/files']), 256);

  // Symlink parent rejected asynchronously.
  symlinkPath = '/data/storage/el2/base/files/share';
  assert.equal(await sandboxShareSize(sandboxUri, 'org.test.app', ['/data/storage/el2/base/files']), -1);
  symlinkPath = '';

  // Provider fd always closes in finally even when stat throws and close throws.
  failStat = true;
  failClose = true;
  const ok = await validHandoffFiles(['file://media/Photo/1/pic.png'], 'org.test.app', ['/data/storage/el2/base/files'], true);
  assert.equal(ok, false);
  assert.equal(openedFds, 1);
  assert.equal(closedFds, 1);
});

// ============================================================================
// 6. BundleInfoCache process caching, superset reuse & async coalescing
// ============================================================================

test('BundleInfoCache caches sync/async BMS lookups, reuses withApp superset, coalesces async calls, and never caches failures', async (t) => {
  t.after(() => bundleCache.setBundleInfoReaderForTest(undefined));
  let syncCalls = 0;
  let asyncCalls = 0;
  let failNext = true;
  const asyncGate = Promise.withResolvers();

  bundleCache.setBundleInfoReaderForTest({
    getSync(flags) {
      syncCalls++;
      if (failNext) {
        failNext = false;
        throw new Error('bms_not_ready');
      }
      return {
        name: 'com.persona.harmony',
        versionName: '2.5.0',
        versionCode: 20500,
        appInfo: flags === 1 ? { debug: true } : undefined
      };
    },
    async getAsync(flags) {
      asyncCalls++;
      await asyncGate.promise;
      return {
        name: 'com.persona.harmony',
        versionName: '2.5.0',
        versionCode: 20500,
        appInfo: flags === 1 ? { debug: true } : undefined
      };
    }
  });

  // Transient failure is NOT cached; retry succeeds and subsequent calls hit cache.
  assert.equal(bundleCache.getCachedBundleInfo(false), undefined);
  assert.equal(syncCalls, 1);
  assert.equal(bundleCache.getCachedBundleName(), 'com.persona.harmony');
  assert.equal(bundleCache.getCachedVersionCode(), 20500);
  assert.equal(bundleCache.getCachedVersionName(), '2.5.0');
  assert.equal(syncCalls, 2, 'subsequent default reads must hit process cache');

  // Reset and test withApplication superset populates default cache too.
  bundleCache.resetBundleInfoCacheForTest();
  syncCalls = 0;
  assert.equal(bundleCache.isDebugBundle(), true);
  assert.equal(bundleCache.getCachedBundleName(), 'com.persona.harmony');
  assert.equal(syncCalls, 1, 'withApplication lookup must satisfy default cache without extra IPC');

  // Async coalescing: 3 concurrent calls issue 1 IPC.
  bundleCache.resetBundleInfoCacheForTest();
  const a1 = bundleCache.getCachedBundleInfoAsync(true);
  const a2 = bundleCache.getCachedBundleInfoAsync(true);
  const a3 = bundleCache.getCachedBundleInfoAsync(false);
  asyncGate.resolve();
  const [r1, r2, r3] = await Promise.all([a1, a2, a3]);
  assert.equal(asyncCalls, 1);
  assert.equal(r1.name, 'com.persona.harmony');
  assert.equal(r2, r1);
  assert.equal(r3, r1);
});

// ============================================================================
// 7. ActiveRecordingsStore idle/background/disconnect poll gating
// ============================================================================

test('ActiveRecordingsStore gates 30s polling on active recordings/view/foreground and refreshes immediately on resume', async (t) => {
  t.mock.timers.enable({ apis: ['setInterval', 'setTimeout'] });
  const store = new ActiveRecordingsStore();
  t.after(() => store.dispose());

  let getCalls = 0;
  let serverRecordings = [];
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-poll' },
    scope: () => 'hub-poll/mgr',
    connectionGeneration: () => 1,
    owns: () => true,
    observeEvents: () => () => {},
    repo: () => ({
      call: async () => {
        getCalls++;
        return { now: serverRecordings };
      }
    })
  };

  store.configure(model);
  await Promise.resolve();
  assert.equal(getCalls, 1);
  assert.equal(store.isPollingActive(), false, '0 active recordings and no view must NOT arm 30s poll timer');
  t.mock.timers.tick(90000);
  assert.equal(getCalls, 1, 'idle store must fire 0 background 30s polls');

  // Entering recording view refreshes immediately and arms 30s poll; leaving disarms poll.
  const leaveView = store.enterRecordingView();
  await Promise.resolve();
  assert.equal(getCalls, 2);
  assert.equal(store.isPollingActive(), true);
  t.mock.timers.tick(30000);
  await Promise.resolve();
  assert.equal(getCalls, 3);
  leaveView();
  leaveView(); // idempotent
  assert.equal(store.isPollingActive(), false);

  // Active recording arms 30s poll; backgrounding pauses it; foregrounding refreshes immediately & resumes.
  serverRecordings = [{ id: 'rec-live', title: 'Sync', state: 'recording', started_at: '2026-12-28T10:00:00Z' }];
  await store.refresh(model);
  assert.equal(store.isPollingActive(), true);

  store.setForeground(false);
  assert.equal(store.isPollingActive(), false, 'background must pause 30s poll');
  const callsBeforeBgTick = getCalls;
  t.mock.timers.tick(60000);
  assert.equal(getCalls, callsBeforeBgTick);

  serverRecordings = [];
  store.setForeground(true);
  await Promise.resolve();
  assert.equal(getCalls, callsBeforeBgTick + 1, 'foreground must refresh immediately');
  assert.equal(store.isPollingActive(), false, 'when recording ends, 30s poll must stop automatically');
});

// ============================================================================
// 8. SharedMinuteTicker ref-counted single interval & AssistantCards wiring
// ============================================================================

test('SharedMinuteTicker shares one interval across N subscribers, isolates listener throws, and stops at 0', () => {
  let intervalsCreated = 0;
  let intervalsCleared = 0;
  let tickCallback = null;
  let clock = 10000;

  const ticker = new SharedMinuteTicker(60000, {
    setInterval: (cb) => {
      intervalsCreated++;
      tickCallback = cb;
      return intervalsCreated;
    },
    clearInterval: () => {
      intervalsCleared++;
      tickCallback = null;
    },
    now: () => clock
  });

  assert.equal(ticker.isRunning, false);
  assert.equal(ticker.listenerCount, 0);

  const seen = [];
  const unsubs = [];
  unsubs.push(ticker.subscribe(() => { throw new Error('broken_card'); }));
  for (let i = 0; i < 19; i++) {
    unsubs.push(ticker.subscribe((nowMs) => seen.push([i, nowMs])));
  }

  assert.equal(intervalsCreated, 1, '20 cards must share 1 single interval');
  assert.equal(ticker.listenerCount, 20);
  assert.equal(ticker.isRunning, true);

  clock = 70000;
  tickCallback();
  assert.equal(seen.length, 19, 'a throwing subscriber must not block the remaining 19 subscribers');
  assert.equal(seen[0][1], 70000);

  for (const stop of unsubs) {
    stop();
    stop(); // idempotent
  }
  assert.equal(ticker.listenerCount, 0);
  assert.equal(ticker.isRunning, false);
  assert.equal(intervalsCleared, 1, 'interval must clear immediately when last subscriber leaves');

  // Verify AssistantCards and AssistantBriefCard use sharedMinuteTicker instead of per-card setInterval.
  for (const rel of ['components/AssistantCards.ets', 'components/AssistantBriefCard.ets']) {
    const src = readEts(rel);
    assert.match(src, /sharedMinuteTicker\.subscribe\(/, `${rel} must subscribe to sharedMinuteTicker`);
    assert.doesNotMatch(src, /setInterval\([\s\S]{0,80}60000\)/, `${rel} must not allocate per-card 60s setInterval`);
  }
});

// ============================================================================
// 9. NativeTemplateStore.loadAsync mutation fencing
// ============================================================================

test('NativeTemplateStore.loadAsync does not overwrite an apply() made while preferences load is in flight and coalesces concurrent load()', async () => {
  const persisted = new Map([['persona.harmony.console.enabled', false], ['persona.harmony.console.name', '']]);
  const gate = Promise.withResolvers();
  let flushes = 0;
  let syncOpens = 0;

  mockPreferences = {
    getPreferencesSync() {
      syncOpens++;
      return {
        getSync: (k, def) => (persisted.has(k) ? persisted.get(k) : def),
        putSync: (k, v) => persisted.set(k, v),
        flush: async () => { flushes++; }
      };
    },
    async getPreferences() {
      await gate.promise;
      return {
        getSync: (k, def) => (persisted.has(k) ? persisted.get(k) : def),
        putSync: (k, v) => persisted.set(k, v),
        flush: async () => { flushes++; }
      };
    }
  };

  const store = new NativeTemplateStore();
  const loading = store.loadAsync({});
  // P2 regression: synchronous load() while loadAsync() is in flight must coalesce without opening prefs twice.
  store.load({});
  assert.equal(syncOpens, 0, 'concurrent sync load() must not open preferences while loadAsync() is in flight');

  const applied = store.apply({
    id: 'agent-console',
    name: { en: 'Console' },
    description: {},
    browser: { mainChat: 'plain', agentsView: 'active', settingsView: 'short' },
    hasNavigation: false,
    hasExtensions: false,
    hasSettings: false,
    isBuiltIn: false
  });
  assert.equal(applied, true);
  assert.equal(store.enabled, true);

  gate.resolve();
  await loading;

  assert.equal(store.enabled, true, 'stale disk false must not overwrite in-flight apply()');
  assert.equal(persisted.get('persona.harmony.console.enabled'), true, 'resolved store must flush the in-flight applied state');
  assert.equal(flushes, 1);
  assert.equal(store.revision, 1, 'revision must not double-bump when load() coalesces with loadAsync()');
});
