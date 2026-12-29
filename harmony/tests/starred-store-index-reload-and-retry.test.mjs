import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (
      specifier === '../design/Strings' ||
      specifier === '../platform/HubTransport' ||
      specifier === '../platform/Haptics' ||
      specifier === './HubRepository' ||
      specifier === './ToastCenter' ||
      specifier.startsWith('@kit.') ||
      specifier.startsWith('@ohos.')
    ) {
      return { url: 'ssir-stub:' + specifier, shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('ssir-stub:')) {
      const spec = url.slice('ssir-stub:'.length);
      if (spec === '../design/Strings') {
        return { format: 'module', shortCircuit: true, source: 'export const tr = (k) => k;' };
      }
      if (spec === '../platform/HubTransport') {
        return {
          format: 'module',
          shortCircuit: true,
          source: 'export class HttpFailure extends Error { constructor(status = 0, code = "failed") { super(code); this.status = status; this.code = code; } }'
        };
      }
      if (spec === '../platform/Haptics') {
        return { format: 'module', shortCircuit: true, source: 'export const Haptics = { success() {}, error() {}, selection() {} };' };
      }
      if (spec === './HubRepository') {
        return { format: 'module', shortCircuit: true, source: 'export const segment = (v) => encodeURIComponent(v);' };
      }
      if (spec === './ToastCenter') {
        return { format: 'module', shortCircuit: true, source: 'export const toastCenter = { success() {}, error() {} };' };
      }
      return { format: 'module', shortCircuit: true, source: 'export const util = {};' };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '')
        .replace(/^(\s+)(StarredSnapshot|StarredSource),$/gm, '$1type $2,');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { StarredStore } = await import('../entry/src/main/ets/models/StarredStore.ets');
const { HttpFailure } = await import('ssir-stub:../platform/HubTransport');

function makeStar(id, itemId, text = 'Starred content') {
  return {
    id,
    machine_id: 'm1',
    session_id: 's1',
    item_id: itemId,
    conversation: 'assistant',
    role: 'assistant',
    title: 'Session 1',
    speaker: 'Assistant',
    text,
    starred_at: '2026-12-28T10:00:00Z'
  };
}

function makeRef(star) {
  return {
    id: star.id,
    machine_id: star.machine_id,
    session_id: star.session_id,
    item_id: star.item_id,
    conversation: star.conversation
  };
}

function makeModel(call, opts = {}) {
  const state = {
    connected: opts.connected !== false,
    demo: opts.demo === true,
    features: opts.features || ['starred_messages'],
    starredRevision: opts.starredRevision ?? 1,
    scope: opts.scope || 'hub-1/mgr',
    generation: opts.generation ?? 1,
    error: ''
  };
  const model = {
    get connected() { return state.connected; },
    set connected(v) { state.connected = v; },
    get demo() { return state.demo; },
    get features() { return state.features; },
    get starredRevision() { return state.starredRevision; },
    set starredRevision(v) { state.starredRevision = v; },
    get error() { return state.error; },
    scope: () => state.scope,
    connectionGeneration: () => state.generation,
    owns: (g, s) => state.connected && g === state.generation && s === state.scope,
    operationBlocked: () => false,
    reportError(err) { state.error = err?.message || 'failed'; },
    repo: () => ({ call })
  };
  return { model, state };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

test('transient loadIndex failure allows retry on subsequent configure without spamming in-flight duplicates', async () => {
  const store = new StarredStore();
  const star1 = makeStar('star-1', 'item-1');
  const pendingIndex = [];

  const { model } = makeModel((path, method = 'GET') => {
    if (method === 'GET' && path.endsWith('?index=1')) {
      const d = Promise.withResolvers();
      pendingIndex.push(d);
      return d.promise;
    }
    return {};
  });

  // Initial configure launches first index load.
  store.configure(model);
  assert.equal(pendingIndex.length, 1);

  // Redundant configure while first index load is still in flight must NOT spawn a duplicate request.
  store.configure(model);
  assert.equal(pendingIndex.length, 1, 'configure() must not duplicate an already in-flight loadIndex()');

  // First index load fails transiently (e.g. 503 during Hub wake-up).
  pendingIndex[0].reject(new HttpFailure(503, 'service_unavailable'));
  await new Promise((r) => setImmediate(r));
  assert.equal(store.canWriteFor(model), false);
  assert.equal(store.isStarred(model, star1), false);

  // Subsequent configure (e.g. entering Conversation) MUST retry loadIndex().
  store.configure(model);
  assert.equal(
    pendingIndex.length,
    2,
    'configure() after a transient loadIndex() failure must retry loading the starred index'
  );

  pendingIndex[1].resolve({ can_write: true, refs: [makeRef(star1)] });
  await new Promise((r) => setImmediate(r));
  assert.equal(store.canWriteFor(model), true);
  assert.equal(store.isStarred(model, star1), true);

  // Once succeeded, redundant configure() does not re-fetch.
  store.configure(model);
  assert.equal(pendingIndex.length, 2);
});

test('old-Hub 404 on loadIndex marks unsupported and does not retry on repeated configure calls', async () => {
  const store = new StarredStore();
  let indexCalls = 0;

  const { model } = makeModel(async (path, method = 'GET') => {
    if (method === 'GET' && path.endsWith('?index=1')) {
      indexCalls++;
      throw new HttpFailure(404, 'not_found');
    }
    return {};
  });

  store.configure(model);
  await new Promise((r) => setImmediate(r));
  assert.equal(indexCalls, 1);
  assert.equal(store.state, 'unsupported');

  store.configure(model);
  await new Promise((r) => setImmediate(r));
  assert.equal(indexCalls, 1, 'unsupported 404 Hub must not retry loadIndex() on subsequent configure()');
});

test('remove() completing during initial loadIndex reloads the index instead of dropping all remaining stars', async () => {
  const store = new StarredStore();
  const star1 = makeStar('star-1', 'item-1', 'Remove me');
  const star2 = makeStar('star-2', 'item-2', 'Keep me');
  const indexDeferreds = [];

  const { model } = makeModel(async (path, method = 'GET') => {
    if (method === 'GET' && path.endsWith('?index=1')) {
      const d = Promise.withResolvers();
      indexDeferreds.push(d);
      return d.promise;
    }
    if (method === 'GET' && path === '/api/v1/assistant/starred') {
      return { can_write: true, stars: [star1, star2] };
    }
    if (method === 'DELETE' && path === '/api/v1/assistant/starred/star-1') {
      return { removed: star1 };
    }
    return {};
  });

  // Opening StarredMessagesSheet starts both loadIndex and loadPage concurrently.
  store.startReading(model);
  await new Promise((r) => setImmediate(r));
  assert.equal(store.state, 'ready');
  assert.equal(store.canWriteFor(model), true);
  assert.equal(indexDeferreds.length, 1);

  // User deletes star-1 while initial loadIndex is still in flight.
  const ok = await store.remove(model, star1, 'star-1', false);
  assert.equal(ok, true);

  // Initial loadIndex resolves late with pre-delete refs; a reload must have been scheduled for post-delete state.
  indexDeferreds[0].resolve({ can_write: true, refs: [makeRef(star1), makeRef(star2)] });
  await new Promise((r) => setImmediate(r));

  assert.equal(
    indexDeferreds.length,
    2,
    'remove() invalidating an in-flight loadIndex() must schedule a fresh loadIndex() reload'
  );
  indexDeferreds[1].resolve({ can_write: true, refs: [makeRef(star2)] });
  await new Promise((r) => setImmediate(r));

  assert.equal(store.isStarred(model, star1), false);
  assert.equal(store.isStarred(model, star2), true, 'remaining star must be present in indexMap after reload');
  store.stopReading();
});

test('add() completing during a remote starredRevision loadIndex reloads the index so remote stars are not dropped', async () => {
  const store = new StarredStore();
  const existing = makeStar('star-1', 'item-1');
  const remoteStar = makeStar('star-remote', 'item-remote', 'Starred on desktop');
  const localStar = makeStar('star-local', 'item-local', 'Starred on phone');
  const indexDeferreds = [];

  const { model, state } = makeModel(async (path, method = 'GET') => {
    if (method === 'GET' && path.endsWith('?index=1')) {
      const d = Promise.withResolvers();
      indexDeferreds.push(d);
      return d.promise;
    }
    if (method === 'POST' && path === '/api/v1/assistant/starred') {
      return { star: localStar };
    }
    return {};
  });

  // Initial index succeeds.
  store.configure(model);
  indexDeferreds[0].resolve({ can_write: true, refs: [makeRef(existing)] });
  await new Promise((r) => setImmediate(r));
  assert.equal(store.canWriteFor(model), true);

  // Remote device stars star-remote -> Hub increments starredRevision -> configure starts loadIndex #2.
  state.starredRevision = 2;
  store.configure(model);
  assert.equal(indexDeferreds.length, 2);

  // Before loadIndex #2 returns, local user stars star-local.
  const ok = await store.add(model, localStar);
  assert.equal(ok, true);

  // loadIndex #2 resolves late (stale vs indexSeq); a replacement loadIndex #3 must run to pull star-remote!
  indexDeferreds[1].resolve({ can_write: true, refs: [makeRef(existing), makeRef(remoteStar)] });
  await new Promise((r) => setImmediate(r));

  assert.equal(
    indexDeferreds.length,
    3,
    'add() invalidating an in-flight starredRevision loadIndex() must schedule a follow-up loadIndex()'
  );
  indexDeferreds[2].resolve({
    can_write: true,
    refs: [makeRef(existing), makeRef(remoteStar), makeRef(localStar)]
  });
  await new Promise((r) => setImmediate(r));

  assert.equal(store.isStarred(model, remoteStar), true, 'remote star must not be dropped when local add() races loadIndex()');
  assert.equal(store.isStarred(model, localStar), true);
  assert.equal(store.isStarred(model, existing), true);
});

test('loadPage settling after disconnect without prior configure exits loading state', async () => {
  const store = new StarredStore();
  let pageDeferred;
  const { model, state } = makeModel((path, method = 'GET') => {
    if (method === 'GET' && path.endsWith('?index=1')) {
      return Promise.resolve({ can_write: true, refs: [] });
    }
    if (method === 'GET' && path === '/api/v1/assistant/starred') {
      pageDeferred = Promise.withResolvers();
      return pageDeferred.promise;
    }
    return {};
  });

  store.startReading(model);
  assert.equal(store.state, 'loading');

  state.connected = false;
  pageDeferred.reject(new Error('socket_closed'));
  await new Promise((r) => setImmediate(r));

  assert.notEqual(store.state, 'loading', 'disconnected loadPage settlement must not leave StarredStore stuck in loading');
  store.stopReading();
});

test('seeded interleaving: 40 seeds of remote revisions, local add/remove, transient index errors, and disconnect converge to server truth', async () => {
  const catalog = [
    makeStar('s1', 'i1'),
    makeStar('s2', 'i2'),
    makeStar('s3', 'i3'),
    makeStar('s4', 'i4')
  ];

  for (let seed = 1; seed <= 40; seed++) {
    const rng = makeRng(seed);
    const store = new StarredStore();
    const serverStars = new Map([['s1', catalog[0]]]);
    const pending = [];

    const { model, state } = makeModel((path, method = 'GET', body = {}) => {
      const d = Promise.withResolvers();
      // Capture server snapshot at request arrival time for GETs, mutate on resolution for POST/DELETE.
      const entry = { path, method, body, deferred: d, settled: false };
      pending.push(entry);
      return d.promise;
    });

    let reading = false;
    const ops = [];
    store.configure(model);

    const resolveEntry = (entry, failTransient = false) => {
      if (entry.settled) return;
      entry.settled = true;
      if (failTransient) {
        entry.deferred.reject(new HttpFailure(503, 'transient'));
        return;
      }
      if (entry.method === 'GET' && entry.path.endsWith('?index=1')) {
        const refs = Array.from(serverStars.values()).map(makeRef);
        entry.deferred.resolve({ can_write: true, refs });
      } else if (entry.method === 'GET' && entry.path === '/api/v1/assistant/starred') {
        entry.deferred.resolve({ can_write: true, stars: Array.from(serverStars.values()) });
      } else if (entry.method === 'POST' && entry.path === '/api/v1/assistant/starred') {
        const match = catalog.find((c) => c.item_id === entry.body.item_id);
        if (match) serverStars.set(match.id, match);
        entry.deferred.resolve({ star: match });
      } else if (entry.method === 'DELETE') {
        const id = decodeURIComponent(entry.path.split('/').pop());
        const removed = serverStars.get(id);
        serverStars.delete(id);
        entry.deferred.resolve({ removed });
      } else {
        entry.deferred.resolve({});
      }
    };

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.14) {
        // Remote device adds or removes a star and bumps starredRevision
        const target = catalog[Math.floor(rng() * catalog.length)];
        if (serverStars.has(target.id)) serverStars.delete(target.id);
        else serverStars.set(target.id, target);
        state.starredRevision++;
        store.configure(model);
      } else if (r < 0.28) {
        // Local add
        const target = catalog[Math.floor(rng() * catalog.length)];
        ops.push(store.add(model, target));
      } else if (r < 0.42) {
        // Local remove
        const target = catalog[Math.floor(rng() * catalog.length)];
        ops.push(store.remove(model, target, target.id, false));
      } else if (r < 0.50) {
        // Open/close sheet
        if (!reading) {
          reading = true;
          store.startReading(model);
        } else {
          reading = false;
          store.stopReading();
        }
      } else if (r < 0.58) {
        // Disconnect / reconnect
        state.connected = !state.connected;
        if (state.connected) state.generation++;
        store.configure(model);
      } else if (r < 0.64) {
        store.configure(model);
      } else {
        // Settle a random in-flight request
        const open = pending.filter((p) => !p.settled);
        if (open.length > 0) {
          const chosen = open[Math.floor(rng() * open.length)];
          resolveEntry(chosen, rng() < 0.25);
        }
      }
      await new Promise((resolve) => setImmediate(resolve));
    }

    // Reconnect and converge cleanly with no transient errors
    if (!state.connected) {
      state.connected = true;
      state.generation++;
    }
    store.configure(model);

    for (let round = 0; round < 12; round++) {
      const open = pending.filter((p) => !p.settled);
      if (open.length === 0) break;
      for (const entry of open) resolveEntry(entry, false);
      await new Promise((resolve) => setImmediate(resolve));
      await new Promise((resolve) => setImmediate(resolve));
      store.configure(model);
    }
    await Promise.allSettled(ops);

    // Final convergence check: no stuck loading, no leaked pending, index matches server truth!
    assert.notEqual(store.state, 'loading', `seed=${seed}: stuck in loading after convergence`);
    assert.equal(store.canWriteFor(model), true, `seed=${seed}: canWrite must recover after transient failures`);
    for (const star of catalog) {
      assert.equal(store.isPending(model, star), false, `seed=${seed}: leaked pending flag for ${star.id}`);
      assert.equal(
        store.isStarred(model, star),
        serverStars.has(star.id),
        `seed=${seed}: indexMap mismatch for ${star.id} (expected ${serverStars.has(star.id)})`
      );
    }

    if (reading) store.stopReading();
  }
});
