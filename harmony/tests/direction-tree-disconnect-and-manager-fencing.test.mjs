import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const modelUrl = new URL('../entry/src/main/ets/models/DirectionTreeModel.ets', import.meta.url);
const directionsUrl = new URL('../entry/src/main/ets/core/Directions.ts', import.meta.url);
const preferenceUrl = 'direction-tree-fence-fixture:appearance';
const transportUrl = 'direction-tree-fence-fixture:transport';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL === modelUrl.href) {
      if (specifier === '../core/Directions') return { url: directionsUrl.href, shortCircuit: true };
      if (specifier === './DeviceLook') return { url: preferenceUrl, shortCircuit: true };
      if (specifier === '../platform/HubTransport') return { url: transportUrl, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === preferenceUrl) {
      return { format: 'module', source: 'export const deviceLook = { sidebarConversationTreeEnabled: false };', shortCircuit: true };
    }
    if (url === transportUrl) {
      return {
        format: 'module',
        source: 'export class HttpFailure extends Error { constructor(status, code = "") { super(code); this.status = status; this.code = code; } }',
        shortCircuit: true
      };
    }
    if (url === modelUrl.href) {
      const source = stripTypeScriptTypes(readFileSync(modelUrl, 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, ''), { mode: 'transform' });
      return { format: 'module', source, shortCircuit: true };
    }
    return next(url, context);
  }
});

const { DirectionTreeModel } = await import(modelUrl);
const { deviceLook } = await import(preferenceUrl);
const { HttpFailure } = await import(transportUrl);

const pinned = { id: 'pinned', name: 'Project Alpha', tasks: [{ id: 't1', state: 'working' }] };
const main = { id: 'main', secretary: true, tasks: [{ id: 't2', state: 'planned' }] };
const conv = { id: 'conv-1', running: true, tasks: [{ id: 't3', state: 'working' }] };

