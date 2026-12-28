import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as CronSchedule from '../entry/src/main/ets/core/CronSchedule.ts';

const editorPath = new URL('../entry/src/main/ets/components/CronScheduleEditor.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function loadCronEditorHarness({ onCall } = {}) {
  const source = readFileSync(editorPath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct CronScheduleEditor {');
  const bodyStart = source.indexOf('  @Local private env:', structStart);
  const firstBuilder = source.indexOf('  @Builder modeToggle()', structStart);
  assert.ok(structStart > 0 && bodyStart > structStart && firstBuilder > bodyStart);

  const methodsSrc = source
    .slice(bodyStart, firstBuilder)
    .replace(/@Local\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  let nextTimerId = 1;
  const timers = new Map();
  const fakeSetTimeout = (fn) => {
    const id = nextTimerId++;
    timers.set(id, fn);
    return id;
  };
  const fakeClearTimeout = (id) => {
    timers.delete(id);
  };
  const fireAllTimers = () => {
    const entries = Array.from(timers.entries());
    timers.clear();
    for (const [, fn] of entries) fn();
  };
  const fireOneTimer = (idx = 0) => {
    const entries = Array.from(timers.entries());
    if (entries.length === 0) return false;
    const [id, fn] = entries[idx % entries.length];
    timers.delete(id);
    fn();
    return true;
  };

  const calls = [];
  let connGen = 1;
  let activeScope = 'hub-1:mgr-a';

  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1', manager: 'mgr-a' },
    connectionGeneration: () => connGen,
    scope: () => activeScope,
    owns: (g, s) => g === connGen && s === activeScope,
    repo: () => ({
      call(path, method = 'GET', body = {}, op = '', admit = undefined) {
        const rec = { path, method, body, op, admit, scope: activeScope, gen: connGen };
        calls.push(rec);
        if (onCall) return onCall(rec);
        return Promise.resolve({
          cron: '0 9 * * 1-5',
          text: `Preview ${activeScope}`,
          timezone: activeScope,
          next_runs: ['2026-12-29T09:00:00Z']
        });
      }
    }),
    _switchHub(hub, mgr) {
      connGen++;
      activeScope = `${hub}:${mgr}`;
      model.profile = { id: hub, manager: mgr };
    },
    _bumpGen() {
      connGen++;
    }
  };

  const wrapped = `class Harness {
  model;
  cron = '0 9 * * 1-5';
  onCronChange = (next) => { this.cron = next; };
  constructor(model) {
    this.model = model;
  }
${methodsSrc}
}`;

  const cronKeys = Object.keys(CronSchedule);
  const cronVals = cronKeys.map((k) => CronSchedule[k]);

  const Harness = new Function(
    'setTimeout',
    'clearTimeout',
    'Haptics',
    'tr',
    'nativeEnvironment',
    ...cronKeys,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(
    fakeSetTimeout,
    fakeClearTimeout,
    { selection() {} },
    (k) => k,
    { isCompactSlab: false, dark: false },
    ...cronVals
  );

  const harness = new Harness(model);
  return {
    harness,
    model,
    calls,
    timers,
    fireAllTimers,
    fireOneTimer,
    source
  };
}

async function flushMicrotasks(n = 6) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('CronScheduleEditor observes Hub/connection changes, passes admit, and avoids previewChecking spinner deadlock', async () => {
  const req1 = createDeferred();
  const req2 = createDeferred();
  const req3 = createDeferred();
  const req4 = createDeferred();
  let callNum = 0;

  const { harness, model, calls, fireAllTimers, source } = loadCronEditorHarness({
    onCall() {
      callNum++;
      if (callNum === 1) return req1.promise;
      if (callNum === 2) return req2.promise;
      if (callNum === 3) return req3.promise;
      return req4.promise;
    }
  });

  harness.aboutToAppear();
  assert.equal(harness.previewChecking, true);
  fireAllTimers();
  assert.equal(calls.length, 1);
  assert.equal(typeof calls[0].admit, 'function', 'repo.call must receive an admit predicate');

  // Resolve Hub 1 preview.
  req1.resolve({ cron: '0 9 * * 1-5', text: 'Weekdays 9am', timezone: 'America/Los_Angeles', next_runs: ['2026-12-29T09:00:00Z'] });
  await flushMicrotasks();
  assert.equal(harness.preview?.timezone, 'America/Los_Angeles');
  assert.equal(harness.previewChecking, false);

  // Trigger a new preview, then switch Hub before request settles.
  harness.cron = '0 10 * * 1-5';
  harness.onExternalCronChanged();
  fireAllTimers();
  assert.equal(calls.length, 2);

  model._switchHub('hub-2', 'mgr-b');
  if (typeof harness.onOwnerOrConnectionChanged === 'function') harness.onOwnerOrConnectionChanged();

  assert.equal(harness.preview, undefined, 'Hub switch must clear Hub 1 timezone preview');

  // Stale Hub 1 request settles with HTTP 400 error: must NOT stamp previewError on Hub 2 or clear Hub 2 checking state.
  const err400 = new Error('bad_cron');
  err400.status = 400;
  err400.userMessage = 'stale_hub1_err';
  req2.reject(err400);
  await flushMicrotasks();
  assert.equal(harness.previewError, '', 'stale Hub 1 400 must not stamp previewError on Hub 2');

  // Hub 2 debounced preview fires and settles cleanly.
  fireAllTimers();
  assert.equal(calls.length, 3, 'Hub switch must schedule fresh preview for Hub 2');
  req3.resolve({ cron: '0 10 * * 1-5', text: 'Weekdays 10am', timezone: 'Asia/Tokyo', next_runs: ['2026-12-29T10:00:00Z'] });
  await flushMicrotasks();
  assert.equal(harness.preview?.timezone, 'Asia/Tokyo');
  assert.equal(harness.previewChecking, false);

  // Silent connection generation bump during debounce (no @Monitor callback) must NOT deadlock previewChecking=true.
  const callCountBefore = calls.length;
  harness.cron = '30 11 * * 1-5';
  harness.onExternalCronChanged();
  model._bumpGen(); // silent generation increment before debounce timer fires
  fireAllTimers();
  await flushMicrotasks();
  // Rescheduled timer fires with the live generation -> resolves req4 cleanly.
  fireAllTimers();
  req4.resolve({ cron: '30 11 * * 1-5', text: 'Weekdays 11:30', timezone: 'Asia/Tokyo', next_runs: ['2026-12-29T11:30:00Z'] });
  await flushMicrotasks();
  assert.equal(
    harness.previewChecking,
    false,
    'silent generation bump during debounce must recover instead of deadlocking previewChecking=true'
  );
  assert.equal(calls.length, callCountBefore + 1);

  assert.match(source, /@Monitor\([^)]*'model\.profile'[^)]*\)/, 'Monitor must observe model.profile');
  assert.match(source, /@Monitor\([^)]*'model\.connected'[^)]*\)/, 'Monitor must observe model.connected');
});

