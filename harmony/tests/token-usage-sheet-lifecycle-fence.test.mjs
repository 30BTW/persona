import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as TokenUsage from '../entry/src/main/ets/core/TokenUsage.ts';

const SHEET_PATH = new URL('../entry/src/main/ets/components/TokenUsageSheet.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

class FakeHttpFailure extends Error {
  constructor(status, code = '') {
    super(code || `http_${status}`);
    this.status = status;
    this.code = code;
  }
}

function loadTokenUsageSheetHarness() {
  const src = readFileSync(SHEET_PATH, 'utf8');
  const structStart = src.indexOf('export struct TokenUsageSheet {');
  const firstBuilder = src.indexOf('  @Builder summaryStat(', structStart);
  assert.ok(structStart > 0 && firstBuilder > structStart);

  const bodySrc = src
    .slice(structStart, firstBuilder)
    .replace('export struct TokenUsageSheet {', 'class TokenUsageSheetHarness {')
    .replace(/@Require\s+/g, '')
    .replace(/@Param\s+/g, '')
    .replace(/@Event\s+/g, '')
    .replace(/@Local\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const wrapped = `${bodySrc}\n}`;

  const tokenKeys = Object.keys(TokenUsage);
  const tokenVals = tokenKeys.map((k) => TokenUsage[k]);

  const HarnessClass = new Function(
    'HttpFailure',
    'Haptics',
    'nativeEnvironment',
    'Tokens',
    'tr',
    'Wire',
    'createDemoResourcesSnapshot',
    ...tokenKeys,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn TokenUsageSheetHarness;'
  )(
    FakeHttpFailure,
    { tap() {}, selection() {}, success() {}, error() {} },
    { isCompactSlab: false, dark: false, fontScale: 1 },
    { isCompactWidth: (w) => w < 600 },
    (k) => k,
    {
      rows: (obj, k) => (obj && Array.isArray(obj[k]) ? obj[k] : []),
      text: (obj, k, fb = '') => (obj && typeof obj[k] === 'string' ? obj[k] : fb)
    },
    () => ({
      daysData: { stored: true, days: [{ date: '2026-12-28', tokens: { input: 10, output: 5, cacheRead: 2, cacheWrite: 1, total: 18 } }] },
      hoursData: { stored: true, hours: [], total: { input: 10, output: 5, cacheRead: 2, cacheWrite: 1, total: 18 }, pace: null },
      projectsData: { ranges: [] }
    }),
    ...tokenVals
  );

  function createModel(hubId, onCall) {
    let gen = 1;
    let scope = `${hubId}:mgr-a`;
    const calls = [];
    const model = {
      connected: true,
      demo: false,
      profile: { id: hubId, manager: 'mgr-a' },
      calls,
      scope: () => scope,
      connectionGeneration: () => gen,
      owns: (g, s) => g === gen && s === scope,
      repo: () => ({
        call(path, method = 'GET', body = {}, op = '', admit = undefined) {
          const rec = { path, method, body, op, admit, scope, gen };
          calls.push(rec);
          return onCall(rec);
        }
      }),
      _switchHub(nextHub, connected = true) {
        gen++;
        scope = `${nextHub}:mgr-a`;
        model.profile = { id: nextHub, manager: 'mgr-a' };
        model.connected = connected;
      },
      _bumpGen() {
        gen++;
      }
    };
    return model;
  }

  return { HarnessClass, createModel };
}

function makeDaysPayload(totalTokens) {
  return {
    stored: true,
    days: [{ date: '2026-12-28', input: totalTokens, output: 0, cache_read: 0, cache_write: 0, total: totalTokens }]
  };
}

function makeDetailPayload(key, name) {
  return {
    key,
    name,
    kind: 'project',
    total: { input: 100, output: 50, cache_read: 0, cache_write: 0, total: 150 },
    days: []
  };
}

async function flush(n = 10) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('Hub switch clears stale usage data and launcherNames and prevents cross-Hub launcher leak', async () => {
  const { HarnessClass, createModel } = loadTokenUsageSheetHarness();
  const model = createModel('hub-a', async (rec) => {
    const hub = rec.scope.split(':')[0];
    if (rec.path.startsWith('/api/v1/usage/days')) return makeDaysPayload(hub === 'hub-a' ? 1111 : 2222);
    if (rec.path.startsWith('/api/v1/usage/hours')) return { stored: true, hours: [] };
    if (rec.path.startsWith('/api/v1/usage/projects/detail')) return makeDetailPayload('proj-1', `Proj-${hub}`);
    if (rec.path.startsWith('/api/v1/usage/projects')) return { ranges: [] };
    if (rec.path === '/api/v1/launchers') return { launchers: [{ name: 'claude', title: `Launcher-${hub}` }] };
    return {};
  });

  const sheet = new HarnessClass();
  sheet.model = model;
  sheet.aboutToAppear();
  await flush();

  assert.equal(sheet.daysData.days[0].tokens.total, 1111);
  await sheet.openProject({ key: 'proj-1', name: 'Proj-hub-a', kind: 'project' });
  await flush();
  assert.equal(sheet.launcherNames['claude'], 'Launcher-hub-a');

  // Switch to offline Hub B: Hub A usage and launcherNames must be cleared immediately.
  model._switchHub('hub-b', false);
  sheet.onModelConnectionOrDemoChanged();
  await flush();

  assert.equal(sheet.daysData, undefined, 'Hub A daysData must be cleared when switching to offline Hub B');
  assert.deepEqual(sheet.launcherNames, {}, 'Hub A launcherNames must be cleared on Hub switch');
  assert.equal(sheet.loadError, 'offline');

  // Reconnect on Hub B and open a project -> must fetch Hub B launchers, never reuse Hub A.
  model._switchHub('hub-b', true);
  sheet.onModelConnectionOrDemoChanged();
  await flush();
  assert.equal(sheet.daysData.days[0].tokens.total, 2222);

  await sheet.openProject({ key: 'proj-1', name: 'Proj-hub-b', kind: 'project' });
  await flush();
  assert.equal(sheet.launcherNames['claude'], 'Launcher-hub-b', 'Hub B must fetch its own launcherNames');
});

test('silent generation bump during loadAll recovers without deadlocking loading=true and passes admit to repo.call', async () => {
  const { HarnessClass, createModel } = loadTokenUsageSheetHarness();
  const gates = [];
  const model = createModel('hub-a', (rec) => {
    const d = createDeferred();
    gates.push({ rec, d });
    return d.promise;
  });

  const sheet = new HarnessClass();
  sheet.model = model;
  sheet.aboutToAppear();
  await flush();

  assert.equal(model.calls.length, 3);
  for (const c of model.calls) {
    assert.equal(typeof c.admit, 'function', `repo.call(${c.path}) must pass an admit predicate`);
    assert.equal(c.admit(), true);
  }

  // Silent same-Hub reconnect increments connectionGeneration without triggering onModelConnectionOrDemoChanged.
  model._bumpGen();
  assert.equal(model.calls[0].admit(), false, 'admit must immediately flip false after generation drift');

  // First-generation calls settle.
  gates.splice(0, 3).forEach(({ d }) => d.resolve(makeDaysPayload(500)));
  await flush(16);

  // Sheet must have recovered by rescheduling under the live generation (or clearing loading) rather than deadlocking.
  if (gates.length > 0) {
    // Rescheduled under new generation -> resolve new generation calls.
    gates.splice(0).forEach(({ rec, d }) => {
      if (rec.path.startsWith('/api/v1/usage/days')) d.resolve(makeDaysPayload(999));
      else d.resolve({});
    });
    await flush(16);
    assert.equal(sheet.daysData?.days[0]?.tokens.total, 999);
  }
  assert.equal(sheet.loading, false, 'loading must never deadlock true after silent generation bump');
});

test('aboutToDisappear cancels in-flight loadAll and prevents pendingWidthReload from firing post-unmount requests', async () => {
  const { HarnessClass, createModel } = loadTokenUsageSheetHarness();
  const gates = [];
  const model = createModel('hub-a', (rec) => {
    const d = createDeferred();
    gates.push({ rec, d });
    return d.promise;
  });

  const sheet = new HarnessClass();
  sheet.model = model;
  sheet.paneWidth = 360;
  sheet.aboutToAppear();
  await flush();
  assert.equal(model.calls.length, 3);

  // Trigger pane width change while loading -> queues pendingWidthReload = true.
  sheet.paneWidth = 720;
  sheet.onPaneWidthChanged();

  // Unmount sheet before first load completes.
  assert.equal(typeof sheet.aboutToDisappear, 'function', 'TokenUsageSheet must implement aboutToDisappear()');
  sheet.aboutToDisappear();

  const callsAtUnmount = model.calls.length;
  gates.splice(0).forEach(({ rec, d }) => {
    if (rec.path.startsWith('/api/v1/usage/days')) d.resolve(makeDaysPayload(777));
    else d.resolve({});
  });
  await flush(16);

  assert.equal(model.calls.length, callsAtUnmount, 'unmounted sheet must NEVER trigger pendingWidthReload requests');
  assert.equal(sheet.daysData, undefined, 'unmounted sheet must not accept late loadAll data');
});

function mulberry32(seed) {
  let a = seed >>> 0;
  return () => {
    a |= 0;
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

test('40-seed deterministic interleaving: Hub switches, generation bumps, width resizes, project detail, and unmount', async () => {
  for (let seed = 1; seed <= 40; seed++) {
    const rng = mulberry32(seed);
    const { HarnessClass, createModel } = loadTokenUsageSheetHarness();
    let hubIdx = 0;
    let mounted = true;
    let callsAfterUnmount = 0;
    const pending = [];

    const model = createModel('hub-0', (rec) => {
      if (!mounted) callsAfterUnmount++;
      const d = createDeferred();
      pending.push({ rec, d });
      return d.promise;
    });

    const sheet = new HarnessClass();
    sheet.model = model;
    sheet.paneWidth = 360;
    sheet.aboutToAppear();

    for (let step = 0; step < 32; step++) {
      const r = rng();
      if (r < 0.16 && mounted) {
        hubIdx++;
        model._switchHub(`hub-${hubIdx}`, rng() < 0.8);
        sheet.onModelConnectionOrDemoChanged();
      } else if (r < 0.28 && mounted) {
        model._bumpGen();
      } else if (r < 0.40 && mounted) {
        sheet.paneWidth = sheet.paneWidth < 600 ? 720 : 360;
        sheet.onPaneWidthChanged();
      } else if (r < 0.52 && mounted) {
        void sheet.openProject({ key: `p-${hubIdx}`, name: `Proj-${hubIdx}`, kind: 'project' });
      } else if (r < 0.60 && mounted) {
        sheet.closeProjectDetail();
      } else if (r < 0.90 && pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const { rec, d } = pending.splice(idx, 1)[0];
        const recHub = rec.scope.split(':')[0];
        const hubNum = Number(recHub.replace('hub-', ''));
        if (rng() < 0.8) {
          if (rec.path.startsWith('/api/v1/usage/days')) d.resolve(makeDaysPayload(1000 + hubNum));
          else if (rec.path.startsWith('/api/v1/usage/hours')) d.resolve({ stored: true, hours: [] });
          else if (rec.path.startsWith('/api/v1/usage/projects/detail')) d.resolve(makeDetailPayload(`p-${hubNum}`, `Proj-${recHub}`));
          else if (rec.path.startsWith('/api/v1/usage/projects')) d.resolve({ ranges: [] });
          else if (rec.path === '/api/v1/launchers') d.resolve({ launchers: [{ name: 'claude', title: `L-${recHub}` }] });
          else d.resolve({});
        } else {
          d.reject(new FakeHttpFailure(rng() < 0.3 ? 404 : 500, 'err'));
        }
      } else if (mounted && step > 24) {
        mounted = false;
        sheet.aboutToDisappear();
      }
      await flush(8);
      if (mounted) {
        const activeHub = `hub-${hubIdx}`;
        if (sheet.daysData) {
          assert.equal(sheet.daysData.days[0].tokens.total, 1000 + hubIdx, `seed=${seed} step=${step}: cross-hub daysData`);
        }
        if (sheet.launcherNames['claude']) {
          assert.equal(sheet.launcherNames['claude'], `L-${activeHub}`, `seed=${seed} step=${step}: cross-hub launcherNames`);
        }
        if (sheet.projectDetail) {
          assert.equal(sheet.projectDetail.name, `Proj-${activeHub}`, `seed=${seed} step=${step}: cross-hub projectDetail`);
        }
      }
    }

    // Drain all pending promises.
    let guard = 0;
    while (pending.length > 0 && guard++ < 40) {
      const { rec, d } = pending.shift();
      const recHub = rec.scope.split(':')[0];
      const hubNum = Number(recHub.replace('hub-', ''));
      if (rec.path.startsWith('/api/v1/usage/days')) d.resolve(makeDaysPayload(1000 + hubNum));
      else d.resolve({});
      await flush(10);
    }

    assert.equal(callsAfterUnmount, 0, `seed=${seed}: zero network calls allowed after unmount`);
    assert.equal(sheet.loading, false, `seed=${seed}: loading must never deadlock true`);
    assert.equal(sheet.detailLoading, false, `seed=${seed}: detailLoading must never deadlock true`);
  }
});
