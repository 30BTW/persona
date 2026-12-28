import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const stubs = new Map([
  ['@kit.DeskTopExtensionKit', 'export const statusBarManager = {};'],
  ['@kit.AbilityKit', 'export {};'],
  ['@kit.BasicServicesKit', 'export const deviceInfo = { deviceType: "2in1" }; export const screenLock = {};'],
  ['@kit.ImageKit', 'export const image = {};'],
  ['../design/Strings', 'export function tr(k) { return k; }'],
  ['../models/Wire', `export const Wire = {
    text: (o, k) => (o && typeof o[k] === 'string' ? o[k] : ''),
    bool: (o, k) => Boolean(o && o[k])
  };`]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'dsb-cleanup-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('dsb-cleanup-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('dsb-cleanup-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { NativeDesktopStatusBar } = await import('../entry/src/main/ets/platform/NativeDesktopStatusBar.ets');

function makeTrackedAdapter(overrides = {}) {
  const stats = {
    addedContexts: [],
    removedContexts: [],
    iconOn: 0,
    iconOff: 0,
    menuOn: 0,
    menuOff: 0,
    createdIcons: 0,
    releasedIcons: 0,
    liveIcons: new Set(),
    hoverCalls: []
  };
  let nextIconId = 1;
  const adapter = {
    stats,
    canUseStatusBar: () => true,
    isCapabilitySupported: async () => true,
    isScreenLocked: async () => false,
    createIconPair: async () => {
      const pair = { id: nextIconId++, white: {}, black: {} };
      stats.createdIcons++;
      stats.liveIcons.add(pair);
      return pair;
    },
    releaseIconPair: (icons) => {
      if (!icons) return;
      stats.releasedIcons++;
      stats.liveIcons.delete(icons);
    },
    addToStatusBar: (ctx) => { stats.addedContexts.push(ctx); },
    removeFromStatusBar: (ctx) => { stats.removedContexts.push(ctx); },
    updateStatusBarMenu: () => {},
    updateStatusBarHoverTips: async (_ctx, tips) => { stats.hoverCalls.push(tips); },
    onIconClick: () => { stats.iconOn++; },
    offIconClick: () => { stats.iconOff++; },
    onRightMenuClick: () => { stats.menuOn++; },
    offRightMenuClick: () => { stats.menuOff++; },
    ...overrides
  };
  return adapter;
}

function makeModel(hubId, needsYouCount = 0, demo = false) {
  const sessions = [];
  for (let i = 0; i < needsYouCount; i++) {
    sessions.push({
      kind: 'session',
      id: `s-${hubId}-${i}`,
      session: `s-${hubId}-${i}`,
      machine: 'mac-1',
      title: `Private Deal ${hubId} #${i}`,
      state: 'needs_you',
      data: () => ({ status: 'needs_you', needs_you: true })
    });
  }
  return {
    profile: { id: hubId },
    scope: () => (hubId ? `["${hubId}","personal"]` : ''),
    connected: !!hubId,
    demo,
    directoryReady: false,
    directorySessions: [],
    sessions,
    phoneNeedsYouBadge: () => needsYouCount
  };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

test('syncFromModel to unpaired empty profile clears stale Hub projection and unregisters from OS status bar', async () => {
  const adapter = makeTrackedAdapter();
  const bar = new NativeDesktopStatusBar();
  bar.setAdapterForTest(adapter);
  const ctx = { id: 'ctx-1' };

  await bar.initialize(ctx);
  await bar.syncFromModel(makeModel('hub-secret', 2), ctx);
  assert.equal(bar.registered, true);
  assert.equal(bar.projection.hubId, 'hub-secret');
  assert.equal(bar.projection.needsYou, 2);

  // User signs out / switches to unpaired empty profile.
  await bar.syncFromModel(makeModel('', 0, false), ctx);

  assert.equal(bar.registered, false, 'signing out to empty profile must unregister the OS desktop status bar');
  assert.equal(bar.projection.hubId, '', 'signing out must clear stale Hub ID from projection');
  assert.equal(bar.projection.needsYou, 0, 'signing out must clear stale needsYou count from projection');
  assert.equal(adapter.stats.removedContexts.length, 1, 'removeFromStatusBar must be invoked on empty profile sync');
  assert.equal(adapter.stats.liveIcons.size, 0, 'icon PixelMaps must be released on empty profile sync');
  assert.equal(adapter.stats.iconOn, adapter.stats.iconOff);
  assert.equal(adapter.stats.menuOn, adapter.stats.menuOff);
  await bar.shutdown();
});

test('performRegister failure releases newly created icon pair instead of leaking native PixelMaps', async () => {
  const adapter = makeTrackedAdapter({
    addToStatusBar: () => {
      throw new Error('statusbar_service_unavailable');
    }
  });
  const bar = new NativeDesktopStatusBar();
  bar.setAdapterForTest(adapter);
  const ctx = { id: 'ctx-1' };

  const ok = await bar.initialize(ctx);
  assert.equal(ok, false);
  assert.equal(bar.registered, false);
  assert.equal(adapter.stats.createdIcons, 1);
  assert.equal(
    adapter.stats.liveIcons.size,
    0,
    'failed performRegister must release freshly created icon PixelMaps instead of leaking them'
  );
  await bar.shutdown();
});

test('unregister removes status bar using the exact context that registered it when context changes', async () => {
  const adapter = makeTrackedAdapter();
  const bar = new NativeDesktopStatusBar();
  bar.setAdapterForTest(adapter);
  const ctx1 = { id: 'ctx-1' };
  const ctx2 = { id: 'ctx-2' };

  await bar.initialize(ctx1);
  await bar.syncFromModel(makeModel('hub-a', 1), ctx1);
  assert.equal(adapter.stats.addedContexts.length, 1);
  assert.equal(adapter.stats.addedContexts[0], ctx1);

  // Ability/window calls initialize() with a new context while still registered on ctx1.
  await bar.initialize(ctx2);
  await bar.forgetProfile('hub-a', 'hub-a');

  assert.equal(adapter.stats.removedContexts.length, 1);
  assert.equal(
    adapter.stats.removedContexts[0],
    ctx1,
    'removeFromStatusBar must receive the exact context passed to addToStatusBar'
  );
  await bar.shutdown();
});

test('updateProjection with empty hubId and demo=false unregisters and clears previous Hub projection', async () => {
  const adapter = makeTrackedAdapter();
  const bar = new NativeDesktopStatusBar();
  bar.setAdapterForTest(adapter);
  const ctx = { id: 'ctx-1' };

  await bar.initialize(ctx);
  await bar.syncFromModel(makeModel('hub-a', 3), ctx);
  assert.equal(bar.registered, true);
  assert.equal(bar.projection.hubId, 'hub-a');

  await bar.updateProjection({
    hubId: '',
    scope: '',
    connected: false,
    demo: false,
    screenLocked: false,
    needsYou: 0,
    working: 0,
    unread: 0
  });

  assert.equal(bar.registered, false, 'empty updateProjection must unregister active status bar');
  assert.equal(bar.projection.hubId, '');
  assert.equal(adapter.stats.liveIcons.size, 0);
  await bar.shutdown();
});

test('seeded interleaving: 40 seeds of sync, signout, forgetProfile, lock refresh, registration failures, and shutdown leak zero icons or listeners', async () => {
  for (let seed = 1; seed <= 40; seed++) {
    const rng = makeRng(seed);
    let failAddNext = false;
    let screenLocked = false;
    const pendingAsync = [];

    const waitAsync = (fn) => {
      const d = Promise.withResolvers();
      pendingAsync.push({ run: () => d.resolve(fn()), settled: false });
      return d.promise;
    };

    const baseAdapter = makeTrackedAdapter();
    const adapter = {
      ...baseAdapter,
      isCapabilitySupported: () => waitAsync(() => true),
      isScreenLocked: () => waitAsync(() => screenLocked),
      createIconPair: () => waitAsync(() => baseAdapter.createIconPair()),
      addToStatusBar: (ctx) => {
        if (failAddNext) {
          failAddNext = false;
          throw new Error('transient_add_error');
        }
        baseAdapter.addToStatusBar(ctx);
      }
    };

    const bar = new NativeDesktopStatusBar();
    bar.setAdapterForTest(adapter);
    const ctx1 = { id: `ctx-${seed}-1` };
    const ctx2 = { id: `ctx-${seed}-2` };
    const flights = [];

    const flushPending = async () => {
      for (let round = 0; round < 10; round++) {
        const open = pendingAsync.filter((p) => !p.settled);
        if (open.length === 0) break;
        for (const p of open) {
          p.settled = true;
          p.run();
        }
        await new Promise((r) => setImmediate(r));
      }
    };

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.14) {
        flights.push(bar.initialize(rng() < 0.8 ? ctx1 : ctx2));
      } else if (r < 0.30) {
        const choice = rng();
        const model = choice < 0.35
          ? makeModel('hub-a', Math.floor(rng() * 3))
          : choice < 0.70
            ? makeModel('hub-b', Math.floor(rng() * 3))
            : makeModel('', 0, false);
        failAddNext = rng() < 0.2;
        flights.push(bar.syncFromModel(model, ctx1));
      } else if (r < 0.42) {
        screenLocked = !screenLocked;
        flights.push(bar.refreshForLocaleOrLock());
      } else if (r < 0.52) {
        const id = rng() < 0.5 ? 'hub-a' : 'hub-b';
        flights.push(bar.forgetProfile(id, id));
      } else if (r < 0.58) {
        bar.setCodeDetached(rng() < 0.5);
      } else if (r < 0.64) {
        flights.push(bar.shutdown());
      } else {
        const open = pendingAsync.filter((p) => !p.settled);
        if (open.length > 0) {
          const picked = open[Math.floor(rng() * open.length)];
          picked.settled = true;
          picked.run();
        }
      }
      await new Promise((resolve) => setImmediate(resolve));
    }

    await flushPending();
    await Promise.allSettled(flights);
    await bar.shutdown();
    await flushPending();

    assert.equal(bar.registered, false, `seed=${seed}: still registered after shutdown`);
    assert.equal(
      baseAdapter.stats.liveIcons.size,
      0,
      `seed=${seed}: leaked ${baseAdapter.stats.liveIcons.size} icon PixelMaps`
    );
    assert.equal(
      baseAdapter.stats.addedContexts.length,
      baseAdapter.stats.removedContexts.length,
      `seed=${seed}: unbalanced addToStatusBar/removeFromStatusBar`
    );
    assert.equal(
      baseAdapter.stats.iconOn,
      baseAdapter.stats.iconOff,
      `seed=${seed}: unbalanced onIconClick/offIconClick`
    );
    assert.equal(
      baseAdapter.stats.menuOn,
      baseAdapter.stats.menuOff,
      `seed=${seed}: unbalanced onRightMenuClick/offRightMenuClick`
    );
    for (let i = 0; i < baseAdapter.stats.addedContexts.length; i++) {
      assert.equal(
        baseAdapter.stats.removedContexts[i],
        baseAdapter.stats.addedContexts[i],
        `seed=${seed}: removeFromStatusBar[${i}] used mismatched context`
      );
    }
  }
});