test('CronScheduleEditor clears timers and checking state on unmount and suppresses late responses', async () => {
  const req1 = createDeferred();
  const { harness, timers, fireAllTimers } = loadCronEditorHarness({
    onCall() { return req1.promise; }
  });

  harness.aboutToAppear();
  assert.equal(timers.size, 1);
  fireAllTimers();
  assert.equal(harness.previewChecking, true);

  harness.aboutToDisappear();
  assert.equal(harness.previewChecking, false, 'aboutToDisappear must clear previewChecking');
  assert.equal(timers.size, 0, 'aboutToDisappear must clear pending debounce timer');

  const err400 = new Error('bad');
  err400.status = 400;
  req1.reject(err400);
  await flushMicrotasks();
  assert.equal(harness.previewError, '', 'post-unmount error must not mutate previewError');
});

test('seeded interleaving property: concurrent edits, Hub switches, generation bumps, offline flips, and unmount never deadlock or leak cross-scope previews', async () => {
  function mulberry32(seed) {
    let a = seed >>> 0;
    return () => {
      a = (a + 0x6D2B79F5) >>> 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  const crons = ['0 9 * * 1-5', '15 10 * * *', '30 14 1 * *', 'invalid cron'];

  for (let seed = 1; seed <= 40; seed++) {
    const rng = mulberry32(seed * 4099);
    const inflight = [];
    let mounted = true;

    const { harness, model, timers, fireOneTimer, fireAllTimers } = loadCronEditorHarness({
      onCall(rec) {
        const d = createDeferred();
        inflight.push({ d, rec });
        return d.promise;
      }
    });

    harness.aboutToAppear();

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.22 && mounted) {
        harness.cron = crons[Math.floor(rng() * crons.length)];
        harness.onExternalCronChanged();
      } else if (r < 0.34 && mounted) {
        model._switchHub(rng() < 0.5 ? 'hub-1' : 'hub-2', rng() < 0.5 ? 'mgr-a' : 'mgr-b');
        if (typeof harness.onOwnerOrConnectionChanged === 'function') harness.onOwnerOrConnectionChanged();
      } else if (r < 0.42 && mounted) {
        model._bumpGen();
      } else if (r < 0.50 && mounted) {
        model.connected = !model.connected;
        if (typeof harness.onOwnerOrConnectionChanged === 'function') harness.onOwnerOrConnectionChanged();
      } else if (r < 0.66 && timers.size > 0) {
        fireOneTimer(Math.floor(rng() * 10));
        await flushMicrotasks(4);
      } else if (r < 0.88 && inflight.length > 0) {
        const idx = Math.floor(rng() * inflight.length);
        const item = inflight.splice(idx, 1)[0];
        if (rng() < 0.2) {
          const e = new Error('bad');
          e.status = 400;
          item.d.reject(e);
        } else if (rng() < 0.35) {
          item.d.reject(new Error('net'));
        } else {
          item.d.resolve({
            cron: '0 9 * * 1-5',
            text: `${item.rec.scope}:${item.rec.gen}:${item.rec.path}`,
            timezone: `${item.rec.scope}:${item.rec.gen}`,
            next_runs: ['2026-12-29T09:00:00Z']
          });
        }
        await flushMicrotasks(4);
      } else if (r < 0.94 && mounted) {
        mounted = false;
        harness.aboutToDisappear();
      }

      // Invariant: displayed server preview must match current scope (not a previous Hub).
      if (mounted && harness.preview && harness.preview.fromServer) {
        assert.equal(
          harness.preview.timezone.startsWith(model.scope() + ':'),
          true,
          `seed=${seed} step=${step}: leaked server preview ${harness.preview.timezone} into ${model.scope()}`
        );
      }
    }

    // Drain all pending timers and in-flight responses; must NEVER remain stuck in previewChecking=true.
    for (let guard = 0; guard < 10 && (timers.size > 0 || inflight.length > 0); guard++) {
      fireAllTimers();
      await flushMicrotasks(4);
      while (inflight.length > 0) {
        const item = inflight.pop();
        item.d.resolve({
          cron: '0 9 * * 1-5',
          text: `${item.rec.scope}:${item.rec.gen}:${item.rec.path}`,
          timezone: `${item.rec.scope}:${item.rec.gen}`,
          next_runs: ['2026-12-29T09:00:00Z']
        });
        await flushMicrotasks(4);
      }
    }

    assert.equal(
      harness.previewChecking,
      false,
      `seed=${seed}: previewChecking remained deadlocked true after draining`
    );
  }
});
