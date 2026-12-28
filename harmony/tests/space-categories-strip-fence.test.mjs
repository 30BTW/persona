import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as SpacesWorkspace from '../entry/src/main/ets/core/SpacesWorkspace.ts';

const stripPath = new URL('../entry/src/main/ets/components/ConversationSpaceCategoriesStrip.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeConversationRow(id, space) {
  return {
    kind: 'conversation',
    id,
    session: id,
    data() {
      return { space };
    }
  };
}

function makeWire() {
  return {
    text(obj, key, fallback = '') {
      const val = obj && typeof obj === 'object' ? obj[key] : undefined;
      return typeof val === 'string' ? val : fallback;
    }
  };
}

function loadStripHarness({ onCall } = {}) {
  const source = readFileSync(stripPath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct ConversationSpaceCategoriesStrip {');
  const bodyStart = source.indexOf('  @Local private spaceCats:', structStart);
  const firstBuilder = source.indexOf('  @Builder\n  private restoreSpaceCategoryMenu()', structStart);
  assert.ok(structStart > 0 && bodyStart > structStart && firstBuilder > bodyStart);

  const methodsSrc = source
    .slice(bodyStart, firstBuilder)
    .replace(/@Local\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const calls = [];
  let hapticsCount = 0;

  let connGen = 1;
  let activeScope = 'hub-1:mgr-a';
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1', manager: 'mgr-a' },
    selected: makeConversationRow('conv-a', 'space-1'),
    connectionGeneration: () => connGen,
    scope: () => activeScope,
    owns: (g, s) => g === connGen && s === activeScope,
    repo: () => ({
      call(path, method = 'GET', body = {}, op = '', admit = undefined) {
        const rec = { path, method, body, op, admit, scope: activeScope, gen: connGen };
        calls.push(rec);
        if (onCall) return onCall(rec);
        return Promise.resolve({ categories: ['notes'], locked: [], removed: [] });
      }
    }),
    _switchHub(hubId, mgr) {
      connGen++;
      activeScope = `${hubId}:${mgr}`;
      model.profile = { id: hubId, manager: mgr };
    },
    _bumpGen() {
      connGen++;
    }
  };

  const wrapped = `class Harness {
  model;
  active = true;
  compactSlab = false;
  constructor(model) {
    this.model = model;
  }
${methodsSrc}
}`;

  const spaceKeys = Object.keys(SpacesWorkspace);
  const spaceVals = spaceKeys.map((k) => SpacesWorkspace[k]);

  const Harness = new Function(
    'Wire',
    'Haptics',
    ...spaceKeys,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(
    makeWire(),
    { selection() { hapticsCount++; } },
    ...spaceVals
  );

  const harness = new Harness(model);
  return {
    harness,
    model,
    calls,
    getHapticsCount: () => hapticsCount,
    source
  };
}

async function flushMicrotasks(n = 6) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('ConversationSpaceCategoriesStrip clears stale categories on conversation/offline switch and fences in-flight PUT', async () => {
  const putA = createDeferred();
  const getB = createDeferred();
  const putB = createDeferred();

  const { harness, model, calls, getHapticsCount, source } = loadStripHarness({
    onCall(rec) {
      if (rec.method === 'GET' && rec.path.includes('conv-a')) {
        return Promise.resolve({ categories: ['finance', 'notes'], locked: [], removed: ['health'] });
      }
      if (rec.method === 'PUT' && rec.path.includes('conv-a')) {
        return putA.promise;
      }
      if (rec.method === 'GET' && rec.path.includes('conv-b')) {
        return getB.promise;
      }
      if (rec.method === 'PUT' && rec.path.includes('conv-b')) {
        return putB.promise;
      }
      return Promise.resolve({ categories: [], locked: [], removed: [] });
    }
  });

  harness.aboutToAppear();
  await flushMicrotasks();
  assert.deepEqual(harness.spaceCats?.categories, ['finance', 'notes']);
  assert.equal(typeof calls[0].admit, 'function', 'GET must pass an admit guard to repo.call');

  // Start PUT on conv-a, then switch to conv-b before PUT settles.
  const putAPromise = harness.mutateSpaceCategory([], ['finance']);
  assert.equal(harness.spaceCatsBusy, true);
  assert.equal(typeof calls[1].admit, 'function', 'PUT must pass an admit guard to repo.call');

  model.selected = makeConversationRow('conv-b', 'space-2');
  harness.contextChanged();

  assert.equal(harness.spaceCats, null, 'switching to conv-b must immediately clear conv-a categories');
  assert.equal(harness.spaceCatsBusy, false, 'switching conversations must release stale busy lock');

  // conv-b loads and starts its own PUT while conv-a PUT is still in flight.
  getB.resolve({ categories: ['work'], locked: [], removed: [] });
  await flushMicrotasks();
  assert.deepEqual(harness.spaceCats?.categories, ['work']);

  const putBPromise = harness.mutateSpaceCategory([], ['work']);
  assert.equal(harness.spaceCatsBusy, true);

  // Stale conv-a PUT resolves late: must NOT overwrite conv-b categories, fire haptics, or clear conv-b busy lock.
  putA.resolve({ categories: ['notes'], locked: [], removed: ['finance'] });
  await putAPromise;
  await flushMicrotasks();

  assert.deepEqual(harness.spaceCats?.categories, ['work'], 'stale conv-a PUT must not overwrite conv-b categories');
  assert.equal(harness.spaceCatsBusy, true, 'stale conv-a PUT finally must not clear conv-b busy state');
  assert.equal(getHapticsCount(), 0, 'stale conv-a PUT must not trigger haptics');

  // Now conv-b PUT settles cleanly.
  putB.resolve({ categories: [], locked: [], removed: ['work'] });
  await putBPromise;
  await flushMicrotasks();
  assert.deepEqual(harness.spaceCats?.categories, []);
  assert.deepEqual(harness.spaceCats?.removed, ['work']);
  assert.equal(harness.spaceCatsBusy, false);
  assert.equal(getHapticsCount(), 1);

  // Switching to conv-c while offline must still clear conv-b categories rather than displaying them on conv-c.
  model.connected = false;
  model.selected = makeConversationRow('conv-c', 'space-3');
  harness.contextChanged();
  assert.equal(harness.spaceCats, null, 'switching conversations while offline must clear prior categories');

  assert.match(source, /aboutToDisappear\s*\(\)/, 'component must implement aboutToDisappear');
  assert.match(source, /@Monitor\([^)]*'model\.profile'[^)]*\)/, 'Monitor must observe model.profile for Hub switches');
});

test('ConversationSpaceCategoriesStrip fences older GET against newer PUT and unmount', async () => {
  const get1 = createDeferred();
  const put1 = createDeferred();
  const put2 = createDeferred();
  let getCount = 0;

  const { harness, calls, getHapticsCount } = loadStripHarness({
    onCall(rec) {
      if (rec.method === 'GET') {
        getCount++;
        return get1.promise;
      }
      if (rec.method === 'PUT') {
        return calls.filter((c) => c.method === 'PUT').length === 1 ? put1.promise : put2.promise;
      }
      return Promise.resolve({ categories: [], locked: [], removed: [] });
    }
  });

  harness.aboutToAppear();
  assert.equal(getCount, 1);

  // Mutation starts while initial GET is still in flight; PUT finishes first, then stale GET resolves.
  const p1 = harness.mutateSpaceCategory(['notes'], []);
  put1.resolve({ categories: ['notes'], locked: [], removed: [] });
  await p1;
  assert.deepEqual(harness.spaceCats?.categories, ['notes']);
  assert.equal(getHapticsCount(), 1);

  get1.resolve({ categories: ['stale'], locked: [], removed: [] });
  await flushMicrotasks();
  assert.deepEqual(
    harness.spaceCats?.categories,
    ['notes'],
    'earlier GET resolving after PUT must not overwrite mutated categories'
  );

  // Unmount while PUT #2 is in flight: late settlement must not mutate state or trigger haptics.
  const p2 = harness.mutateSpaceCategory([], ['notes']);
  harness.aboutToDisappear();
  put2.resolve({ categories: [], locked: [], removed: ['notes'] });
  await p2;
  await flushMicrotasks();
  assert.deepEqual(harness.spaceCats?.categories, ['notes'], 'post-unmount PUT must not write spaceCats');
  assert.equal(getHapticsCount(), 1, 'post-unmount PUT must not trigger haptics');
});

test('seeded interleaving property: concurrent GET/PUT/switch/Hub-switch/unmount never leaks cross-target categories', async () => {
  // Deterministic Mulberry32 PRNG across 40 seeds exploring out-of-order async settlements.
  function mulberry32(seed) {
    let a = seed >>> 0;
    return () => {
      a = (a + 0x6D2B79F5) >>> 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  for (let seed = 1; seed <= 40; seed++) {
    const rng = mulberry32(seed * 9973);
    const inflight = [];

    const { harness, model } = loadStripHarness({
      onCall(rec) {
        const d = createDeferred();
        const tag = `${rec.scope}:${rec.gen}:${rec.path}`;
        inflight.push({ d, rec, tag });
        return d.promise;
      }
    });

    const convs = [
      { id: 'conv-a', space: 'space-a' },
      { id: 'conv-b', space: 'space-b' },
      { id: 'conv-plain', space: '' }
    ];
    let mounted = true;
    harness.aboutToAppear();

    const expectedTag = () => {
      if (!mounted || !harness.active) return null;
      const space = model.selected.data().space;
      if (!space) return null;
      return `${model.scope()}:${model.connectionGeneration()}:${SpacesWorkspace.conversationCategoriesPath(model.selected.id)}`;
    };

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.25) {
        const pick = convs[Math.floor(rng() * convs.length)];
        model.selected = makeConversationRow(pick.id, pick.space);
        harness.contextChanged();
      } else if (r < 0.4) {
        const hub = rng() < 0.5 ? 'hub-1' : 'hub-2';
        const mgr = rng() < 0.5 ? 'mgr-a' : 'mgr-b';
        model._switchHub(hub, mgr);
        harness.contextChanged();
      } else if (r < 0.55) {
        void harness.mutateSpaceCategory(['cat-x'], []);
      } else if (r < 0.65) {
        harness.active = !harness.active;
        harness.contextChanged();
      } else if (r < 0.72 && mounted) {
        mounted = false;
        harness.aboutToDisappear();
      } else if (inflight.length > 0) {
        const idx = Math.floor(rng() * inflight.length);
        const item = inflight.splice(idx, 1)[0];
        if (rng() < 0.2) {
          item.d.reject(new Error('network_error'));
        } else {
          item.d.resolve({ categories: [item.tag], locked: [], removed: [] });
        }
        await flushMicrotasks(4);
      }

      // Invariant: displayed categories (if any) must NEVER belong to a different scope/generation/conversation.
      if (mounted && harness.spaceCats && harness.spaceCats.categories.length > 0) {
        const want = expectedTag();
        assert.equal(
          harness.spaceCats.categories[0],
          want,
          `seed=${seed} step=${step}: leaked categories ${harness.spaceCats.categories[0]} into ${want}`
        );
      }
    }

    // Drain remaining in-flight responses and re-verify invariant.
    while (inflight.length > 0) {
      const item = inflight.pop();
      item.d.resolve({ categories: [item.tag], locked: [], removed: [] });
      await flushMicrotasks(4);
      if (mounted && harness.spaceCats && harness.spaceCats.categories.length > 0) {
        const want = expectedTag();
        assert.equal(
          harness.spaceCats.categories[0],
          want,
          `seed=${seed} drain: leaked categories ${harness.spaceCats.categories[0]} into ${want}`
        );
      }
    }
  }
});
