import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

// Exact regexes from run_perf_bench.py:84-108 so hilog parsing remains 100% locked.
const SWITCH_COMMIT_RE = /PersonaPerf[^\n]*?switch\s+from=(?<from>[^\s]+)\s+to=(?<to>[^\s]+)\s+commit_ms=(?<commit_ms>[0-9]+(?:\.[0-9]+)?)/;
const SCROLL_PERF_RE = /PersonaPerf[^\n]*?scroll\s+list=(?<list>[^\s]+)\s+frames=(?<frames>\d+)\s+fps=(?<fps>[0-9]+(?:\.[0-9]+)?)\s+mean_ms=(?<mean_ms>[0-9]+(?:\.[0-9]+)?)\s+p95_ms=(?<p95_ms>[0-9]+(?:\.[0-9]+)?)\s+p99_ms=(?<p99_ms>[0-9]+(?:\.[0-9]+)?)\s+jank=(?<jank>\d+)\s+frozen=(?<frozen>\d+)\s+hitch_ratio=(?<hitch_ratio>[0-9]+(?:\.[0-9]+)?)/;

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/platform/')) {
      if (specifier.startsWith('@kit.')) return { url: 'switch-scroll-kit:' + specifier, shortCircuit: true };
      if (specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('switch-scroll-kit:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const AbilityConstant = {}, appMemoryOptimizer = {}, systemDateTime = {};
          export class FrameCallback {}
          export const UIContext = {}, window = {}, displaySync = {};
          export const taskpool = { Task: class { constructor(fn) { this.fn = fn; } }, execute: task => task.fn() };
          export const hidebug = {}, hiAppEvent = {};
          export const hilog = { info() {}, warn() {}, error() {}, debug() {} };
        `
      };
    }
    if (url.endsWith('.ets')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8').replace('@Concurrent', ''))
      };
    }
    return next(url, context);
  }
});

const { HarmonyPerfMonitor } = await import('../entry/src/main/ets/platform/HarmonyPerfMonitor.ets');
const { NativeMemoryOptimizer } = await import('../entry/src/main/ets/platform/NativeMemoryOptimizer.ets');
const {
  SCROLL_WINDOW_SAFETY_TIMEOUT_MS,
  ScrollPerfSession,
  SpaceSwitchPerfSession,
  perfSpaceForSection
} = await import('../entry/src/main/ets/platform/ScrollPerfSession.ets');

function createHarness() {
  let nowMs = 1000;
  let frameListener = null;
  let startCount = 0;
  let stopCount = 0;
  const logged = [];
  const monitor = new HarmonyPerfMonitor({
    nowMs: () => nowMs,
    readMemory: atMs => ({ atMs, vmHeapUsedKb: 256, vmHeapTotalKb: 512, rssKb: 1024, nativeHeapKb: 64 }),
    startFrames: listener => {
      startCount++;
      frameListener = listener;
      return () => {
        stopCount++;
        if (frameListener === listener) frameListener = null;
      };
    },
    logPerf: line => logged.push(line)
  }, new NativeMemoryOptimizer());
  monitor.markAbilityCreate();
  monitor.onForeground();
  return {
    monitor,
    logged,
    setNow: v => { nowMs = v; },
    advanceNow: d => { nowMs += d; },
    emitFrame: (timestampNs, targetNs) => { frameListener?.(timestampNs, targetNs); },
    frameStats: () => ({ startCount, stopCount, active: frameListener !== null })
  };
}

test('SpaceSwitchPerfSession commits exact regex-matched PersonaPerf switch line, supersedes rapid switches, and cancels on dispose', async () => {
  const h = createHarness();
  const switchPerf = new SpaceSwitchPerfSession(h.monitor);
  const callbacks = [];
  const uiContext = { postFrameCallback: cb => callbacks.push(cb) };

  // Same-space switch is a no-op.
  assert.equal(switchPerf.beginSwitch('persona', 'persona', uiContext), 0);
  assert.equal(callbacks.length, 0);

  // Switch 1 (persona -> agents) is superseded by Switch 2 (agents -> knowledge) before frame commit!
  h.setNow(1000);
  const seq1 = switchPerf.beginSwitch('persona', 'agents', uiContext);
  assert.ok(seq1 > 0);
  h.setNow(1012);
  const seq2 = switchPerf.beginSwitch('agents', 'knowledge', uiContext);
  assert.ok(seq2 > seq1);
  assert.equal(callbacks.length, 2);

  // Firing stale callback #1 must be dropped completely.
  h.setNow(1030);
  callbacks[0].onIdle(0);
  assert.equal(h.logged.length, 0, 'superseded switch callback must not emit');

  // Firing latest callback #2 commits agents -> knowledge with exact elapsed duration (38.5ms).
  h.setNow(1050.5);
  callbacks[1].onIdle(0);
  assert.equal(h.logged.length, 1);
  const m = SWITCH_COMMIT_RE.exec(h.logged[0]);
  assert.ok(m, `emitted switch trace must match run_perf_bench.py: ${h.logged[0]}`);
  assert.equal(m.groups.from, 'agents');
  assert.equal(m.groups.to, 'knowledge');
  assert.equal(Number(m.groups.commit_ms), 38.5);

  // Fallback timer path when UIContext is absent.
  h.logged.length = 0;
  h.setNow(2000);
  switchPerf.beginSwitch('knowledge', 'inbox', undefined);
  assert.equal(switchPerf.hasPendingSwitch(), true);
  h.setNow(2019);
  await new Promise(resolve => setTimeout(resolve, 15));
  assert.equal(h.logged.length, 1);
  const mFallback = SWITCH_COMMIT_RE.exec(h.logged[0]);
  assert.ok(mFallback);
  assert.equal(mFallback.groups.from, 'knowledge');
  assert.equal(mFallback.groups.to, 'inbox');
  assert.equal(Number(mFallback.groups.commit_ms), 19);

  // Teardown safety: dispose() cancels both pending FrameCallback and fallback timer cleanly.
  h.logged.length = 0;
  callbacks.length = 0;
  h.setNow(3000);
  switchPerf.beginSwitch('inbox', 'todo', uiContext);
  switchPerf.dispose();
  h.setNow(3040);
  callbacks[0].onIdle(0);
  assert.equal(h.logged.length, 0, 'disposed switch session must never emit late callback');
  assert.equal(switchPerf.beginSwitch('todo', 'agents', uiContext), 0, 'disposed switch session ignores new switches');

  // Verify perfSpaceForSection mappings.
  assert.equal(perfSpaceForSection(0, false, false), 'persona');
  assert.equal(perfSpaceForSection(1, false, false), 'agents');
  assert.equal(perfSpaceForSection(2, false, false), 'inbox');
  assert.equal(perfSpaceForSection(2, true, false), 'notifications');
  assert.equal(perfSpaceForSection(0, false, true), 'settings');
  assert.equal(perfSpaceForSection(5, false, false), 'todo');
  assert.equal(perfSpaceForSection(6, false, false), 'knowledge');
  assert.equal(perfSpaceForSection(10, false, false), 'recordings');
  assert.equal(perfSpaceForSection(12, false, false), 'overview');
  assert.equal(perfSpaceForSection(13, false, false), 'resources');
  assert.equal(perfSpaceForSection(99, false, false), 'other');
  h.monitor.dispose();
});

test('ScrollPerfSession captures exact per-session frame metrics, resets baseline across background gaps, and cleans up on dispose', () => {
  const h = createHarness();
  const baseHandles = h.monitor.activeHandleCount;
  const scroll = new ScrollPerfSession('agents', h.monitor);

  // Zero-frame scroll emits nothing and detaches DisplaySync cleanly.
  scroll.onScrollStart();
  assert.equal(scroll.isActive(), true);
  assert.equal(h.frameStats().active, true);
  assert.equal(h.monitor.isFrameSamplingActive(), true);
  assert.equal(scroll.onScrollStop(), undefined, '0-frame scroll must emit nothing');
  assert.equal(scroll.isActive(), false);
  assert.equal(h.frameStats().active, false);
  assert.equal(h.monitor.isFrameSamplingActive(), false);
  assert.equal(h.monitor.activeHandleCount, baseHandles, 'zero dangling handles after scroll stop');
  assert.equal(h.logged.length, 0);

  // Realistic scroll session: 18 nominal 8ms frames, 1 jank 24ms frame, 1 frozen 720ms frame => 20 intervals.
  scroll.onScrollStart();
  // Repeated onScrollStart while active must stay idempotent (touches window without double-registering).
  scroll.onScrollStart();
  assert.equal(h.frameStats().startCount, 2);

  let tsNs = 5_000_000_000;
  h.emitFrame(tsNs);
  const intervals = [...Array(18).fill(8), 24, 720];
  for (const ms of intervals) {
    tsNs += Math.round(ms * 1e6);
    h.emitFrame(tsNs);
  }
  const line = scroll.onScrollStop();
  assert.ok(line);
  assert.equal(h.logged.length, 1);
  assert.equal(h.monitor.activeHandleCount, baseHandles);

  const m = SCROLL_PERF_RE.exec(line);
  assert.ok(m, `emitted scroll trace must match run_perf_bench.py: ${line}`);
  assert.equal(m.groups.list, 'agents');
  assert.equal(Number(m.groups.frames), 20);
  assert.equal(Number(m.groups.p95_ms), 24);
  assert.equal(Number(m.groups.p99_ms), 720);
  assert.equal(Number(m.groups.jank), 2);
  assert.equal(Number(m.groups.frozen), 1);

  // Background gap mid-scroll must reset baseline so resume frame is NOT miscounted as frozen!
  h.logged.length = 0;
  const inboxScroll = new ScrollPerfSession('inbox', h.monitor);
  inboxScroll.onScrollStart();
  h.emitFrame(10_000_000_000);
  h.emitFrame(10_008_000_000); // 8ms nominal
  h.monitor.onBackground();
  h.monitor.onForeground();
  h.monitor.touchWindow();
  // 5 seconds later after foreground resume: first frame establishes a fresh baseline (NOT a 5000ms frozen frame!)
  h.emitFrame(15_008_000_000);
  h.emitFrame(15_016_000_000); // 8ms nominal
  const resumeLine = inboxScroll.onScrollStop();
  const mr = SCROLL_PERF_RE.exec(resumeLine);
  assert.ok(mr);
  assert.equal(mr.groups.list, 'inbox');
  assert.equal(Number(mr.groups.frames), 2);
  assert.equal(Number(mr.groups.jank), 0);
  assert.equal(Number(mr.groups.frozen), 0);

  // Teardown mid-scroll: dispose() releases window/observer cleanly and emits zero bogus traces!
  h.logged.length = 0;
  const kbScroll = new ScrollPerfSession('knowledge', h.monitor);
  kbScroll.onScrollStart();
  h.emitFrame(20_000_000_000);
  h.emitFrame(20_008_000_000);
  kbScroll.dispose();
  assert.equal(kbScroll.isActive(), false);
  assert.equal(h.frameStats().active, false);
  assert.equal(h.monitor.activeHandleCount, baseHandles);
  assert.equal(kbScroll.onScrollStop(), undefined);
  assert.equal(h.logged.length, 0);
  h.monitor.dispose();
});

test('P1 #3 continuous scroll lasting >2000ms preserves all frames without truncation and onScrollActivity extends window cleanly', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const h = createHarness();
  const baseHandles = h.monitor.activeHandleCount;
  assert.equal(SCROLL_WINDOW_SAFETY_TIMEOUT_MS, 15000);

  const scroll = new ScrollPerfSession('agents', h.monitor);
  scroll.onScrollStart();
  let tsNs = 1_000_000_000;
  h.emitFrame(tsNs);

  // Simulate a 2.5s continuous scroll (well past old 1500ms default idle detach!)
  for (let i = 0; i < 25; i++) {
    t.mock.timers.tick(100);
    tsNs += 100_000_000; // 100ms ticks (25 intervals over 2.5s)
    if (i % 5 === 0) scroll.onScrollActivity();
    h.emitFrame(tsNs);
  }
  assert.equal(h.monitor.isFrameSamplingActive(), true, 'DisplaySync must remain active past 2000ms during continuous scroll');

  const line = scroll.onScrollStop();
  assert.ok(line);
  const m = SCROLL_PERF_RE.exec(line);
  assert.ok(m);
  assert.equal(Number(m.groups.frames), 25, 'all 25 frames across 2.5s scroll must be preserved without truncation');
  assert.equal(h.monitor.isFrameSamplingActive(), false, 'onScrollStop must detach DisplaySync immediately');
  assert.equal(h.monitor.activeHandleCount, baseHandles);

  // Verify onScrollActivity() re-registers token cleanly even if a custom short safety timeout fired.
  h.logged.length = 0;
  const longScroll = new ScrollPerfSession('knowledge', h.monitor);
  longScroll.onScrollStart(500);
  h.emitFrame(10_000_000_000);
  h.emitFrame(10_008_000_000);
  t.mock.timers.tick(600); // custom 500ms safety timeout detaches frames
  assert.equal(h.monitor.isFrameSamplingActive(), false);
  longScroll.onScrollActivity(); // re-registers token in activeWindows and re-attaches DisplaySync!
  assert.equal(h.monitor.isFrameSamplingActive(), true);
  h.emitFrame(11_000_000_000);
  h.emitFrame(11_008_000_000);
  const resumedLine = longScroll.onScrollStop();
  const mr = SCROLL_PERF_RE.exec(resumedLine);
  assert.ok(mr);
  assert.equal(Number(mr.groups.frames), 2);
  assert.equal(Number(mr.groups.frozen), 0);
  assert.equal(h.monitor.isFrameSamplingActive(), false);
  assert.equal(h.monitor.activeHandleCount, baseHandles);
  h.monitor.dispose();
});

test('P1 #4 space switch interrupted by onBackground + onForeground discards contaminated callback and emits nothing', () => {
  const h = createHarness();
  const switchPerf = new SpaceSwitchPerfSession(h.monitor);
  const callbacks = [];
  const uiContext = { postFrameCallback: cb => callbacks.push(cb) };

  h.setNow(1000);
  const seq = switchPerf.beginSwitch('persona', 'agents', uiContext);
  assert.ok(seq > 0);
  assert.equal(callbacks.length, 1);

  // App backgrounds for 30 seconds before the post-frame callback runs, then returns to foreground!
  h.monitor.onBackground();
  h.setNow(31000);
  h.monitor.onForeground();

  // Stale post-frame callback fires after resume -> MUST be discarded (zero contaminated 30,000ms switch trace)!
  callbacks.shift().onIdle(0);
  assert.equal(h.logged.length, 0, 'background-interrupted switch must never emit contaminated commit_ms');

  // Subsequent normal foreground switch still works cleanly!
  h.setNow(32000);
  switchPerf.beginSwitch('agents', 'inbox', uiContext);
  h.setNow(32018);
  callbacks.shift().onIdle(0);
  assert.equal(h.logged.length, 1);
  const m = SWITCH_COMMIT_RE.exec(h.logged[0]);
  assert.ok(m);
  assert.equal(m.groups.from, 'agents');
  assert.equal(m.groups.to, 'inbox');
  assert.equal(Number(m.groups.commit_ms), 18);
  switchPerf.dispose();
  h.monitor.dispose();
});

test('Perf switch & scroll wiring static contracts across Index, AgentListPage, InboxWorkspacePage, KnowledgeWorkspacePage', () => {
  const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
  const readEts = rel => readFileSync(new URL(rel, etsRoot), 'utf8');

  const indexSrc = readEts('pages/Index.ets');
  assert.match(indexSrc, /SpaceSwitchPerfSession/);
  assert.match(indexSrc, /this\.spaceSwitchPerf\.beginSwitch\(/);
  assert.match(indexSrc, /this\.spaceSwitchPerf\.dispose\(\)/);
  assert.ok(indexSrc.split('\n').length < 4000, `Index.ets must stay < 4000 lines (got ${indexSrc.split('\n').length})`);

  const clientModelSrc = readEts('models/ClientModel.ets');
  assert.ok(clientModelSrc.split('\n').length < 6000, `ClientModel.ets must stay < 6000 lines (got ${clientModelSrc.split('\n').length})`);

  for (const rel of [
    'components/AgentListPage.ets',
    'components/InboxWorkspacePage.ets',
    'components/KnowledgeWorkspacePage.ets'
  ]) {
    const src = readEts(rel);
    assert.match(src, /ScrollPerfSession/, `${rel} must import ScrollPerfSession`);
    assert.match(src, /\.onScrollStart\(/, `${rel} must wire onScrollStart`);
    assert.match(src, /\.onScrollStop\(/, `${rel} must wire onScrollStop`);
    assert.match(src, /ScrollPerf\.dispose\(\)|scrollPerf\.dispose\(\)/, `${rel} must dispose scroll perf in aboutToDisappear`);
  }

  for (const rel of [
    'platform/ScrollPerfSession.ets',
    'platform/HarmonyPerfMonitor.ets'
  ]) {
    const src = readEts(rel);
    assert.equal(/import\s+\*\s+as\s+\w+\s+from\s+['"]@kit\./.test(src), false, `${rel} must never namespace-import @kit.*`);
    assert.equal(/fileIo\.\w+Sync\b/.test(src), false, `${rel} must contain zero fileIo.*Sync`);
  }
});
