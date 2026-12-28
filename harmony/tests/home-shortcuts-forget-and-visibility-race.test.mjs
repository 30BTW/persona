import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

let setVisibleImpl = async () => {};
let storeGetImpl = async () => '';
let storePutManyImpl = async () => {};
let storeUpdateImpl = async (_ctx, _keys, mutator) => mutator({}).result;

const state = {
  visCalls: [],
  osVisible: new Map(),
  putManyCalls: [],
  storeData: new Map()
};

globalThis.canIUse = () => true;

globalThis.__hsRaceHooks = {
  reset() {
    state.visCalls.length = 0;
    state.osVisible.clear();
    state.putManyCalls.length = 0;
    state.storeData.clear();
    setVisibleImpl = async (id, visible) => { state.osVisible.set(id, visible); };
    storeGetImpl = async (_ctx, key) => state.storeData.get(key) || '';
    storePutManyImpl = async (_ctx, writes) => {
      for (const [k, v] of Object.entries(writes)) state.storeData.set(k, v);
    };
    storeUpdateImpl = async (_ctx, keys, mutator) => {
      const current = {};
      for (const k of keys) current[k] = state.storeData.get(k) || '';
      const out = mutator(current);
      if (out && out.writes) {
        for (const [k, v] of Object.entries(out.writes)) state.storeData.set(k, v);
      }
      return out.result;
    };
  },
  setVisibleHandler(fn) { setVisibleImpl = fn; },
  setStoreGet(fn) { storeGetImpl = fn; },
  setStorePutMany(fn) { storePutManyImpl = fn; },
  setStoreUpdate(fn) { storeUpdateImpl = fn; },
  state,
  setShortcutVisibleForSelf: async (id, visible) => {
    state.visCalls.push({ id, visible });
    return await setVisibleImpl(id, visible);
  },
  storeGet: (...args) => storeGetImpl(...args),
  storePutMany: async (ctx, writes, prefs) => {
    state.putManyCalls.push({ writes: { ...writes }, prefs });
    return await storePutManyImpl(ctx, writes, prefs);
  },
  storeUpdate: (...args) => storeUpdateImpl(...args),
  readSyncMirror: (_ctx, key) => state.storeData.get(key) || ''
};