function makeOwner(scope = 'hub-1:mgr-a') {
  const requests = [];
  const listeners = new Set();
  const state = {
    connected: true,
    generation: 1,
    scope,
    defaultManager: true,
    transport: { id: 't1' }
  };
  const repo = {
    get transport() { return state.transport; },
    isDefaultManager: () => state.defaultManager,
    call(path, method = 'GET', body = {}, op = '', admit = undefined) {
      const d = Promise.withResolvers();
      requests.push({ path, method, body, op, admit, ...d });
      return d.promise;
    }
  };
  const owner = {
    get connected() { return state.connected; },
    set connected(v) { state.connected = v; },
    scope: () => state.scope,
    connectionGeneration: () => state.generation,
    owns: (gen, sc) => state.connected && gen === state.generation && sc === state.scope,
    repo: () => repo,
    observeEvents(cb) {
      listeners.add(cb);
      return () => { listeners.delete(cb); };
    }
  };
  return { owner, repo, state, requests, listeners };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

test('disconnect mid-flight clears loading status immediately on bind and never leaves an infinite spinner', async () => {
  deviceLook.sidebarConversationTreeEnabled = false;
  const store = new DirectionTreeModel();
  const { owner, state, requests } = makeOwner();

  store.bind(owner);
  assert.equal(requests.length, 1);
  assert.equal(store.directionTreeStatus, 'loading');

  // Network drops while initial request is in flight and Index.ets re-binds on model.connected change.
  state.connected = false;
  store.bind(owner);
  assert.notEqual(
    store.directionTreeStatus,
    'loading',
    'bind() on disconnect must exit loading state so DirectionsSheet shows offline state instead of an infinite spinner'
  );

  // Late rejection of the aborted request must not poison status or resurrect loading.
  requests[0].reject(new Error('network_lost'));
  await new Promise((r) => setImmediate(r));
  assert.equal(store.directionTreeStatus, 'idle');

  // Calling refreshDirectionTree() while still offline must keep status out of loading.
  await store.refreshDirectionTree(true);
  assert.equal(store.directionTreeStatus, 'idle');
  store.close();
});

test('in-flight request settling after disconnect without prior bind exits loading state', async () => {
  deviceLook.sidebarConversationTreeEnabled = false;
  const store = new DirectionTreeModel();
  const { owner, state, requests } = makeOwner();

  store.bind(owner);
  const inflight = store.refreshDirectionTree(false);
  assert.equal(store.directionTreeStatus, 'loading');

  // Socket flips offline before bind() runs and the in-flight HTTP call fails.
  state.connected = false;
  requests[0].reject(new Error('socket_closed'));
  await inflight;

  assert.notEqual(
    store.directionTreeStatus,
    'loading',
    'settling a request after disconnect must not leave directionTreeStatus stuck in loading'
  );
  store.close();
});

test('losing default-manager status clears stale direction tree, expanded keys, and fences in-flight reads', async () => {
  deviceLook.sidebarConversationTreeEnabled = true;
  const store = new DirectionTreeModel();
  const { owner, state, requests } = makeOwner();

  try {
    store.bind(owner);
    assert.equal(requests.length, 1);
    requests[0].resolve({ directions: [pinned, main], conversations: [conv] });
    await new Promise((r) => setImmediate(r));
    assert.equal(store.directionTreeStatus, 'ready');
    assert.ok(store.node('pinned', 'pinned'));
    assert.equal(store.runningConversationIds()?.has('conv-1'), true);

    store.toggle('pinned', 'pinned');
    assert.equal(store.isExpanded('pinned', 'pinned'), true);

    // Start a refresh while still default manager.
    const inflight = store.refreshDirectionTree(true);
    assert.equal(requests.length, 2);

    // Hub roster updates so this manager is no longer the default manager (same scope).
    state.defaultManager = false;
    await store.refreshDirectionTree(true);

    assert.equal(store.directionTreeStatus, 'unsupported');
    assert.deepEqual(store.directionTree.directions, [], 'non-default manager must clear stale directions');
    assert.deepEqual(store.directionTree.conversations, [], 'non-default manager must clear stale conversations');
    assert.equal(store.directionTreeConversationHomes, false);
    assert.equal(store.node('pinned', 'pinned'), undefined, 'node() must not return stale direction after becoming unsupported');
    assert.equal(store.runningConversationIds()?.size, 0, 'runningConversationIds() must not expose stale running conversations');
    assert.equal(store.isExpanded('pinned', 'pinned'), false, 'expanded keys must be cleared when becoming unsupported');

    // Late resolution of the earlier in-flight request must NOT restore stale tree or flip status back to ready.
    requests[1].resolve({ directions: [pinned], conversations: [conv] });
    await inflight;

    assert.equal(store.directionTreeStatus, 'unsupported', 'late response must not overwrite unsupported status');
    assert.deepEqual(store.directionTree.directions, []);
    assert.deepEqual(store.directionTree.conversations, []);
  } finally {
    store.close();
    deviceLook.sidebarConversationTreeEnabled = false;
  }
});

test('refreshDirectionTree passes an admit predicate to repo.call that gates retired connections and non-default managers', async () => {
  deviceLook.sidebarConversationTreeEnabled = false;
  const store = new DirectionTreeModel();
  const { owner, state, requests } = makeOwner();

  store.bind(owner);
  assert.equal(requests.length, 1);
  assert.equal(typeof requests[0].admit, 'function', 'repo.call must receive an admit fence callback');
  assert.equal(requests[0].admit(), true);

  state.defaultManager = false;
  assert.equal(requests[0].admit(), false, 'admit must become false when manager is no longer default');
  state.defaultManager = true;
  assert.equal(requests[0].admit(), true);

  state.connected = false;
  assert.equal(requests[0].admit(), false, 'admit must become false when disconnected');
  state.connected = true;

  // Starting a superseding request retires the older request's admit gate.
  const second = store.refreshDirectionTree(true);
  assert.equal(requests.length, 2);
  assert.equal(requests[0].admit(), false, 'superseded request admit must return false');
  assert.equal(requests[1].admit(), true);

  requests[1].resolve({ directions: [pinned] });
  requests[0].resolve({ directions: [main] });
  await second;
  assert.deepEqual(store.directionTree.directions.map((d) => d.id), ['pinned']);
  store.close();
});

test('seeded interleaving: 40 seeds of disconnect, reconnect, manager demotion, preference toggles, and out-of-order settlements preserve invariants', async () => {
  try {
    for (let seed = 1; seed <= 40; seed++) {
      const rng = makeRng(seed);
      deviceLook.sidebarConversationTreeEnabled = rng() < 0.5;
      const store = new DirectionTreeModel();
      const owners = [makeOwner('hub-1:mgr-a'), makeOwner('hub-2:mgr-b')];
      let activeIdx = 0;
      const flights = [];

      store.bind(owners[activeIdx].owner);

      for (let step = 0; step < 35; step++) {
        const cur = owners[activeIdx];
        const r = rng();
        if (r < 0.14) {
          // Disconnect or reconnect active owner
          cur.state.connected = !cur.state.connected;
          if (cur.state.connected) {
            cur.state.generation++;
            cur.state.transport = { id: `t-${seed}-${step}` };
          }
          if (rng() < 0.7) store.bind(cur.owner);
        } else if (r < 0.24) {
          // Toggle default-manager role on same scope
          cur.state.defaultManager = !cur.state.defaultManager;
          flights.push(store.refreshDirectionTree(rng() < 0.5));
        } else if (r < 0.34) {
          // Switch Hub/scope
          activeIdx = 1 - activeIdx;
          store.bind(owners[activeIdx].owner);
        } else if (r < 0.44) {
          // Toggle conversation-homes preference
          deviceLook.sidebarConversationTreeEnabled = !deviceLook.sidebarConversationTreeEnabled;
          store.preferenceChanged();
        } else if (r < 0.52) {
          // Emit hello or directions event
          const kind = rng() < 0.5 ? 'hello' : 'directions';
          for (const cb of cur.listeners) cb('{}', kind);
        } else if (r < 0.60) {
          flights.push(store.refreshDirectionTree(rng() < 0.5));
        } else {
          // Settle one random pending request from either owner
          const pool = owners.flatMap((o) => o.requests.filter((req) => !req.settled));
          if (pool.length > 0) {
            const req = pool[Math.floor(rng() * pool.length)];
            req.settled = true;
            const outcome = rng();
            if (outcome < 0.2) {
              req.reject(new HttpFailure(404, 'not_found'));
            } else if (outcome < 0.4) {
              req.reject(new Error('transient'));
            } else {
              req.resolve({
                directions: [pinned, main],
                conversations: req.path.includes('conversation_homes=1') ? [conv] : []
              });
            }
          }
        }
        await new Promise((resolve) => setImmediate(resolve));

        // Per-step invariant: unsupported must never retain stale tree rows or expanded keys
        if (store.directionTreeStatus === 'unsupported') {
          assert.deepEqual(store.directionTree.directions, [], `seed=${seed} step=${step}: unsupported kept directions`);
          assert.deepEqual(store.directionTree.conversations, [], `seed=${seed} step=${step}: unsupported kept conversations`);
          assert.equal(store.directionTreeConversationHomes, false, `seed=${seed} step=${step}: unsupported kept conversationHomes`);
          assert.deepEqual(store.expanded, [], `seed=${seed} step=${step}: unsupported kept expanded`);
        }
      }

      // Drain all remaining requests across all owners
      for (const o of owners) {
        for (const req of o.requests) {
          if (!req.settled) {
            req.settled = true;
            req.resolve({ directions: [pinned], conversations: [conv] });
          }
        }
      }
      await Promise.allSettled(flights);
      await new Promise((resolve) => setImmediate(resolve));
      await new Promise((resolve) => setImmediate(resolve));

      // Drain again in case a late hello microtask queued a request
      for (const o of owners) {
        for (const req of o.requests) {
          if (!req.settled) {
            req.settled = true;
            req.resolve({ directions: [pinned], conversations: [conv] });
          }
        }
      }
      await new Promise((resolve) => setImmediate(resolve));

      assert.notEqual(
        store.directionTreeStatus,
        'loading',
        `seed=${seed}: store remained stuck in loading after all requests settled`
      );
      if (store.directionTreeStatus === 'unsupported') {
        assert.deepEqual(store.directionTree.directions, [], `seed=${seed}: final unsupported kept directions`);
        assert.deepEqual(store.expanded, [], `seed=${seed}: final unsupported kept expanded`);
      }

      store.close();
      assert.equal(store.directionTreeStatus, 'idle');
      assert.deepEqual(store.directionTree.directions, []);
    }
  } finally {
    deviceLook.sidebarConversationTreeEnabled = false;
  }
});
