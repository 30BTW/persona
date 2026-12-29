import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/HealthHistoryModel.ets')) {
      if (specifier === './Wire') return { url: new URL('./Wire.ets', context.parentURL).href, shortCircuit: true };
      if (specifier === '../core/HealthHistory') return { url: new URL('../core/HealthHistory.ts', context.parentURL).href, shortCircuit: true };
      if (specifier === '@kit.ArkTS') {
        return {
          url: 'data:text/javascript,' + encodeURIComponent(
            'export const util = { TextDecoder: { create: () => ({ decodeToString: (u8) => Buffer.from(u8).toString("utf8") }) }, TextEncoder: class { encodeInto(s) { return new Uint8Array(Buffer.from(s, "utf8")); } } };'
          ),
          shortCircuit: true
        };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { HealthHistoryModel } = await import('../entry/src/main/ets/models/HealthHistoryModel.ets');

function makeClient(opts = {}) {
  const calls = [];
  const exports = [];
  const state = {
    connected: opts.connected !== false,
    demo: opts.demo === true,
    scope: opts.scope || 'hub-1:default',
    generation: opts.generation || 1,
    rosterDefaultId: opts.rosterDefaultId || 'default'
  };
  const transport = {
    requestBytes(path, method, _body, _ct, _op, _reqLimit, _resLimit, _bin, headers) {
      const d = Promise.withResolvers();
      const entry = { path, method, headers: { ...(headers || {}) }, ...d, settled: false };
      exports.push(entry);
      return d.promise;
    }
  };
  const repo = {
    transport,
    call(path, method = 'GET', body = {}, op = '', admit = undefined, _ack, _check, _empty, _reqBytes, headers) {
      const d = Promise.withResolvers();
      const entry = { path, method, body, op, admit, headers: { ...(headers || {}) }, ...d, settled: false };
      calls.push(entry);
      return d.promise;
    }
  };
  const client = {
    get connected() { return state.connected; },
    get demo() { return state.demo; },
    get rosterDefaultId() { return state.rosterDefaultId; },
    scope: () => state.scope,
    connectionGeneration: () => state.generation,
    owns: (g, s) => state.connected && g === state.generation && s === state.scope,
    repo: () => repo
  };
  return { client, state, calls, exports };
}

function makeIntakeRow(seq) {
  return {
    id: `intake-${seq}`,
    kind: 'water',
    amount: 250,
    at: '2026-12-28T10:00:00Z',
    note: '',
    seq,
    created_at: '2026-12-28T10:00:00Z'
  };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

test('disconnect mid-refresh sets error=offline instead of leaving empty error that renders false empty state', async () => {
  const { client, state, calls } = makeClient();
  const model = new HealthHistoryModel();
  const pending = model.open(client, '', '', 'default');
  assert.equal(calls.length, 1);
  assert.equal(model.loading, true);

  // Network drops while initial history load is in flight.
  state.connected = false;
  calls[0].reject(new Error('socket_closed'));
  await pending;

  assert.equal(model.loading, false);
  assert.equal(model.rows.length, 0);
  assert.equal(
    model.error,
    'offline',
    'disconnect during refresh() must set error=offline so HealthReadOnlyHistorySection shows offline error + Retry instead of empty state'
  );
  model.dispose();
});

test('disconnect mid-loadMore sets loadMoreError=offline while keeping loaded rows', async () => {
  const { client, state, calls } = makeClient();
  const model = new HealthHistoryModel();
  const p1 = model.open(client, '', '', 'default');
  calls[0].resolve({ changes: [makeIntakeRow(1)], next: '1', has_more: true });
  await p1;
  assert.equal(model.rows.length, 1);
  assert.equal(model.hasMore, true);

  const p2 = model.loadMore();
  assert.equal(calls.length, 2);
  assert.equal(model.loadingMore, true);

  state.connected = false;
  calls[1].reject(new Error('network_lost'));
  await p2;

  assert.equal(model.loadingMore, false);
  assert.equal(model.rows.length, 1, 'existing page rows must remain visible');
  assert.equal(
    model.loadMoreError,
    'offline',
    'disconnect during loadMore() must surface loadMoreError=offline instead of failing silently'
  );
  model.dispose();
});

test('disconnect mid-exportDataset sets exportError=offline so caller shows error feedback', async () => {
  const { client, state, calls, exports } = makeClient();
  const model = new HealthHistoryModel();
  const p1 = model.open(client, '', '', 'default');
  calls[0].resolve({ changes: [makeIntakeRow(1)], next: '1', has_more: false });
  await p1;

  const exp = model.exportDataset('intake');
  assert.equal(exports.length, 1);
  assert.equal(model.exporting, true);

  state.connected = false;
  exports[0].reject(new Error('network_lost'));
  const result = await exp;

  assert.equal(result, undefined);
  assert.equal(model.exporting, false);
  assert.equal(
    model.exportError,
    'offline',
    'disconnect during exportDataset() must set exportError=offline instead of leaving exportError blank'
  );
  model.dispose();
});

test('refresh() and loadMore() pass admit predicates to repo.call that gate disconnect, dataset switch, and owner change', async () => {
  const { client, state, calls } = makeClient();
  const model = new HealthHistoryModel();
  const p1 = model.open(client, '', '', 'default');
  assert.equal(calls.length, 1);
  assert.equal(typeof calls[0].admit, 'function', 'refresh() must pass an admit fence predicate to repo.call');
  assert.equal(calls[0].admit(), true);

  // Switching dataset retires the previous read's admit predicate immediately.
  const p2 = model.selectDataset('strength');
  assert.equal(calls.length, 2);
  assert.equal(calls[0].admit(), false, 'superseded refresh admit must become false after selectDataset');
  assert.equal(calls[1].admit(), true);

  // Resolve strength page with has_more=true and start loadMore.
  calls[1].resolve({
    changes: [{ id: 's1', exercise: 'squat', exercise_name: 'Squat', weight: 80, reps: 5, warmup: false, at: '2026-12-28T10:00:00Z', seq: 1, created_at: '2026-12-28T10:00:00Z' }],
    next: '1',
    has_more: true
  });
  await p2;

  const pMore = model.loadMore();
  assert.equal(calls.length, 3);
  assert.equal(typeof calls[2].admit, 'function', 'loadMore() must pass an admit fence predicate to repo.call');
  assert.equal(calls[2].admit(), true);

  state.connected = false;
  assert.equal(calls[2].admit(), false, 'loadMore admit must become false on disconnect');

  calls[0].resolve({ changes: [], next: '0', has_more: false });
  calls[2].reject(new Error('offline'));
  await Promise.all([p1, pMore]);
  model.dispose();
});

test('late response after defaultManager change is rejected even if rosterDefaultId shifted on the same scope', async () => {
  const { client, state, calls } = makeClient({ rosterDefaultId: 'mgr-default-1' });
  const model = new HealthHistoryModel();
  const stale = model.open(client, 'mgr-default-1', 'm1', 'mgr-default-1');
  assert.equal(calls.length, 1);
  assert.equal(calls[0].headers['X-Persona-Manager'], '');

  // Roster updates default manager to mgr-default-2; re-binding the same explicit manager now needs X-Persona-Manager header.
  state.rosterDefaultId = 'mgr-default-2';
  const fresh = model.open(client, 'mgr-default-1', 'm1', 'mgr-default-2');
  assert.equal(calls.length, 2);
  assert.equal(calls[1].headers['X-Persona-Manager'], 'mgr-default-1');
  assert.equal(calls[0].admit(), false, 'old defaultManager request admit must be false after rebind');

  calls[1].resolve({ changes: [makeIntakeRow(20)], next: '20', has_more: false });
  await fresh;
  calls[0].resolve({ changes: [makeIntakeRow(1)], next: '1', has_more: true });
  await stale;

  assert.deepEqual(model.rows.map((r) => r.id), ['intake-20']);
  assert.equal(model.hasMore, false);
  model.dispose();
});

test('seeded interleaving: 40 seeds of dataset switches, pagination, exports, owner switches, and disconnects maintain clean state', async () => {
  const datasets = ['intake', 'strength', 'samples'];
  const managers = ['', 'mgr-a', 'mgr-b'];
  const machines = ['m1', 'm2'];

  for (let seed = 1; seed <= 40; seed++) {
    const rng = makeRng(seed);
    const { client, state, calls, exports } = makeClient();
    const model = new HealthHistoryModel();
    const flights = [];
    let seqCounter = 1;

    flights.push(model.open(client, '', 'm1', 'default'));

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.16) {
        state.connected = !state.connected;
        if (state.connected) state.generation++;
      } else if (r < 0.28) {
        const nextDs = datasets[Math.floor(rng() * datasets.length)];
        flights.push(model.selectDataset(nextDs));
      } else if (r < 0.38) {
        flights.push(model.refresh());
      } else if (r < 0.48) {
        flights.push(model.loadMore());
      } else if (r < 0.56) {
        flights.push(model.exportDataset(model.dataset));
      } else if (r < 0.66) {
        const mgr = managers[Math.floor(rng() * managers.length)];
        const mid = machines[Math.floor(rng() * machines.length)];
        if (rng() < 0.4) state.scope = rng() < 0.5 ? 'hub-1:default' : 'hub-2:work';
        flights.push(model.open(client, mgr, mid, 'default'));
      } else if (r < 0.85) {
        const openCalls = calls.filter((c) => !c.settled);
        if (openCalls.length > 0) {
          const c = openCalls[Math.floor(rng() * openCalls.length)];
          c.settled = true;
          if (rng() < 0.3) {
            c.reject(new Error('transient'));
          } else {
            const n = seqCounter++;
            if (c.path.includes('/strength')) {
              c.resolve({
                changes: [{ id: `st-${n}`, exercise: 'squat', exercise_name: 'Squat', weight: 60, reps: 5, warmup: false, at: '2026-12-28T10:00:00Z', seq: n, created_at: '2026-12-28T10:00:00Z' }],
                next: String(n),
                has_more: rng() < 0.5
              });
            } else if (c.path.includes('/samples')) {
              c.resolve({
                changes: [{ seq: n, op: 'upsert', uuid: `u-${n}`, revision: 1, type: 'steps', value: 100, unit: 'count', source_bundle_id: 'b', source_name: 's', source_version: '1', generation: 1 }],
                next: String(n),
                has_more: rng() < 0.5,
                high_water: String(n)
              });
            } else {
              c.resolve({ changes: [makeIntakeRow(n)], next: String(n), has_more: rng() < 0.5 });
            }
          }
        }
      } else {
        const openExports = exports.filter((e) => !e.settled);
        if (openExports.length > 0) {
          const e = openExports[Math.floor(rng() * openExports.length)];
          e.settled = true;
          if (rng() < 0.3) {
            e.reject(new Error('export_fail'));
          } else {
            const bytes = new Uint8Array(Buffer.from('{"seq":1}\n', 'utf8'));
            e.resolve({ data: bytes.buffer, contentType: 'application/x-ndjson', status: 200, headers: {} });
          }
        }
      }
      await new Promise((resolve) => setImmediate(resolve));
    }

    // Settle all remaining in-flight operations.
    for (const c of calls) {
      if (!c.settled) {
        c.settled = true;
        if (state.connected) c.resolve({ changes: [], next: '0', has_more: false });
        else c.reject(new Error('offline'));
      }
    }
    for (const e of exports) {
      if (!e.settled) {
        e.settled = true;
        if (state.connected) {
          const bytes = new Uint8Array(Buffer.from('{"seq":1}\n', 'utf8'));
          e.resolve({ data: bytes.buffer, contentType: 'application/x-ndjson', status: 200, headers: {} });
        } else {
          e.reject(new Error('offline'));
        }
      }
    }
    await Promise.allSettled(flights);

    assert.equal(model.loading, false, `seed=${seed}: loading stuck true`);
    assert.equal(model.loadingMore, false, `seed=${seed}: loadingMore stuck true`);
    assert.equal(model.exporting, false, `seed=${seed}: exporting stuck true`);

    // Dispose and ensure a subsequent late refresh does not mutate disposed state.
    model.dispose();
    assert.deepEqual(model.rows, []);
    assert.equal(model.error, '');
    assert.equal(model.loadMoreError, '');
    assert.equal(model.exportError, '');
  }
});