const stubs = new Map([
  ['@kit.FormKit', `export const formInfo = { FormParam: { IDENTITY_KEY: 'form_identity' } };`],
  ['@kit.AbilityKit', `export const common = {};
  export const shortcutManager = {
    isShortcutSupported: () => true,
    getAllShortcutInfoForSelf: async () => [],
    setShortcutVisibleForSelf: (id, v) => globalThis.__hsRaceHooks.setShortcutVisibleForSelf(id, v)
  };`],
  ['../models/Wire', `export const Wire = {
    text: (o, k) => (o && typeof o[k] === 'string' ? o[k] : ''),
    bool: (o, k) => Boolean(o && o[k])
  };`],
  ['./WidgetSharedStore', `export const widgetSharedStore = {
    get: (...args) => globalThis.__hsRaceHooks.storeGet(...args),
    putMany: (...args) => globalThis.__hsRaceHooks.storePutMany(...args),
    update: (...args) => globalThis.__hsRaceHooks.storeUpdate(...args),
    readSyncMirror: (...args) => globalThis.__hsRaceHooks.readSyncMirror(...args)
  };`]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'hs-race-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('hs-race-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('hs-race-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { NativeHomeShortcutsController, HOME_SHORTCUTS_RECENTS_KEY } =
  await import('../entry/src/main/ets/platform/NativeHomeShortcuts.ets');

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

test('setPendingApprovalsCount during clearOnForget does not retain forgotten Hub chats in memory or keep shortcuts visible', async () => {
  globalThis.__hsRaceHooks.reset();
  const ctrl = new NativeHomeShortcutsController();

  await ctrl.syncFromCandidates(
    {},
    [{ profile: 'hub-a', manager: 'personal', machine: 'm1', session: 's1', title: 'Private Hub A', kind: 'conversation', updatedAtMs: 5000 }],
    1,
    true,
    false
  );
  assert.equal(ctrl.readCachedRecentChatsSync({}).length, 1);
  assert.equal(state.osVisible.get('recent_chat_1'), true);

  let updateStarted;
  let releaseUpdate;
  const started = new Promise((r) => { updateStarted = r; });
  const gate = new Promise((r) => { releaseUpdate = r; });
  globalThis.__hsRaceHooks.setStoreUpdate(async (_ctx, keys, mutator) => {
    updateStarted();
    await gate;
    const current = {};
    for (const k of keys) current[k] = state.storeData.get(k) || '';
    const out = mutator(current);
    for (const [k, v] of Object.entries(out.writes || {})) state.storeData.set(k, v);
    return out.result;
  });

  // Forget hub-a; pause inside widgetSharedStore.update().
  const forgetPromise = ctrl.clearOnForget('hub-a', {}, 'hub-a');
  await started;

  // Concurrent status sync arrives while clearOnForget is awaiting storage update.
  const statusPromise = ctrl.setPendingApprovalsCount(0, true, false);
  await statusPromise;

  releaseUpdate();
  await forgetPromise;

  assert.deepEqual(
    ctrl.readCachedRecentChatsSync({}),
    [],
    'forgotten Hub chats must be purged from cachedRecents immediately and not retained when setPendingApprovalsCount races clearOnForget'
  );
  assert.equal(
    state.osVisible.get('recent_chat_1'),
    false,
    'recent_chat_1 must not stay visible on launcher after clearOnForget raced setPendingApprovalsCount'
  );
});

test('clearOnForget serialized after in-flight syncFromCandidates putMany ensures forgotten Hub is not resurrected in storage', async () => {
  globalThis.__hsRaceHooks.reset();
  const ctrl = new NativeHomeShortcutsController();

  let putStarted;
  let releasePut;
  const started = new Promise((r) => { putStarted = r; });
  const gate = new Promise((r) => { releasePut = r; });

  globalThis.__hsRaceHooks.setStorePutMany(async (_ctx, writes) => {
    putStarted();
    await gate;
    for (const [k, v] of Object.entries(writes)) state.storeData.set(k, v);
  });

  const syncPromise = ctrl.syncFromCandidates(
    {},
    [{ profile: 'hub-a', manager: 'personal', machine: 'm1', session: 's1', title: 'Secret Hub A', kind: 'conversation', updatedAtMs: 5000 }],
    1,
    true,
    false
  );
  await started;

  // Forget hub-a while syncFromCandidates's putMany is still in flight.
  const forgetPromise = ctrl.clearOnForget('hub-a', {}, 'hub-a');

  // Release the older putMany; clearOnForget's update must complete AFTER it so storage ends clean!
  releasePut();
  await Promise.all([syncPromise, forgetPromise]);

  const stored = JSON.parse(state.storeData.get(HOME_SHORTCUTS_RECENTS_KEY) || '[]');
  assert.deepEqual(
    stored,
    [],
    'in-flight syncFromCandidates putMany must not resurrect forgotten Hub entries in widgetSharedStore after clearOnForget'
  );
});

test('per-shortcut visibility serialization prevents a slow show IPC from overwriting a subsequent hide IPC on OS launcher', async () => {
  globalThis.__hsRaceHooks.reset();
  const ctrl = new NativeHomeShortcutsController();

  let firstShowStarted;
  let releaseFirstShow;
  const showStarted = new Promise((r) => { firstShowStarted = r; });
  const showGate = new Promise((r) => { releaseFirstShow = r; });
  let slowOnce = true;

  globalThis.__hsRaceHooks.setVisibleHandler(async (id, visible) => {
    if (id === 'recent_chat_1' && visible === true && slowOnce) {
      slowOnce = false;
      firstShowStarted();
      await showGate;
    }
    state.osVisible.set(id, visible);
  });

  // Start slow show(true) IPC.
  const showPromise = ctrl.setShortcutVisible('recent_chat_1', true);
  await showStarted;

  // Immediately hide(false) while show(true) IPC is still executing on OS launcher.
  const hidePromise = ctrl.setShortcutVisible('recent_chat_1', false);

  // Release show(true) -> hide(false) must run AFTER show(true) completes so OS launcher ends with false!
  releaseFirstShow();
  await Promise.all([showPromise, hidePromise]);

  assert.equal(
    state.osVisible.get('recent_chat_1'),
    false,
    'OS launcher must end with recent_chat_1 hidden instead of being overwritten by a slower earlier show IPC'
  );
});

test('seeded interleaving: 40 seeds of syncFromCandidates, setPendingApprovalsCount, loadRecentChats, and clearOnForget keep storage and OS launcher consistent', async () => {
  for (let seed = 1; seed <= 40; seed++) {
    globalThis.__hsRaceHooks.reset();
    const rng = makeRng(seed);
    const ctrl = new NativeHomeShortcutsController();
    const pending = [];

    const delay = (fn) => {
      const d = Promise.withResolvers();
      pending.push({ settled: false, run: () => d.resolve(fn()) });
      return d.promise;
    };

    globalThis.__hsRaceHooks.setVisibleHandler((id, visible) =>
      delay(() => { state.osVisible.set(id, visible); })
    );
    globalThis.__hsRaceHooks.setStorePutMany((_ctx, writes) =>
      delay(() => {
        for (const [k, v] of Object.entries(writes)) state.storeData.set(k, v);
      })
    );
    globalThis.__hsRaceHooks.setStoreUpdate((_ctx, keys, mutator) =>
      delay(() => {
        const current = {};
        for (const k of keys) current[k] = state.storeData.get(k) || '';
        const out = mutator(current);
        for (const [k, v] of Object.entries(out.writes || {})) state.storeData.set(k, v);
        return out.result;
      })
    );
    globalThis.__hsRaceHooks.setStoreGet((_ctx, key) =>
      delay(() => state.storeData.get(key) || '')
    );

    const flights = [];
    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.25) {
        const hub = rng() < 0.5 ? 'hub-a' : 'hub-b';
        flights.push(ctrl.syncFromCandidates(
          {},
          [{ profile: hub, manager: 'm', machine: 'mac', session: `s-${step}`, title: `Chat ${hub}`, kind: 'conversation', updatedAtMs: 5000 + step }],
          Math.floor(rng() * 3),
          true,
          false
        ));
      } else if (r < 0.40) {
        flights.push(ctrl.setPendingApprovalsCount(Math.floor(rng() * 3), rng() < 0.7, false));
      } else if (r < 0.52) {
        flights.push(ctrl.loadRecentChats({}));
      } else if (r < 0.64) {
        const hub = rng() < 0.5 ? 'hub-a' : 'hub-b';
        flights.push(ctrl.clearOnForget(hub, {}, hub));
      } else {
        const open = pending.filter((p) => !p.settled);
        if (open.length > 0) {
          const picked = open[Math.floor(rng() * open.length)];
          picked.settled = true;
          picked.run();
        }
      }
      await new Promise((res) => setImmediate(res));
    }

    // Drain all in-flight operations, then forget both hubs cleanly.
    const drain = async () => {
      for (let round = 0; round < 15; round++) {
        const open = pending.filter((p) => !p.settled);
        if (open.length === 0) break;
        for (const p of open) { p.settled = true; p.run(); }
        await new Promise((res) => setImmediate(res));
      }
    };
    const finalForget = Promise.all([
      ctrl.clearOnForget('hub-a', {}, 'hub-a'),
      ctrl.clearOnForget('hub-b', {}, 'hub-b')
    ]);
    await drain();
    await Promise.allSettled([...flights, finalForget]);
    await drain();

    const stored = JSON.parse(state.storeData.get(HOME_SHORTCUTS_RECENTS_KEY) || '[]');
    assert.deepEqual(stored, [], `seed=${seed}: storage retained forgotten hubs after final forget`);
    assert.deepEqual(ctrl.readCachedRecentChatsSync({}), [], `seed=${seed}: memory cache retained forgotten hubs`);
    assert.notEqual(state.osVisible.get('recent_chat_1'), true, `seed=${seed}: recent_chat_1 still visible after forgetting all hubs`);
  }
});
